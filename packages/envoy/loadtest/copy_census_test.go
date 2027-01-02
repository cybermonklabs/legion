package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestCopyCensusCountsAndWriteTargetsExact verifies every census count, project/status breakdown,
// search coverage window count, size distribution, age band, named-day write_targets (through
// Dispatch's own coalesce(e.project_key, i.project_key, ar.project_key) join), and
// census-<recovery point>.md rendering against exact hand-computed expectations. The private
// project PRIV, whose key public rows also name (dispatch://PRIV-1), is renamed, and the record
// and its census name it by its new key alone.
func TestCopyCensusCountsAndWriteTargetsExact(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	handler, stop := newStoppableCopyTestServer(t, database)
	t.Cleanup(stop)

	copyTestPost(t, handler, "/api/v1/projects", `{"key":"ACME","name":"Acme Public"}`)
	copyTestPost(t, handler, "/api/v1/projects", `{"key":"PRIV","name":"Private Project"}`)
	if _, err := database.Pool.Exec(ctx, `update projects set visibility = 'private' where key = 'PRIV'`); err != nil {
		t.Fatalf("mark PRIV private: %v", err)
	}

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

	if _, err := database.Pool.Exec(ctx, `update issues set status = 'done' where key in ($1, $2)`, acmeKeys[7], acmeKeys[8]); err != nil {
		t.Fatalf("update statuses: %v", err)
	}

	copyTestPost(t, handler, "/api/v1/issues/"+acmeKeys[0]+"/comments", `{"body":"Comment citing dispatch://PRIV-1."}`)
	copyTestPost(t, handler, "/api/v1/issues/"+acmeKeys[0]+"/asks", `{"question":"Ship census?","urgency":"low","options":[{"label":"Yes","description":"Ship"}]}`)
	copyTestPost(t, handler, "/api/v1/issues/"+acmeKeys[0]+"/artifacts", `{"name":"verification.md","content":":::check{#k1 surface=\"cli\" run=\"go test ./...\" negative_control=\"Break it.\"}\nCheck passes.\n:::\n"}`)
	copyTestPost(t, handler, "/api/v1/issues/"+acmeKeys[0]+"/results", `{"check":"k1","surface":"cli","run":"go test ./...","observed":"PASS","commit":"0123456789abcdef0123456789abcdef01234567","negative_control":"FAIL when broken","verdict":"pass"}`)
	stopBeforePlanting(t, ctx, database, stop)

	if _, err := database.Pool.Exec(ctx, `
		insert into session_titles (session_id, title, titled_at) values ('ses-1', 'Alpha session', now()), ('ses-2', 'Beta session', now());
		insert into session_owners (session_id, login, first_at) values ('ses-1', 'alice', now());
		insert into embeddings (kind, id, text_snapshot, content_hash, project_key)
		values ('document_block', 'doc-win-1', 'non empty block text', 'h1', 'ACME'),
		       ('comment_block', 'com-win-1', 'non empty comment text', 'h2', 'ACME');
	`); err != nil {
		t.Fatalf("seed sessions and embeddings: %v", err)
	}

	recoveryPoint := time.Date(2026, 12, 1, 4, 0, 0, 0, time.UTC)
	dayFrom := time.Date(2026, 11, 30, 4, 0, 0, 0, time.UTC)
	dayTo := recoveryPoint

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

	for idx, key := range append(acmeKeys, privIssue.Key) {
		var age time.Duration
		switch {
		case idx < 5:
			age = 6 * time.Hour
		case idx < 8:
			age = 3 * 24 * time.Hour
		case idx == 8:
			age = 15 * 24 * time.Hour
		default:
			age = 400 * 24 * time.Hour
		}
		if _, err := database.Pool.Exec(ctx, `update issues set created_at = $2 where key = $1`, key, recoveryPoint.Add(-age)); err != nil {
			t.Fatalf("set issue created_at: %v", err)
		}
	}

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
	if len(rec.PrivateProjects) != 1 || rec.PrivateProjects[0] == "PRIV" {
		t.Fatalf("the copy names the private projects %v, want PRIV renamed", rec.PrivateProjects)
	}
	priv := rec.PrivateProjects[0]

	gotKinds := map[string]int64{}
	for _, k := range rec.Kinds {
		gotKinds[k.Kind] = k.Clone
	}
	wantKinds := map[string]int64{
		copyKindIssues:           10,
		copyKindDocuments:        11,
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

	gotProjStatus := map[string]int64{}
	for _, ps := range rec.Census.IssuesByProjectStatus {
		gotProjStatus[ps.Project+"/"+ps.Status] = ps.Clone
	}
	if gotProjStatus["ACME/triage"] != 7 || gotProjStatus["ACME/done"] != 2 || gotProjStatus[priv+"/triage"] != 1 || gotProjStatus["PRIV/triage"] != 0 {
		t.Errorf("issues_by_project_status = %+v, want ACME/triage=7 ACME/done=2 %s/triage=1", gotProjStatus, priv)
	}

	gotSearch := map[string]int64{}
	for _, sw := range rec.Census.SearchWindows {
		gotSearch[sw.Kind] = sw.Clone
	}
	if gotSearch["issue"] != 10 || gotSearch["document_block"] != 1 || gotSearch["comment_block"] != 1 || gotSearch["message_block"] != 0 || gotSearch["ask_part"] != 0 {
		t.Errorf("search_windows = %+v, want issue=10 document_block=1 comment_block=1 message_block=0 ask_part=0", gotSearch)
	}

	gotBands := map[int]int64{}
	var bandSum int64
	for _, b := range rec.Census.Sizes.Clone.AgeBands {
		gotBands[b.BelowDays] = b.Count
		bandSum += b.Count
	}
	if bandSum != 10 || gotBands[1] != 5 || gotBands[7] != 3 || gotBands[30] != 1 || gotBands[90] != 0 || gotBands[365] != 0 || gotBands[0] != 1 {
		t.Errorf("age_bands = %+v (sum=%d), want <1d:5, <7d:3, <30d:1, <90d:0, <365d:0, >=365d:1", gotBands, bandSum)
	}

	if rec.Census.Sizes.Clone.IssueBytes.Count != 10 {
		t.Errorf("issue_bytes.count = %d, want 10", rec.Census.Sizes.Clone.IssueBytes.Count)
	}
	if rec.Census.Sizes.Clone.VersionsPerDocument.Count != 11 || rec.Census.Sizes.Clone.VersionsPerDocument.Max != 1 {
		t.Errorf("versions_per_document = %+v, want count=11 max=1", rec.Census.Sizes.Clone.VersionsPerDocument)
	}
	if rec.Census.Sizes.Clone.BacklinksPerIssue.Count != 10 || rec.Census.Sizes.Clone.BacklinksPerIssue.Max < 1 {
		t.Errorf("backlinks_per_issue = %+v, want count=10 max>=1", rec.Census.Sizes.Clone.BacklinksPerIssue)
	}

	wtMap := map[string]int64{}
	for _, wt := range rec.WriteTargets.Targets {
		wtMap[wt.EventType+"/"+wt.Project] = wt.Count
	}
	if wtMap["issue.created/ACME"] != 9 || wtMap["issue.created/"+priv] != 1 || wtMap["issue.created/PRIV"] != 0 {
		t.Errorf("write_targets issue.created = ACME:%d %s:%d, want exact 9 and 1 (all=%+v)",
			wtMap["issue.created/ACME"], priv, wtMap["issue.created/"+priv], rec.WriteTargets.Targets)
	}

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
	for _, wantSubstr := range []string{"# Dispatch Clone Census", "## Item Counts (R1)", "## Write Targets", "`ACME`", "`" + priv + "`"} {
		if !strings.Contains(md, wantSubstr) {
			t.Errorf("census markdown missing %q", wantSubstr)
		}
	}
	if strings.Contains(md, "`PRIV`") {
		t.Errorf("census markdown names the private key PRIV")
	}
}

// TestTheCensusTakesTheLastFullDayWhenTheWindowPassesTheRecoveryPoint: a copy of production, one a
// dump was restored into or one outside the pod, holds nothing after its recovery point, so a
// write-target window that ends after it is replaced by the last full UTC day before it, whether
// the window starts after the recovery point or before it. A window that ends at the recovery point
// is kept, and so is any window of a seed, whose events are all of the minutes around its end. The
// record keeps the window asked for beside the one used, and names none when none was asked for.
func TestTheCensusTakesTheLastFullDayWhenTheWindowPassesTheRecoveryPoint(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	writeSmallCopySource(t, database, "DAYS", 1)
	recovery := time.Date(2026, 12, 1, 10, 30, 0, 0, time.UTC)
	day := time.Date(2026, 11, 30, 0, 0, 0, 0, time.UTC)
	const fixture = "loadtest.fixture"
	for i, at := range []time.Time{
		day.Add(-time.Second), day, day.Add(12 * time.Hour), day.Add(24*time.Hour - time.Second),
		day.Add(24 * time.Hour), day.Add(29 * time.Hour), recovery.Add(time.Hour),
	} {
		if _, err := database.Pool.Exec(ctx, `insert into events (project_key, seq, type, actor, payload, notify, created_at)
			values ('DAYS', $1, $2, '{"kind":"user","id":"alice"}', '{}', false, $3)`, 1000+i, fixture, at); err != nil {
			t.Fatalf("write the event of %s: %v", at, err)
		}
	}
	const seed, outside, dump = "a seed", "outside the pod", "a dump"
	lastFull := reportWindow{From: day, To: day.Add(24 * time.Hour)}
	later := reportWindow{From: day.Add(5 * 24 * time.Hour), To: day.Add(6 * 24 * time.Hour)}
	across := reportWindow{From: day.Add(28 * time.Hour), To: day.Add(52 * time.Hour)}
	upTo := reportWindow{From: recovery.Add(-24 * time.Hour), To: recovery}
	for _, c := range []struct {
		copyOf, window string
		asked          *reportWindow
		used           reportWindow
		events         int64
	}{
		{seed, "across the recovery point", &across, across, 2},
		{outside, "after the recovery point", &later, lastFull, 3},
		{dump, "after the recovery point", &later, lastFull, 3},
		{dump, "across the recovery point", &across, lastFull, 3},
		{dump, "up to the recovery point", &upTo, upTo, 4},
		{dump, "that nobody asked for", nil, upTo, 4},
	} {
		target := copyTargetInfo{Tier: "storetest"}
		switch c.copyOf {
		case outside:
			target.Tier = "cloudsql"
		case dump:
			conn, err := database.Pool.Acquire(ctx)
			if err != nil {
				t.Fatal(err)
			}
			err = writeRestoreSource(ctx, conn.Conn(), copySource{Kind: copySourceDump, SnapshotTime: recovery, BuildStartedAt: recovery})
			conn.Release()
			if err != nil {
				t.Fatal(err)
			}
		}
		var from, to time.Time
		if c.asked != nil {
			from, to = c.asked.From, c.asked.To
		}
		rec, err := runCopyCensus(ctx, database.Pool, recovery, from, to, target)
		if err != nil {
			t.Fatalf("the census of %s, with a window %s: %v", c.copyOf, c.window, err)
		}
		raw, err := json.Marshal(rec.WriteTargets)
		if err != nil {
			t.Fatal(err)
		}
		var got struct {
			From, To time.Time
			Asked    *reportWindow
			Targets  []copyWriteTarget
		}
		if err := json.Unmarshal(raw, &got); err != nil {
			t.Fatal(err)
		}
		if used := (reportWindow{From: got.From, To: got.To}); used != c.used || !reflect.DeepEqual(got.Asked, c.asked) {
			t.Errorf("the census of %s, with a window %s, names the window used %v and asked for %v, want %v and %v", c.copyOf, c.window, used, got.Asked, c.used, c.asked)
		}
		var events int64
		for _, target := range got.Targets {
			if target.EventType == fixture && target.Project == "DAYS" {
				events = target.Count
			}
		}
		if events != c.events {
			t.Errorf("the census of %s, with a window %s, counts %d events, want %d", c.copyOf, c.window, events, c.events)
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

// TestCopyCensusCountsTheSessionsThatWroteAnEventInTheDayBeforeTheSnapshot writes session events
// around a recovery point three days old and copies the database at multiple 3. The clone's count
// takes [recovery point - 24 h, recovery point): a session at the window's start is counted, one at
// its end and one a microsecond before its start are not, a person's event is not, and a session
// with two events is counted once. The copy's count takes the same window moved by the copy's time
// shift and reads the rows the shift moved, so the same edges hold; each replica holds sessions of
// its own, so the copy counts the three sessions once for each of its copyTestMultiple replicas.
func TestCopyCensusCountsTheSessionsThatWroteAnEventInTheDayBeforeTheSnapshot(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	writeSmallCopySource(t, database, "LIVE", 1)
	recovery := time.Now().Add(-72 * time.Hour).UTC().Truncate(time.Microsecond)
	from := recovery.Add(-24 * time.Hour)
	for i, e := range []struct {
		kind, id string
		at       time.Time
	}{
		{"session", "ses-at-from", from},
		{"session", "ses-inside", recovery.Add(-time.Hour)},
		{"session", "ses-twice", recovery.Add(-2 * time.Hour)},
		{"session", "ses-twice", recovery.Add(-3 * time.Hour)},
		{"session", "ses-at-to", recovery},
		{"session", "ses-before", from.Add(-time.Microsecond)},
		{"user", "alice-inside", recovery.Add(-time.Hour)},
	} {
		if _, err := database.Pool.Exec(ctx, `insert into events (seq, type, actor, payload, notify, created_at)
			values ($1, 'loadtest.fixture', jsonb_build_object('kind', $2::text, 'id', $3::text), '{}'::jsonb, false, $4)`, i+1, e.kind, e.id, e.at); err != nil {
			t.Fatalf("write the event of %s: %v", e.id, err)
		}
	}
	rec, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), copyOptions{
		Multiple: copyTestMultiple, PrivateProjects: []string{}, SkipMigrate: true, RecoveryPoint: recovery,
	})
	if err != nil {
		t.Fatalf("copyDatabase: %v", err)
	}
	got := rec.Census.LiveSessions
	if got == nil {
		t.Fatal("copy.json's census counts no live sessions")
	}
	if c := got.Clone; !c.From.Equal(from) || !c.To.Equal(recovery) || c.Count != 3 {
		t.Errorf("the clone's live sessions are %d from %s to %s, want 3 from %s to %s", c.Count, c.From, c.To, from, recovery)
	}
	if c := got.Copy; c.Count != 3*copyTestMultiple || c.To.Sub(c.From) != 24*time.Hour || c.To.Sub(rec.StartedAt).Abs() >= time.Microsecond {
		t.Errorf("the copy's live sessions are %d from %s to %s, want %d over the 24 hours before the copy's start at %s", c.Count, c.From, c.To, 3*copyTestMultiple, rec.StartedAt)
	}
}
