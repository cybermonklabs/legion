//go:build testhooks

package docs

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/doctext"
	"github.com/sjawhar/envoy/internal/dispatch/doctext/doctexttest"
)

type silence struct{ cause atomic.Pointer[error] }

func (s *silence) begin(cause error) { s.cause.Store(&cause) }

func (s *silence) end() { s.cause.Store(nil) }

func (s *silence) codec() doctext.Codec {
	answers := doctexttest.Respelled()
	return doctexttest.Codec{
		WriterNumber: answers.Writer(),
		ReadFunc: func(ctx context.Context, pieces []doctext.Piece) ([]doctext.Reading, error) {
			if cause := s.cause.Load(); cause != nil {
				return nil, *cause
			}
			return answers.Read(ctx, pieces)
		},
		WriteFunc: func(ctx context.Context, runs []doctext.Run) ([]doctext.Writing, error) {
			if cause := s.cause.Load(); cause != nil {
				return nil, *cause
			}
			return answers.Write(ctx, runs)
		},
	}
}

func (p *roomPeer) typeAndAdd(text string) {
	last := p.text("Last ")
	p.send(func(txn *crdt.Transaction) {
		last.Insert(txn, 0, text, nil)
		insertParagraphIn(txn, p.fragment, len(p.fragment.Children()), "", "Added.")
	})
}

func typedAndAdded(saved, text string) string {
	return strings.Replace(saved, "Last ", text+"Last ", 1) + "\nAdded.\n"
}

func TestACodecWithoutAnAnswerStoresNothing(t *testing.T) {
	t.Parallel()
	for name, cause := range map[string]error{"it is not available": doctext.ErrUnavailable, "it passes its limit": doctext.ErrLimit} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			saved := saveDocument(t, doctexttest.Respelled(), openedDocument, nil)
			var silent silence
			silent.begin(cause)
			service, peer := saved.open(t, silent.codec())
			service.settlementLimits.nextTry = 0
			if markdown, _, err := service.TextWithBlocks(t.Context(), saved.artifactID); !errors.Is(err, ErrServiceUnavailable) {
				t.Fatalf("a read without an answer gives %q (%v), want %v", markdown, err, ErrServiceUnavailable)
			}
			peer.typeAndAdd("Typed. ")
			room := service.srv.GetDoc(saved.artifactID)
			for range maxSettleFailures + 2 {
				settleCurrentGeneration(t, service, saved.artifactID)
			}
			if err := service.roomFailure(saved.artifactID); err != nil || service.srv.GetDoc(saved.artifactID) != room {
				t.Fatalf("the open document was given up: %v", err)
			}
			if pending, err := settlementPending(t.Context(), saved.database.Pool, saved.artifactID); err != nil || !pending {
				t.Errorf("the document's version is owed: %v (%v), want true", pending, err)
			}
			if versions := storedVersions(t, saved.database, saved.artifactID); versions != saved.versions || saved.latest(t) != saved.markdown {
				t.Fatalf("the document has %d versions, the last one %q, want the %d from before", versions, saved.latest(t), saved.versions)
			}

			silent.end()
			settleCurrentGeneration(t, service, saved.artifactID)
			want := typedAndAdded(saved.markdown, "Typed. ")
			if versions := storedVersions(t, saved.database, saved.artifactID); versions != saved.versions+1 || saved.latest(t) != want {
				t.Errorf("with an answer again the document has %d versions, the last one\n%s\nwant %d, the last one\n%s", versions, saved.latest(t), saved.versions+1, want)
			}
		})
	}
}

func TestALimitThatPassesLeavesNoVersionOwed(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		cause error
		waits bool
	}{
		{"it is not available", doctext.ErrUnavailable, false},
		{"it passes its limit", doctext.ErrLimit, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			saved := saveDocument(t, doctexttest.Respelled(), openedDocument, nil)
			var silent silence
			service, peer := saved.open(t, silent.codec())
			service.settlementLimits.nextTry = 200 * time.Millisecond
			peer.typeAndAdd("Typed. ")
			waitForLandedAppends(t, service, saved.artifactID)
			silent.begin(row.cause)
			service.settle = 20 * time.Millisecond
			began := service.clock.Now()
			settleNow(service, saved.artifactID)
			var again *time.Time
			if err := saved.database.Pool.QueryRow(t.Context(), `select retry_at from doc_settlements_pending where artifact_id = $1`, saved.artifactID).Scan(&again); err != nil {
				t.Fatalf("read when the document is settled again: %v", err)
			}
			if waits := again != nil && !again.Before(began.Add(service.settlementLimits.nextTry).Truncate(time.Microsecond)); waits != row.waits {
				t.Errorf("the next try is at %v, after one that began at %v; it waits the longest interval: %v, want %v", again, began, waits, row.waits)
			}
			silent.end()
			waitFor(t, roomWait(t), "the version of the last edit", func() bool {
				pending, err := settlementPending(t.Context(), saved.database.Pool, saved.artifactID)
				return err == nil && !pending
			})
			if want := typedAndAdded(saved.markdown, "Typed. "); saved.latest(t) != want {
				t.Errorf("the last version is\n%s\nwant\n%s", saved.latest(t), want)
			}
		})
	}
}
