package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestCopyCensusCountsAndWriteTargetsExact verifies every census count, project/status breakdown,
// search coverage window count, size distribution, age band, named-day write_targets (through
// Dispatch's own coalesce(e.project_key, i.project_key, ar.project_key) join), and
// census-<recovery point>.md rendering against exact hand-computed expectations.
func TestCopyCensusCountsAndWriteTargetsExact(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	handler := newCopyTestServer(t, database)

	// Create two projects: ACME (public) and PRIV (private).
	copyTestPost(t, handler, "/api/v1/projects", `{"key":"ACME","name":"Acme Public"}`)
	copyTestPost(t, handler, "/api/v1/projects", `{"key":"PRIV","name":"Private Project"}`)
	if _, err := database.Pool.Exec(ctx, `update projects set visibility = 'private' where key = 'PRIV'`); err != nil {
		t.Fatalf("mark PRIV private: %v", err)
	}

	// Create 9 issues in ACME and 1 issue in PRIV (90/10 split for write_targets!) through the
	// real server API, so issue.created events carry only issue_key (no project_key) as in production.
	titles := []string{
		"Harbor bridge telemetry",
		"Glacier routing ledger",
		"Orchard scheduler cache",
		"Lantern index compaction",
		"Compass queue backpressure",
		"Ferry socket reconnect",
		"Quarry replica snapshot",
		"Meadow parser budget",
		"Beacon metrics histogram",
	}
	var acmeKeys []string
	for i, title := range titles {
		spec := fmt.Sprintf("Spec text for %s.", title)
		if i == 0 {
			spec = "Primary spec referencing dispatch://PRIV-1."
		}
		raw := copyTestPost(t, handler, "/api/v1/issues", fmt.Sprintf(`{"project":"ACME","title":%q,"spec":%q}`, title, spec))
		var resp struct {
			Key string `json:"key"`
		}
		if err := json.Unmarshal(raw, &resp); err != nil {
			t.Fatal(err)
		}
		acmeKeys = append(acmeKeys, resp.Key)
	}
	rawPriv := copyTestPost(t, handler, "/api/v1/issues", `{"project":"PRIV","title":"Private issue 1","spec":"Private spec body."}`)
	var privIssue struct {
		Key string `json:"key"`
	}
	if err := json.Unmarshal(rawPriv, &privIssue); err != nil {
		t.Fatal(err)
	}

	// Move two ACME issues to done so project/status counts have multiple statuses.
	if _, err := database.Pool.Exec(ctx, `update issues set status = 'done' where key in ($1, $2)`, acmeKeys[7], acmeKeys[8]); err != nil {
		t.Fatalf("update statuses: %v", err)
	}

	// Add a comment, an ask, a verification doc + check result, and stored sessions.
	copyTestPost(t, handler, "/api/v1/issues/"+acmeKeys[0]+"/comments", `{"body":"Comment citing dispatch://PRIV-1."}`)
	copyTestPost(t, handler, "/api/v1/issues/"+acmeKeys[0]+"/asks", `{"question":"Ship census?","urgency":"low","options":[{"label":"Yes","description":"Ship"}]}`)
	copyTestPost(t, handler, "/api/v1/issues/"+acmeKeys[0]+"/artifacts", `{"name":"verification.md","content":":::check{#k1 surface=\"cli\" run=\"go test ./...\" negative_control=\"Break it.\"}\nCheck passes.\n:::\n"}`)
	copyTestPost(t, handler, "/api/v1/issues/"+acmeKeys[0]+"/results", `{"check":"k1","surface":"cli","run":"go test ./...","observed":"PASS","commit":"0123456789abcdef0123456789abcdef01234567","negative_control":"FAIL when broken","verdict":"pass"}`)

	// Plant 2 session_titles and 1 session_owners row, plus 2 embeddings window rows.
	if _, err := database.Pool.Exec(ctx, `
		insert into session_titles (session_id, title, titled_at) values ('ses-1', 'Alpha session', now()), ('ses-2', 'Beta session', now());
		insert into session_owners (session_id, login, first_at) values ('ses-1', 'alice', now());
		insert into embeddings (kind, id, text_snapshot, content_hash, project_key)
		values ('document_block', 'doc-win-1', 'non empty block text', 'h1', 'ACME'),
		       ('comment_block', 'com-win-1', 'non empty comment text', 'h2', 'ACME');
	`); err != nil {
		t.Fatalf("seed sessions and embeddings: %v", err)
	}

	// Pin timestamps cleanly around a fixed recovery point so age bands and the named day window
	// are 100% deterministic.
	recoveryPoint := time.Date(2026, 12, 1, 4, 0, 0, 0, time.UTC)
	dayFrom := time.Date(2026, 11, 30, 4, 0, 0, 0, time.UTC)
	dayTo := recoveryPoint

	// Put all events created so far into the named day [dayFrom, dayTo), and insert one older
	// issue.created event before dayFrom that MUST NOT be counted in write_targets.
	inDayAt := time.Date(2026, 11, 30, 12, 30, 0, 0, time.UTC)
	beforeDayAt := time.Date(2026, 11, 20, 12, 0, 0, 0, time.UTC)
	if _, err := database.Pool.Exec(ctx, `update events set created_at = $1`, inDayAt); err != nil {
		t.Fatalf("set event created_at: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `
		insert into events (issue_key, seq, type, actor, payload, notify, created_at)
		values ($1, 999, 'issue.created', '{"kind":"user","id":"alice"}'::jsonb, '{}'::jsonb, false, $2)
	`, acmeKeys[0], beforeDayAt); err != nil {
		t.Fatalf("insert out-of-window event: %v", err)
	}

	// Set issue ages across distinct bands: 5 issues < 1d, 3 issues 1-7d, 1 issue 7-30d, 1 issue >= 365d.
	for idx, key := range append(acmeKeys, privIssue.Key) {
		var age time.Duration
		switch {
		case idx < 5:
			age = 6 * time.Hour // < 1d
		case idx < 8:
			age = 3 * 24 * time.Hour // 1-7d
		case idx == 8:
			age = 15 * 24 * time.Hour // 7-30d
		default:
			age = 400 * 24 * time.Hour // >= 365d
		}
		if _, err := database.Pool.Exec(ctx, `update issues set created_at = $2 where key = $1`, key, recoveryPoint.Add(-age)); err != nil {
			t.Fatalf("set issue created_at: %v", err)
		}
	}

	// Read exact event count before copy runs so we compare against the exact DB population.
	var wantEvents int64
	if err := database.Pool.QueryRow(ctx, `select count(*)::bigint from events`).Scan(&wantEvents); err != nil {
		t.Fatal(err)
	}

	outDir := t.TempDir()
	rec, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), copyOptions{
		Multiple:         1,
		PrivateProjects:  []string{},
		OutDir:           outDir,
		RecoveryPoint:    recoveryPoint,
		WriteTargetsFrom: dayFrom,
		WriteTargetsTo:   dayTo,
		SkipMigrate:      true,
	})
	if err != nil {
		t.Fatalf("copyDatabase: %v", err)
	}

	// Assert exact kind counts.
	gotKinds := map[string]int64{}
	for _, k := range rec.Kinds {
		gotKinds[k.Kind] = k.Clone
	}
	wantKinds := map[string]int64{
		copyKindIssues:           10,
		copyKindDocuments:        11, // 10 primary specs + 1 verification.md
		copyKindDocumentVersions: 11,
		copyKindComments:         1,
		copyKindEvents:           wantEvents,
		copyKindAsks:             1,
		copyKindResults:          1,
		copyKindSessionTitles:    2,
		copyKindSessionOwners:    1,
	}
	for kind, want := range wantKinds {
		if gotKinds[kind] != want {
			t.Errorf("census kind %q = %d, want exact %d", kind, gotKinds[kind], want)
		}
	}

	// Assert exact issues by project and status (private projects included).
	gotProjStatus := map[string]int64{}
	for _, ps := range rec.Census.IssuesByProjectStatus {
		gotProjStatus[ps.Project+"/"+ps.Status] = ps.Clone
	}
	if gotProjStatus["ACME/triage"] != 7 || gotProjStatus["ACME/done"] != 2 || gotProjStatus["PRIV/triage"] != 1 {
		t.Errorf("issues_by_project_status = %+v, want ACME/triage=7 ACME/done=2 PRIV/triage=1", gotProjStatus)
	}

	// Assert exact search coverage window counts.
	gotSearch := map[string]int64{}
	for _, sw := range rec.Census.SearchWindows {
		gotSearch[sw.Kind] = sw.Clone
	}
	if gotSearch["issue"] != 10 || gotSearch["document_block"] != 1 || gotSearch["comment_block"] != 1 || gotSearch["message_block"] != 0 || gotSearch["ask_part"] != 0 {
		t.Errorf("search_windows = %+v, want issue=10 document_block=1 comment_block=1 message_block=0 ask_part=0", gotSearch)
	}

	// Assert exact age band counts summing to 10.
	gotBands := map[int]int64{}
	var bandSum int64
	for _, b := range rec.Census.Sizes.Clone.AgeBands {
		gotBands[b.BelowDays] = b.Count
		bandSum += b.Count
	}
	if bandSum != 10 || gotBands[1] != 5 || gotBands[7] != 3 || gotBands[30] != 1 || gotBands[90] != 0 || gotBands[365] != 0 || gotBands[0] != 1 {
		t.Errorf("age_bands = %+v (sum=%d), want <1d:5, <7d:3, <30d:1, <90d:0, <365d:0, >=365d:1", gotBands, bandSum)
	}

	// Assert exact distribution counts and backlinks (PRIV-1 was cited twice: spec + comment).
	if rec.Census.Sizes.Clone.IssueBytes.Count != 10 {
		t.Errorf("issue_bytes.count = %d, want 10", rec.Census.Sizes.Clone.IssueBytes.Count)
	}
	if rec.Census.Sizes.Clone.VersionsPerDocument.Count != 11 || rec.Census.Sizes.Clone.VersionsPerDocument.Max != 1 {
		t.Errorf("versions_per_document = %+v, want count=11 max=1", rec.Census.Sizes.Clone.VersionsPerDocument)
	}
	if rec.Census.Sizes.Clone.BacklinksPerIssue.Count != 10 || rec.Census.Sizes.Clone.BacklinksPerIssue.Max < 1 {
		t.Errorf("backlinks_per_issue = %+v, want count=10 max>=1", rec.Census.Sizes.Clone.BacklinksPerIssue)
	}

	// Assert exact write_targets for issue.created: 9 in ACME, 1 in PRIV (out-of-window event excluded).
	wtMap := map[string]int64{}
	for _, wt := range rec.WriteTargets.Targets {
		wtMap[wt.EventType+"/"+wt.Project] = wt.Count
	}
	if wtMap["issue.created/ACME"] != 9 || wtMap["issue.created/PRIV"] != 1 {
		t.Errorf("write_targets issue.created = ACME:%d PRIV:%d, want exact 9 and 1 (all=%+v)",
			wtMap["issue.created/ACME"], wtMap["issue.created/PRIV"], rec.WriteTargets.Targets)
	}

	// Verify copy.json and census-<recovery point>.md were written cleanly.
	copyJSONBytes, err := os.ReadFile(filepath.Join(outDir, copyRecordFile))
	if err != nil {
		t.Fatalf("read copy.json: %v", err)
	}
	var decoded copyRecord
	if err := json.Unmarshal(copyJSONBytes, &decoded); err != nil {
		t.Fatalf("unmarshal copy.json: %v", err)
	}
	if decoded.Schema != copySchema {
		t.Errorf("copy.json schema = %d, want %d", decoded.Schema, copySchema)
	}

	censusMDPath := filepath.Join(outDir, censusMarkdownFilename(recoveryPoint))
	mdBytes, err := os.ReadFile(censusMDPath)
	if err != nil {
		t.Fatalf("read %s: %v", censusMDPath, err)
	}
	md := string(mdBytes)
	for _, wantSubstr := range []string{"# Dispatch Clone Census", "## Item Counts (R1)", "## Write Targets", "`ACME`", "`PRIV`"} {
		if !strings.Contains(md, wantSubstr) {
			t.Errorf("census markdown missing %q", wantSubstr)
		}
	}
}

// TestASetHeldThreeTimesKeepsItsQuantiles measures sizes of which one is far above the rest, and
// the same sizes each three times, as a copy at m = 3 holds its clone's: checkCopySizes holds the
// copy's quantiles to the clone's, so the two must measure the same quantiles.
func TestASetHeldThreeTimesKeepsItsQuantiles(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	const sizes = `select (case when g = 50 then 1000 else g end)::float8 as v from generate_series(1, 50) g`
	once, err := scanDistribution(ctx, database.Pool, "once", sizes)
	if err != nil {
		t.Fatal(err)
	}
	thrice, err := scanDistribution(ctx, database.Pool, "thrice", `select s.v from (`+sizes+`) s cross join generate_series(1, 3)`)
	if err != nil {
		t.Fatal(err)
	}
	want := once
	want.Count *= 3
	if thrice != want {
		t.Errorf("the sizes each three times measure %+v, want %+v", thrice, want)
	}
}
