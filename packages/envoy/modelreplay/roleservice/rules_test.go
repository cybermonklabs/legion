package roleservice_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/modelreplay"
	"github.com/sjawhar/envoy/rolelease"
)

var compared = []string{
	"claim: granted", "claim: held", "claim: held_by_other", "claim: the epoch", "claim: deletes the key",
	"may act: yes", "may act: superseded", "may act: claim_again",
	"release: done", "release: superseded", "release: claim_again", "release: deletes the key", "release: frees the role",
	"hand-back: done", "hand-back: writes the lease", "hand-back: deletes the key",
	"send: delivered", "send: stored", "send: refused", "send: ended", "send: stores the copy", "send: records the outcome",
	"send: renews", "send: answers from the first copy",
	"renew: the epoch of the receipt", "renew: the sessions that read a copy",
	"renew: delivered", "renew: stored", "renew: refused", "renew: stores the copy", "renew: records the outcome",
	"first: stored", "first: stores nothing",
	"pass: writes the key", "pass: leaves the key unwritten", "pass: the key that it writes", "pass: key is old", "pass: key stays",
	"decide: open", "decide: decided", "decide: again", "decide: gone",
	"end: confirmed", "end: expired", "end: recipient_refused",
	"repeat: confirmed", "repeat: expired", "repeat: recipient_refused",
	"a key alone: claim", "a key alone: holderCall", "a key alone: send", "a key alone: dropKey",
}

// TestTheRulesFollowTheModel asks the rule that each step of a trace stands for, with the state before
// the step as the facts, and compares its decision with what the model did.
func TestTheRulesFollowTheModel(t *testing.T) {
	opts := modelreplay.RunOptions{
		Main: "tests/models/role-service/role_service_checks.qnt", Module: "role_service_replay",
		Seed: "0x1", Traces: 1000, Samples: 1000, Steps: 25,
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
	// Each decision is compared often enough that another seed would still reach it.
	const fewest = 10
	for _, what := range compared {
		if r.counts[what] < fewest {
			t.Errorf("the traces compare %q %d times, want at least %d", what, r.counts[what], fewest)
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
	if marked := f.Mark.Stands == rolelease.Yes; marked || f.Lease.Holder == nil {
		r.ask(was.Now.facts(true, is.Picks.Over || marked), was, is)
	}
	if a, decides := is.decides(was); decides {
		r.decide(was, is, a)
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
	in.Found, in.Recorded, in.First = x.Copy, recorded(x), first(x)
	d := rolelease.Send(in)
	said, anew := strings.CutPrefix(is.Said, "anew ")
	said, fromFirst := strings.CutPrefix(said, "first ")
	r.same("send: renews", anew, d.Renew != 0)
	r.same("send: answers from the first copy", fromFirst, d.FromFirst)
	switch {
	case anew != (d.Renew != 0), fromFirst != d.FromFirst:
		return
	case anew:
		r.renew(in, d, x, is.Now.Mail[m], said)
		return
	case fromFirst:
		r.same("first: "+said, said, d.Answer.Result)
		r.same("first: stores nothing", false, d.Store || d.Record != nil)
		return
	}
	r.same("send: "+said, said, d.Answer.Result)
	r.same("send: stores the copy", !x.Copy && is.Now.Mail[m].Copy, d.Store)
	records := x.Outcome == "none" && (said != rolelease.SendRefused || is.Now.Mail[m].Outcome == rolelease.SendRefused)
	r.same("send: records the outcome", records, d.Record != nil)
	if x.Outcome != "none" || said == rolelease.SendRefused || f.Mark.Stands == rolelease.Yes {
		return
	}
	n := rolelease.NudgeFor(f, []rolelease.Unread{{ID: m, Mentions: in.Copy.Mentions}}, private, []byte("secret"))
	pushes := n != nil && n.Kind == rolelease.NudgePush && n.Session == was.Now.Lease.Holder && n.Epoch == f.Lease.Epoch
	what := "push: none"
	if said == rolelease.SendDelivered {
		what = "push: to the holder"
	}
	r.same(what, said == rolelease.SendDelivered, pushes)
}

// renew compares a repeat that the model decided anew. The rules name the epoch of the receipt, which the
// new copy takes its id from, and the sessions that confirmed a copy. Then they decide the send again for the
// new copy, which is not stored yet, as the first outcome that names it says.
func (r *replay) renew(in rolelease.SendInput, d rolelease.SendDecision, x, y message, said string) {
	r.same("renew: the epoch of the receipt", micros(x.ReadAt), d.Renew)
	if said != rolelease.SendRefused {
		r.same("renew: the sessions that read a copy", fmt.Sprint(sessions(y.Readers)), fmt.Sprint(sessions(d.ReadBefore)))
	}
	named := *in.Recorded
	if in.First != nil {
		named = *in.First
	}
	named.Renewed, named.ReadBefore = d.Renew, d.ReadBefore
	in.Found, in.Recorded, in.First = false, nil, &named
	again := rolelease.Send(in)
	r.same("renew: "+said, said, again.Answer.Result)
	r.same("renew: stores the copy", said != rolelease.SendRefused, again.Store)
	r.same("renew: records the outcome", said != rolelease.SendRefused, again.Record != nil)
}

func sessions(names []string) []string {
	sorted := slices.Sorted(slices.Values(names))
	return slices.Compact(sorted)
}

var copyEnds = map[rolelease.CopyEnd]string{
	rolelease.CopyOpen: "open", rolelease.CopyDecided: "decided", rolelease.CopyAgain: "again", rolelease.CopyGone: "gone",
}

func (s step) decides(was step) (act, bool) {
	m := s.Picks.M
	switch s.Action {
	case "nextWrite":
		return s.Picks.A, s.Picks.A.Todo[0] == decideEnd
	case "refusal":
		return act{Of: m, Number: was.Now.Mail[m].Stored, End: rolelease.EndRefused}, was.Now.Mail[m].Copy
	case "expire":
		return act{Of: m, Number: was.Now.Mail[m].Stored, End: rolelease.EndExpired}, true
	}
	return act{}, false
}

func (r *replay) decide(was, is step, a act) {
	x, y := was.Now.Mail[a.Of], is.Now.Mail[a.Of]
	r.same("decide: "+is.Said, is.Said, copyEnds[recorded(x).EndFor(mailbox, uint64(a.Number))])
	if y.End == x.End && y.EndOf == x.EndOf {
		return
	}
	o := rolelease.EndOutcome(recorded(x), mailbox, a.End, uint64(a.Number), endedAt)
	r.same("end: "+a.End, fmt.Sprint(y.Outcome, " ", y.End, " ", y.EndOf), fmt.Sprint(o.Answer.Result, " ", o.Ended, " ", o.Sequence))
	repeat := rolelease.SendEnded + " " + y.End
	if y.End == rolelease.EndConfirmed {
		repeat = y.Outcome + " "
	}
	again := sending(was.Now.facts(false, false), a.Of)
	again.Recorded = &o
	answer := rolelease.Send(again).Answer
	r.same("repeat: "+a.End, repeat, answer.Result+" "+answer.Reason)
}
