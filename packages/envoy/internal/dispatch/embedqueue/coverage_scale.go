package embedqueue

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"math"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// These are the corpus's independent expectations at production scale. The SQL rounds each
// scaled count and cycles through sampled spec sizes.
const (
	coverageCorpusIssues   = 11151
	coverageCorpusVersions = 216414
	scaleMeasurementBound  = 3 * time.Hour
)

var coverageCorpusWindows = []struct {
	kind string
	rows int64
}{
	{"document_block", 738255},
	{"comment_block", 184555},
	{"message_block", 48386},
	{"ask_part", 12816},
}

var coverageCorpusSpecSizes = []int64{
	6568, 2203, 19057, 8454, 1661, 533, 4488, 1500, 1383, 2190,
	1692, 2015, 1687, 1972, 2873, 27483, 48689, 1123, 100033, 100970,
	3272, 29335, 3380, 5772, 22233, 6240, 8548, 4371, 10955, 8145,
}

type coverageScale struct {
	value float64
	text  string
}

type scaleState struct {
	name           string
	identity       string
	changeEmbedder bool
	prepare        []string
	lagging        bool
}

const changedEmbedderIdentity = "azure:example.services.ai.azure.com/embed-v-5-0"

// Each state starts from the one before it. Autovacuum stays off on embeddings so the
// visibility map and statistics change only where these statements change them.
var scaleStates = []scaleState{
	{name: "fresh", identity: configuredIdentity, prepare: []string{"vacuum (analyze) " + coverageScaleTables}},
	{name: "third", identity: configuredIdentity, prepare: []string{updateOneRowOfPages("where ((ctid::text::point)[0])::int % 3 = 0"), "analyze embeddings"}},
	{name: "all", identity: configuredIdentity, prepare: []string{updateOneRowOfPages(""), "analyze embeddings"}},
	{name: "stale", identity: configuredIdentity, lagging: true, prepare: []string{
		"vacuum embeddings",
		updateOneRowOfPages("where ((ctid::text::point)[0])::int % 2 = 0"),
		"analyze embeddings",
		updateOneRowOfPages("where ((ctid::text::point)[0])::int % 2 = 1"),
	}},
	{name: "embedder", identity: changedEmbedderIdentity, changeEmbedder: true},
	{name: "embedder-analyzed", identity: changedEmbedderIdentity, prepare: []string{"analyze embeddings"}},
}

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

type statePoint struct {
	dropped        int64
	visible, pages int64
	share          float64
	recount        countsRun
}

type coverageScalePoint struct {
	scale  coverageScale
	items  int64
	builds []windowIndexBuild
	fill   countsRun
	states []statePoint
}

// MeasureCoverageScale measures the fill, recount and index builds on disposable databases. It
// leaves a prepared copy of the largest corpus when serve is set, printing its name for the
// caller to measure Dispatch's two starts and drop the copy afterward.
func MeasureCoverageScale(ctx context.Context, databaseURL, rawScales, repoRoot string, serve bool) error {
	scales, err := parseCoverageScales(rawScales)
	if err != nil {
		return err
	}
	server, err := url.Parse(databaseURL)
	if err != nil || server.Opaque != "" || (server.Scheme != "postgres" && server.Scheme != "postgresql") {
		return errors.New("--database-url must be a PostgreSQL URL naming a server on which the command may create and drop databases")
	}
	adminConfig, err := pgx.ParseConfig(scaleDatabaseURL(*server, "postgres"))
	if err != nil {
		// A parse error can quote the supplied password.
		return errors.New("--database-url is not a valid PostgreSQL connection URL")
	}
	prose, err := repositoryProse(repoRoot)
	if err != nil {
		return fmt.Errorf("--repo-root must name the checkout that supplies docs/ and skills/: %w", err)
	}
	admin, err := pgx.ConnectConfig(ctx, adminConfig)
	if err != nil {
		return fmt.Errorf("connect to the postgres database on --database-url: %w", err)
	}
	defer func() { _ = admin.Close(context.Background()) }()

	largest := slices.MaxFunc(scales, func(a, b coverageScale) int { return cmp.Compare(a.value, b.value) })
	points := make([]coverageScalePoint, 0, len(scales))
	var failures error
	for _, scale := range scales {
		point, err := measureCoverageAtScale(ctx, admin, *server, scale, prose, serve && scale == largest)
		if err != nil {
			fmt.Printf("scale %s: %v\n", scale.text, err)
			failures = errors.Join(failures, fmt.Errorf("scale %s: %w", scale.text, err))
		}
		if len(point.states) == len(scaleStates) {
			points = append(points, point)
		}
		if ctx.Err() != nil {
			failures = errors.Join(failures, ctx.Err())
			break
		}
	}
	return judgeCoverageScale(scales, points, failures, coverageFillTimeout, coverageRecountTimeout)
}

func parseCoverageScales(raw string) ([]coverageScale, error) {
	if strings.TrimSpace(raw) == "" {
		raw = "1 2"
	}
	var scales []coverageScale
	for _, field := range strings.Fields(raw) {
		value, err := strconv.ParseFloat(field, 64)
		if err != nil || !(value > 0) || math.IsInf(value, 0) {
			return nil, fmt.Errorf("--scales names %q, which is no finite scale above 0", field)
		}
		if slices.ContainsFunc(scales, func(s coverageScale) bool { return s.value == value }) {
			return nil, fmt.Errorf("--scales names the scale %s twice", field)
		}
		scales = append(scales, coverageScale{value: value, text: strconv.FormatFloat(value, 'f', -1, 64)})
	}
	if len(scales) < 2 {
		return nil, errors.New("--scales must name at least two scales for the recount fit, for example '1 2'")
	}
	return scales, nil
}

func scaleDatabaseURL(server url.URL, database string) string {
	server.Path, server.RawPath = "/"+database, ""
	query := server.Query()
	query.Del("dbname")
	query.Del("database")
	server.RawQuery = query.Encode()
	return server.String()
}

func measureCoverageAtScale(ctx context.Context, admin *pgx.Conn, server url.URL, scale coverageScale, prose [][]any, serve bool) (point coverageScalePoint, err error) {
	var suffix [4]byte
	if _, err := rand.Read(suffix[:]); err != nil {
		return point, fmt.Errorf("random database name: %w", err)
	}
	name := "coverage_scale_" + strings.ReplaceAll(scale.text, ".", "_") + "_" + hex.EncodeToString(suffix[:])
	// Leave room for the name of the copy; PostgreSQL otherwise silently truncates an identifier.
	if len(name)+len("_serve") > 63 {
		return point, fmt.Errorf("--scales names %s, which makes a database name longer than PostgreSQL allows", scale.text)
	}
	if err := execCoverageSQL(ctx, admin, "create database "+name+" strategy file_copy"); err != nil {
		return point, err
	}
	defer func() { err = errors.Join(err, dropScaleDatabase(admin, name)) }()
	if err := prepareScaleDatabase(ctx, admin, name); err != nil {
		return point, err
	}
	databaseURL := scaleDatabaseURL(server, name)
	database, err := store.Open(ctx, databaseURL)
	if err != nil {
		return point, fmt.Errorf("open %s: %w", name, err)
	}
	defer database.Pool.Close()
	if err := database.Migrate(ctx); err != nil {
		return point, fmt.Errorf("migrate %s: %w", name, err)
	}
	if err := execCoverageSQL(ctx, database.Pool, `alter table embeddings set (autovacuum_enabled = false)`); err != nil {
		return point, err
	}
	started := time.Now()
	if err := loadCoverageCorpus(ctx, databaseURL, scale.text, prose); err != nil {
		return point, err
	}
	loaded := time.Since(started)
	if err := execCoverageSQL(ctx, database.Pool, "analyze "+coverageScaleTables); err != nil {
		return point, err
	}
	started = time.Now()
	var recorded int64
	if err := recordSources(ctx, database, &recorded); err != nil {
		return point, fmt.Errorf("record coverage sources: %w", err)
	}
	fmt.Printf("scale %s: corpus loaded in %v, %d issue sources recorded in %v\n",
		scale.text, loaded.Round(time.Millisecond), recorded, time.Since(started).Round(time.Millisecond))
	checks, err := checkCoverageCorpus(ctx, database, scale, recorded)
	if err != nil {
		return point, errors.Join(checks, err)
	}
	if serve {
		// No connection may use the template when PostgreSQL copies it.
		database.Pool.Close()
		if err := copyForServerStart(ctx, admin, server, name); err != nil {
			return point, errors.Join(checks, err)
		}
		database, err = store.Open(ctx, databaseURL)
		if err != nil {
			return point, errors.Join(checks, fmt.Errorf("open %s again once copied: %w", name, err))
		}
		defer database.Pool.Close()
	}

	point.scale = scale
	point.builds, err = rebuildWindowIndexes(ctx, database, "scale "+scale.text)
	if err != nil {
		return point, errors.Join(checks, err)
	}
	timer := &statementTimer{}
	config := database.Pool.Config()
	config.ConnConfig.Tracer = timer
	pool, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		return point, errors.Join(checks, fmt.Errorf("open the traced pool: %w", err))
	}
	timed := store.NewPool(pool)
	defer timed.Close()
	counts := CountsDeps{Store: &store.Store{Pool: timed}, fillBound: scaleMeasurementBound, recountBound: scaleMeasurementBound}
	point.fill, err = timeCountsRun(timer, "scale "+scale.text+": the fill", func() error { return counts.fill(ctx) })
	if err != nil {
		return point, errors.Join(checks, err)
	}
	fmt.Printf("scale %s: the fill took %s\n", scale.text, point.fill)
	point.states = make([]statePoint, 0, len(scaleStates))
	for i, state := range scaleStates {
		stage := "scale " + scale.text + ", state " + state.name
		measured, err := measureScaleState(ctx, database, counts, timer, state, stage)
		if err != nil {
			return point, errors.Join(checks, err)
		}
		_, heads, mismatches, err := compareCoverage(ctx, database, stage+", after the recount", state.identity)
		checks = errors.Join(checks, mismatches)
		if err != nil {
			return point, errors.Join(checks, err)
		}
		// Updating a page or dropping a vector does not change which items exist.
		if i == 0 {
			report := make([]string, 0, len(heads))
			for _, row := range heads {
				if row.indexed {
					point.items += row.items
				}
				report = append(report, row.String())
			}
			slices.Sort(report)
			fmt.Printf("scale %s: %d items; the report, kind by kind:\n  %s\n", scale.text, point.items, strings.Join(report, "\n  "))
		}
		point.states = append(point.states, measured)
	}
	recounts := make([]string, len(scaleStates))
	for i, state := range scaleStates {
		recounts[i] = "state " + state.name + " recount " + point.states[i].recount.String()
	}
	fmt.Printf("coverage-scale: scale %s, %d items: fill %s; %s\n", scale.text, point.items, point.fill, strings.Join(recounts, "; "))
	return point, checks
}

func measureScaleState(ctx context.Context, database *store.Store, counts CountsDeps, timer *statementTimer, state scaleState, stage string) (statePoint, error) {
	var measured statePoint
	if state.changeEmbedder {
		for _, kind := range coverageKinds {
			step := coverStep{&measured.dropped, dropForeignVectors, []any{kind, state.identity, coverageStatementRows}}
			if err := step.run(ctx, Deps{Store: database}, kind); err != nil {
				return measured, fmt.Errorf("%s: drop the vectors of %s another identity than %s made: %w", stage, kind, state.identity, err)
			}
		}
		fmt.Printf("%s: the identity step of %s dropped %d vectors another identity made\n", stage, state.identity, measured.dropped)
		if measured.dropped == 0 {
			return measured, fmt.Errorf("%s: the identity step of %s dropped no vector, so the state is no embedder change", stage, state.identity)
		}
	}
	for _, statement := range state.prepare {
		if err := execCoverageSQL(ctx, database.Pool, statement); err != nil {
			return measured, fmt.Errorf("%s: %w", stage, err)
		}
	}
	var size int64
	var sizeText string
	if err := database.Pool.QueryRow(ctx, `select relallvisible::bigint, relpages::bigint,
		pg_database_size(current_database()), pg_size_pretty(pg_database_size(current_database()))
		from pg_class where oid = 'embeddings'::regclass`).Scan(&measured.visible, &measured.pages, &size, &sizeText); err != nil {
		return measured, fmt.Errorf("%s: read embeddings' statistics: %w", stage, err)
	}
	if err := database.Pool.QueryRow(ctx, coverageVisibleShare).Scan(&measured.share); err != nil {
		return measured, fmt.Errorf("%s: read the share of embeddings the statistics record as all-visible: %w", stage, err)
	}
	fmt.Printf("%s: the statistics record %d of embeddings' %d pages all-visible, a share of %.3f; database %s (%d bytes)\n",
		stage, measured.visible, measured.pages, measured.share, sizeText, size)
	if state.lagging && measured.share < laggingVisibleShare {
		return measured, fmt.Errorf("%s: the statistics record %.3f of embeddings as all-visible with no page all-visible; the state needs at least %g (laggingVisibleShare)",
			stage, measured.share, laggingVisibleShare)
	}
	var err error
	measured.recount, err = timeCountsRun(timer, stage+": the recount", func() error { return counts.recount(ctx) })
	if err != nil {
		return measured, err
	}
	fmt.Printf("%s: the whole recount took %s\n", stage, measured.recount)
	return measured, nil
}

func rebuildWindowIndexes(ctx context.Context, database *store.Store, stage string) ([]windowIndexBuild, error) {
	// Vacuum sets the load's hint bits, so the first scan in an index build need not write them.
	if err := execCoverageSQL(ctx, database.Pool, `vacuum embeddings`); err != nil {
		return nil, err
	}
	builds := make([]windowIndexBuild, 0, len(coverageWindowIndexes))
	for _, window := range coverageWindowIndexes {
		migration, err := fs.ReadFile(store.Migrations(), "migrations/"+window.migration+".up.sql")
		if err != nil {
			return nil, fmt.Errorf("%s: read the migration that builds %s: %w", stage, window.index, err)
		}
		if err := execCoverageSQL(ctx, database.Pool, "drop index "+window.index); err != nil {
			return nil, err
		}
		started := time.Now()
		if _, err := database.Pool.Exec(ctx, string(migration), pgx.QueryExecModeExec); err != nil {
			return nil, fmt.Errorf("%s: build %s by %s: %w", stage, window.index, window.migration, err)
		}
		build := windowIndexBuild{index: window.index, took: time.Since(started)}
		if err := database.Pool.QueryRow(ctx, `select pg_relation_size($1::regclass), pg_size_pretty(pg_relation_size($1::regclass))`,
			window.index).Scan(&build.size, &build.sizeText); err != nil {
			return nil, fmt.Errorf("%s: read the size of %s: %w", stage, window.index, err)
		}
		fmt.Printf("%s: %s built by %s in %s, %s (%d bytes)\n", stage, window.index, window.migration, inMilliseconds(build.took), build.sizeText, build.size)
		builds = append(builds, build)
	}
	return builds, nil
}

func prepareScaleDatabase(ctx context.Context, admin *pgx.Conn, name string) error {
	// A vacuum must be able to see the load's commit as flushed, and production does not use JIT.
	if err := execCoverageSQL(ctx, admin, "alter database "+name+" set synchronous_commit = on"); err != nil {
		return err
	}
	return execCoverageSQL(ctx, admin, "alter database "+name+" set jit = off")
}

func dropScaleDatabase(admin *pgx.Conn, name string) error {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	if err := awaitNoSessionOn(ctx, admin, name); err != nil {
		return fmt.Errorf("wait to drop %s: %w", name, err)
	}
	return execCoverageSQL(ctx, admin, "drop database "+name)
}

func awaitNoSessionOn(ctx context.Context, admin *pgx.Conn, name string) error {
	wait, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	tick := time.NewTicker(50 * time.Millisecond)
	defer tick.Stop()
	for {
		var sessions int
		if err := admin.QueryRow(wait, `select count(*) from pg_stat_activity
			where datname = $1 and backend_type <> 'autovacuum worker'`, name).Scan(&sessions); err != nil {
			return fmt.Errorf("count the sessions connected to %s: %w", name, err)
		}
		if sessions == 0 {
			return nil
		}
		select {
		case <-wait.Done():
			return fmt.Errorf("%d sessions still connected to %s: %w", sessions, name, wait.Err())
		case <-tick.C:
		}
	}
}

// The copy models a first coverage deploy: no counts yet, but the document-search fill is
// already marked done and the corpus's pages are vacuumed as on a long-running database.
func copyForServerStart(ctx context.Context, admin *pgx.Conn, server url.URL, name string) (err error) {
	copied := name + "_serve"
	if err := awaitNoSessionOn(ctx, admin, name); err != nil {
		return fmt.Errorf("wait to copy %s: %w", name, err)
	}
	if err := execCoverageSQL(ctx, admin, "create database "+copied+" template "+name+" strategy file_copy"); err != nil {
		return err
	}
	defer func() {
		if err != nil {
			err = errors.Join(err, dropScaleDatabase(admin, copied))
		}
	}()
	if err := prepareScaleDatabase(ctx, admin, copied); err != nil {
		return err
	}
	conn, err := pgx.Connect(ctx, scaleDatabaseURL(server, copied))
	if err != nil {
		return fmt.Errorf("connect to %s: %w", copied, err)
	}
	defer func() { _ = conn.Close(context.Background()) }()
	started := time.Now()
	for _, statement := range []string{
		`set statement_timeout = 0`,
		`alter table embeddings reset (autovacuum_enabled)`,
		`update document_search_backfill set done = true`,
		"vacuum (analyze) " + coverageScaleTables,
	} {
		if err := execCoverageSQL(ctx, conn, statement); err != nil {
			return err
		}
	}
	fmt.Printf("coverage-scale-database: %s\n", copied)
	fmt.Printf("%s copied to %s, which is vacuumed and analyzed in %v and left for the server's start\n", name, copied, time.Since(started).Round(time.Millisecond))
	return nil
}

func execCoverageSQL(ctx context.Context, conn interface {
	Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
}, statement string) error {
	if _, err := conn.Exec(ctx, statement); err != nil {
		return fmt.Errorf("%s: %w", statement, err)
	}
	return nil
}

// checkCoverageCorpus keeps collecting corpus mismatches unless a query itself fails.
func checkCoverageCorpus(ctx context.Context, database *store.Store, scale coverageScale, recorded int64) (mismatches, err error) {
	count := func(statement string) (int64, error) {
		var got int64
		if err := database.Pool.QueryRow(ctx, statement).Scan(&got); err != nil {
			return 0, fmt.Errorf("%s: %w", statement, err)
		}
		return got, nil
	}
	check := func(rows, got int64, what string) error {
		var want int64
		if err := database.Pool.QueryRow(ctx, `select round($1::numeric * $2::numeric)::bigint`, rows, scale.text).Scan(&want); err != nil {
			return fmt.Errorf("scale %d rows: %w", rows, err)
		}
		if got != want {
			mismatches = errors.Join(mismatches, fmt.Errorf("the corpus holds %d %s, want %d", got, what, want))
		}
		return nil
	}
	issues, err := count(`select count(*) from issues`)
	if err != nil {
		return mismatches, err
	}
	versions, err := count(`select count(*) from artifact_versions`)
	if err != nil {
		return mismatches, err
	}
	if err := check(coverageCorpusIssues, issues, "issues"); err != nil {
		return mismatches, err
	}
	if err := check(coverageCorpusVersions, versions, "document versions"); err != nil {
		return mismatches, err
	}
	if recorded != issues {
		mismatches = errors.Join(mismatches, fmt.Errorf("the record step recorded %d issue sources, want one for each of the %d issues, whose rows all hold their current text", recorded, issues))
	}
	windows := make([]string, 0, len(coverageCorpusWindows))
	for _, kind := range coverageCorpusWindows {
		rows, err := count(`select count(*) from embeddings where kind = '` + kind.kind + `'`)
		if err != nil {
			return mismatches, err
		}
		if err := check(kind.rows, rows, kind.kind+" rows"); err != nil {
			return mismatches, err
		}
		windows = append(windows, fmt.Sprintf("%s %d", kind.kind, rows))
	}
	outsideASCII, err := count(`select count(*) from issues where ascii(title) not between 33 and 126`)
	if err != nil {
		return mismatches, err
	}
	rows, err := database.Pool.Query(ctx, `
		select i.number, coalesce(octet_length(v.markdown), 0), coalesce(starts_with(v.markdown, E'## Summary\n\n'), false)
		from issues i
		join artifacts a on a.issue_key = i.key and a.is_primary
		join lateral (
			select markdown from artifact_versions where artifact_id = a.id order by number desc limit 1
		) v on true
		order by i.number`)
	if err != nil {
		return mismatches, fmt.Errorf("read the specs' sizes: %w", err)
	}
	defer rows.Close()
	var specs, wrong int64
	for rows.Next() {
		var number, size int64
		var heading bool
		if err := rows.Scan(&number, &size, &heading); err != nil {
			return mismatches, fmt.Errorf("scan a spec's size: %w", err)
		}
		specs++
		if want := coverageCorpusSpecSizes[(number-1)%int64(len(coverageCorpusSpecSizes))]; size != want || !heading {
			wrong++
			if wrong <= 5 {
				mismatches = errors.Join(mismatches, fmt.Errorf("issue %d's latest spec is %d bytes (beginning `## Summary`: %t), want %d", number, size, heading, want))
			}
		}
	}
	if err := rows.Err(); err != nil {
		return mismatches, fmt.Errorf("read the specs' sizes: %w", err)
	}
	if specs != issues || wrong > 0 {
		mismatches = errors.Join(mismatches, fmt.Errorf("%d of %d issues have a latest spec, %d of them not of its sampled size or not beginning `## Summary`", specs, issues, wrong))
	}
	fmt.Printf("scale %s: %d issues (%d titled outside ASCII 33 to 126), %d document versions, window rows %s; %d latest specs of the sampled sizes\n",
		scale.text, issues, outsideASCII, versions, strings.Join(windows, ", "), specs-wrong)
	return mismatches, nil
}
