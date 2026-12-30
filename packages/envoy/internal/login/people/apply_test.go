package people_test

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"errors"
	"net/url"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/accesswire"
	"github.com/sjawhar/envoy/internal/cipher/ends"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/login/people"
	"github.com/sjawhar/envoy/internal/login/people/rights"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testpool"
)

type applying struct {
	store  people.Store
	signer accesswire.Signer
	keys   accesswire.Keys
	public *ecdsa.PublicKey
}

func applyFixture(t *testing.T, cutting bool) applying {
	t.Helper()
	return applyFixtureAt(t, storetest.URL(t), cutting)
}

func applyFixtureAt(t *testing.T, dsn string, cutting bool) applying {
	t.Helper()
	parsed, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	pool, err := testpool.NewPool(t.Context(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := accesswire.NewSigner(key)
	if err != nil {
		t.Fatal(err)
	}
	keys, err := accesswire.NewKeys(&key.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	schema := parsed.Query().Get("search_path")
	return applying{store: people.Store{
		Pool: pool, Schema: schema, CutOn: cutting,
		Cuts:      ends.Store{Pool: pool, Schema: schema},
		StartCuts: func(context.Context, []int64) error { return nil },
	}, signer: signer, keys: keys, public: &key.PublicKey}
}

func accessList(t *testing.T, open bool, held ...string) []byte {
	t.Helper()
	state := accesswire.Public
	if !open {
		state = accesswire.Private
	}
	body, err := accesswire.Encode(accesswire.List{
		Projects: []accesswire.Project{{Key: "P", State: state, Named: []string{"named@example.com"}}, {Key: "Q", State: accesswire.Public}},
		OnHold:   held,
	})
	if err != nil {
		t.Fatal(err)
	}
	return body
}

func pending(t *testing.T, a applying) people.Pending {
	t.Helper()
	p, err := a.store.BeginRead(testwait.Context(t))
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func answerFor(t *testing.T, a applying, p people.Pending, number int64, body []byte) accesswire.Answer {
	t.Helper()
	answer, err := a.signer.Answer(p.Question, number, body, accesswire.MaxWait)
	if err != nil {
		t.Fatal(err)
	}
	return answer
}

func apply(t *testing.T, a applying, number int64, body []byte) people.Applied {
	t.Helper()
	p := pending(t, a)
	applied, err := a.store.Apply(testwait.Context(t), p, answerFor(t, a, p, number, body), a.keys)
	if err != nil {
		t.Fatal(err)
	}
	return applied
}

func readApplied(t *testing.T, a applying) people.State {
	t.Helper()
	state := readState(t, a)
	if state.Unread != nil {
		t.Fatal(state.Unread)
	}
	return state
}

func readState(t *testing.T, a applying) people.State {
	t.Helper()
	reading := (&people.Access{Keys: a.keys, CutOn: a.store.CutOn}).Reading()
	if err := a.store.Pool.QueryRow(testwait.Context(t), `select access.* from (values (true)) asked left join (`+people.SelectReading(a.store.Schema, "$1")+`) access on true`, reading.Known()).Scan(reading.Into()...); err != nil {
		t.Fatal(err)
	}
	return *reading.State()
}

func countAsRestored(t *testing.T, a applying) {
	t.Helper()
	if _, marked, err := a.store.RequireFresh(testwait.Context(t), nil); err != nil || !marked {
		t.Fatalf("the mark of a restored database = %t, %v, want it stored", marked, err)
	}
}

func generation(t *testing.T, a applying) int64 {
	t.Helper()
	return scalar[int64](t, a.store.Pool, `select generation from dispatch_access_state`)
}

func scalar[T any](t *testing.T, pool *pgxpool.Pool, statement string, args ...any) T {
	t.Helper()
	var got T
	if err := pool.QueryRow(t.Context(), statement, args...).Scan(&got); err != nil {
		t.Fatal(err)
	}
	return got
}

func execute(t *testing.T, pool *pgxpool.Pool, statement string, args ...any) {
	t.Helper()
	if _, err := pool.Exec(t.Context(), statement, args...); err != nil {
		t.Fatal(err)
	}
}

func TestApplyCommitsRightsPositionContactAndCutsTogether(t *testing.T) {
	t.Parallel()
	for _, boundary := range []string{"cut", "state"} {
		t.Run(boundary, func(t *testing.T) {
			t.Parallel()
			a := applyFixture(t, false)
			before := generation(t, a)
			blocker, err := a.store.Pool.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = blocker.Rollback(context.Background()) })
			if _, err := blocker.Exec(t.Context(), `select pg_advisory_xact_lock(762319)`); err != nil {
				t.Fatal(err)
			}
			table := "nats_cuts"
			if boundary == "state" {
				table = "dispatch_access_state"
			}
			execute(t, a.store.Pool, `create function pause_apply() returns trigger language plpgsql as $$ begin perform pg_advisory_xact_lock(762319); return new; end $$`)
			execute(t, a.store.Pool, `create trigger pause_apply after insert or update on `+table+` for each row execute function pause_apply()`)
			ctx, cancel := context.WithCancel(testwait.Context(t))
			defer cancel()
			p := pending(t, a)
			body := accessList(t, false, "held@example.com")
			answer := answerFor(t, a, p, 10, body)
			done := make(chan error, 1)
			go func() { _, err := a.store.Apply(ctx, p, answer, a.keys); done <- err }()
			storetest.AwaitLockWaiters(t, a.store.Pool, blocker, 1)
			if state := readApplied(t, a); state.Source.Record.Number() != 0 || state.Usable || generation(t, a) != before {
				t.Fatalf("uncommitted %s exposed state %+v", boundary, state)
			}
			if cuts := scalar[int](t, a.store.Pool, `select count(*) from nats_cuts`); cuts != 0 {
				t.Fatalf("uncommitted %s exposed %d cuts", boundary, cuts)
			}
			cancel()
			if err := testwait.Receive(t, "cancelled Apply", done); err == nil {
				t.Fatal("Apply committed after cancellation")
			}
			if err := blocker.Rollback(t.Context()); err != nil {
				t.Fatal(err)
			}
			execute(t, a.store.Pool, `drop trigger pause_apply on `+table)
			restarted := a
			state := readApplied(t, restarted)
			if state.Source.Record.Number() != 0 || generation(t, a) != before || scalar[int](t, a.store.Pool, `select count(*) from nats_cuts`) != 0 {
				t.Fatal("restart found part of the rolled-back Apply")
			}
			got, err := restarted.store.Apply(testwait.Context(t), p, answer, a.keys)
			if err != nil || got.Outcome != accesswire.NewList || len(got.Cuts) == 0 {
				t.Fatalf("whole Apply = %+v, %v", got, err)
			}
			state = readApplied(t, restarted)
			if state.Source.Record.Number() != 10 || state.Source.Record.Hash() != accesswire.Hash(body) || !state.ContactAt.Equal(p.SentAt) || !state.Usable {
				t.Fatalf("committed state = %+v, want record 10, exact body and DB send contact", state)
			}
			if cuts := scalar[int](t, a.store.Pool, `select count(*) from nats_cuts`); cuts != len(got.Cuts) {
				t.Fatalf("stored %d cuts, Apply returned %d", cuts, len(got.Cuts))
			}
		})
	}
}

func (a applying) race(t *testing.T, pending []people.Pending, answers []accesswire.Answer) (cuts []int64) {
	t.Helper()
	row, err := a.store.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = row.Rollback(context.Background()) })
	if _, err := row.Exec(t.Context(), `select from dispatch_access_state for update`); err != nil {
		t.Fatal(err)
	}
	done := make(chan people.Applied, len(pending))
	for i := range pending {
		go func() {
			got, err := a.store.Apply(testwait.Context(t), pending[i], answers[i], a.keys)
			if err != nil {
				t.Error(err)
			}
			done <- got
		}()
	}
	storetest.AwaitLockWaiters(t, a.store.Pool, row, len(pending))
	if err := row.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	for range pending {
		cuts = append(cuts, testwait.Receive(t, "a copy's Apply", done).Cuts...)
	}
	return cuts
}

func TestTwoCopiesApplyOneListOnce(t *testing.T) {
	t.Parallel()
	a := applyFixture(t, false)
	open, closed := accessList(t, true), accessList(t, false)
	ask := func() []people.Pending {
		t.Helper()
		older, newer := pending(t, a), pending(t, a)
		if older.Question.Challenge == newer.Question.Challenge {
			t.Fatal("two copies asked with one challenge")
		}
		return []people.Pending{older, newer}
	}

	first := ask()
	if cuts := a.race(t, first, []accesswire.Answer{answerFor(t, a, first[0], 10, open), answerFor(t, a, first[1], 10, open)}); len(cuts) != 1 {
		t.Fatalf("two first applies of one list wrote the rows %v, want one", cuts)
	}

	late, next := pending(t, a), ask()
	loss := a.race(t, next, []accesswire.Answer{answerFor(t, a, next[0], 11, open), answerFor(t, a, next[1], 12, closed)})
	state, applies := readApplied(t, a), generation(t, a)
	if len(loss) != 1 || state.Source.Record.Number() != 12 || !state.ContactAt.Equal(next[1].SentAt) {
		t.Fatalf("an older and a newer answer at once wrote the rows %v and left %+v, want one row and list 12 with its own contact", loss, state)
	}

	got, err := a.store.Apply(t.Context(), late, answerFor(t, a, late, 11, open), a.keys)
	if err != nil || got.Outcome != accesswire.Late || len(got.Cuts) != 0 {
		t.Fatalf("an answer that another one has overtaken = %+v, %v, want it late", got, err)
	}
	if after := readApplied(t, a); generation(t, a) != applies || !after.ContactAt.Equal(state.ContactAt) {
		t.Fatalf("a late answer changed %+v to %+v", state, after)
	}

	apply(t, a, 13, open)
	if again := apply(t, a, 14, closed); len(again.Cuts) != 1 || slices.Equal(again.Cuts, loss) {
		t.Fatalf("the second loss of a project wrote the rows %v, want one that is not %v", again.Cuts, loss)
	}
}

func TestCutOffPollingContinuesThroughLossAndLift(t *testing.T) {
	t.Parallel()
	a := applyFixture(t, false)
	a.store.StartCuts = func(context.Context, []int64) error { t.Error("cut-off Apply began closure"); return nil }
	body := accessList(t, true)
	apply(t, a, 10, body)
	lost := apply(t, a, 11, accessList(t, false, "person@example.com"))
	subject := rights.Subject{Person: "person@example.com", Member: rights.MemberFull, Scope: rights.ScopePerson, Granted: []string{"P"}}
	if state := readApplied(t, a); !state.Usable || !errors.Is(state.Source.Rights.Check(subject), rights.ErrHeld) {
		t.Fatalf("cut-off loss did not refuse authority while keeping contact usable: %+v", state)
	}
	lifted := apply(t, a, 12, body)
	if lifted.Outcome != accesswire.NewList || len(lifted.Cuts) != 0 || len(lost.Cuts) == 0 || !readApplied(t, a).Usable {
		t.Fatalf("cut-off lift = %+v after %+v", lifted, lost)
	}
	if err := readApplied(t, a).Source.Rights.Check(subject); err != nil {
		t.Fatalf("lift did not restore current authority: %v", err)
	}
	if pending(t, a).Question.Record.Number() != 12 {
		t.Fatal("cut-off polling stopped before confirming its newest record")
	}
	a.store.CutOn = true
	a.store.StartCuts = nil
	if readApplied(t, a).Usable {
		t.Fatal("switch-on used queued contact before closure began")
	}
}
