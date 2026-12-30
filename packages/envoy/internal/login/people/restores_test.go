package people_test

import (
	"context"
	"log/slog"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/login/people"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const stateColumns = `generation, signed_record, body, contact_at, begun_contact_at, lost, epoch, fresh_after, pending_cuts`

func TestEachRestoreIsMarkedOnceAndAFreshAnswerStays(t *testing.T) {
	t.Parallel()
	const every = time.Second
	a := applyFixture(t, false)
	body := accessList(t, true)
	apply(t, a, 10, body)
	execute(t, a.store.Pool, `create table backup as select `+stateColumns+` from dispatch_access_state`)
	execute(t, a.store.Pool, `update backup set generation = generation + 1000`)

	fake, log := clocktest.New(time.Unix(1_800_000_000, 0)), &logtest.Recorder{}
	ctx, stop := context.WithCancel(context.Background())
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		(&people.Restores{Store: people.Store{Pool: a.store.Pool, Schema: a.store.Schema}, Clock: fake, Log: slog.New(log)}).Run(ctx)
	}()
	t.Cleanup(func() {
		stop()
		testwait.ReceiveInCleanup(t, "the marks of a restore to end", ended)
	})
	told := 0
	looked := func(when string, wantLines int) {
		t.Helper()
		fake.AwaitArmedAt(t, "the next look, "+when, fake.Now().Add(every))
		if lines := len(log.Records()) - told; lines != wantLines {
			t.Fatalf("%s: the look logged %d lines, want %d", when, lines, wantLines)
		}
		told += wantLines
	}
	counts := func(when string, wantLines int, want bool) {
		t.Helper()
		looked(when, wantLines)
		if got := readApplied(t, a).Usable; got != want {
			t.Fatalf("%s: the stored list counts: %t, want %t", when, got, want)
		}
		fake.Advance(every)
		looked(when+", a look later", 0)
		if got := readApplied(t, a).Usable; got != want {
			t.Fatalf("%s: a look later the stored list counts: %t, want %t", when, got, want)
		}
	}

	counts("at the start", 1, false)
	apply(t, a, 10, body)
	fake.Advance(every)
	counts("after a fresh answer", 0, true)
	execute(t, a.store.Pool, `update dispatch_access_state set (`+stateColumns+`) = (select `+stateColumns+` from backup)`)
	fake.Advance(every)
	counts("after a restore", 1, false)
	apply(t, a, 10, body)
	fake.Advance(every)
	counts("after an answer to the restored database", 0, true)
	execute(t, a.store.Pool, `alter table dispatch_access_state rename to away`)
	fake.Advance(every)
	looked("while the database cannot be read", 1)
	fake.Advance(every)
	looked("while the database can still not be read", 0)
	execute(t, a.store.Pool, `alter table away rename to dispatch_access_state`)
	fake.Advance(every)
	counts("once the same database is back", 0, true)
	execute(t, a.store.Pool, `delete from dispatch_access_state`)
	execute(t, a.store.Pool, `insert into dispatch_access_state default values`)
	fake.Advance(every)
	looked("after a restore to before the first answer", 1)
	if !scalar[bool](t, a.store.Pool, `select fresh_after is not null from dispatch_access_state`) {
		t.Fatal("a database from before the first answer was not marked")
	}
}

func TestAnAnswerThatIsStoredDuringALookStays(t *testing.T) {
	t.Parallel()
	a := applyFixture(t, false)
	apply(t, a, 10, accessList(t, true))
	restored := readApplied(t, a).ContactAt
	apply(t, a, 10, accessList(t, true))
	seen := readApplied(t, a).ContactAt
	execute(t, a.store.Pool, `update dispatch_access_state set contact_at = $1`, restored)
	answer, err := a.store.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = answer.Rollback(context.Background()) })
	if _, err := answer.Exec(t.Context(), `update dispatch_access_state set contact_at = clock_timestamp()`); err != nil {
		t.Fatal(err)
	}
	type look struct {
		from   *time.Time
		marked bool
		err    error
	}
	looked := make(chan look, 1)
	go func() {
		var l look
		l.from, l.marked, l.err = a.store.RequireFresh(testwait.Context(t), &seen)
		looked <- l
	}()
	storetest.AwaitLockWaiters(t, a.store.Pool, answer, 1)
	if err := answer.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	if l := testwait.Receive(t, "the look that waited for the answer", looked); l.err != nil || l.marked || l.from.Before(seen) {
		t.Fatalf("the look = %+v, want no mark and a time that is not before %s", l, seen)
	}
	if !readApplied(t, a).Usable {
		t.Fatal("the answer that was stored during the look does not count")
	}
}
