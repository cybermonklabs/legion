package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

// TestTheProbeProjectsHoldTheirCountsForEachReader writes PROBEA and PROBEB through a server built
// at the head via `loadgen copy -probe-projects -server <url>`, verifies their private visibility,
// access lists, P95 sizing, PROBEB marker coverage, and per-project counts apart from rec.Kinds,
// and calls every count query in K4 (copy.json) as both probe-a@probe.invalid and
// probe-ab@probe.invalid: every expectation matches what the head's routes answer where the head
// scopes or hides the other project, and where PROBEB contributes rows to a count, probe-a's
// expectation leaves them out and the head answers either it or, where the head leaks, it plus
// exactly PROBEB's contribution, so the probe's leak is the count's difference.
func TestTheProbeProjectsHoldTheirCountsForEachReader(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()

	// Seed a small public source project whose P95 issue size (~6 KiB) drives the probe P95 issues.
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

	// Start a server built at the head and run the -probe-projects step against it.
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

	// A run reads search only after seed-finish, which cluster.sh copy runs after -probe-projects:
	// the copy reset the search items fill, and the server refuses a search of the present
	// (503 SEARCH_ITEMS_NOT_FILLED) until its fill records itself done. The copy's Dispatch fills
	// at boot and its worker drains the queue the probe projects' writes filled; the test's server
	// runs neither, so the test runs both as that server does, then seed-finish's wait for them.
	if _, err := database.FillSearchItems(ctx); err != nil {
		t.Fatalf("fill search_items over the copy: %v", err)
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
	requireBootWorkSettled(t, ctx, database.Pool, "search_items_fill", "search_items_queue")

	// Re-read copy.json from disk to verify K4 serialization.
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

	// Both probe projects must be visibility = 'private', and access.Resolve must give probe-a
	// PROBEA (not PROBEB) and probe-ab both.
	for _, proj := range []string{probeProjectA, probeProjectB} {
		var vis string
		if err := database.Pool.QueryRow(ctx, `select visibility from projects where key = $1`, proj).Scan(&vis); err != nil {
			t.Fatalf("read visibility of %s: %v", proj, err)
		}
		if vis != model.ProjectPrivate {
			t.Errorf("project %s visibility = %q, want %q", proj, vis, model.ProjectPrivate)
		}
	}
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

	// Verify one issue in each probe project is sized to the clone's P95 issue bytes, and each
	// probe project has a multi-version document and counts recorded in rec.Probe.Counts.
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

	// Verify every text of PROBEB carries probeb<nonce>.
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

	// Index expected counts by (query, field, reader) so we can verify every query in K4 against
	// the live server built at the head.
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

	// At the head, most read routes do not yet filter private projects through
	// access.ProjectClause (issue_resolved_priority_test.go:18, api/asks.go:806-933,
	// api/priority_queries.go:468-492, api/references.go:1052-1062), so for probe-a@probe.invalid:
	// - PROBEA-scoped routes match exp.Count directly;
	// - the search count matches exp.Count too, though PROBEB holds hits of its word: the head
	//   holds every arm of a search to the projects its reader may read (api/search.go
	//   searchReadable, search_bm25.go searchBM25OwnerFilter);
	// - the other routes that include PROBEB leak PROBEB's exact contribution, answering
	//   probe-ab's count.
	// For probe-ab@probe.invalid, every single route must answer exp.Count exactly.
	var searchQuery string
	for _, rd := range probeReads(diskRec.Probe.Nonce) {
		if rd.Family == familySearch && len(rd.Fields) > 0 {
			searchQuery = rd.query()
		}
	}
	if searchQuery == "" {
		t.Fatal("the probe's inventory holds no search count read")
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
		if exp.Query == searchQuery {
			if exp.Count == abWant {
				t.Errorf("%s [%s]: copy.json expects %d for both readers, want PROBEB's hits in probe-ab's count alone", exp.Query, exp.Field, exp.Count)
			}
			if got != exp.Count {
				t.Errorf("%s [%s] as %s: server answered %d, copy.json expects %d (the head scopes search to the reader's projects)", exp.Query, exp.Field, exp.Reader, got, exp.Count)
			}
		} else if exp.Count == abWant {
			// PROBEA-only queries (or zero parked counts): head answers exact expected count.
			if got != exp.Count {
				t.Errorf("%s [%s] as %s: server answered %d, copy.json expects %d", exp.Query, exp.Field, exp.Reader, got, exp.Count)
			}
		} else {
			// PROBEB contributes rows to this count: probe-a's expectation leaves them out, and the
			// head answers it where it filters probe-a's read, or probe-ab's count where it leaks.
			if exp.Count > abWant {
				t.Errorf("%s [%s]: copy.json expects %d for probe-a, above probe-ab's %d", exp.Query, exp.Field, exp.Count, abWant)
			}
			if got != exp.Count && got != abWant {
				t.Errorf("%s [%s] as %s: server answered %d, neither copy.json's %d nor probe-ab's %d, so the leak is not PROBEB's whole contribution",
					exp.Query, exp.Field, exp.Reader, got, exp.Count, abWant)
			}
		}
	}

	// Verify CLI parsing for `loadgen copy -probe-projects -server <url> ...`.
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
