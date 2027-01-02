package nativeclient_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
	"github.com/cybermonklabs/legion/packages/envoy/nativeclient"
)

func (r *mailRig) isReadUpTo(seq uint64) {
	r.svc.with(func() {
		r.svc.seq, r.svc.place = seq, native.SessionPlace{Seq: seq, LogID: r.svc.log, LogSeq: 10 * seq}
	})
}

func (r *mailRig) storesWithoutALiveText(text string) native.SessionMailCopy {
	r.svc.with(func() { r.svc.liveDead = true })
	r.svc.stores(text)
	r.svc.with(func() { r.svc.liveDead = false })
	all := r.svc.state().parcels
	return all[len(all)-1].copy
}

func TestSessionMail_LV10_TheMailboxSaysWhatWasBeforeUnderANewLiveName(t *testing.T) {
	t.Parallel()
	playsMail(t, "the rights grow", func(t *testing.T, r *mailRig) {
		r.isReadUpTo(42)
		r.signedIn(topicOne)
		grown := rights("other")
		grown.Projects, grown.NamesProjects = []string{"ACME", "OPS"}, true
		r.SetRights(grown)
		after(2 * time.Second)
		if conn, at := r.svc.state().conn, r.mailbox().Number; conn.number != 2 || at != 42 {
			t.Fatalf("connection %d is read up to %d, want 42 on the second one", conn.number, at)
		}
		r.storesWithoutALiveText("lost on the way")
		r.svc.stores("next")
		after(time.Second)
		r.host.got("lost on the way", "next")
		r.wantReach(3, 44)
		r.svc.placeIs(44)
	})
}

func TestSessionMail_LV11_ABadServiceHeaderHidesNoGap(t *testing.T) {
	t.Parallel()
	for name, change := range map[string]func(nats.Header){
		"whole":                   func(nats.Header) {},
		"without its change":      func(h nats.Header) { delete(h, native.HeaderChange) },
		"a change without number": func(h nats.Header) { h[native.HeaderChange] = []string{"many"} },
		"two changes":             func(h nats.Header) { h[native.HeaderChange] = []string{"7", "8"} },
		"without its log":         func(h nats.Header) { delete(h, native.HeaderLogID) },
	} {
		for _, behind := range [][]string{nil, {"behind the gap"}} {
			playsMail(t, fmt.Sprint(name, ", and ", len(behind), " messages behind it"), func(t *testing.T, r *mailRig) {
				gap := native.SessionMailPageGap{GapID: fmt.Sprintf("%032x", 7), Kind: native.SessionMailGapKindLost, Session: mySession, MailboxID: "m1", Since: 1}
				r.isReadUpTo(40)
				r.signedIn(topicOne)
				r.storesWithoutALiveText("no page names the entry as a copy")
				r.svc.with(func() {
					r.svc.parcels[0].hidden, r.svc.gaps = true, []native.SessionMailPageGap{gap}
				})
				conn := r.svc.state().conn
				entry := nats.Header{
					native.HeaderNatsStream:    {native.MailboxStream},
					native.HeaderNatsSubject:   {native.SessionMailboxPrefix + mySession + "." + conn.rights.Context},
					native.HeaderNatsSequence:  {"41"},
					native.HeaderMailboxID:     {"m1"},
					native.HeaderMailboxBefore: {"40"},
					native.HeaderLogID:         {"l1"},
					native.HeaderKind:          {native.SessionLiveGap},
					native.HeaderChange:        {"7"},
				}
				change(entry)
				conn.brings(entry, []byte("{}"))
				for _, text := range behind {
					r.svc.stores(text)
				}
				after(time.Second)
				r.host.got(append([]string{"gap " + gap.GapID}, behind...)...)
				r.wantReach(2, 41)
				if n := r.MailStatus().DroppedLive; n != 0 {
					t.Errorf("%d live texts are counted as dropped, and the entry says what it is", n)
				}
				if n := len(r.svc.sent(native.SessionCallVerbRefuse)); n != 0 {
					t.Errorf("%d refusals went out, want none", n)
				}
				r.svc.placeIs(41 + uint64(len(behind)))
			})
		}
	}
}

func TestSessionMail_LV13_ACopyThatComesLateFromTheClosedConnection(t *testing.T) {
	t.Parallel()
	for name, run := range map[string]struct{ onThePage, lateFirst bool }{
		"before the page that brings it": {true, true},
		"after the page that brought it": {true, false},
		"before its own live copy":       {false, true},
		"after its own live copy":        {false, false},
	} {
		playsMail(t, name, func(t *testing.T, r *mailRig) {
			r.host.answersWith(func(g *mailItem) *nativeclient.Answer {
				if strings.HasPrefix(g.Text, "open") {
					return nil
				}
				return &nativeclient.Handled
			})
			r.isReadUpTo(37)
			r.signedIn(topicOne)
			want := []string{"open 38", "open 39", "open 40"}
			for _, text := range want {
				r.svc.stores(text)
			}
			for begun := time.Now(); time.Since(begun) < 2*time.Hour; {
				after(9 * time.Minute)
				old := r.svc.state().conn
				r.breaks()
				if !run.onThePage {
					after(time.Second)
				}
				text := fmt.Sprint("stored after ", time.Since(begun))
				want = append(want, text)
				stored := r.storesWithoutALiveText(text)
				comesLate := func() {
					old.events.Live(r.svc.liveText(stored, old.rights))
					synctest.Wait()
				}
				if run.lateFirst {
					comesLate()
				}
				if !run.onThePage {
					conn := r.svc.state().conn
					conn.brings(r.svc.liveText(stored, conn.rights))
				}
				after(time.Second)
				if !run.lateFirst {
					comesLate()
				}
			}
			after(time.Second)
			r.host.got(want...)
			firstPage := map[int]time.Time{}
			for _, q := range r.svc.sent(native.SessionCallVerbMail) {
				if at, again := firstPage[q.Conn]; again {
					t.Errorf("connection %d reads at %s and again at %s, and nothing is missing", q.Conn, at, q.At)
				}
				firstPage[q.Conn] = q.At.Add(2 * lag)
			}
			if n := r.svc.state().conn.number; n != 15 || len(firstPage) != n {
				t.Errorf("%d of %d connections read, want each of 15", len(firstPage), n)
			}
			receipts := r.svc.sent(native.SessionCallVerbReceipt)
			for _, q := range receipts {
				if q.At.Before(firstPage[q.Conn]) {
					t.Errorf("connection %d confirms at %s, before its first page at %s", q.Conn, q.At, firstPage[q.Conn])
				}
			}
			if len(receipts) < 14 {
				t.Errorf("%d receipts went out, want one for each handled message", len(receipts))
			}
			r.svc.placeIs(37)
		})
	}
}

func (r *mailRig) readsAreStill(since time.Time) {
	r.t.Helper()
	told, waitsFor := since.Add(2*time.Minute), "a pause that the service named for mail"
	for _, q := range r.svc.sent(native.SessionCallVerbMail) {
		if !told.Before(q.At) && !told.After(q.At.Add(2*lag)) {
			waitsFor = "an answer to mail"
		}
	}
	r.isStill(since, told.Add(time.Second), waitsFor)
}

func TestSessionMail_RD10_ReadsThatStandStillAreToldBesideOtherAnswers(t *testing.T) {
	t.Parallel()
	playsMail(t, "heartbeats are answered", func(t *testing.T, r *mailRig) {
		r.signedIn(topicOne)
		r.svc.treats(func(q mailRequest, _ int) *mailTreatment {
			if q.Verb == native.SessionCallVerbMail {
				return &mailTreatment{answer: tryAgain(20 * time.Second)}
			}
			return nil
		})
		since := time.Now()
		r.breaks()
		r.svc.stores("one")
		after(2 * time.Hour)
		r.readsAreStill(since)
		if moves := r.host.hears(nativeclient.WordMailMoves); len(moves) != 0 {
			t.Errorf("the host hears that the mail moves, %+v, and no page has come", moves)
		}
		from := time.Now()
		r.svc.treats(nil)
		after(time.Minute)
		r.hasMoved(from)
		r.host.got("one")
		r.svc.placeIs(1)
	})
	playsMail(t, "receipts are answered with a lower place", func(t *testing.T, r *mailRig) {
		lower := func(q mailRequest) *mailTreatment {
			if q.Verb != native.SessionCallVerbReceipt {
				return nil
			}
			return &mailTreatment{answer: func(q mailRequest) []byte {
				return must(native.EncodeSessionReceiptAnswer(native.SessionCallAnswer[native.SessionPlaces]{RequestID: q.id, Result: &native.SessionPlaces{
					MailboxID: q.receipt.MailboxID, LogID: q.receipt.LogID, Places: map[string]native.SessionPlace{mySession: {LogID: q.receipt.LogID}},
				}}))
			}}
		}
		r.signedIn(topicOne)
		r.svc.treats(func(q mailRequest, _ int) *mailTreatment {
			if q.Verb == native.SessionCallVerbMail {
				return &mailTreatment{answer: tryAgain(20 * time.Second)}
			}
			return lower(q)
		})
		r.svc.stores("one")
		after(time.Minute)
		r.storesWithoutALiveText("two")
		r.svc.stores("three")
		after(time.Second)
		since := r.svc.last(native.SessionCallVerbMail).At
		r.wantReach(2, 3)
		receipts := len(r.svc.sent(native.SessionCallVerbReceipt))
		after(time.Hour)
		if n := len(r.svc.sent(native.SessionCallVerbReceipt)) - receipts; n < 90 {
			t.Fatalf("%d receipts go in the hour, want one every 30 seconds", n)
		}
		r.readsAreStill(since)
		if moves := r.host.hears(nativeclient.WordMailMoves); len(moves) != 0 {
			t.Errorf("the host hears that the mail moves, %+v, and no read has an answer", moves)
		}
		from := time.Now()
		r.svc.treats(func(q mailRequest, _ int) *mailTreatment { return lower(q) })
		after(10 * time.Minute)
		r.hasMoved(from)
		if still := r.host.hears(nativeclient.WordMailStill); len(still) != 1 {
			t.Errorf("the host hears %+v, and since %s only the answered place stays lower", still, from)
		}
		r.host.got("one", "two", "three")
		r.svc.treats(nil)
		after(time.Minute)
		r.svc.placeIs(3)
	})
}

func TestSessionMail_RD10_OnlyARefusalWithoutAnAnswerStandsStill(t *testing.T) {
	t.Parallel()
	playsMail(t, "while the mail goes on", func(t *testing.T, r *mailRig) {
		never := nativeclient.Never
		r.host.answersWith(func(g *mailItem) *nativeclient.Answer {
			if g.Text == "refused" {
				return &never
			}
			return &nativeclient.Handled
		})
		r.signedIn(topicOne)
		r.svc.treats(func(q mailRequest, _ int) *mailTreatment {
			if q.Verb == native.SessionCallVerbRefuse {
				return &mailTreatment{answer: elsewhere}
			}
			return nil
		})
		r.svc.stores("refused")
		want := []string{"refused"}
		goesOn := func() {
			for range 10 {
				text := fmt.Sprint("m", len(want))
				want = append(want, text)
				r.svc.stores(text)
				after(30 * time.Second)
			}
			r.host.got(want...)
		}
		goesOn()
		answered := len(r.svc.sent(native.SessionCallVerbRefuse))
		if answered < 8 {
			t.Errorf("%d refusals went out in five minutes, want them with pauses of 30 seconds at most", answered)
		}
		if still := r.host.hears(nativeclient.WordMailStill); len(still) != 0 {
			t.Errorf("the host hears %+v, and each refusal is answered", still)
		}
		r.svc.treats(func(q mailRequest, _ int) *mailTreatment {
			return &mailTreatment{loseAnswer: q.Verb == native.SessionCallVerbRefuse}
		})
		goesOn()
		since := r.svc.nth(native.SessionCallVerbRefuse, answered+1).At
		r.isStill(since, since.Add(2*time.Minute+time.Second), "an answer to refuse")
		from := time.Now()
		r.svc.treats(nil)
		after(time.Minute)
		r.hasMoved(from)
		r.svc.placeIs(uint64(len(want)))
	})
}

func instructionTo(t *testing.T, session string) string {
	t.Helper()
	subject, err := native.AgentInputSubject("acme", session, native.AgentInputInstruction)
	if err != nil {
		t.Fatal(err)
	}
	return subject
}

func TestSessionMail_NF3_AForeignInstructionLeavesOneLineWithoutItsText(t *testing.T) {
	t.Parallel()
	own, foreign := instructionTo(t, mySession), instructionTo(t, otherSession)
	for name, run := range map[string]struct{ subject, project, why string }{
		"of another session": {foreign, "ACME", native.AgentInputRefusalOtherSession},
		"of another project": {own, "OPS", native.AgentInputRefusalProjectMismatch},
		"malformed":          {own + ".extra", "ACME", native.AgentInputRefusalMalformed},
	} {
		for _, isLive := range []bool{true, false} {
			playsMail(t, fmt.Sprint(name, ", live ", isLive), func(t *testing.T, r *mailRig) {
				if isLive {
					r.signedIn(topicOne)
				} else {
					r.hasList(topicOne)
				}
				r.svc.stores("first")
				r.svc.stores("private words", func(c *native.SessionMailCopy) { c.OriginSubject, c.OriginProject = run.subject, run.project })
				r.svc.stores("third")
				if !isLive {
					r.start()
				}
				after(5 * time.Minute)
				r.host.got("first", "third")
				refusals := r.svc.sent(native.SessionCallVerbRefuse)
				if len(refusals) != 1 || refusals[0].refuse.Seq != 2 || refusals[0].refuse.Reason.Kind != native.AgentInputRefused || refusals[0].refuse.Reason.Case != run.why {
					t.Errorf("the refusals are %+v, want one of the instruction as %s", refusals, run.why)
				}
				var lines []string
				for line := range strings.Lines(r.logs.String()) {
					if strings.Contains(line, "refused") {
						lines = append(lines, line)
					}
					if strings.Contains(line, "private words") {
						t.Errorf("the log has the instruction's text: %s", line)
					}
				}
				if len(lines) != 1 || !strings.Contains(lines[0], messageID(2)) || !strings.Contains(lines[0], run.why) || !slices.Contains(r.logs.lines("WARN"), lines[0]) {
					t.Errorf("the log says %q of refusals, want one warning that names message 2 and %s", lines, run.why)
				}
				r.svc.placeIs(3)
			})
		}
	}
}
