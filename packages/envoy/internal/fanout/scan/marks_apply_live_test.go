//go:build natslive

package scan_test

import (
	"slices"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/protocol"
	"github.com/sjawhar/envoy/internal/nativeaccounts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// A mark applies at its source P: the record stands with marked_at the source's stored time and
// its copy holds it, and the applied answer names, for each context registered below P, the
// mailbox sequence of its last mail copy below P, a context with several copies waiting among them,
// and the handled position its positions reader holds, 0 with none written. A context whose
// registration below P the session hold holds when the mark is decided, since its topic's text
// does not answer, is named too once the hold has drained, with its held copy as its last; a context
// registered above P while the answer waits is not. A marker is never a context's last copy: a
// context whose messages below P are its registration marker alone, or beside a gap marker, is
// named with 0, and its gap marker stays in its mailbox; so is a context whose registration below P
// the session hold holds at the decision with no copy below P.
func TestApplyMarkAnswersEachContextsPositions(t *testing.T) {
	t.Parallel()
	t.Run("copies waiting in each context", func(t *testing.T) {
		t.Parallel()
		w := startMarksWorld(t, fanouttest.Options{})
		sid := w.sessionIn(t, "ses_positions", 0)
		c1, c2 := w.owned(t, sid, ctxN(1), 1), w.owned(t, sid, ctxN(2), 1)
		w.startMarked(t, w.marksConfig("fanout-a", marksOn()))
		for range 3 {
			w.directMail(t, sid)
		}
		last1 := w.awaitMailboxCopies(t, c1, 3)[2].Sequence
		last2 := w.awaitMailboxCopies(t, c2, 3)[2].Sequence
		id, p := w.mark(t, sid, 1, 1)
		answer := w.awaitAnswer(t, sid, id)
		want := byContext([]native.MarkAppliedContext{{Context: c1.Ctx, LastBelowP: last1}, {Context: c2.Ctx, LastBelowP: last2}})
		if answer.Applied == nil || answer.Applied.P != p || !slices.Equal(answer.Applied.Contexts, want) {
			t.Fatalf("the mark at %d is answered %+v (applied %+v), want applied at %d with %+v", p, answer, answer.Applied, p, want)
		}
		rec := w.awaitRecord(t, sid, 1)
		if rec.Owner != nativeaccounts.RigOwner || rec.Source.Seq != p || !rec.MarkedAt.Equal(w.storedAt(t, p)) || rec.Ended != nil {
			t.Errorf("the record is %+v, want the owner's standing mark at %d marked at its source's stored time %s", rec, p, w.storedAt(t, p))
		}
		if c, ok := w.copyOf(t, sid); !ok || c.Record == nil || c.Record.N != 1 || c.Record.Version != rec.Version {
			t.Errorf("the copy is %+v (found %t), want the record's copy", c, ok)
		}
	})

	t.Run("a registration below P held when the mark is decided", func(t *testing.T) {
		t.Parallel()
		w := startMarksWorld(t, fanouttest.Options{})
		sid := w.sessionIn(t, "ses_held_registration", 0)
		open := w.owned(t, sid, ctxN(1), 1)
		p, proxy := w.startVia(t, w.boundConfig("fanout-a", marksOn(), 0), nil)
		awaitGate(t, p)
		w.awaitRegistrationMarker(t, open)
		held := w.heads.ContextOf(sid, native.NewContextAuthority(native.ProjectScopePerson, false, contextProjects(t, ctxN(2)), nativeaccounts.RigOwner, 1))
		missing := fanouttest.NoMessageForKey(t, proxy, fanouttest.TopicKey(t, sid, held.Ctx, alpha), testnats.UntilReleased)
		held.Register(alpha)
		mail := w.directMail(t, sid)
		w.awaitCheckpoint(t, 0, mail)
		if got := w.mailboxCopies(t, open); len(got) != 0 {
			t.Fatalf("with %s's registration held, %s's mailbox holds the copies %v, want none", held.Ctx, open.Ctx, got)
		}
		id, at := w.mark(t, sid, 1, 1)
		w.awaitRecord(t, sid, 1)
		w.requireNoAnswer(t, "while the registration below P is held", sid, id, time.Second)
		missing.Release()
		answer := w.awaitAnswer(t, sid, id)
		want := byContext([]native.MarkAppliedContext{
			{Context: open.Ctx, LastBelowP: w.awaitMailboxCopies(t, open, 1)[0].Sequence},
			{Context: held.Ctx, LastBelowP: w.awaitMailboxCopies(t, held, 1)[0].Sequence},
		})
		if answer.Applied == nil || answer.Applied.P != at || !slices.Equal(answer.Applied.Contexts, want) {
			t.Fatalf("once the hold drained the mark at %d is answered %+v (applied %+v), want applied at %d with each context registered below it %+v", at, answer, answer.Applied, at, want)
		}
	})

	t.Run("a registration above P stored before the answer goes", func(t *testing.T) {
		t.Parallel()
		w := startMarksWorld(t, fanouttest.Options{})
		sid := w.sessionIn(t, "ses_later_registration", 0)
		c := w.owned(t, sid, ctxN(1), 1)
		hold := &switchHold{}
		cfg := marksOn()
		cfg.Holds = hold
		w.startMarked(t, w.marksConfig("fanout-a", cfg))
		w.awaitRegistrationMarker(t, c)
		held := w.directMail(t, sid)
		hold.set(&protocol.Position{StreamID: w.notifications, Seq: held})
		last := w.awaitMailboxCopies(t, c, 1)[0].Sequence
		id, at := w.mark(t, sid, 1, 1)
		w.awaitRecord(t, sid, 1)
		later := w.owned(t, sid, ctxN(2), 1)
		w.awaitRegistrationMarker(t, later)
		hold.set(nil)
		answer := w.awaitAnswer(t, sid, id)
		want := []native.MarkAppliedContext{{Context: c.Ctx, LastBelowP: last}}
		if answer.Applied == nil || answer.Applied.P != at || !slices.Equal(answer.Applied.Contexts, want) {
			t.Fatalf("with %s registered above P, the mark at %d is answered %+v (applied %+v), want applied at %d with the context registered below it alone %+v", later.Ctx, at, answer, answer.Applied, at, want)
		}
	})

	t.Run("a context whose only message below P is its registration marker", func(t *testing.T) {
		t.Parallel()
		w := startMarksWorld(t, fanouttest.Options{})
		sid := w.sessionIn(t, "ses_marker_only", 0)
		c := w.owned(t, sid, ctxN(1), 1)
		w.startMarked(t, w.marksConfig("fanout-a", marksOn()))
		w.awaitRegistrationMarker(t, c)
		id, at := w.mark(t, sid, 1, 1)
		answer := w.awaitAnswer(t, sid, id)
		want := []native.MarkAppliedContext{{Context: c.Ctx}}
		if answer.Applied == nil || answer.Applied.P != at || !slices.Equal(answer.Applied.Contexts, want) {
			t.Fatalf("with %s's registration marker its one message below P, the mark at %d is answered %+v (applied %+v), want applied at %d with %+v", c.Ctx, at, answer, answer.Applied, at, want)
		}
	})

	t.Run("a registration below P held when the mark is decided, with no copy below P", func(t *testing.T) {
		t.Parallel()
		w := startMarksWorld(t, fanouttest.Options{})
		sid := w.sessionIn(t, "ses_held_marker_only", 0)
		open := w.owned(t, sid, ctxN(1), 1)
		p, proxy := w.startVia(t, w.boundConfig("fanout-a", marksOn(), 0), nil)
		awaitGate(t, p)
		w.awaitRegistrationMarker(t, open)
		held := w.heads.ContextOf(sid, native.NewContextAuthority(native.ProjectScopePerson, false, contextProjects(t, ctxN(2)), nativeaccounts.RigOwner, 1))
		missing := fanouttest.NoMessageForKey(t, proxy, fanouttest.TopicKey(t, sid, held.Ctx, alpha), testnats.UntilReleased)
		held.Register(alpha)
		id, at := w.mark(t, sid, 1, 1)
		w.awaitRecord(t, sid, 1)
		w.requireNoAnswer(t, "while the registration below P is held", sid, id, time.Second)
		missing.Release()
		answer := w.awaitAnswer(t, sid, id)
		want := byContext([]native.MarkAppliedContext{{Context: open.Ctx}, {Context: held.Ctx}})
		if answer.Applied == nil || answer.Applied.P != at || !slices.Equal(answer.Applied.Contexts, want) {
			t.Fatalf("once the hold drained the mark at %d is answered %+v (applied %+v), want applied at %d with each context registered below it and no copy below it %+v", at, answer, answer.Applied, at, want)
		}
		w.awaitRegistrationMarker(t, held)
	})

	t.Run("a context whose mail below P is withheld behind a gap marker", func(t *testing.T) {
		t.Parallel()
		w := startMarksWorld(t, fanouttest.Options{})
		sid := w.sessionIn(t, "ses_gap_marker_only", 0)
		// The scope of a session's second context names a project of its own, which the authority
		// writer never reads, so a GitHub source it follows is withheld from it with a
		// repository_withheld marker.
		c := w.heads.ContextOf(sid, native.NewContextAuthority(native.ProjectScopePerson, false, contextProjects(t, ctxN(2)), nativeaccounts.RigOwner, 1))
		c.Register(contracts.GithubRepositoryPrefix("acme", "widget") + ".>")
		w.startMarked(t, w.marksConfig("fanout-a", marksOn()))
		w.awaitRegistrationMarker(t, c)
		subject := contracts.GithubSubject("acme", "widget", "pr")
		w.publish(t, w.writer, &natsgo.Msg{Subject: subject, Data: fanouttest.GitHubEvent(t, subject, fanouttest.RepositoryPayload("acme/widget"))})
		gap := testwait.Until(t, "the repository_withheld marker in "+c.SID+"/"+c.Ctx+"'s mailbox", func() (uint64, bool) {
			for _, msg := range w.messagesOn(t, native.MailboxStream, mailbox(t, c)) {
				if natsgo.Header(msg.Header).Get(native.HeaderGapKind) == native.GapKindRepositoryWithheld {
					return msg.Sequence, true
				}
			}
			return 0, false
		})
		if got := w.mailboxCopies(t, c); len(got) != 0 {
			t.Fatalf("%s's mailbox holds the copies %v beside its gap marker, want none", c.Ctx, got)
		}
		id, at := w.mark(t, sid, 1, 1)
		answer := w.awaitAnswer(t, sid, id)
		want := []native.MarkAppliedContext{{Context: c.Ctx}}
		if answer.Applied == nil || answer.Applied.P != at || !slices.Equal(answer.Applied.Contexts, want) {
			t.Fatalf("with markers alone below P in %s's mailbox, the mark at %d is answered %+v (applied %+v), want applied at %d with %+v", c.Ctx, at, answer, answer.Applied, at, want)
		}
		kept := slices.ContainsFunc(w.messagesOn(t, native.MailboxStream, mailbox(t, c)), func(msg bus.SubjectMessage) bool {
			return msg.Sequence == gap && natsgo.Header(msg.Header).Get(native.HeaderGapKind) == native.GapKindRepositoryWithheld
		})
		if !kept {
			t.Errorf("once the mark is answered %s's mailbox no longer holds its gap marker at %d, want it kept for the session's read on wake", c.Ctx, gap)
		}
	})
}

// A mark decided while its session's own put is in flight is decided once that put's outcome is in,
// from the record the outcome leaves, and answered: an owner's retry of the same N while the
// create's record put is held is answered applied once the put lands. A takeover whose replay
// decides two marks of the session back to back, the deposed owner's checkpoint below both, answers
// the second once the first's write settles: the first, an applied mark whose record its end (a)
// ended, ends the written-back retake (m) at the revision read, and the deposed owner's retake, the
// second, is refused not_owner; the released deposed retake is refused.
func TestAMarkDecidedWhileItsSessionsPutIsInFlightIsAnsweredOnceItSettles(t *testing.T) {
	t.Parallel()
	t.Run("an owner's retry while the create's put is held", func(t *testing.T) {
		t.Parallel()
		w := startMarksWorld(t, fanouttest.Options{})
		sid := w.sessionIn(t, "ses_retry_in_flight", 0)
		c := w.owned(t, sid, ctxN(1), 1)
		cfg, hooks := heldMarks()
		w.startMarked(t, w.marksConfig("fanout-a", cfg))
		w.awaitRegistered(t, c)
		put := hooks.HoldRecordWrite(sid)
		t.Cleanup(put.Release)
		id, _ := w.mark(t, sid, 1, 1)
		testwait.Receive(t, "the create's record put to be held", put.Held())
		retry, _ := w.mark(t, sid, 1, 1)
		w.requireNoAnswer(t, "the owner's retry while the create's put is held", sid, retry, time.Second)
		put.Release()
		if answer := w.awaitAnswer(t, sid, id); answer.Applied == nil {
			t.Errorf("once the create's put landed the mark is answered %+v, want applied", answer)
		}
		if answer := w.answerWithin(t, "once the create's put landed", sid, retry, 5*time.Second); answer.Applied == nil {
			t.Errorf("once the create's put landed the owner's retry is answered %+v, want applied", answer)
		}
	})

	t.Run("a takeover's replay of a kept ended record's mark and the deposed retake", func(t *testing.T) {
		t.Parallel()
		w := startMarksWorld(t, shortLiveness)
		sid := w.sessionIn(t, "ses_replay_in_flight", 0)
		c := w.owned(t, sid, ctxN(1), 1)
		cfg, deposed := heldMarks()
		config := w.boundConfig("fanout-a", cfg, 0)
		config.CheckpointEvery = time.Hour
		a := w.activate(t, 0, config, 0)
		awaitGate(t, a.Partition)
		w.awaitRegistered(t, c)
		first, p1 := w.mark(t, sid, 1, 1)
		if answer := w.awaitAnswer(t, sid, first); answer.Applied == nil {
			t.Fatalf("the first mark is answered %+v, want applied", answer)
		}
		w.putOwnerEnd(t, sid, native.MarkEndCaseA, 1, 1)
		kept := w.awaitEnded(t, sid, native.MarkEndCaseA, 1)
		retake := deposed.HoldRecordWrite(sid)
		t.Cleanup(retake.Release)
		id, p := w.mark(t, sid, 1, 2)
		testwait.Receive(t, "the deposed owner's retake to be held", retake.Held())
		if got := w.checkpoint(t, 0); got >= p1 {
			t.Fatalf("the deposed owner's checkpoint is at %d, want below the first mark's source %d", got, p1)
		}
		a.conn.Close()
		w.retireByRequest(t, c)
		w.startHoldingReplay(t, "fanout-b", sid)()
		testwait.Until(t, "the replay to end the written-back retake (m)", func() (native.MarkRecord, bool) {
			rec, _, ok := w.record(t, sid)
			return rec, ok && rec.N == 2 && rec.Ended != nil
		})
		ended := w.requireEndedAt(t, "the replay of the first mark over the written-back retake", sid, 2, kept.Version+1, 0)
		if answer := w.answerWithin(t, "once the replay ended the written-back retake (m)", sid, id, 5*time.Second); answer.Refused == nil || answer.Refused.Reason != native.MarkRefusalNotOwner {
			t.Errorf("the replay of the deposed retake is answered %+v, want refused: not_owner", answer)
		}
		w.awaitCheckpoint(t, 0, p)
		retake.Release()
		time.Sleep(time.Second)
		w.requireUnchanged(t, "the deposed retake released after the replay passed its source", sid, ended)
	})
}

// awaitRegistrationMarker waits until c's mailbox holds its registration marker, once the partition
// has applied its registration.
func (w *marksWorld) awaitRegistrationMarker(t *testing.T, c *fanouttest.HeadContext) {
	t.Helper()
	testwait.Until(t, "the registration marker in "+c.SID+"/"+c.Ctx+"'s mailbox", func() (int, bool) {
		n := 0
		for _, msg := range w.messagesOn(t, native.MailboxStream, mailbox(t, c)) {
			if natsgo.Header(msg.Header).Get(native.HeaderMarker) == native.MarkerRegistration {
				n++
			}
		}
		return n, n == 1
	})
}

// byContext is cs in the answer's order, by context id.
func byContext(cs []native.MarkAppliedContext) []native.MarkAppliedContext {
	slices.SortFunc(cs, func(a, b native.MarkAppliedContext) int { return strings.Compare(a.Context, b.Context) })
	return cs
}
