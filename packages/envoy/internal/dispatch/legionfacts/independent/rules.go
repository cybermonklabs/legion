package independent

import (
	"encoding/json"
	"math"
	"slices"
	"strings"
	"time"
)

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
