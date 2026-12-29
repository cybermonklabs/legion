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
}

func applyFixture(t *testing.T, cutting bool) applying {
	t.Helper()
	dsn := storetest.URL(t)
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
	}, signer: signer, keys: keys}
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
	state, err := a.store.Read(testwait.Context(t), a.keys)
	if err != nil {
		t.Fatal(err)
	}
	return state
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
			before := readApplied(t, a)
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
			if state := readApplied(t, a); state.Source.Record.Number() != 0 || state.Usable || state.Generation != before.Generation {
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
			if state.Source.Record.Number() != 0 || state.Generation != before.Generation || scalar[int](t, a.store.Pool, `select count(*) from nats_cuts`) != 0 {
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

func TestTwoCopiesApplyOneListOnce(t *testing.T) {
	t.Parallel()
	a := applyFixture(t, false)
	body := accessList(t, true)
	first, second := pending(t, a), pending(t, a)
	if first.Question.Challenge == second.Question.Challenge || first.Question.Challenge == "" {
		t.Fatal("copies reused a source challenge")
	}
	answers := []accesswire.Answer{answerFor(t, a, first, 10, body), answerFor(t, a, second, 10, body)}
	row, err := a.store.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = row.Rollback(context.Background()) })
	if _, err := row.Exec(t.Context(), `select from dispatch_access_state for update`); err != nil {
		t.Fatal(err)
	}
	done := make(chan people.Applied, 2)
	for i, p := range []people.Pending{first, second} {
		go func() {
			got, err := a.store.Apply(testwait.Context(t), p, answers[i], a.keys)
			if err != nil {
				t.Error(err)
			}
			done <- got
		}()
	}
	storetest.AwaitLockWaiters(t, a.store.Pool, row, 2)
	if err := row.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	one, two := testwait.Receive(t, "the first copy's Apply", done), testwait.Receive(t, "the second copy's Apply", done)
	if len(one.Cuts)+len(two.Cuts) != 1 || scalar[int](t, a.store.Pool, `select count(*) from nats_cuts`) != 1 {
		t.Fatalf("two first Applies wrote cuts %+v and %+v, want one reconciliation", one, two)
	}
	older, newer := pending(t, a), pending(t, a)
	oldAnswer := answerFor(t, a, older, 11, body)
	newBody := accessList(t, false)
	newAnswer := answerFor(t, a, newer, 12, newBody)
	got, err := a.store.Apply(t.Context(), newer, newAnswer, a.keys)
	if err != nil || got.Outcome != accesswire.NewList || len(got.Cuts) != 1 {
		t.Fatalf("newer change = %+v, %v", got, err)
	}
	firstLoss := slices.Clone(got.Cuts)
	contact := readApplied(t, a).ContactAt
	got, err = a.store.Apply(t.Context(), older, oldAnswer, a.keys)
	if err != nil || got.Outcome != accesswire.Late || len(got.Cuts) != 0 || !readApplied(t, a).ContactAt.Equal(contact) {
		t.Fatalf("superseded answer = %+v, %v; contact moved", got, err)
	}
	apply(t, a, 13, body)
	lostAgain := apply(t, a, 14, newBody)
	if len(lostAgain.Cuts) != 1 || slices.Contains(firstLoss, lostAgain.Cuts[0]) {
		t.Fatalf("loss after regain = %+v, want a distinct event", lostAgain)
	}
}

func TestContactCannotBeUsedBeforeCutsBegin(t *testing.T) {
	t.Parallel()
	a := applyFixture(t, true)
	crashed := errors.New("Apply's process died after commit")
	a.store.StartCuts = func(context.Context, []int64) error { return crashed }
	p := pending(t, a)
	got, err := a.store.Apply(t.Context(), p, answerFor(t, a, p, 10, accessList(t, false)), a.keys)
	if !errors.Is(err, crashed) || len(got.Cuts) == 0 {
		t.Fatalf("crashed Apply = %+v, %v", got, err)
	}
	second := a
	second.store.StartCuts = nil
	if state := readApplied(t, second); state.Source.Record.Number() != 10 || state.Usable {
		t.Fatalf("another copy used committed contact before closure began: %+v", state)
	}
	if _, err := second.store.BeginRead(t.Context()); !errors.Is(err, people.ErrCutsPending) {
		t.Fatalf("another copy confirmed before closure began: %v", err)
	}
	var began []int64
	second.store.StartCuts = func(_ context.Context, cuts []int64) error { began = slices.Clone(cuts); return nil }
	if err := second.store.ResumeCuts(t.Context()); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(began, got.Cuts) || !readApplied(t, second).Usable || pending(t, second).Question.Record.Number() != 10 {
		t.Fatalf("restart began %v, want %v before confirmation and usable contact", began, got.Cuts)
	}
	oldContact := readApplied(t, second).ContactAt
	p = pending(t, second)
	second.store.StartCuts = func(context.Context, []int64) error { return crashed }
	if _, err := second.store.Apply(t.Context(), p, answerFor(t, second, p, 11, accessList(t, false, "person@example.com")), second.keys); !errors.Is(err, crashed) {
		t.Fatalf("second committed loss did not stop before closure: %v", err)
	}
	state := readApplied(t, second)
	if !state.Usable || !state.ContactAt.Equal(oldContact) || state.Source.Record.Number() != 11 {
		t.Fatalf("pending newer contact replaced or discarded the previous usable deadline: %+v", state)
	}
}

func TestCutOffPollingContinuesThroughLossAndLift(t *testing.T) {
	t.Parallel()
	a := applyFixture(t, false)
	a.store.StartCuts = func(context.Context, []int64) error { t.Error("cut-off Apply began closure"); return nil }
	body := accessList(t, true)
	apply(t, a, 10, body)
	lost := apply(t, a, 11, accessList(t, false, "person@example.com"))
	subject := rights.Subject{Person: "person@example.com", Colleague: true, Scope: rights.ScopePerson, Granted: []string{"P"}}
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
