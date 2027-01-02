package main

import (
	"context"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

// TestTheProbeProjectsHoldTheirCountsForEachReader writes PROBEA and PROBEB through a server built
// at the head via `loadgen copy -probe-projects -server <url>`, verifies that the step leaves both
// public, makes them private with `loadgen copy -probe-visibility private`, verifies their access
// lists, P95 sizing, PROBEB marker coverage, and per-project counts apart from rec.Kinds, and calls
// every count query in K4 (copy.json), recorded while both were public, as both
// probe-a@probe.invalid and probe-ab@probe.invalid. Each query class has one count the head answers probe-a: copy.json's
// expectation, which leaves PROBEB's rows out, where the head holds the count to its reader
// (search, the open asks, the references), and probe-ab's count, PROBEB's rows included, where it
// holds none (the issue listing and the priorities read, sightUntilPrivate routes whose statements
// bind no viewer), so the probe's leak there is exactly PROBEB's contribution.
func TestTheProbeProjectsHoldTheirCountsForEachReader(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()

	t.Run("seed source", func(t *testing.T) {
		handler := newCopyTestServer(t, database)
		copyTestPost(t, handler, "/api/v1/projects", `{"key":"PUB","name":"Public source"}`)
		for i, title := range copySmallTitles {
			size := 400
			if i == len(copySmallTitles)-1 {
				size = 6000
			}
			spec := probeSpecText(title, size, nil, uint64(i+1))
			body, err := json.Marshal(map[string]any{"project": "PUB", "title": title, "spec": spec, "force": true})
			if err != nil {
				t.Fatal(err)
			}
			copyTestPost(t, handler, "/api/v1/issues", string(body))
		}
	})

	outDir := t.TempDir()
	copied, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), copyOptions{
		Multiple:        2,
		PrivateProjects: []string{},
		OutDir:          outDir,
		SkipMigrate:     true,
		RecoveryPoint:   time.Now().UTC(),
	})
	if err != nil {
		t.Fatalf("copyDatabase multiply: %v", err)
	}
	kindsBeforeProbe := slices.Clone(copied.Kinds)

	srv := httptest.NewServer(newCopyTestServer(t, database))
	defer srv.Close()

	rec, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), copyOptions{
		ProbeProjects: true,
		ProbeNonce:    "deadbeef1234",
		ServerURL:     srv.URL,
		OutDir:        outDir,
		HTTPClient:    srv.Client(),
	})
	if err != nil {
		t.Fatalf("copyDatabase -probe-projects: %v", err)
	}

	for {
		n, err := database.DrainSearchItemsQueue(ctx, versions.HeadForm)
		if err != nil {
			t.Fatalf("drain search_items_queue: %v", err)
		}
		if n == 0 {
			break
		}
	}
	requireBootWorkSettled(t, ctx, database.Pool, "search_items_queue")

	diskRec, err := readCopyRecordFile(outDir)
	if err != nil {
		t.Fatalf("readCopyRecordFile: %v", err)
	}
	if !slices.Equal(diskRec.Kinds, kindsBeforeProbe) {
		t.Errorf("copy.json kinds changed after -probe-projects: got %+v, want %+v (probe rows must stay apart)", diskRec.Kinds, kindsBeforeProbe)
	}
	if !slices.Equal(diskRec.Probe.Projects, []string{probeProjectA, probeProjectB}) {
		t.Fatalf("copy.json probe.projects = %v, want [%s %s]", diskRec.Probe.Projects, probeProjectA, probeProjectB)
	}
	if diskRec.Probe.Nonce != "deadbeef1234" {
		t.Fatalf("copy.json probe.nonce = %q, want deadbeef1234", diskRec.Probe.Nonce)
	}
	if len(diskRec.Probe.Readers) != 2 ||
		diskRec.Probe.Readers[0].Login != probeReaderA || !slices.Equal(diskRec.Probe.Readers[0].Projects, []string{probeProjectA}) ||
		diskRec.Probe.Readers[1].Login != probeReaderAB || !slices.Equal(diskRec.Probe.Readers[1].Projects, []string{probeProjectA, probeProjectB}) {
		t.Fatalf("copy.json probe.readers = %+v", diskRec.Probe.Readers)
	}

	requireProbeProjects(t, database, model.ProjectPublic)
	if _, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), copyOptions{CheckVisibility: model.ProjectPublic}); err != nil {
		t.Errorf("a copy whose probe projects were just written is refused as one that holds a private project: %v", err)
	}
	if _, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), copyOptions{ProbeVisibility: model.ProjectPrivate}); err != nil {
		t.Fatalf("copyDatabase -probe-visibility private: %v", err)
	}
	requireProbeProjects(t, database, model.ProjectPrivate)
	viewerA, err := access.Resolve(ctx, database.Pool, model.Actor{Kind: "user", ID: probeReaderA, Credential: &model.Credential{Scopes: model.Scopes}})
	if err != nil {
		t.Fatalf("access.Resolve(%s): %v", probeReaderA, err)
	}
	if !slices.Contains(viewerA.Sees, probeProjectA) || slices.Contains(viewerA.Sees, probeProjectB) {
		t.Errorf("%s sees %v, want %s and not %s", probeReaderA, viewerA.Sees, probeProjectA, probeProjectB)
	}
	viewerAB, err := access.Resolve(ctx, database.Pool, model.Actor{Kind: "user", ID: probeReaderAB, Credential: &model.Credential{Scopes: model.Scopes}})
	if err != nil {
		t.Fatalf("access.Resolve(%s): %v", probeReaderAB, err)
	}
	if !slices.Contains(viewerAB.Sees, probeProjectA) || !slices.Contains(viewerAB.Sees, probeProjectB) {
		t.Errorf("%s sees %v, want both %s and %s", probeReaderAB, viewerAB.Sees, probeProjectA, probeProjectB)
	}

	wantP95 := copied.Census.Sizes.Clone.IssueBytes.P95
	for _, proj := range []string{probeProjectA, probeProjectB} {
		var maxBytes int64
		if err := database.Pool.QueryRow(ctx, `
			with latest_docs as (
				select distinct on (v.artifact_id) a.issue_key, octet_length(coalesce(v.markdown, ''))::bigint as bytes
				from artifact_versions v join artifacts a on a.id = v.artifact_id
				where a.project_key = $1 and a.issue_key is not null
				order by v.artifact_id, v.number desc
			)
			select max(
				octet_length(i.title)
				+ coalesce((select sum(bytes) from latest_docs d where d.issue_key = i.key), 0)
				+ coalesce((select sum(octet_length(body)) from comments c where c.issue_key = i.key), 0)
				+ coalesce((select sum(octet_length(question)) from asks k where k.issue_key = i.key), 0)
			)
			from issues i where i.project_key = $1
		`, proj).Scan(&maxBytes); err != nil {
			t.Fatalf("measure max issue bytes for %s: %v", proj, err)
		}
		if float64(maxBytes) < wantP95*0.85 || float64(maxBytes) > wantP95*1.25 {
			t.Errorf("%s largest issue bytes = %d, want near clone P95 %.0f", proj, maxBytes, wantP95)
		}
		var maxVersions int
		if err := database.Pool.QueryRow(ctx, `
			select max(cnt) from (
				select count(*) as cnt from artifact_versions v join artifacts a on a.id = v.artifact_id
				where a.project_key = $1 group by v.artifact_id
			) s
		`, proj).Scan(&maxVersions); err != nil {
			t.Fatalf("measure max doc versions for %s: %v", proj, err)
		}
		if maxVersions < 2 {
			t.Errorf("%s max versions per document = %d, want >= 2", proj, maxVersions)
		}
	}

	markerB := probeMarkerPrefix + rec.Probe.Nonce
	for _, check := range []struct {
		name string
		sql  string
	}{
		{"issues.title", `select count(*) from issues where project_key = $1 and position($2 in title) = 0`},
		{"artifact_versions.markdown", `select count(*) from artifact_versions v join artifacts a on a.id = v.artifact_id where a.project_key = $1 and position($2 in coalesce(v.markdown, '')) = 0`},
		{"comments.body", `select count(*) from comments c join issues i on i.key = c.issue_key where i.project_key = $1 and position($2 in c.body) = 0`},
		{"asks.question", `select count(*) from asks k join issues i on i.key = k.issue_key where i.project_key = $1 and position($2 in k.question) = 0`},
	} {
		var missing int
		if err := database.Pool.QueryRow(ctx, check.sql, probeProjectB, markerB).Scan(&missing); err != nil {
			t.Fatalf("check %s marker: %v", check.name, err)
		}
		if missing != 0 {
			t.Errorf("%s in %s has %d rows missing marker %q", check.name, probeProjectB, missing, markerB)
		}
	}

	type qKey struct{ query, field, reader string }
	expByKey := map[qKey]int64{}
	for _, exp := range diskRec.Probe.Expected {
		expByKey[qKey{exp.Query, exp.Field, exp.Reader}] = exp.Count
	}
	if len(diskRec.Probe.Expected) != 18 {
		t.Fatalf("copy.json holds %d probe expectations, want 18 (9 query/field pairs x 2 readers)", len(diskRec.Probe.Expected))
	}

	readField := func(query, field, reader string) int64 {
		t.Helper()
		method, path, ok := strings.Cut(query, " ")
		if !ok {
			t.Fatalf("malformed probe query %q", query)
		}
		req, err := http.NewRequestWithContext(ctx, method, srv.URL+path, nil)
		if err != nil {
			t.Fatalf("build request %s: %v", query, err)
		}
		req.Header.Set("X-Dispatch-User", reader)
		resp, err := srv.Client().Do(req)
		if err != nil {
			t.Fatalf("send %s as %s: %v", query, reader, err)
		}
		defer func() { _ = resp.Body.Close() }()
		body, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatalf("read %s as %s: %v", query, reader, err)
		}
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("%s as %s answered %d: %s", query, reader, resp.StatusCode, string(body))
		}
		var doc map[string]any
		if err := json.Unmarshal(body, &doc); err != nil {
			t.Fatalf("decode %s as %s: %v", query, reader, err)
		}
		switch field {
		case "total":
			v, ok := doc["total"].(float64)
			if !ok {
				t.Fatalf("%s missing numeric total: %s", query, string(body))
			}
			return int64(v)
		case "count":
			v, ok := doc["count"].(float64)
			if !ok {
				t.Fatalf("%s missing numeric count: %s", query, string(body))
			}
			return int64(v)
		case "work_under_no_priority.count":
			obj, _ := doc["work_under_no_priority"].(map[string]any)
			v, ok := obj["count"].(float64)
			if !ok {
				t.Fatalf("%s missing work_under_no_priority.count: %s", query, string(body))
			}
			return int64(v)
		case "priority_work_parked.count":
			obj, _ := doc["priority_work_parked"].(map[string]any)
			v, ok := obj["count"].(float64)
			if !ok {
				t.Fatalf("%s missing priority_work_parked.count: %s", query, string(body))
			}
			return int64(v)
		case "linked_from":
			arr, ok := doc["linked_from"].([]any)
			if !ok {
				t.Fatalf("%s missing linked_from array: %s", query, string(body))
			}
			return int64(len(arr))
		default:
			t.Fatalf("unexpected probe field %q", field)
			return 0
		}
	}

	var searchQuery string
	unheld := map[string]bool{}
	for _, rd := range probeReads(diskRec.Probe.Nonce) {
		if rd.Family == familySearch && len(rd.Fields) > 0 {
			searchQuery = rd.query()
		}
		if strings.HasPrefix(rd.Path, "/api/v1/issues?") || strings.HasPrefix(rd.Path, "/api/v1/priorities?") {
			unheld[rd.query()] = true
		}
	}
	if searchQuery == "" || len(unheld) != 3 {
		t.Fatalf("the probe's inventory holds the search count read %q and %d reads of the issue listing and the priorities, want one and 3", searchQuery, len(unheld))
	}
	for _, exp := range diskRec.Probe.Expected {
		got := readField(exp.Query, exp.Field, exp.Reader)
		if exp.Reader == probeReaderAB {
			if got != exp.Count {
				t.Errorf("%s [%s] as %s: server answered %d, copy.json expects %d", exp.Query, exp.Field, exp.Reader, got, exp.Count)
			}
			continue
		}
		abWant := expByKey[qKey{exp.Query, exp.Field, probeReaderAB}]
		if exp.Query == searchQuery && exp.Count == abWant {
			t.Errorf("%s [%s]: copy.json expects %d for both readers, want PROBEB's hits in probe-ab's count alone", exp.Query, exp.Field, exp.Count)
		}
		if exp.Count > abWant {
			t.Errorf("%s [%s]: copy.json expects %d for probe-a, above probe-ab's %d", exp.Query, exp.Field, exp.Count, abWant)
		}
		want, held := exp.Count, "the head holds the count to its reader"
		if unheld[exp.Query] {
			want, held = abWant, "the head holds no row of the route to its reader, so the count holds PROBEB's rows"
		}
		if got != want {
			t.Errorf("%s [%s] as %s: server answered %d, want %d (%s; copy.json expects %d, probe-ab %d)",
				exp.Query, exp.Field, exp.Reader, got, want, held, exp.Count, abWant)
		}
	}

	dsnPath := filepath.Join(outDir, "dsn")
	if err := os.WriteFile(dsnPath, []byte("postgres://user@127.0.0.1:5432/dispatch?sslmode=disable\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, cliOpts, err := parseCopyCLI([]string{
		"-dsn-file", dsnPath,
		"-target", "incluster",
		"-namespace", "loadtest-ns",
		"-probe-projects",
		"-server", srv.URL,
		"-out", outDir,
	})
	if err != nil {
		t.Fatalf("parseCopyCLI -probe-projects: %v", err)
	}
	if !cliOpts.ProbeProjects || cliOpts.ServerURL != srv.URL || cliOpts.OutDir != outDir {
		t.Fatalf("parseCopyCLI -probe-projects opts = %+v", cliOpts)
	}
	if _, _, err := parseCopyCLI([]string{
		"-dsn-file", dsnPath,
		"-target", "incluster",
		"-namespace", "loadtest-ns",
		"-probe-projects",
		"-out", outDir,
	}); err == nil || !strings.Contains(err.Error(), "-server") {
		t.Fatalf("parseCopyCLI -probe-projects without -server: err=%v, want refusal naming -server", err)
	}
}

func requireProbeProjects(t *testing.T, database *store.Store, visibility string) {
	t.Helper()
	const held = `select p.key || ' ' || p.visibility || ' ' || p.owner || ' ' || string_agg(a.principal, ' ' order by a.principal collate "C")
		from projects p join project_access a on a.project_key = p.key where p.key in ($1, $2) group by p.key order by p.key`
	rows, err := database.Pool.Query(t.Context(), held, probeProjectA, probeProjectB)
	if err != nil {
		t.Fatal(err)
	}
	got, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		strings.Join([]string{probeProjectA, visibility, probeReaderAB, probeReaderA, probeReaderAB}, " "),
		strings.Join([]string{probeProjectB, visibility, probeReaderAB, probeReaderAB}, " "),
	}
	if !slices.Equal(got, want) {
		t.Errorf("the probe projects (key, visibility, owner, access list) are %q, want %q", got, want)
	}
}

func TestTheProbeProjectsSwitchBothWaysAndEachWindowsCheckReadsTheSwitch(t *testing.T) {
	t.Parallel()
	database, _, _ := newProbeServer(t)
	ctx := t.Context()
	target := newStoreTestCopyTarget(t, database)
	for _, visibility := range []string{model.ProjectPublic, model.ProjectPublic, model.ProjectPrivate, model.ProjectPrivate, model.ProjectPublic} {
		var printed strings.Builder
		if err := switchProbeProjects(ctx, database.Pool, visibility, log.New(&printed, "", 0)); err != nil {
			t.Fatalf("switch to %s: %v", visibility, err)
		}
		if want := "PROBEA is " + visibility + ", PROBEB is " + visibility + "\n"; printed.String() != want {
			t.Errorf("the switch to %s printed %q, want %q", visibility, &printed, want)
		}
		requireProbeProjects(t, database, visibility)
		for _, want := range model.ProjectVisibilities {
			_, err := copyDatabase(ctx, target, copyOptions{CheckVisibility: want})
			if want == visibility {
				if err != nil {
					t.Errorf("with both probe projects %s, -check-visibility %s refused: %v", visibility, want, err)
				}
				continue
			}
			if err == nil || !strings.Contains(err.Error(), "PROBEA, PROBEB") || !strings.Contains(err.Error(), "-probe-visibility "+want) {
				t.Errorf("with both probe projects %s, -check-visibility %s answered %v, want a refusal naming both and the switch", visibility, want, err)
			}
		}
	}
}

func TestACopyThatHoldsAnotherPrivateProjectOrALimitedMemberIsRefused(t *testing.T) {
	t.Parallel()
	database, _, _ := newProbeServer(t)
	ctx := t.Context()
	target := newStoreTestCopyTarget(t, database)
	exec := func(stmt string, args ...any) {
		t.Helper()
		if _, err := database.Pool.Exec(ctx, stmt, args...); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
	check := func() error {
		_, err := copyDatabase(ctx, target, copyOptions{CheckVisibility: model.ProjectPublic})
		return err
	}
	exec(`insert into projects (key, name, default_assignee, visibility) values ('THIRD', 'Third', 'alice', 'private'), ('OPEN', 'Open', 'alice', 'public')`)
	if _, err := copyDatabase(ctx, target, copyOptions{ProbeVisibility: model.ProjectPublic}); err != nil {
		t.Fatal(err)
	}
	if err := check(); err == nil || !strings.Contains(err.Error(), "private projects: THIRD") || strings.Contains(err.Error(), "OPEN") {
		t.Errorf("a copy whose one private project is THIRD answered %v, want a refusal naming THIRD alone", err)
	} else if strings.Contains(err.Error(), "switch") {
		t.Errorf("a private project with no switch answered %v, want no word of a switch", err)
	}
	const switches = `insert into project_privacy_preparations (project_key, revision, state, asked_by, asked_at) values `
	exec(switches + `('THIRD', 1, 'committed', 'alice', now()), ('OPEN', 1, 'preparing', 'alice', now()), ('OPEN', 2, 'cancelled', 'alice', now())`)
	if err := check(); err == nil || !strings.Contains(err.Error(), "(private projects: THIRD; projects whose switch to private stands: THIRD)") {
		t.Errorf("a copy whose private project has a standing switch answered %v, want a refusal naming THIRD for both", err)
	}
	exec(`update projects set visibility = 'public' where key = 'THIRD'`)
	if err := check(); err == nil || !strings.Contains(err.Error(), "(projects whose switch to private stands: THIRD)") || !strings.Contains(err.Error(), "project_privacy_preparations") {
		t.Errorf("a copy whose one hidden project is public with a standing switch answered %v, want a refusal naming THIRD and the table that ends the switch", err)
	}
	exec(switches + `('THIRD', 2, 'cancelled', 'alice', now())`)
	if err := check(); err != nil {
		t.Errorf("a copy with no private project and no limited member is refused: %v", err)
	}
	if _, err := copyDatabase(ctx, target, copyOptions{ProbeVisibility: model.ProjectPrivate}); err != nil {
		t.Fatal(err)
	}
	var others []string
	if err := database.Pool.QueryRow(ctx, `select array_agg(key || ' ' || visibility order by key) from projects where key in ('THIRD', 'OPEN')`).Scan(&others); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(others, []string{"OPEN public", "THIRD public"}) {
		t.Errorf("the switch of the probe projects left the others %v, want both public", others)
	}
	exec(switches + `('PROBEA', 1, 'committed', 'dispatch-private-projects', now()), ('PROBEB', 1, 'committed', 'alice', now()), ('PROBEB', 2, 'cancelled', 'alice', now())`)
	if _, err := copyDatabase(ctx, target, copyOptions{ProbeVisibility: model.ProjectPublic}); err != nil {
		t.Fatal(err)
	}
	if err := check(); err != nil {
		t.Errorf("a copy whose probe projects are public again after a switch to private is refused: %v", err)
	}
	var ended []string
	if err := database.Pool.QueryRow(ctx, `select array_agg(project_key || ' ' || rows || ' ' || state order by project_key) from (
		select distinct on (project_key) project_key, state, count(*) over (partition by project_key) as rows
		from project_privacy_preparations where project_key like 'PROBE%' order by project_key, revision desc) newest`).Scan(&ended); err != nil {
		t.Fatal(err)
	}
	if want := []string{"PROBEA 2 cancelled", "PROBEB 2 cancelled"}; !slices.Equal(ended, want) {
		t.Errorf("the switch of the probe projects to public left their switches to private %v, want %v", ended, want)
	}
	exec(`insert into people (email, member_kind) values ('outside@example.com', $1)`, string(model.MemberRestricted))
	if err := check(); err == nil || !strings.Contains(err.Error(), "limited members: 1") || strings.Contains(err.Error(), "outside@example.com") {
		t.Errorf("a copy with one limited member answered %v, want a refusal that counts and does not name the member", err)
	}
}

func TestACopyThatLacksAProbeProjectIsNotSwitched(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := t.Context()
	if _, err := database.Pool.Exec(ctx, `insert into projects (key, name, default_assignee) values ('PROBEA', 'Probe Project A', 'alice')`); err != nil {
		t.Fatal(err)
	}
	target := newStoreTestCopyTarget(t, database)
	for name, opts := range map[string]copyOptions{"-probe-visibility": {ProbeVisibility: model.ProjectPrivate}, "-check-visibility": {CheckVisibility: model.ProjectPrivate}} {
		if _, err := copyDatabase(ctx, target, opts); err == nil || !strings.Contains(err.Error(), "PROBEB") {
			t.Errorf("%s private on a copy with no PROBEB answered %v, want a refusal naming it", name, err)
		}
	}
	var visibility string
	if err := database.Pool.QueryRow(ctx, `select visibility from projects where key = 'PROBEA'`).Scan(&visibility); err != nil {
		t.Fatal(err)
	}
	if visibility != model.ProjectPublic {
		t.Errorf("the refused switch left PROBEA %s, want it unchanged, public", visibility)
	}
}

func TestTheVisibilityModesOfCopyTakePrivateOrPublicAlone(t *testing.T) {
	t.Parallel()
	dsnPath := filepath.Join(t.TempDir(), "dsn")
	if err := os.WriteFile(dsnPath, []byte("postgres://user@10.9.8.7:5432/dispatch?sslmode=disable\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, kind := range [][]string{
		{"-target", "incluster", "-namespace", "loadtest-ns"},
		{"-target", "cloudsql", "-instance", "scratch-1", "-instance-prefix", "scratch-", "-prod-address", "10.0.0.1"},
	} {
		parse := func(args ...string) (copyOptions, error) {
			_, opts, err := parseCopyCLI(slices.Concat([]string{"-dsn-file", dsnPath}, kind, args))
			return opts, err
		}
		if opts, err := parse("-probe-visibility", "private"); err != nil || opts.ProbeVisibility != model.ProjectPrivate {
			t.Errorf("%v -probe-visibility private gave %+v, %v", kind, opts, err)
		}
		if opts, err := parse("-check-visibility", "public"); err != nil || opts.CheckVisibility != model.ProjectPublic {
			t.Errorf("%v -check-visibility public gave %+v, %v", kind, opts, err)
		}
		for _, flag := range []string{"-probe-visibility", "-check-visibility"} {
			if _, err := parse(flag, "hidden"); err == nil || !strings.Contains(err.Error(), flag+" \"hidden\" is neither private nor public") {
				t.Errorf("%v %s hidden answered %v, want a refusal naming the two values", kind, flag, err)
			}
		}
		if _, err := parse("-probe-visibility", "private", "-check-visibility", "private"); err == nil || !strings.Contains(err.Error(), "pass at most one of") {
			t.Errorf("%v with both visibility modes answered %v, want a refusal", kind, err)
		}
	}
}
