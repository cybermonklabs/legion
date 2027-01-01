//go:build testhooks

package docs

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/reearth/ygo/crdt"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
)

func storedWorkOf(t *testing.T) func() []StoredWork {
	t.Helper()
	var mu sync.Mutex
	var counted []StoredWork
	testcleanup.Add(t, CountStoredWorkForTest(func(work StoredWork) {
		mu.Lock()
		defer mu.Unlock()
		counted = append(counted, work)
	}))
	return func() []StoredWork {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(counted)
	}
}

func storedInOneUpdate(t *testing.T) (service *Service, artifactID string, stored int) {
	t.Helper()
	service, artifactID = newTestService(t)
	update, err := encodeDocumentTree(identifiedFixture(t, "# First\n"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := NewPgVersioned(service.store).AppendUpdate(context.Background(), artifactID, update); err != nil {
		t.Fatal(err)
	}
	return service, artifactID, len(update)
}

//nolint:paralleltest // it counts the decodes and renders of the whole process (CountStoredWorkForTest), which a test beside it would add to.
func TestCountStoredWorkReportsEachDecode(t *testing.T) {
	t.Run("a load", func(t *testing.T) {
		service, artifactID, stored := storedInOneUpdate(t)
		counted := storedWorkOf(t)
		loadDocument(t, NewPgVersioned(service.store), artifactID)
		if want := []StoredWork{{Kind: StoredDecode, Bytes: stored}}; !slices.Equal(counted(), want) {
			t.Errorf("a load reported %v, want %v", counted(), want)
		}
	})
	t.Run("the published write's text with no room open", func(t *testing.T) {
		service, artifactID, stored := storedInOneUpdate(t)
		rooms, err := service.store.Pool.Rooms()
		if err != nil {
			t.Fatal(err)
		}
		counted := storedWorkOf(t)
		if lost, err := service.lostAtStoredHead(context.Background(), rooms, &liveWrite{artifactID: artifactID, loss: &lossCheck{}}, nil); err != nil || len(lost) != 0 {
			t.Fatalf("judge the published write: lost %v, %v", lost, err)
		}
		if want := []StoredWork{{Kind: StoredDecode, Bytes: stored}}; !slices.Equal(counted(), want) {
			t.Errorf("judging a published write reported %v, want %v", counted(), want)
		}
	})
	t.Run("the decode cap", func(t *testing.T) {
		long := newDocumentCopy()
		text := long.GetText("long")
		long.Transact(func(transaction *crdt.Transaction) {
			text.Insert(transaction, 0, strings.Repeat("a", maxUpdateItems+1), nil)
		})
		many := newDocumentCopy()
		array := many.GetArray(oversizedArray)
		many.Transact(func(transaction *crdt.Transaction) {
			for range maxUpdateItems + 1 {
				array.Insert(transaction, 0, []any{1})
			}
		})
		stored := len(crdt.EncodeStateAsUpdateV1(many, nil))
		counted := storedWorkOf(t)
		if err := refuseUndecodable(long); err != nil {
			t.Fatal(err)
		}
		if got := counted(); len(got) != 0 {
			t.Errorf("asking whether one text past %d characters decodes reported %v, want nothing: it is one item", maxUpdateItems, got)
		}
		if err := refuseUndecodable(many); !errors.Is(err, ErrDocumentTooLarge) {
			t.Fatalf("a document of %d items answered %v, want ErrDocumentTooLarge", many.StructCount(), err)
		}
		if want := []StoredWork{{Kind: StoredDecode, Bytes: stored}}; !slices.Equal(counted(), want) {
			t.Errorf("asking whether a document past %d items decodes reported %v, want %v", maxUpdateItems, counted(), want)
		}
	})
	t.Run("a render", func(t *testing.T) {
		tree := identifiedFixture(t, "First.\n\nSecond.\n")
		counted := storedWorkOf(t)
		if _, err := documentMarkdown(tree); err != nil {
			t.Fatal(err)
		}
		if want := []StoredWork{{Kind: StoredRender, Bytes: len("First.\n\nSecond.\n")}}; !slices.Equal(counted(), want) {
			t.Errorf("a render reported %v, want %v", counted(), want)
		}
	})
}
