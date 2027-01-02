package nativeclient_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
	"github.com/cybermonklabs/legion/packages/envoy/nativeclient"
)

const readingOrigin = "envoy.roles.v1.send.session." + otherSession + ".c1"

func TestTheHostGetsAMessageAsItIsStored(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		const text = "\n {\"payload_summary\" : \"caf\\u00e9 \\/ \\u003cb>\", \"later\":{ \"b\":1.0,\"a\":[ ]},\"trace_id\":\"t\",\"dedupe_key\":\"d\"," +
			"\"topic\":\"notifications.role.reviewer\", \"source_event_id\":\"s\",\"source\":\"agent\",\"issued_at\":1798387190,\"event_id\":\"e\"}\t"
		want := nativeclient.Copy{
			StoredAt: time.UnixMilli(1798387190123), Repeat: true, Digest: strings.Repeat("d", 64), OriginSubject: readingOrigin,
			OriginProject: reviewer.Project, Body: text,
		}
		envelope, err := listenerwire.DecodeEnvelope([]byte(text))
		if err != nil {
			t.Fatal(err)
		}
		want.Envelope = envelope
		r := newRig(t, reviewer)
		want.ID = r.svc.storeCopy(reviewer, text, readingOrigin, false)
		r.svc.with(func() {
			stored := &r.svc.mail[reviewer][0].copy
			stored.FirstAt, stored.PublicationDigest = uint64(want.StoredAt.UnixMilli()), want.Digest
		})
		r.start(t)
		after(2 * time.Second)
		items := r.host.of(reviewer)
		if len(items) != 1 {
			t.Fatalf("the host got %d items, want 1", len(items))
		}
		if got := *items[0].Item.Copy; !reflect.DeepEqual(got, want) {
			t.Errorf("the host got\n%+v, want\n%+v", got, want)
		}
	})
}

func readingTexts(from, to int) (all []string) {
	for i := from; i <= to; i++ {
		all = append(all, fmt.Sprintf("%04d", i))
	}
	return all
}

func readingUnread(t testing.TB, r *rig, role nativeclient.Role, want int) {
	t.Helper()
	if got := r.svc.unread(role); got != want {
		t.Errorf("%d messages are unread, want %d", got, want)
	}
}

func readingEnds(r *rig, verb string, role nativeclient.Role) (copies []string) {
	for _, q := range r.svc.sent(verb, role) {
		copies = append(copies, q.Copy)
	}
	return copies
}

func readingLast(r *rig, role nativeclient.Role) request {
	return r.svc.last(native.RoleCallVerbCatchup, role)
}

type numberedHost struct {
	*host
	intakeDelay time.Duration
	answerDelay time.Duration

	mu           sync.Mutex
	queue        []*given
	numbersDue   int
	cameMeantime []*given
	lastNumber   uint64
	stuckAt      string
	failsAt      string
	shown        []string
}

func newNumberedHost(r *rig) *numberedHost {
	h := &numberedHost{host: r.host}
	r.host.answers = h.take
	r.config.Host = h
	return h
}

func (h *numberedHost) take(g *given) *nativeclient.Answer {
	time.Sleep(h.intakeDelay)
	h.mu.Lock()
	defer h.mu.Unlock()
	switch {
	case h.numbersDue > 0:
		h.cameMeantime = append(h.cameMeantime, g)
	case g.Item.PutOffs < h.lastNumber:
		h.takeBackLocked(g)
	default:
		h.queue = append(h.queue, g)
	}
	return nil
}

func (h *numberedHost) Tell(w nativeclient.Word) {
	h.host.Tell(w)
	h.mu.Lock()
	defer h.mu.Unlock()
	if w.Kind == nativeclient.WordLost && len(h.queue) > 0 {
		off := h.queue
		h.queue = nil
		h.takeBackLocked(off...)
	}
}

func (h *numberedHost) afterAnswerDelay(do func()) {
	if h.answerDelay == 0 {
		do()
		return
	}
	time.AfterFunc(h.answerDelay, func() {
		h.mu.Lock()
		defer h.mu.Unlock()
		do()
	})
}

func (h *numberedHost) takeBackLocked(off ...*given) {
	h.numbersDue++
	h.afterAnswerDelay(func() {
		var number uint64
		for _, g := range slices.Backward(off) {
			number = h.answer(g, nativeclient.NotNow)
		}
		h.afterAnswerDelay(func() {
			h.lastNumber = max(h.lastNumber, number)
			h.numbersDue--
			if late := h.cameMeantime; len(late) > 0 {
				h.cameMeantime = nil
				h.takeBackLocked(late...)
			}
		})
	})
}

func (h *numberedHost) putOff(text string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	at := slices.IndexFunc(h.queue, func(g *given) bool { return g.Text == text })
	if at < 0 {
		h.t.Errorf("the host has nothing that says %q to put off", text)
		return
	}
	off := slices.Clone(h.queue[at:])
	h.queue = h.queue[:at]
	h.takeBackLocked(off...)
}

func (h *numberedHost) step() {
	h.mu.Lock()
	defer h.mu.Unlock()
	for len(h.queue) > 0 && h.queue[0].Text != h.stuckAt {
		if h.queue[0].Text == h.failsAt {
			off := h.queue
			h.queue, h.failsAt = nil, ""
			h.takeBackLocked(off...)
			return
		}
		h.shown = append(h.shown, h.queue[0].Text)
		h.answer(h.queue[0], nativeclient.Handled)
		h.queue = h.queue[1:]
	}
}

func (h *numberedHost) wants(t testing.TB, shown ...string) {
	t.Helper()
	h.mu.Lock()
	defer h.mu.Unlock()
	if !slices.Equal(h.shown, shown) {
		t.Errorf("the agent saw %q, want %q", h.shown, shown)
	}
}

func (h *numberedHost) numbers(from int) (numbers []uint64) {
	all := h.of(reviewer)
	for _, g := range all[min(from, len(all)):] {
		numbers = append(numbers, g.Item.PutOffs)
	}
	return numbers
}

func TestCase_R1(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, reviewer)
		for _, text := range readingTexts(1, 250) {
			r.svc.store(reviewer, text)
		}
		r.start(t)
		after(10 * time.Second)
		wantTexts(t, r, reviewer, readingTexts(1, 250)...)
		readingUnread(t, r, reviewer, 0)
	})
}

func TestCase_R2(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, reviewer)
		r.start(t)
		after(2 * time.Second)
		r.svc.store(reviewer, "one")
		after(2 * time.Second)
		r.svc.storeCopy(reviewer, body("two"), readingOrigin, false)
		after(time.Minute)
		wantTexts(t, r, reviewer, "one")

		r.svc.push(reviewer)
		after(time.Second)
		wantTexts(t, r, reviewer, "one", "two")
		if last := readingLast(r, reviewer); last.After != 0 {
			t.Errorf("the push a minute later brought a read after %d, want one from the start", last.After)
		}
	})
}

func TestCase_R3(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, reviewer)
		r.config.Rights = rights("narrow")
		r.svc.pageLooksAt = 2
		for _, text := range []string{"hidden", "hidden too", "seen"} {
			r.svc.store(reviewer, text)
		}
		r.svc.mail[reviewer][0].hidden, r.svc.mail[reviewer][1].hidden = true, true
		r.start(t)
		after(2 * time.Second)
		wantTexts(t, r, reviewer, "seen")
		reads := r.svc.sent(native.RoleCallVerbCatchup, reviewer)
		if len(reads) != 2 || reads[0].After != 0 || reads[1].After != 2 {
			t.Errorf("the reads were %+v, want one after 0 and one after 2", reads)
		}
	})
}

func TestCase_R4(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, reviewer)
		r.svc.pageLooksAt = 2
		for _, text := range []string{"one", "two", "three"} {
			r.svc.store(reviewer, text)
		}
		r.svc.treat = func(q request, n int) *treatment {
			next := map[int]uint64{2: q.After, 3: q.After - 1, 4: q.After}
			if q.Verb != native.RoleCallVerbCatchup || next[n] == 0 {
				return nil
			}
			return &treatment{answer: catchupAnswer(native.RoleCatchupAnswer{Result: native.RoleCatchupResultPage, Next: next[n], More: true})}
		}
		r.start(t)
		after(time.Minute)
		wantTexts(t, r, reviewer, "one", "two", "three")
		reads := r.svc.sent(native.RoleCallVerbCatchup, reviewer)
		if len(reads) != 5 {
			t.Fatalf("%d reads went out, want 5: %+v", len(reads), reads)
		}
		for i, least := range []time.Duration{5 * time.Second, 10 * time.Second, 20 * time.Second} {
			before, again := reads[i+1], reads[i+2]
			if waited := again.At.Sub(before.At); waited < least || waited > least+least/4 {
				t.Errorf("the read went again %s after a page that goes no further, want %s to %s", waited, least, least+least/4)
			}
			if again.After != 2 {
				t.Errorf("the read went again after %d, want after 2", again.After)
			}
		}
	})
}

func TestCase_R5(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, reviewer)
		r.host.answers = nil
		r.svc.store(reviewer, "open")
		r.svc.store(reviewer, "unconfirmed")
		lost := true
		r.svc.treat = func(q request, _ int) *treatment {
			return &treatment{loseRequest: q.Verb == native.RoleCallVerbReceipt && lost}
		}
		r.start(t)
		after(2 * time.Second)
		wantTexts(t, r, reviewer, "open", "unconfirmed")
		r.host.answer(r.host.nth(reviewer, 2), nativeclient.Handled)

		after(70 * time.Second)
		reads := len(r.svc.sent(native.RoleCallVerbCatchup, reviewer))
		r.svc.push(reviewer)
		after(time.Second)
		if last := readingLast(r, reviewer); last.After != 0 || len(r.svc.sent(native.RoleCallVerbCatchup, reviewer)) != reads+1 {
			t.Errorf("the push brought no read from the start: %+v", last)
		}
		readingUnread(t, r, reviewer, 2)
		wantTexts(t, r, reviewer, "open", "unconfirmed")

		r.svc.with(func() { lost = false })
		r.host.answer(r.host.nth(reviewer, 1), nativeclient.Handled)
		after(5 * time.Minute)
		readingUnread(t, r, reviewer, 0)
		wantTexts(t, r, reviewer, "open", "unconfirmed")
	})
}

func TestCase_R6(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, reviewer)
		record := map[string]bool{"one": true}
		var shown []string
		r.host.answers = func(g *given) *nativeclient.Answer {
			if !record[g.Text] {
				record[g.Text] = true
				shown = append(shown, g.Text)
			}
			return &nativeclient.Handled
		}
		one := r.svc.store(reviewer, "one")
		two := r.svc.store(reviewer, "two")
		r.start(t)
		after(2 * time.Second)
		wantTexts(t, r, reviewer, "one", "two")
		if !r.host.nth(reviewer, 1).Item.Copy.Repeat {
			t.Error("the message that the host knows came with no mark of a repeat")
		}
		if want := []string{"two"}; !slices.Equal(shown, want) {
			t.Errorf("the agent saw %q, want %q", shown, want)
		}
		if got, want := readingEnds(r, native.RoleCallVerbReceipt, reviewer), []string{one, two}; !slices.Equal(got, want) {
			t.Errorf("the receipts were for %q, want %q", got, want)
		}
		readingUnread(t, r, reviewer, 0)
	})
}

func TestCase_R7(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, reviewer)
		r.svc.store(reviewer, "older")
		r.start(t)
		after(2 * time.Second)
		r.svc.store(reviewer, "newer")
		after(2 * time.Second)
		wantTexts(t, r, reviewer, "older", "newer")
		if !r.host.nth(reviewer, 1).Item.Copy.Repeat {
			t.Error("the copy that is older than the claim has no mark of a repeat")
		}
		if r.host.nth(reviewer, 2).Item.Copy.Repeat {
			t.Error("the copy that is newer than the claim has the mark of a repeat")
		}
	})
}

func readingGaps(r *rig, role nativeclient.Role) (all []time.Time) {
	for _, g := range r.host.of(role) {
		if g.Item.Copy == nil {
			all = append(all, g.Item.Gap)
		}
	}
	return all
}

func readingWantsGaps(t testing.TB, r *rig, role nativeclient.Role, want ...time.Time) {
	t.Helper()
	if got := readingGaps(r, role); !slices.EqualFunc(got, want, time.Time.Equal) {
		t.Errorf("the host heard of the gaps %v, want %v", got, want)
	}
}

func TestCase_R8(t *testing.T) {
	t.Parallel()
	for _, run := range []struct {
		name    string
		answers func(*given) *nativeclient.Answer
	}{
		{"the host has saved the gap", handles},
		{"the host has not answered the gap", nil},
	} {
		t.Run(run.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t, reviewer)
				r.host.answers = run.answers
				first, second := time.Now().Add(-time.Hour), time.Now().Add(-time.Minute)
				r.svc.gaps[reviewer] = first
				r.start(t)
				after(2 * time.Second)
				readingWantsGaps(t, r, reviewer, first)

				r.svc.push(reviewer)
				after(2 * time.Second)
				readingWantsGaps(t, r, reviewer, first)

				r.svc.with(func() { r.svc.gaps[reviewer] = second })
				r.svc.push(reviewer)
				after(2 * time.Second)
				readingWantsGaps(t, r, reviewer, first, second)
				if n := len(r.svc.sent(native.RoleCallVerbCatchup, reviewer)); n != 3 {
					t.Errorf("%d pages came, want 3", n)
				}
			})
		})
	}
}

func TestCase_R9(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, reviewer)
		one := r.svc.store(reviewer, "one")
		r.svc.storeCopy(reviewer, strings.Replace(body("newer"), "{", `{"format":2,`, 1), readingOrigin, true)
		three := r.svc.store(reviewer, "three")
		r.start(t)
		after(2 * time.Second)

		check := func() {
			t.Helper()
			wantTexts(t, r, reviewer, "one", "three")
			readingUnread(t, r, reviewer, 1)
			wantHeard(t, r, reviewer, nativeclient.WordHeld, nativeclient.WordNewerFormat)
			if got, want := readingEnds(r, native.RoleCallVerbReceipt, reviewer), []string{one, three}; !slices.Equal(got, want) {
				t.Errorf("the receipts were for %q, want %q", got, want)
			}
			if got := readingEnds(r, native.RoleCallVerbRefuse, reviewer); len(got) != 0 {
				t.Errorf("the library refused %q", got)
			}
			if n := r.Status()[0].NewerFormat; n != 1 {
				t.Errorf("the status counts %d messages in a newer format, want 1", n)
			}
		}
		check()

		after(70 * time.Second)
		r.svc.push(reviewer)
		after(2 * time.Second)
		if n := len(r.svc.sent(native.RoleCallVerbCatchup, reviewer)); n != 2 || readingLast(r, reviewer).After != 0 {
			t.Errorf("there was no second read from the start: %d reads, the last after %d", n, readingLast(r, reviewer).After)
		}
		check()
	})
}

func readingUnreadable(r *rig) (all []*given) {
	for _, g := range r.host.of(reviewer) {
		if g.Item.Unreadable != nil {
			all = append(all, g)
		}
	}
	return all
}

func TestCase_R10(t *testing.T) {
	t.Parallel()
	for name, broken := range map[string]string{
		"no JSON":           `{"format":1,"event_id":`,
		"a field too few":   `{"format":1,"event_id":"e"}`,
		"no format, broken": `{"event_id":"e"}`,
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t, reviewer)
				isSaved := false
				r.host.answers = func(g *given) *nativeclient.Answer {
					if g.Item.Unreadable != nil && !isSaved {
						return nil
					}
					return &nativeclient.Handled
				}
				refused := r.svc.storeCopy(reviewer, broken, readingOrigin, true)
				next := r.svc.store(reviewer, "next")
				r.start(t)
				after(2 * time.Second)
				wantTexts(t, r, reviewer, "unreadable", "next")
				if got := r.host.nth(reviewer, 1).Item; got.Unreadable == nil || *got.Unreadable != (nativeclient.UnreadableMessage{MessageID: refused}) || got.Copy != nil || !got.Gap.IsZero() {
					t.Errorf("the host gets %+v, want the message %s alone, as one that cannot be read", got, refused)
				}
				if got := readingEnds(r, native.RoleCallVerbRefuse, reviewer); len(got) != 0 {
					t.Errorf("before the host has saved the word %q were refused", got)
				}
				if got, want := readingEnds(r, native.RoleCallVerbReceipt, reviewer), []string{next}; !slices.Equal(got, want) {
					t.Errorf("the receipts were for %q, want %q", got, want)
				}
				r.host.answer(r.host.nth(reviewer, 1), nativeclient.Handled)
				after(time.Second)
				if got, want := readingEnds(r, native.RoleCallVerbRefuse, reviewer), []string{refused}; !slices.Equal(got, want) {
					t.Errorf("the refusals were for %q, want %q", got, want)
				}
				for _, q := range r.svc.sent(native.RoleCallVerbRefuse, reviewer) {
					if want := (native.DeadLetterReason{Kind: "unreadable"}); q.refuse.Reason != want {
						t.Errorf("the refusal's reason was %+v, want %+v", q.refuse.Reason, want)
					}
				}
				wantHeard(t, r, reviewer, nativeclient.WordHeld)
				readingUnread(t, r, reviewer, 0)
			})
		})
	}
}

func TestCase_R10_TheProgramEnds(t *testing.T) {
	t.Parallel()
	for _, run := range []struct {
		name             string
		isSaved, isCrash bool
	}{
		{"before the host has saved the word, by a crash", false, true},
		{"before the host has saved the word, in order", false, false},
		{"before the refusal has its answer", true, true},
	} {
		t.Run(run.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t, reviewer)
				isFirst := true
				if !run.isSaved {
					r.host.answers = nil
				}
				r.svc.treat = func(q request, _ int) *treatment {
					return &treatment{loseRequest: isFirst && q.Verb == native.RoleCallVerbRefuse}
				}
				refused := r.svc.storeCopy(reviewer, `{"format":1,"event_id":`, readingOrigin, true)
				r.start(t)
				after(2 * time.Second)
				if run.isCrash {
					r.Close()
				} else {
					r.End(t.Context())
				}
				before := len(r.svc.sent(native.RoleCallVerbRefuse, reviewer))
				if (before > 0) != run.isSaved {
					t.Fatalf("%d refusals have gone out, and the host has saved the word %t", before, run.isSaved)
				}
				readingUnread(t, r, reviewer, 1)

				r.svc.with(func() { isFirst = false; delete(r.svc.leases, reviewer) })
				hostAnswers(r, handles)
				r.start(t)
				after(10 * time.Minute)
				all := readingUnreadable(r)
				if len(all) != 2 || all[1].Item.Unreadable.MessageID != refused {
					t.Errorf("the host gets the word %d times over both runs, want once in each", len(all))
				}
				if got, want := readingEnds(r, native.RoleCallVerbRefuse, reviewer)[before:], []string{refused}; !slices.Equal(got, want) {
					t.Errorf("the refusals of the second run were for %q, want %q", got, want)
				}
				readingUnread(t, r, reviewer, 0)
			})
		})
	}
}

func TestCase_R10_TheHostCannotSaveTheWord(t *testing.T) {
	t.Parallel()
	for name, answer := range map[string]nativeclient.Answer{"not now": nativeclient.NotNow, "never": nativeclient.Never} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t, reviewer)
				tries := 0
				r.host.answers = func(g *given) *nativeclient.Answer {
					if g.Item.Unreadable != nil {
						if tries++; tries < 4 {
							return &answer
						}
					}
					return &nativeclient.Handled
				}
				refused := r.svc.storeCopy(reviewer, `{"format":1,"event_id":`, readingOrigin, true)
				r.svc.storeCopy(reviewer, body("next"), readingOrigin, false)
				r.start(t)
				after(14 * time.Second)
				wantTexts(t, r, reviewer, "unreadable", "unreadable", "unreadable")
				if got := r.svc.sent(native.RoleCallVerbRefuse, reviewer); len(got) != 0 {
					t.Errorf("the refusal has gone out before the host has saved the word: %+v", got)
				}
				after(5 * time.Second)
				wantTexts(t, r, reviewer, "unreadable", "unreadable", "unreadable", "unreadable", "next")
				all := readingUnreadable(r)
				for i := range max(len(all)-1, 0) {
					if got := all[i+1].At.Sub(all[i].At); got != 5*time.Second {
						t.Errorf("try %d goes %s after the one before, want five seconds", i+2, got)
					}
				}
				if got, want := readingEnds(r, native.RoleCallVerbRefuse, reviewer), []string{refused}; !slices.Equal(got, want) {
					t.Errorf("the refusals were for %q, want %q", got, want)
				}
				readingUnread(t, r, reviewer, 0)
			})
		})
	}
}

func TestCase_R11(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, reviewer)
		input, err := native.AgentInputSubject("acme", mySession, native.AgentInputInstruction)
		if err != nil {
			t.Fatal(err)
		}
		const dispatch = "envoy.roles.v1.send.dispatch.dispatch"
		refused := r.svc.storeCopy(reviewer, body("input"), input, true)
		mention := r.svc.storeCopy(reviewer, strings.Replace(body("mention"), `"source":"agent"`, `"source":"dispatch"`, 1), dispatch, true)
		r.start(t)
		after(2 * time.Second)

		wantTexts(t, r, reviewer, "mention")
		if got := r.host.of(reviewer); len(got) == 1 {
			if c := got[0].Item.Copy; c.ID != mention || c.OriginSubject != dispatch || c.Envelope.Source != "dispatch" {
				t.Errorf("Dispatch's message came as %+v", c)
			}
		}
		refusals := r.svc.sent(native.RoleCallVerbRefuse, reviewer)
		if len(refusals) != 1 || refusals[0].Copy != refused {
			t.Fatalf("the refusals were %+v, want one, for %s", refusals, refused)
		}
		want := native.DeadLetterReason{Kind: "agent_input_refused", Case: "role_mailbox"}
		if got := refusals[0].refuse.Reason; got != want {
			t.Errorf("the refusal's reason was %+v, want %+v", got, want)
		}
		if got, want := readingEnds(r, native.RoleCallVerbReceipt, reviewer), []string{mention}; !slices.Equal(got, want) {
			t.Errorf("the receipts were for %q, want %q", got, want)
		}
		readingUnread(t, r, reviewer, 0)
	})
}

func TestCase_R12(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, reviewer, tester)
		r.host.answers = func(g *given) *nativeclient.Answer {
			if g.Item.Role == tester {
				return &nativeclient.Handled
			}
			return nil
		}
		one := r.svc.store(reviewer, "one")
		r.svc.store(reviewer, "two")
		r.svc.store(reviewer, "three")
		r.start(t)
		after(2 * time.Second)
		wantTexts(t, r, reviewer, "one", "two", "three")

		r.host.answer(r.host.nth(reviewer, 3), nativeclient.NotNow)
		r.host.answer(r.host.nth(reviewer, 2), nativeclient.NotNow)
		r.host.answer(r.host.nth(reviewer, 1), nativeclient.Handled)
		answered := time.Now()
		hostAnswers(r, handles)
		after(time.Second)
		r.svc.store(reviewer, "four")
		r.svc.store(tester, "other")
		after(time.Second)
		if got, want := readingEnds(r, native.RoleCallVerbReceipt, reviewer), []string{one}; !slices.Equal(got, want) {
			t.Errorf("the receipts were for %q, want %q", got, want)
		}
		wantTexts(t, r, tester, "other")
		readingUnread(t, r, tester, 0)

		after(answered.Add(5*time.Second - time.Millisecond).Sub(time.Now()))
		wantTexts(t, r, reviewer, "one", "two", "three")
		after(time.Second)
		wantTexts(t, r, reviewer, "one", "two", "three", "two", "three", "four")
		readingUnread(t, r, reviewer, 0)
	})
}

func TestNothingLaterStartsBehindANotNow(t *testing.T) {
	t.Parallel()
	t.Run("a later gap", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			r := newRig(t, reviewer)
			r.host.answers = nil
			for _, text := range readingTexts(1, 16) {
				r.svc.store(reviewer, text)
			}
			r.start(t)
			after(time.Second)
			r.svc.with(func() { r.svc.gaps[reviewer] = time.Now() })
			r.svc.push(reviewer)
			after(time.Second)
			r.host.answer(r.host.open(reviewer)[0], nativeclient.NotNow)
			after(20 * time.Second)
			wantTexts(t, r, reviewer, readingTexts(1, 16)...)
			hostAnswers(r, handles)
			for _, g := range r.host.open(reviewer) {
				r.host.answer(g, nativeclient.Handled)
			}
			after(20 * time.Second)
			wantTexts(t, r, reviewer, append(readingTexts(1, 16), "0001", "gap")...)
		})
	})
	t.Run("a later message, and the giving call itself fails", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			r := newRig(t, reviewer)
			var fails atomic.Bool
			fails.Store(true)
			r.host.fails = func(*given) error {
				if fails.Load() {
					return errors.New("the host cannot take it now")
				}
				return nil
			}
			r.svc.store(reviewer, "one")
			r.svc.store(reviewer, "two")
			r.start(t)
			after(8 * time.Second)
			wantTexts(t, r, reviewer, "one", "one")
			fails.Store(false)
			after(20 * time.Second)
			wantTexts(t, r, reviewer, "one", "one", "one", "two")
		})
	})
}

func TestADefiniteAnswerCountsForALaterMessage(t *testing.T) {
	t.Parallel()
	for _, first := range []string{"the not now", "the definite one"} {
		t.Run("first comes "+first, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t, reviewer)
				r.host.answers = nil
				for _, text := range readingTexts(1, 3) {
					r.svc.store(reviewer, text)
				}
				r.start(t)
				after(time.Second)
				open := r.host.open(reviewer)
				answers := []func(){
					func() { r.host.answer(open[0], nativeclient.NotNow) },
					func() { r.host.answer(open[1], nativeclient.Handled) },
				}
				if first != "the not now" {
					slices.Reverse(answers)
				}
				for _, answer := range answers {
					answer()
				}
				r.host.answer(open[2], nativeclient.NotNow)
				hostAnswers(r, handles)
				after(20 * time.Second)
				wantTexts(t, r, reviewer, "0001", "0002", "0003", "0001", "0003")
				readingUnread(t, r, reviewer, 0)
			})
		})
	}
}

func TestCase_R12_TheThirdIsPutOffLater(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, reviewer)
		r.host.answers = nil
		for _, text := range []string{"one", "two", "three"} {
			r.svc.store(reviewer, text)
		}
		r.start(t)
		after(2 * time.Second)
		open := r.host.open(reviewer)
		if len(open) != 3 {
			t.Fatalf("%d messages are open, want 3", len(open))
		}

		second := time.Now()
		r.host.answer(open[1], nativeclient.NotNow)
		hostAnswers(r, handles)
		r.svc.store(reviewer, "four")
		after(7 * time.Second)
		if again := r.host.of(reviewer)[3:]; len(again) != 0 {
			t.Fatalf("%q came %v after the second was put off, while the third was open", again[0].Text, again[0].At.Sub(second))
		}
		third := time.Now()
		r.host.answer(open[2], nativeclient.NotNow)
		after(6 * time.Second)
		for _, g := range r.host.of(reviewer)[3:] {
			if waited := g.At.Sub(third); waited < 5*time.Second || waited > 5*time.Second+2*lag {
				t.Errorf("%q came %v after the third was put off, want %v", g.Text, waited, 5*time.Second)
			}
		}
		wantTexts(t, r, reviewer, "one", "two", "three", "two", "three", "four")
		readingUnread(t, r, reviewer, 1)
	})
}

func TestCase_R13(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, reviewer)
		for _, text := range readingTexts(1, 1000) {
			r.svc.store(reviewer, text)
		}
		over := time.Now().Add(time.Hour)
		var handled []string
		r.host.answers = func(g *given) *nativeclient.Answer {
			if time.Now().Before(over) {
				return &nativeclient.NotNow
			}
			handled = append(handled, g.Text)
			return &nativeclient.Handled
		}
		r.start(t)
		r.svc.pushEachMinute(t.Context(), reviewer)
		after(over.Sub(time.Now()) - time.Millisecond)
		if n := len(r.svc.sent(native.RoleCallVerbCatchup, reviewer)); n != 1 {
			t.Errorf("%d pages were read while the host put off the first, want 1", n)
		}

		after(time.Minute)
		if want := readingTexts(1, 1000); !slices.Equal(handled, want) {
			t.Errorf("the host took %d messages, want 1000 in stored order: %q", len(handled), handled)
		}
		readingUnread(t, r, reviewer, 0)
		given := r.host.of(reviewer)
		for _, q := range r.svc.sent(native.RoleCallVerbCatchup, reviewer) {
			got := map[string]bool{}
			for _, g := range given {
				if !g.At.After(q.At) {
					got[g.Text] = true
				}
			}
			if uint64(len(got)) < q.After {
				t.Errorf("a page after %d was read when the host had been given %d messages", q.After, len(got))
			}
		}
	})
}

func TestCase_R13_TheNextPageDoesNotWaitForTheHost(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, reviewer)
		r.svc.pageLooksAt = 4
		r.host.answers = func(*given) *nativeclient.Answer { return nil }
		for _, text := range readingTexts(1, 12) {
			r.svc.store(reviewer, text)
		}
		r.start(t)
		after(5 * time.Second)
		wantTexts(t, r, reviewer, readingTexts(1, 12)...)
	})
}

func TestCase_R14(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, reviewer)
		r.svc.treat = func(q request, n int) *treatment {
			if q.Verb == native.RoleCallVerbCatchup && n == 1 {
				return &treatment{delay: 2 * time.Second, answer: catchupAnswer(native.RoleCatchupAnswer{Result: native.RoleCatchupResultPage})}
			}
			return nil
		}
		r.start(t)
		after(time.Second)
		r.svc.store(reviewer, "one")
		after(time.Second)
		wantTexts(t, r, reviewer)
		if n := len(r.svc.sent(native.RoleCallVerbCatchup, reviewer)); n != 1 {
			t.Fatalf("%d reads were open when the push came, want 1", n)
		}

		after(time.Second)
		wantTexts(t, r, reviewer, "one")
		after(30 * time.Second)
		if n := len(r.svc.sent(native.RoleCallVerbCatchup, reviewer)); n != 2 {
			t.Errorf("%d reads went out, want one more than the first", n)
		}
	})
}

func TestCase_R15(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, reviewer)
		r.host.answers = nil
		one := r.svc.store(reviewer, "one")
		two := r.svc.store(reviewer, "two")
		three := r.svc.store(reviewer, "three")
		r.start(t)
		after(2 * time.Second)
		wantTexts(t, r, reviewer, "one", "two", "three")

		r.host.answer(r.host.nth(reviewer, 2), nativeclient.Never)
		after(time.Second)
		refusals := r.svc.sent(native.RoleCallVerbRefuse, reviewer)
		if len(refusals) != 1 || refusals[0].Copy != two || refusals[0].refuse.Reason.Kind != "host_refused" {
			t.Errorf("the refusals were %+v, want one of %s with the host's reason", refusals, two)
		}
		if got := readingEnds(r, native.RoleCallVerbReceipt, reviewer); len(got) != 0 {
			t.Errorf("a receipt went out for %q before the host had answered", got)
		}

		r.host.answer(r.host.nth(reviewer, 1), nativeclient.Handled)
		after(time.Second)
		if got, want := readingEnds(r, native.RoleCallVerbReceipt, reviewer), []string{one}; !slices.Equal(got, want) {
			t.Errorf("the receipts were for %q, want %q", got, want)
		}
		r.host.answer(r.host.nth(reviewer, 3), nativeclient.Handled)
		after(time.Minute)
		if got, want := readingEnds(r, native.RoleCallVerbReceipt, reviewer), []string{one, three}; !slices.Equal(got, want) {
			t.Errorf("the receipts were for %q, want %q", got, want)
		}
		wantTexts(t, r, reviewer, "one", "two", "three")
		readingUnread(t, r, reviewer, 0)
	})
}

func TestCase_R16(t *testing.T) {
	t.Parallel()
	t.Run("three wait", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			r := newRig(t, reviewer)
			h := newNumberedHost(r)
			for _, text := range []string{"one", "two", "three"} {
				r.svc.store(reviewer, text)
			}
			r.start(t)
			after(2 * time.Second)
			wantTexts(t, r, reviewer, "one", "two", "three")
			if n := len(r.host.open(reviewer)); n != 3 {
				t.Errorf("%d messages are open, want 3 before the first answer", n)
			}

			h.putOff("one")
			after(6 * time.Second)
			wantTexts(t, r, reviewer, "one", "two", "three", "one", "two", "three")
			h.step()
			h.wants(t, "one", "two", "three")
			after(time.Second)
			readingUnread(t, r, reviewer, 0)
		})
	})
	t.Run("20 wait", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			r := newRig(t, reviewer)
			r.host.answers = nil
			for _, text := range readingTexts(1, 20) {
				r.svc.store(reviewer, text)
			}
			r.start(t)
			after(2 * time.Second)
			wantTexts(t, r, reviewer, readingTexts(1, 16)...)
			for last := 17; last <= 20; last++ {
				r.host.answer(r.host.nth(reviewer, last-16), nativeclient.Handled)
				synctest.Wait()
				wantTexts(t, r, reviewer, readingTexts(1, last)...)
				if n := len(r.host.open(reviewer)); n != 16 {
					t.Errorf("%d messages are open, want 16", n)
				}
			}
			for _, g := range r.host.open(reviewer) {
				r.host.answer(g, nativeclient.Handled)
			}
			after(time.Second)
			wantTexts(t, r, reviewer, readingTexts(1, 20)...)
			readingUnread(t, r, reviewer, 0)
		})
	})
}

func TestCase_R17_WhatAPutOffItemWaitsFor(t *testing.T) {
	t.Parallel()
	for _, run := range []struct {
		name     string
		isGap    bool
		alsoPuts bool
		want     []string
	}{
		{"an older message is open", false, false, []string{"two"}},
		{"and then the older one is put off as well", false, true, []string{"one", "two"}},
		{"an older gap is open", true, false, []string{"two"}},
		{"and then the older gap is put off as well", true, true, []string{"gap", "two"}},
	} {
		t.Run(run.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t, reviewer)
				r.host.answers = func(*given) *nativeclient.Answer { return nil }
				if run.isGap {
					r.svc.with(func() { r.svc.gaps[reviewer] = time.Now().Add(-time.Hour).Truncate(time.Millisecond) })
				} else {
					r.svc.store(reviewer, "one")
				}
				r.svc.store(reviewer, "two")
				r.start(t)
				after(20 * time.Second)
				open := r.host.open(reviewer)
				if len(open) != 2 || open[1].Text != "two" {
					t.Fatalf("the host has %q, want two items, the second message behind the other", r.host.texts(reviewer))
				}
				r.host.answer(open[1], nativeclient.NotNow)
				if run.alsoPuts {
					after(time.Second)
					r.host.answer(open[0], nativeclient.NotNow)
				}
				after(5*time.Second - time.Millisecond)
				if got := r.host.texts(reviewer); len(got) != 2 {
					t.Errorf("before the 5 seconds are over the host has got %q", got)
				}
				after(time.Second)
				if got := r.host.texts(reviewer)[2:]; !slices.Equal(got, run.want) {
					t.Errorf("after the 5 seconds the host gets %q again, want %q", got, run.want)
				}
			})
		})
	}
}

func TestCase_R17(t *testing.T) {
	t.Parallel()
	setup := func(t *testing.T, way time.Duration) (*rig, *numberedHost) {
		r := newRig(t, reviewer)
		h := newNumberedHost(r)
		h.answerDelay, h.stuckAt = way, "one"
		for _, text := range []string{"one", "two", "three"} {
			r.svc.store(reviewer, text)
		}
		r.start(t)
		after(2 * time.Second)
		wantTexts(t, r, reviewer, "one", "two", "three")
		h.putOff("three")
		return r, h
	}
	ends := func(t *testing.T, r *rig, h *numberedHost) {
		t.Helper()
		h.step()
		h.wants(t)
		h.stuckAt = ""
		h.step()
		h.wants(t, "one", "two", "three")
		after(time.Second)
		readingUnread(t, r, reviewer, 0)
	}

	t.Run("the first never ends", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			r, h := setup(t, 0)
			after(5*time.Second - time.Millisecond)
			wantTexts(t, r, reviewer, "one", "two", "three")
			after(time.Second)
			wantTexts(t, r, reviewer, "one", "two", "three", "three")
			if n := len(r.host.open(reviewer)); n != 3 {
				t.Errorf("%d messages are open, want the third beside the first two", n)
			}
			ends(t, r, h)
		})
	})
	t.Run("the first is put off while the third is open again", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			r, h := setup(t, 0)
			after(6 * time.Second)
			wantTexts(t, r, reviewer, "one", "two", "three", "three")
			h.putOff("one")
			h.step()
			h.wants(t)
			after(6 * time.Second)
			wantTexts(t, r, reviewer, "one", "two", "three", "three", "one", "two", "three")
			if got, want := h.numbers(3), []uint64{1, 4, 4, 4}; !slices.Equal(got, want) {
				t.Errorf("the calls after the first \"not now\" carry %d, want %d", got, want)
			}
			ends(t, r, h)
		})
	})
	t.Run("the first is put off just before the third starts again", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			r, h := setup(t, 100*time.Millisecond)
			after(5050 * time.Millisecond)
			wantTexts(t, r, reviewer, "one", "two", "three")
			h.putOff("one")
			after(75 * time.Millisecond)
			wantTexts(t, r, reviewer, "one", "two", "three", "three")
			h.stuckAt = ""
			h.step()
			h.wants(t)
			after(100 * time.Millisecond)
			h.step()
			h.wants(t)
			h.stuckAt = "one"

			after(6 * time.Second)
			wantTexts(t, r, reviewer, "one", "two", "three", "three", "one", "two", "three")
			if got, want := h.numbers(3), []uint64{1, 4, 4, 4}; !slices.Equal(got, want) {
				t.Errorf("the calls after the first \"not now\" carry %d, want %d", got, want)
			}
			ends(t, r, h)
		})
	})
}

func readingRestart(t testing.TB, r *rig) {
	t.Helper()
	r.Session.Close()
	receiptFree(r, reviewer)
	r.start(t)
}

func TestCase_R18(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, reviewer)
		record := map[string]string{}
		r.host.answers = func(g *given) *nativeclient.Answer {
			if record[g.Text] == "" {
				record[g.Text] = "no such order"
			}
			return &nativeclient.Never
		}
		refused := r.svc.store(reviewer, "one")
		ended := false
		r.svc.treat = func(q request, _ int) *treatment {
			return &treatment{loseRequest: q.Verb == native.RoleCallVerbRefuse && !ended}
		}
		r.start(t)
		after(2 * time.Second)
		wantTexts(t, r, reviewer, "one")
		readingUnread(t, r, reviewer, 1)
		before := len(r.svc.sent(native.RoleCallVerbRefuse, reviewer))

		r.svc.with(func() { ended = true })
		readingRestart(t, r)
		after(2 * time.Second)
		wantTexts(t, r, reviewer, "one", "one")
		refusals := r.svc.sent(native.RoleCallVerbRefuse, reviewer)[before:]
		if len(refusals) != 1 || refusals[0].Copy != refused || refusals[0].refuse.Reason.Kind != "host_refused" {
			t.Errorf("the refusals after the start were %+v, want one of %s with the host's reason", refusals, refused)
		}
		if got := readingEnds(r, native.RoleCallVerbReceipt, reviewer); len(got) != 0 {
			t.Errorf("a receipt went out for %q", got)
		}
		readingUnread(t, r, reviewer, 0)
	})
}

func TestCase_R19(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, reviewer)
		h := newNumberedHost(r)
		h.intakeDelay, h.stuckAt = 10*time.Millisecond, "0002"
		for _, text := range readingTexts(1, 17) {
			r.svc.store(reviewer, text)
		}
		r.start(t)
		after(2 * time.Second)
		wantTexts(t, r, reviewer, readingTexts(1, 16)...)

		h.step()
		synctest.Wait()
		wantTexts(t, r, reviewer, readingTexts(1, 17)...)
		h.putOff("0002")
		if h.lastNumber != 15 {
			t.Errorf("the host was given back %d, want 15", h.lastNumber)
		}
		if got := h.numbers(16); !slices.Equal(got, []uint64{0}) {
			t.Errorf("the 17th carries %d, want 0", got)
		}
		after(time.Second)
		h.stuckAt = ""
		h.step()
		h.wants(t, "0001")
		if n := len(r.host.open(reviewer)); n != 0 {
			t.Errorf("%d messages are open, want none: the host puts off the 17th too", n)
		}

		after(5 * time.Second)
		wantTexts(t, r, reviewer, append(readingTexts(1, 17), readingTexts(2, 17)...)...)
		if got := h.numbers(17); !slices.Equal(got, slices.Repeat([]uint64{16}, 16)) {
			t.Errorf("the calls after the pause carry %d, want 16 each", got)
		}
		h.step()
		h.wants(t, readingTexts(1, 17)...)
		after(time.Second)
		readingUnread(t, r, reviewer, 0)
	})
}

func TestCase_R20(t *testing.T) {
	t.Parallel()
	for name, off := range map[string]func(*numberedHost){
		"the host puts it off": func(h *numberedHost) { h.putOff("two") },
		"the host fails at it": func(h *numberedHost) {
			h.failsAt = "two"
			h.step()
		},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t, reviewer)
				h := newNumberedHost(r)
				h.answerDelay = 100 * time.Millisecond
				r.svc.store(reviewer, "one")
				r.svc.store(reviewer, "two")
				r.start(t)
				after(2 * time.Second)
				wantTexts(t, r, reviewer, "one", "two")

				r.svc.store(reviewer, "three")
				after(75 * time.Millisecond)
				off(h)
				after(85 * time.Millisecond)
				wantTexts(t, r, reviewer, "one", "two", "three")
				h.step()
				h.wants(t, "one")
				after(50 * time.Millisecond)
				h.step()
				h.wants(t, "one")

				after(6 * time.Second)
				wantTexts(t, r, reviewer, "one", "two", "three", "two", "three")
				if got, want := h.numbers(2), []uint64{0, 2, 2}; !slices.Equal(got, want) {
					t.Errorf("the third and the calls after it carry %d, want %d", got, want)
				}
				h.step()
				h.wants(t, "one", "two", "three")
				after(time.Second)
				readingUnread(t, r, reviewer, 0)
			})
		})
	}
}

func TestCase_H1(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, reviewer, tester)
		r.host.answers = func(g *given) *nativeclient.Answer {
			if g.Item.Role == tester {
				return &nativeclient.Handled
			}
			return nil
		}
		r.svc.pushEachMinute(t.Context(), reviewer, tester)
		r.svc.store(reviewer, "0001")
		r.start(t)
		after(30 * time.Second)
		for _, text := range readingTexts(2, 16) {
			r.svc.store(reviewer, text)
		}
		after(time.Second)
		wantTexts(t, r, reviewer, readingTexts(1, 16)...)
		oldest := r.host.nth(reviewer, 1).At

		after(oldest.Add(2*time.Minute - time.Millisecond).Sub(time.Now()))
		if lines := logOf(t, r, reviewer); len(lines) != 0 {
			t.Errorf("the library logged %+v before the call was open for two minutes", lines)
		}
		after(time.Second)
		r.svc.store(tester, "other")
		r.svc.store(reviewer, "0017")
		after(10 * time.Minute)
		lines := logOf(t, r, reviewer)
		if len(lines) != 1 {
			t.Fatalf("the library logged %+v, want one line", lines)
		}
		if l := lines[0]; l.Level != "INFO" || !strings.Contains(l.WaitsFor, "host") || !l.Since.Equal(oldest) {
			t.Errorf("the line is %+v, want an ordinary one that names the host since %s", l, oldest)
		}
		wantTexts(t, r, tester, "other")
		readingUnread(t, r, tester, 0)
		wantTexts(t, r, reviewer, readingTexts(1, 16)...)
		if n := len(r.host.open(reviewer)); n != 16 {
			t.Errorf("%d messages are open, want 16", n)
		}
	})
}

func TestCase_H1_FifteenGoOnBesideIt(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, reviewer)
		r.svc.store(reviewer, "stands")
		stands := time.Now().Add(20 * time.Minute)
		r.host.answers = func(g *given) *nativeclient.Answer {
			if g.Text == "stands" || time.Now().After(stands) {
				return nil
			}
			return &nativeclient.Handled
		}
		r.start(t)
		after(3 * time.Minute)
		if lines := logOf(t, r, reviewer); len(lines) != 1 {
			t.Fatalf("the library logged %+v, want the one line of two minutes", lines)
		}
		texts := readingTexts(1, 40)
		for _, text := range texts {
			r.svc.store(reviewer, text)
		}
		after(time.Minute)
		wantTexts(t, r, reviewer, append([]string{"stands"}, texts...)...)
		readingUnread(t, r, reviewer, 1)
		after(17 * time.Minute)
		for _, text := range readingTexts(41, 60) {
			r.svc.store(reviewer, text)
		}
		after(time.Minute)
		if n := len(r.host.open(reviewer)); n != 16 {
			t.Errorf("%d messages are open with the first, want 16", n)
		}
	})
}

func TestCase_H2(t *testing.T) {
	t.Parallel()
	for name, fails := range map[string]bool{"the host says not now": false, "the call fails": true} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t, reviewer)
				over := time.Now().Add(time.Hour)
				if fails {
					r.host.fails = func(*given) error {
						if time.Now().Before(over) {
							return errors.New("the agent's program does not answer")
						}
						return nil
					}
				} else {
					r.host.answers = func(*given) *nativeclient.Answer {
						if time.Now().Before(over) {
							return &nativeclient.NotNow
						}
						return &nativeclient.Handled
					}
				}
				r.svc.store(reviewer, "one")
				r.start(t)
				r.svc.pushEachMinute(t.Context(), reviewer)
				after(over.Sub(time.Now()) - time.Millisecond)
				if got := readingEnds(r, native.RoleCallVerbReceipt, reviewer); len(got) != 0 {
					t.Errorf("a receipt went out for %q, which the host has not taken", got)
				}
				tries, first := r.host.of(reviewer), r.host.nth(reviewer, 1).At
				for i, g := range tries[1:] {
					if waited := g.At.Sub(tries[i].At); waited != 5*time.Second {
						t.Fatalf("the message came again after %s, want 5s", waited)
					}
				}
				if len(tries) != 720 {
					t.Errorf("the message came %d times in the hour, want 720", len(tries))
				}
				lines := logOf(t, r, reviewer)
				if len(lines) != 1 {
					t.Fatalf("the library logged %+v in the hour, want one line", lines)
				}
				if l := lines[0]; !strings.Contains(l.WaitsFor, "host") || !l.Since.Equal(first) || l.Time.Sub(l.Since) != 2*time.Minute {
					t.Errorf("the line is %+v, want one after two minutes that names the host since %s", l, first)
				}

				after(10 * time.Second)
				lines = logOf(t, r, reviewer)
				if len(lines) != 2 || lines[1].WaitsFor != "" || lines[1].Time.Before(over) {
					t.Errorf("the library logged %+v, want one line more once the role moves", lines)
				}
				readingUnread(t, r, reviewer, 0)
			})
		})
	}
}

func TestCase_G1(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, reviewer)
		r.host.answers = nil
		for _, text := range readingTexts(1, 16) {
			r.svc.store(reviewer, text)
		}
		r.start(t)
		after(2 * time.Second)
		gap := time.Now()
		r.svc.with(func() { r.svc.gaps[reviewer] = gap })
		r.svc.push(reviewer)
		after(2 * time.Second)
		wantTexts(t, r, reviewer, readingTexts(1, 16)...)

		r.host.answer(r.host.nth(reviewer, 1), nativeclient.Handled)
		synctest.Wait()
		readingWantsGaps(t, r, reviewer, gap)
		last := func() *given { all := r.host.of(reviewer); return all[len(all)-1] }
		r.host.answer(last(), nativeclient.NotNow)
		after(6 * time.Second)
		readingWantsGaps(t, r, reviewer, gap, gap)

		r.host.answer(last(), nativeclient.NotNow)
		after(time.Second)
		r.svc.lose(nil)
		after(10 * time.Second)
		readingWantsGaps(t, r, reviewer, gap, gap, gap)

		r.host.answer(last(), nativeclient.Handled)
		r.svc.pushEachMinute(t.Context(), reviewer)
		after(3 * time.Minute)
		r.svc.lose(nil)
		after(3 * time.Minute)
		readingWantsGaps(t, r, reviewer, gap, gap, gap)
		if got, want := len(r.host.of(reviewer)), 16+3; got != want {
			t.Errorf("the host got %d items, want the 16 messages once each and the gap three times", got)
		}
	})
}

func TestCase_G2(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, reviewer)
		r.host.answers = nil
		older, newer := time.Now().Add(-time.Hour), time.Now().Add(-time.Minute)
		r.svc.gaps[reviewer] = older
		r.start(t)
		after(2 * time.Second)
		readingWantsGaps(t, r, reviewer, older)

		r.svc.with(func() { r.svc.gaps[reviewer] = newer })
		r.svc.push(reviewer)
		after(100 * time.Millisecond)
		if n := len(r.svc.sent(native.RoleCallVerbCatchup, reviewer)); n != 2 {
			t.Fatalf("%d reads went out, want the second to be open", n)
		}
		r.host.answer(r.host.nth(reviewer, 1), nativeclient.NotNow)
		hostAnswers(r, handles)

		after(time.Minute)
		readingWantsGaps(t, r, reviewer, older, older, newer)
	})
}

func TestCase_G3(t *testing.T) {
	t.Parallel()
	expire := func(r *rig) (at time.Time) {
		at = time.Now()
		r.svc.with(func() { r.svc.mail[reviewer], r.svc.gaps[reviewer] = nil, at })
		return at
	}
	t.Run("connected", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			r := newRig(t, reviewer)
			r.svc.pushEachMinute(t.Context(), reviewer)
			r.start(t)
			after(2 * time.Second)
			r.svc.storeCopy(reviewer, body("unread"), readingOrigin, false)
			after(10 * time.Second)
			gap := expire(r)
			after(2 * time.Minute)
			wantTexts(t, r, reviewer, "gap")
			readingWantsGaps(t, r, reviewer, gap)
		})
	})
	t.Run("cut off for ten minutes", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			r := newRig(t, reviewer)
			r.start(t)
			after(2 * time.Second)
			r.svc.storeCopy(reviewer, body("unread"), readingOrigin, false)
			after(time.Second)
			before := len(r.svc.sent(native.RoleCallVerbCatchup, reviewer))
			r.svc.lose(errors.New("no route"))
			after(time.Second)
			gap := expire(r)
			after(10 * time.Minute)
			wantTexts(t, r, reviewer)

			r.svc.with(func() { r.svc.refuse = nil })
			after(time.Minute)
			wantTexts(t, r, reviewer, "gap")
			readingWantsGaps(t, r, reviewer, gap)
			reads := r.svc.sent(native.RoleCallVerbCatchup, reviewer)[before:]
			if len(reads) != 1 || reads[0].After != 0 {
				t.Errorf("the reads of the new connection were %+v, want one from the start", reads)
			}
		})
	})
}

func TestCase_R19_BothAnswersFromInsideTheCall(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, reviewer)
		for _, text := range readingTexts(1, 17) {
			r.svc.store(reviewer, text)
		}
		both := false
		r.host.answers = func(g *given) *nativeclient.Answer {
			switch {
			case both:
				return &nativeclient.Handled
			case g.Text == "0016":
				both = true
				all := r.host.of(reviewer)
				r.host.answer(all[0], nativeclient.Handled)
				for _, other := range slices.Backward(all[1:]) {
					r.host.answer(other, nativeclient.NotNow)
				}
			}
			return nil
		}
		r.start(t)
		after(3 * time.Second)
		wantTexts(t, r, reviewer, readingTexts(1, 16)...)
		after(5 * time.Second)
		wantTexts(t, r, reviewer, append(readingTexts(1, 16), readingTexts(2, 17)...)...)
		for _, g := range r.host.of(reviewer)[16:] {
			if g.Item.PutOffs != 15 {
				t.Errorf("message %s comes with the number %d, want the 15 that the host was given back", g.Text, g.Item.PutOffs)
			}
		}
		readingUnread(t, r, reviewer, 0)
	})
}

func TestCase_H2_TheConnectionChanges(t *testing.T) {
	t.Parallel()
	for _, run := range []struct {
		down   time.Duration
		hidden int
	}{{0, 0}, {3 * time.Second, 0}, {0, 100}} {
		t.Run(fmt.Sprintf("it is away for %s, behind %d hidden messages", run.down, run.hidden), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t, reviewer)
				r.config.Rights = rights("narrow")
				for i := range run.hidden {
					r.svc.store(reviewer, fmt.Sprint("hidden ", i))
				}
				r.svc.with(func() {
					for _, m := range r.svc.mail[reviewer] {
						m.hidden = true
					}
				})
				over := time.Now().Add(4 * time.Minute)
				r.host.answers = func(*given) *nativeclient.Answer {
					if time.Now().Before(over) {
						return &nativeclient.NotNow
					}
					return &nativeclient.Handled
				}
				r.svc.store(reviewer, "one")
				r.start(t)
				for time.Now().Before(over) {
					after(50 * time.Second)
					readingAway(r, run.down)
				}
				after(2 * time.Minute)
				first, lines := r.host.nth(reviewer, 1).At, logOf(t, r, reviewer)
				if len(lines) != 2 || lines[1].WaitsFor != "" || lines[1].Time.Before(over) {
					t.Fatalf("the library logged %+v, want one line and one once the role moves", lines)
				}
				if l := lines[0]; !strings.Contains(l.WaitsFor, "host") || !l.Since.Equal(first) || l.Time.Sub(first) != 2*time.Minute {
					t.Errorf("the line is %+v, want one after two minutes that names the host since %s", l, first)
				}
				readingUnread(t, r, reviewer, run.hidden)
			})
		})
	}
}

func TestCase_H2_ThePauseOutlivesTheConnection(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, reviewer)
		r.host.answers = func(*given) *nativeclient.Answer { return &nativeclient.NotNow }
		r.svc.store(reviewer, "one")
		r.start(t)
		for range 5 {
			after(48 * time.Second)
			readingAway(r, 0)
		}
		after(10 * time.Second)
		given := r.host.of(reviewer)
		for i := 1; i < len(given); i++ {
			if d := given[i].At.Sub(given[i-1].At); d < 5*time.Second || d > 5*time.Second+6*lag {
				t.Errorf("the message comes %s after its last \"not now\", want 5 seconds", d)
			}
		}
		if len(given) < 45 {
			t.Errorf("the message came %d times in four minutes, want it every 5 seconds", len(given))
		}
	})
}

func readingAway(r *rig, down time.Duration) {
	if down == 0 {
		r.svc.lose(nil)
		return
	}
	r.svc.lose(errors.New("the server is not there"))
	after(down)
	r.svc.with(func() { r.svc.refuse = nil })
}

func TestAMessageThatIsGoneIsNotWaitedFor(t *testing.T) {
	t.Parallel()
	for _, run := range []struct {
		name string
		gone func(*rig)
	}{
		{"another holder has handled it", func(r *rig) {
			r.svc.take(reviewer)
			after(10 * time.Second)
			r.svc.with(func() { r.svc.mail[reviewer], r.svc.leases[reviewer].free = nil, true })
			_ = r.Claim(reviewer, false)
		}},
		{"it has expired while the connection was away", func(r *rig) {
			r.svc.lose(errors.New("the server is not there"))
			after(3 * time.Second)
			r.svc.with(func() { r.svc.mail[reviewer], r.svc.refuse = nil, nil })
		}},
	} {
		t.Run(run.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t, reviewer)
				r.host.answers = func(*given) *nativeclient.Answer { return &nativeclient.NotNow }
				r.svc.store(reviewer, "one")
				r.start(t)
				after(time.Minute)
				run.gone(r)
				after(10 * time.Minute)
				if l := r.svc.leaseOf(reviewer); !tenureMine(l) {
					t.Fatalf("the session does not hold the role: %+v", l)
				}
				for _, l := range logOf(t, r, reviewer) {
					if strings.Contains(l.WaitsFor, "host") {
						t.Errorf("the library waits for the host with a message that is gone: %+v", l)
					}
				}
			})
		})
	}
}

func TestAMessageThatIsPutOffComesAgainAlsoAfterItHasExpired(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, reviewer)
		r.svc.store(reviewer, "one")
		r.host.answers = func(*given) *nativeclient.Answer {
			r.svc.with(func() { r.svc.mail[reviewer] = nil })
			return &nativeclient.NotNow
		}
		r.start(t)
		after(2 * time.Second)
		hostAnswers(r, handles)
		after(time.Minute)
		wantTexts(t, r, reviewer, "one", "one")
		if receipts := r.svc.sent(native.RoleCallVerbReceipt, reviewer); len(receipts) != 1 {
			t.Errorf("%d receipts go out for a message that has expired, want one, which is answered done", len(receipts))
		}
	})
}

func TestAMessageThatIsPutOffLongAfterTheLossIsNotWaitedFor(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, reviewer)
		r.host.answers = func(*given) *nativeclient.Answer { return nil }
		r.svc.store(reviewer, "one")
		r.start(t)
		after(time.Second)
		r.svc.take(reviewer)
		_ = r.Claim(reviewer, false)
		after(20 * time.Minute)
		r.host.answer(r.host.open(reviewer)[0], nativeclient.NotNow)
		after(10 * time.Minute)
		lines := logOf(t, r, reviewer)
		if len(lines) != 2 || !strings.Contains(lines[0].WaitsFor, "host") || lines[1].WaitsFor != "" {
			t.Errorf("the library logged %+v, want one line while the host has the message and one once it has put it off", lines)
		}
	})
}

func TestARoleThatIsGoneDoesNotWaitForTheHost(t *testing.T) {
	t.Parallel()
	lose := func(r *rig) {
		r.svc.take(reviewer)
		_ = r.Claim(reviewer, false)
		after(time.Second)
	}
	for _, run := range []struct {
		name   string
		gone   func(*rig)
		answer *nativeclient.Answer
	}{
		{"it is lost after the not now", func(r *rig) {
			r.host.answer(r.host.open(reviewer)[0], nativeclient.NotNow)
			lose(r)
		}, nil},
		{"it is lost before the not now", func(r *rig) {
			lose(r)
			r.host.answer(r.host.open(reviewer)[0], nativeclient.NotNow)
		}, nil},
		{"the host gives it up", func(r *rig) {
			r.host.answer(r.host.open(reviewer)[0], nativeclient.NotNow)
			r.svc.lose(errors.New("the server is not there"))
			r.Release(reviewer)
		}, nil},
		{"the host gives it up after its lease is lost", func(r *rig) {
			r.svc.with(func() {
				delete(r.svc.leases, reviewer)
				r.svc.treat = func(q request, _ int) *treatment {
					if q.Verb == native.RoleCallVerbClaim {
						return &treatment{loseRequest: true}
					}
					return nil
				}
			})
			r.svc.await(native.RoleCallVerbClaim, reviewer, 2, 10*time.Millisecond)
			r.Release(reviewer)
			r.host.answer(r.host.open(reviewer)[0], nativeclient.NotNow)
		}, nil},
		{"its lease is lost while the host puts off, and the host gives it up", func(r *rig) {
			r.svc.with(func() {
				delete(r.svc.leases, reviewer)
				r.svc.treat = func(q request, _ int) *treatment {
					if q.Verb == native.RoleCallVerbClaim {
						return &treatment{loseRequest: true}
					}
					return nil
				}
			})
			r.svc.await(native.RoleCallVerbClaim, reviewer, 2, 10*time.Millisecond)
			r.Release(reviewer)
		}, &nativeclient.NotNow},
	} {
		t.Run(run.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t, reviewer)
				r.host.answers = func(*given) *nativeclient.Answer { return run.answer }
				r.svc.store(reviewer, "one")
				r.start(t)
				after(time.Second)
				run.gone(r)
				after(10 * time.Minute)
				for _, l := range logOf(t, r, reviewer) {
					if strings.Contains(l.WaitsFor, "host") {
						t.Errorf("the library waits for the host with a message of a role that is gone: %+v", l)
					}
				}
			})
		})
	}
}

func TestEachGapWaitsForTheHostByItself(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, reviewer)
		r.host.answers = func(*given) *nativeclient.Answer { return nil }
		r.svc.with(func() { r.svc.gaps[reviewer] = time.Now() })
		r.start(t)
		after(5 * time.Second)
		r.svc.with(func() { r.svc.gaps[reviewer] = time.Now() })
		r.svc.push(reviewer)
		after(time.Second)
		open := r.host.open(reviewer)
		if len(open) != 2 {
			t.Fatalf("%d gaps are with the host, want 2", len(open))
		}
		r.host.answer(open[0], nativeclient.Handled)
		after(5 * time.Minute)
		if lines := logOf(t, r, reviewer); len(lines) != 1 || !strings.Contains(lines[0].WaitsFor, "host") || !lines[0].Since.Equal(open[1].At) {
			t.Errorf("the library logged %+v, want one line for the second gap since %s", lines, open[1].At)
		}
		if all := r.Status(); all[0].Reason != nativeclient.ReasonHost {
			t.Errorf("the status is %+v, want one that waits for the host", all[0])
		}
	})
}

func TestAMethodOfTheHostThatDoesNotReturnIsNotSilent(t *testing.T) {
	t.Parallel()
	for _, method := range []string{"Tell", "Give"} {
		t.Run(method, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				const still = 20 * time.Second
				r := newRig(t, reviewer)
				r.config.Times.Still = still
				release := make(chan struct{})
				wait := func() { <-release }
				if method == "Tell" {
					r.host.busy = func(nativeclient.Word) { wait() }
				} else {
					r.host.answers = func(g *given) *nativeclient.Answer {
						g.answer(nativeclient.Handled)
						wait()
						return nil
					}
				}
				if method == "Give" {
					r.svc.store(reviewer, "one")
				}
				begun := time.Now()
				r.start(t)
				after(still - time.Second)
				if lines := logOf(t, r, reviewer); len(lines) != 0 {
					t.Errorf("the library logged %+v before %s were over", lines, still)
				}
				after(2 * time.Second)
				lines := logOf(t, r, reviewer)
				if len(lines) != 1 || !strings.Contains(lines[0].WaitsFor, "host") || lines[0].Since.Sub(begun) > time.Second {
					t.Fatalf("the library logged %+v, want one line that names the host since the call began", lines)
				}
				if s := r.Status()[0]; s.Reason != nativeclient.ReasonHost || !s.Since.Equal(lines[0].Since) {
					t.Errorf("the status is %+v, want the host since %s", s, lines[0].Since)
				}
				close(release)
				after(time.Second)
				if lines := logOf(t, r, reviewer); len(lines) != 2 || lines[1].WaitsFor != "" {
					t.Errorf("the library logged %+v, want one line more once the method returns", lines)
				}
				readingUnread(t, r, reviewer, 0)
			})
		})
	}
}

func TestAWordOfALostRoleThatDoesNotReturnIsNotSilent(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, reviewer)
		r.config.Times.Still = 20 * time.Second
		release := make(chan struct{})
		r.host.busy = func(w nativeclient.Word) {
			if w.Kind == nativeclient.WordLost {
				<-release
			}
		}
		r.start(t)
		after(10 * time.Second)
		first := r.svc.leaseOf(reviewer).epoch
		r.svc.take(reviewer)
		pushRaw(r, reviewer.Name, first)
		after(21 * time.Second)
		if lines := logOf(t, r, reviewer); len(lines) != 1 || !strings.Contains(lines[0].WaitsFor, "host") {
			t.Errorf("the library logged %+v, want one line that names the host after 20 seconds", lines)
		}
		close(release)
	})
}

func TestAHostThatDoesNotReturnToTheSessionIsNotSilent(t *testing.T) {
	t.Parallel()
	for _, method := range []string{"Tell no_rights", "Presence"} {
		t.Run(method, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t)
				release := make(chan struct{})
				if method == "Presence" {
					r.config.Presence = func() native.Presence { <-release; return native.Presence{} }
				} else {
					r.config.Rights = nativeclient.Rights{}
					r.host.busy = func(nativeclient.Word) { <-release }
				}
				s, err := nativeclient.Start(r.config)
				if err != nil {
					t.Fatal(err)
				}
				after(2*time.Minute + time.Second)
				if n := strings.Count(r.logs.String(), `"method":"`+method+`"`); n != 1 {
					t.Errorf("the library says %d times that the host does not return from %s, want once: %s", n, method, r.logs.String())
				}
				close(release)
				s.Close()
			})
		})
	}
}

func TestThePauseBeforeANewDialIsTheHostsToSet(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, reviewer)
		r.config.Times.Redial = 300 * time.Millisecond
		var dials []time.Time
		dial := r.config.Dial
		r.config.Dial = func(ctx context.Context, rights nativeclient.Rights, events nativeclient.Events) (nativeclient.Connection, error) {
			if dials = append(dials, time.Now()); len(dials) < 3 {
				return nil, errors.New("the server is not there")
			}
			return dial(ctx, rights, events)
		}
		r.start(t)
		after(5 * time.Second)
		if len(dials) != 3 || dials[1].Sub(dials[0]) != 300*time.Millisecond || dials[2].Sub(dials[1]) != 600*time.Millisecond {
			t.Errorf("the session dials at %v, want pauses of 300ms and 600ms", dials)
		}
	})
}

func TestThePauseAfterANotNowIsTheHostsToSet(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, reviewer)
		r.config.Times.PutOff = 700 * time.Millisecond
		r.host.answers = func(*given) *nativeclient.Answer { return &nativeclient.NotNow }
		r.svc.store(reviewer, "one")
		r.start(t)
		after(10 * time.Second)
		tries := r.host.of(reviewer)
		for i, g := range tries[1:] {
			if waited := g.At.Sub(tries[i].At); waited != 700*time.Millisecond {
				t.Fatalf("the message came again after %s, want 700ms", waited)
			}
		}
		if len(tries) < 10 {
			t.Errorf("the message came %d times in ten seconds", len(tries))
		}
	})
}

func TestCase_G1_EachOfTwoGapsIsSaved(t *testing.T) {
	t.Parallel()
	for name, comes := range map[string]func(*rig){
		"a push":                    func(r *rig) { r.svc.push(reviewer) },
		"on a new connection":       func(r *rig) { r.svc.lose(nil) },
		"under rights that are new": func(r *rig) { r.SetRights(rights("other")) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t, reviewer)
				saves := false
				r.host.answers = func(*given) *nativeclient.Answer {
					if saves {
						return &nativeclient.Handled
					}
					return &nativeclient.NotNow
				}
				r.start(t)
				after(20 * time.Second)
				gap := func() time.Time {
					at := time.Now().Truncate(time.Millisecond)
					r.svc.with(func() { r.svc.gaps[reviewer] = at })
					return at
				}
				one := gap()
				r.svc.push(reviewer)
				after(2 * time.Second)
				two := gap()
				comes(r)
				after(time.Second)
				r.host.mu.Lock()
				saves = true
				r.host.mu.Unlock()
				began := time.Now()
				after(5 * time.Minute)
				var saved []time.Time
				for _, g := range r.host.of(reviewer) {
					if g.Item.Copy == nil && !g.At.Before(began) {
						saved = append(saved, g.Item.Gap)
					}
				}
				if len(saved) != 2 || !saved[0].Equal(one) || !saved[1].Equal(two) {
					t.Errorf("the host saves the gaps %v, want %s and %s once each", saved, one, two)
				}
			})
		})
	}
}

func TestCase_G2_TheNextSessionGivesTheLastGap(t *testing.T) {
	t.Parallel()
	for name, leaves := range map[string]func(*rig){
		"the program has crashed": func(r *rig) { r.svc.grant(reviewer, mySession, "process-0").free = true },
		"the process goes on in a new session": func(r *rig) {
			r.config.PreviousSession = tenureLast
			r.svc.grant(reviewer, tenureLast, myProcess)
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				last := newRig(t, reviewer)
				last.host.answers = nil
				last.start(t)
				after(20 * time.Second)
				var gaps []time.Time
				for i := range 2 {
					at := time.Now().Truncate(time.Millisecond)
					gaps = append(gaps, at)
					last.svc.with(func() { last.svc.gaps[reviewer] = at })
					if i == 0 {
						last.svc.push(reviewer)
					}
					after(2 * time.Second)
					if i == 0 {
						last.Close()
					}
				}
				readingWantsGaps(t, last, reviewer, gaps[0])

				r := newRig(t, reviewer)
				r.svc.gaps[reviewer] = gaps[1]
				leaves(r)
				asked := 0
				r.host.answers = func(*given) *nativeclient.Answer {
					if asked++; asked < 3 {
						return &nativeclient.NotNow
					}
					return &nativeclient.Handled
				}
				r.start(t)
				after(5 * time.Minute)
				readingWantsGaps(t, r, reviewer, gaps[1], gaps[1], gaps[1])
			})
		})
	}
}

func TestAGapComesAgainOnlyOnceALaterOneHasEnded(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, reviewer)
		r.host.answers = func(*given) *nativeclient.Answer { return nil }
		r.svc.store(reviewer, "one")
		r.start(t)
		after(20 * time.Second)
		for range 2 {
			r.svc.with(func() { r.svc.gaps[reviewer] = time.Now().Truncate(time.Millisecond) })
			r.svc.push(reviewer)
			after(2 * time.Second)
		}
		gaps := r.host.open(reviewer)[1:]
		if len(gaps) != 2 {
			t.Fatalf("the host has %d gaps, want two", len(gaps))
		}
		r.host.answer(gaps[0], nativeclient.NotNow)
		after(time.Minute)
		if n := len(r.host.of(reviewer)); n != 3 {
			t.Errorf("%d items have come, want three while the later gap is still open", n)
		}
		r.host.answer(gaps[1], nativeclient.NotNow)
		after(6 * time.Second)
		if n := len(r.host.of(reviewer)); n != 5 {
			t.Errorf("%d items have come once both gaps are put off, want five", n)
		}
	})
}

func TestAWordAboutTheSessionThatHangsDelaysNoRole(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, reviewer)
		release := make(chan struct{})
		r.host.busy = func(w nativeclient.Word) {
			if w.Role == (nativeclient.Role{}) {
				<-release
			}
		}
		r.svc.treat = func(q request, _ int) *treatment {
			if q.Verb == native.HeartbeatVerb && q.beat.End == "" {
				return &treatment{answer: must(native.EncodeHeartbeatAnswer(native.HeartbeatAnswer{RequestID: q.beat.RequestID, Refusal: &native.HeartbeatRefusal{Code: native.HeartbeatRefusalBadRequest}}))}
			}
			return nil
		}
		r.start(t)
		after(time.Minute)
		r.svc.lose(nil)
		after(time.Second)
		r.svc.store(reviewer, "one")
		r.svc.push(reviewer)
		after(time.Minute)
		readingUnread(t, r, reviewer, 0)
		close(release)
	})
}

func TestANewReadDoesNotWaitForOneThatWasGivenUp(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, reviewer)
		r.host.answers = func(*given) *nativeclient.Answer { return nil }
		r.svc.store(reviewer, "one")
		r.start(t)
		after(20 * time.Second)
		reads := len(r.svc.sent(native.RoleCallVerbCatchup, reviewer))
		r.svc.with(func() {
			r.svc.treat = func(q request, n int) *treatment {
				return &treatment{loseRequest: q.Verb == native.RoleCallVerbCatchup && n == reads+1}
			}
		})
		r.svc.push(reviewer)
		after(time.Second)
		r.Release(reviewer)
		after(time.Second)
		asked := time.Now()
		tenureClaim(t, r, reviewer, false)
		after(30 * time.Second)
		sent := r.svc.sent(native.RoleCallVerbCatchup, reviewer)[reads:]
		if len(sent) < 2 {
			t.Fatalf("%d reads go out, want the one that is given up and a new one", len(sent))
		}
		pushWithin(t, "the new read goes", sent[1].At.Sub(asked), 0, 500*time.Millisecond)
	})
}

func TestAGapThatIsPutOffLaterBringsNoNewRead(t *testing.T) {
	t.Parallel()
	for _, open := range []bool{false, true} {
		t.Run(fmt.Sprintf("the host has the gap when the role is won again %t", open), func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t, reviewer)
				notNow := func(*given) *nativeclient.Answer { return &nativeclient.NotNow }
				r.host.answers = notNow
				r.start(t)
				after(20 * time.Second)
				r.svc.with(func() { r.svc.gaps[reviewer] = time.Now().Truncate(time.Millisecond) })
				r.svc.push(reviewer)
				after(12 * time.Second)
				if open {
					hostAnswers(r, func(*given) *nativeclient.Answer { return nil })
				}
				after(6 * time.Second)
				r.svc.lose(nil)
				after(12 * time.Second)
				if open {
					hostAnswers(r, notNow)
					r.host.answer(r.host.open(reviewer)[0], nativeclient.NotNow)
				}
				reads, given := len(r.svc.sent(native.RoleCallVerbCatchup, reviewer)), len(r.host.of(reviewer))
				after(10 * time.Minute)
				if n := len(r.svc.sent(native.RoleCallVerbCatchup, reviewer)) - reads; n != 0 {
					t.Errorf("%d reads go out in ten minutes, and nothing but the host's answers has changed", n)
				}
				if n := len(r.host.of(reviewer)) - given; n < 100 {
					t.Errorf("the gap comes %d times in ten minutes, want it every five seconds", n)
				}
			})
		})
	}
}

func TestCase_P5_APauseAndThenNoAnswer(t *testing.T) {
	t.Parallel()
	for _, breaks := range []bool{false, true} {
		t.Run(fmt.Sprintf("the connection breaks each minute %t", breaks), func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t, reviewer)
				r.svc.treat = func(q request, n int) *treatment {
					switch {
					case q.Verb != native.RoleCallVerbCatchup:
						return nil
					case n == 1:
						return &treatment{answer: unavailable(q.Verb, 10*time.Minute)}
					}
					return &treatment{loseRequest: true}
				}
				r.start(t)
				begun := time.Now()
				for range 60 {
					after(time.Minute)
					if breaks {
						pushReconnect(r)
					}
				}
				var stands []logLine
				for _, l := range logOf(t, r, reviewer) {
					if l.Msg == "the role stands still" {
						stands = append(stands, l)
					}
				}
				if len(stands) != 2 || stands[0].Level != "WARN" || stands[1].Level != "ERROR" {
					t.Fatalf("the lines are %+v, want a warning for the pause and an error for what follows", stands)
				}
				pushWithin(t, "the warning comes", stands[0].Time.Sub(begun), 2*time.Minute, 2*time.Minute+time.Second)
				pushWithin(t, "the error comes", stands[1].Time.Sub(begun), 12*time.Minute, 15*time.Minute)
				wantHeard(t, r, reviewer, nativeclient.WordHeld, nativeclient.WordStill)
			})
		})
	}
}

func TestCase_G1_AGapWaitsForThePageOfANewConnection(t *testing.T) {
	t.Parallel()
	for _, saved := range []bool{false, true} {
		t.Run(fmt.Sprintf("another holder has saved it %t", saved), func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t, reviewer)
				r.host.answers = func(*given) *nativeclient.Answer { return &nativeclient.NotNow }
				r.svc.with(func() { r.svc.gaps[reviewer] = time.Now().Add(-time.Hour) })
				r.start(t)
				after(14 * time.Second)
				r.svc.lose(errors.New("nobody answers"))
				if saved {
					r.svc.take(reviewer)
					r.svc.with(func() { delete(r.svc.gaps, reviewer) })
				}
				given, reads := len(r.host.of(reviewer)), len(r.svc.sent(native.RoleCallVerbCatchup, reviewer))
				after(20 * time.Second)
				r.svc.with(func() { r.svc.refuse = nil })
				after(time.Minute)
				all := r.host.of(reviewer)[given:]
				if saved {
					if len(all) != 0 {
						t.Errorf("the gap comes %d times more, and another holder has saved it", len(all))
					}
					return
				}
				if read := r.svc.sent(native.RoleCallVerbCatchup, reviewer)[reads]; len(all) == 0 || all[0].At.Sub(read.At) < lag {
					t.Errorf("the gap comes %+v, want it after the answer to the read of the new connection", all)
				}
			})
		})
	}
}

func TestCase_G1_TheHostPutsAGapOffWithoutAConnection(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, reviewer)
		r.host.answers = func(*given) *nativeclient.Answer { return nil }
		r.start(t)
		after(20 * time.Second)
		gap := func() time.Time {
			at := time.Now().Truncate(time.Millisecond)
			r.svc.with(func() { r.svc.gaps[reviewer] = at })
			r.svc.push(reviewer)
			after(2 * time.Second)
			return at
		}
		first, second := gap(), gap()
		r.svc.lose(errors.New("nobody answers"))
		after(time.Second)
		for _, g := range r.host.open(reviewer) {
			r.host.answer(g, nativeclient.NotNow)
		}
		hostAnswers(r, handles)
		r.svc.with(func() { r.svc.refuse = nil })
		after(time.Minute)
		var saved []time.Time
		for _, g := range r.host.of(reviewer)[2:] {
			saved = append(saved, g.Item.Gap)
		}
		if !slices.EqualFunc(saved, []time.Time{first, second}, time.Time.Equal) {
			t.Errorf("the host saves the gaps %v, want %v and %v once each", saved, first, second)
		}
	})
}

func readingLatePage(t *testing.T, r *rig, newer bool) (gaps []time.Time) {
	t.Helper()
	r.host.answers = func(g *given) *nativeclient.Answer {
		if g.Item.Copy != nil {
			return nil
		}
		return &nativeclient.Handled
	}
	r.svc.store(reviewer, "one")
	r.start(t)
	after(20 * time.Second)
	gaps = []time.Time{time.Now().Truncate(time.Millisecond)}
	if newer {
		gaps = append(gaps, gaps[0].Add(3*time.Second))
	}
	r.svc.with(func() { r.svc.gaps[reviewer] = gaps[0] })
	reads := 0
	r.svc.treat = func(q request, _ int) *treatment {
		if q.Verb != native.RoleCallVerbCatchup {
			return nil
		}
		if reads++; reads == 1 {
			return &treatment{delay: 2 * time.Second}
		}
		r.svc.gaps[reviewer] = gaps[len(gaps)-1]
		return nil
	}
	r.svc.lose(nil)
	after(time.Second)
	return gaps
}

func TestCase_G2_AGapOutlivesThePageThatNamesIt(t *testing.T) {
	t.Parallel()
	for _, newer := range []bool{false, true} {
		t.Run(fmt.Sprintf("a newer one has come since %t", newer), func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t, reviewer)
				gaps := readingLatePage(t, r, newer)
				r.host.answer(r.host.open(reviewer)[0], nativeclient.NotNow)
				after(time.Minute)
				readingWantsGaps(t, r, reviewer, gaps...)
			})
		})
	}
}

func TestCase_G2_AKeptGapWaitsForTheRead(t *testing.T) {
	t.Parallel()
	for _, late := range []bool{false, true} {
		t.Run(fmt.Sprintf("the host puts both off after the reconnect %t", late), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				const hidden = 2
				r := newRig(t, reviewer)
				r.config.Rights, r.host.answers = rights("narrow"), nil
				for i := range hidden {
					r.svc.store(reviewer, fmt.Sprintf("hidden %d", i))
					r.svc.with(func() { r.svc.mail[reviewer][i].hidden = true })
				}
				r.svc.store(reviewer, "first")
				r.start(t)
				after(time.Second)
				older := time.Now().Truncate(time.Millisecond)
				r.svc.with(func() { r.svc.gaps[reviewer] = older })
				r.svc.push(reviewer)
				after(time.Second)
				open := r.host.open(reviewer)
				if len(open) != 2 || open[0].Text != "first" || !open[1].Item.Gap.Equal(older) {
					t.Fatalf("the host has %+v, want the message and the gap", open)
				}
				newer, before, paused := older.Add(time.Second), len(r.svc.sent(native.RoleCallVerbCatchup, reviewer)), false
				r.svc.with(func() {
					r.svc.gaps[reviewer], r.svc.pageLooksAt = newer, hidden
					r.svc.treat = func(q request, _ int) *treatment {
						if q.Verb == native.RoleCallVerbCatchup && q.After == hidden && !paused {
							paused = true
							return &treatment{answer: unavailable(q.Verb, 10*time.Second)}
						}
						return nil
					}
				})
				given := 0
				putsOff := func() {
					given = len(r.host.of(reviewer))
					for _, g := range r.host.open(reviewer) {
						r.host.answer(g, nativeclient.NotNow)
					}
					r.host.mu.Lock()
					r.host.answers = handles
					r.host.mu.Unlock()
				}
				if late {
					pushReconnect(r)
					after(time.Second)
					putsOff()
				} else {
					putsOff()
					pushReconnect(r)
				}
				after(time.Minute)

				reads := r.svc.sent(native.RoleCallVerbCatchup, reviewer)[before:]
				at := slices.IndexFunc(reads, func(q request) bool { return q.After == hidden })
				again := slices.IndexFunc(reads[at+1:], func(q request) bool { return q.After == hidden })
				if at < 0 || again < 0 {
					t.Fatalf("the reads %+v went out, want a second page that is told to wait and asked for again", reads)
				}
				brought := reads[at+1+again].At.Add(2 * lag)
				var got []string
				for _, g := range r.host.of(reviewer)[given:] {
					name := g.Text
					if g.Item.Copy == nil {
						name = g.Item.Gap.Format(time.TimeOnly)
					}
					if g.At.Before(brought) {
						t.Errorf("%q comes again %s before the page that brings the first message", name, brought.Sub(g.At))
					}
					got = append(got, name)
				}
				if want := []string{"first", older.Format(time.TimeOnly), newer.Format(time.TimeOnly)}; !slices.Equal(got, want) {
					t.Errorf("the host gets %q again, want %q", got, want)
				}
			})
		})
	}
}

func TestCase_G2_AKeptGapWaitsNoLongerThanItMust(t *testing.T) {
	t.Parallel()
	for _, gone := range []bool{false, true} {
		t.Run(fmt.Sprintf("the message in front of it is gone %t", gone), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t, reviewer)
				r.host.answers = nil
				r.svc.store(reviewer, "one")
				r.start(t)
				after(time.Second)
				older := time.Now().Truncate(time.Millisecond)
				newer := older.Add(time.Second)
				r.svc.with(func() { r.svc.gaps[reviewer] = older })
				r.svc.push(reviewer)
				after(time.Second)
				open := r.host.open(reviewer)
				if len(open) != 2 || open[0].Text != "one" || !open[1].Item.Gap.Equal(older) {
					t.Fatalf("the host has %+v, want the message and the gap", open)
				}
				r.svc.storeCopy(reviewer, body("two"), "envoy.roles.v1.send.session."+otherSession+".c1", false)
				want := []string{"one"}
				r.svc.with(func() {
					r.svc.gaps[reviewer], r.svc.pageLooksAt = newer, 1
					if gone {
						r.svc.mail[reviewer], want = nil, nil
					}
					r.svc.treat = func(q request, _ int) *treatment {
						if q.Verb == native.RoleCallVerbCatchup && q.After != 0 {
							return &treatment{answer: unavailable(q.Verb, time.Minute)}
						}
						return nil
					}
				})
				for _, g := range open {
					r.host.answer(g, nativeclient.NotNow)
				}
				r.host.mu.Lock()
				r.host.answers = handles
				r.host.mu.Unlock()
				r.svc.lose(nil)
				after(15 * time.Second)

				var got []string
				for _, g := range r.host.of(reviewer)[len(open):] {
					name := g.Text
					if g.Item.Copy == nil {
						name = g.Item.Gap.Format(time.TimeOnly)
					}
					got = append(got, name)
				}
				if want = append(want, older.Format(time.TimeOnly), newer.Format(time.TimeOnly)); !slices.Equal(got, want) {
					t.Errorf("before the next page comes the host gets %q, want %q", got, want)
				}
			})
		})
	}
}

func TestCase_G2_AKeptGapHoldsUpNoReadThatStartsAnew(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		const hidden = 2
		r := newRig(t, reviewer)
		r.config.Rights, r.host.answers = rights("narrow"), nil
		for i := range hidden {
			r.svc.store(reviewer, fmt.Sprintf("hidden %d", i))
			r.svc.with(func() { r.svc.mail[reviewer][i].hidden = true })
		}
		r.svc.store(reviewer, "first")
		r.start(t)
		after(time.Second)
		r.svc.with(func() { r.svc.gaps[reviewer] = time.Now().Truncate(time.Millisecond) })
		r.svc.push(reviewer)
		after(time.Second)
		r.svc.store(reviewer, "second")
		r.svc.push(reviewer)
		after(time.Minute)
		if open := r.host.open(reviewer); len(open) != 3 || open[0].Text != "first" || open[1].Item.Copy != nil || open[2].Text != "second" {
			t.Fatalf("the host has %+v, want the first message, the gap and the second message", open)
		}
		r.svc.with(func() {
			r.svc.pageLooksAt = hidden
			r.svc.treat = func(q request, _ int) *treatment {
				if q.Verb == native.RoleCallVerbCatchup && q.After == 0 {
					return &treatment{delay: time.Second}
				}
				return nil
			}
		})
		given := len(r.host.of(reviewer))
		r.svc.push(reviewer)
		after(500 * time.Millisecond)
		for _, g := range r.host.open(reviewer) {
			r.host.answer(g, nativeclient.NotNow)
		}
		r.host.mu.Lock()
		r.host.answers = handles
		r.host.mu.Unlock()
		after(time.Minute)
		var got []string
		for _, g := range r.host.of(reviewer)[given:] {
			if g.Item.Copy == nil {
				got = append(got, "gap")
			} else {
				got = append(got, g.Text)
			}
		}
		if want := []string{"first", "gap", "second"}; !slices.Equal(got, want) {
			t.Errorf("a minute after the host put all three off it has got %q again, want %q", got, want)
		}
	})
}

func TestCase_G2_AKeptGapStandsBehindWhatTheHostHadBeforeIt(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		const hidden = 2
		r := newRig(t, reviewer)
		r.config.Rights, r.host.answers = rights("narrow"), nil
		for i := range hidden {
			r.svc.store(reviewer, fmt.Sprintf("hidden %d", i))
			r.svc.with(func() { r.svc.mail[reviewer][i].hidden = true })
		}
		r.svc.store(reviewer, "first")
		r.start(t)
		after(2 * time.Minute)
		older := time.Now().Truncate(time.Millisecond)
		newer, before := older.Add(time.Second), len(r.svc.sent(native.RoleCallVerbCatchup, reviewer))
		r.svc.with(func() { r.svc.gaps[reviewer], r.svc.pageLooksAt = older, hidden })
		r.svc.push(reviewer)
		after(time.Second)
		open := r.host.open(reviewer)
		if reads := r.svc.sent(native.RoleCallVerbCatchup, reviewer)[before:]; reads[0].After != 0 || len(open) != 2 || open[0].Text != "first" || !open[1].Item.Gap.Equal(older) {
			t.Fatalf("a read after %d leaves the host with %+v, want one from the start, and the message in front of the gap", reads[0].After, open)
		}
		paused := false
		r.svc.with(func() {
			r.svc.gaps[reviewer] = newer
			r.svc.treat = func(q request, _ int) *treatment {
				if q.Verb == native.RoleCallVerbCatchup && q.After == hidden && !paused {
					paused = true
					return &treatment{answer: unavailable(q.Verb, 10*time.Second)}
				}
				return nil
			}
		})
		given := len(r.host.of(reviewer))
		for _, g := range slices.Backward(open) {
			r.host.answer(g, nativeclient.NotNow)
		}
		r.host.mu.Lock()
		r.host.answers = handles
		r.host.mu.Unlock()
		r.svc.lose(nil)
		after(time.Minute)

		var got []string
		for _, g := range r.host.of(reviewer)[given:] {
			name := g.Text
			if g.Item.Copy == nil {
				name = g.Item.Gap.Format(time.TimeOnly)
			}
			got = append(got, name)
		}
		if want := []string{"first", older.Format(time.TimeOnly), newer.Format(time.TimeOnly)}; !slices.Equal(got, want) {
			t.Errorf("the host gets %q again, want %q", got, want)
		}
	})
}

func TestCase_G2_AReadThatWasGivenUpNamesNoGap(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, reviewer)
		gaps := readingLatePage(t, r, true)
		r.Release(reviewer)
		after(2 * time.Second)
		r.host.answer(r.host.open(reviewer)[0], nativeclient.NotNow)
		after(10 * time.Second)
		tenureClaim(t, r, reviewer, false)
		after(time.Minute)
		readingWantsGaps(t, r, reviewer, gaps[1])
	})
}

func TestCase_G2_AGapStandsBehindWhatWasReadBeforeIt(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, reviewer)
		r.host.answers = nil
		r.svc.store(reviewer, "one")
		r.start(t)
		after(20 * time.Second)
		old := r.host.open(reviewer)[0]
		r.svc.lose(nil)
		after(10 * time.Second)
		one := time.Now().Truncate(time.Millisecond)
		two := one.Add(3 * time.Second)
		r.svc.with(func() { r.svc.gaps[reviewer] = one })
		late := 0
		r.svc.treat = func(q request, _ int) *treatment {
			switch {
			case q.Verb != native.RoleCallVerbCatchup:
			case q.After != 0:
				late++
				return &treatment{delay: time.Second}
			default:
				r.svc.gaps[reviewer] = two
			}
			return nil
		}
		r.svc.push(reviewer)
		after(200 * time.Millisecond)
		r.host.answer(old, nativeclient.NotNow)
		hostAnswers(r, func(g *given) *nativeclient.Answer {
			if g.Item.Copy == nil {
				return &nativeclient.NotNow
			}
			return &nativeclient.Handled
		})
		after(20 * time.Second)
		got := r.host.of(reviewer)[1:]
		if late != 1 || len(got) < 2 || got[0].Text != "one" || !got[1].Item.Gap.Equal(one) {
			t.Errorf("after %d reads behind the first message the host gets %+v, want that message again and then the gap that the later page named", late, got)
		}
	})
}

func TestCase_G2_AGapOutlivesTheHold(t *testing.T) {
	t.Parallel()
	for name, run := range map[string]struct {
		full, open, never, newer bool
		answer                   *nativeclient.Answer
		more                     int
	}{
		"it was put off": {more: 1},
		"it was put off, and a newer one has come since":                                  {newer: true, more: 2},
		"it was refused for good, and a newer one has come since":                         {never: true, newer: true, more: 2},
		"it waits behind sixteen messages, and a newer one has come since":                {full: true, open: true, newer: true, more: 2},
		"the host has it, and saves it after the loss":                                    {open: true, answer: &nativeclient.Handled},
		"the host has it, and puts it off after the loss, and a newer one has come since": {open: true, answer: &nativeclient.NotNow, newer: true, more: 2},
	} {
		for how, loses := range map[string]func(*rig){
			"another session takes the role": func(r *rig) {
				r.svc.take(reviewer)
				pushRaw(r, reviewer.Name, r.svc.leaseOf(reviewer).epoch-1)
			},
			"the host gives the role up": func(r *rig) { r.Release(reviewer) },
		} {
			t.Run(name+", "+how, func(t *testing.T) {
				t.Parallel()
				synctest.Test(t, func(t *testing.T) {
					r := newRig(t, reviewer)
					r.start(t)
					after(20 * time.Second)
					gap := func() time.Time {
						at := time.Now().Truncate(time.Millisecond)
						r.svc.with(func() { r.svc.gaps[reviewer] = at })
						return at
					}
					hostAnswers(r, func(*given) *nativeclient.Answer {
						answer := nativeclient.NotNow
						switch {
						case run.open:
							return nil
						case run.never:
							answer = nativeclient.Never
						}
						return &answer
					})
					for i := range 16 {
						if run.full {
							r.svc.store(reviewer, fmt.Sprint(i))
						}
					}
					after(time.Second)
					want := []time.Time{gap()}
					r.svc.push(reviewer)
					after(2 * time.Second)
					before := len(r.host.of(reviewer))
					loses(r)
					after(time.Minute)
					for _, g := range r.host.open(reviewer) {
						if g.Item.Copy != nil {
							r.host.answer(g, nativeclient.Handled)
						} else {
							r.host.answer(g, *run.answer)
						}
					}
					after(time.Minute)
					if n := len(r.host.of(reviewer)); n != before {
						t.Fatalf("the host gets %d items more of a role that it does not hold", n-before)
					}
					if run.newer {
						want = append(want, gap())
					}
					hostAnswers(r, handles)
					receiptFree(r, reviewer)
					tenureClaim(t, r, reviewer, false)
					after(5 * time.Minute)
					var saved []time.Time
					for _, g := range r.host.of(reviewer)[before:] {
						if g.Item.Copy == nil {
							saved = append(saved, g.Item.Gap)
						}
					}
					if want = want[len(want)-run.more:]; !slices.EqualFunc(saved, want, time.Time.Equal) {
						t.Errorf("under the next hold the host saves the gaps %v, want %v once each", saved, want)
					}
				})
			})
		}
	}
}

func TestCase_G2_AGapOutlivesAHoldThatNeverComesBack(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, reviewer)
		r.host.answers = func(*given) *nativeclient.Answer { return &nativeclient.NotNow }
		r.start(t)
		after(20 * time.Second)
		r.svc.with(func() { r.svc.gaps[reviewer] = time.Now().Truncate(time.Millisecond) })
		r.svc.push(reviewer)
		after(2 * time.Second)
		r.svc.take(reviewer)
		after(5 * time.Minute)
		wantHeard(t, r, reviewer, nativeclient.WordHeld, nativeclient.WordLost)
		if said := r.logs.String(); strings.Contains(said, "the role stands still") {
			t.Errorf("a role that is lost stands still for its gap:\n%s", said)
		}
		begun := time.Now()
		r.End(t.Context())
		pushWithin(t, "the end takes", time.Since(begun), 0, time.Second)
	})
}

func TestCase_G1_AGapThatTheHostHasNotHeardOutlivesTheRead(t *testing.T) {
	t.Parallel()
	for name, ends := range map[string]func(t *testing.T, r *rig){
		"the connection breaks": func(_ *testing.T, r *rig) { r.svc.lose(nil) },
		"the rights change":     func(_ *testing.T, r *rig) { r.SetRights(rights("other")) },
		"the role is lost and claimed again": func(t *testing.T, r *rig) {
			r.svc.take(reviewer)
			pushRaw(r, reviewer.Name, r.svc.nth(native.RoleCallVerbCatchup, reviewer, 1).Epoch)
			after(5 * time.Second)
			wantHeard(t, r, reviewer, nativeclient.WordHeld, nativeclient.WordLost)
			tenureClaim(t, r, reviewer, true)
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t, reviewer)
				r.host.answers = nil
				for _, text := range readingTexts(1, 16) {
					r.svc.store(reviewer, text)
				}
				r.start(t)
				after(2 * time.Second)
				gap := time.Now()
				r.svc.with(func() { r.svc.gaps[reviewer] = gap })
				r.svc.push(reviewer)
				after(2 * time.Second)
				wantTexts(t, r, reviewer, readingTexts(1, 16)...)
				ends(t, r)
				after(5 * time.Second)
				readingWantsGaps(t, r, reviewer)

				hostAnswers(r, handles)
				for _, g := range r.host.open(reviewer) {
					r.host.answer(g, nativeclient.Handled)
				}
				after(5 * time.Minute)
				readingWantsGaps(t, r, reviewer, gap)
				readingUnread(t, r, reviewer, 0)
			})
		})
	}
}

func TestCase_G1_TheGapOutlivesALossOfTheRole(t *testing.T) {
	t.Parallel()
	for name, first := range map[string]*nativeclient.Answer{"not now": &nativeclient.NotNow, "never": &nativeclient.Never} {
		for how, ends := range map[string]func(*rig){
			"another session takes the role": func(r *rig) {
				r.svc.take(reviewer)
				r.svc.push(reviewer)
			},
			"the host releases it": func(r *rig) { r.Release(reviewer) },
		} {
			t.Run(name+", "+how, func(t *testing.T) {
				t.Parallel()
				synctest.Test(t, func(t *testing.T) {
					r := newRig(t, reviewer)
					answer := first
					r.host.answers = func(*given) *nativeclient.Answer { return answer }
					gap := time.Now().Add(-time.Hour)
					r.svc.with(func() { r.svc.gaps[reviewer] = gap })
					r.start(t)
					after(3 * time.Second)
					ends(r)
					after(3 * time.Minute)
					answer = &nativeclient.Handled
					before := len(r.host.of(reviewer))
					tenureClaim(t, r, reviewer, true)
					after(3 * time.Minute)
					if again := r.host.of(reviewer)[before:]; len(again) != 1 || !again[0].Item.Gap.Equal(gap) {
						t.Errorf("in the new hold the host gets %+v, want the gap once that it has not saved", again)
					}
				})
			})
		}
	}
}

func TestCase_R10_ARefusalWithoutAnAnswer(t *testing.T) {
	t.Parallel()
	for name, run := range map[string]struct {
		times     int
		comesBack func(r *rig)
	}{
		"on a new connection": {2, func(r *rig) { r.svc.lose(nil) }},
		"in a new hold": {4, func(r *rig) {
			r.svc.take(reviewer)
			pushRaw(r, reviewer.Name, r.svc.leaseOf(reviewer).epoch-1)
			after(time.Second)
			r.svc.with(func() { r.svc.leases[reviewer].free = true })
			_ = r.Claim(reviewer, false)
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t, reviewer)
				silent := true
				r.svc.treat = func(q request, _ int) *treatment {
					return &treatment{loseRequest: silent && q.Verb == native.RoleCallVerbRefuse}
				}
				r.svc.storeCopy(reviewer, `{"format":1,"event_id":`, readingOrigin, true)
				r.svc.storeCopy(reviewer, `{"format":1,"event_id":"e"}`, readingOrigin, true)
				r.start(t)
				after(time.Second)
				run.comesBack(r)
				after(time.Second)
				r.svc.with(func() { silent = false })
				after(time.Minute)
				readingUnread(t, r, reviewer, 0)
				if n := len(readingUnreadable(r)); n != run.times {
					t.Errorf("the host gets %d times one of two messages that cannot be read, want %d", n, run.times)
				}
			})
		})
	}
}

func TestCase_G2_EachOwedGapComesUntilItIsSaved(t *testing.T) {
	t.Parallel()
	const taken, released, leasesLost = "another session holds the role in between", "the host gives the role up", "the leases are lost"
	for _, how := range []string{taken, released, leasesLost} {
		t.Run(how, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t, reviewer)
				r.host.answers = func(*given) *nativeclient.Answer { return &nativeclient.NotNow }
				older := time.Now().Truncate(time.Millisecond)
				r.svc.gaps[reviewer] = older
				r.start(t)
				after(time.Second)
				switch how {
				case taken:
					epoch := r.svc.leaseOf(reviewer).epoch
					r.svc.take(reviewer)
					pushRaw(r, reviewer.Name, epoch)
				case released:
					r.Release(reviewer)
				case leasesLost:
					r.svc.with(func() { delete(r.svc.leases, reviewer) })
					r.svc.lose(nil)
				}
				after(time.Minute)
				before := len(r.host.of(reviewer))
				newer := time.Now().Truncate(time.Millisecond)
				r.svc.with(func() { r.svc.gaps[reviewer] = newer })
				seen := map[time.Time]int{}
				hostAnswers(r, func(g *given) *nativeclient.Answer {
					seen[g.Item.Gap]++
					if seen[g.Item.Gap] == 1 {
						return &nativeclient.NotNow
					}
					return &nativeclient.Handled
				})
				receiptFree(r, reviewer)
				tenureClaim(t, r, reviewer, false)
				after(time.Minute)
				given := r.host.of(reviewer)[before:]
				var gaps []time.Time
				for _, g := range given {
					gaps = append(gaps, g.Item.Gap)
				}
				if want := []time.Time{older, older, newer, newer}; !slices.EqualFunc(gaps, want, time.Time.Equal) {
					t.Fatalf("the new hold gives the gaps %v, want %v", gaps, want)
				}
				for _, i := range []int{1, 3} {
					if pause := given[i].At.Sub(given[i-1].At); pause < 5*time.Second {
						t.Errorf("gap %s comes again after %s, want at least five seconds", gaps[i], pause)
					}
				}
			})
		})
	}
}

func TestAClaimWithTheSameEpochKeepsWhatTheHostPutOff(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, reviewer)
		r.svc.store(reviewer, "one")
		r.host.answers = func(*given) *nativeclient.Answer { return &nativeclient.NotNow }
		r.start(t)
		after(time.Second)
		first := r.host.nth(reviewer, 1)
		epoch := r.svc.leaseOf(reviewer).epoch
		tenureClaim(t, r, reviewer, false)
		after(time.Second)
		wantHeld(t, r, reviewer, epoch)
		tenureCount(t, r, native.RoleCallVerbCatchup, reviewer, 1)
		wantTexts(t, r, reviewer, "one")
		hostAnswers(r, handles)
		after(5 * time.Second)
		second := r.host.nth(reviewer, 2)
		pushWithin(t, "the put-off message keeps its pause", second.At.Sub(first.At), 5*time.Second, 5*time.Second+time.Millisecond)
		if second.Item.PutOffs != 1 {
			t.Errorf("the second call carries %d put-offs, want one", second.Item.PutOffs)
		}
		tenureCount(t, r, native.RoleCallVerbCatchup, reviewer, 1)
		readingUnread(t, r, reviewer, 0)
	})
}

func TestAClaimWithTheSameEpochKeepsTheRestOfThePages(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, reviewer)
		r.svc.pageLooksAt = 1
		r.svc.treat = func(q request, n int) *treatment {
			if q.Verb == native.RoleCallVerbCatchup && n == 2 {
				return &treatment{delay: 2 * time.Second}
			}
			return nil
		}
		for _, text := range []string{"one", "two", "three"} {
			r.svc.store(reviewer, text)
		}
		r.start(t)
		after(time.Second)
		tenureCount(t, r, native.RoleCallVerbCatchup, reviewer, 2)
		tenureClaim(t, r, reviewer, false)
		after(4 * time.Second)
		tenureCount(t, r, native.RoleCallVerbClaim, reviewer, 2)
		var from []uint64
		for _, q := range r.svc.sent(native.RoleCallVerbCatchup, reviewer) {
			from = append(from, q.After)
		}
		if !slices.Equal(from, []uint64{0, 1, 2}) {
			t.Errorf("the pages are read after the copies %d, want each once: 0, 1 and 2", from)
		}
		wantTexts(t, r, reviewer, "one", "two", "three")
		readingUnread(t, r, reviewer, 0)
	})
}

func bodyWithPayload(text, payload string) string {
	var fields map[string]any
	if err := json.Unmarshal([]byte(body(text)), &fields); err != nil {
		panic(err)
	}
	fields["payload"] = payload
	return string(must(json.Marshal(fields)))
}

func TestCase_R21(t *testing.T) {
	t.Parallel()
	const origin = "envoy.roles.v1.send.session." + otherSession + ".c1"
	for _, run := range []struct {
		payload string
		goes    bool
	}{
		{"", true}, {"{}", true}, {"not json", true}, {`{"delivery":{"mode":"steer"}}`, true},
		{`{"delivery":{"mode":"btw"}}`, false}, {`{"delivery":{"mode":5}}`, false}, {`{"delivery":"steer"}`, false},
		{`{"delivery":{"mode":"steer","Mode":"btw"}}`, false},
	} {
		t.Run(run.payload, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t, reviewer)
				presence := r.config.Presence
				r.config.Presence = func() native.Presence {
					p := presence()
					p.Capabilities = []string{"steer"}
					return p
				}
				r.start(t)
				after(time.Second)
				r.svc.storeCopy(reviewer, bodyWithPayload("one", run.payload), origin, false)
				r.svc.store(reviewer, "two")
				after(time.Second)
				want, refusals := []string{"one", "two"}, 0
				if !run.goes {
					want, refusals = want[1:], 1
				}
				wantTexts(t, r, reviewer, want...)
				sent := r.svc.sent(native.RoleCallVerbRefuse, reviewer)
				if len(sent) != refusals || refusals == 1 && sent[0].refuse.Reason.Kind != "host_refused" {
					t.Errorf("the refusals are %+v, want %d as host_refused", sent, refusals)
				}
				if n := r.svc.unread(reviewer); n != 0 {
					t.Errorf("%d messages are unread", n)
				}
			})
		})
	}
}

func TestCase_R21_TheHostTakesTheModeNoMore(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, reviewer)
		var takesNoBTW atomic.Bool
		presence := r.config.Presence
		r.config.Presence = func() native.Presence {
			p := presence()
			if p.Capabilities = []string{"steer", "btw"}; takesNoBTW.Load() {
				p.Capabilities = p.Capabilities[:1]
			}
			return p
		}
		r.host.answers = func(g *given) *nativeclient.Answer {
			if g.Text == "one" {
				return &nativeclient.NotNow
			}
			return &nativeclient.Handled
		}
		r.start(t)
		after(time.Second)
		r.svc.storeCopy(reviewer, bodyWithPayload("one", `{"delivery":{"mode":"btw"}}`), "envoy.roles.v1.send.session."+otherSession+".c1", false)
		r.svc.store(reviewer, "two")
		after(80 * time.Second)
		takesNoBTW.Store(true)
		before := len(r.host.of(reviewer))
		if before < 5 || len(r.svc.sent(native.RoleCallVerbRefuse, reviewer)) != 0 {
			t.Fatalf("while the session shows the mode the host gets %d calls, want each try of the first message", before)
		}
		beat := r.svc.await(native.HeartbeatVerb, nativeclient.Role{}, 2, time.Millisecond)
		after(10 * time.Second)
		refused := r.svc.sent(native.RoleCallVerbRefuse, reviewer)
		if len(refused) != 1 || refused[0].At.Before(beat.At) || refused[0].refuse.Reason.Kind != "host_refused" {
			t.Fatalf("once the session no longer shows the mode the refusals are %+v, want one as host_refused", refused)
		}
		for _, g := range r.host.of(reviewer) {
			if g.Text == "one" && g.At.After(beat.At) {
				t.Errorf("the host gets the message %s after the session has stopped to show its mode", g.At.Sub(beat.At))
			}
		}
		if n := r.svc.unread(reviewer); n != 0 {
			t.Errorf("%d messages are unread, want the next one to go on", n)
		}
	})
}

func TestCase_R21_AMessageThatMayHaveBeenHandled(t *testing.T) {
	t.Parallel()
	for name, run := range map[string]struct {
		answer            nativeclient.Answer
		receipts, refuses int
	}{
		"the host has its record": {nativeclient.Handled, 1, 0},
		"it has none":             {nativeclient.Never, 0, 1},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t, reviewer)
				isFirst, presence := true, r.config.Presence
				r.config.Presence = func() native.Presence {
					p := presence()
					if isFirst {
						p.Capabilities = []string{"steer"}
					}
					return p
				}
				r.svc.treat = func(q request, _ int) *treatment {
					return &treatment{loseRequest: isFirst && q.Verb == native.RoleCallVerbReceipt}
				}
				r.start(t)
				after(time.Second)
				r.svc.storeCopy(reviewer, bodyWithPayload("one", `{"delivery":{"mode":"steer"}}`), "envoy.roles.v1.send.session."+otherSession+".c1", true)
				after(time.Second)
				wantTexts(t, r, reviewer, "one")
				r.Close()

				r.svc.with(func() { isFirst = false; delete(r.svc.leases, reviewer) })
				hostAnswers(r, func(*given) *nativeclient.Answer { return &run.answer })
				before := len(r.svc.sent(native.RoleCallVerbReceipt, reviewer))
				r.start(t)
				after(time.Second)
				wantTexts(t, r, reviewer, "one", "one")
				if again := r.host.nth(reviewer, 2).Item.Copy; !again.Repeat {
					t.Error("the message comes again without its mark")
				}
				receipts, refuses := len(r.svc.sent(native.RoleCallVerbReceipt, reviewer))-before, len(r.svc.sent(native.RoleCallVerbRefuse, reviewer))
				if receipts != run.receipts || refuses != run.refuses {
					t.Errorf("%d receipts and %d refusals go out, want %d and %d", receipts, refuses, run.receipts, run.refuses)
				}
			})
		})
	}
}
