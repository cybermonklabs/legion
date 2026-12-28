package main

import (
	"context"
	"encoding/json"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestCopyShiftsTimesSoAgesAreKept copies a clone whose recovery point is three days old and finds
// every time moved forward by the time from the recovery point to the copy's start, so an issue's
// and a comment's age at the copy's start is its age at the recovery point, in the source and in
// its replica. A session's first act in a project (session_projects), a table with no primary key
// whose replicas the copy writes from the rows it read before the shift, is moved by the same
// time, and its replica's first_at equals its source's. In embeddings, a table the copy's own
// servers fill, a vector's time after the recovery point is kept and one before it is moved.
func TestCopyShiftsTimesSoAgesAreKept(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	writeSmallCopySource(t, database, "AGE", 1)
	var issueBefore, commentBefore time.Time
	if err := database.Pool.QueryRow(ctx, `select created_at from issues where key = 'AGE-1'`).Scan(&issueBefore); err != nil {
		t.Fatal(err)
	}
	if err := database.Pool.QueryRow(ctx, `select created_at from comments where issue_key = 'AGE-1'`).Scan(&commentBefore); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(ctx, `insert into session_projects (session_id, project_key, first_at) values ('ses-age', 'AGE', $1)`, commentBefore); err != nil {
		t.Fatal(err)
	}
	recovery := time.Now().Add(-72 * time.Hour).UTC()
	stored, embedded := recovery.Add(-time.Hour).Truncate(time.Microsecond), recovery.Add(71*time.Hour).Truncate(time.Microsecond)
	if tag, err := database.Pool.Exec(ctx, `update embeddings set created_at = $1, embedded_at = $2 where kind = 'issue' and id = 'AGE-1'`, stored, embedded); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("date AGE-1's vector: %v (%s)", err, tag)
	}
	rec, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), copyOptions{
		Multiple: 2, PrivateProjects: []string{}, SkipMigrate: true, RecoveryPoint: recovery,
	})
	if err != nil {
		t.Fatalf("copyDatabase: %v", err)
	}
	shift := rec.StartedAt.Sub(recovery)
	if d := time.Duration(rec.TimeShiftSeconds*float64(time.Second)) - shift; d.Abs() > time.Millisecond {
		t.Errorf("copy.json time_shift_seconds = %f, want %f", rec.TimeShiftSeconds, shift.Seconds())
	}
	for _, key := range []string{"AGE-1", "AGE-2"} {
		var storedAfter, embeddedAfter time.Time
		if err := database.Pool.QueryRow(ctx, `select created_at, embedded_at from embeddings where kind = 'issue' and id = $1`, key).Scan(&storedAfter, &embeddedAfter); err != nil {
			t.Fatalf("read %s's vector: %v", key, err)
		}
		if !embeddedAfter.Equal(embedded) || (storedAfter.Sub(stored)-shift).Abs() > time.Millisecond {
			t.Errorf("%s's row of an hour before the recovery point is dated %s and its vector, made on the copy, %s; want the row moved with the source's times and the vector kept at %s",
				key, storedAfter, embeddedAfter, embedded)
		}
	}
	for _, key := range []string{"AGE-1", "AGE-2"} {
		var issueAfter, commentAfter time.Time
		if err := database.Pool.QueryRow(ctx, `select created_at from issues where key = $1`, key).Scan(&issueAfter); err != nil {
			t.Fatalf("read %s: %v", key, err)
		}
		if err := database.Pool.QueryRow(ctx, `select created_at from comments where issue_key = $1`, key).Scan(&commentAfter); err != nil {
			t.Fatalf("read the comment of %s: %v", key, err)
		}
		for _, c := range []struct {
			name          string
			before, after time.Time
		}{{"issue", issueBefore, issueAfter}, {"comment", commentBefore, commentAfter}} {
			ageAtRecovery := recovery.Sub(c.before)
			ageAtStart := rec.StartedAt.Sub(c.after)
			if (ageAtStart - ageAtRecovery).Abs() > time.Millisecond {
				t.Errorf("%s of %s: age at the copy's start %s, at the recovery point %s", c.name, key, ageAtStart, ageAtRecovery)
			}
		}
	}
	var sourceFirst, replicaFirst time.Time
	if err := database.Pool.QueryRow(ctx, `select
			(select first_at from session_projects where session_id = 'ses-age' and project_key = 'AGE'),
			(select first_at from session_projects where session_id = 'ses-age-r1' and project_key = 'AGE')`).Scan(&sourceFirst, &replicaFirst); err != nil {
		t.Fatalf("read the session's first act in AGE and in its replica: %v", err)
	}
	if moved := sourceFirst.Sub(commentBefore); (moved - shift).Abs() > time.Millisecond {
		t.Errorf("session_projects' first_at of the source moved by %s, want the shift %s", moved, shift)
	}
	if !replicaFirst.Equal(sourceFirst) {
		t.Errorf("session_projects' first_at of the replica is %s, its source's %s (%s apart; the shift is %s)", replicaFirst, sourceFirst, replicaFirst.Sub(sourceFirst), shift)
	}
}

// TestCopyShiftsAnIssueSessionPairOnce copies a clone whose issue holds two events of one session,
// with the issue_sessions pair 20261204124951's insert trigger keeps for them, from a recovery
// point three days old, and finds the pair's first_at equal to the earliest created_at of its
// session's events on the issue after the shift, for the clone's issue and for its replica: the
// shift moves first_at once, by issue_sessions' own update, and no trigger of events moves it again
// from the shifted events.
func TestCopyShiftsAnIssueSessionPairOnce(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	writeSmallCopySource(t, database, "SES", 1)
	const session = "ses-shift"
	earliest := time.Now().Add(-5 * 24 * time.Hour).UTC().Truncate(time.Microsecond)
	for i, at := range []time.Time{earliest.Add(24 * time.Hour), earliest} {
		if _, err := database.Pool.Exec(ctx, `
			insert into events (issue_key, seq, type, actor, payload, notify, created_at)
			values ('SES-1', $1, 'issue.updated', jsonb_build_object('kind', 'session', 'id', $2::text), '{}'::jsonb, false, $3)
		`, 1000+i, session, at); err != nil {
			t.Fatalf("insert a session event: %v", err)
		}
	}
	pair := func(key string) (firstAt, eventsMin time.Time) {
		t.Helper()
		if err := database.Pool.QueryRow(ctx, `
			select s.first_at,
			       (select min(e.created_at) from events e
			         where e.issue_key = s.issue_key and e.actor->>'kind' = 'session' and e.actor->>'id' = s.session_id)
			from issue_sessions s
			where s.issue_key = $1 and s.session_id = $2
		`, key, session).Scan(&firstAt, &eventsMin); err != nil {
			t.Fatalf("read the issue_sessions pair of %s and %s: %v", key, session, err)
		}
		return firstAt, eventsMin
	}
	if firstAt, _ := pair("SES-1"); !firstAt.Equal(earliest) {
		t.Fatalf("the clone's pair holds first_at %s before the copy, want its earliest event's %s", firstAt, earliest)
	}
	recovery := time.Now().Add(-72 * time.Hour).UTC()
	rec, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), copyOptions{
		Multiple: 2, PrivateProjects: []string{}, SkipMigrate: true, RecoveryPoint: recovery,
	})
	if err != nil {
		t.Fatalf("copyDatabase: %v", err)
	}
	shift := time.Duration(rec.TimeShiftSeconds * float64(time.Second))
	for _, key := range []string{"SES-1", "SES-2"} {
		firstAt, eventsMin := pair(key)
		if moved := eventsMin.Sub(earliest); (moved - shift).Abs() > time.Millisecond {
			t.Errorf("%s: the earliest session event moved by %s, want the shift %s", key, moved, shift)
		}
		if !firstAt.Equal(eventsMin) {
			t.Errorf("%s: the pair's first_at is %s, its session's earliest event %s (%s apart; the shift is %s)", key, firstAt, eventsMin, firstAt.Sub(eventsMin), shift)
		}
	}
}

// TestCopyKeepsNextNumberPastEveryIssue copies a project of three issues at m = 3 and finds its
// next_number past the nine issues, and a new issue in it numbered 10.
func TestCopyKeepsNextNumberPastEveryIssue(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	writeSmallCopySource(t, database, "NXT", 3)
	if _, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), copyOptions{
		Multiple: copyTestMultiple, PrivateProjects: []string{}, SkipMigrate: true, RecoveryPoint: time.Now().UTC(),
	}); err != nil {
		t.Fatalf("copyDatabase: %v", err)
	}
	var next, most, count int
	if err := database.Pool.QueryRow(ctx, `select p.next_number, max(i.number), count(*) from projects p join issues i on i.project_key = p.key where p.key = 'NXT' group by p.next_number`).Scan(&next, &most, &count); err != nil {
		t.Fatal(err)
	}
	if count != 9 || most != 9 || next != 10 {
		t.Fatalf("NXT after the copy: %d issues, largest number %d, next_number %d; want 9, 9, 10", count, most, next)
	}
	handler := newCopyTestServer(t, database)
	var created struct {
		Key string `json:"key"`
	}
	if err := json.Unmarshal(copyTestPost(t, handler, "/api/v1/issues", `{"project":"NXT","title":"After the copy"}`), &created); err != nil {
		t.Fatal(err)
	}
	if created.Key != "NXT-10" {
		t.Fatalf("new issue after the copy = %s, want NXT-10", created.Key)
	}
}

// TestAFlattenedCopyFailsTheSizeCheck holds a clone's distributions and finds that a copy holding
// m times each with the same quantiles passes the size check, and that a copy whose counts are
// right and whose sizes are even (every issue the mean) fails it.
func TestAFlattenedCopyFailsTheSizeCheck(t *testing.T) {
	t.Parallel()
	clone := copySizeDistributions{
		IssueBytes:          copyDistribution{Count: 1000, P50: 2400, P90: 9100, P95: 15000, P99: 61000, Max: 240000},
		VersionsPerDocument: copyDistribution{Count: 2000, P50: 3, P90: 9, P95: 14, P99: 30, Max: 88},
		BacklinksPerIssue:   copyDistribution{Count: 1000, P50: 1, P90: 6, P95: 9, P99: 25, Max: 140},
		AgeBands:            []copyAgeBand{{BelowDays: 7, Count: 120}, {BelowDays: 30, Count: 380}, {BelowDays: 0, Count: 500}},
	}
	times := func(d copyDistribution, m int64) copyDistribution { d.Count *= m; return d }
	good := copySizeDistributions{
		IssueBytes:          times(clone.IssueBytes, 3),
		VersionsPerDocument: times(clone.VersionsPerDocument, 3),
		BacklinksPerIssue:   times(clone.BacklinksPerIssue, 3),
		AgeBands:            []copyAgeBand{{BelowDays: 7, Count: 360}, {BelowDays: 30, Count: 1140}, {BelowDays: 0, Count: 1500}},
	}
	rec := &copyRecord{Multiple: 3, Census: copyCensus{Sizes: copySizes{Clone: clone, Copy: good}}}
	if err := checkCopySizes(rec); err != nil {
		t.Fatalf("a copy with the clone's sizes fails the check: %v", err)
	}
	flat := good
	flat.IssueBytes.P50, flat.IssueBytes.P90, flat.IssueBytes.P95, flat.IssueBytes.P99, flat.IssueBytes.Max = 6100, 6100, 6100, 6100, 6100
	rec.Census.Sizes.Copy = flat
	if err := checkCopySizes(rec); err == nil || !strings.Contains(err.Error(), "issue_bytes") {
		t.Fatalf("a flattened copy passes the size check: %v", err)
	}
}

// TestCopyMultipliesEachKindByTheMultiple copies the fixture at m = 3 and finds each kind of R1
// three times in the copy, both as copy.json counts it and by its table's own count, and each
// project's issues in each status three times.
func TestCopyMultipliesEachKindByTheMultiple(t *testing.T) {
	t.Parallel()
	database, facts := openCopiedFixture(t)
	ctx := context.Background()
	recorded := map[string]copyKindCount{}
	for _, k := range facts.Record.Kinds {
		recorded[k.Kind] = k
	}
	for _, kind := range copyTestKinds {
		before := facts.Kinds[kind]
		if before == 0 {
			t.Fatalf("fixture holds no %s", kind)
		}
		after := countTable(t, ctx, database.Pool, kind)
		if after != copyTestMultiple*before {
			t.Errorf("%s: copy holds %d, want %d x %d = %d", kind, after, copyTestMultiple, before, copyTestMultiple*before)
		}
		if got := recorded[kind]; got.Clone != before || got.Copy != after {
			t.Errorf("copy.json %s = clone %d copy %d, want clone %d copy %d", kind, got.Clone, got.Copy, before, after)
		}
	}
	for _, s := range facts.Record.Census.IssuesByProjectStatus {
		if s.Copy != copyTestMultiple*s.Clone {
			t.Errorf("issues of %s in %s: copy %d, want %d", s.Project, s.Status, s.Copy, copyTestMultiple*s.Clone)
		}
	}
	if facts.Record.Multiple != copyTestMultiple || facts.Record.KeyRule != copyKeyRule || facts.Record.IDRule != copyIDRule {
		t.Errorf("copy.json multiple %d key rule %q id rule %q", facts.Record.Multiple, facts.Record.KeyRule, facts.Record.IDRule)
	}
}

// TestEachReplicaKeepsItsSourcesSizesAndBacklinks finds, for every clone issue and each of its
// replicas, the same versions per document, the same backlinks, the same age and bytes within 10%
// (a reference the copy rewrites names a longer key), and the copy's size distributions the
// clone's times m.
func TestEachReplicaKeepsItsSourcesSizesAndBacklinks(t *testing.T) {
	t.Parallel()
	database, facts := openCopiedFixture(t)
	ctx := context.Background()
	after, err := readCopyIssueFacts(ctx, database.Pool)
	if err != nil {
		t.Fatal(err)
	}
	shift := time.Duration(facts.Record.TimeShiftSeconds * float64(time.Second))
	failures := 0
	for key, src := range facts.Issues {
		for r := range copyTestMultiple {
			rk := replicaKey(t, key, facts.NP[src.Project], r)
			got, ok := after[rk]
			switch {
			case !ok:
				t.Errorf("replica %d of %s (%s) is not in the copy", r, key, rk)
			case got.Backlinks != src.Backlinks:
				t.Errorf("%s holds %d backlinks, its source %s %d", rk, got.Backlinks, key, src.Backlinks)
			case got.Versions != src.Versions:
				t.Errorf("%s documents' versions %q, its source %s %q", rk, got.Versions, key, src.Versions)
			case got.Bytes*10 > src.Bytes*11 || got.Bytes*10 < src.Bytes*9:
				t.Errorf("%s holds %d bytes, its source %s %d", rk, got.Bytes, key, src.Bytes)
			case got.CreatedAt.Sub(src.CreatedAt.Add(shift)).Abs() > time.Millisecond:
				t.Errorf("%s was made at %s, its source %s at %s shifted by %s", rk, got.CreatedAt, key, src.CreatedAt, shift)
			default:
				continue
			}
			if failures++; failures > 20 {
				t.FailNow()
			}
		}
	}
	if err := checkCopySizes(facts.Record); err != nil {
		t.Errorf("the copy fails its size check: %v", err)
	}
}

// TestACrossProjectLinkStaysInItsReplica follows a comment of one project's issue that names an
// issue of another project: each replica of the comment names the target's replica of the same
// replica, in its reference rows and in its text, and never the clone's target.
func TestACrossProjectLinkStaysInItsReplica(t *testing.T) {
	t.Parallel()
	database, facts := openCopiedFixture(t)
	ctx := context.Background()
	link := facts.CrossLink
	for r := 1; r < copyTestMultiple; r++ {
		comment := replicaUUID(t, ctx, database.Pool, link.Comment, r)
		target := replicaKey(t, link.Target, facts.NP[projectOf(link.Target)], r)
		issue := replicaKey(t, link.Issue, facts.NP[projectOf(link.Issue)], r)
		var issueKey, body string
		if err := database.Pool.QueryRow(ctx, `select issue_key, body from comments where id = $1::uuid`, comment).Scan(&issueKey, &body); err != nil {
			t.Fatalf("replica %d of comment %s (%s): %v", r, link.Comment, comment, err)
		}
		if issueKey != issue {
			t.Errorf("replica %d of comment %s is on %s, want %s", r, link.Comment, issueKey, issue)
		}
		var toReplica, toClone int
		if err := database.Pool.QueryRow(ctx, `
			select count(*) filter (where to_id = $2), count(*) filter (where to_id = $3)
			from refs where from_kind = 'comment' and from_id = $1 and to_kind = 'issue'`, comment, target, link.Target).Scan(&toReplica, &toClone); err != nil {
			t.Fatal(err)
		}
		if toReplica != 1 || toClone != 0 {
			t.Errorf("replica %d of comment %s: %d references to %s and %d to the clone's %s; want 1 and 0", r, link.Comment, toReplica, target, toClone, link.Target)
		}
		if link.BodyNamesTarget && (!strings.Contains(body, target) || strings.Contains(body+" ", link.Target+" ")) {
			t.Errorf("replica %d of comment %s: text %q does not name %s in place of %s", r, link.Comment, body, target, link.Target)
		}
	}
}

// TestNoKeyOrIdIsInTheCopyTwice finds every issue key, document reference key, stored session,
// event id and uuid id of the copy once, and every issue number inside its project's m*N_P.
func TestNoKeyOrIdIsInTheCopyTwice(t *testing.T) {
	t.Parallel()
	database, facts := openCopiedFixture(t)
	ctx := context.Background()
	for _, q := range []struct{ name, sql string }{
		{"issue keys", `select count(*) - count(distinct key) from issues`},
		{"issue numbers", `select count(*) - count(distinct (project_key, number)) from issues`},
		{"document reference keys", `select count(*) - count(distinct ref_key) from artifacts`},
		{"event ids", `select count(*) - count(distinct id) from events`},
		{"stored sessions", `select count(*) - count(distinct session_id) from session_titles`},
		{"uuid ids", `select count(*) - count(distinct id) from (
			select id from artifacts union all select id from artifact_versions union all select id from comments
			union all select id from asks union all select id from messages union all select id from check_results
			union all select id from handoffs) ids`},
	} {
		var twice int64
		if err := database.Pool.QueryRow(ctx, q.sql).Scan(&twice); err != nil {
			t.Fatalf("%s: %v", q.name, err)
		}
		if twice != 0 {
			t.Errorf("%s: %d held twice", q.name, twice)
		}
	}
	for project, np := range facts.NP {
		var most int
		if err := database.Pool.QueryRow(ctx, `select coalesce(max(number), 0) from issues where project_key = $1`, project).Scan(&most); err != nil {
			t.Fatal(err)
		}
		if most > copyTestMultiple*np {
			t.Errorf("%s holds issue number %d past %d x %d", project, most, copyTestMultiple, np)
		}
	}
}

// TestTheCensusCountsEventsByTypeAtTheDumpAndTheCopy copies a small source holding four
// check.state_changed events beside the events its writes made, at multiple 3: the census holds
// each type's count and the total at the dump and, three times each, at the copy's multiple, and
// the report's check.state_changed line names its count and share at both. A census with no such
// count leaves the line unmeasured.
func TestTheCensusCountsEventsByTypeAtTheDumpAndTheCopy(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	writeSmallCopySource(t, database, "EVT", 2)
	for i, key := range []string{"EVT-1", "EVT-1", "EVT-1", "EVT-2"} {
		if _, err := database.Pool.Exec(ctx, `
			insert into events (issue_key, seq, type, actor, payload, notify, created_at)
			values ($1, $2, 'check.state_changed', '{"kind":"user","id":"alice"}'::jsonb, '{}'::jsonb, false, now())
		`, key, 900+i); err != nil {
			t.Fatalf("insert a check.state_changed event: %v", err)
		}
	}
	source := map[string]int64{}
	rows, err := database.Pool.Query(ctx, `select type, count(*)::bigint from events group by type`)
	if err != nil {
		t.Fatal(err)
	}
	var total int64
	for rows.Next() {
		var typ string
		var n int64
		if err := rows.Scan(&typ, &n); err != nil {
			t.Fatal(err)
		}
		source[typ], total = n, total+n
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	out := t.TempDir()
	rec, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), copyOptions{
		Multiple: 3, PrivateProjects: []string{}, SkipMigrate: true, RecoveryPoint: time.Now().UTC(), OutDir: out,
	})
	if err != nil {
		t.Fatalf("copyDatabase: %v", err)
	}
	got := rec.Census.EventTypes
	if got.Clone.ByType["check.state_changed"] != 4 || got.Copy.ByType["check.state_changed"] != 12 {
		t.Errorf("the census counts %d check.state_changed events at the dump and %d at the copy, want 4 and 12",
			got.Clone.ByType["check.state_changed"], got.Copy.ByType["check.state_changed"])
	}
	if got.Clone.Total != total || got.Copy.Total != 3*total || len(got.Clone.ByType) != len(source) || len(got.Copy.ByType) != len(source) {
		t.Errorf("the census's totals are %d and %d over %d and %d types, want %d and %d over the source's %d", got.Clone.Total, got.Copy.Total,
			len(got.Clone.ByType), len(got.Copy.ByType), total, 3*total, len(source))
	}
	for typ, n := range source {
		if got.Clone.ByType[typ] != n || got.Copy.ByType[typ] != 3*n {
			t.Errorf("the census counts %d %s events at the dump and %d at the copy, want %d and %d", got.Clone.ByType[typ], typ, got.Copy.ByType[typ], n, 3*n)
		}
	}
	facts, err := readStepCopyFacts(out)
	if err != nil {
		t.Fatal(err)
	}
	m := checkStateChangedMeasure(facts)
	share := 12 / float64(3*total)
	if m.Gated || m.State != measurePass || m.Value == nil || *m.Value != share || m.Unit != unitRatio {
		t.Errorf("the check.state_changed line is %+v, want a reported pass of the copy's share %g", m, share)
	}
	for _, want := range []string{"check.state_changed", "4 of the dump's", "12 of the copy's", "multiple 3"} {
		if !strings.Contains(m.Reason, want) {
			t.Errorf("the line's reason %q does not say %q", m.Reason, want)
		}
	}
	facts.EventTypes = nil
	if m := checkStateChangedMeasure(facts); m.State != measureUnmeasured || m.Value != nil || m.Gated {
		t.Errorf("with no count of events by type the line is %+v, want reported and unmeasured", m)
	}
}

// TestTheCopyStepsHoldWhenEachStepEnded: the copy's copy-steps.json holds the restore's stages and
// a row of each step of the multiply with the time that step ended, which is after its work, not
// the start of the transaction that did it; a later save of the census record keeps the census's
// time, so the rows stay in the order the steps ended.
func TestTheCopyStepsHoldWhenEachStepEnded(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	start := time.Date(2026, 12, 28, 1, 0, 0, 0, time.UTC)
	stages := []restoreStage{
		{Name: restoreStageCopy, StartedAt: start, EndedAt: start.Add(time.Hour), Bytes: 7},
		{Name: restoreStageLoad, StartedAt: start.Add(time.Hour), EndedAt: start.Add(3 * time.Hour), Bytes: 9},
	}
	conn, err := database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	err = writeRestoreSource(ctx, conn.Conn(), restoreRecord{
		copySource: copySource{Kind: copySourceDump, SnapshotTime: start.Add(-time.Hour), BuildStartedAt: start}, Stages: stages})
	conn.Release()
	if err != nil {
		t.Fatal(err)
	}
	progress := copyProgress{pool: database.Pool, copyID: "steps"}
	if err := progress.ensure(ctx); err != nil {
		t.Fatal(err)
	}
	if err := progress.mark(ctx, database.Pool, copyStepCensus, "", 0, &copyRecord{CopyID: "steps"}); err != nil {
		t.Fatal(err)
	}
	var census time.Time
	if err := database.Pool.QueryRow(ctx, `select done_at from public.loadtest_copy_progress where step = $1`, copyStepCensus).Scan(&census); err != nil {
		t.Fatal(err)
	}
	var began time.Time
	mp := &copyMultiplier{db: database, progress: progress}
	if _, err := mp.runStep(ctx, copyStepReplicate, "issues", 1, func(tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `select now()`).Scan(&began); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `select pg_sleep(0.3)`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := progress.mark(ctx, database.Pool, copyStepCensus, "", 0, &copyRecord{CopyID: "steps", Multiple: 2}); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := writeCopySteps(ctx, database.Pool, dir, "steps", log.New(io.Discard, "", 0)); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(dir, copyStepsFile))
	if err != nil {
		t.Fatal(err)
	}
	var got copyStepsRecord
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	if got.Unread != "" || len(got.RestoreStages) != 2 || got.RestoreStages[1].Name != restoreStageLoad || !got.RestoreStages[1].EndedAt.Equal(stages[1].EndedAt) {
		t.Fatalf("copy-steps.json lost the restore's stages: %s", raw)
	}
	if len(got.Steps) != 2 || got.Steps[0].Step != copyStepCensus || got.Steps[1].Step != copyStepReplicate || got.Steps[1].Table != "issues" || got.Steps[1].Replica != 1 {
		t.Fatalf("copy-steps.json holds not the census then replica 1's issues, in the order they ended: %s", raw)
	}
	if !got.Steps[0].DoneAt.Equal(census) {
		t.Errorf("saving the census record again moved its time from %s to %s", census, got.Steps[0].DoneAt)
	}
	if ran := got.Steps[1].DoneAt.Sub(began); ran < 300*time.Millisecond {
		t.Errorf("the replicate step's row says it ended %s after its transaction began, before its 0.3 s of work ended", ran)
	}
}
