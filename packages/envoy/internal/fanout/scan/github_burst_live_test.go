//go:build natslive

package scan_test

import (
	"fmt"
	"slices"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/scan"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// A context follows acme/widget, whose repository Cipher's stand-in answers for its project, and
// partition 0's passes keep that project fresh. Events of acme/widget that name it in payload.repo
// are copied while ENVOY_MAILBOXES has room; then a burst of them is stored while the stream is
// full. While it stays full, no source of the burst settles: the checkpoint stays below the first,
// and the mailbox holds no copy of any. Once the stream accepts again, each event's copy is stored
// before or when the checkpoint passes the event, and the mailbox holds every copy once, in source
// order. The burst is three windows of a Batch of 4, so it outlasts the window the owner holds
// unsettled and the owner stops pulling, as a full-store hold leaves it.
func TestAGitHubBurstDuringAFullStoreHoldIsCopiedBeforeTheCheckpointPassesIt(t *testing.T) {
	const batch, open, burst = 4, 3, 12
	w, _ := startFull(t, func(w *world, cfg *scan.Config) {
		cfg.Batch = batch
		w.cipher.answer(project, "acme/widget")
	})
	sid := w.sessionIn(t, "ses_burst", 0)
	w.register(t, sid, ctxN(1), contracts.GithubRepositoryPrefix("acme", "widget")+".>")
	w.awaitMarker(t, sid, ctxN(1))
	testwait.Until(t, "a pass record after acme/widget's authority record", func() (int, bool) {
		var passes int
		for _, msg := range w.messagesOn(t, bus.Stream, native.AuthorityPassSubject) {
			if len(msg.Header[listenerwire.CatchupAuthorityValidationHeader]) == 0 {
				passes++
			}
		}
		return passes, passes > 0 && len(w.messagesOn(t, bus.Stream, native.AuthorityRecordPrefix+"acme.widget")) > 0
	})

	subject := contracts.GithubSubject("acme", "widget", "push")
	event := func() uint64 {
		return w.publish(t, w.writer, &natsgo.Msg{Subject: subject, Data: fanouttest.GitHubEvent(t, subject, fanouttest.RepositoryPayload("acme/widget"))})
	}
	var sent []uint64
	// copiedThroughCheckpoint fails the test unless the mailbox holds a copy of each event at or
	// below the committed checkpoint. It reads the checkpoint first: a copy stored before the commit
	// is in the mailbox by the time the mailbox is read.
	copiedThroughCheckpoint := func(what string) uint64 {
		t.Helper()
		checkpoint := w.checkpoint(t, 0)
		copies := w.copiedSources(t, sid, ctxN(1))
		for _, seq := range sent {
			if seq <= checkpoint && !slices.Contains(copies, seq) {
				t.Fatalf("%s: partition 0's checkpoint is at %d, past the event at %d, and the mailbox holds copies of %v alone", what, checkpoint, seq, copies)
			}
		}
		return checkpoint
	}

	for range open {
		sent = append(sent, event())
	}
	w.awaitCheckpoint(t, 0, sent[open-1])
	copiedThroughCheckpoint("with ENVOY_MAILBOXES open")
	w.requireCopies(t, "with ENVOY_MAILBOXES open", sid, ctxN(1), sent...)

	w.fillUp(t, native.MailboxStream)
	for range burst {
		sent = append(sent, event())
	}
	first, last := sent[open], sent[len(sent)-1]
	w.awaitTaken(t, first)
	copiedThroughCheckpoint("with ENVOY_MAILBOXES full")
	w.requireCheckpointBelow(t, "with ENVOY_MAILBOXES full", first)
	w.requireCopies(t, "with ENVOY_MAILBOXES full", sid, ctxN(1), sent[:open]...)

	w.purgeFiller(t, native.MailboxStream)
	testwait.Until(t, fmt.Sprintf("partition 0's checkpoint to pass the burst's last event at %d, each copy stored first", last), func() (uint64, bool) {
		checkpoint := copiedThroughCheckpoint("once the stream accepts again")
		return checkpoint, checkpoint >= last
	})
	w.requireCopies(t, "once the stream accepts again", sid, ctxN(1), sent...)
}
