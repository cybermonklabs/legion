package roleservice_test

import (
	"fmt"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/modelreplay"
	"github.com/sjawhar/envoy/rolelease"
)

var compared = []string{
	"claim: granted", "claim: held", "claim: held_by_other", "claim: the epoch",
	"may act: yes", "may act: superseded", "may act: claim_again",
	"release: done", "release: superseded", "release: claim_again", "release: frees the role",
	"hand-back: done", "hand-back: writes the lease",
	"send: delivered", "send: stored", "send: refused", "send: ended", "send: stores the copy", "send: records the outcome",
	"send: again after delivered", "send: again after a refusal whose message lies there",
	"push: to the holder", "push: none",
	"end: expired", "end: recipient_refused",
}

// TestTheRulesFollowTheModel asks the rule that each step of a trace stands for, with the state before
// the step as the facts, and compares its decision with what the model did.
func TestTheRulesFollowTheModel(t *testing.T) {
	opts := modelreplay.RunOptions{
		Main: "tests/models/role-service/role_service_checks.qnt", Module: "role_service_replay",
		Seed: "0x8535", Traces: 1000, Samples: 1000, Steps: 15,
	}
	r := replay{t: t, counts: map[string]int{}, wrong: map[string]bool{}}
	for _, trace := range modelreplay.Quint(t).Run(t, opts) {
		was := decode(t, trace.States[0])
		for _, state := range trace.States[1:] {
			is := decode(t, state)
			r.where = fmt.Sprintf("%s, state %d (%s)", trace.Name, state.Index, is.Action)
			r.compare(was, is)
			was = is
		}
	}
	for _, what := range compared {
		if r.counts[what] == 0 {
			t.Errorf("no trace compares %q", what)
		}
	}
	t.Logf("compared: %v", r.counts)
}

type replay struct {
	t      *testing.T
	where  string
	counts map[string]int
	wrong  map[string]bool
}

func (r *replay) same(what string, model, rules any) {
	r.counts[what]++
	if model != rules && !r.wrong[what] {
		r.wrong[what] = true
		r.t.Errorf("%s: %s: the model says %v, and the rules say %v", r.where, what, model, rules)
	}
}

func (r *replay) compare(was, is step) {
	f := was.Now.facts(is.Picks.Silent, is.Picks.Over)
	r.ask(f, was, is)
}

func (r *replay) ask(f rolelease.Facts, was, is step) {
	switch is.Action {
	case "claim":
		r.claim(f, was, is)
	case "holderCall", "settle", "handBack", "release", "receipt", "refusal":
		r.holderCall(f, was, is)
	case "send":
		r.send(f, was, is)
	case "nextWrite":
		if is.Picks.A.Todo[0] == recordEnded {
			r.end(was, is)
		}
	}
}

func (r *replay) claim(f rolelease.Facts, was, is step) {
	s := is.Picks.S
	mode := native.RoleClaimModeSoft
	if is.Picks.Hard {
		mode = native.RoleClaimModeHard
	}
	d := rolelease.Claim(rolelease.ClaimInput{Facts: f, By: caller(s), Public: private, Ask: native.RoleClaimRequest{
		Role: architect.Name, Project: architect.Project, ClientInstanceID: s, Mode: mode,
	}})
	answer := d.Answer.Result
	switch {
	case d.Next != nil:
		answer = "granted"
	case answer == native.RoleClaimResultRefused:
		answer = d.Answer.Reason
	}
	r.same("claim: "+is.Said, is.Said, answer)
	switch is.Said {
	case "granted":
		r.same("claim: the epoch", micros(is.begun(was, s).Number), d.Answer.HolderEpoch)
	case "held":
		r.same("claim: the epoch", f.Lease.Epoch, d.Answer.HolderEpoch)
	}
}

func (r *replay) holderCall(f rolelease.Facts, was, is step) {
	by, epoch := caller(is.Picks.S), micros(was.Now.Epochs[is.Picks.Holder-1])
	says := "yes"
	if is.Action == "holderCall" {
		says = is.Said
	}
	r.same("may act: "+says, says, map[rolelease.Standing]string{
		rolelease.StandingHeld: "yes", rolelease.StandingSuperseded: "superseded", rolelease.StandingClaimAgain: "claim_again",
	}[rolelease.MayAct(f, by, epoch)])
	switch is.Action {
	case "holderCall":
		r.same("release: "+says, says, rolelease.Release(f, by, epoch, native.RoleReleaseModeRelease).Answer.Result)
	case "release":
		d := rolelease.Release(f, by, epoch, native.RoleReleaseModeRelease)
		r.same("release: done", native.RoleEndResultDone, d.Answer.Result)
		r.same("release: frees the role", true, d.Next != nil && d.Next.Holder == nil && d.Next.Epoch == epoch)
	case "handBack":
		d := rolelease.Release(f, by, epoch, native.RoleReleaseModeHandBack)
		r.same("hand-back: done", native.RoleEndResultDone, d.Answer.Result)
		r.same("hand-back: writes the lease", !was.Now.Lease.HandedBack, d.Next != nil && d.Next.Holder != nil && !d.Next.Holder.HandedBackAt.IsZero())
	}
}

func (r *replay) send(f rolelease.Facts, was, is step) {
	m := is.Picks.M
	x := was.Now.Mail[m]
	in := sending(f, m)
	in.Found, in.Recorded = x.Copy, recorded(x.Outcome)
	d := rolelease.Send(in)
	if x.Outcome == rolelease.SendRefused && x.Copy {
		r.same("send: again after a refusal whose message lies there", false, d.Answer.Result == rolelease.SendRefused)
		return
	}
	if x.Outcome == rolelease.SendStored {
		again := in
		again.Recorded = &rolelease.Outcome{Answer: rolelease.SendAnswer{Result: rolelease.SendDelivered}, Mailbox: mailbox}
		r.same("send: again after delivered", rolelease.SendDelivered, rolelease.Send(again).Answer.Result)
	}
	r.same("send: "+is.Said, is.Said, d.Answer.Result)
	r.same("send: stores the copy", !x.Copy && is.Now.Mail[m].Copy, d.Store)
	r.same("send: records the outcome", x.Outcome == "none", d.Record != nil)
	if x.Outcome != "none" || is.Said == rolelease.SendRefused {
		return
	}
	n := rolelease.NudgeFor(f, []rolelease.Unread{{ID: m, Mentions: in.Copy.Mentions}}, private, []byte("secret"))
	pushes := n != nil && n.Kind == rolelease.NudgePush && n.Session == was.Now.Lease.Holder && n.Epoch == f.Lease.Epoch
	what := "push: none"
	if is.Said == rolelease.SendDelivered {
		what = "push: to the holder"
	}
	r.same(what, is.Said == rolelease.SendDelivered, pushes)
}

func (r *replay) end(was, is step) {
	m, reason := is.Picks.A.Of, rolelease.EndRefused
	if slices.Contains(is.Picks.A.Todo, noteGap) {
		reason = rolelease.EndExpired
	}
	o := rolelease.EndOutcome(recorded(was.Now.Mail[m].Outcome), "", mailbox, reason)
	again := sending(was.Now.facts(false, false), m)
	again.Recorded = &o
	answer := rolelease.Send(again).Answer
	r.same("end: "+reason, is.Now.Mail[m].Outcome+" "+reason, answer.Result+" "+answer.Reason)
}
