package jsstore_test

import (
	"errors"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/rolemailbox"
	"github.com/sjawhar/envoy/internal/rolemailbox/jsstore"
	"github.com/sjawhar/envoy/internal/testnats"
)

func TestStoreContractBehind(t *testing.T) {
	t.Parallel()
	split := testnats.StartSplit(t, streamConfig(ofAB, 0))
	store, behind := jsstore.New(split.Leader), jsstore.New(split.Behind)
	const ended, later = mailboxAB + ".ended", mailboxAB + ".later"
	put := func(subject string) rolemailbox.Ref {
		t.Helper()
		if err := store.Put(t.Context(), subject, nil, []byte("x"), rolemailbox.Cutoff{}); err != nil {
			t.Fatal(err)
		}
		c, err := store.Read(t.Context(), subject)
		if err != nil {
			t.Fatal(err)
		}
		return c.Ref
	}
	old := put(ended)
	split.Cut(t)
	if err := store.End(t.Context(), ended, old.Sequence); err != nil {
		t.Fatal(err)
	}
	wrote := put(later)
	if got, err := behind.Read(t.Context(), later); got.Ref != wrote && !errors.Is(err, rolemailbox.ErrTryAgain) {
		t.Errorf("the copy that was stored later: %+v, %v", got, err)
	}
	if got, err := behind.Read(t.Context(), ended); !errors.Is(err, rolemailbox.ErrGone) && !errors.Is(err, rolemailbox.ErrTryAgain) {
		t.Errorf("the copy that had ended: %+v, %v", got, err)
	}
	if got, err := behind.Subjects(t.Context(), mailboxAB); !slices.Equal(got, []string{later}) && !errors.Is(err, rolemailbox.ErrTryAgain) {
		t.Errorf("the list: %q, %v", got, err)
	}
}
