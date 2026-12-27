//go:build natslive

package nativeclient_test

import (
	"fmt"
	"log/slog"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/nativeclient"
)

func finalAnswerLive(tap *wireTap, logs *logtest.Buffer) func(*nativeclient.SessionConfig) {
	return func(cfg *nativeclient.SessionConfig) {
		tap.on(cfg)
		cfg.Logger = slog.New(slog.NewJSONHandler(logs, nil))
		cfg.Periods.Heartbeat = finalAnswerHeartbeat
	}
}

func awaitFinalAnswerCount(t *testing.T, r *liveRig, code listenerwire.CatchupRefusalCode, want int) {
	t.Helper()
	awaitRecorded(t, fmt.Sprintf("count %d of %s", want, code), r.counts, func(all []nativeclient.Count) (int, bool) {
		n := finalAnswerCodeCounts(all, string(code))
		return n, n >= want
	})
}

const liveEarly = 10 * time.Second

func (r *liveRig) noneBefore(s *nativeclient.Session, since time.Time, wait time.Duration, what string, sent func() int, want int) {
	r.t.Helper()
	r.clock.Advance(wait - liveEarly)
	r.flushed(s)
	if n := sent(); n != want && r.clock.Now().Before(since.Add(wait)) {
		r.t.Fatalf("%s: %d, want %d", what, n, want)
	}
	r.clock.Advance(liveEarly)
}

func TestGoVFinalAnswerClassesOwnTerminalAndRestartOnRealNATS(t *testing.T) {
	t.Parallel()
	for _, code := range finalAnswerTerminalCodes {
		t.Run(string(code), func(t *testing.T) {
			t.Parallel()
			r := newForgedRig(t)
			refused, _ := r.storeRefused(r.malformed)
			logs := &logtest.Buffer{}
			s := r.startWith(r.cluster.URLs(), "final-answer-terminal", finalAnswerLive(r.tap, logs))
			r.dl.refuse(r.dl.letter(r.tap, refused, 1), listenerwire.CatchupRefusal{Code: code})
			stored := r.positionOf(r.ctx, "the position past the excluded copy, with no later mail", func(p native.NativePosition) bool { return p.MailboxSeq == refused.seq })
			if stored.ReadSeq != refused.seq || stored.Outcome != native.OutcomeAccounted || stored.SourceStreamID != "source-stream" || stored.SourceSeq != 1 {
				t.Fatalf("the final answer stored %q, want copy %d accounted with the source pair kept", writeLine(stored), refused.seq)
			}
			if err := s.Close(); err != nil {
				t.Fatal(err)
			}

			again := r.startWith(r.cluster.URLs(), "final-answer-terminal-restart", finalAnswerLive(r.tap, logs))
			r.awaitView(again, "the restarted session's read to end", func(v nativeclient.ContextView) bool {
				return v.Held != "" && !v.Reading && v.MailboxSeq == refused.seq
			})
			r.flushed(again)
			r.failed()
			if sent := sentOn(r.tap.carried.all(), serviceSubject(t, listenerwire.CatchupVerbDeadLetter, r.ctx)); len(sent) != 1 {
				t.Fatalf("the two sessions sent %d dead letters, want the first session's one", len(sent))
			}
			if calls := r.host.calls.all(); len(calls) != 0 {
				t.Fatalf("the host was shown %q, want nothing of the excluded copy", shown(calls))
			}
			if n := finalAnswerErrors(t, logs, refused.seq); n != 1 {
				t.Fatalf("copy %d has %d ERROR lines, want one:\n%s", refused.seq, n, logs)
			}
			if n := finalAnswerCodeCounts(r.counts.all(), string(code)); n != 1 {
				t.Fatalf("%s was counted %d times, want once", code, n)
			}
		})
	}
}

func TestGoVFinalAnswerRetryAndLoggingOwnCopiesOnRealNATS(t *testing.T) {
	t.Parallel()
	r := newForgedRig(t)
	svc := newRoleService(r.liveRig)
	refused, _ := r.storeRefused(r.malformed)
	later := r.store(2)
	logs := &logtest.Buffer{}
	configure := finalAnswerLive(r.tap, logs)
	s := r.startWith(r.cluster.URLs(), "final-answer-held", func(cfg *nativeclient.SessionConfig) {
		configure(cfg)
		cfg.Roles = []nativeclient.HeldRole{liveHeldRole(1, 7, 10)}
	})
	ownShown := func(seq uint64) bool {
		return slices.ContainsFunc(r.host.calls.all(), func(c hostCall) bool {
			return c.copy != nil && c.copy.MailboxSubject == r.mailbox && c.copy.MailboxSeq == seq
		})
	}
	deadLetter := serviceSubject(t, listenerwire.CatchupVerbDeadLetter, r.ctx)

	letter := r.dl.letter(r.tap, refused, 1)
	for answer := 1; answer <= 3; answer++ {
		answered := r.clock.Now()
		r.dl.refuse(letter, listenerwire.CatchupRefusal{Code: listenerwire.CatchupRefusalNotNative})
		awaitFinalAnswerCount(t, r.liveRig, listenerwire.CatchupRefusalNotNative, answer)
		r.flushed(s)
		if answer == 1 {
			testwait.Until(t, "the empty initial role read to end", func() (nativeclient.RoleView, bool) {
				v, held, err := nativeclient.SessionRoleView(testwait.Context(t), s, r.ctx, roleProject, roleName)
				if err != nil {
					t.Fatal(err)
				}
				return v, held && !v.Reading && v.Committed == 10
			})
			svc.push(roleCopy(11, 10))
			awaitRecorded(t, "role copy 11 at the host while the session copy is held", r.host.calls, func(all []hostCall) (struct{}, bool) {
				return struct{}{}, slices.ContainsFunc(all, func(c hostCall) bool {
					return c.copy != nil && c.copy.MailboxSubject == svc.subject && c.copy.MailboxSeq == 11
				})
			})
			svc.commit(svc.receipt(11, 1))
			testwait.Until(t, "the role copy's receipt taken while the session copy is held", func() (nativeclient.RoleView, bool) {
				v, held, err := nativeclient.SessionRoleView(testwait.Context(t), s, r.ctx, roleProject, roleName)
				if err != nil {
					t.Fatal(err)
				}
				return v, held && v.Committed == 11 && v.Pending == 0
			})
		}
		r.noneBefore(s, answered, finalAnswerHeartbeat, fmt.Sprintf("dead letters before heartbeat %d", answer),
			func() int { return len(sentOn(r.tap.carried.all(), deadLetter)) }, answer)
		r.unpassed(r.tap, refused.seq)
		letter = r.dl.letter(r.tap, refused, answer+1)
		if ownShown(later) {
			t.Fatalf("the host was shown copy %d while copy %d is held", later, refused.seq)
		}
	}
	r.dl.answer(letter)
	r.until("the later copy at the host", func() bool { return ownShown(later) })
	if written := r.writtenPast(later); !slices.ContainsFunc(written, func(p native.NativePosition) bool {
		return p.MailboxSeq == refused.seq && p.Outcome == native.OutcomeRefused
	}) {
		t.Fatalf("the session wrote %q, want copy %d refused once its dead letter was stored", writeLines(written), refused.seq)
	}
	if n := finalAnswerErrors(t, logs, refused.seq); n != 1 {
		t.Fatalf("copy %d has %d ERROR lines after three answers and a stored letter, want one:\n%s", refused.seq, n, logs)
	}

	second := r.mailAt(r.malformed())
	r.dl.refuse(r.dl.letter(r.tap, second, 1), listenerwire.CatchupRefusal{Code: listenerwire.CatchupRefusalRestrictedLane})
	awaitFinalAnswerCount(t, r.liveRig, listenerwire.CatchupRefusalRestrictedLane, 1)
	r.flushed(s)
	if n := finalAnswerErrors(t, logs, second.seq); n != 1 {
		t.Fatalf("the context's second held copy %d has %d ERROR lines, want its own one:\n%s", second.seq, n, logs)
	}
	r.clock.Advance(finalAnswerHeartbeat)
	r.dl.refuse(r.dl.letter(r.tap, second, 2), listenerwire.CatchupRefusal{Code: listenerwire.CatchupRefusalBadRequest})
	if p := r.positionOf(r.ctx, "the position past the second copy", func(p native.NativePosition) bool { return p.MailboxSeq == second.seq }); p.Outcome != native.OutcomeAccounted {
		t.Fatalf("the later final answer stored %q, want outcome accounted", writeLine(p))
	}
	if n := finalAnswerErrors(t, logs, second.seq); n != 2 {
		t.Fatalf("copy %d has %d ERROR lines after its final answer, want two:\n%s", second.seq, n, logs)
	}
	r.failed()
}

func TestGoVFinalAnswerRetryAndLoggingPredecessorCopyOnRealNATS(t *testing.T) {
	t.Parallel()
	r := newLiveRig(t, false)
	r.position()
	base := newMailboxCatchup(t, r)
	standin := &inheritedMailboxCatchup{mailboxCatchup: base}
	standin.intake = &deadLetterIntake{r: r, failures: base.failures, letters: &recorded[deadLetterCall]{}}
	pctx := inheritedContext(t, inheritedP)
	refused, _ := r.storeRefused(func() uint64 {
		return r.writer.SessionCopy(catchuptest.SessionCopy{
			SessionID: inheritedP, ContextID: pctx, Data: r.envelope(1),
			OriginSubject: familySubject(t, inheritedP, native.AgentInputInstruction),
		})
	})
	later := r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: inheritedP, ContextID: pctx, Data: r.envelope(2)})
	standin.seqs = []uint64{refused.seq, later}
	standin.serve(t)
	tap, logs := newWireTap(), &logtest.Buffer{}
	deadLetter := serviceSubject(t, listenerwire.CatchupVerbDeadLetter, r.ctx)
	sent := func() int { return len(sentOn(tap.carried.all(), deadLetter)) }
	started := r.clock.Now()
	s := r.startWith(r.cluster.URLs(), "final-answer-predecessor", finalAnswerLive(tap, logs))
	held := func(what string) {
		t.Helper()
		r.flushed(s)
		inheritedReportedPast(t, tap, r.ctx, inheritedP, refused.seq)
		if calls := r.host.calls.all(); len(calls) != 0 {
			t.Fatalf("after %s the host was shown %q past the held copy %d", what, shown(calls), refused.seq)
		}
	}

	malformed := standin.intake.letter(tap, refused, 1)
	if err := malformed.msg.Respond([]byte(fmt.Sprintf(`{"request_id":%q,"refusal":{"code":"a_code_of_tomorrow"}}`, malformed.req.RequestID))); err != nil {
		t.Fatal(err)
	}
	awaitCount(t, r.counts, nativeclient.CountReplyRefused, 1)
	held("the unlisted code")
	r.noneBefore(s, started, sessionPeriods.CatchupAnswer, "dead letters before the CatchupAnswer timeout", sent, 1)
	letter := standin.intake.letter(tap, refused, 2)
	if n := finalAnswerErrors(t, logs, refused.seq); n != 0 {
		t.Fatalf("the unlisted code gave %d ERROR lines, want none:\n%s", n, logs)
	}
	if slices.ContainsFunc(r.counts.all(), func(c nativeclient.Count) bool { return c.Detail == "a_code_of_tomorrow" }) {
		t.Fatalf("the unlisted code became a count's detail: %+v", r.counts.all())
	}
	for answer := 1; answer <= 3; answer++ {
		answered := r.clock.Now()
		standin.intake.refuse(letter, listenerwire.CatchupRefusal{Code: listenerwire.CatchupRefusalOtherProject})
		awaitFinalAnswerCount(t, r, listenerwire.CatchupRefusalOtherProject, answer)
		held(fmt.Sprintf("answer %d", answer))
		r.noneBefore(s, answered, finalAnswerHeartbeat, fmt.Sprintf("dead letters before heartbeat %d", answer), sent, answer+1)
		letter = standin.intake.letter(tap, refused, answer+2)
		held(fmt.Sprintf("heartbeat %d", answer))
	}
	standin.intake.answer(letter)
	r.hostShown(0, copyLine(later, 2))
	r.awaitView(s, "the context's own read to end", func(v nativeclient.ContextView) bool { return !v.Reading })
	r.clock.Advance(finalAnswerHeartbeat)
	r.until("the predecessor's progress reported past the later copy", func() bool { return standin.progress(nil) == later })
	inheritedNoNativeReceipts(t, r, tap)
	if n := finalAnswerErrors(t, logs, refused.seq); n != 1 {
		t.Fatalf("copy %d has %d ERROR lines, want one:\n%s", refused.seq, n, logs)
	}
	if failures := base.failures.all(); len(failures) != 0 {
		t.Fatalf("the stand-in failed: %v", failures)
	}
}
