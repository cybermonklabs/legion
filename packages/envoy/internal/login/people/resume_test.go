package people_test

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/login/people"
)

func TestResumingCutsCannotConfirmAnotherCopysUnstartedCuts(t *testing.T) {
	t.Parallel()
	a := applyFixture(t, false)
	first := apply(t, a, 10, accessList(t, true))
	a.store.CutOn = true
	var later people.Applied
	a.store.StartCuts = func(_ context.Context, cuts []int64) error {
		if !slices.Equal(cuts, first.Cuts) {
			t.Fatalf("resuming first snapshot = %v, want %v", cuts, first.Cuts)
		}
		other := a
		other.store.CutOn = false
		later = apply(t, other, 11, accessList(t, false))
		return nil
	}
	if err := a.store.ResumeCuts(t.Context()); err != nil {
		t.Fatal(err)
	}
	if state := readApplied(t, a); state.Usable || state.Source.Record.Number() != 11 {
		t.Fatalf("first resumption used another copy's contact: %+v", state)
	}
	if _, err := a.store.BeginRead(t.Context()); !errors.Is(err, people.ErrCutsPending) {
		t.Fatalf("first resumption confirmed another copy's unstarted cuts: %v", err)
	}
	a.store.StartCuts = func(_ context.Context, cuts []int64) error {
		if !slices.Equal(cuts, later.Cuts) {
			t.Fatalf("resuming newer cuts = %v, want %v", cuts, later.Cuts)
		}
		return nil
	}
	if err := a.store.ResumeCuts(t.Context()); err != nil {
		t.Fatal(err)
	}
	if !readApplied(t, a).Usable || pending(t, a).Question.Record.Number() != 11 {
		t.Fatal("resuming the remaining cuts did not enable their own contact")
	}
}
