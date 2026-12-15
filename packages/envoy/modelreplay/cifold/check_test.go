package cifold

import (
	"fmt"
	"slices"

	"github.com/sjawhar/envoy/modelreplay"
)

// The model's view of a step, checked before Go is asked anything: the carrier post holds names
// the call, whose arguments must be the pre-state's own (an observation GitHub sent, a read the
// pre-state holds pending, a pull request the head is on), whose original guard must hold in the
// pre-state, and whose successor must be post on every variable the leaf leaves as it is and on
// every value the leaf writes that this check computes without evaluating the model's source rules.
// A trace that fails here fails before any of it counts as agreement with Go.

// checkInit reports where post is not ci_fold_core's init.
func checkInit(post modelState, picks modelreplay.Record, sampled bool) error {
	if err := checkPicks(modelState{}, post.MBTStep, picks, sampled); err != nil {
		return err
	}
	want := modelState{
		Events: modelEvents{},
		GitHub: modelGitHub{
			Runs:         map[int64]modelRunState{1: {Status: statusQueued, Conclusion: conclusionNone}, 2: notCreated},
			Inflight:     []modelObservation{{ID: 1, Status: statusQueued, Conclusion: conclusionNone}},
			PullRequests: []int64{1},
		},
		LegacySettlements:   map[int64]modelPublished{1: noPublished, 2: noPublished},
		MBTStep:             idleCall("init"),
		Projections:         map[int64]modelProjection{1: noProjection(), 2: noProjection()},
		Reached:             modelReached{Status: map[int64]int64{1: statusAbsent, 2: statusAbsent}, Failed: []int64{}, NamedStatus: statusAbsent},
		Reads:               modelReads{Pending: []modelRead{}},
		Record:              noRecord(0),
		Sender:              modelSender{Owed: []modelRevision{}, Unmarked: noRevision(), Published: noRevision()},
		SettlementEmissions: []modelEmission{},
		Settlements: map[int64]modelSettlement{
			1: {PassSafe: true},
			2: {PassSafe: true},
		},
	}
	if !same(post.normal(), want.normal()) {
		return fmt.Errorf("the first state is not init: %+v, want %+v", post, want)
	}
	return nil
}

// checkStep reports where post is not the successor of pre by the call post's carrier names, or
// picks are not that call's: all four of the concrete step's picks for a sampled trace, and for a
// driver's step its read pick, if its chain has one (checkPicks).
func checkStep(pre, post modelState, picks modelreplay.Record, sampled bool) error {
	if err := checkPicks(pre, post.MBTStep, picks, sampled); err != nil {
		return err
	}
	return checkTransition(pre, post)
}

// checkTransition reports where post is not the successor of pre by the call post's carrier names.
func checkTransition(pre, post modelState) error {
	call := post.MBTStep
	want := idleCall(call.Leaf)
	switch call.Leaf {
	case "advance", "changeConclusion":
		want.ID = call.ID
	case "recreate", "observe":
		want.Observation = call.Observation
	case "answerRead", "answerPartialRead", "answerUnreadable":
		want.Read = call.Read
	case "legacyWrite":
		want.P, want.Observation = call.P, call.Observation
	case "legacyObserve", "legacyCarryMasked":
		want.P = call.P
	case "rerun", "secondApp", "listOnSecondPullRequest", "expire", "startRead", "publishRevision",
		"crashBeforeRevisionMark", "publishSettlements", "crashBeforeSettlementMark":
	default:
		return fmt.Errorf("the carrier names the leaf %q, which is none of ci_fold_core's 19 protocol leaves", call.Leaf)
	}
	if !same(call, want) {
		return fmt.Errorf("the carrier %+v sets a field %s does not take; want %+v", call, call.Leaf, want)
	}
	summary := call.Leaf == "publishSettlements" || call.Leaf == "crashBeforeSettlementMark"
	if !summary && len(post.SettlementEmissions) != 0 {
		return fmt.Errorf("%s records the settlement emissions %+v; only a summary pass emits", call.Leaf, post.SettlementEmissions)
	}
	changing := pre.Events.Expiries == 0
	switch call.Leaf {
	case "advance":
		now, err := runOf(pre, call.ID)
		if err != nil {
			return err
		}
		if now.Status != statusQueued && now.Status != statusInProgress || !changing {
			return fmt.Errorf("advance(%d) is not enabled: run %+v, expiries %d", call.ID, now, pre.Events.Expiries)
		}
		next := modelRunState{Status: statusInProgress, Conclusion: conclusionNone}
		if now.Status == statusInProgress {
			next = modelRunState{Status: statusCompleted, Conclusion: conclusionSuccess}
		}
		return githubStep(pre, post, changed(pre.GitHub, call.ID, next, pre.GitHub.Changed))
	case "changeConclusion":
		now, err := runOf(pre, call.ID)
		if err != nil {
			return err
		}
		if pre.GitHub.Changed || now.Status != statusCompleted || !changing {
			return fmt.Errorf("changeConclusion(%d) is not enabled: run %+v, changed %t, expiries %d", call.ID, now, pre.GitHub.Changed, pre.Events.Expiries)
		}
		return githubStep(pre, post, changed(pre.GitHub, call.ID, modelRunState{Status: statusCompleted, Conclusion: conclusionFailure}, true))
	case "rerun":
		if pre.GitHub.Runs[1].Status != statusCompleted || pre.GitHub.Runs[2].Status != statusAbsent || !changing {
			return fmt.Errorf("rerun is not enabled: runs %+v, expiries %d", pre.GitHub.Runs, pre.Events.Expiries)
		}
		return githubStep(pre, post, changed(pre.GitHub, 2, modelRunState{Status: statusQueued, Conclusion: conclusionNone}, pre.GitHub.Changed))
	case "secondApp":
		if pre.GitHub.Runs[2].Status != statusAbsent || !changing {
			return fmt.Errorf("secondApp is not enabled: runs %+v, expiries %d", pre.GitHub.Runs, pre.Events.Expiries)
		}
		next := changed(pre.GitHub, 2, modelRunState{Status: statusQueued, Conclusion: conclusionNone}, pre.GitHub.Changed)
		next.Shared = true
		return githubStep(pre, post, next)
	case "listOnSecondPullRequest":
		if slices.Contains(pre.GitHub.PullRequests, 2) || !changing {
			return fmt.Errorf("listOnSecondPullRequest is not enabled: pull requests %v, expiries %d", pre.GitHub.PullRequests, pre.Events.Expiries)
		}
		next := pre.GitHub
		next.PullRequests = append(slices.Clone(pre.GitHub.PullRequests), 2)
		return githubStep(pre, post, next)
	case "recreate":
		if pre.Record.Present || !slices.Contains(pre.GitHub.Inflight, call.Observation) {
			return fmt.Errorf("recreate(%+v) is not enabled: record present %t, sent %t", call.Observation, pre.Record.Present, slices.Contains(pre.GitHub.Inflight, call.Observation))
		}
		if !post.Record.Present || post.Record.Series != pre.Record.Series+1 || !post.Record.ReadAsked {
			return fmt.Errorf("recreate made the record %+v, want a present series %d that asks a read", post.Record, pre.Record.Series+1)
		}
		return commitStep(pre, post, pre.GitHub.PullRequests, pre.Reads)
	case "observe":
		if !pre.Record.Present || !slices.Contains(pre.GitHub.Inflight, call.Observation) {
			return fmt.Errorf("observe(%+v) is not enabled: record present %t, sent %t", call.Observation, pre.Record.Present, slices.Contains(pre.GitHub.Inflight, call.Observation))
		}
		if post.Seq == pre.Seq+1 {
			if post.Record.Series != pre.Record.Series || !post.Record.Present {
				return fmt.Errorf("observe moved the series from %d to %d", pre.Record.Series, post.Record.Series)
			}
			return commitStep(pre, post, pre.GitHub.PullRequests, pre.Reads)
		}
		if err := framed(pre, post, "github", "record", "seq", "reached", "reads", "sender", "events", "legacySettlements"); err != nil {
			return err
		}
		return projectionsStep(pre, post, pre.GitHub.PullRequests)
	case "expire":
		if !pre.Record.Present || pre.Events.Expiries >= maxExpiries {
			return fmt.Errorf("expire is not enabled: record present %t, expiries %d", pre.Record.Present, pre.Events.Expiries)
		}
		if !same(post.Record, noRecord(pre.Record.Series)) {
			return fmt.Errorf("expire left the record %+v, want none of series %d", post.Record, pre.Record.Series)
		}
		sender := modelSender{Owed: []modelRevision{}, Unmarked: noRevision(), Published: pre.Sender.Published}
		if !same(post.Sender, sender) || post.Events != (modelEvents{Expiries: pre.Events.Expiries + 1, Crashes: pre.Events.Crashes}) {
			return fmt.Errorf("expire left the sender %+v and events %+v", post.Sender, post.Events)
		}
		return framed(pre, post, "github", "seq", "reached", "reads", "projections", "settlements", "legacySettlements")
	case "startRead":
		if pre.Reads.Started >= maxReads || len(pre.Reads.Pending) != 0 {
			return fmt.Errorf("startRead is not enabled: reads %+v", pre.Reads)
		}
		reads := modelReads{Started: pre.Reads.Started + 1, Pending: []modelRead{{Time: pre.Reads.Started + 1, Boundary: pre.Seq, Answer: pre.GitHub.Runs}}}
		if !same(post.Reads, reads) {
			return fmt.Errorf("startRead left the reads %+v, want %+v", post.Reads, reads)
		}
		return framed(pre, post, "github", "record", "seq", "reached", "sender", "projections", "settlements", "legacySettlements", "events")
	case "answerRead", "answerPartialRead", "answerUnreadable":
		i := slices.IndexFunc(pre.Reads.Pending, func(rd modelRead) bool { return same(rd, call.Read) })
		if i < 0 {
			return fmt.Errorf("%s(%+v) answers no read the pre-state holds pending: %+v", call.Leaf, call.Read, pre.Reads.Pending)
		}
		reads := modelReads{Started: pre.Reads.Started, Pending: slices.Delete(slices.Clone(pre.Reads.Pending), i, i+1)}
		if !post.Record.Present {
			return fmt.Errorf("%s left no record", call.Leaf)
		}
		if complete := post.Record.Complete; call.Leaf == "answerRead" && complete != !anyHeld(post.Record.Runs) || call.Leaf != "answerRead" && complete {
			return fmt.Errorf("%s left the record complete=%t, holding a run %t", call.Leaf, complete, anyHeld(post.Record.Runs))
		}
		return commitStep(pre, post, nil, reads)
	case "legacyWrite":
		if !slices.Contains(pre.GitHub.PullRequests, call.P) || !slices.Contains(pre.GitHub.Inflight, call.Observation) ||
			!legacyReplaces(pre.Projections[call.P], call.Observation) {
			return fmt.Errorf("legacyWrite(%d, %+v) is not enabled: pull requests %v, projection %+v", call.P, call.Observation, pre.GitHub.PullRequests, pre.Projections[call.P])
		}
		o := call.Observation
		projection := modelProjection{ID: o.ID, Status: o.Status, Conclusion: o.Conclusion, TimeClass: timeClassOf(o.Status), Legacy: true, Other: noProjected}
		if err := framed(pre, post, "github", "record", "seq", "reached", "reads", "sender", "events", "legacySettlements"); err != nil {
			return err
		}
		return pullStep(pre, post, call.P, projection, true)
	case "legacyCarryMasked":
		o, ok := pre.Projections[call.P]
		if !ok || !slices.Contains(pre.GitHub.PullRequests, call.P) || o.Legacy || o.Status != statusInProgress || o.Conclusion != conclusionNone || !(o.Guarded || o.Other.Guarded) {
			return fmt.Errorf("legacyCarryMasked(%d) is not enabled: projection %+v", call.P, o)
		}
		if err := framed(pre, post, "github", "record", "seq", "reached", "reads", "sender", "events", "settlements", "legacySettlements"); err != nil {
			return err
		}
		carried := o
		carried.Guarded, carried.Legacy, carried.Other, carried.Concluded = false, true, noProjected, modelConcluded{}
		return pullStep(pre, post, call.P, carried, false)
	case "legacyObserve":
		o, ok := pre.Projections[call.P]
		s := pre.Settlements[call.P]
		if !ok || o.Status != statusCompleted || settled(s, pre.LegacySettlements[call.P]) {
			return fmt.Errorf("legacyObserve(%d) is not enabled: projection %+v, settlement %+v", call.P, o, s)
		}
		for _, p := range modelPullRequests {
			projection, settlement, legacy := pre.Projections[p], pre.Settlements[p], pre.LegacySettlements[p]
			if p == call.P {
				projection.Guarded, projection.Legacy, projection.Other, projection.Concluded = false, true, noProjected, modelConcluded{}
				if s.Claim.Present {
					settlement.Generation++
					settlement.Claim = modelClaim{}
				} else {
					legacy = modelPublished{Generation: s.Generation, Entry: modelEntry{ID: o.ID, Conclusion: o.Conclusion}}
				}
			}
			if post.Projections[p] != projection || post.Settlements[p] != settlement || post.LegacySettlements[p] != legacy {
				return fmt.Errorf("legacyObserve(%d) left pull request %d projection %+v settlement %+v legacy %+v, want %+v %+v %+v",
					call.P, p, post.Projections[p], post.Settlements[p], post.LegacySettlements[p], projection, settlement, legacy)
			}
		}
		return framed(pre, post, "github", "record", "seq", "reached", "reads", "sender", "events")
	case "publishRevision", "crashBeforeRevisionMark":
		if len(pre.Sender.Owed) == 0 {
			return fmt.Errorf("%s is not enabled: no revision is owed", call.Leaf)
		}
		sender := modelSender{Owed: pre.Sender.Owed[1:], Unmarked: noRevision(), Published: pre.Sender.Owed[0]}
		events := pre.Events
		if call.Leaf == "crashBeforeRevisionMark" {
			if pre.Events.Crashes >= maxCrashes {
				return fmt.Errorf("crashBeforeRevisionMark is not enabled: crashes %d", pre.Events.Crashes)
			}
			sender = modelSender{Owed: pre.Sender.Owed, Unmarked: pre.Sender.Owed[0], Published: pre.Sender.Owed[0]}
			events.Crashes++
		}
		if !same(post.Sender, sender) || post.Events != events {
			return fmt.Errorf("%s left the sender %+v and events %+v, want %+v and %+v", call.Leaf, post.Sender, post.Events, sender, events)
		}
		return framed(pre, post, "github", "record", "seq", "reached", "reads", "projections", "settlements", "legacySettlements")
	case "publishSettlements", "crashBeforeSettlementMark":
		return summaryStep(pre, post, call.Leaf == "publishSettlements")
	}
	return nil
}

// checkPicks reports where picks are not those of call: in a sampled trace, Some of each argument
// the step's branch chose and None of each other (the legacy branch also picks an observation for
// legacyObserve and legacyCarryMasked, which they do not read); in a driver's trace, none at all for
// a driver whose chain calls no `...Of` helper, and otherwise the read rd, Some of the read an
// answer's helper picked and None at every other step.
func checkPicks(pre modelState, call modelCall, picks modelreplay.Record, sampled bool) error {
	answer := call.Leaf == "answerRead" || call.Leaf == "answerPartialRead" || call.Leaf == "answerUnreadable"
	if !sampled {
		for name := range picks {
			if name != "rd" {
				return fmt.Errorf("the driver's step picked %s, which no schedule step picks", name)
			}
		}
		if _, ok := picks["rd"]; !ok {
			if answer {
				return fmt.Errorf("the driver's %s records no read its helper picked", call.Leaf)
			}
			return nil
		}
		var rd modelRead
		some, err := pick(picks, "rd", &rd)
		if err != nil {
			return err
		}
		if some != answer || some && !same(rd, call.Read) {
			return fmt.Errorf("the driver's %s picked the read %+v (Some %t), and the carrier records %+v", call.Leaf, rd, some, call.Read)
		}
		return nil
	}
	if len(picks) != 4 {
		return fmt.Errorf("the step's picks are %v, want exactly id, o, p and rd", picks)
	}
	var id, p int64
	var o modelObservation
	var rd modelRead
	someID, err := pick(picks, "id", &id)
	if err != nil {
		return err
	}
	someO, err := pick(picks, "o", &o)
	if err != nil {
		return err
	}
	someP, err := pick(picks, "p", &p)
	if err != nil {
		return err
	}
	someRD, err := pick(picks, "rd", &rd)
	if err != nil {
		return err
	}
	type picked struct{ id, o, p, rd bool }
	got := picked{someID, someO, someP, someRD}
	var want picked
	switch call.Leaf {
	case "advance", "changeConclusion":
		want = picked{id: true}
		if someID && id != call.ID {
			return fmt.Errorf("%s picked the run %d, and the carrier records %d", call.Leaf, id, call.ID)
		}
	case "recreate", "observe":
		want = picked{o: true}
		if someO && o != call.Observation {
			return fmt.Errorf("%s picked %+v, and the carrier records %+v", call.Leaf, o, call.Observation)
		}
	case "answerRead", "answerPartialRead", "answerUnreadable":
		want = picked{rd: true}
		if someRD && !same(rd, call.Read) {
			return fmt.Errorf("%s picked the read %+v, and the carrier records %+v", call.Leaf, rd, call.Read)
		}
	case "legacyWrite":
		want = picked{o: true, p: true}
		if someO && o != call.Observation || someP && p != call.P {
			return fmt.Errorf("legacyWrite picked %d and %+v, and the carrier records %d and %+v", p, o, call.P, call.Observation)
		}
	case "legacyObserve", "legacyCarryMasked":
		want = picked{o: true, p: true}
		if someP && p != call.P {
			return fmt.Errorf("%s picked the pull request %d, and the carrier records %d", call.Leaf, p, call.P)
		}
		if someO && !slices.Contains(pre.GitHub.Inflight, o) {
			return fmt.Errorf("%s's branch picked %+v, which GitHub never sent", call.Leaf, o)
		}
	}
	if got != want {
		return fmt.Errorf("%s's picks are Some for %+v, want %+v", call.Leaf, got, want)
	}
	return nil
}

func runOf(s modelState, id int64) (modelRunState, error) {
	if !slices.Contains(modelIDs, id) {
		return modelRunState{}, fmt.Errorf("the carrier names the run %d, which is not one of IDS %v", id, modelIDs)
	}
	return s.GitHub.Runs[id], nil
}

// changed is change's GitHub successor: run id at s, the observation of it sent, and changed.
func changed(g modelGitHub, id int64, s modelRunState, changed bool) modelGitHub {
	next := g
	next.Runs = map[int64]modelRunState{}
	for k, v := range g.Runs {
		next.Runs[k] = v
	}
	next.Runs[id] = s
	next.Changed = changed
	o := modelObservation{ID: id, Status: s.Status, Conclusion: s.Conclusion}
	next.Inflight = slices.Clone(g.Inflight)
	if !slices.Contains(next.Inflight, o) {
		next.Inflight = append(next.Inflight, o)
	}
	return next
}

// githubStep reports where post is not pre with GitHub's side github and nothing else changed.
func githubStep(pre, post modelState, github modelGitHub) error {
	want := pre
	want.GitHub = github
	if err := framed(want, post, "github"); err != nil {
		return err
	}
	return framed(pre, post, "record", "seq", "reached", "reads", "sender", "projections", "settlements", "legacySettlements", "events")
}

// commitStep reports where post is not commit's successor of pre: the next sequence, the version's
// text frozen in a new owed revision, reads, the named pull requests' projections written (each one
// re-armed by the model's rule), and nothing else moved.
func commitStep(pre, post modelState, prs []int64, reads modelReads) error {
	if pre.Seq >= maxSeq || len(pre.Sender.Owed) >= slots {
		return fmt.Errorf("the commit is not enabled: sequence %d, %d revisions owed", pre.Seq, len(pre.Sender.Owed))
	}
	if post.Seq != pre.Seq+1 {
		return fmt.Errorf("the commit took the sequence %d after %d", post.Seq, pre.Seq)
	}
	owed := append(slices.Clone(pre.Sender.Owed), modelRevision{Series: post.Record.Series, Seq: post.Seq, Text: textOf(post.Record)})
	sender := modelSender{Owed: owed, Unmarked: pre.Sender.Unmarked, Published: pre.Sender.Published}
	if !same(post.Sender, sender) {
		return fmt.Errorf("the commit left the sender %+v, want %+v", post.Sender, sender)
	}
	if !same(post.normal().Reads, (modelState{Reads: reads}).normal().Reads) {
		return fmt.Errorf("the commit left the reads %+v, want %+v", post.Reads, reads)
	}
	if err := framed(pre, post, "github", "events", "legacySettlements"); err != nil {
		return err
	}
	return projectionsStep(pre, post, prs)
}

// projectionsStep reports a pull request outside prs whose projection or settlement moved, and one in
// prs whose settlement is not the model's re-arm of its projection's write.
func projectionsStep(pre, post modelState, prs []int64) error {
	for _, p := range modelPullRequests {
		if !slices.Contains(prs, p) {
			if !same(pre.Projections[p], post.Projections[p]) || !same(pre.Settlements[p], post.Settlements[p]) {
				return fmt.Errorf("pull request %d, which the write does not name, moved: %+v, %+v", p, post.Projections[p], post.Settlements[p])
			}
			continue
		}
		if err := derivedClass(post.Record, post.Projections[p]); err != nil {
			return fmt.Errorf("pull request %d: %w", p, err)
		}
		want := rearmed(pre.Settlements[p], pre.Projections[p], post.Projections[p], pre.LegacySettlements[p])
		if !same(post.Settlements[p], want) {
			return fmt.Errorf("pull request %d's settlement is %+v after its projection went from %+v to %+v, want %+v",
				p, post.Settlements[p], pre.Projections[p], post.Projections[p], want)
		}
	}
	return nil
}

// derivedClass checks the named run's own unmasked status, not its masked display, and no time while
// that run is unresolved.
func derivedClass(record modelRecord, projection modelProjection) error {
	named := notHeld()
	if record.Named > 0 {
		named = record.Runs[record.Named]
	}
	want := timeClassOf(named.Status)
	if named.Unresolved {
		want = timeAbsent
	}
	if projection.TimeClass != want {
		return fmt.Errorf("derived primary timeClass %d, want %d from named run %d status %d unresolved %t",
			projection.TimeClass, want, record.Named, named.Status, named.Unresolved)
	}
	return nil
}

// pullStep reports where post's projection of p is not projection, the other pull request's moved,
// or p's settlement is not pre's re-armed by the model's rule (rearm) or as it was.
func pullStep(pre, post modelState, p int64, projection modelProjection, rearm bool) error {
	for _, q := range modelPullRequests {
		want := pre.Projections[q]
		if q == p {
			want = projection
		}
		if !same(post.Projections[q], want) {
			return fmt.Errorf("pull request %d's projection is %+v, want %+v", q, post.Projections[q], want)
		}
		settlement := pre.Settlements[q]
		if q == p && rearm {
			settlement = rearmed(pre.Settlements[q], pre.Projections[q], projection, pre.LegacySettlements[q])
		}
		if !same(post.Settlements[q], settlement) {
			return fmt.Errorf("pull request %d's settlement is %+v, want %+v", q, post.Settlements[q], settlement)
		}
	}
	return nil
}

// summaryStep reports where post is not a summary pass's successor of pre in what the pass decides
// without evaluating its restore rules: GitHub, the reads and the build before's channel untouched,
// at most one emission for each pull request in pull request order, each the settlement that pull
// request's state publishes, with a claim only if the pass crashed, exact re-arms and reclaim-only
// effects, a crash enabled only where the raw pass changed, and commits within sequence/slot bounds.
func summaryStep(pre, post modelState, marked bool) error {
	events := pre.Events
	if !marked {
		if pre.Events.Crashes >= maxCrashes {
			return fmt.Errorf("crashBeforeSettlementMark is not enabled: crashes %d", pre.Events.Crashes)
		}
		events.Crashes++
	}
	if post.Events != events {
		return fmt.Errorf("the summary pass left the events %+v, want %+v", post.Events, events)
	}
	if err := framed(pre, post, "github", "reads", "legacySettlements"); err != nil {
		return err
	}
	if post.Seq < pre.Seq || post.Seq > maxSeq || len(post.Sender.Owed) > slots {
		return fmt.Errorf("the summary pass left the sequence %d after %d with %d revisions owed", post.Seq, pre.Seq, len(post.Sender.Owed))
	}
	if !same(post.Sender.Unmarked, pre.Sender.Unmarked) || !same(post.Sender.Published, pre.Sender.Published) {
		return fmt.Errorf("the summary pass moved the revision loop's sends: %+v", post.Sender)
	}
	emitted := map[int64]bool{}
	last := int64(0)
	for _, e := range post.SettlementEmissions {
		if !slices.Contains(modelPullRequests, e.Pull) || e.Pull <= last {
			return fmt.Errorf("the summary pass emitted %+v out of pull request order", post.SettlementEmissions)
		}
		last = e.Pull
		emitted[e.Pull] = true
		s := post.Settlements[e.Pull]
		if !same(s.Published, e.Published) || s.Claim.Present != !marked || s.Claim.Present && s.Claim.Gen != s.Generation {
			return fmt.Errorf("pull request %d's emission %+v is not its settlement %+v (mark %t)", e.Pull, e.Published, s, marked)
		}
		if e.Published.Generation < 1 || e.Published.Entry.ID == 0 {
			return fmt.Errorf("pull request %d emitted %+v, no generation or entry", e.Pull, e.Published)
		}
	}
	for _, p := range modelPullRequests {
		before, after := pre.Projections[p], post.Projections[p]
		s, l := pre.Settlements[p], pre.LegacySettlements[p]
		if !settles(before) || settled(s, l) {
			if emitted[p] || after != before || post.Settlements[p] != s {
				return fmt.Errorf("pull request %d changed during a skipped native pass", p)
			}
			continue
		}
		if after != before {
			if err := derivedClass(post.Record, after); err != nil {
				return fmt.Errorf("pull request %d native pass: %w", p, err)
			}
		}
		reclaim := s.Claim.Present && s.Claim.Gen < s.Generation
		renew := s.Claim.Present && s.Claim.Gen == s.Generation
		if reclaim {
			s.Generation++
			s.Claim = modelClaim{}
		}
		s = rearmed(s, before, after, l)
		changedHash := checkOf(before) != checkOf(after) || otherCheckOf(before) != otherCheckOf(after)
		refused := reclaim || renew && (changedHash || s.Generation != pre.Settlements[p].Generation) ||
			!pre.Settlements[p].Claim.Present && after != before
		if emitted[p] {
			if refused {
				return fmt.Errorf("pull request %d emitted on a reclaim or refused bridge pass", p)
			}
			entry := s.Entry
			if !renew {
				entry = modelEntry{ID: after.ID, Conclusion: groupOf(after)}
				for _, id := range []int64{after.ID, after.Other.ID} {
					run := post.Record.Runs[id]
					entry.Unresolved = entry.Unresolved || post.Record.Present && id > 0 && (run.Unresolved || run.Guard > 0)
				}
			}
			s.Entry = entry
			s.Published = modelPublished{Generation: s.Generation, Entry: entry}
			s.Claim = modelClaim{}
			if !marked {
				s.Claim = modelClaim{Present: true, Gen: s.Generation}
			}
			rank := 2 * entry.ID
			if entry.Conclusion == conclusionFailure {
				rank++
			}
			s.Top = max(s.Top, rank)
			// PR 2's bridge may change live evidence after PR 1 emitted. The actual Go envelope
			// and model's emission-time property check safety, not the final evidence here.
			s.PassSafe = post.Settlements[p].PassSafe
		} else if !refused && (renew || post.Seq == pre.Seq) {
			return fmt.Errorf("pull request %d omitted an authorized native-pass emission", p)
		}
		if post.Settlements[p] != s {
			return fmt.Errorf("pull request %d native pass left settlement %+v, want %+v", p, post.Settlements[p], s)
		}
	}
	if !marked {
		before := pre.normal()
		after := post.normal()
		raw := []string{"record", "seq", "reached", "sender", "projections", "settlements"}
		moved := false
		for _, name := range raw {
			moved = moved || !same(before.variable(name), after.variable(name))
		}
		if !moved {
			return fmt.Errorf("crashBeforeSettlementMark changed no raw protocol field of the pass")
		}
	}
	return nil
}

// checkScheduleStep reports where state i of a driver's trace does not make the call its parsed
// chain names: the driver's expectedCall must be the parser-known leaf with the arguments the chain's
// own expressions evaluated to, and the core's carrier that call; an `...Of` helper's read is the
// one read of its time the pre-state holds pending, which must exist and be unique.
func checkScheduleStep(d decodedTrace, i int) error {
	got := d.expected[i]
	post := d.states[i]
	if i == 0 {
		if !same(got, expectedCall{Leaf: "init", Observation: modelObservation{Status: statusAbsent}}) {
			return fmt.Errorf("the driver's init records %+v", got)
		}
		return nil
	}
	step := d.schedule.steps[i-1]
	want := expectedCall{Leaf: step.leaf, Observation: modelObservation{Status: statusAbsent}}
	for _, field := range step.fields {
		switch field {
		case "id":
			want.ID = got.ID
		case "p":
			want.P = got.P
		case "observation":
			want.Observation = got.Observation
		case "readTime":
			want.ReadTime = got.ReadTime
		}
	}
	if !same(got, want) {
		return fmt.Errorf("step %d (%s) records the driver call %+v; the parsed chain names %s with the fields %v", i, step.callee, got, step.leaf, step.fields)
	}
	call := idleCall(step.leaf)
	call.ID, call.P, call.Observation = got.ID, got.P, idleCall("").Observation
	if slices.Contains(step.fields, "observation") {
		call.Observation = got.Observation
	}
	if step.helper {
		var matches []modelRead
		for _, rd := range d.states[i-1].Reads.Pending {
			if rd.Time == got.ReadTime {
				matches = append(matches, rd)
			}
		}
		if len(matches) != 1 {
			return fmt.Errorf("step %d (%s(%d)) finds %d pending reads of time %d, want exactly one: %+v", i, step.callee, got.ReadTime, len(matches), got.ReadTime, d.states[i-1].Reads.Pending)
		}
		call.Read = matches[0]
	}
	if !same(post.MBTStep, call) {
		return fmt.Errorf("step %d (%s) records the carrier %+v; the chain's call is %+v", i, step.callee, post.MBTStep, call)
	}
	return nil
}
