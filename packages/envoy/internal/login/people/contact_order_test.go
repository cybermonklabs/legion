package people_test

import (
	"errors"
	"testing"
	"time"

	"github.com/sjawhar/envoy/accesswire"
	"github.com/sjawhar/envoy/internal/login/people"
)

func TestRestoreRejectsAQuestionSentBeforeTheRestore(t *testing.T) {
	t.Parallel()
	a := applyFixture(t, false)
	body := accessList(t, true)
	apply(t, a, 10, body)
	before := pending(t, a)
	answer := answerFor(t, a, before, 10, body)
	if err := a.store.RequireFresh(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := a.store.Apply(t.Context(), before, answer, a.keys); !errors.Is(err, people.ErrOldRequest) {
		t.Fatalf("a pre-restore question repaired restored state: %v", err)
	}
	if readApplied(t, a).Usable {
		t.Fatal("a pre-restore question established usable contact")
	}
	apply(t, a, 10, body)
	if !readApplied(t, a).Usable {
		t.Fatal("a fresh confirmation did not repair restored state")
	}
}

func TestContactNeverMovesBackToAnOlderQuestion(t *testing.T) {
	t.Parallel()
	a := applyFixture(t, false)
	body := accessList(t, true)
	apply(t, a, 10, body)
	older := pending(t, a)
	newer := pending(t, a)
	newerAnswer := answerFor(t, a, newer, 10, body)
	if _, err := a.store.Apply(t.Context(), newer, newerAnswer, a.keys); err != nil {
		t.Fatal(err)
	}
	contact := readApplied(t, a).ContactAt
	got, err := a.store.Apply(t.Context(), older, answerFor(t, a, older, 10, body), a.keys)
	if err != nil || got.Outcome != accesswire.Current || !readApplied(t, a).ContactAt.Equal(contact) {
		t.Fatalf("older confirmation moved contact backward: %+v, %v", got, err)
	}
}

func TestAConfirmationPastContactExpiryAdvancesItsEpoch(t *testing.T) {
	t.Parallel()
	a := applyFixture(t, false)
	body := accessList(t, true)
	apply(t, a, 10, body)
	first := readApplied(t, a)
	execute(t, a.store.Pool, `update dispatch_access_state set contact_at = clock_timestamp() - interval '601 seconds'`)
	apply(t, a, 10, body)
	recovered := readApplied(t, a)
	if !recovered.Usable || recovered.Epoch <= first.Epoch || recovered.ContactAt.Before(time.Now().Add(-time.Minute)) {
		t.Fatalf("confirmation after an unswept expiry reused the old validity epoch: %+v", recovered)
	}
}
