package rolescenarios

import (
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/roleservice"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
)

func TestOneOfAHundredClaimsWins(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	const claimants = 100
	answers := make(chan native.RoleClaimAnswer)
	for i := range claimants {
		a := r.agent(fmt.Sprintf("ses_%d", i))
		a.beat()
		go func() { answers <- a.claim(native.RoleClaimModeSoft) }()
	}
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
	a, b, stranger := r.agent("ses_a"), r.agent("ses_b"), r.agent("ses_c", "CORE")
	stranger.by.Principal = "person-2"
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

// While its group is with the listener, the service grants no role, stores no message, and leaves the
// send and the question who holds the role to the program. Without the small group's record it serves
// neither group.
func TestAGroupOfTheListenerIsLeftAlone(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	other := rolelease.Role{Project: "ACME", Name: "planner"}
	r.serve(groupOf(listener, reviewer.Key()), groupOf(service))
	r.clock.Pass(11 * time.Second)
	ctx, engine, a := testwait.Context(t), r.engine(), r.agent("ses_a")
	a.beat()

	claim := native.RoleClaimRequest{Role: reviewer.Name, Project: reviewer.Project, ClientInstanceID: a.process, Mode: native.RoleClaimModeSoft}
	if got := engine.Claim(ctx, a.by, claim); got.Result != native.RoleClaimResultUnavailable || got.RetryAfterMs == 0 {
		t.Errorf("a claim of the listener's role hears %+v", got)
	}
	read := native.RoleLeaseReadRequest{Role: reviewer.Name, Project: reviewer.Project}
	if got, err := engine.ReadHolder(ctx, a.by, read); err != roleservice.ErrListenerServes {
		t.Errorf("the question who holds it hears %+v (%v)", got, err)
	}
	ask := roleservice.SendRequest{Role: reviewer.Name, Project: reviewer.Project, ID: "one", Origin: "envoy.roles.v1.send.session.ses_a", Mode: rolelease.ModeOrdinary, Envelope: []byte(`{"topic":"notifications.role.ACME.reviewer","payload":"one"}`)}
	if got, err := engine.Send(ctx, a.by, ask); err != roleservice.ErrListenerServes {
		t.Errorf("a send to it hears %+v (%v)", got, err)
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
	r.dropSmallGroup()
	r.clock.Pass(11 * time.Second)
	claim.Role = other.Name
	if got := r.engine().Claim(ctx, planner.by, claim); got.Result != native.RoleClaimResultUnavailable {
		t.Errorf("without the small group's record a claim of the rest hears %+v", got)
	}
}
