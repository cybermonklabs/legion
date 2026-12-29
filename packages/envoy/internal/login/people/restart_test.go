package people_test

import (
	"context"
	"crypto/ecdsa"
	"crypto/x509"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/accesswire"
	"github.com/sjawhar/envoy/internal/cipher/ends"
	"github.com/sjawhar/envoy/internal/login/people"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	dyingApply = "PEOPLE_TEST_DYING_APPLY"
	diedAtCuts = 73
)

type dying struct {
	DSN, Schema string
	PublicKey   []byte
	Pending     people.Pending
	Answer      accesswire.Answer
}

func applyAndDie(t *testing.T, given string) {
	var d dying
	if err := json.Unmarshal([]byte(given), &d); err != nil {
		t.Fatal(err)
	}
	public, err := x509.ParsePKIXPublicKey(d.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	keys, err := accesswire.NewKeys(public.(*ecdsa.PublicKey))
	if err != nil {
		t.Fatal(err)
	}
	pool, err := pgxpool.New(t.Context(), d.DSN)
	if err != nil {
		t.Fatal(err)
	}
	s := people.Store{Pool: pool, Schema: d.Schema, Cuts: ends.Store{Pool: pool, Schema: d.Schema}, CutOn: true,
		StartCuts: func(context.Context, []int64) error {
			os.Exit(diedAtCuts)
			return nil
		}}
	_, err = s.Apply(t.Context(), d.Pending, d.Answer, keys)
	t.Fatalf("Apply came back in the process that has to die as its cuts begin: %v", err)
}

func (a applying) dieApplying(t *testing.T, number int64, body []byte) {
	t.Helper()
	public, err := x509.MarshalPKIXPublicKey(a.public)
	if err != nil {
		t.Fatal(err)
	}
	p := pending(t, a)
	given, err := json.Marshal(dying{a.store.Pool.Config().ConnString(), a.store.Schema, public, p, answerFor(t, a, p, number, body)})
	if err != nil {
		t.Fatal(err)
	}
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	stdout, stderr, err := testwait.RunChild(t, binary, 30*time.Second, "^TestContactCannotBeUsedBeforeCutsBegin$", dyingApply+"="+string(given))
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != diedAtCuts {
		t.Fatalf("the process ended with %v, want exit %d as its cuts begin:\n%s\n%s", err, diedAtCuts, stdout, stderr)
	}
}

func TestContactCannotBeUsedBeforeCutsBegin(t *testing.T) {
	if given := os.Getenv(dyingApply); given != "" {
		applyAndDie(t, given)
	}
	t.Parallel()
	second := applyFixture(t, true)
	var began []int64
	second.store.StartCuts = func(_ context.Context, cuts []int64) error {
		began = slices.Clone(cuts)
		return nil
	}
	waiting := func() []int64 {
		t.Helper()
		return scalar[[]int64](t, second.store.Pool, `select array_agg(number order by number) from nats_cuts where kind like 'dispatch-%' and number <> all(coalesce($1::bigint[], '{}'))`, began)
	}
	refuses := func(when string) {
		t.Helper()
		if _, err := second.store.BeginRead(t.Context()); !errors.Is(err, people.ErrCutsPending) {
			t.Fatalf("%s, the second copy asks Dispatch: %v, want ErrCutsPending", when, err)
		}
	}
	resumes := func(number int64) time.Time {
		t.Helper()
		left := waiting()
		if err := second.store.ResumeCuts(t.Context()); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(began, left) {
			t.Fatalf("the second copy began with the cuts %v, want %v", began, left)
		}
		state := readApplied(t, second)
		if !state.Usable || pending(t, second).Question.Record.Number() != number {
			t.Fatalf("once the cuts have begun the state is %+v, want list %d usable and confirmed", state, number)
		}
		return state.ContactAt
	}

	second.dieApplying(t, 10, accessList(t, true))
	if state := readApplied(t, second); state.Source.Record.Number() != 10 || state.Usable {
		t.Fatalf("before the first list's cuts begin the state is %+v, want list 10 without a usable contact", state)
	}
	refuses("before the first list's cuts begin")
	contact := resumes(10)

	second.dieApplying(t, 11, accessList(t, false))
	if state := readApplied(t, second); state.Source.Record.Number() != 11 || !state.Usable || !state.ContactAt.Equal(contact) {
		t.Fatalf("before the next list's cuts begin the state is %+v, want list 11 with the contact of %s", state, contact)
	}
	refuses("before the next list's cuts begin")
	if later := resumes(11); !later.After(contact) {
		t.Fatalf("once the cuts have begun the contact is %s, want one after %s", later, contact)
	}
}
