package people_test

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/accesswire"
	"github.com/sjawhar/envoy/internal/cipher/ends"
	"github.com/sjawhar/envoy/internal/login/people"
	"github.com/sjawhar/envoy/internal/testwait"
)

const contactGauge = "contact_timestamp_seconds"

func (f *followed) series(t *testing.T) map[string]int64 {
	t.Helper()
	got := map[string]int64{}
	for line := range strings.Lines(string(f.registry.Text("broker_nats_access_list_answers_total", "broker_nats_access_list_failures_total", "broker_nats_access_list_contact_timestamp_seconds"))) {
		series, text, sample := strings.Cut(strings.TrimSpace(line), " ")
		if !sample || strings.HasPrefix(line, "#") {
			continue
		}
		value, err := strconv.ParseInt(text, 10, 64)
		if err != nil {
			t.Fatal(err)
		}
		got[strings.TrimPrefix(series, "broker_nats_access_list_")] = value
	}
	return got
}

func (f *followed) databaseTime(t *testing.T) time.Time {
	t.Helper()
	return scalar[time.Time](t, f.store.Pool, `select clock_timestamp()`)
}

func movableDatabaseClock(t *testing.T, a applying) applying {
	t.Helper()
	execute(t, a.store.Pool, `create table moved_clock (ahead interval not null)`)
	execute(t, a.store.Pool, `insert into moved_clock values ('0')`)
	execute(t, a.store.Pool, `create function clock_timestamp() returns timestamptz language sql volatile as 'select pg_catalog.clock_timestamp() + ahead from moved_clock'`)
	config := a.store.Pool.Config()
	config.ConnConfig.RuntimeParams["search_path"] = a.store.Schema + ",pg_catalog"
	pool, err := pgxpool.NewWithConfig(t.Context(), config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	a.store.Pool, a.store.Cuts = pool, ends.Store{Pool: pool, Schema: a.store.Schema}
	return a
}

func (f *followed) databaseTimePasses(t *testing.T, by time.Duration) {
	t.Helper()
	execute(t, f.store.Pool, `update moved_clock set ahead = ahead + $1::interval`, by)
}

func stoppableCuts(a *applying) *atomic.Bool {
	var stuck atomic.Bool
	a.store.StartCuts = func(context.Context, []int64) error {
		if stuck.Load() {
			return errors.New("nothing looks yet")
		}
		return nil
	}
	return &stuck
}

func failing(cause people.Cause) answering {
	return func(accesswire.Question) (accesswire.Answer, error) {
		return accesswire.Answer{}, fmt.Errorf("%w: %w", cause, errNoDispatch)
	}
}

func TestDispatchFailureMetricsAndContactAlarm(t *testing.T) {
	t.Parallel()
	t.Run("counts", eachRoundCountsOnceByItsEnd)
	t.Run("alarm", theAlarmFollowsTheStoredContact)
}

func eachRoundCountsOnceByItsEnd(t *testing.T) {
	t.Parallel()
	a, stranger := applyFixture(t, true), applyFixture(t, true)
	cutsStuck := stoppableCuts(&a)
	f := follow(t, a)
	open, closed := accessList(t, true), accessList(t, false)
	want := map[string]int64{
		`answers_total{outcome="current"}`: 0, `answers_total{outcome="renumbered"}`: 0, `answers_total{outcome="new_list"}`: 0,
		`answers_total{outcome="list_missing"}`: 0, `answers_total{outcome="late"}`: 0, `answers_total{outcome="contradicts"}`: 0,
		`answers_total{outcome="unknown"}`: 0,
		`failures_total{cause="locked"}`:   0, `failures_total{cause="unavailable"}`: 0, `failures_total{cause="no_answer"}`: 0,
		`failures_total{cause="bad_answer"}`: 0, `failures_total{cause="identity_refused"}`: 0, `failures_total{cause="database"}`: 0,
		`failures_total{cause="cuts_not_begun"}`: 0,
	}
	counts := func(name string, counted ...string) {
		t.Helper()
		for _, series := range counted {
			want[series]++
		}
		got := f.series(t)
		delete(got, contactGauge)
		if !maps.Equal(got, want) {
			t.Fatalf("%s: the counters are %v, want %v", name, got, want)
		}
	}
	another := func(number int64, body []byte) func() {
		return func() { apply(t, a, number, body) }
	}
	f.question(t)
	counts("startup-zeros")
	f.answers <- unanswered
	f.waits(t, accesswire.MaxWait)
	counts("counted-no_answer", `failures_total{cause="no_answer"}`)
	for _, round := range []struct {
		name      string
		meanwhile func()
		answer    answering
		counted   []string
	}{
		{"locked", nil, failing(people.Locked), []string{`failures_total{cause="locked"}`}},
		{"unavailable", nil, failing(people.Unavailable), []string{`failures_total{cause="unavailable"}`}},
		{"malformed", nil, failing(people.BadAnswer), []string{`failures_total{cause="bad_answer"}`}},
		{"identity", nil, failing(people.IdentityRefused), []string{`failures_total{cause="identity_refused"}`}},
		{"another-key", nil, func(question accesswire.Question) (accesswire.Answer, error) {
			return stranger.signer.Answer(question, 10, open, accesswire.MaxWait)
		}, []string{`failures_total{cause="bad_answer"}`}},
		{"another-question", nil, func(accesswire.Question) (accesswire.Answer, error) {
			return f.signer.Answer(accesswire.NewQuestion(accesswire.Record{}), 10, open, accesswire.MaxWait)
		}, []string{`failures_total{cause="bad_answer"}`}},
		{"unknown", nil, func(question accesswire.Question) (accesswire.Answer, error) {
			return f.signer.Unknown(question, accesswire.MaxWait)
		}, []string{`answers_total{outcome="unknown"}`}},
		{"new_list", nil, f.list(10, open), []string{`answers_total{outcome="new_list"}`}},
		{"current", nil, f.list(10, open), []string{`answers_total{outcome="current"}`}},
		{"renumbered", nil, f.list(11, open), []string{`answers_total{outcome="renumbered"}`}},
		{"contradicts", nil, f.list(9, open), []string{`answers_total{outcome="contradicts"}`}},
		{"late", another(13, closed), f.list(12, open), []string{`answers_total{outcome="late"}`}},
		{"list_missing", another(14, open), f.list(15, closed), []string{`answers_total{outcome="list_missing"}`}},
		{"before-a-restore", func() {
			if err := a.store.RequireFresh(t.Context()); err != nil {
				t.Fatal(err)
			}
		}, f.list(14, open), []string{`failures_total{cause="no_answer"}`}},
		{"cuts-stuck", func() { cutsStuck.Store(true) }, f.list(16, closed), []string{`answers_total{outcome="new_list"}`, `failures_total{cause="cuts_not_begun"}`}},
	} {
		f.clock.Advance(accesswire.MaxWait)
		f.question(t)
		if round.meanwhile != nil {
			round.meanwhile()
		}
		f.answers <- round.answer
		f.waits(t, accesswire.MaxWait)
		counts("counted-"+round.name, round.counted...)
	}
	f.clock.Advance(accesswire.MaxWait)
	f.waits(t, accesswire.MaxWait)
	counts("counted-no-question", `failures_total{cause="cuts_not_begun"}`)
	cutsStuck.Store(false)
	execute(t, a.store.Pool, `alter table dispatch_access_state rename to away`)
	f.clock.Advance(accesswire.MaxWait)
	f.waits(t, accesswire.MaxWait)
	counts("counted-database", `failures_total{cause="database"}`)
}

func theAlarmFollowsTheStoredContact(t *testing.T) {
	t.Parallel()
	a := movableDatabaseClock(t, applyFixture(t, true))
	cutsStuck := stoppableCuts(&a)
	open, closed := accessList(t, true), accessList(t, false)
	f := follow(t, a)
	shows := func(name string, contact time.Time, alarm bool) {
		t.Helper()
		seconds := int64(0)
		if !contact.IsZero() {
			seconds = contact.Unix()
		}
		got, exported := f.series(t)[contactGauge]
		if !exported || got != seconds {
			t.Fatalf("%s: the contact gauge is %d, exported %t, want %d", name, got, exported, seconds)
		}
		if now := f.databaseTime(t).Unix(); now-got > 60 != alarm {
			t.Fatalf("%s: the alarm's condition is %t with the contact %d at %d, want %t", name, !alarm, got, now, alarm)
		}
	}
	next := func(answer answering) {
		t.Helper()
		f.clock.Advance(accesswire.MaxWait)
		f.round(t, accesswire.MaxWait, answer)
	}

	f.round(t, accesswire.MaxWait, unanswered)
	shows("never-in-contact", time.Time{}, true)
	next(f.list(10, open))
	next(f.list(10, open))
	confirmed := readApplied(t, a).ContactAt
	shows("confirmed", confirmed, false)

	f.databaseTimePasses(t, 40*time.Second)
	next(unanswered)
	shows("before-minute-one", confirmed, false)
	f.databaseTimePasses(t, 21*time.Second)
	for range 3 {
		next(unanswered)
		shows("minute-one", confirmed, true)
	}
	next(func(question accesswire.Question) (accesswire.Answer, error) {
		return f.signer.Unknown(question, accesswire.MaxWait)
	})
	shows("unusable-answer", confirmed, true)

	f.clock.Advance(accesswire.MaxWait)
	f.question(t)
	asked := f.databaseTime(t)
	f.databaseTimePasses(t, 61*time.Second)
	f.answers <- f.list(10, open)
	f.waits(t, accesswire.MaxWait)
	late := readApplied(t, a).ContactAt
	if !late.After(confirmed) || late.After(asked) {
		t.Fatalf("late-answer: the stored contact is %s, want one after %s and from before %s, when the question was open", late, confirmed, asked)
	}
	shows("late-answer", late, true)
	next(f.list(10, open))
	confirmed = readApplied(t, a).ContactAt
	shows("confirmed-again", confirmed, false)

	f.databaseTimePasses(t, 61*time.Second)
	f.stop()
	testwait.Receive(t, "the first process to end", f.ended)
	f = follow(t, a)
	f.question(t)
	shows("restarted", confirmed, true)
	apply(t, a, 10, open)
	copied := readApplied(t, a).ContactAt
	f.answers <- unanswered
	f.waits(t, accesswire.MaxWait)
	next(unanswered)
	shows("another-copys-contact", copied, false)

	cutsStuck.Store(true)
	f.databaseTimePasses(t, 61*time.Second)
	next(f.list(11, closed))
	if unstarted := scalar[time.Time](t, a.store.Pool, `select contact_at from dispatch_access_state`); !unstarted.After(copied.Add(time.Minute)) {
		t.Fatalf("cuts-not-begun: the answer of the new list is stored at %s, want a minute after %s", unstarted, copied)
	}
	shows("cuts-not-begun", copied, true)
	cutsStuck.Store(false)
	next(unanswered)
	begun := readApplied(t, a).ContactAt
	shows("cuts-begun", begun, false)

	execute(t, a.store.Pool, `alter table dispatch_access_state rename to away`)
	f.databaseTimePasses(t, 61*time.Second)
	for range 2 {
		f.clock.Advance(accesswire.MaxWait)
		f.waits(t, accesswire.MaxWait)
		shows("without-the-database", begun, true)
	}
}
