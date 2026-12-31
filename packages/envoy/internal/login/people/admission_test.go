package people_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cipher/sessionlist"
	"github.com/sjawhar/envoy/internal/cipher/sessionpath"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/login/people"
	"github.com/sjawhar/envoy/internal/login/people/rights"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	signingIn = "ses_example"
	holder    = "person:person@example.com"
)

var bothProjects = rights.Subject{Person: "person@example.com", Member: rights.MemberFull, Scope: rights.ScopePerson, Granted: []string{"P", "Q"}}

type signIns struct {
	applying
	paths sessionpath.Store
	lists sessionlist.Store
}

func signInFixture(t *testing.T) signIns {
	t.Helper()
	a := applyFixture(t, false)
	apply(t, a, 10, accessList(t, true))
	access := &people.Access{Keys: a.keys}
	return signIns{a,
		sessionpath.Store{Pool: a.store.Pool, Schema: a.store.Schema, Access: access},
		sessionlist.Store{Pool: a.store.Pool, Schema: a.store.Schema, Access: access}}
}

type pathRead struct {
	admission sessionpath.Admission
	refused   *sessionpath.Refused
	err       error
}

func (s signIns) read(ctx context.Context, path sessionpath.Path, programs []sessionpath.Path) pathRead {
	admission, refused, err := s.paths.Admit(ctx, sessionpath.Rules{Offer: sessionpath.Offered},
		sessionpath.Login{Session: signingIn, Holder: holder, Told: sessionpath.Told{Path: path}, Programs: programs, Judge: func(*people.State) error { return nil }})
	return pathRead{admission, refused, err}
}

func (r pathRead) state(t *testing.T) people.State {
	t.Helper()
	if r.err != nil || r.refused != nil || r.admission.Access == nil {
		t.Fatalf("the read of the path = %+v, refused %+v, %v; want it admitted with the applied list", r.admission, r.refused, r.err)
	}
	return *r.admission.Access
}

func (s signIns) hold(ctx context.Context, judged people.State, granted, omitted []string) (string, []string, error) {
	return s.lists.Hold(ctx, signingIn, sessionlist.List{Access: "person", Identity: holder, Projects: granted, Omitted: omitted, Judged: judged.Hash}, time.Minute)
}

func (s signIns) locked(t *testing.T, statement string) pgx.Tx {
	t.Helper()
	tx, err := s.store.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	if _, err := tx.Exec(t.Context(), statement); err != nil {
		t.Fatal(err)
	}
	return tx
}

func (s signIns) requireOpenLoss(t *testing.T, loss people.Applied) {
	t.Helper()
	if open := scalar[int](t, s.store.Pool, `select count(*) from nats_cuts where number = any($1) and kind = $2 and record = 'P' and found_at is null and finished_at is null`,
		loss.Cuts, people.KindProject); open != 1 {
		t.Fatalf("the sign-in went on by the list before, and %d rows are left to find it by, want one", open)
	}
}

func TestAdmissionCannotStoreOldRightsAfterApply(t *testing.T) {
	t.Parallel()
	both := []sessionpath.Path{sessionpath.Legacy, sessionpath.Native}
	for name, row := range map[string]struct {
		path     sessionpath.Path
		programs []sessionpath.Path
	}{
		"legacy":         {sessionpath.Legacy, both},
		"native":         {sessionpath.Native, both},
		"two-subscribes": {sessionpath.Native, both[:1]},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := signInFixture(t)
			if err := s.read(t.Context(), row.path, both).state(t).Check(bothProjects); err != nil {
				t.Fatalf("the first sign-in is refused: %v", err)
			}

			path := s.locked(t, `select from session_paths for update`)
			reading := make(chan pathRead, 1)
			go func() { reading <- s.read(testwait.Context(t), row.path, row.programs) }()
			storetest.AwaitLockWaiters(t, s.store.Pool, path, 1)
			loss := apply(t, s.applying, 11, accessList(t, false))
			if err := path.Rollback(t.Context()); err != nil {
				t.Fatal(err)
			}
			passed := testwait.Receive(t, "the read that Apply passed", reading)
			before := passed.state(t)
			if passed.admission.TwoSubscribes != (name == "two-subscribes") {
				t.Fatalf("the read that Apply passed has TwoSubscribes %t", passed.admission.TwoSubscribes)
			}
			if err := before.Check(bothProjects); err != nil {
				t.Fatalf("a read that began before Apply is judged by the new list: %v", err)
			}
			s.requireOpenLoss(t, loss)

			if err := s.read(t.Context(), row.path, row.programs).state(t).Check(bothProjects); !errors.Is(err, rights.ErrRenew) {
				t.Fatalf("a read after Apply lets the lost project in: %v", err)
			}
			if name != "native" {
				return
			}

			id, differs, err := s.hold(t.Context(), before, []string{"P", "Q"}, nil)
			var changed *people.Changed
			if id != "" || differs != nil || !errors.As(err, &changed) {
				t.Fatalf("a list that was judged before Apply = %q, %q, %v; want it told that the applied list has changed", id, differs, err)
			}
			if rows := scalar[int](t, s.store.Pool, `select count(*) from session_lists`); rows != 0 {
				t.Fatalf("a list that was judged before Apply stored %d rows, want none", rows)
			}
			if err := changed.State.Check(bothProjects); !errors.Is(err, rights.ErrRenew) {
				t.Fatalf("judged again, the lost project is let in: %v", err)
			}
			if id, _, err := s.hold(t.Context(), changed.State, []string{"Q"}, []string{"P"}); err != nil || id == "" {
				t.Fatalf("what is left, judged by the new list = %q, %v; want it held", id, err)
			}
		})
	}
}

func TestAHoldThatApplyPassesIsLeftToTheLossesRow(t *testing.T) {
	t.Parallel()
	s := signInFixture(t)
	before := s.read(t.Context(), sessionpath.Native, []sessionpath.Path{sessionpath.Native}).state(t)
	if _, _, err := s.hold(t.Context(), before, []string{"P", "Q"}, nil); err != nil {
		t.Fatal(err)
	}
	list := s.locked(t, `select from session_lists for update`)
	type held struct {
		id  string
		err error
	}
	holding := make(chan held, 1)
	go func() {
		id, _, err := s.hold(testwait.Context(t), before, []string{"P", "Q"}, nil)
		holding <- held{id, err}
	}()
	storetest.AwaitLockWaiters(t, s.store.Pool, list, 1)
	loss := apply(t, s.applying, 11, accessList(t, false))
	if err := list.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := testwait.Receive(t, "the sign-in that Apply passed", holding); got.err != nil || got.id == "" {
		t.Fatalf("a sign-in whose statement began before Apply = %q, %v; want it held", got.id, got.err)
	}
	s.requireOpenLoss(t, loss)
}

func TestASignInWaitsForNoLockOfTheAppliedList(t *testing.T) {
	t.Parallel()
	s := signInFixture(t)
	s.locked(t, `select from dispatch_access_state for update`)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	state := s.read(ctx, sessionpath.Native, []sessionpath.Path{sessionpath.Native}).state(t)
	if id, _, err := s.hold(ctx, state, []string{"P", "Q"}, nil); err != nil || id == "" {
		t.Fatalf("while Apply holds its row the sign-in's list = %q, %v; want it held", id, err)
	}
}

func TestAServiceWithoutAProjectNeedsNoList(t *testing.T) {
	t.Parallel()
	a := applyFixture(t, false)
	access := &people.Access{Keys: a.keys}
	s := signIns{a, sessionpath.Store{Pool: a.store.Pool, Schema: a.store.Schema, Access: access},
		sessionlist.Store{Pool: a.store.Pool, Schema: a.store.Schema, Access: access}}
	state := s.read(t.Context(), sessionpath.Native, []sessionpath.Path{sessionpath.Native}).state(t)
	if err := state.Check(rights.Subject{Service: "example-job", Scope: rights.ScopePublic}); err != nil {
		t.Fatalf("before a first list a service without a project is refused: %v", err)
	}
	if err := state.Check(bothProjects); !errors.Is(err, rights.ErrNoList) {
		t.Fatalf("before a first list a person's projects are let in: %v", err)
	}
	if id, _, err := s.hold(t.Context(), state, nil, nil); err != nil || id == "" {
		t.Fatalf("before a first list the service's list = %q, %v; want it held", id, err)
	}
	apply(t, a, 10, accessList(t, true))
	if id, _, err := s.hold(t.Context(), state, nil, nil); id != "" || !errors.As(err, new(*people.Changed)) {
		t.Fatalf("a list that no list has judged = %q, %v after the first one is applied; want it judged again", id, err)
	}
}

func TestASignInReadsTheAppliedListByItsKey(t *testing.T) {
	t.Parallel()
	a := applyFixture(t, false)
	tx, err := a.store.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(t.Context())) }()
	if _, err := tx.Exec(t.Context(), `set local enable_seqscan = off`); err != nil {
		t.Fatal(err)
	}
	rows, err := tx.Query(t.Context(), `explain `+people.SelectReading(a.store.Schema, `''`))
	if err != nil {
		t.Fatal(err)
	}
	plan, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	if text := strings.Join(plan, "\n"); !strings.Contains(text, "Index Cond") {
		t.Fatalf("the statement finds the row by no key:\n%s", text)
	}
}

func TestAStatementSendsTheListOnlyWhereItHasChanged(t *testing.T) {
	t.Parallel()
	a := applyFixture(t, false)
	apply(t, a, 10, accessList(t, true))
	access := &people.Access{Keys: a.keys}
	sent := func(when string, want bool) people.State {
		t.Helper()
		reading := access.Reading()
		var signed *string
		var body []byte
		if err := a.store.Pool.QueryRow(t.Context(), `select signed_record, body from (`+people.SelectReading(a.store.Schema, "$1")+`) a`, reading.Known()).Scan(&signed, &body); err != nil {
			t.Fatal(err)
		}
		if (body != nil) != want {
			t.Fatalf("%s the statement sends %d bytes of the list, want them sent: %t", when, len(body), want)
		}
		if err := a.store.Pool.QueryRow(t.Context(), people.SelectReading(a.store.Schema, "$1"), reading.Known()).Scan(reading.Into()...); err != nil {
			t.Fatal(err)
		}
		return *reading.State()
	}
	sent("at the first sign-in", true)
	if err := sent("at the next one", false).Check(bothProjects); err != nil {
		t.Fatalf("the list that was kept refuses the sign-in: %v", err)
	}
	apply(t, a, 11, accessList(t, true))
	sent("after a confirmation", false)
	apply(t, a, 12, accessList(t, false))
	if err := sent("after a change", true).Check(bothProjects); !errors.Is(err, rights.ErrRenew) {
		t.Fatalf("a sign-in after the change is judged by the list that was kept: %v", err)
	}
	countAsRestored(t, a)
	if state := sent("after a restore", false); state.Hash != "" || !errors.Is(state.Check(bothProjects), rights.ErrNoList) {
		t.Fatalf("after a restore the list that was kept still counts: %+v", state)
	}
}
