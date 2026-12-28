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
	"claim: granted", "claim: held", "claim: held_by_other", "claim: unavailable", "claim: the epoch", "claim: deletes the key",
	"may act: yes", "may act: superseded", "may act: claim_again",
	"release: done", "release: superseded", "release: claim_again", "release: deletes the key", "release: frees the role",
	"hand-back: done", "hand-back: writes the lease", "hand-back: deletes the key",
	"send: delivered", "send: stored", "send: refused", "send: unavailable", "send: ended", "send: stores the copy", "send: records the outcome",
	"send: again after delivered", "send: again after a refusal whose message lies there",
	"push: to the holder", "push: none",
	"pass: writes the key", "pass: leaves the key unwritten", "pass: the key that it writes", "pass: key is old", "pass: key stays",
	"end: expired", "end: recipient_refused", "answer: nothing waits", "answer: mail waits",
	"a key alone: claim", "a key alone: holderCall", "a key alone: send", "a key alone: dropKey",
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
	if f.Key != nil && f.Lease.None() {
		r.counts["a key alone: "+is.Action]++
	}
	named, marked := f.Named(), f.Mark.Stands == rolelease.Yes
	if marked || named == nil || f.Lease.Holder == nil && !was.Now.Suspended[named.Session].Ended {
		r.ask(was.Now.facts(true, is.Picks.Over || marked), was, is)
	}
}

func (r *replay) ask(f rolelease.Facts, was, is step) {
	switch is.Action {
	case "claim":
		r.claim(f, was, is)
	case "holderCall", "settle", "handBack", "release", "receipt", "refusal":
		r.holderCall(f, was, is)
	case "send":
		r.send(f, was, is)
	case "keepKey":
		key, tidy := rolelease.TidyKey(f)
		begun := is.begun(was, is.Picks.S)
		writes := slices.Contains(begun.Todo, writeKey)
		what := "pass: leaves the key unwritten"
		if writes {
			what = "pass: writes the key"
			r.same("pass: the key that it writes", fmt.Sprint(micros(begun.Number), markID(begun.Mark)), fmt.Sprint(key.Epoch, key.Mark))
		}
		r.same(what, writes, tidy == rolelease.Write && key.Session == is.Picks.S)
	case "dropKey":
		key, tidy := rolelease.TidyKey(f)
		goes := tidy == rolelease.Delete || tidy == rolelease.Write && key.Session != was.Now.Key.Session
		r.same("pass: "+is.Said, is.Said == "key is old", goes)
	case "nextWrite":
		switch is.Picks.A.Todo[0] {
		case recordEnded:
			r.end(was, is)
		case giveAnswer:
			r.answer(was, is)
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
		begun := is.begun(was, s)
		r.same("claim: the epoch", micros(begun.Number), d.Answer.HolderEpoch)
		r.same("claim: deletes the key", slices.Contains(begun.Todo, deleteKey), d.DropKey)
	case "held":
		r.same("claim: the epoch", f.Lease.Epoch, d.Answer.HolderEpoch)
		r.same("claim: deletes the key", is.deletedTheKey(was), d.DropKey)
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
		r.same("release: deletes the key", is.deletedTheKey(was), d.DropKey)
		r.same("release: frees the role", true, d.Next != nil && d.Next.Holder == nil && d.Next.Epoch == epoch)
	case "handBack":
		d := rolelease.Release(f, by, epoch, native.RoleReleaseModeHandBack)
		r.same("hand-back: done", native.RoleEndResultDone, d.Answer.Result)
		r.same("hand-back: writes the lease", !was.Now.Lease.HandedBack, d.Next != nil && d.Next.Holder != nil && !d.Next.Holder.HandedBackAt.IsZero())
		r.same("hand-back: deletes the key", is.deletedTheKey(was), d.DropKey)
	}
}

func (r *replay) send(f rolelease.Facts, was, is step) {
	m := is.Picks.M
	x := was.Now.Mail[m]
	in := sending(f, m)
	in.Found, in.Recorded = x.Copy, recorded(x.Outcome)
	d := rolelease.Send(in)
	if x.Outcome == "refused" && x.Copy {
		// The model refuses in the step in which it looks for the copy, so no order of its events leads here.
		r.same("send: again after a refusal whose message lies there", false, d.Answer.Result == rolelease.SendRefused)
		return
	}
	if x.Outcome == rolelease.SendStored {
		// This outcome of the model stands for both answers of a message that was stored.
		again := in
		again.Recorded = &rolelease.Outcome{Answer: rolelease.SendAnswer{Result: rolelease.SendDelivered}, Mailbox: mailbox}
		r.same("send: again after delivered", rolelease.SendDelivered, rolelease.Send(again).Answer.Result)
	}
	r.same("send: "+is.Said, is.Said, d.Answer.Result)
	r.same("send: stores the copy", !x.Copy && is.Now.Mail[m].Copy, d.Store)
	r.same("send: records the outcome", x.Outcome == "none" && is.Said != rolelease.SendUnavailable, d.Record != nil)
	returning := f.Named() != nil && was.Now.Suspended[f.Named().Session].Ended && is.Picks.Silent
	if x.Outcome != "none" || !d.Store || f.Mark.Stands == rolelease.Yes || returning {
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

func (r *replay) answer(was, is step) {
	by := was.Now.Suspended[is.Picks.A.Of]
	if by.Mark != is.Picks.A.Mark || by.Kept || !by.Runs {
		return
	}
	in := rolelease.AnswerInput{Mark: standing(by.Mark), Waits: rolelease.No, Served: true, Kept: true, Now: at(1)}
	in.Mark.SetAt = at(0)
	what := "answer: nothing waits"
	for _, m := range was.Now.Mail {
		if m.Copy {
			in.Waits, in.Since, what = rolelease.Yes, at(0), "answer: mail waits"
		}
	}
	answer, tidy := rolelease.AnswerMark(in)
	r.same(what, !is.Now.Suspended[is.Picks.A.Of].Runs, tidy == rolelease.Write && answer.State == native.AnswerStateNone)
}

func (r *replay) end(was, is step) {
	m, reason := is.Picks.A.Of, rolelease.EndRefused
	if slices.Contains(is.Picks.A.Todo, noteGap) {
		reason = rolelease.EndExpired
	}
	o := rolelease.EndOutcome(recorded(was.Now.Mail[m].Outcome), mailbox, reason)
	again := sending(was.Now.facts(false, false), m)
	again.Recorded = &o
	answer := rolelease.Send(again).Answer
	r.same("end: "+reason, is.Now.Mail[m].Outcome+" "+reason, answer.Result+" "+answer.Reason)
}
