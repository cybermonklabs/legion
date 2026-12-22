package creationhold

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const n = GateBlocksFromDispatch

func requireHolding(t *testing.T, hold Hold, when string, want ...Holding) {
	t.Helper()
	if got := hold.Holding(); !slices.Equal(got, want) {
		t.Fatalf("%s: the holding daemons are %+v, want %+v", when, got, want)
	}
	if held := hold.Roll || len(want) > 0; hold.Held() != held {
		t.Fatalf("%s: Held() = %t, want %t", when, hold.Held(), held)
	}
}

// Every daemon legion_settings names counts, not only the document's project's own (DOC's), since
// a root's gate basis can be another project's spec; one whose row is removed counts no more,
// whatever its requests declare, while its declaration stays among those the read saw.
func TestEveryNamedDaemonHoldsCreation(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	project(t, database, "DOC", "D1", "D2", "D3")
	name(t, database, "DOC", "D1", "D2")
	declare(t, database.Pool, discard, "DOC", new(n), start)
	declare(t, database.Pool, discard, "D1", new(n), start)

	requireHolding(t, read(t, database.Pool, start), "D1 at N and D2 with no record", Holding{Project: "D2", Cause: CauseNone})

	declare(t, database.Pool, discard, "D2", new(n), start)
	requireHolding(t, read(t, database.Pool, start), "every named daemon at N")

	name(t, database, "D3")
	requireHolding(t, read(t, database.Pool, start), "D3 named with no record", Holding{Project: "D3", Cause: CauseNone})

	declare(t, database.Pool, discard, "D3", new(n-1), start)
	exec(t, database, `delete from legion_settings where project = 'D3'`)
	hold := read(t, database.Pool, start)
	requireHolding(t, hold, "D3's row removed while it declares below N")
	if want := (Declaration{Project: "D3", Contract: new(n - 1)}); !slices.ContainsFunc(hold.Declared, func(d Declaration) bool {
		return d.Project == want.Project && d.Contract != nil && *d.Contract == *want.Contract
	}) {
		t.Fatalf("the declarations the read saw are %+v, want D3's among them: Declared holds every recorded declaration, named or not", hold.Declared)
	}
	declare(t, database.Pool, discard, "D3", nil, start)
	requireHolding(t, read(t, database.Pool, start), "D3's row removed while it declares none")
}

// A record at N lapses once no request renewed it for more than two periods (10 minutes); a record
// below N holds by its number, lapsed or not.
func TestARecordNotRenewedForTwoPeriodsHoldsCreation(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	project(t, database, "D1")
	name(t, database, "D1")
	clock := clocktest.New(start)
	declare(t, database.Pool, discard, "D1", new(n), clock.Now())

	clock.Advance(9 * time.Minute)
	hold := read(t, database.Pool, clock.Now())
	requireHolding(t, hold, "D1 at N renewed 9 minutes ago")
	if hold.Rows[0].Lapsed {
		t.Fatalf("D1 at N renewed 9 minutes ago reads lapsed: %+v", hold.Rows)
	}

	clock.Advance(2 * time.Minute)
	hold = read(t, database.Pool, clock.Now())
	requireHolding(t, hold, "D1 at N renewed 11 minutes ago", Holding{Project: "D1", Cause: CauseLapsed})
	if !hold.Rows[0].Lapsed {
		t.Fatalf("D1 at N renewed 11 minutes ago reads not lapsed: %+v", hold.Rows)
	}

	declare(t, database.Pool, discard, "D1", new(n-1), clock.Now())
	clock.Advance(11 * time.Minute)
	hold = read(t, database.Pool, clock.Now())
	requireHolding(t, hold, "D1 below N renewed 11 minutes ago", Holding{Project: "D1", Cause: CauseBelow, Contract: n - 1})
	if hold.Rows[0].Lapsed {
		t.Fatalf("D1 below N reads lapsed: %+v; only a daemon at N or above lapses", hold.Rows)
	}
}

// A daemon with no record and one whose latest request carried no header are one cause, none,
// shown alike: both have not told Dispatch that they read lists.
func TestADaemonWithNoRecordOrNoHeaderIsNamedWithOneWording(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	project(t, database, "D1", "D2")
	name(t, database, "D1", "D2")
	declare(t, database.Pool, discard, "D2", nil, start)

	hold := read(t, database.Pool, start)
	requireHolding(t, hold, "D1 with no record and D2 with no header",
		Holding{Project: "D1", Cause: CauseNone}, Holding{Project: "D2", Cause: CauseNone})
	shown := shownJSON(t, hold.For(model.Viewer{Sees: []string{"D1", "D2"}}))
	if want := `{"state":"held","roll":false,"daemons":[{"project":"D1","cause":"none"},{"project":"D2","cause":"none"}],"hidden":false}`; shown != want {
		t.Fatalf("shown %s, want %s: no record and no header are one cause, with no number", shown, want)
	}
}

// Each change of a daemon's recorded number writes one line with both numbers; a request that
// changes none writes no line, whether or not it renews the record.
func TestEachChangeOfADeclarationWritesOneLine(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	var written lines
	log := written.logger()
	clock := clocktest.New(start)
	requireLine := func(when string, old, declared any) {
		t.Helper()
		taken := written.take(t)
		if len(taken) != 1 {
			t.Fatalf("%s wrote %d lines, want 1: %v", when, len(taken), taken)
		}
		line := taken[0]
		want := map[string]any{
			"msg": declarationMessage, "schema": DeclarationSchema, "project": "D1",
			"old": old, "new": declared, "revision": testRevision, "at": clock.Now().UTC().Format(time.RFC3339Nano),
		}
		for key, value := range want {
			if fmt.Sprint(line[key]) != fmt.Sprint(value) {
				t.Fatalf("%s wrote %v, whose %s is %v, want %v", when, line, key, line[key], value)
			}
		}
	}
	requireNoLine := func(when string) {
		t.Helper()
		if taken := written.take(t); len(taken) != 0 {
			t.Fatalf("%s wrote %v, want no line", when, taken)
		}
	}

	declare(t, database.Pool, log, "D1", new(n), clock.Now())
	requireLine("no row to N", "none", n)

	clock.Advance(time.Second)
	declare(t, database.Pool, log, "D1", new(n), clock.Now())
	requireNoLine("N to N inside a renewal")
	clock.Advance(2 * time.Minute)
	declare(t, database.Pool, log, "D1", new(n), clock.Now())
	requireNoLine("N to N with a renewal due")
	var renewed time.Time
	if err := database.Pool.QueryRow(context.Background(), `select renewed_at from legion_daemon_declarations where project = 'D1'`).Scan(&renewed); err != nil {
		t.Fatal(err)
	}
	if !renewed.Equal(clock.Now()) {
		t.Fatalf("D1 renewed at %s, want %s: a request after a fifth of the period renews the record", renewed, clock.Now())
	}

	clock.Advance(time.Second)
	declare(t, database.Pool, log, "D1", new(n+1), clock.Now())
	requireLine("N to N+1", n, n+1)
	clock.Advance(time.Second)
	declare(t, database.Pool, log, "D1", new(n-1), clock.Now())
	requireLine("N+1 to a number below N", n+1, n-1)
	clock.Advance(time.Second)
	declare(t, database.Pool, log, "D1", nil, clock.Now())
	requireLine("a number below N to none", n-1, "none")
}

// At a period of 20 s, a daemon whose requests come once a period, alternately to two processes
// of one database, is never lapsed: each request renews once a fifth of the period has passed, so
// the record is never older than one period at a read.
//
//nolint:paralleltest // SetLeasePeriodForTest sets the package's lease period, which every other test reads.
func TestARenewingDaemonNeverLapsesAtAShortenedPeriod(t *testing.T) {
	const period = 20 * time.Second
	t.Cleanup(SetLeasePeriodForTest(period))
	database := storetest.Open(t)
	processes := []*store.Store{database, storetest.SecondProcess(t, database)}
	project(t, database, "D1")
	name(t, database, "D1")
	clock := clocktest.New(start)
	for request := range 12 {
		declare(t, processes[request%2].Pool, discard, "D1", new(n), clock.Now())
		clock.Advance(period - time.Millisecond)
		hold := read(t, processes[(request+1)%2].Pool, clock.Now())
		if hold.Held() || hold.Rows[0].Lapsed {
			t.Fatalf("after request %d, read just before the next: %+v, want D1 not lapsed", request+1, hold)
		}
		clock.Advance(time.Millisecond)
	}
}

// A person whose project list holds D1's project is shown D1 and its number; a person whose own
// credential's list leaves it out, and the shared token, are told only that a daemon they cannot
// see holds creation.
func TestAHoldingDaemonIsNamedOnlyToACallerThatSeesItsProject(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	const seer = "seer@example.com"
	exec(t, database, `insert into people (email, member_kind) values ('seer@example.com', 'full')`)
	exec(t, database, `
		insert into projects (key, name, default_assignee, visibility) values
			('D1', 'D1', 'seer@example.com', 'private'), ('OTHER', 'Other', 'seer@example.com', 'private')`)
	exec(t, database, `
		insert into project_access (project_key, principal_kind, principal, added_by) values
			('D1', 'person', 'seer@example.com', '{"kind":"user","id":"seer@example.com"}'),
			('OTHER', 'person', 'seer@example.com', '{"kind":"user","id":"seer@example.com"}')`)
	name(t, database, "D1")
	declare(t, database.Pool, discard, "D1", new(n-1), start)
	hold := read(t, database.Pool, start)

	for _, caller := range []struct {
		name  string
		actor model.Actor
		sees  bool
	}{
		{"a person on D1's project's list", model.Actor{Kind: "user", ID: seer, Credential: &model.Credential{Scopes: model.Scopes}}, true},
		{"the person's token whose own list leaves D1's project out", model.Actor{Kind: "session", Owner: new(seer),
			Credential: &model.Credential{Scopes: model.Scopes, TokenID: "token-of-seer", Projects: []string{"OTHER"}}}, false},
		{"the shared token", model.Actor{Credential: &model.Credential{}}, false},
	} {
		viewer, err := access.Resolve(context.Background(), database.Pool, caller.actor)
		if err != nil {
			t.Fatalf("%s: resolve the viewer: %v", caller.name, err)
		}
		if slices.Contains(viewer.Sees, "D1") != caller.sees {
			t.Fatalf("%s resolves to %+v, want one that sees D1 %t", caller.name, viewer, caller.sees)
		}
		shown := shownJSON(t, hold.For(viewer))
		want := `{"state":"held","roll":false,"daemons":[],"hidden":true}`
		if caller.sees {
			want = fmt.Sprintf(`{"state":"held","roll":false,"daemons":[{"project":"D1","cause":"below","declared":%d}],"hidden":false}`, n-1)
		}
		if shown != want {
			t.Fatalf("%s is shown %s, want %s", caller.name, shown, want)
		}
		if !caller.sees && (strings.Contains(shown, "D1") || strings.Contains(shown, fmt.Sprint(n-1))) {
			t.Fatalf("%s is shown %s, which names D1's project or number", caller.name, shown)
		}
	}
}

// A live process registered below this release's version holds creation by the roll; one at it
// does not, nor one whose heartbeat left the live window.
func TestALiveProcessBelowThisReleaseHoldsCreationByTheRoll(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	register := func(version int, heartbeat string) {
		t.Helper()
		exec(t, database, `
			insert into server_processes (instance, signing_keys, schema_version, schema_creatable, owner_lock_protocol, heartbeat_at)
			values (gen_random_uuid(), '{fingerprint}', $1, $1, $2, now() + $3::interval)`, version, store.OwnerLockProtocol, heartbeat)
	}
	viewer := model.Viewer{Sees: []string{"D1"}}

	register(thisRelease, "1 hour")
	hold := read(t, database.Pool, start)
	if hold.Roll || hold.Held() {
		t.Fatalf("a live process at %d: %+v, want creation allowed", thisRelease, hold)
	}
	register(thisRelease-1, "-1 hour")
	if hold = read(t, database.Pool, start); hold.Roll || hold.Held() {
		t.Fatalf("a process at %d whose heartbeat left the live window: %+v, want creation allowed", thisRelease-1, hold)
	}
	if shown := shownJSON(t, hold.For(viewer)); shown != `{"state":"allowed"}` {
		t.Fatalf("an allowed hold is shown %s", shown)
	}

	register(thisRelease-1, "1 hour")
	hold = read(t, database.Pool, start)
	if !hold.Roll || !hold.Held() {
		t.Fatalf("a live process at %d: %+v, want creation held by the roll", thisRelease-1, hold)
	}
	if shown := shownJSON(t, hold.For(viewer)); shown != `{"state":"held","roll":true,"daemons":[],"hidden":false}` {
		t.Fatalf("a hold by the roll is shown %s", shown)
	}
}

// A hold answers an error that is ErrHeld and carries the hold, and allowed creation none; a read
// that fails answers ErrUnread, whose shown form is unread.
func TestAHoldIsErrHeldAndAFailedReadIsUnread(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	project(t, database, "D1")
	name(t, database, "D1")

	err := read(t, database.Pool, start).Err()
	var held *HeldError
	if !errors.Is(err, ErrHeld) || !errors.As(err, &held) || held.Hold.Holding()[0].Project != "D1" {
		t.Fatalf("a hold by D1 answers %v, want a *HeldError that is ErrHeld and carries the hold", err)
	}
	if strings.Contains(err.Error(), "D1") {
		t.Fatalf("the hold's error %q names D1's project, which a caller that does not see it may read", err)
	}
	declare(t, database.Pool, discard, "D1", new(n), start)
	if err := read(t, database.Pool, start).Err(); err != nil {
		t.Fatalf("allowed creation answers %v, want nil", err)
	}

	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := Read(cancelled, database.Pool, thisRelease, start); !errors.Is(err, ErrUnread) {
		t.Fatalf("a read that failed answers %v, want ErrUnread", err)
	}
	if shown := shownJSON(t, Unread()); shown != `{"state":"unread"}` {
		t.Fatalf("an unread hold is shown %s", shown)
	}
}

// countingQueryer counts the queries made through it.
type countingQueryer struct {
	store.Queryer
	made int
}

func (q *countingQueryer) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	q.made++
	return q.Queryer.Query(ctx, sql, args...)
}

// ReadFailing fails the one read it is given, numbered as the hold makes them, as a failed read
// fails (ErrUnread), with no query for it: the reads before it run through the caller's own
// queryer, and none after it runs. 0 fails none and reads Read's hold.
func TestReadFailingFailsOnlyTheReadItNames(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	project(t, database, "D1")
	name(t, database, "D1")
	for failAt := 1; failAt <= 3; failAt++ {
		q := &countingQueryer{Queryer: database.Pool}
		if _, err := ReadFailing(context.Background(), q, thisRelease, start, failAt); !errors.Is(err, ErrUnread) {
			t.Fatalf("read %d failed: answered %v, want ErrUnread", failAt, err)
		}
		if q.made != failAt-1 {
			t.Fatalf("read %d failed after %d queries through the caller's queryer, want %d", failAt, q.made, failAt-1)
		}
	}
	q := &countingQueryer{Queryer: database.Pool}
	hold, err := ReadFailing(context.Background(), q, thisRelease, start, 0)
	everything := model.Viewer{All: true}
	if err != nil || q.made != 3 || shownJSON(t, hold.For(everything)) != shownJSON(t, read(t, database.Pool, start).For(everything)) {
		t.Fatalf("no read failed: answered %+v and %v after %d queries, want Read's hold after 3", hold, err, q.made)
	}
}
