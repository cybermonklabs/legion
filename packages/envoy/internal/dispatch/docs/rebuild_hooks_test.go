//go:build testhooks

package docs

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

func setLatestVersion(t *testing.T, database *store.Store, artifactID, markdown string) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `update artifact_versions set markdown = $2 where artifact_id = $1`, artifactID, markdown); err != nil {
		t.Fatalf("store the latest version: %v", err)
	}
}

func storeLatestVersion(t *testing.T, database *store.Store, artifactID, markdown string) *Service {
	t.Helper()
	setLatestVersion(t, database, artifactID, markdown)
	service := New(Deps{Store: database, Persistence: &rebuildCaptureStore{VersionedStore: NewPgVersioned(database), invalid: true}})
	testcleanup.Add(t, func() {
		drainToGiveUp(t, service)
		_ = service.Shutdown(context.Background())
	})
	return service
}

// If this test fails because it is brittle, delete it.
func TestARebuildFromAVersionHoldingNewerContentIsRefusedAsNewerContent(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "before\n")
	newer := "before\n\n:::" + UnknownElementForTest + "{#newer-1}\nWritten by a newer build.\n:::\n"
	given := "Given text.\n"
	for _, markdown := range []*string{nil, &given} {
		service := storeLatestVersion(t, database, artifactID, newer)
		_, _, err := rebuildDocument(t, service, artifactID, markdown)
		if !errors.Is(err, ErrDocNewerContent) || errors.Is(err, ErrInvalidMarkdown) {
			t.Fatalf("rebuild beside a version holding newer content, with given text %t: %v, want ErrDocNewerContent and not ErrInvalidMarkdown", markdown != nil, err)
		}
		for _, words := range []string{UnknownElementForTest, "can be rebuilt once a build that knows the element serves again"} {
			if !strings.Contains(err.Error(), words) {
				t.Errorf("with given text %t, the refusal %q does not say %q", markdown != nil, err, words)
			}
		}
		if strings.Contains(err.Error(), "Try again in one minute") {
			t.Errorf("with given text %t, the refusal %q says to try again in one minute", markdown != nil, err)
		}
	}
}

func TestARebuildThatLostToAnotherOneIsRefusedAndChangesNothing(t *testing.T) {
	t.Parallel()
	const sentence = "Words of the old history."
	for _, test := range []struct {
		name    string
		replace func(t *testing.T, database *store.Store, artifactID string)
	}{
		{"another process rebuilds the document", func(t *testing.T, database *store.Store, artifactID string) {
			other, held, _ := newUnloadableService(t, storetest.SecondProcess(t, database))
			held.broken.Store(true)
			if _, _, err := rebuildDocument(t, other, artifactID, nil); err != nil {
				t.Fatalf("rebuild the document in the other process: %v", err)
			}
		}},
		{"a new history stands at the same head", func(t *testing.T, database *store.Store, artifactID string) {
			stored, err := ReadRoomHead(context.Background(), database.Pool, artifactID)
			if err != nil {
				t.Fatalf("read the document's room head: %v", err)
			}
			replaceHistoryAtSameHead(t, database, artifactID, stored.Generation+1, stored.Head, sentence+"\n")
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			artifactID := createDocument(t, database, sentence+"\n")
			appendUpdates(t, NewPgVersioned(database), artifactID, newProofHistory(t, 7).write(sentence+"\n"))
			service, held, _ := newUnloadableService(t, database)
			held.broken.Store(true)
			standing := func() (RoomHead, []historyRow, map[crdt.ClientID]struct{}) {
				head, err := ReadRoomHead(context.Background(), database.Pool, artifactID)
				if err != nil {
					t.Fatalf("read the document's room head: %v", err)
				}
				retired, err := readRetiredClients(context.Background(), database.Pool, artifactID)
				if err != nil {
					t.Fatalf("read the old history's clients: %v", err)
				}
				return head, storedHistory(t, database, artifactID), retired
			}
			var head RoomHead
			var history []historyRow
			var retired map[crdt.ClientID]struct{}
			held.afterSourceRead = func() {
				test.replace(t, database, artifactID)
				head, history, retired = standing()
			}

			_, _, err := rebuildDocument(t, service, artifactID, nil)
			if !errors.Is(err, ErrDocumentLive) || !strings.Contains(err.Error(), "changed while it was being rebuilt") {
				t.Fatalf("the rebuild that lost answered %v, want ErrDocumentLive, because the document changed meanwhile", err)
			}
			headAfter, historyAfter, retiredAfter := standing()
			if headAfter != head || !slices.EqualFunc(historyAfter, history, historyRow.equal) || !maps.Equal(retiredAfter, retired) {
				t.Fatalf("the rebuild that lost left the document at %+v with %d updates and the old clients %v, want %+v, %d and %v as the winner left them",
					headAfter, len(historyAfter), retiredAfter, head, len(history), retired)
			}
			requireOnce(t, "the document", storedMarkdown(t, database, artifactID), sentence)
		})
	}
}

func TestARebuildFromStoredUpdatesGoesOnBesideASavedVersionHoldingNewerContent(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "One.\n")
	first, second, _ := sourceUpdates(t)
	appendUpdates(t, NewPgVersioned(database), artifactID, first, second)
	setLatestVersion(t, database, artifactID, "One.\n\n:::"+UnknownElementForTest+"{#newer-1}\nWritten by a newer build.\n:::\n")
	service, held, _ := newUnloadableService(t, database)
	held.broken.Store(true)
	saved := savedVersionsOf(t, service, artifactID)

	report, _, err := rebuildDocument(t, service, artifactID, nil)
	if err != nil {
		t.Fatalf("rebuild from stored updates this build knows whole: %v", err)
	}
	requireSource(t, report, FromStoredUpdates, 1)
	if text, err := service.Text(context.Background(), artifactID); err != nil || text != "One.\n\nTwo.\n" {
		t.Fatalf("the rebuilt document reads %q (%v), want what its stored updates held", text, err)
	}
	if after := savedVersionsOf(t, service, artifactID); !maps.Equal(after, saved) {
		t.Fatalf("the rebuild left the versions %v, want %v", after, saved)
	}
}

//nolint:paralleltest // it stages a block in pmdoc's schema manifest for the whole process (pmdoc.UseStagedBlockForTest).
func TestARebuildFromAVersionHoldingAnElementThisBuildCannotCreateRestoresIt(t *testing.T) {
	restore, err := pmdoc.UseStagedBlockForTest("future", false)
	if err != nil {
		t.Fatalf("stage the future block as not creatable: %v", err)
	}
	testcleanup.Add(t, restore)
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "before\n")
	staged := "before\n\n:::future{#future-1}\nBody.\n:::\n"
	service := storeLatestVersion(t, database, artifactID, staged)
	if _, _, err := rebuildDocument(t, service, artifactID, nil); err != nil {
		t.Fatalf("rebuild from a version holding an element this build cannot create: %v", err)
	}
	if text, err := service.Text(context.Background(), artifactID); err != nil || text != staged {
		t.Fatalf("the rebuilt document reads %q (%v), want the version's %q", text, err, staged)
	}
}
