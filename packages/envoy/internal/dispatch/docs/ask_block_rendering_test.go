package docs

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// askRenderingDocument holds the one ask block the AskRenderings tests read, q.
const askRenderingDocument = ":::ask{#q urgency=\"med\"}\nWhich way?\n\n- Left\n- Right\n:::\n"

// askRenderingFailedRead is the words of the line AskRenderings writes for a document read that
// failed on neither a store nor a room.
const askRenderingFailedRead = "the document read failed"

// newAskRenderingService is a document service on database reading documents through persistence,
// writing its lines to the returned log.
func newAskRenderingService(t *testing.T, database *store.Store, persistence VersionedStore) (*Service, *storetest.LockedLog) {
	t.Helper()
	logs, logger := testLogger(slog.LevelInfo)
	service := New(Deps{
		Store: database, Persistence: persistence, Events: events.NewBroker(), Identity: headerIdentity(database),
		Origins: testOrigins, Settle: time.Hour, Logger: logger,
	})
	testcleanup.Add(t, func() { _ = service.Shutdown(context.Background()) })
	return service, logs
}

// A fold of the stored history that panics is a fault of that history, not of the store: the
// document's asks get no block, so their readers draw the rows' texts, the answer says the document
// was not read (ErrAskBlocksNotRead) rather than that it holds no block, and the line names the
// document. Once the fold reads the history again, the block is read.
func TestAnAskBlocksDocumentWhoseFoldPanicsGivesNoBlockAndIsLogged(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	persistence := &panickingLoadStore{VersionedStore: NewPgVersioned(database)}
	artifactID := createDocument(t, database, "before")
	service, logs := newAskRenderingService(t, database, persistence)
	seedServiceText(t, service, artifactID, askRenderingDocument)
	persistence.panics.Store(true)

	renderings, err := service.AskRenderings(context.Background(), artifactID, []string{"q"})
	if !errors.Is(err, ErrAskBlocksNotRead) || len(renderings) != 0 {
		t.Fatalf("the asks of a document whose fold panics = %v, %v; want no block and ErrAskBlocksNotRead", renderings, err)
	}
	if line := logs.Lines(askRenderingFailedRead); !strings.Contains(line, "artifact="+artifactID) {
		t.Fatalf("logged %q for the failed read, want a line naming artifact %s; the log:\n%s", line, artifactID, logs.String())
	}

	persistence.panics.Store(false)
	testwait.Until(t, "the block to read once the fold no longer panics", func() (string, bool) {
		renderings, err := service.AskRenderings(context.Background(), artifactID, []string{"q"})
		block, held := renderings["q"]
		return fmt.Sprintf("%+v (%v)", renderings, err), err == nil && held && block.QuestionText == "Which way?"
	})
}

// A store that does not answer the document's read fails the read of its asks, and is not taken
// for a state of the document.
func TestAnAskBlocksDocumentTheStoreCannotReadFailsTheRead(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, askRenderingDocument)
	service, logs := newAskRenderingService(t, database, newUnreadableDocumentStore(database, artifactID))

	renderings, err := service.AskRenderings(context.Background(), artifactID, []string{"q"})
	if !errors.Is(err, ErrServiceUnavailable) || renderings != nil {
		t.Fatalf("the asks of a document the store cannot read = %v, %v; want ErrServiceUnavailable", renderings, err)
	}
	if line := logs.Lines(askRenderingFailedRead); line != "" {
		t.Fatalf("a store failure was logged as a document read that gives no block: %s", line)
	}
}

// A fold of the stored history that runs past its own bound gives no block either, as a fold that
// panics does, says the document was not read, and the line names the document.
func TestAnAskBlocksDocumentWhoseFoldTimesOutGivesNoBlockAndIsLogged(t *testing.T) {
	// Not parallel: it writes the package variable coldReadTimeout, 20 ms here, which bounds every
	// cold read in the process.
	database := storetest.Open(t)
	persistence := &timeoutLoadStore{VersionedStore: NewPgVersioned(database), started: make(chan struct{}, 1)}
	artifactID := createDocument(t, database, "before")
	service, logs := newAskRenderingService(t, database, persistence)
	seedServiceText(t, service, artifactID, askRenderingDocument)
	oldTimeout := coldReadTimeout
	coldReadTimeout = 20 * time.Millisecond
	testcleanup.Add(t, func() { coldReadTimeout = oldTimeout })

	renderings, err := service.AskRenderings(context.Background(), artifactID, []string{"q"})
	if !errors.Is(err, ErrAskBlocksNotRead) || len(renderings) != 0 {
		t.Fatalf("the asks of a document whose fold timed out = %v, %v; want no block and ErrAskBlocksNotRead", renderings, err)
	}
	select {
	case <-persistence.started:
	default:
		t.Fatal("the timed cold fold never reached LoadDocument")
	}
	if line := logs.Lines(askRenderingFailedRead); !strings.Contains(line, "artifact="+artifactID) {
		t.Fatalf("logged %q for the timed-out read, want a line naming artifact %s; the log:\n%s", line, artifactID, logs.String())
	}
}
