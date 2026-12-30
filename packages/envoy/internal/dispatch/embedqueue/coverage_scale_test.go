package embedqueue

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"io/fs"
	"math"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	coverageScaleURLEnv   = "DISPATCH_COVERAGE_SCALE_URL"
	coverageScalesEnv     = "DISPATCH_COVERAGE_SCALES"
	coverageScalesDefault = "1 2"
)

const scaleMeasurementBound = 3 * time.Hour

const (
	coverageCorpusIssues   = 11151
	coverageCorpusVersions = 216414
)

var (
	coverageCorpusWindows = []struct {
		kind string
		rows int64
	}{
		{"document_block", 738255},
		{"comment_block", 184555},
		{"message_block", 48386},
		{"ask_part", 12816},
	}
	coverageCorpusSpecSizes = []int64{
		6568, 2203, 19057, 8454, 1661, 533, 4488, 1500, 1383, 2190,
		1692, 2015, 1687, 1972, 2873, 27483, 48689, 1123, 100033, 100970,
		3272, 29335, 3380, 5772, 22233, 6240, 8548, 4371, 10955, 8145,
	}
)

type coverageScale struct {
	value float64
	text  string
}

const coverageScaleTables = "issues, artifacts, artifact_versions, embeddings, embedding_issue_sources"

type scaleState struct {
	name           string
	identity       string
	changeEmbedder bool
	prepare        []prepareStep
	lagging        bool
}

type prepareStep struct {
	sql      string
	maintain bool
}

const changedEmbedderIdentity = "azure:example.services.ai.azure.com/embed-v-5-0"

var scaleStates = []scaleState{
	{name: "fresh", identity: configuredIdentity, prepare: []prepareStep{{sql: "vacuum (analyze) " + coverageScaleTables, maintain: true}}},
	{name: "third", identity: configuredIdentity, prepare: []prepareStep{
		{sql: updateOneRowOfPages("where ((ctid::text::point)[0])::int % 3 = 0")},
		{sql: "analyze embeddings", maintain: true},
	}},
	{name: "all", identity: configuredIdentity, prepare: []prepareStep{{sql: updateOneRowOfPages("")}, {sql: "analyze embeddings", maintain: true}}},
	{name: "stale", identity: configuredIdentity, lagging: true, prepare: []prepareStep{
		{sql: "vacuum embeddings", maintain: true},
		{sql: updateOneRowOfPages("where ((ctid::text::point)[0])::int % 2 = 0")},
		{sql: "analyze embeddings", maintain: true},
		{sql: updateOneRowOfPages("where ((ctid::text::point)[0])::int % 2 = 1")},
	}},
	{name: "embedder", identity: changedEmbedderIdentity, changeEmbedder: true},
	{name: "embedder-analyzed", identity: changedEmbedderIdentity, prepare: []prepareStep{{sql: "analyze embeddings", maintain: true}}},
}

func updateOneRowOfPages(where string) string {
	return `update embeddings e set pending_since = e.pending_since
		from (select distinct on ((ctid::text::point)[0]) ctid from embeddings ` + where + `
		      order by (ctid::text::point)[0], ctid) s
		where e.ctid = s.ctid`
}

const coverageVisibleShare = `select case when relpages > 0 then relallvisible::float8 / relpages else 1 end
	from pg_class where oid = 'embeddings'::regclass`

const laggingVisibleShare = 0.3

var coverageWindowIndexes = []struct{ index, migration string }{
	{"embeddings_window_embedded_since", "20261124011836_embeddings_window_embedded_since"},
	{"embeddings_window_unembedded_since", "20261124011835_embeddings_window_unembedded_since"},
}

type windowIndexBuild struct {
	index    string
	took     time.Duration
	size     int64
	sizeText string
}

type groupTime struct {
	group string
	took  time.Duration
}

type countsRun struct {
	whole  time.Duration
	groups []groupTime
}

func (r countsRun) String() string {
	parts := make([]string, len(r.groups))
	for i, group := range r.groups {
		parts[i] = group.group + " " + inMilliseconds(group.took)
	}
	return inMilliseconds(r.whole) + " (" + strings.Join(parts, ", ") + ")"
}

type statePoint struct {
	dropped        int64
	visible, pages int64
	share          float64
	recount        countsRun
	filtered       time.Duration
}

type coverageScalePoint struct {
	scale   coverageScale
	items   int64
	builds  []windowIndexBuild
	initial countsRun
	states  []statePoint
}

//nolint:paralleltest // it times statements, and its verdict rests on those times.
func TestCoverageStatementScale(t *testing.T) {
	server := os.Getenv(coverageScaleURLEnv)
	if server == "" {
		t.Skip(coverageScaleURLEnv + " is unset: it must name a Postgres server this test may create and drop " +
			"databases on, which packages/envoy/scripts/coverage-scale.sh starts and names; CI never sets it")
	}
	scales := coverageScales(t)
	prose := repositoryProse(t)
	script, err := os.ReadFile(filepath.Join("testdata", "coverage_corpus.sql"))
	if err != nil {
		t.Fatalf("read the corpus script: %v", err)
	}
	ctx := context.Background()
	admin, err := pgx.Connect(ctx, serverDatabaseURL(t, server, "postgres"))
	if err != nil {
		t.Fatalf("connect to %s's postgres database: %v", coverageScaleURLEnv, err)
	}
	t.Cleanup(func() { _ = admin.Close(context.Background()) })

	var points []coverageScalePoint
	for _, scale := range scales {
		t.Run("scale="+scale.text, func(t *testing.T) {
			points = append(points, measureCoverageAtScale(t, admin, server, scale, prose, string(script)))
		})
	}
	judgeCoverageScale(t, scales, points, coverageRecountTimeout)
}

func coverageScales(t *testing.T) []coverageScale {
	t.Helper()
	raw := os.Getenv(coverageScalesEnv)
	if strings.TrimSpace(raw) == "" {
		raw = coverageScalesDefault
	}
	var scales []coverageScale
	for _, field := range strings.Fields(raw) {
		value, err := strconv.ParseFloat(field, 64)
		if err != nil || !(value > 0) || math.IsInf(value, 0) {
			t.Fatalf("%s names %q, which is no scale above 0", coverageScalesEnv, field)
		}
		if slices.ContainsFunc(scales, func(s coverageScale) bool { return s.value == value }) {
			t.Fatalf("%s names the scale %s twice", coverageScalesEnv, field)
		}
		scales = append(scales, coverageScale{value: value, text: strconv.FormatFloat(value, 'f', -1, 64)})
	}
	return scales
}

func repositoryProse(t *testing.T) [][]any {
	t.Helper()
	moduleRoot := filepath.Join("..", "..", "..")
	repository := filepath.Join(moduleRoot, "..", "..")
	var rows [][]any
	for _, dir := range []string{"docs", "skills"} {
		root := filepath.Join(repository, dir)
		err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if entry.IsDir() {
				if path != root && (entry.Name() == "node_modules" || strings.HasPrefix(entry.Name(), ".")) {
					return filepath.SkipDir
				}
				return nil
			}
			if !strings.HasSuffix(entry.Name(), ".md") {
				return nil
			}
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			for line := range strings.SplitSeq(string(data), "\n") {
				line = strings.TrimSuffix(line, "\r")
				if strings.TrimSpace(line) == "" || !utf8.ValidString(line) || strings.ContainsRune(line, 0) {
					continue
				}
				rows = append(rows, []any{int64(len(rows) + 1), line})
			}
			return nil
		})
		if err != nil {
			t.Fatalf("read the prose under %s: %v", root, err)
		}
	}
	if len(rows) < 10000 {
		t.Fatalf("found %d lines of prose under docs/ and skills/ of %s; the corpus needs at least 10,000", len(rows), repository)
	}
	return rows
}

func serverDatabaseURL(t *testing.T, raw, database string) string {
	t.Helper()
	server, err := url.Parse(raw)
	if err != nil {
		t.Fatalf("%s does not parse", coverageScaleURLEnv)
	}
	server.Path = "/" + database
	return server.String()
}

func measureCoverageAtScale(t *testing.T, admin *pgx.Conn, server string, scale coverageScale, prose [][]any, script string) coverageScalePoint {
	ctx := context.Background()
	var suffix [4]byte
	if _, err := rand.Read(suffix[:]); err != nil {
		t.Fatalf("random database name: %v", err)
	}
	name := "coverage_scale_" + strings.ReplaceAll(scale.text, ".", "_") + "_" + hex.EncodeToString(suffix[:])
	if _, err := admin.Exec(ctx, "create database "+name+" strategy file_copy"); err != nil {
		t.Fatalf("create the database of scale %s: %v", scale.text, err)
	}
	t.Cleanup(func() { dropScaleDatabase(t, admin, name) })
	if _, err := admin.Exec(ctx, "alter database "+name+" set synchronous_commit = on"); err != nil {
		t.Fatalf("make %s commit synchronously: %v", name, err)
	}
	if _, err := admin.Exec(ctx, testdb.WithoutJIT(name)); err != nil {
		t.Fatalf("turn JIT off on %s: %v", name, err)
	}
	databaseURL := serverDatabaseURL(t, server, name)
	database, err := store.Open(ctx, databaseURL)
	if err != nil {
		t.Fatalf("open %s: %v", name, err)
	}
	storetest.WithTestDeadline(t, database)
	t.Cleanup(database.Pool.Close)
	if err := database.Migrate(ctx); err != nil {
		t.Fatalf("migrate %s: %v", name, err)
	}
	mustExec(t, database.Pool, `alter table embeddings set (autovacuum_enabled = false)`)

	started := time.Now()
	loadCoverageCorpus(t, databaseURL, scale, prose, script)
	loaded := time.Since(started)
	mustMaintain(t, database.Pool, "analyze "+coverageScaleTables)
	started = time.Now()
	recorded := recordOnce(t, database)
	recording := time.Since(started)
	t.Logf("scale %s: corpus loaded in %v, %d issue sources recorded in %v",
		scale.text, loaded.Round(time.Millisecond), recorded, recording.Round(time.Millisecond))
	checkCoverageCorpus(t, database, scale, recorded)

	point := coverageScalePoint{scale: scale, builds: rebuildWindowIndexes(t, database, "scale "+scale.text)}
	timer := &statementTimer{}
	timed := &store.Store{Pool: storetest.Traced(t, database.Pool, timer, nil)}
	counts := CountsDeps{Store: timed, recountBound: scaleMeasurementBound}
	point.initial = timeRecount(t, timer, "scale "+scale.text+": the initial recount", counts)
	t.Logf("scale %s: the initial recount took %s", scale.text, point.initial)
	for i, state := range scaleStates {
		stage := "scale " + scale.text + ", state " + state.name
		var measured statePoint
		if state.changeEmbedder {
			deps, hold := takeTestQueue(t, legacyQueueDeps(t, Deps{Store: database, Embedder: newPlaceEmbedder(state.identity)}))
			measured.dropped, err = coverForeignVectors(ctx, deps)
			releaseTestQueue(t, hold)
			if err != nil {
				t.Fatalf("%s: drop another identity's vectors: %v", stage, err)
			}
			t.Logf("%s: the identity step of %s dropped %d vectors another identity made", stage, state.identity, measured.dropped)
			if measured.dropped == 0 {
				t.Fatalf("%s: the identity step of %s dropped no vector, so the state is no embedder change", stage, state.identity)
			}
		}
		for _, step := range state.prepare {
			if step.maintain {
				mustMaintain(t, database.Pool, step.sql)
				continue
			}
			tx := storetest.BoundedTransaction(t, database, scaleMeasurementBound)
			mustExec(t, tx, step.sql)
			if err := tx.Commit(ctx); err != nil {
				t.Fatalf("%s: commit the preparation: %v", stage, err)
			}
		}
		var size int64
		var sizeText string
		if err := database.Pool.QueryRow(ctx, `select relallvisible::bigint, relpages::bigint,
			pg_database_size(current_database()), pg_size_pretty(pg_database_size(current_database()))
			from pg_class where oid = 'embeddings'::regclass`).Scan(&measured.visible, &measured.pages, &size, &sizeText); err != nil {
			t.Fatalf("%s: read embeddings' statistics: %v", stage, err)
		}
		if err := database.Pool.QueryRow(ctx, coverageVisibleShare).Scan(&measured.share); err != nil {
			t.Fatalf("%s: read the share of embeddings the statistics record as all-visible: %v", stage, err)
		}
		t.Logf("%s: the statistics record %d of embeddings' %d pages all-visible, a share of %.3f; database %s (%d bytes)",
			stage, measured.visible, measured.pages, measured.share, sizeText, size)
		if state.lagging && measured.share < laggingVisibleShare {
			t.Fatalf("%s: the statistics record %.3f of embeddings as all-visible with no page all-visible; the state needs at least %g (laggingVisibleShare)",
				stage, measured.share, laggingVisibleShare)
		}

		measured.recount = timeRecount(t, timer, stage+": the recount", counts)
		t.Logf("%s: the whole recount took %s", stage, measured.recount)
		_, heads := requireMainsAnswerFor(t, database, stage+", after the recount", state.identity)
		measured.filtered = timeFilteredCount(t, database, stage, state.identity)
		t.Logf("%s: the filtered count took %s", stage, inMilliseconds(measured.filtered))
		if i == 0 {
			var report []string
			for _, row := range heads {
				if row.indexed {
					point.items += row.items
				}
				report = append(report, row.String())
			}
			slices.Sort(report)
			t.Logf("scale %s: %d items; the report, kind by kind:\n  %s", scale.text, point.items, strings.Join(report, "\n  "))
		}
		point.states = append(point.states, measured)
	}
	recounts := make([]string, len(scaleStates))
	for i, state := range scaleStates {
		recounts[i] = "state " + state.name + " recount " + point.states[i].recount.String() + ", filtered count " + inMilliseconds(point.states[i].filtered)
	}
	fmt.Printf("coverage-scale: scale %s, %d items: initial recount %s; %s\n", scale.text, point.items, point.initial, strings.Join(recounts, "; "))
	return point
}

const filteredCountProjects = 50

func timeFilteredCount(t *testing.T, database *store.Store, stage, identity string) time.Duration {
	t.Helper()
	tx := beginSnapshot(t, database)
	defer func() { _ = tx.Rollback(context.Background()) }()
	mustExec(t, tx, `set local statement_timeout = 0`)
	want, _ := mainRouteRowsOf(t, tx, identity)
	viewer := store.Viewer{Person: "corpus", Open: true, Sees: []string{"CORPUS", "PRIVATE"}}
	for n := 1; len(viewer.Sees) < filteredCountProjects; n++ {
		viewer.Sees = append(viewer.Sees, "OTHER"+strconv.Itoa(n))
	}
	var took time.Duration
	var got []string
	inSavepoint(t, tx, func(savepoint pgx.Tx) {
		becomeCaller(t, savepoint, viewer)
		var private bool
		if err := savepoint.QueryRow(t.Context(), `select public.dispatch_privacy_active()`).Scan(&private); err != nil || !private {
			t.Fatalf("%s: dispatch_privacy_active() answers %t (%v), want the corpus's private project to make it true", stage, private, err)
		}
		started := time.Now()
		report, err := keptCallerCoverage.query(t.Context(), savepoint, identity)
		took = time.Since(started)
		if err != nil {
			t.Fatalf("%s: the filtered count: %v", stage, err)
		}
		got, _ = reportRowsOf(report)
	})
	if !slices.Equal(got, want) {
		t.Errorf("%s: the filtered count differs from main's statement:\n  %s\nmain's:\n  %s", stage, strings.Join(got, "\n  "), strings.Join(want, "\n  "))
	}
	var body string
	if err := tx.QueryRow(t.Context(), `select prosrc from pg_catalog.pg_proc
		where pronamespace = 'public'::regnamespace and proname = 'dispatch_search_coverage_viewer_kept'`).Scan(&body); err != nil {
		t.Fatalf("%s: read the statement of dispatch_search_coverage_viewer_kept: %v", stage, err)
	}
	inSavepoint(t, tx, func(savepoint pgx.Tx) {
		if err := store.SetViewer(t.Context(), savepoint, viewer); err != nil {
			t.Fatalf("%s: set the viewer: %v", stage, err)
		}
		if err := planCoverage(t.Context(), savepoint); err != nil {
			t.Fatal(err)
		}
		rows, err := savepoint.Query(t.Context(), `explain (analyze, buffers) `+body, identity)
		if err != nil {
			t.Fatalf("%s: explain the filtered count's statement: %v", stage, err)
		}
		plan, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatalf("%s: read the filtered count's plan: %v", stage, err)
		}
		t.Logf("%s: the plan of the filtered count's statement, dispatch_search_coverage_viewer_kept, as its owner:\n%s", stage, strings.Join(plan, "\n"))
	})
	return took
}

func rebuildWindowIndexes(t *testing.T, database *store.Store, stage string) []windowIndexBuild {
	t.Helper()
	ctx := context.Background()
	mustMaintain(t, database.Pool, `vacuum embeddings`)
	builds := make([]windowIndexBuild, 0, len(coverageWindowIndexes))
	for _, window := range coverageWindowIndexes {
		migration, err := os.ReadFile(filepath.Join("..", "store", "migrations", window.migration+".up.sql"))
		if err != nil {
			t.Fatalf("%s: read the migration that builds %s: %v", stage, window.index, err)
		}
		mustExec(t, database.Pool, "drop index "+window.index)
		started := time.Now()
		if _, err := database.Pool.Exec(ctx, string(migration), pgx.QueryExecModeExec); err != nil {
			t.Fatalf("%s: build %s by %s: %v", stage, window.index, window.migration, err)
		}
		build := windowIndexBuild{index: window.index, took: time.Since(started)}
		if err := database.Pool.QueryRow(ctx, `select pg_relation_size($1::regclass), pg_size_pretty(pg_relation_size($1::regclass))`,
			window.index).Scan(&build.size, &build.sizeText); err != nil {
			t.Fatalf("%s: read the size of %s: %v", stage, window.index, err)
		}
		t.Logf("%s: %s built by %s in %s, %s (%d bytes)", stage, window.index, window.migration, inMilliseconds(build.took), build.sizeText, build.size)
		builds = append(builds, build)
	}
	return builds
}

func loadCoverageCorpus(t *testing.T, databaseURL string, scale coverageScale, prose [][]any, script string) {
	t.Helper()
	ctx := context.Background()
	config, err := store.ConnConfig(databaseURL)
	if err != nil {
		t.Fatalf("parse the measurement database's URL: %v", err)
	}
	conn, err := pgx.ConnectConfig(ctx, config)
	if err != nil {
		t.Fatalf("connect to load the corpus: %v", err)
	}
	defer func() { _ = conn.Close(ctx) }()
	mustExec(t, conn, `set statement_timeout = 0`)
	mustExec(t, conn, `create temp table coverage_corpus_prose (n bigint not null, line text not null)`)
	if copied, err := conn.CopyFrom(ctx, pgx.Identifier{"coverage_corpus_prose"}, []string{"n", "line"}, pgx.CopyFromRows(prose)); err != nil || copied != int64(len(prose)) {
		t.Fatalf("copy the prose: %d of %d lines, %v", copied, len(prose), err)
	}
	mustExec(t, conn, `select set_config('coverage_corpus.scale', $1, false), set_config('coverage_corpus.identity', $2, false),
		set_config('coverage_corpus.foreign_identity', $3, false)`, scale.text, configuredIdentity, foreignIdentity)
	if _, err := conn.Exec(ctx, script); err != nil {
		t.Fatalf("build the corpus at scale %s: %v", scale.text, err)
	}
}

const smallCoverageCorpusKey = "the small coverage corpus (openSmallCoverageCorpus)"

func openSmallCoverageCorpus(t *testing.T) *store.Store {
	t.Helper()
	return storetest.OpenBuilt(t, storetest.Built{Key: smallCoverageCorpusKey, Build: func(ctx context.Context, databaseURL string) error {
		script, err := os.ReadFile(filepath.Join("testdata", "coverage_corpus.sql"))
		if err != nil {
			return fmt.Errorf("read the corpus script: %w", err)
		}
		database, err := store.Open(ctx, databaseURL)
		if err != nil {
			return fmt.Errorf("open the corpus's template: %w", err)
		}
		defer database.Pool.Close()
		loadCoverageCorpus(t, databaseURL, coverageScale{value: 0.005, text: "0.005"}, repositoryProse(t), string(script))
		testwait.Until(t, "every row of embeddings frozen in the corpus's template (the rows counted unfrozen last)", func() (int64, bool) {
			mustMaintain(t, database.Pool, `vacuum (freeze) embeddings`)
			var unfrozen int64
			if err := database.Pool.QueryRow(ctx, `select count(*) from embeddings e, pg_class c
				where c.oid = 'embeddings'::regclass and age(e.xmin) <= age(c.relfrozenxid)`).Scan(&unfrozen); err != nil {
				t.Fatalf("count the rows of embeddings the template's freeze left unfrozen: %v", err)
			}
			return unfrozen, unfrozen == 0
		})
		mustMaintain(t, database.Pool, `analyze `+coverageScaleTables)
		return nil
	}})
}

func checkCoverageCorpus(t *testing.T, database *store.Store, scale coverageScale, recorded int64) {
	t.Helper()
	ctx := context.Background()
	scaled := func(rows int64) int64 {
		var want int64
		if err := database.Pool.QueryRow(ctx, `select round($1::numeric * $2::numeric)::bigint`, rows, scale.text).Scan(&want); err != nil {
			t.Fatalf("scale %d rows: %v", rows, err)
		}
		return want
	}
	count := func(statement string) int64 {
		var got int64
		if err := database.Pool.QueryRow(ctx, statement).Scan(&got); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
		return got
	}
	issues, versions := count(`select count(*) from issues`), count(`select count(*) from artifact_versions`)
	if want := scaled(coverageCorpusIssues); issues != want {
		t.Errorf("the corpus holds %d issues, want %d", issues, want)
	}
	if want := scaled(coverageCorpusVersions); versions != want {
		t.Errorf("the corpus holds %d document versions, want %d", versions, want)
	}
	if recorded != issues {
		t.Errorf("the record step recorded %d issue sources, want one for each of the %d issues, whose rows all hold their current text", recorded, issues)
	}
	var windows []string
	for _, kind := range coverageCorpusWindows {
		rows := count(`select count(*) from embeddings where kind = '` + kind.kind + `'`)
		if want := scaled(kind.rows); rows != want {
			t.Errorf("the corpus holds %d %s rows, want %d", rows, kind.kind, want)
		}
		windows = append(windows, fmt.Sprintf("%s %d", kind.kind, rows))
	}
	outsideASCII := count(`select count(*) from issues where ascii(title) not between 33 and 126`)

	rows, err := database.Pool.Query(ctx, `
		select i.number, coalesce(octet_length(v.markdown), 0), coalesce(starts_with(v.markdown, E'## Summary\n\n'), false)
		from issues i
		join artifacts a on a.issue_key = i.key and a.is_primary
		join lateral (
			select markdown from artifact_versions where artifact_id = a.id order by number desc limit 1
		) v on true
		order by i.number`)
	if err != nil {
		t.Fatalf("read the specs' sizes: %v", err)
	}
	var specs, wrong int64
	for rows.Next() {
		var number, size int64
		var heading bool
		if err := rows.Scan(&number, &size, &heading); err != nil {
			t.Fatalf("scan a spec's size: %v", err)
		}
		specs++
		if want := coverageCorpusSpecSizes[(number-1)%int64(len(coverageCorpusSpecSizes))]; size != want || !heading {
			wrong++
			if wrong <= 5 {
				t.Errorf("issue %d's latest spec is %d bytes (beginning `## Summary`: %t), want %d", number, size, heading, want)
			}
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the specs' sizes: %v", err)
	}
	if specs != issues || wrong > 0 {
		t.Errorf("%d of %d issues have a latest spec, %d of them not of its sampled size or not beginning `## Summary`", specs, issues, wrong)
	}
	t.Logf("scale %s: %d issues (%d titled outside ASCII 33 to 126), %d document versions, window rows %s; %d latest specs of the sampled sizes",
		scale.text, issues, outsideASCII, versions, strings.Join(windows, ", "), specs-wrong)
}

type statementTimer struct {
	mu    sync.Mutex
	times []timedStatement
}

type timedStatement struct {
	sql  string
	took time.Duration
}

type statementStart struct {
	sql string
	at  time.Time
}

type statementStartKey struct{}

func (s *statementTimer) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	return context.WithValue(ctx, statementStartKey{}, statementStart{sql: data.SQL, at: time.Now()})
}

func (s *statementTimer) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryEndData) {
	start, ok := ctx.Value(statementStartKey{}).(statementStart)
	if !ok {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.times = append(s.times, timedStatement{sql: start.sql, took: time.Since(start.at)})
}

func (s *statementTimer) take() []timedStatement {
	s.mu.Lock()
	defer s.mu.Unlock()
	taken := s.times
	s.times = nil
	return taken
}

func countsGroupName(group countsGroup) string {
	if group.planned {
		return "windows"
	}
	return group.kinds[0]
}

func timeRecount(t *testing.T, timer *statementTimer, what string, counts CountsDeps) countsRun {
	t.Helper()
	timer.take()
	started := time.Now()
	if err := counts.recount(context.Background()); err != nil {
		t.Fatalf("%s: %v", what, err)
	}
	measured := countsRun{whole: time.Since(started)}
	names := map[string]string{staleIssueKeys: "refresh", goneIssueKeys: "refresh", refreshIssues: "refresh"}
	for _, group := range countsGroups {
		names[group.statement] = countsGroupName(group)
	}
	refresh := groupTime{group: "refresh"}
	var groups []groupTime
	for _, statement := range timer.take() {
		switch name, ok := names[statement.sql]; {
		case !ok:
		case name == "refresh":
			refresh.took += statement.took
		default:
			groups = append(groups, groupTime{group: name, took: statement.took})
		}
	}
	if len(groups) != len(countsGroups) {
		t.Fatalf("%s: the tracer timed %d group statements, want one for each of the %d groups: %v", what, len(groups), len(countsGroups), groups)
	}
	measured.groups = append([]groupTime{refresh}, groups...)
	return measured
}

func inMilliseconds(d time.Duration) string {
	return strconv.FormatFloat(float64(d)/float64(time.Millisecond), 'f', 1, 64) + " ms"
}

func dropScaleDatabase(t *testing.T, admin *pgx.Conn, name string) {
	testwait.Until(t, "no session connected to "+name+", so Postgres drops it (the sessions pg_stat_activity counted last)", func() (int, bool) {
		var sessions int
		if err := admin.QueryRow(context.Background(), `select count(*) from pg_stat_activity
			where datname = $1 and backend_type <> 'autovacuum worker'`, name).Scan(&sessions); err != nil {
			t.Fatalf("count the sessions connected to %s: %v", name, err)
		}
		return sessions, sessions == 0
	})
	if _, err := admin.Exec(context.Background(), "drop database "+name); err != nil {
		t.Errorf("drop %s: %v", name, err)
	}
}

func judgeCoverageScale(t *testing.T, scales []coverageScale, points []coverageScalePoint, recountBound time.Duration) {
	t.Helper()
	if len(points) < 2 {
		fmt.Printf("coverage-scale: FAIL: %d of the %d scales were measured; the fit needs two\n", len(points), len(scales))
		t.Fatalf("%d of the %d scales were measured; the fit needs two, the failures are above", len(points), len(scales))
	}
	slices.SortFunc(points, func(a, b coverageScalePoint) int { return cmp.Compare(a.scale.value, b.scale.value) })
	first, second, largest := points[0], points[1], points[len(points)-1]
	s1, s2 := float64(first.items), float64(second.items)
	line := float64(recountBound)

	oneX := s1 / first.scale.value
	oneXFrom := fmt.Sprintf("scale %s's %d items divided by %s", first.scale.text, first.items, first.scale.text)
	for _, point := range points {
		if point.scale.value == 1 {
			oneX, oneXFrom = float64(point.items), "scale 1"
		}
	}

	var failures []string
	for _, point := range points {
		for i, state := range scaleStates {
			if filtered := point.states[i].filtered; point.scale.value <= 1 && filtered > coverageStatementTimeout {
				failures = append(failures, fmt.Sprintf("the filtered count at scale %s, %s in state %s, passes coverageStatementTimeout, %v",
					point.scale.text, inMilliseconds(filtered), state.name, coverageStatementTimeout))
			}
		}
	}
	longest, longestState := largest.initial.whole, "initial"
	for i, state := range scaleStates {
		if recount := largest.states[i].recount.whole; recount > longest {
			longest, longestState = recount, state.name
		}
	}
	if 4*longest > recountBound {
		failures = append(failures, fmt.Sprintf("four times the longest whole recount at scale %s, %s in state %s, passes coverageRecountTimeout, %v",
			largest.scale.text, inMilliseconds(4*longest), longestState, recountBound))
	}

	builds := make([]string, 0, len(coverageWindowIndexes))
	for i, window := range coverageWindowIndexes {
		atScales := make([]string, len(points))
		for j, point := range points {
			atScales[j] = fmt.Sprintf("%s at scale %s (%s)", inMilliseconds(point.builds[i].took), point.scale.text, point.builds[i].sizeText)
		}
		builds = append(builds, window.index+" built in "+strings.Join(atScales, ", "))
	}
	var states, unfitStates []string
	slowest, slowestMultiple := "", math.Inf(1)
	for i, state := range scaleStates {
		a, b := first.states[i], second.states[i]
		t.Logf("state %s: scale %s (%d items, %d of %d pages all-visible) recount %s; scale %s (%d items, %d of %d pages all-visible) recount %s",
			state.name, first.scale.text, first.items, a.visible, a.pages, a.recount, second.scale.text, second.items, b.visible, b.pages, b.recount)
		summary := state.name + ": "
		if state.changeEmbedder {
			summary += fmt.Sprintf("%d and %d vectors dropped for %s, ", a.dropped, b.dropped, state.identity)
		}
		summary += fmt.Sprintf("statistics recording %.3f and %.3f of the pages all-visible, filtered count %s and %s against coverageStatementTimeout %v, whole recount %s and %s",
			a.share, b.share, inMilliseconds(a.filtered), inMilliseconds(b.filtered), coverageStatementTimeout, inMilliseconds(a.recount.whole), inMilliseconds(b.recount.whole))
		t1, t2 := float64(a.recount.whole), float64(b.recount.whole)
		if !(s2 > s1) || !(t2 > t1) {
			states = append(states, summary+", no fit: the whole recount does not grow")
			unfitStates = append(unfitStates, state.name)
			t.Logf("state %s: the whole recount does not grow from scale %s to scale %s (%s to %s over %d to %d items), so neither fit is defined",
				state.name, first.scale.text, second.scale.text, inMilliseconds(a.recount.whole), inMilliseconds(b.recount.whole), first.items, second.items)
			continue
		}
		linear := s1 + (line-t1)*(s2-s1)/(t2-t1)
		k := math.Log(t2/t1) / math.Log(s2/s1)
		power := s1 * math.Pow(line/t1, 1/k)
		smaller := math.Min(linear, power)
		multiple := smaller / oneX
		t.Logf("state %s: the whole recount reaches %v at %.0f items by the linear fit and at %.0f items by the power law (k = %.3f); "+
			"the smaller, %.0f items, is %.2f × the 1 × corpus's %.0f items (%s)", state.name, recountBound, linear, power, k, smaller, multiple, oneX, oneXFrom)
		states = append(states, fmt.Sprintf("%s, the whole recount reaches %v at %.0f items (linear) and %.0f items (power law, k = %.3f), %.2f x",
			summary, recountBound, linear, power, k, multiple))
		if multiple < slowestMultiple {
			slowest, slowestMultiple = state.name, multiple
		}
	}
	var fitted string
	switch {
	case slowest == "":
		fitted = "no fit is defined in any state"
	case len(unfitStates) > 0:
		fitted = fmt.Sprintf("no fit is defined in %s; of the others, %s is the slowest, its whole recount reaching %v at %.0f items, %.2f x the 1 x corpus's %.0f items",
			strings.Join(unfitStates, " and "), slowest, recountBound, slowestMultiple*oneX, slowestMultiple, oneX)
	default:
		fitted = fmt.Sprintf("the slowest state, %s, its whole recount reaching %v at %.0f items, %.2f x the 1 x corpus's %.0f items",
			slowest, recountBound, slowestMultiple*oneX, slowestMultiple, oneX)
	}
	verdict := "pass"
	if len(failures) > 0 {
		verdict = "FAIL"
	}
	fmt.Printf("coverage-scale: %s: scales %s, S %s with %d items; "+
		"longest whole recount at S %s in state %s, 4 x %s against coverageRecountTimeout %v; %s; %s; %s\n",
		verdict, strings.Join(scaleTexts(points), " and "), largest.scale.text, largest.items,
		inMilliseconds(longest), longestState, inMilliseconds(4*longest), recountBound, strings.Join(builds, "; "), strings.Join(states, "; "), fitted)
	for _, failure := range failures {
		t.Error(failure)
	}
}

func scaleTexts(points []coverageScalePoint) []string {
	texts := make([]string, len(points))
	for i, point := range points {
		texts[i] = point.scale.text
	}
	return texts
}
