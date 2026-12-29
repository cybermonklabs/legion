package rolescenarios

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
)

func TestOneOfAHundredClaimsWins(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	const claimants = 100
	answers, start := make(chan native.RoleClaimAnswer), make(chan struct{})
	for i := range claimants {
		a := r.agent(fmt.Sprintf("ses_%d", i))
		a.beat()
		go func() {
			<-start
			answers <- a.claim(native.RoleClaimModeSoft)
		}()
	}
	close(start)
	held := 0
	for range claimants {
		if got := testwait.Receive(t, "the answer of a claim", answers); got.Result == native.RoleClaimResultHeld {
			held++
		}
	}
	if held != 1 {
		t.Errorf("%d of %d claims hold the role", held, claimants)
	}
}

func TestClaimOutcomesOfToday(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	a, b, stranger := r.agent("ses_a"), r.agent("ses_b"), r.agentOf(somebodyElse, "ses_c", "CORE")
	a.holds()
	b.beat()
	first := a.epoch

	if got := a.claim(native.RoleClaimModeSoft); got.Result != native.RoleClaimResultHeld || got.HolderEpoch != first {
		t.Errorf("the holder claims again and hears %+v, want its epoch %d", got, first)
	}
	if got := b.claim(native.RoleClaimModeSoft); got.Reason != native.RoleClaimRefusalHeldByOther || got.Holder == nil || got.Holder.Session != "ses_a" || got.Holder.HolderState != native.HolderLive {
		t.Errorf("a soft claim against a live holder hears %+v", got)
	}
	again := r.agent("ses_a")
	again.process = "p2"
	again.beat()
	if got := again.claim(native.RoleClaimModeSoft); got.Reason != native.RoleClaimRefusalHeldByOther || got.Holder == nil || got.Holder.ClientInstanceID != "p1" {
		t.Errorf("a second process of a live session hears %+v", got)
	}
	r.privateProjects("ACME", "CORE")
	if got := stranger.claim(native.RoleClaimModeHard); got.Reason != native.RoleClaimRefusalNotAllowed || got.Holder != nil {
		t.Errorf("a session outside the project hears %+v", got)
	}
	wrong := first - 1
	if got := b.claim(native.RoleClaimModeHard, func(ask *native.RoleClaimRequest) { ask.IfEpoch = &wrong }); got.Reason != native.RoleClaimRefusalHeldByOther {
		t.Errorf("a hard claim with another epoch than the holder's hears %+v", got)
	}
	if got := b.claim(native.RoleClaimModeHard, func(ask *native.RoleClaimRequest) { ask.IfEpoch = &first }); got.Result != native.RoleClaimResultHeld || got.HolderEpoch <= first {
		t.Errorf("a hard claim hears %+v, want an epoch above %d", got, first)
	}
	if got := b.release(native.RoleReleaseModeRelease); got != native.RoleEndResultDone {
		t.Errorf("a release hears %s", got)
	}
	released := b.epoch
	if got := a.claim(native.RoleClaimModeSoft); got.Result != native.RoleClaimResultHeld || got.HolderEpoch <= released {
		t.Errorf("a claim after a release hears %+v, want an epoch above %d", got, released)
	}

	silent := a.epoch
	r.clock.Pass(300 * time.Second)
	b.beat()
	if got := b.claim(native.RoleClaimModeSoft); got.Result != native.RoleClaimResultHeld || got.HolderEpoch <= silent {
		t.Errorf("a soft claim after the holder was silent for more than 300 seconds hears %+v", got)
	}
	a.beat()
	if got := a.asks(); got.Holder == nil || got.Holder.Session != "ses_b" || got.HolderEpoch != b.epoch {
		t.Errorf("the replaced holder asks who holds the role and hears %+v", got)
	}

	early := *b
	if got := b.release(native.RoleReleaseModeHandBack); got != native.RoleEndResultDone {
		t.Errorf("a hand-back hears %s", got)
	}
	r.clock.Pass(200 * time.Second)
	a.beat()
	b.beat()
	if got := a.claim(native.RoleClaimModeSoft); got.Reason != native.RoleClaimRefusalHeldByOther || got.Holder == nil || !got.Holder.HandedBack {
		t.Errorf("a soft claim 200 seconds after a hand-back hears %+v", got)
	}
	if got := b.claim(native.RoleClaimModeSoft); got.Result != native.RoleClaimResultHeld || got.HolderEpoch <= early.epoch {
		t.Errorf("a claim back hears %+v, want an epoch above %d", got, early.epoch)
	}
	if got := early.release(native.RoleReleaseModeHandBack); got != native.RoleEndResultSuperseded {
		t.Errorf("the hand-back from before, which comes late, hears %s", got)
	}
	r.clock.Pass(200 * time.Second)
	a.beat()
	b.beat()
	if got := a.claim(native.RoleClaimModeSoft); got.Reason != native.RoleClaimRefusalHeldByOther {
		t.Errorf("after a late hand-back a soft claim hears %+v", got)
	}
	if got := b.release(native.RoleReleaseModeHandBack); got != native.RoleEndResultDone {
		t.Errorf("a second hand-back hears %s", got)
	}
	r.clock.Pass(301 * time.Second)
	a.beat()
	b.beat()
	if got := r.send(r.daemon, reviewer, "one", "one"); got.Reason != rolelease.SendUnclaimed {
		t.Errorf("a daemon's send 301 seconds after a hand-back hears %+v", got)
	}
	if got := a.claim(native.RoleClaimModeSoft); got.Result != native.RoleClaimResultHeld || got.HolderEpoch <= b.epoch {
		t.Errorf("a soft claim 301 seconds after a hand-back, while that agent runs, hears %+v", got)
	}
}

// The process that holds a role crashes, and its session runs on in a new one that has lost the role's
// project. What counts is the process that claimed: the role is free one live window after its last sign.
func TestTheNextProcessOfASessionKeepsNoRoleAlive(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	a, b := r.agent("ses_a").holds(), r.agent("ses_b")
	r.privateProjects("ACME", "CORE")
	next := r.agent("ses_a", "CORE")
	next.process = "p2"
	claims := func(passed time.Duration) native.RoleClaimAnswer {
		r.clock.Pass(passed)
		next.beat()
		if got := next.claim(native.RoleClaimModeSoft); got.Reason != native.RoleClaimRefusalNotAllowed || got.Holder != nil {
			t.Errorf("the next process claims and hears %+v", got)
		}
		b.beat()
		return b.claim(native.RoleClaimModeSoft)
	}
	for _, passed := range []time.Duration{0, 290 * time.Second} {
		if got := claims(passed); got.Reason != native.RoleClaimRefusalHeldByOther || got.Holder == nil || got.Holder.ClientInstanceID != "p1" {
			t.Errorf("another session claims within the live window and hears %+v", got)
		}
	}
	if got := claims(11 * time.Second); got.Result != native.RoleClaimResultHeld || got.HolderEpoch <= a.epoch {
		t.Errorf("another session claims 301 seconds after the crash and hears %+v, want an epoch above %d", got, a.epoch)
	}
}

// A holder is paused with a read, a receipt and a refusal ready to go. Meanwhile another session takes
// the role.
func TestAFormerHolderIsRefused(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	a, b, sender := r.agent("ses_a").holds(), r.agent("ses_b"), r.agent("ses_sender").by
	for _, id := range []string{"one", "two"} {
		r.sent(sender, id)
	}
	copies := a.reads()
	if len(copies) != 2 {
		t.Fatalf("the holder reads %d copies, want 2", len(copies))
	}
	b.beat()
	if got := b.claim(native.RoleClaimModeHard); got.Result != native.RoleClaimResultHeld {
		t.Fatalf("a hard claim hears %+v", got)
	}
	if got := a.page(0); got.Result != native.RoleCatchupResultSuperseded || got.Copies != nil {
		t.Errorf("the former holder reads and hears %+v", got)
	}
	for what, got := range map[string]string{
		"receipt": a.receipt(copies[0]), "refusal": a.refuses(copies[1]),
		"release": a.release(native.RoleReleaseModeRelease), "hand-back": a.release(native.RoleReleaseModeHandBack),
	} {
		if got != native.RoleEndResultSuperseded {
			t.Errorf("the former holder's %s hears %s", what, got)
		}
	}
	if notices := r.noticesFor("ses_sender", "two"); len(notices) != 0 {
		t.Errorf("the refusal of a former holder told the sender %q", notices)
	}
	for i, c := range b.reads() {
		if c.Copy != copies[i].Copy || c.FirstAt != copies[i].FirstAt || !c.Repeat {
			t.Errorf("the new holder gets %+v, want %+v as a possible repeat", c, copies[i])
		}
	}
	if got := b.handles(); !slices.Equal(got, []string{"one", "two"}) {
		t.Errorf("the new holder handles %q", got)
	}
}

// While its group is with the listener, the service grants no role, stores no message, says of no holder,
// gives out and ends no mail, and hands the send over. Without the small group's record it serves neither
// group.
func TestAGroupOfTheListenerIsLeftAlone(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	other := rolelease.Role{Project: "ACME", Name: "planner"}
	r.serve(groupOf(listener, reviewer.Key()), groupOf(service))
	r.clock.Pass(11 * time.Second)
	a := r.agent("ses_a")
	a.beat()

	if got := a.triesToClaim(native.RoleClaimModeSoft); got.Result != native.RoleClaimResultUnavailable || got.RetryAfterMs == 0 {
		t.Errorf("a claim of the listener's role hears %+v", got)
	}
	if got := a.triesToAsk(); got.Result != native.LeaseResultUnavailable {
		t.Errorf("the question who holds it hears %+v", got)
	}
	if got := r.chainOf(a.by.identity); len(got) > 0 {
		t.Errorf("the chain of a session that took nobody's place names %q", got)
	}
	a.epoch = 1
	if got := a.triesToRead(0); got.Result != native.RoleCatchupResultUnavailable {
		t.Errorf("a page of its mail hears %+v", got)
	}
	given := native.RoleMailCopy{Copy: strings.Repeat("0", 64), Seq: 1}
	for what, got := range map[string]native.RoleEndAnswer{
		"receipt": a.triesToConfirm(given), "refusal": a.triesToRefuse(given), "release": a.triesToRelease(native.RoleReleaseModeRelease),
	} {
		if got.Result != native.RoleEndResultUnavailable {
			t.Errorf("the %s of its holder hears %+v", what, got)
		}
	}
	unclaimed, err := native.EncodeRolePassAnswer(native.RolePassAnswer{Status: http.StatusNotFound, Body: []byte(`{"error":"nobody holds it","reason":"unclaimed"}`)})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.admin.QueueSubscribe(native.RolePassSubject, native.RolePassQueue, func(m *nats.Msg) { _ = m.Respond(unclaimed) }); err != nil {
		t.Fatal(err)
	}
	if err := r.admin.FlushWithContext(testwait.Context(t)); err != nil {
		t.Fatal(err)
	}
	if got := r.send(a.by, reviewer, "one", "one"); got.Outcome != rolelease.SendRefused || got.Reason != rolelease.SendUnclaimed {
		t.Errorf("a send to it hears %+v, want the listener's answer", got)
	}
	r.pass()
	if n := r.inMailbox(); n != 0 {
		t.Errorf("%d copies of the listener's role are stored", n)
	}

	planner := r.agent("ses_b")
	planner.role = other
	if planner.holds(); planner.epoch == 0 {
		t.Error("the role of the other group is not served")
	}
	r.dropSmallGroup(bus.RoleGroupsBucket)
	r.clock.Pass(11 * time.Second)
	if got := planner.triesToClaim(native.RoleClaimModeSoft); got.Result != native.RoleClaimResultHeld {
		t.Errorf("with the small group's record in one of the two stores a claim of the rest hears %+v", got)
	}
	r.dropSmallGroup(bus.RoleGroupsCopyBucket)
	r.clock.Pass(11 * time.Second)
	if got := planner.triesToClaim(native.RoleClaimModeSoft); got.Result != native.RoleClaimResultUnavailable {
		t.Errorf("without the small group's record a claim of the rest hears %+v", got)
	}
}
