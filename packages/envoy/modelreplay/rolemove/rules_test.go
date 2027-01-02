package rolemove_test

import (
	"fmt"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/sjawhar/envoy/modelreplay"
	"github.com/sjawhar/envoy/rolelease"
)

var compared = []string{
	"step: message", "step: claim", "step: renewal", "step: release", "step: give_out",
	"step: look: done", "step: look: replaced",
	"step: end at the listener", "step: end at the service", "step: give up",
	"step: the place: done", "step: the place: a void copy", "step: the place: stays",
	"go on: now", "go on: elsewhere", "go on: wait", "go on: read the leader", "go on: unknown",
	"route: now", "route: wait", "route: read the leader", "route: unknown",
	"look: done", "look: replaced", "look: again",
	"end: yes", "end: no", "done: yes", "done: no", "give up: yes", "give up: no",
}

// TestTheRulesFollowTheModel gives each step and each question of a trace to the rule that decides it, and compares the
// decision with that of the model.
func TestTheRulesFollowTheModel(t *testing.T) {
	t.Parallel()
	r := replay{t: t, counts: map[string]int{}, wrong: map[string]bool{}}
	for _, trace := range slices.Concat(traces(t, "role_move_replay", 50), traces(t, "role_move_replay_mover", 60)) {
		was := decode(t, trace.States[0])
		for _, state := range trace.States[1:] {
			is := decode(t, state)
			r.where = fmt.Sprintf("%s, state %d (%s)", trace.Name, state.Index, is.Action)
			if is.Asked.Rule != "" {
				r.question(is.Asked)
			} else {
				r.step(was, is)
			}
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

func traces(t *testing.T, module string, steps int) []modelreplay.Trace {
	t.Helper()
	return modelreplay.Quint(t).Run(t, modelreplay.RunOptions{
		Main: "tests/models/role-move/role_move_checks.qnt", Module: module, Seed: "0x8535", Traces: 600, Samples: 600, Steps: steps,
	})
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

func (r *replay) step(was, is step) {
	w := was.Now
	switch is.Action {
	case "beginSend", "beginRole":
		began, ok := newIn(is.Acts, was.Acts)
		if !ok {
			return
		}
		kind := rolelease.Act(began.Kind)
		if kind == "send" {
			kind = rolelease.ActMessage
		}
		r.same("step: "+string(kind), true, w.goesOn(kind, began.Side, uint64(max(began.Cutoff, 0))))
	case "give", "giveDone", "giveCopy":
		if is.Said != "" {
			r.same("step: give_out", true, w.goesOn(rolelease.ActGiveOut, is.Said, w.roleCutoff(is.Said)))
		}
	case "look":
		looked, _ := newIn(was.Acts, is.Acts)
		r.same("step: look: "+is.Said, is.Said, looks(w, looked))
	case "beginEnd":
		began, _ := newIn(is.Acts, was.Acts)
		r.end("listener", w, func(e entry) bool { return e.Of == began.Of && e.At == theLane && e.Ends == noMark })
	case "endAtService":
		of, _ := newIn(is.Now.Ended, w.Ended)
		r.end("service", w, func(e entry) bool { return e.Of == of })
	case "giveUp":
		after, ok := rolelease.GiveUpStop(w.Note.facts(true), true, time.Second)
		r.same("step: give up", fmt.Sprint(is.Now.Note.facts(false), true), fmt.Sprint(after, ok))
	case "moves", "moverStep":
		if w.Note.Side == moving && is.Now.Note.Side != moving {
			r.open(w, is.Now)
		}
	}
}

func (r *replay) end(side string, w world, which func(entry) bool) {
	e := w.Box[side][slices.IndexFunc(w.Box[side], which)]
	r.same("step: end at the "+side, true, w.mayEnd(side, e))
}

func (r *replay) open(was, is world) {
	log := was.Box[listener]
	id := strconv.Itoa
	var void []string
	for i, e := range log {
		if was.Note.Leaves == service && slices.Contains(was.Ended, e.Of) {
			void = append(void, id(i))
		}
	}
	place := placed(is.Place, void...)
	for i, e := range log {
		if e.By == "service" {
			continue
		}
		what, stays := "stays", slices.Contains(is.Box[listener], e)
		switch {
		case !stays && slices.Contains(void, id(i)) && uint64(e.Era) >= is.Place:
			what = "a void copy"
		case !stays:
			what = "done"
		}
		r.same("step: the place: "+what, !stays, place.Done(numbered(uint64(e.Era), i), stored, id(i)))
	}
}

var (
	written = map[string]rolelease.Written{
		"stands": rolelease.WrittenStands, "found": rolelease.WrittenStands,
		"renewed": rolelease.WrittenRenewed, "replaced": rolelease.WrittenReplaced,
	}
	saysOfLook = map[rolelease.Looked]string{
		rolelease.LookedDone: "done", rolelease.LookedReplaced: "replaced", rolelease.LookedAgain: "again",
	}
	saysOfGoOn = map[rolelease.GoOn]string{
		rolelease.GoOnNow: "now", rolelease.GoOnElsewhere: "elsewhere", rolelease.GoOnWait: "wait",
		rolelease.GoOnReadLeader: "read the leader", rolelease.GoOnUnknown: "unknown",
	}
	saysOfRoute = map[rolelease.Route]string{
		rolelease.RouteServe: "now", rolelease.RouteKeep: "wait",
		rolelease.RouteReadLeader: "read the leader", rolelease.RouteUnknown: "unknown",
	}
	yes = map[bool]string{true: "yes", false: "no"}
)

func looks(w world, a act) string {
	before := sight(note{Number: a.Note, Side: a.Side}, true, uint64(max(a.Cutoff, 0)))
	after := rolelease.GroupSight{Note: before.Note, Cutoff: rolelease.Cutoff{Known: true, Number: w.roleCutoff(a.Side)}}
	if w.Lost && !w.isApart() {
		after.Note = w.Note.facts(true)
	}
	return saysOfLook[rolelease.Look(rolelease.LookInput{
		Act: rolelease.Act(a.Kind), Before: before, After: after, Record: written[a.At], Confirmed: a.At != "found",
	})]
}

func (r *replay) question(q question) {
	kind, own, in := rolelease.Act(q.Act), rolelease.Side(q.Side), sight(q.Note, q.AtLeader, q.Cutoff)
	says := ""
	switch q.Rule {
	case "go on":
		says = saysOfGoOn[rolelease.MayGoOn(kind, own, in)]
		if q.Says != "elsewhere" {
			r.same("route: "+q.Says, q.Says, saysOfRoute[rolelease.RouteCall(kind, own, q.ByMover, in)])
		}
	case "look":
		before, after := sight(q.Note, false, q.Cutoff), sight(q.Note, true, q.After)
		if !q.Same {
			after.Note.Number++
		}
		says = saysOfLook[rolelease.Look(rolelease.LookInput{
			Act: kind, Before: before, After: after, Record: written[q.Record], Confirmed: q.Record != "found",
		})]
	case "end":
		says = yes[rolelease.MayEndForAge(own, q.ByMover, in)]
	case "done":
		says = yes[placed(q.After).Done(numbered(q.Cutoff, 0), stored, "a message")]
	case "give up":
		after, ok := rolelease.GiveUpStop(q.Note.facts(true), true, time.Second)
		says = yes[ok && after.Number == q.Note.Number+1 && string(after.Side) == q.Note.Leaves]
	}
	r.same(q.Rule+": "+q.Says, q.Says, says)
}
