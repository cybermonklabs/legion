package independent

import (
	"encoding/json"
	"math"
	"slices"
	"strings"
	"time"
)

// rules.go is the reading of R1 itself: every issue the project has Legion phase work for, open
// or closed, with its hours by phase, its work time, its review rounds, whether it is its tree's
// root and which tree it is in, and beside them the hours on the bar of each role its plan
// defines that it stood at a step of, which dispatch://INFRA-5577's R2 has this reading follow.
//
// The words each rule is read from are quoted above it. Where R1 names a thing the Legion
// requirements define elsewhere — what a phase is, when an hour counts as waiting on a person,
// what the queue is — the quoted words are those requirements', and the reading of them is this
// file's own.

const (
	phaseAdmitted         = "admitted"
	phaseAwaitingPerson   = "awaiting_person"
	phaseAwaitingChildren = "awaiting_children"
	phasePlanning         = "planning"
	phaseImplementing     = "implementing"
	phaseTesting          = "testing"
	phaseReviewing        = "reviewing"
	phaseStep             = "step"
	phaseAccepting        = "accepting"
	phaseRetro            = "retro"
	phaseMerging          = "merging"
	phaseVerifying        = "verifying"
	phaseAwaitingMerge    = "awaiting_merge"
	phaseHeld             = "held"
)

const (
	phaseDesign = "design"
	phaseQueued = "queued"
)

const phaseDone = "done"

const (
	statusTriage = "triage"
	statusDone   = "done"
)

const (
	fieldPhase     = "phase"
	fieldSlot      = "slot"
	fieldWaitingOn = "waiting_on"
	fieldTree      = "tree"
	fieldStepRole  = "step_role"
)

var parkedStatuses = []string{"backlog", "icebox"}

const (
	partPerson = "awaiting_person"
	partOther  = "other"
)

// parts is "hours by phase": one part per column of the board, each holding the daemon's phases
// that fall in it, and `other` for an hour of the work time in a phase no column names. Retro has a
// column of its own, merging holds merging and awaiting merge alone (dispatch://INFRA-1077's
// b74df7a79b), `verifying` has a column of its own after merging for a merged issue whose close
// waits for its checks, `awaiting_children` has a column of its own for a parent waiting on its
// open children (dispatch://INFRA-3320), and `step` has a column of its own between reviewing and
// accepting for an issue at a step of a role the issue's plan defines, giving the board fourteen
// columns. Such a step is a phase the daemon reports, so an hour at it is the step's and never
// `other`, of whichever type the deployment gave the step: neither testing nor reviewing holds it.
// Any hour of `awaiting_children` while a child is working is already removed with the root's child
// wait, so that part holds the rest.
var parts = []struct {
	id     string
	phases []string
}{
	{"design", []string{phaseDesign}},
	{"planning", []string{phasePlanning}},
	{"implementing", []string{phaseImplementing}},
	{"testing", []string{phaseTesting}},
	{"reviewing", []string{phaseReviewing}},
	{"step", []string{phaseStep}},
	{"accepting", []string{phaseAccepting}},
	{"retro", []string{phaseRetro}},
	{"merging", []string{phaseMerging, phaseAwaitingMerge}},
	{"verifying", []string{phaseVerifying}},
	{"awaiting_children", []string{phaseAwaitingChildren}},
	{partPerson, []string{phaseAwaitingPerson}},
	{"held", []string{phaseHeld}},
}

// childWorkingPhases are the phases "from planning to awaiting merge": a root with a child in
// one of them is waiting on that child. `step` is one of them: a role the issue's plan defines
// works the child there, at a place among its task's steps. `awaiting_children` is one of them
// too: a child enters it while waiting on children of its own that are still at work, so its root
// waits on it. `verifying` is none of them, as `held` is none: nothing of a merged child that
// waits for its checks is at work, so those hours are its own, under its own part.
var childWorkingPhases = []string{
	phasePlanning, phaseImplementing, phaseTesting, phaseReviewing, phaseStep, phaseAccepting,
	phaseRetro, phaseMerging, phaseAwaitingMerge, phaseAwaitingChildren,
}

type phaseSpan struct {
	phase   string
	role    string
	stretch span
}

type timeline struct {
	spans         []phaseSpan
	firstObserved int
}

type reading struct {
	population *population
	roots      map[string]string
	children   map[string][]string
	timelines  map[string]timeline
	worked     map[string][]span
	slots      map[string][]span
}

func newReading(held *population) *reading {
	r := &reading{
		population: held,
		roots:      map[string]string{},
		children:   map[string][]string{},
		timelines:  map[string]timeline{},
		worked:     map[string][]span{},
		slots:      map[string][]span{},
	}
	for _, key := range held.keys {
		if root := r.rootOf(key); root != key {
			r.children[root] = append(r.children[root], key)
		}
	}
	r.keepTreeAsks()
	return r
}

func (r *reading) factsOf(key string) Facts {
	// "Work time to merge: hours from the issue's first worker event to its close, minus any
	// time in `backlog` or `icebox` and any time back in the queue after it", and since
	// dispatch://INFRA-1077's 9f994275a7 minus any hour out of the workflow before the close
	// too. The stretches it leaves are the hours shared out by phase: "an hour that work time
	// leaves out is on no bar of phase time", and the queue is on none either.
	bars := r.workedOf(key)
	return Facts{
		PhaseHours:   r.phaseHours(key, bars),
		WorkHours:    rounded(hoursOf(total(bars))),
		ReviewRounds: r.reviewRounds(key),
		Root:         r.rootOf(key) == key,
		Tree:         r.rootOf(key),
		StepBars:     r.stepBars(key, bars),
	}
}

func (r *reading) phaseHours(key string, bars []span) map[string]float64 {
	rest := bars
	spent := map[string]time.Duration{}
	take := func(id string, claim []span) {
		taken := intersect(rest, claim)
		spent[id] += total(taken)
		rest = subtract(rest, taken)
	}
	take(partPerson, r.personStretches(key))
	rest = subtract(rest, r.childrenStretches(key))
	for _, part := range parts {
		take(part.id, phaseStretches(r.timelineOf(key).spans, part.phases...))
	}
	spent[partOther] += total(rest)
	hours := map[string]float64{}
	for id, covered := range spent {
		if measured := rounded(hoursOf(covered)); measured > 0 {
			hours[id] = measured
		}
	}
	return hours
}

// stepBars is the hours on the bar of each role an issue's plan defines that the issue stood at a
// step of, by role: a step of such a role and its runs "give that role a bar of its own"
// (dispatch://INFRA-5577's spec, R2). A bar holds every hour of the work time its phase holds,
// whatever else held the issue through it, so the bar of such a role is the work time the issue
// stood at that role's step, a person's turns and the children's work that phaseHours takes first
// among it. A role whose bar holds no measured time is left out, as a part with none is.
func (r *reading) stepBars(key string, worked []span) map[string]float64 {
	stood := map[string][]span{}
	for _, one := range r.timelineOf(key).spans {
		if one.phase == phaseStep {
			stood[one.role] = append(stood[one.role], one.stretch)
		}
	}
	bars := map[string]float64{}
	for role, stretches := range stood {
		if measured := rounded(hoursOf(total(intersect(stretches, worked)))); measured > 0 {
			bars[role] = measured
		}
	}
	return bars
}

func (r *reading) personStretches(key string) []span {
	held := r.population.issues[key]
	root := r.population.issues[r.rootOf(key)]
	if root == nil {
		root = held
	}
	stretches := markStretches(phaseMarks(root.observed[fieldPhase]), root.end(r.population.window),
		func(value string) bool { return jsonString(value) == phaseAwaitingPerson })
	answered := answeredAts(root)
	for _, turn := range held.askTurns {
		if at, found := firstWithin(answered, turn); found {
			turn.to = at
		}
		stretches = append(stretches, turn)
	}
	return stretches
}

func (r *reading) childrenStretches(key string) []span {
	if r.rootOf(key) != key {
		return nil
	}
	var stretches []span
	for _, child := range r.children[key] {
		working := phaseStretches(r.timelineOf(child).spans, childWorkingPhases...)
		stretches = append(stretches, intersect(working, r.workedOf(child))...)
	}
	return stretches
}

// reviewRounds is "entries into `reviewing`, or into status `needs_review` before observations":
// the entries into `needs_review` of the statuses written before the sampler's part of the
// timeline begins, and the entries into reviewing of that part, a reviewing stretch the sampler
// first saw being no new entry where the event log's part ends in reviewing too (dispatch://
// INFRA-1077's spec, "Statuses before observations", as the base settled it in 8beac41a07).
func (r *reading) reviewRounds(key string) int {
	drawn := r.timelineOf(key)
	statuses := r.population.issues[key].statusMarks
	if drawn.firstObserved < len(drawn.spans) {
		from := drawn.spans[drawn.firstObserved].stretch.from
		if cut := slices.IndexFunc(statuses, func(recorded mark) bool { return !recorded.at.Before(from) }); cut >= 0 {
			statuses = statuses[:cut]
		}
	}
	rounds := statusEntries(statuses, "needs_review")
	for index := drawn.firstObserved; index < len(drawn.spans); index++ {
		if drawn.spans[index].phase == phaseReviewing && (index == 0 || drawn.spans[index-1].phase != phaseReviewing) {
			rounds++
		}
	}
	return rounds
}

func (r *reading) workedOf(key string) []span {
	if held, measured := r.worked[key]; measured {
		return held
	}
	var worked []span
	held := r.population.issues[key]
	if at, works := r.firstWork(key); works {
		end := held.end(r.population.window)
		life := []span{{from: at, to: end}}
		parked := markStretches(held.statusMarks, end, func(value string) bool {
			return slices.Contains(parkedStatuses, value)
		})
		queued := phaseStretches(r.timelineOf(key).spans, phaseQueued)
		worked = subtract(subtract(subtract(life, parked), queued), r.outOfWorkflow(key))
	}
	r.worked[key] = worked
	return worked
}

// outOfWorkflow is when the issue was out of the workflow before its close, which the work time
// leaves out as it leaves out a park, so no part holds it (dispatch://INFRA-1077's spec version 50,
// "Out of the workflow before the close", 9f994275a7): "With observations, that is every stretch
// whose observed phase is `done` before the close ... Before observations, it is the stretch from
// an `issue.closed` that a reopen follows, or from a `triage` status write, to the next status
// write." The sampler's part of the timeline gives the first, and the statuses its event log's
// part covers give the second. The close is the issue's last move to `done`, so the `done` its
// status history ends with, and any snapshot of it after, is the close and no stretch.
func (r *reading) outOfWorkflow(key string) []span {
	held := r.population.issues[key]
	end := held.end(r.population.window)
	drawn := r.timelineOf(key)
	sampledFrom := end
	if drawn.firstObserved < len(drawn.spans) {
		sampledFrom = drawn.spans[drawn.firstObserved].stretch.from
	}
	out := phaseStretches(drawn.spans[drawn.firstObserved:], phaseDone)
	statuses := held.statusMarks
	closing := len(statuses)
	for closing > 0 && statuses[closing-1].value == statusDone {
		closing--
	}
	until := end
	if closing < len(statuses) {
		until = statuses[closing].at
	}
	logged := markStretches(statuses[:closing], until, func(value string) bool {
		return value == statusTriage || value == statusDone
	})
	return normalize(append(out, intersect(logged, []span{{to: sampledFrom}})...))
}

func (r *reading) firstWork(key string) (time.Time, bool) {
	held := r.population.issues[key]
	var first time.Time
	for _, at := range held.firstRoleEvent {
		if first.IsZero() || at.Before(first) {
			first = at
		}
	}
	if !first.IsZero() {
		return first, true
	}
	for _, handed := range held.handoffs {
		if first.IsZero() || handed.at.Before(first) {
			first = handed.at
		}
	}
	return first, !first.IsZero()
}

func (r *reading) timelineOf(key string) timeline {
	if held, drawn := r.timelines[key]; drawn {
		return held
	}
	end := r.population.issues[key].end(r.population.window)
	observed := r.observedPhases(key)
	steps := phaseSteps(r.logMarks(key))
	until := end
	if len(observed) > 0 {
		until = observed[0].stretch.from
		if cut := slices.IndexFunc(steps, func(step logMark) bool { return !step.at.Before(until) }); cut >= 0 {
			steps = steps[:cut]
		}
	}
	if at, works := r.firstWork(key); works {
		switch {
		case len(steps) > 0 && at.Before(steps[0].at):
			steps[0].at = at
		case len(steps) == 0 && len(observed) > 0 && at.Before(observed[0].stretch.from):
			observed[0].stretch.from = at
		}
	}
	logged := loggedPhases(steps, until)
	drawn := timeline{spans: append(logged, observed...), firstObserved: len(logged)}
	r.timelines[key] = drawn
	return drawn
}

func (r *reading) observedPhases(key string) []phaseSpan {
	held := r.population.issues[key]
	marks := phaseMarks(held.observed[fieldPhase])
	if len(marks) == 0 {
		return nil
	}
	end := held.end(r.population.window)
	slots := r.slotStretches(key)
	var drawn []phaseSpan
	for index, recorded := range marks {
		phase := jsonString(recorded.value)
		stretch := span{from: recorded.at, to: end}
		if index+1 < len(marks) {
			stretch.to = marks[index+1].at
		}
		if stretch.length() == 0 {
			continue
		}
		if phase == phaseStep {
			drawn = append(drawn, stepRoles(held.observed[fieldStepRole], stretch)...)
			continue
		}
		if phase != phaseAdmitted {
			drawn = append(drawn, phaseSpan{phase: phase, stretch: stretch})
			continue
		}
		holding := intersect([]span{stretch}, slots)
		for _, designing := range holding {
			drawn = append(drawn, phaseSpan{phase: phaseDesign, stretch: designing})
		}
		for _, waiting := range subtract([]span{stretch}, holding) {
			drawn = append(drawn, phaseSpan{phase: phaseQueued, stretch: waiting})
		}
	}
	slices.SortFunc(drawn, func(a, b phaseSpan) int { return a.stretch.from.Compare(b.stretch.from) })
	return drawn
}

func stepRoles(marks []mark, stretch span) []phaseSpan {
	role := ""
	var cut []phaseSpan
	for _, recorded := range marks {
		named := jsonString(recorded.value)
		switch {
		case !recorded.at.After(stretch.from):
			role = named
			continue
		case !recorded.at.Before(stretch.to):
			return append(cut, phaseSpan{phase: phaseStep, role: role, stretch: stretch})
		case named == "":
			continue
		case role == "" && len(cut) == 0:
			role = named
			continue
		case named != role:
			cut = append(cut, phaseSpan{phase: phaseStep, role: role, stretch: span{from: stretch.from, to: recorded.at}})
			stretch.from, role = recorded.at, named
		}
	}
	return append(cut, phaseSpan{phase: phaseStep, role: role, stretch: stretch})
}

func phaseMarks(marks []mark) []mark {
	var named []mark
	for _, recorded := range marks {
		if jsonString(recorded.value) != "" {
			named = append(named, recorded)
		}
	}
	return named
}

// slotStretches is when the issue held an admission slot of its own, from the slot the sampler
// recorded of it. A row naming a slot holds it, and a row that names none releases it in a read
// that still carries the issue. A read that no longer carries the issue writes `null` for every
// field of it at one moment, its phase among them, so a `null` slot row beside a `null` phase row
// is the daemon dropping the issue, not the issue giving its slot up: the slot is held on through
// it, to the first read that carries the issue again, its next row that names a phase, which
// releases the slot unless the same read names one (dispatch://INFRA-1077's e2a409a4f5, "an issue
// the daemon drops keeps the slot it held").
//
// It is measured once per issue and kept, as the timeline and the work time are: two rules read
// it.
func (r *reading) slotStretches(key string) []span {
	if kept, measured := r.slots[key]; measured {
		return kept
	}
	held := r.population.issues[key]
	type read struct{ slot, phase *mark }
	reads := map[int64]*read{}
	var moments []time.Time
	readAt := func(at time.Time) *read {
		if found, seen := reads[at.UnixNano()]; seen {
			return found
		}
		fresh := &read{}
		reads[at.UnixNano()] = fresh
		moments = append(moments, at)
		return fresh
	}
	for index := range held.observed[fieldSlot] {
		readAt(held.observed[fieldSlot][index].at).slot = &held.observed[fieldSlot][index]
	}
	for index := range held.observed[fieldPhase] {
		readAt(held.observed[fieldPhase][index].at).phase = &held.observed[fieldPhase][index]
	}
	slices.SortFunc(moments, time.Time.Compare)
	var stretches []span
	var from time.Time
	holding, gone := false, false
	for _, at := range moments {
		one := reads[at.UnixNano()]
		drops := one.phase != nil && jsonString(one.phase.value) == ""
		holds := holding
		switch {
		case one.slot != nil && one.slot.value != "" && one.slot.value != "null":
			holds = true
		case one.slot != nil && !drops:
			holds = false
		case one.slot == nil && one.phase != nil && !drops && gone:
			holds = false
		}
		if one.phase != nil {
			gone = drops
		}
		if holds && !holding {
			from = at
		}
		if !holds && holding {
			stretches = append(stretches, span{from: from, to: at})
		}
		holding = holds
	}
	if holding {
		stretches = append(stretches, span{from: from, to: held.end(r.population.window)})
	}
	r.slots[key] = normalize(stretches)
	return r.slots[key]
}

const (
	fromRole = iota
	fromHandoff
	fromStatus
	fromRunEnd
	fromRunStart
)

type logMark struct {
	at     time.Time
	source int
	phase  string
	role   string
	rank   int
}

// rolePhase is the phase each role's first event on the issue starts, until the issue is first
// sent back (phaseSteps). The merger's first event starts merging: retro is the implementer's,
// and the event log tells it from merging by the `retro` status the workflow writes as retro
// starts (statusPhase; the base's rule since 8beac41a07). The architect is not here: its design
// phase may open at the issue's first slot instead (logMarks). Nor is a role the issue's plan
// defines: the run of its step starts the step, and names the step's role (logMarks).
var rolePhase = map[string]string{
	"planner":     phasePlanning,
	"implementer": phaseImplementing,
	"tester":      phaseTesting,
	"reviewer":    phaseReviewing,
	"merger":      phaseMerging,
}

var handoffEnds = map[string]string{
	"plan":      phasePlanning,
	"implement": phaseImplementing,
	"test":      phaseTesting,
	"review":    phaseReviewing,
}

func handoffStart(line []string, word string) (string, bool) {
	ends, known := handoffEnds[word]
	at := slices.Index(line, ends)
	if !known || at < 0 || at+1 >= len(line) || line[at+1] == phaseStep {
		return "", false
	}
	return line[at+1], true
}

var phaseOrder = []string{
	phaseDesign, phasePlanning, phaseImplementing, phaseTesting, phaseReviewing,
	phaseAccepting, phaseRetro, phaseMerging,
}

var stepPhase = map[string]string{
	"planner":     phasePlanning,
	"implementer": phaseImplementing,
	"tester":      phaseTesting,
	"reviewer":    phaseReviewing,
	"acceptance":  phaseAccepting,
}

var legionRoles = []string{"architect", "planner", "implementer", "tester", "reviewer", "merger", "acceptance"}

func legionRole(role string) bool {
	return slices.Contains(legionRoles, role)
}

func planLine(steps []string) []string {
	if len(steps) == 0 {
		return nil
	}
	line := make([]string, 0, len(steps)+3)
	line = append(line, phaseDesign)
	for _, word := range steps {
		for step := range strings.SplitSeq(word, stepJoin) {
			role, _, _ := strings.Cut(step, ":")
			phase, names := stepPhase[role]
			switch {
			case !names && legionRole(role):
				return nil
			case !names:
				phase = phaseStep
			}
			line = append(line, phase)
		}
	}
	line = append(line, phaseRetro, phaseMerging)
	if slices.Equal(line, phaseOrder) {
		return nil
	}
	return line
}

const stepJoin = "+"

func (i *issue) lineAt(at time.Time) []string {
	if len(i.plans) == 0 {
		return phaseOrder
	}
	inForce := i.plans[0]
	for _, later := range i.plans[1:] {
		if later.made.After(at) {
			break
		}
		inForce = later
	}
	if inForce.line == nil {
		return phaseOrder
	}
	return inForce.line
}

// otherSteps is whether the reading reads the issue by a plan whose steps are not the default
// steps: a version of its plan puts the phases on a line of its own (planLine).
func (i *issue) otherSteps() bool {
	return slices.ContainsFunc(i.plans, func(version plan) bool { return version.line != nil })
}

func loggedPhases(steps []logMark, until time.Time) []phaseSpan {
	drawn := make([]phaseSpan, 0, len(steps))
	for index, step := range steps {
		stretch := span{from: step.at, to: until}
		if index+1 < len(steps) && steps[index+1].at.Before(until) {
			stretch.to = steps[index+1].at
		}
		if stretch.length() <= 0 {
			continue
		}
		drawn = append(drawn, phaseSpan{phase: step.phase, role: step.role, stretch: stretch})
	}
	return drawn
}

func (r *reading) logMarks(key string) []logMark {
	held := r.population.issues[key]
	var marks []logMark
	add := func(at time.Time, source int, line []string, phase, role string) {
		marks = append(marks, logMark{at: at, source: source, phase: phase, role: role, rank: slices.Index(line, phase)})
	}
	for role, at := range held.firstRoleEvent {
		if phase, works := rolePhase[role]; works {
			add(at, fromRole, held.lineAt(at), phase, "")
		}
	}
	if at, designed := held.firstRoleEvent["architect"]; designed {
		if slots := r.slotStretches(key); len(slots) > 0 && slots[0].from.Before(at) {
			at = slots[0].from
		}
		add(at, fromRole, held.lineAt(at), phaseDesign, "")
	}
	for _, handed := range held.handoffs {
		line := held.lineAt(handed.at)
		if phase, starts := handoffStart(line, handed.phase); starts {
			add(handed.at, fromHandoff, line, phase, "")
		}
	}
	previous := ""
	for _, recorded := range held.statusMarks {
		if recorded.value == previous {
			continue
		}
		line := held.lineAt(recorded.at)
		if phase, names := statusPhase(previous, recorded.value, line); names && !held.stepStatus(recorded) {
			add(recorded.at, fromStatus, line, phase, "")
		}
		previous = recorded.value
	}
	// A step of a role the issue's plan defines "names the phase `step` in the plan's order, and its
	// runs ... mark the timeline, count as moments of work, make a send-back where a run returned"
	// (dispatch://INFRA-5577's spec, R2): a run starts its role's step at its start, and a run that
	// failed and returned its task sends the issue back to implementing at its end. No handoff says
	// either, and no status does: the workflow writes `in_progress` as such a step starts, as it
	// does for implementing, and the run's moments tell that status from a send-back (stepStatus).
	for _, ran := range held.runs {
		add(ran.start, fromRunStart, held.lineAt(ran.start), phaseStep, ran.role)
		if ran.returned && ran.end != nil {
			add(*ran.end, fromRunEnd, held.lineAt(*ran.end), phaseImplementing, "")
		}
	}
	slices.SortFunc(marks, func(a, b logMark) int {
		if at := a.at.Compare(b.at); at != 0 {
			return at
		}
		if source := a.source - b.source; source != 0 {
			return source
		}
		return a.rank - b.rank
	})
	return marks
}

func phaseSteps(marks []logMark) []logMark {
	var steps []logMark
	reached := -1
	sentBack := false
	for _, one := range marks {
		rank := one.rank
		if one.source == fromRole && (sentBack || rank <= reached) {
			continue
		}
		if one.source == fromRunEnd || (one.source == fromStatus && one.phase == phaseImplementing) {
			sentBack = true
		}
		reached = max(reached, rank)
		last := len(steps) - 1
		if last >= 0 && steps[last].phase == one.phase && steps[last].role == one.role {
			continue
		}
		if last >= 0 && steps[last].at.Equal(one.at) {
			steps[last].phase, steps[last].role = one.phase, one.role
			if last > 0 && steps[last-1].phase == one.phase && steps[last-1].role == one.role {
				steps = steps[:last]
			}
			continue
		}
		steps = append(steps, one)
	}
	return steps
}

func statusPhase(previous, status string, line []string) (string, bool) {
	switch status {
	case "testing":
		return phaseTesting, true
	case "needs_review":
		for _, phase := range line {
			if phase == phaseReviewing || phase == phaseAccepting {
				return phase, true
			}
		}
		return phaseReviewing, true
	case "retro":
		return phaseRetro, true
	case "in_progress":
		if slices.Contains([]string{"testing", "needs_review", "retro"}, previous) {
			return phaseImplementing, true
		}
		return "", false
	}
	return "", false
}

func (i *issue) stepStatus(recorded mark) bool {
	if recorded.value != "in_progress" {
		return false
	}
	return slices.ContainsFunc(i.runs, func(ran stepRun) bool {
		return !recorded.at.Before(ran.start) && (ran.end == nil || !recorded.at.After(*ran.end))
	})
}

func statusEntries(marks []mark, status string) int {
	entries := 0
	for index, recorded := range marks {
		if recorded.value == status && (index == 0 || marks[index-1].value != status) {
			entries++
		}
	}
	return entries
}

func (r *reading) rootOf(key string) string {
	if root, walked := r.roots[key]; walked {
		return root
	}
	root := r.walkToRoot(key)
	r.roots[key] = root
	return root
}

func (r *reading) walkToRoot(key string) string {
	climbed := map[string]bool{}
	at := key
	for !climbed[at] {
		climbed[at] = true
		held := r.population.issues[at]
		if held == nil {
			return at
		}
		if held.tree != "" {
			if held.tree == at || climbed[held.tree] {
				return held.tree
			}
			at = held.tree
			continue
		}
		if held.parent == "" {
			return at
		}
		above := r.population.issues[held.parent]
		if above == nil || !isLegionIssue(above) {
			return at
		}
		at = held.parent
	}
	return at
}

func isLegionIssue(held *issue) bool {
	return held.reported || held.worked()
}

func (r *reading) keepTreeAsks() {
	for _, turn := range r.population.asks {
		held := r.population.issues[turn.on]
		if held == nil || turn.by == "" || r.rootOf(turn.on) != r.rootOf(turn.by) {
			continue
		}
		held.askTurns = append(held.askTurns, turn.stretch)
	}
	for _, key := range r.population.keys {
		slices.SortFunc(r.population.issues[key].askTurns, func(a, b span) int {
			return a.from.Compare(b.from)
		})
	}
}

func answeredAts(held *issue) []time.Time {
	var answered []time.Time
	for _, recorded := range held.observed[fieldWaitingOn] {
		at, named := answeredAt(recorded.value)
		if !named {
			continue
		}
		answered = append(answered, at)
	}
	slices.SortFunc(answered, func(a, b time.Time) int { return a.Compare(b) })
	return answered
}

func answeredAt(value string) (time.Time, bool) {
	var wait struct {
		AnsweredAt string `json:"answeredAt"`
	}
	if err := json.Unmarshal([]byte(value), &wait); err != nil || wait.AnsweredAt == "" {
		return time.Time{}, false
	}
	at, err := time.Parse(time.RFC3339, wait.AnsweredAt)
	if err != nil {
		return time.Time{}, false
	}
	return at, true
}

func firstWithin(moments []time.Time, stretch span) (time.Time, bool) {
	for _, at := range moments {
		if at.After(stretch.from) && at.Before(stretch.to) {
			return at, true
		}
	}
	return time.Time{}, false
}

func phaseStretches(drawn []phaseSpan, phases ...string) []span {
	var stretches []span
	for _, one := range drawn {
		if slices.Contains(phases, one.phase) {
			stretches = append(stretches, one.stretch)
		}
	}
	return normalize(stretches)
}

func rounded(hours float64) float64 {
	return math.Round(hours*1e4) / 1e4
}
