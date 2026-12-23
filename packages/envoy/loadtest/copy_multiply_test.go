package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/graphcensus"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/textversions"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

// copyTestMultiple is the multiple of the plan's Part B tests.
const copyTestMultiple = 3

// copyTestKinds are the kinds of R1 that copy.json counts, each a table.
var copyTestKinds = []string{
	copyKindIssues, copyKindDocuments, copyKindDocumentVersions, copyKindComments, copyKindEvents,
	copyKindAsks, copyKindResults, copyKindSessionTitles, copyKindSessionOwners,
}

func countTable(t testing.TB, ctx context.Context, pool *store.Pool, table string) int64 {
	t.Helper()
	var n int64
	if err := pool.QueryRow(ctx, `select count(*) from `+quoteIdent(table)).Scan(&n); err != nil {
		t.Fatalf("count %s: %v", table, err)
	}
	return n
}

// copySmallTitles are titles that share no word, so the server's possible-duplicate check passes
// each issue of a small copy source.
var copySmallTitles = []string{"Harbour crane calibration", "Glacier survey logistics", "Violin bridge repair", "Orchard pruning schedule"}

// writeSmallCopySource writes project key with n (at most four) issues, each with a comment,
// through a server that stops before the test copies, so no server writes while the copy runs.
func writeSmallCopySource(t *testing.T, database *store.Store, key string, n int) {
	t.Helper()
	t.Run("write "+key, func(t *testing.T) {
		handler := newCopyTestServer(t, database)
		copyTestPost(t, handler, "/api/v1/projects", `{"key":"`+key+`","name":"Copy source"}`)
		for i := 1; i <= n; i++ {
			copyTestPost(t, handler, "/api/v1/issues", `{"project":"`+key+`","title":"`+copySmallTitles[i-1]+`","spec":"# Spec\n\nCopied text.\n"}`)
			copyTestPost(t, handler, "/api/v1/issues/"+key+"-"+strconv.Itoa(i)+"/comments", `{"body":"A comment on the copied issue."}`)
		}
	})
}

// TestCopyShiftsTimesSoAgesAreKept copies a clone whose recovery point is three days old and finds
// every time moved forward by the time from the recovery point to the copy's start, so an issue's
// and a comment's age at the copy's start is its age at the recovery point, in the source and in
// its replica.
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
	recovery := time.Now().Add(-72 * time.Hour).UTC()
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

// copiedFixtureTemplateKey is the storetest template of the shared fixture copied at
// copyTestMultiple, built once per test binary as a file copy of the seeded fixture's template
// (copyFixtureTemplateKey), so the binary seeds once, and cloned by every test that reads a copy.
const copiedFixtureTemplateKey = "loadtest-copy-fixture-scale-0.001-copied-m3"

// copyIssueFacts are one clone issue's sizes as the fixture holds them before the copy.
type copyIssueFacts struct {
	Project   string
	Bytes     int64
	Backlinks int64
	Versions  string
	CreatedAt time.Time
}

// copyCrossLink is a comment of one project's issue whose reference names another project's issue.
type copyCrossLink struct {
	Comment, Issue, Target string
	BodyNamesTarget        bool
}

// copiedFixtureFacts is what the copied template read of the fixture before it copied it, and the
// copy's record.
type copiedFixtureFacts struct {
	Kinds     map[string]int64
	NP        map[string]int
	Issues    map[string]copyIssueFacts
	CrossLink copyCrossLink
	Record    *copyRecord
}

var copiedFixture struct {
	sync.Mutex
	facts *copiedFixtureFacts
}

const copyIssueFactsSQL = `
	select i.key, i.project_key, i.created_at,
		octet_length(i.title)
		+ coalesce((select sum(octet_length(v.markdown)) from artifacts a
			join lateral (select markdown from artifact_versions where artifact_id = a.id order by number desc limit 1) v on true
			where a.issue_key = i.key), 0)
		+ coalesce((select sum(octet_length(body)) from comments where issue_key = i.key), 0)
		+ coalesce((select sum(octet_length(question)) from asks where issue_key = i.key), 0)
		+ coalesce((select sum(octet_length(body)) from messages where issue_key = i.key), 0),
		(select count(*) from refs where to_kind = 'issue' and to_id = i.key),
		coalesce((select string_agg(a.slug || ':' || (select count(*) from artifact_versions v where v.artifact_id = a.id), ',' order by a.slug)
			from artifacts a where a.issue_key = i.key), '')
	from issues i`

func readCopyIssueFacts(ctx context.Context, pool *store.Pool) (map[string]copyIssueFacts, error) {
	rows, err := pool.Query(ctx, copyIssueFactsSQL)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]copyIssueFacts{}
	for rows.Next() {
		var key string
		var f copyIssueFacts
		if err := rows.Scan(&key, &f.Project, &f.CreatedAt, &f.Bytes, &f.Backlinks, &f.Versions); err != nil {
			return nil, err
		}
		out[key] = f
	}
	return out, rows.Err()
}

// openCopiedFixture is a clone of the shared fixture as the copy left it at copyTestMultiple, with
// the clone's recovery point two days before the copy, and what the fixture held before the copy.
// Its template starts as a copy of the seeded fixture's (storetest.OpenFromBase), so the binary
// runs cmd/dispatch-seed once for both templates.
func openCopiedFixture(t *testing.T) (*store.Store, *copiedFixtureFacts) {
	t.Helper()
	seedBin := cmdtest.BuildCommand(t, cmdtest.Command{Name: "dispatch-seed", Target: "../cmd/dispatch-seed"})
	seed := func(databaseURL string) error { return populateCopyFixtureTemplate(seedBin, databaseURL) }
	database := storetest.OpenFromBase(t, copiedFixtureTemplateKey, copyFixtureTemplateKey, seed, func(databaseURL string) error {
		ctx := context.Background()
		source, err := store.Open(ctx, databaseURL)
		if err != nil {
			return err
		}
		defer source.Pool.Close()
		facts := &copiedFixtureFacts{Kinds: map[string]int64{}, NP: map[string]int{}}
		for _, kind := range copyTestKinds {
			var n int64
			if err := source.Pool.QueryRow(ctx, `select count(*) from `+quoteIdent(kind)).Scan(&n); err != nil {
				return err
			}
			facts.Kinds[kind] = n
		}
		rows, err := source.Pool.Query(ctx, `select key, next_number - 1 from projects`)
		if err != nil {
			return err
		}
		for rows.Next() {
			var key string
			var np int
			if err := rows.Scan(&key, &np); err != nil {
				rows.Close()
				return err
			}
			facts.NP[key] = np
		}
		rows.Close()
		if facts.Issues, err = readCopyIssueFacts(ctx, source.Pool); err != nil {
			return err
		}
		link := &facts.CrossLink
		if err := source.Pool.QueryRow(ctx, `
			select c.id::text, c.issue_key, r.to_id, position(r.to_id in c.body) > 0
			from refs r
			join comments c on c.id::text = r.from_id
			join issues si on si.key = c.issue_key
			join issues ti on ti.key = r.to_id
			where r.from_kind = 'comment' and r.to_kind = 'issue' and si.project_key <> ti.project_key
			order by position(r.to_id in c.body) > 0 desc, c.id
			limit 1`).Scan(&link.Comment, &link.Issue, &link.Target, &link.BodyNamesTarget); err != nil {
			return fmt.Errorf("find a cross-project reference in the fixture: %w", err)
		}
		rec, err := copyDatabase(ctx, storeTestCopyTarget{database: source}, copyOptions{
			Multiple: copyTestMultiple, PrivateProjects: []string{}, SkipMigrate: true,
			RecoveryPoint: time.Now().Add(-48 * time.Hour),
		})
		if err != nil {
			return fmt.Errorf("copy the fixture: %w", err)
		}
		facts.Record = rec
		copiedFixture.Lock()
		copiedFixture.facts = facts
		copiedFixture.Unlock()
		return nil
	})
	copiedFixture.Lock()
	defer copiedFixture.Unlock()
	if copiedFixture.facts == nil {
		t.Fatal("the copied fixture template was built by no populate of this binary")
	}
	return database, copiedFixture.facts
}

// replicaKey is key's issue in replica r of its project, whose clone held np issues: P-(n + r*np).
func replicaKey(t testing.TB, key string, np, r int) string {
	t.Helper()
	i := strings.LastIndexByte(key, '-')
	n, err := strconv.Atoi(key[i+1:])
	if i < 0 || err != nil {
		t.Fatalf("%q is no issue key", key)
	}
	return key[:i] + "-" + strconv.Itoa(n+r*np)
}

func projectOf(key string) string { return key[:strings.LastIndexByte(key, '-')] }

// replicaUUID is md5(id || ':' || r)::uuid, computed by the database the copy ran on.
func replicaUUID(t testing.TB, ctx context.Context, pool *store.Pool, id string, r int) string {
	t.Helper()
	var out string
	if err := pool.QueryRow(ctx, `select md5($1 || ':' || $2)::uuid::text`, id, strconv.Itoa(r)).Scan(&out); err != nil {
		t.Fatal(err)
	}
	return out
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

// TestTheCopyedServerReadsAndWritesAReplica starts the server built at the head on the copy,
// reads a replica issue, comments on it and reads the comment back, and makes a new issue whose
// number is past the replicas'.
func TestTheCopyedServerReadsAndWritesAReplica(t *testing.T) {
	t.Parallel()
	database, facts := openCopiedFixture(t)
	handler := newCopyTestServer(t, database)
	source := facts.CrossLink.Issue
	project := projectOf(source)
	key := replicaKey(t, source, facts.NP[project], copyTestMultiple-1)
	get := func(path string) string {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.Header.Set("X-Dispatch-User", "alice")
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s -> %d: %s", path, rec.Code, rec.Body.String())
		}
		return rec.Body.String()
	}
	if body := get("/api/v1/issues/" + key); !strings.Contains(body, `"key":"`+key+`"`) {
		t.Fatalf("GET /api/v1/issues/%s answered another issue: %.300s", key, body)
	}
	const words = "A comment written on a replica after the copy."
	copyTestPost(t, handler, "/api/v1/issues/"+key+"/comments", `{"body":"`+words+`"}`)
	if body := get("/api/v1/issues/" + key + "/comments"); !strings.Contains(body, words) {
		t.Fatalf("the comment on %s is not read back: %.300s", key, body)
	}
	var created struct {
		Key string `json:"key"`
	}
	if err := json.Unmarshal(copyTestPost(t, handler, "/api/v1/issues", `{"project":"`+project+`","title":"Written after the copy"}`), &created); err != nil {
		t.Fatal(err)
	}
	if want := fmt.Sprintf("%s-%d", project, copyTestMultiple*facts.NP[project]+1); created.Key != want {
		t.Fatalf("a new issue of %s after the copy is %s, want %s", project, created.Key, want)
	}
}

// TestAReindexOfACopiedTextKeepsTheReplicasBacklinks runs the server's reference rebuild over the
// copy (every comment and document text read again by refs.RebuildAll, which replaces the edges a
// text no longer names) and finds each replica's backlinks as its source's, and the replica
// comment's text within 10% of its source's bytes.
func TestAReindexOfACopiedTextKeepsTheReplicasBacklinks(t *testing.T) {
	t.Parallel()
	database, facts := openCopiedFixture(t)
	ctx := context.Background()
	link := facts.CrossLink
	comment := replicaUUID(t, ctx, database.Pool, link.Comment, 1)
	if _, err := refs.ReindexOwed(ctx, database.Pool, refs.Owed{Queue: refs.RefsGrammarOwed, Kind: "comment", ID: comment}, text.Origins{}); err != nil {
		t.Fatalf("re-index replica comment %s: %v", comment, err)
	}
	if _, err := refs.RebuildAll(ctx, database.Pool, text.Origins{}); err != nil {
		t.Fatalf("rebuild every reference of the copy: %v", err)
	}
	after, err := readCopyIssueFacts(ctx, database.Pool)
	if err != nil {
		t.Fatal(err)
	}
	failures := 0
	for key, src := range facts.Issues {
		for r := range copyTestMultiple {
			rk := replicaKey(t, key, facts.NP[src.Project], r)
			if got := after[rk].Backlinks; got != src.Backlinks {
				t.Errorf("after the rebuild %s holds %d backlinks, its source %s %d", rk, got, key, src.Backlinks)
				if failures++; failures > 20 {
					t.FailNow()
				}
			}
		}
	}
	var sourceBytes, replicaBytes int
	if err := database.Pool.QueryRow(ctx, `select octet_length(a.body), octet_length(b.body) from comments a, comments b where a.id = $1::uuid and b.id = $2::uuid`, link.Comment, comment).Scan(&sourceBytes, &replicaBytes); err != nil {
		t.Fatal(err)
	}
	if replicaBytes*10 > sourceBytes*11 || replicaBytes*10 < sourceBytes*9 {
		t.Errorf("replica comment %s holds %d bytes, its source %d", comment, replicaBytes, sourceBytes)
	}
}

// TestTheServersBootFillGivesEachCopiedDocumentItsVersionCount finds the copy's
// artifact_version_counts empty (copyRules omits it), and after the fill a server's boot runs
// (store.FillVersionCounts) one row for every artifact of the multiplied tables, replicas among
// them, holding that artifact's count of versions.
func TestTheServersBootFillGivesEachCopiedDocumentItsVersionCount(t *testing.T) {
	t.Parallel()
	database, _ := openCopiedFixture(t)
	ctx := context.Background()
	if kept := countTable(t, ctx, database.Pool, "artifact_version_counts"); kept != 0 {
		t.Fatalf("the copy left %d rows in artifact_version_counts; want none, for the server's boot fill to store", kept)
	}
	filled, err := store.FillVersionCounts(ctx, database.Pool)
	if err != nil {
		t.Fatalf("FillVersionCounts over the copy: %v", err)
	}
	if artifacts := countTable(t, ctx, database.Pool, "artifacts"); filled != artifacts {
		t.Errorf("the boot fill stored %d rows; want one for each of the copy's %d artifacts", filled, artifacts)
	}
	var replicas, wrong int64
	if err := database.Pool.QueryRow(ctx, `
		select (select count(*) from artifacts where id in (select md5(id::text || ':1')::uuid from artifacts)),
			(select count(*)
			   from artifacts a
			   left join artifact_version_counts c on c.artifact_id = a.id
			   left join (select artifact_id, count(*) as n from artifact_versions group by artifact_id) v on v.artifact_id = a.id
			  where c.version_count is distinct from coalesce(v.n, 0))`).Scan(&replicas, &wrong); err != nil {
		t.Fatalf("compare each artifact's stored count with its versions: %v", err)
	}
	if replicas == 0 || wrong != 0 {
		t.Errorf("after the boot fill, %d artifacts' stored counts differ from their versions (%d replicas of replica number 1 read); want none, over at least one replica", wrong, replicas)
	}
}

// TestAReplicaDocumentOpensWithItsVersionsText opens the room of a replica document whose text
// the copy rewrote and of one it left as it was, and finds each holding its newest version's
// markdown, with no version more than its source.
func TestAReplicaDocumentOpensWithItsVersionsText(t *testing.T) {
	t.Parallel()
	database, _ := openCopiedFixture(t)
	ctx := context.Background()
	persist := docs.NewPgVersioned(database)
	rows, err := database.Pool.Query(ctx, `
		with newest as (
			select distinct on (artifact_id) artifact_id, markdown from artifact_versions order by artifact_id, number desc
		)
		select ra.id::text, sa.id::text, rn.markdown, rn.markdown = sn.markdown,
			(select count(*) from artifact_versions where artifact_id = ra.id),
			(select count(*) from artifact_versions where artifact_id = sa.id)
		from artifacts sa
		join artifacts ra on ra.id = md5(sa.id::text || ':1')::uuid
		join newest sn on sn.artifact_id = sa.id
		join newest rn on rn.artifact_id = ra.id
		where sa.kind = 'doc' and (rn.markdown <> sn.markdown or exists (select 1 from doc_updates u where u.artifact_id = sa.id))
		order by rn.markdown = sn.markdown, sa.id`)
	if err != nil {
		t.Fatal(err)
	}
	type room struct {
		replica, source, markdown string
		same                      bool
		versions, sourceVersions  int
	}
	var rewritten, kept *room
	for rows.Next() {
		var x room
		if err := rows.Scan(&x.replica, &x.source, &x.markdown, &x.same, &x.versions, &x.sourceVersions); err != nil {
			t.Fatal(err)
		}
		if !x.same && rewritten == nil {
			rewritten = &x
		}
		if x.same && kept == nil {
			kept = &x
		}
	}
	rows.Close()
	if rewritten == nil || kept == nil {
		t.Fatalf("the copy holds no replica document both rewritten (%v) and kept (%v)", rewritten != nil, kept != nil)
	}
	for _, x := range []*room{rewritten, kept} {
		if x.versions != x.sourceVersions {
			t.Errorf("replica document %s holds %d versions, its source %d", x.replica, x.versions, x.sourceVersions)
		}
		loaded, err := persist.Load(ctx, x.replica)
		if err != nil {
			t.Fatalf("open the room of %s: %v", x.replica, err)
		}
		doc := crdt.New()
		if err := crdt.ApplyUpdateV1(doc, loaded.Update, nil); err != nil {
			t.Fatalf("apply the room of %s: %v", x.replica, err)
		}
		tree, err := pmdoc.Read(doc.GetXmlFragment("prosemirror"))
		if err != nil {
			t.Fatal(err)
		}
		got, err := pmdoc.Render(tree)
		if err != nil {
			t.Fatal(err)
		}
		parsed, err := pmdoc.ParseRendering(x.markdown)
		if err != nil {
			t.Fatal(err)
		}
		want, err := pmdoc.Render(parsed)
		if err != nil {
			t.Fatal(err)
		}
		if got != want {
			t.Errorf("the room of replica document %s (rewritten %v) holds\n%q\nnot its newest version's\n%q", x.replica, !x.same, got, want)
		}
	}
}

// writeResumeCopySource writes a small but complete copy source through an in-process server that
// stops before the test copies (newCopyTestServer shuts its workers down on cleanup), so no server
// writes while the copy runs. It is the fixture of TestCopyResumesWhereItStopped and
// TestCopyResetsTheSearchItemsFillSoTheServerRebuildsIt, standing in for the shared seeded fixture
// (openCopyFixture) so each runs in seconds: a project with four issues, each carrying a spec
// document and its version, a comment, an ask and a message, a check result recorded against a
// verification document, and two stored sessions, so every kind of R1 (copyTestKinds) and every
// searchable kind search_items holds (issue, document, comment, ask, message) has rows the copy
// multiplies. The number of replicate steps the copy takes
// is set by the schema (one per replicate table per replica, run even over an empty table), not by
// the row counts, so StopAfterSteps still stops the copy partway through here.
func writeResumeCopySource(t *testing.T, database *store.Store) {
	t.Helper()
	ctx := context.Background()
	t.Run("write resume source", func(t *testing.T) {
		handler := newCopyTestServer(t, database)
		copyTestPost(t, handler, "/api/v1/projects", `{"key":"RES","name":"Resume source"}`)
		for i := 1; i <= 4; i++ {
			key := "RES-" + strconv.Itoa(i)
			copyTestPost(t, handler, "/api/v1/issues", `{"project":"RES","title":"`+copySmallTitles[i-1]+`","spec":"# Spec\n\nCopied text.\n"}`)
			copyTestPost(t, handler, "/api/v1/issues/"+key+"/comments", `{"body":"A comment on the copied issue."}`)
			copyTestPost(t, handler, "/api/v1/issues/"+key+"/messages", `{"body":"A message on the copied issue."}`)
			copyTestPost(t, handler, "/api/v1/issues/"+key+"/asks", `{"question":"Ship `+key+`?","urgency":"low","options":[{"label":"Yes","description":"Ship"}]}`)
			checkID := "k" + strconv.Itoa(i)
			verification := ":::check{#" + checkID + " surface=\"cli\" run=\"go test ./...\" negative_control=\"Break the fixture check.\"}\nResume verification check.\n:::\n"
			artifactBody, err := json.Marshal(map[string]any{"name": "verification.md", "content": verification})
			if err != nil {
				t.Fatal(err)
			}
			copyTestPost(t, handler, "/api/v1/issues/"+key+"/artifacts", string(artifactBody))
			resultBody, err := json.Marshal(map[string]any{
				"check": checkID, "surface": "cli", "run": "go test ./...",
				"observed":         "fixture check " + checkID + " passed",
				"commit":           fmt.Sprintf("%040x", i),
				"negative_control": "fails when broken", "verdict": "pass",
			})
			if err != nil {
				t.Fatal(err)
			}
			copyTestPost(t, handler, "/api/v1/issues/"+key+"/results", string(resultBody))
		}
	})
	for i := 1; i <= 2; i++ {
		sid := "resume-session-" + strconv.Itoa(i)
		if _, err := database.Pool.Exec(ctx, `insert into session_titles (session_id, title, titled_at) values ($1, $2, now()) on conflict (session_id) do nothing`, sid, fmt.Sprintf("Resume session %d", i)); err != nil {
			t.Fatalf("insert session_titles: %v", err)
		}
		if _, err := database.Pool.Exec(ctx, `insert into session_owners (session_id, login, first_at) values ($1, 'alice', now())`, sid); err != nil {
			t.Fatalf("insert session_owners: %v", err)
		}
	}
}

// TestCopyResumesWhereItStopped stops a copy after a few of its replicate steps, runs it again
// under the same copy id, and finds each kind exactly three times, the census the first run
// counted, and every step of public.loadtest_copy_progress written once.
func TestCopyResumesWhereItStopped(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	writeResumeCopySource(t, database)
	ctx := context.Background()
	before := map[string]int64{}
	for _, kind := range append(slices.Clone(copyTestKinds), copyKindWorkflowNodes, copyKindWorkflowTuples) {
		before[kind] = countTable(t, ctx, database.Pool, kind)
	}
	opts := copyOptions{CopyID: "resume-test", Multiple: copyTestMultiple, PrivateProjects: []string{}, SkipMigrate: true, StopAfterSteps: 40, RecoveryPoint: time.Now().UTC()}
	if _, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), opts); !errors.Is(err, errCopyStopped) {
		t.Fatalf("the first run of the copy ended with %v, want errCopyStopped", err)
	}
	var stepsDone int
	if err := database.Pool.QueryRow(ctx, `select count(*) from public.loadtest_copy_progress where copy_id = 'resume-test' and step = 'replicate'`).Scan(&stepsDone); err != nil {
		t.Fatal(err)
	}
	if stepsDone != 40 {
		t.Fatalf("the stopped copy wrote %d replicate steps, want 40", stepsDone)
	}
	opts.StopAfterSteps = 0
	rec, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), opts)
	if err != nil {
		t.Fatalf("the resumed copy: %v", err)
	}
	for _, k := range rec.Kinds {
		if k.Clone != before[k.Kind] {
			t.Errorf("the resumed copy's census counts %d %s, the clone held %d", k.Clone, k.Kind, before[k.Kind])
		}
	}
	for _, kind := range copyTestKinds {
		if after := countTable(t, ctx, database.Pool, kind); after != copyTestMultiple*before[kind] {
			t.Errorf("%s after the resumed copy: %d, want %d", kind, after, copyTestMultiple*before[kind])
		}
	}
	var twice int
	if err := database.Pool.QueryRow(ctx, `select count(*) from (select step, table_name, replica from public.loadtest_copy_progress where copy_id = 'resume-test' group by 1, 2, 3 having count(*) > 1) d`).Scan(&twice); err != nil {
		t.Fatal(err)
	}
	if twice != 0 {
		t.Errorf("%d steps of the copy are written twice", twice)
	}
}

// embeddingsHNSWIndexes reads every HNSW index of embeddings from the catalog, by its access
// method, each name to its definition (pg_get_indexdef).
func embeddingsHNSWIndexes(t *testing.T, ctx context.Context, pool *store.Pool) map[string]string {
	t.Helper()
	rows, err := pool.Query(ctx, `select i.relname::text, pg_get_indexdef(i.oid)
		from pg_index x join pg_class i on i.oid = x.indexrelid join pg_am a on a.oid = i.relam
		where x.indrelid = 'public.embeddings'::regclass and a.amname = 'hnsw'`)
	if err != nil {
		t.Fatalf("read the HNSW indexes of embeddings: %v", err)
	}
	indexes := map[string]string{}
	var name, definition string
	if _, err := pgx.ForEachRow(rows, []any{&name, &definition}, func() error {
		indexes[name] = definition
		return nil
	}); err != nil {
		t.Fatalf("read the HNSW indexes of embeddings: %v", err)
	}
	return indexes
}

// migratedHNSWIndexes reads the HNSW indexes of embeddings the migrated database holds before a
// copy, whatever the migrations and the store's retired indexes (store.RetiredIndexes) leave, and
// requires one at least, so the copy has an index to rebuild.
func migratedHNSWIndexes(t *testing.T, ctx context.Context, pool *store.Pool) map[string]string {
	t.Helper()
	indexes := embeddingsHNSWIndexes(t, ctx, pool)
	if len(indexes) == 0 {
		t.Fatal("the migrated database holds no HNSW index on embeddings, so the copy rebuilds none")
	}
	return indexes
}

// requireHNSWIndexesRebuilt requires embeddings to hold exactly the HNSW indexes it held before
// the copy, each with the definition it had.
func requireHNSWIndexesRebuilt(t *testing.T, ctx context.Context, pool *store.Pool, before map[string]string) {
	t.Helper()
	after := embeddingsHNSWIndexes(t, ctx, pool)
	for name, definition := range before {
		got, ok := after[name]
		switch {
		case !ok:
			t.Errorf("the copy left no HNSW index %s on embeddings", name)
		case got != definition:
			t.Errorf("the copy rebuilt %s as %q, the migrations built it as %q", name, got, definition)
		}
	}
	for name := range after {
		if _, ok := before[name]; !ok {
			t.Errorf("the copy left an HNSW index %s on embeddings that the migrated database did not hold", name)
		}
	}
}

// TestCopyRebuildsTheEmbeddingsIndex copies a small source and finds every HNSW index of
// embeddings the migrated database held before the copy present after it with the same
// definition, and checkCopyComplete refusing a copy whose buildindex step is missing. A check
// constraint refuses timestamp updates and replica writes while any HNSW index remains live, so the
// copy must drop every index before the shift, not merely before writing replicas.
func TestCopyRebuildsTheEmbeddingsIndex(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	writeSmallCopySource(t, database, "HNSW", 2)
	before := migratedHNSWIndexes(t, ctx, database.Pool)
	if _, err := database.Pool.Exec(ctx, `
		create function public.loadtest_hnsw_dropped() returns boolean language sql stable as $$
			select not exists (
				select 1 from pg_index x
				join pg_class i on i.oid = x.indexrelid join pg_am a on a.oid = i.relam
				where x.indrelid = 'public.embeddings'::regclass and a.amname = 'hnsw'
			)
		$$;
		alter table public.issues add constraint loadtest_hnsw_dropped
			check (public.loadtest_hnsw_dropped()) not valid
	`); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(ctx, "update public.issues set updated_at = updated_at + interval '1 second'"); err == nil {
		t.Fatal("the timestamp-update control passed with live HNSW indexes")
	} else {
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || pgErr.Code != "23514" || pgErr.ConstraintName != "loadtest_hnsw_dropped" {
			t.Fatalf("the timestamp-update control returned %v, want the live-index constraint refusal", err)
		}
		t.Log("control: a timestamp update with live HNSW indexes was refused by loadtest_hnsw_dropped (23514)")
	}
	opts := copyOptions{
		CopyID: "hnsw-test", Multiple: copyTestMultiple, PrivateProjects: []string{}, SkipMigrate: true,
		RecoveryPoint: time.Now().Add(-72 * time.Hour).UTC(),
	}
	if _, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), opts); err != nil {
		t.Fatalf("copyDatabase: %v", err)
	}
	requireHNSWIndexesRebuilt(t, ctx, database.Pool, before)
	if err := checkCopyComplete(ctx, database, "hnsw-test", nil); err != nil {
		t.Fatalf("checkCopyComplete on a finished copy: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `delete from public.loadtest_copy_progress where copy_id = 'hnsw-test' and step = $1`, copyStepBuildIndex); err != nil {
		t.Fatal(err)
	}
	if err := checkCopyComplete(ctx, database, "hnsw-test", nil); err == nil {
		t.Fatal("checkCopyComplete passed a copy whose buildindex step is missing")
	}
}

// TestCopyResumedAfterTheIndexDropRebuildsEveryHNSWIndex stops a copy at its first replicate step,
// after its dropindex step and before its buildindex step (StopAfterSteps counts replicate
// steps), finds no HNSW index of embeddings there, then resumes the copy under the same copy id
// and finds every HNSW index the migrated database held back with the same definition: the
// resumed copy rebuilds them from the definitions the drop step recorded, since the catalog no
// longer holds them.
func TestCopyResumedAfterTheIndexDropRebuildsEveryHNSWIndex(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	writeSmallCopySource(t, database, "HNSW", 2)
	before := migratedHNSWIndexes(t, ctx, database.Pool)
	opts := copyOptions{CopyID: "hnsw-resume", Multiple: copyTestMultiple, PrivateProjects: []string{}, SkipMigrate: true, StopAfterSteps: 1, RecoveryPoint: time.Now().UTC()}
	if _, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), opts); !errors.Is(err, errCopyStopped) {
		t.Fatalf("the first run of the copy ended with %v, want errCopyStopped", err)
	}
	for step, want := range map[string]bool{copyStepDropIndex: true, copyStepBuildIndex: false} {
		var done bool
		if err := database.Pool.QueryRow(ctx, `select exists (select 1 from public.loadtest_copy_progress where copy_id = 'hnsw-resume' and step = $1)`, step).Scan(&done); err != nil {
			t.Fatal(err)
		}
		if done != want {
			t.Fatalf("the stopped copy's %s step done = %t, want %t", step, done, want)
		}
	}
	if left := embeddingsHNSWIndexes(t, ctx, database.Pool); len(left) > 0 {
		t.Fatalf("after the copy's dropindex step embeddings still holds the HNSW indexes %v", slices.Sorted(maps.Keys(left)))
	}
	opts.StopAfterSteps = 0
	if _, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), opts); err != nil {
		t.Fatalf("the resumed copy: %v", err)
	}
	requireHNSWIndexesRebuilt(t, ctx, database.Pool, before)
}

// TestEachReplicaTakesARankOfItsOwnInOrder copies two projects at m = 3 and verifies that every
// issue in each project holds a distinct base-62 rank, every replica's rank sits strictly between
// its source's rank and the next source's rank (and after the last source's rank for the project's
// last issue), and a server built at the head moves a replica issue between two others with no error.
func TestEachReplicaTakesARankOfItsOwnInOrder(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	writeSmallCopySource(t, database, "RNKA", 4)
	writeSmallCopySource(t, database, "RNKB", 3)

	type rankedIssue struct {
		key  string
		rank string
	}
	readProjectRanks := func(project string) []rankedIssue {
		t.Helper()
		rows, err := database.Pool.Query(ctx, `select key, rank from issues where project_key = $1 order by rank collate "C", key`, project)
		if err != nil {
			t.Fatalf("read ranks for %s: %v", project, err)
		}
		defer rows.Close()
		var out []rankedIssue
		for rows.Next() {
			var r rankedIssue
			if err := rows.Scan(&r.key, &r.rank); err != nil {
				t.Fatal(err)
			}
			out = append(out, r)
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		return out
	}

	srcByProject := map[string][]rankedIssue{
		"RNKA": readProjectRanks("RNKA"),
		"RNKB": readProjectRanks("RNKB"),
	}
	np := map[string]int{"RNKA": 4, "RNKB": 3}

	if _, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), copyOptions{
		Multiple:        copyTestMultiple,
		PrivateProjects: []string{},
		SkipMigrate:     true,
		RecoveryPoint:   time.Now().UTC(),
	}); err != nil {
		t.Fatalf("copyDatabase: %v", err)
	}

	for _, project := range []string{"RNKA", "RNKB"} {
		after := readProjectRanks(project)
		src := srcByProject[project]
		if len(after) != len(src)*copyTestMultiple {
			t.Fatalf("%s holds %d issues after copy, want %d", project, len(after), len(src)*copyTestMultiple)
		}
		// All ranks in the project must be strictly increasing (hence distinct) in C byte order.
		byKey := map[string]string{}
		for i, r := range after {
			byKey[r.key] = r.rank
			if i > 0 && after[i-1].rank >= r.rank {
				t.Errorf("%s ranks not strictly increasing: %s (%q) >= %s (%q)", project, after[i-1].key, after[i-1].rank, r.key, r.rank)
			}
		}
		// Every replica sits next to its source, strictly between its source and the next source.
		for idx, s := range src {
			prev := s.rank
			next := ""
			if idx+1 < len(src) {
				next = src[idx+1].rank
			}
			if got := byKey[s.key]; got != s.rank {
				t.Errorf("%s source rank changed from %q to %q", s.key, s.rank, got)
			}
			for r := 1; r < copyTestMultiple; r++ {
				rkKey := replicaKey(t, s.key, np[project], r)
				got, ok := byKey[rkKey]
				if !ok {
					t.Fatalf("missing replica %s", rkKey)
				}
				if got <= prev {
					t.Errorf("%s rank %q is not strictly after %q", rkKey, got, prev)
				}
				if next != "" && got >= next {
					t.Errorf("%s rank %q is not strictly before next source %s (%q)", rkKey, got, src[idx+1].key, next)
				}
				prev = got
			}
		}
	}

	// Start a server built at the head and move a replica issue between two others via PATCH /api/v1/issues/{key}.
	handler := newCopyTestServer(t, database)
	afterA := readProjectRanks("RNKA")
	// Pick a replica issue (e.g. RNKA-5, replica 1 of RNKA-1) and place it between two other issues.
	targetKey := replicaKey(t, "RNKA-1", np["RNKA"], 1)
	afterKey := afterA[len(afterA)-2].key
	beforeKey := afterA[len(afterA)-1].key
	patchBody := fmt.Sprintf(`{"rank":{"after":%q,"before":%q}}`, afterKey, beforeKey)
	req := httptest.NewRequest(http.MethodPatch, "/api/v1/issues/"+targetKey, strings.NewReader(patchBody))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Dispatch-User", "alice")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("PATCH rank on replica %s (%s): status=%d body=%s", targetKey, patchBody, rec.Code, rec.Body.String())
	}

	moved := readProjectRanks("RNKA")
	movedByKey := map[string]string{}
	for _, r := range moved {
		movedByKey[r.key] = r.rank
	}
	if movedByKey[afterKey] >= movedByKey[targetKey] || movedByKey[targetKey] >= movedByKey[beforeKey] {
		t.Fatalf("moved replica %s rank %q is not strictly between %s (%q) and %s (%q)",
			targetKey, movedByKey[targetKey], afterKey, movedByKey[afterKey], beforeKey, movedByKey[beforeKey])
	}
}

// TestCopyReplicatesSearchTextVersions proves that search_text_versions is kept and replicated
// (not emptied and rebuilt with FillToHorizon), holding m times the source's rows with each
// replica's keys, ids and search vectors, even when the event log holds an event payload that
// FillToHorizon cannot read. STV-1's spec is edited once and its first version stored as a delta,
// so each replica's rows that name that version hold the words only its text has.
func TestCopyReplicatesSearchTextVersions(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	writeSmallCopySource(t, database, "STV", 3)
	var spec string
	if err := database.Pool.QueryRow(ctx, `select id::text from artifacts where issue_key = 'STV-1' and is_primary`).Scan(&spec); err != nil {
		t.Fatalf("read the spec of STV-1: %v", err)
	}
	t.Run("edit STV-1's spec", func(t *testing.T) {
		copyTestPost(t, newCopyTestServer(t, database), "/api/v1/artifacts/"+spec+"/edits",
			`{"ops":[{"op":"replace","find":"Copied text.","with":"Edited text."}]}`)
	})
	storeVersionAsDelta(t, ctx, database.Pool, spec, 1)

	// Populate search_text_versions from the real server writes.
	if err := textversions.FillToHorizon(ctx, database, events.NewHorizon(database.Pool), versions.HeadForm); err != nil {
		t.Fatalf("FillToHorizon before copy: %v", err)
	}
	before := countTable(t, ctx, database.Pool, "search_text_versions")
	if before == 0 {
		t.Fatal("search_text_versions held 0 rows before copy")
	}
	// Make the first event's payload unreadable so FillToHorizon would stop at event 1 if the copy
	// tried to empty and rebuild search_text_versions instead of replicating it.
	if _, err := database.Pool.Exec(ctx, `
		update events set payload = '{}'::jsonb where id = (select min(id) from events)
	`); err != nil {
		t.Fatalf("corrupt first event payload: %v", err)
	}

	if _, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), copyOptions{
		Multiple:        copyTestMultiple,
		PrivateProjects: []string{},
		SkipMigrate:     true,
		RecoveryPoint:   time.Now().UTC(),
	}); err != nil {
		t.Fatalf("copyDatabase: %v", err)
	}

	after := countTable(t, ctx, database.Pool, "search_text_versions")
	if after != before*copyTestMultiple {
		t.Fatalf("search_text_versions holds %d rows after copy, want %d (%d * %d)", after, before*copyTestMultiple, before, copyTestMultiple)
	}
	// Every replica issue and comment must hold its own search_text_versions row with a matching search vector.
	for r := range copyTestMultiple {
		key := replicaKey(t, "STV-1", 3, r)
		var n int
		if err := database.Pool.QueryRow(ctx, `
			select count(*) from search_text_versions
			where kind = 'issue' and id = $1 and issue_key = $1 and project_key = 'STV'
			  and search @@ plainto_tsquery('english', $1)
		`, key).Scan(&n); err != nil {
			t.Fatalf("check search_text_versions for %s: %v", key, err)
		}
		if n == 0 {
			t.Errorf("search_text_versions holds no matching issue row for %s", key)
		}
		var commentRows int
		if err := database.Pool.QueryRow(ctx, `
			select count(*) from search_text_versions v
			join comments c on c.id::text = v.id
			where v.kind = 'comment' and v.issue_key = $1 and c.issue_key = $1
		`, key).Scan(&commentRows); err != nil {
			t.Fatalf("check comment search_text_versions for %s: %v", key, err)
		}
		if commentRows == 0 {
			t.Errorf("search_text_versions holds no matching comment row for %s", key)
		}
		// "copied" is a word of version 1's text alone: version 2 replaced it.
		for _, named := range []struct {
			number int
			holds  bool
		}{{1, true}, {2, false}} {
			var rows, matched int
			if err := database.Pool.QueryRow(ctx, `
				select count(*), count(*) filter (where search @@ plainto_tsquery('english', 'copied'))
				from search_text_versions
				where kind = 'issue' and id = $1 and spec_version = $2
			`, key, named.number).Scan(&rows, &matched); err != nil {
				t.Fatalf("read the rows of %s that name version %d of its spec: %v", key, named.number, err)
			}
			want := 0
			if named.holds {
				want = rows
			}
			if rows == 0 || matched != want {
				t.Errorf("%d of the %d rows of %s that name version %d of its spec hold the word \"copied\", want %d", matched, rows, key, named.number, want)
			}
		}
	}
	// The fill cursor must have advanced to the copy's newest event.
	var cursorID, maxEventID int64
	if err := database.Pool.QueryRow(ctx, `select (select event_id from search_text_versions_fill where id = 1), (select max(id) from events)`).Scan(&cursorID, &maxEventID); err != nil {
		t.Fatal(err)
	}
	if cursorID != maxEventID {
		t.Errorf("search_text_versions_fill.event_id = %d, want max(events.id) = %d", cursorID, maxEventID)
	}
}

// TestTheCopyOfASettledCloneOwesNoDecisionsBackfill copies a clone whose asks and ask_followers
// rows each name their node, as production's do once its decisions step has run, and finds the
// copy owing that step's backfill nothing (graphcensus.AsksOwed): the copy writes each replica's
// node_kind and node_address beside each replica's graph_nodes, so a server's first boot on a copy
// of production runs no backfill (docs.DecisionStep.Boot). Its control copies the same source with
// the ask's node columns null, as a row a release before them wrote holds them, and finds every
// replica of that row owed, so the copy carries what the clone owes in both directions: it neither
// drops a marker the clone holds nor sets one the clone left unset.
func TestTheCopyOfASettledCloneOwesNoDecisionsBackfill(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const followerSession = "backfill-follower"

	// writeSource writes project key with two issues and an ask on the first, and has a session
	// follow the ask, through a server that stops before the test copies, so every row is one the
	// server wrote with its node. It answers the ask's id.
	writeSource := func(t *testing.T, database *store.Store, key string) string {
		t.Helper()
		var askID string
		if !t.Run("write "+key, func(t *testing.T) {
			handler := newCopyTestServer(t, database)
			copyTestPost(t, handler, "/api/v1/projects", `{"key":"`+key+`","name":"Decisions backfill"}`)
			for _, title := range copySmallTitles[:2] {
				copyTestPost(t, handler, "/api/v1/issues", `{"project":"`+key+`","title":"`+title+`","spec":"# Spec\n\nCopied text.\n"}`)
			}
			raw := copyTestPost(t, handler, "/api/v1/issues/"+key+"-1/asks", `{"question":"Ship `+key+`-1?","urgency":"low","options":[{"label":"Yes","description":"Ship"}]}`)
			var ask struct {
				ID string `json:"id"`
			}
			if err := json.Unmarshal(raw, &ask); err != nil || ask.ID == "" {
				t.Fatalf("decode the ask from %s: %v", raw, err)
			}
			askID = ask.ID
			// A person's sign-in may put any session on an ask's followers, and sends no body
			// (api's changeAskFollower), so the test's signed-in login adds the session itself.
			req := httptest.NewRequest(http.MethodPut, "/api/v1/asks/"+askID+"/followers/"+followerSession, nil)
			req.Header.Set("X-Dispatch-User", "alice")
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			if rec.Code != http.StatusNoContent {
				t.Fatalf("PUT /api/v1/asks/%s/followers/%s -> %d: %s", askID, followerSession, rec.Code, rec.Body.String())
			}
		}) {
			t.FailNow()
		}
		return askID
	}
	// nodeRows counts the asks and ask_followers rows, and of each the rows that name no node.
	type nodeRows struct {
		Asks, AsksUnmarked, Followers, FollowersUnmarked int64
	}
	count := func(t *testing.T, database *store.Store) nodeRows {
		t.Helper()
		var n nodeRows
		if err := database.Pool.QueryRow(ctx, `
			select (select count(*) from asks), (select count(*) from asks where node_kind is null),
			       (select count(*) from ask_followers), (select count(*) from ask_followers where node_kind is null)
		`).Scan(&n.Asks, &n.AsksUnmarked, &n.Followers, &n.FollowersUnmarked); err != nil {
			t.Fatalf("count the asks and their followers: %v", err)
		}
		return n
	}
	owed := func(t *testing.T, database *store.Store) bool {
		t.Helper()
		owed, err := graphcensus.AsksOwed(ctx, database)
		if err != nil {
			t.Fatalf("graphcensus.AsksOwed: %v", err)
		}
		return owed
	}
	copyAt := func(t *testing.T, database *store.Store, copyID string) {
		t.Helper()
		if _, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), copyOptions{
			CopyID:          copyID,
			Multiple:        copyTestMultiple,
			PrivateProjects: []string{},
			SkipMigrate:     true,
			RecoveryPoint:   time.Now().UTC(),
		}); err != nil {
			t.Fatalf("copyDatabase: %v", err)
		}
	}

	settled := storetest.Open(t)
	writeSource(t, settled, "SETTLED")
	source := count(t, settled)
	if source.Asks != 1 || source.Followers == 0 || source.AsksUnmarked != 0 || source.FollowersUnmarked != 0 {
		t.Fatalf("the settled source holds %+v, want one ask and at least one follower, each naming its node", source)
	}
	if owed(t, settled) {
		t.Fatal("the settled source owes the decisions backfill before the copy, so the server wrote a row that names no node")
	}
	copyAt(t, settled, "settled-backfill")
	if owed(t, settled) {
		t.Error("the copy of the settled source owes the decisions backfill, so a server's first boot on it would run the backfill")
	}
	want := nodeRows{Asks: copyTestMultiple * source.Asks, Followers: copyTestMultiple * source.Followers}
	if got := count(t, settled); got != want {
		t.Errorf("the copy of the settled source holds %+v, want %+v: %d times the source's asks and followers, each naming its node", got, want, copyTestMultiple)
	}

	// The control: the same source, its ask's node columns null as a row a release before them
	// wrote holds them, which the decisions step's backfill owes.
	unsettled := storetest.Open(t)
	askID := writeSource(t, unsettled, "OWED")
	if _, err := unsettled.Pool.Exec(ctx, `update asks set node_kind = null, node_address = null where id = $1`, askID); err != nil {
		t.Fatalf("unmark the ask %s: %v", askID, err)
	}
	if !owed(t, unsettled) {
		t.Fatal("the source whose ask names no node owes the decisions backfill nothing before the copy")
	}
	copyAt(t, unsettled, "owed-backfill")
	if !owed(t, unsettled) {
		t.Error("the copy of the source whose ask names no node owes the decisions backfill nothing, so the copy marked a row the clone left unmarked")
	}
	if got := count(t, unsettled); got.Asks != copyTestMultiple || got.AsksUnmarked != copyTestMultiple {
		t.Errorf("the copy of the source whose ask names no node holds %+v, want %d asks, each naming no node", got, copyTestMultiple)
	}
}
