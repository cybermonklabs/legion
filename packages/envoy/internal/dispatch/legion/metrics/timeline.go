package metrics

import (
	"iter"
	"slices"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/legion"
)

// Span is the half-open interval [From, To). Every rule here is written over spans rather than
// over clock hours: "each hour of a phase" is the hour as a measure, so a segment that holds for
// ten minutes claims ten minutes.
type Span struct {
	From time.Time
	To   time.Time
}

// Duration is the span's length, zero for an empty or inverted one.
func (s Span) Duration() time.Duration {
	if !s.To.After(s.From) {
		return 0
	}
	return s.To.Sub(s.From)
}

const (
	phaseQueued = "queued"
	phaseDesign = "design"
)

var childWorkingPhases = []string{
	legion.PhasePlanning, legion.PhaseImplementing, legion.PhaseTesting, legion.PhaseReviewing, legion.PhaseStep,
	legion.PhaseAccepting, legion.PhaseRetro, legion.PhaseMerging, legion.PhaseAwaitingMerge,
	legion.PhaseAwaitingChildren,
}

var parkedStatuses = []string{"backlog", "icebox"}

const (
	statusImplementing = "in_progress"
	statusTesting      = "testing"
	statusNeedsReview  = "needs_review"
	statusRetro        = "retro"
)

const (
	statusTriage = "triage"
	statusDone   = "done"
)

var sentBackStatuses = []string{statusTesting, statusNeedsReview, statusRetro}

var phaseOrder = []string{
	phaseDesign, legion.PhasePlanning, legion.PhaseImplementing, legion.PhaseTesting,
	legion.PhaseReviewing, legion.PhaseAccepting, legion.PhaseRetro, legion.PhaseMerging,
}

var stepPhase = map[string]string{
	"planner":     legion.PhasePlanning,
	"implementer": legion.PhaseImplementing,
	"tester":      legion.PhaseTesting,
	"reviewer":    legion.PhaseReviewing,
	"acceptance":  legion.PhaseAccepting,
}

func (i *Issue) phaseLine(at time.Time) []string {
	if len(i.Plans) == 0 {
		return phaseOrder
	}
	plan := i.Plans[0]
	for _, run := range i.Plans[1:] {
		if run.Made.After(at) {
			break
		}
		plan = run
	}
	if len(plan.Steps) == 0 {
		return phaseOrder
	}
	line := make([]string, 0, len(plan.Steps)+3)
	line = append(line, phaseDesign)
	for _, step := range plan.Steps {
		phase, placed := stepPhase[step]
		switch {
		case !placed && ownRole(step):
			return phaseOrder
		case !placed:
			phase = legion.PhaseStep
		}
		line = append(line, phase)
	}
	return append(line, legion.PhaseRetro, legion.PhaseMerging)
}

var rolePhase = map[string]string{
	"architect":   phaseDesign,
	"planner":     legion.PhasePlanning,
	"implementer": legion.PhaseImplementing,
	"tester":      legion.PhaseTesting,
	"reviewer":    legion.PhaseReviewing,
	"merger":      legion.PhaseMerging,
}

func ownRole(role string) bool {
	_, own := rolePhase[role]
	return own || role == "acceptance"
}

var handoffPhase = map[string]string{
	"plan":      legion.PhasePlanning,
	"implement": legion.PhaseImplementing,
	"test":      legion.PhaseTesting,
	"review":    legion.PhaseReviewing,
}

func handoffStart(line []string, word string) (string, bool) {
	ends, known := handoffPhase[word]
	at := slices.Index(line, ends)
	if !known || at < 0 || at+1 >= len(line) || line[at+1] == legion.PhaseStep {
		return "", false
	}
	return line[at+1], true
}

// PhaseSpan is one stretch of one phase. Role is the role of the step a `step` span is of, a role
// the issue's plan defines, whose bar holds its hours (barsOf); "" for every other phase, whose
// role the phase itself names.
type PhaseSpan struct {
	Phase string
	Role  string
	Span  Span
}

// Phases is the issue's phase timeline and the index of the first of its spans Dispatch
// observed, which is the timeline's length for an issue Dispatch never observed.
//
// The event log draws the timeline up to the issue's first observed phase, and the daemon's own
// observations draw it from there on: "An issue in flight when its first observation is stored
// takes its phases from observations only from that observation on. Its hours before it come
// from these status rules, so they keep the phases its events mark rather than all falling on
// the first phase the sampler saw" (the spec's "Statuses before observations"). So an issue
// Dispatch observed before any mark of the event log is its observations' whole, and one it never
// observed is the event log's whole (appendStepSpans, the spec's "Phase boundaries before
// observations").
//
// Before observations, the event log's statuses also say where the issue was out of the workflow
// (outOfWorkflowByStatus), and those stretches are laid over its steps as `done`, the phase the
// daemon reports for such an hour, so the two timelines name it alike and the work time and the
// bars read it off either one the same way (outOfWorkflowSpans). The steps run on beneath a
// stretch, as they run on beneath a park: after it the phase is the reopen's own where its status
// marks one ("the reopen's status sets the phase from then", the spec's "The close"), and where it
// marks none, a `todo` or an admission's `in_progress`, the phase the issue had before the stretch.
//
// Where the observations take over is the answer's second half because the rules that read a
// phase before observations — metric 3's review rounds, its send-backs and the first review its
// hours are counted from — read the status history up to that moment. An issue whose only
// observation is the mark Dispatch's first whole read left after it closed has no observed hour
// of its own life: the stretch that mark opens lies after the close, so sampledPhases clips it
// to nothing, and the whole of its life is before observations.
func (p *Population) Phases(issue *Issue) ([]PhaseSpan, int) {
	until := p.issueEnd(issue)
	steps := phaseSteps(p.fallbackMarks(issue))
	observed := p.sampledPhases(issue)
	if len(observed) > 0 {
		until = observed[0].Span.From
		if cut := slices.IndexFunc(steps, func(step phaseMark) bool { return !step.at.Before(until) }); cut >= 0 {
			steps = steps[:cut]
		}
	}
	if at, worked := firstWorkerEvent(issue); worked {
		switch {
		case len(steps) > 0:
			if at.Before(steps[0].at) {
				steps[0].at = at
			}
		case len(observed) > 0:
			if at.Before(observed[0].Span.From) {
				observed[0].Span.From = at
			}
		}
	}
	timeline := appendStepSpans(make([]PhaseSpan, 0, len(steps)+len(observed)), steps, until)
	if out := p.outOfWorkflowByStatus(issue); len(out) > 0 {
		timeline = layOutOfWorkflow(timeline, out)
	}
	firstObserved := len(timeline)
	return append(timeline, observed...), firstObserved
}

func layOutOfWorkflow(timeline []PhaseSpan, out []Span) []PhaseSpan {
	laid := make([]PhaseSpan, 0, cap(timeline)+2*len(out))
	for _, step := range timeline {
		for _, kept := range subtract([]Span{step.Span}, out) {
			laid = append(laid, PhaseSpan{Phase: step.Phase, Role: step.Role, Span: kept})
		}
		for _, left := range intersect([]Span{step.Span}, out) {
			laid = append(laid, PhaseSpan{Phase: legion.PhaseDone, Span: left})
		}
	}
	slices.SortFunc(laid, func(a, b PhaseSpan) int { return a.Span.From.Compare(b.Span.From) })
	return laid
}

func (p *Population) sampledPhases(issue *Issue) []PhaseSpan {
	end := p.issueEnd(issue)
	var (
		timeline  []PhaseSpan
		slots     []Span
		readSlots bool
	)
	for stretch := range p.phaseStretches(issue) {
		if stretch.Span.Duration() == 0 {
			continue
		}
		switch stretch.Phase {
		case legion.PhaseStep:
			timeline = append(timeline, stepRoleSpans(issue, stretch.Span)...)
			continue
		case legion.PhaseAdmitted:
		default:
			timeline = append(timeline, stretch)
			continue
		}
		if !readSlots {
			slots = p.slotSpans(issue, end)
			readSlots = true
		}
		held := intersect([]Span{stretch.Span}, slots)
		for _, holding := range held {
			timeline = append(timeline, PhaseSpan{Phase: phaseDesign, Span: holding})
		}
		for _, waiting := range subtract([]Span{stretch.Span}, held) {
			timeline = append(timeline, PhaseSpan{Phase: phaseQueued, Span: waiting})
		}
	}
	slices.SortFunc(timeline, func(a, b PhaseSpan) int { return a.Span.From.Compare(b.Span.From) })
	return timeline
}

func stepRoleSpans(issue *Issue, span Span) []PhaseSpan {
	role := ""
	var cuts []PhaseSpan
	for _, mark := range issue.Observed[legion.FieldStepRole] {
		named := legion.JSONString([]byte(mark.Value))
		if !mark.At.After(span.From) {
			role = named
			continue
		}
		if !mark.At.Before(span.To) {
			break
		}
		if named == "" {
			continue
		}
		if role == "" && len(cuts) == 0 {
			role = named
			continue
		}
		if named != role {
			cuts = append(cuts, PhaseSpan{Phase: legion.PhaseStep, Role: role, Span: Span{From: span.From, To: mark.At}})
			span.From, role = mark.At, named
		}
	}
	return append(cuts, PhaseSpan{Phase: legion.PhaseStep, Role: role, Span: span})
}

func (p *Population) phaseStretches(issue *Issue) iter.Seq[PhaseSpan] {
	return func(yield func(PhaseSpan) bool) {
		var open PhaseSpan
		for _, mark := range issue.Observed[legion.FieldPhase] {
			phase := markedPhase(mark)
			if phase == "" {
				continue
			}
			if open.Phase != "" {
				open.Span.To = mark.At
				if !yield(open) {
					return
				}
			}
			open = PhaseSpan{Phase: phase, Span: Span{From: mark.At}}
		}
		if open.Phase != "" {
			open.Span.To = p.issueEnd(issue)
			yield(open)
		}
	}
}

func markedPhase(mark Mark) string { return legion.JSONString([]byte(mark.Value)) }

func (p *Population) slotSpans(issue *Issue, end time.Time) []Span {
	phases, slots := issue.Observed[legion.FieldPhase], issue.Observed[legion.FieldSlot]
	var spans []Span
	var from time.Time
	holding, gone := false, false
	for len(phases) > 0 || len(slots) > 0 {
		var moment time.Time
		if len(slots) == 0 || len(phases) > 0 && phases[0].At.Before(slots[0].At) {
			moment = phases[0].At
		} else {
			moment = slots[0].At
		}
		var phase, slot *Mark
		if len(phases) > 0 && phases[0].At.Equal(moment) {
			phase, phases = &phases[0], phases[1:]
		}
		if len(slots) > 0 && slots[0].At.Equal(moment) {
			slot, slots = &slots[0], slots[1:]
		}
		dropped := phase != nil && markedPhase(*phase) == ""
		holds := holding
		switch {
		case slot != nil:
			if held := slot.Value != "" && slot.Value != "null"; held || !dropped {
				holds = held
			}
		case phase != nil && gone && !dropped:
			holds = false
		}
		if phase != nil {
			gone = dropped
		}
		switch {
		case holds && !holding:
			from = moment
		case !holds && holding:
			spans = append(spans, Span{From: from, To: moment})
		}
		holding = holds
	}
	if holding {
		spans = append(spans, Span{From: from, To: end})
	}
	return normalize(spans)
}

type phaseMark struct {
	at       time.Time
	source   markSource
	phase    string
	role     string
	sendBack bool
	rank     int
}

type markSource int

const (
	sourceRole markSource = iota
	sourceHandoff
	sourceStatus
	sourceRunEnd
	sourceRunStart
)

func appendStepSpans(timeline []PhaseSpan, steps []phaseMark, until time.Time) []PhaseSpan {
	for index, step := range steps {
		span := Span{From: step.at, To: until}
		if index+1 < len(steps) && steps[index+1].at.Before(until) {
			span.To = steps[index+1].at
		}
		if span.Duration() == 0 {
			continue
		}
		timeline = append(timeline, PhaseSpan{Phase: step.phase, Role: step.role, Span: span})
	}
	return timeline
}

func (p *Population) fallbackMarks(issue *Issue) []phaseMark {
	architect, hasArchitect := issue.FirstRoleEvent["architect"]
	var marks []phaseMark
	add := func(source markSource, at time.Time, line []string, phase, role string, sendBack bool) {
		marks = append(marks, phaseMark{at: at, source: source, phase: phase, role: role, sendBack: sendBack, rank: slices.Index(line, phase)})
	}
	for role, at := range issue.FirstRoleEvent {
		if phase, works := rolePhase[role]; works && role != "architect" {
			add(sourceRole, at, issue.phaseLine(at), phase, "", false)
		}
	}
	if hasArchitect {
		if slots := p.slotSpans(issue, p.issueEnd(issue)); len(slots) > 0 && slots[0].From.Before(architect) {
			architect = slots[0].From
		}
		add(sourceRole, architect, issue.phaseLine(architect), phaseDesign, "", false)
	}
	for _, handoff := range issue.Handoffs {
		line := issue.phaseLine(handoff.At)
		if phase, starts := handoffStart(line, handoff.Phase); starts {
			add(sourceHandoff, handoff.At, line, phase, "", false)
		}
	}
	previous := ""
	for _, mark := range issue.StatusMarks {
		if mark.Value == previous {
			continue
		}
		line := issue.phaseLine(mark.At)
		if phase, sendBack, named := statusPhase(previous, mark.Value, line); named && !issue.stepStatus(mark) {
			add(sourceStatus, mark.At, line, phase, "", sendBack)
		}
		previous = mark.Value
	}
	for _, run := range issue.Runs {
		add(sourceRunStart, run.Start, issue.phaseLine(run.Start), legion.PhaseStep, run.Role, false)
		if run.Returned && run.End != nil {
			add(sourceRunEnd, *run.End, issue.phaseLine(*run.End), legion.PhaseImplementing, "", true)
		}
	}
	slices.SortFunc(marks, func(a, b phaseMark) int {
		if at := a.at.Compare(b.at); at != 0 {
			return at
		}
		if source := int(a.source) - int(b.source); source != 0 {
			return source
		}
		return a.rank - b.rank
	})
	return marks
}

func phaseSteps(marks []phaseMark) []phaseMark {
	var steps []phaseMark
	reached := -1
	sentBack := false
	for _, mark := range marks {
		rank := mark.rank
		if mark.source == sourceRole && (sentBack || rank <= reached) {
			continue
		}
		if mark.sendBack {
			sentBack = true
		}
		reached = max(reached, rank)
		last := len(steps) - 1
		if last >= 0 && steps[last].phase == mark.phase && steps[last].role == mark.role {
			continue
		}
		if last >= 0 && steps[last].at.Equal(mark.at) {
			steps[last].phase, steps[last].role = mark.phase, mark.role
			if last > 0 && steps[last-1].phase == mark.phase && steps[last-1].role == mark.role {
				steps = steps[:last]
			}
			continue
		}
		steps = append(steps, mark)
	}
	return steps
}

func statusPhase(previous, status string, line []string) (phase string, sendBack, named bool) {
	switch status {
	case statusTesting:
		return legion.PhaseTesting, false, true
	case statusNeedsReview:
		for _, held := range line {
			if held == legion.PhaseReviewing || held == legion.PhaseAccepting {
				return held, false, true
			}
		}
		return legion.PhaseReviewing, false, true
	case statusRetro:
		return legion.PhaseRetro, false, true
	case statusImplementing:
		if slices.Contains(sentBackStatuses, previous) {
			return legion.PhaseImplementing, true, true
		}
		return "", false, false
	}
	return "", false, false
}

func (i *Issue) stepStatus(mark Mark) bool {
	if mark.Value != statusImplementing {
		return false
	}
	for _, run := range i.Runs {
		if !mark.At.Before(run.Start) && (run.End == nil || !mark.At.After(*run.End)) {
			return true
		}
	}
	return false
}

func enteredStatus(marks []Mark, index int, status string) bool {
	return marks[index].Value == status && (index == 0 || marks[index-1].Value != status)
}

func firstStatusEntry(marks []Mark, status string) (time.Time, bool) {
	for index, mark := range marks {
		if enteredStatus(marks, index, status) {
			return mark.At, true
		}
	}
	return time.Time{}, false
}

func statusEntries(marks []Mark, status string) int {
	entries := 0
	for index := range marks {
		if enteredStatus(marks, index, status) {
			entries++
		}
	}
	return entries
}

func statusMoved(marks []Mark, from []string, to string) bool {
	for index := 1; index < len(marks); index++ {
		if marks[index].Value == to && slices.Contains(from, marks[index-1].Value) {
			return true
		}
	}
	return false
}

func (p *Population) parkedSpans(issue *Issue) []Span {
	return markSpans(issue.StatusMarks, p.issueEnd(issue), func(value string) bool {
		return slices.Contains(parkedStatuses, value)
	})
}

func (p *Population) outOfWorkflowByStatus(issue *Issue) []Span {
	marks := issue.StatusMarks
	closing := len(marks)
	for closing > 0 && marks[closing-1].Value == statusDone {
		closing--
	}
	end := p.issueEnd(issue)
	if closing < len(marks) {
		end = marks[closing].At
	}
	return markSpans(marks[:closing], end, func(value string) bool {
		return value == statusTriage || value == statusDone
	})
}

func outOfWorkflowSpans(timeline []PhaseSpan) []Span {
	return phaseSpansOf(timeline, legion.PhaseDone)
}

func queuedSpans(timeline []PhaseSpan) []Span {
	return phaseSpansOf(timeline, phaseQueued)
}

func markSpans(marks []Mark, end time.Time, holds func(value string) bool) []Span {
	var spans []Span
	for index, mark := range marks {
		if !holds(mark.Value) {
			continue
		}
		span := Span{From: mark.At, To: end}
		if index+1 < len(marks) {
			span.To = marks[index+1].At
		}
		if span.Duration() > 0 {
			spans = append(spans, span)
		}
	}
	return normalize(spans)
}

func phaseSpansOf(timeline []PhaseSpan, phases ...string) []Span {
	var spans []Span
	for _, one := range timeline {
		if slices.Contains(phases, one.Phase) {
			spans = append(spans, one.Span)
		}
	}
	return normalize(spans)
}

func isNormalized(spans []Span) bool {
	if len(spans) == 0 {
		return false
	}
	for index, span := range spans {
		if span.Duration() <= 0 {
			return false
		}
		if index > 0 && !span.From.After(spans[index-1].To) {
			return false
		}
	}
	return true
}

func normalize(spans []Span) []Span {
	if isNormalized(spans) {
		return spans
	}
	kept := make([]Span, 0, len(spans))
	for _, span := range spans {
		if span.Duration() > 0 {
			kept = append(kept, span)
		}
	}
	slices.SortFunc(kept, func(a, b Span) int { return a.From.Compare(b.From) })
	merged := kept[:0]
	for _, span := range kept {
		if last := len(merged) - 1; last >= 0 && !span.From.After(merged[last].To) {
			if span.To.After(merged[last].To) {
				merged[last].To = span.To
			}
			continue
		}
		merged = append(merged, span)
	}
	if len(merged) == 0 {
		return nil
	}
	return merged
}

func intersect(left, right []Span) []Span {
	left, right = normalize(left), normalize(right)
	var shared []Span
	for _, one := range left {
		for _, other := range right {
			if !other.To.After(one.From) {
				continue
			}
			if !other.From.Before(one.To) {
				break
			}
			span := Span{From: one.From, To: one.To}
			if other.From.After(span.From) {
				span.From = other.From
			}
			if other.To.Before(span.To) {
				span.To = other.To
			}
			if span.Duration() > 0 {
				shared = append(shared, span)
			}
		}
	}
	return normalize(shared)
}

func subtract(left, right []Span) []Span {
	left, right = normalize(left), normalize(right)
	var rest []Span
	for _, one := range left {
		from := one.From
		for _, other := range right {
			if !other.To.After(from) {
				continue
			}
			if !other.From.Before(one.To) {
				break
			}
			if other.From.After(from) {
				rest = append(rest, Span{From: from, To: other.From})
			}
			if other.To.After(from) {
				from = other.To
			}
		}
		if one.To.After(from) {
			rest = append(rest, Span{From: from, To: one.To})
		}
	}
	return normalize(rest)
}

func totalOf(spans []Span) time.Duration {
	var total time.Duration
	for _, span := range normalize(spans) {
		total += span.Duration()
	}
	return total
}
