//go:build unix

package fanouttest

import (
	"slices"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// ApplicationMailboxItems leaves out content-free term markers after checking their shape and
// subject condition. A reader delivers no application item for a term marker.
func ApplicationMailboxItems(t testing.TB, messages []bus.SubjectMessage) []bus.SubjectMessage {
	t.Helper()
	return slices.DeleteFunc(messages, func(msg bus.SubjectMessage) bool {
		h := natsgo.Header(msg.Header)
		if h.Get(native.HeaderMarker) != native.MarkerTerm {
			return false
		}
		expected := uint64(0)
		if value, named := h[native.HeaderMailboxPredecessor]; named {
			pred, ok := native.ParseMailboxPredecessor(h.Get(native.HeaderMailboxPredecessor))
			if len(value) != 1 || !ok {
				t.Fatalf("the term marker at %d carries an invalid predecessor %q", msg.Sequence, value)
			}
			expected = pred.Seq
		}
		if h.Get(native.HeaderNatsExpectedLastSubjectSequenceSubject) != msg.Subject || h.Get(native.HeaderNatsExpectedLastSubjectSequence) != native.FormatSequence(expected) || h.Get(native.HeaderNatsTTL) == "" {
			t.Fatalf("the term marker at %d carries %v, want a condition expecting %d on its own subject %s and Nats-TTL", msg.Sequence, h, expected, msg.Subject)
		}
		if len(msg.Data) != 0 || h.Get(native.HeaderPublicationDigest) != "" || h.Get(native.HeaderSourceSeq) != "" || h.Get(native.HeaderGapKind) != "" {
			t.Fatalf("the term marker at %d carries application data: headers %v, body %q", msg.Sequence, h, msg.Data)
		}
		return true
	})
}

// RequireMailboxPredecessors checks a mailbox whose whole retained history messages holds: its
// first message names no predecessor, each later message names the one before it, and a term
// marker's predecessor time is the preceding message's stored time.
func RequireMailboxPredecessors(t testing.TB, messages []bus.SubjectMessage) {
	t.Helper()
	if len(messages) == 0 {
		t.Fatal("the mailbox holds no message whose predecessor can be checked")
	}
	for i, msg := range messages {
		h := natsgo.Header(msg.Header)
		value, named := h[native.HeaderMailboxPredecessor]
		if i == 0 {
			if named {
				t.Fatalf("the first message at %d on %s names predecessor %q, want none", msg.Sequence, msg.Subject, value)
			}
			continue
		}
		previous := messages[i-1]
		pred, ok := native.ParseMailboxPredecessor(h.Get(native.HeaderMailboxPredecessor))
		if !named || len(value) != 1 || !ok || pred.Seq != previous.Sequence {
			t.Fatalf("the message at %d on %s names predecessor %q, want the preceding message at %d", msg.Sequence, msg.Subject, value, previous.Sequence)
		}
		stored := previous.Time.Add(time.Millisecond - time.Nanosecond).UnixMilli()
		if h.Get(native.HeaderMarker) == native.MarkerTerm && pred.UnixMs != stored {
			t.Fatalf("the term marker at %d names predecessor time %d, want stored time %d", msg.Sequence, pred.UnixMs, stored)
		}
	}
}
