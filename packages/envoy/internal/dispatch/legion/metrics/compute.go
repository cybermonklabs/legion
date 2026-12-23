package metrics

import (
	"math"
	"slices"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/delivery/measures"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
)

// Scope is which of a project's Legion issues a series counts: the cut every series of the Legion
// evals is stored in (CutSeries), every issue, the roots of their trees or the rest.
type Scope string

const (
	ScopeAll      Scope = "all"
	ScopeRoots    Scope = "roots"
	ScopeChildren Scope = "children"
)

const barNoRole = "no_role"

var mergerPhases = []string{legion.PhaseMerging, legion.PhaseAwaitingMerge}

type bar struct {
	Role   string
	Phases []string
	step   bool
}

func (b bar) spansOf(timeline []PhaseSpan) []Span {
	if !b.step {
		return phaseSpansOf(timeline, b.Phases...)
	}
	var spans []Span
	for _, one := range timeline {
		if one.Phase == legion.PhaseStep && one.Role == b.Role {
			spans = append(spans, one.Span)
		}
	}
	return normalize(spans)
}

var bars = []bar{
	{Role: "architect", Phases: []string{phaseDesign, legion.PhaseAccepting}},
	{Role: "planner", Phases: []string{legion.PhasePlanning}},
	{Role: "implementer", Phases: []string{legion.PhaseImplementing, legion.PhaseRetro}},
	{Role: "tester", Phases: []string{legion.PhaseTesting}},
	{Role: "reviewer", Phases: []string{legion.PhaseReviewing}},
	{Role: "merger", Phases: mergerPhases},
	{Role: barNoRole, Phases: []string{legion.PhaseAwaitingPerson, legion.PhaseAwaitingChildren, legion.PhaseVerifying, legion.PhaseHeld}},
}

func barsOf(roles []string) []bar {
	sorted := slices.Clone(roles)
	slices.Sort(sorted)
	own := len(bars) - 1
	all := append(make([]bar, 0, len(bars)+len(sorted)), bars[:own]...)
	for _, role := range sorted {
		all = append(all, bar{Role: role, step: true})
	}
	return append(all, bars[own])
}

func stepRolesOf(timeline []PhaseSpan) []string {
	var roles []string
	for _, one := range timeline {
		if one.Phase == legion.PhaseStep && !slices.Contains(roles, one.Role) {
			roles = append(roles, one.Role)
		}
	}
	return roles
}

func ownBar(role string) bool {
	return slices.ContainsFunc(bars, func(own bar) bool { return own.Role == role })
}

// The four classes of issue a Legion session filed (metric 4).
const (
	ClassInTreeAtDesign  = "in_tree_at_design"
	ClassInTreeLater     = "in_tree_later"
	ClassOutOfTree       = "out_of_tree"
	ClassByTheController = "by_the_controller"
)

var classes = []string{ClassInTreeAtDesign, ClassInTreeLater, ClassOutOfTree, ClassByTheController}

// FilingClasses returns the classes a filing may record, in display order.
func FilingClasses() []string { return slices.Clone(classes) }

// BarPart is one issue's part of one bar of metric 2: its hours on the bar and their five
// segments, and whether any of its bar spans fall on the bar at all (HoldsHours), which is what a
// bar's issue count counts. A bar's whole time is the sum of its parts' segments, and its median
// per issue is the median of its parts' segment totals, one per finished issue (barPartsOf,
// PhaseTimeDay, FoldPhaseTime). Hours is that total rounded as every number of a fold is.
type BarPart struct {
	Hours      float64  `json:"hours"`
	HoldsHours bool     `json:"holds_hours"`
	Segments   Segments `json:"segments"`
}

// FiledIssue is one issue a Legion session created, as metric 4 classes it (classify): its class
// (one of the four), the filer (one of Legion's six worker types, or the controller, which works
// no issue) with the issue it was working, and the phase that issue was in at the filing, named
// by the word a table names it by (tablePhase).
type FiledIssue struct {
	Key        string
	At         time.Time
	Class      string
	Filer      string
	FilerIssue string
	FilerPhase string
}

type computation struct {
	population *Population
	phases     map[string]phaseTimeline
	views      map[string]*issueView
	roots      map[string]string
	workTimes  map[string]workTimeRow
	barSpans   map[string][]Span
}

func newComputation(population *Population) *computation {
	return &computation{
		population: population,
		phases:     map[string]phaseTimeline{},
		views:      map[string]*issueView{},
		roots:      map[string]string{},
		workTimes:  map[string]workTimeRow{},
		barSpans:   map[string][]Span{},
	}
}

type phaseTimeline struct {
	spans         []PhaseSpan
	firstObserved int
}

func (t phaseTimeline) statusesBefore(issue *Issue) []Mark {
	if t.firstObserved == len(t.spans) {
		return issue.StatusMarks
	}
	from := t.spans[t.firstObserved].Span.From
	if cut := slices.IndexFunc(issue.StatusMarks, func(mark Mark) bool { return !mark.At.Before(from) }); cut >= 0 {
		return issue.StatusMarks[:cut]
	}
	return issue.StatusMarks
}

type workTimeRow struct {
	started               time.Time
	hours, parked, queued float64
	worked                []Span
	ok                    bool
}

func (c *computation) treeRoot(key string) string {
	if root, held := c.roots[key]; held {
		return root
	}
	root := c.population.TreeRoot(key)
	c.roots[key] = root
	return root
}

func (c *computation) isRoot(key string) bool {
	return c.treeRoot(key) == key
}

func (c *computation) treeDepth(key string) int {
	root := c.treeRoot(key)
	climbed := map[string]bool{}
	for depth, at := 0, key; at != "" && !climbed[at]; depth++ {
		if at == root {
			return depth
		}
		climbed[at] = true
		issue := c.population.Issues[at]
		if issue == nil {
			break
		}
		at = issue.Parent
	}
	return 0
}

func (c *computation) timelineOf(issue *Issue) phaseTimeline {
	if timeline, held := c.phases[issue.Key]; held {
		return timeline
	}
	spans, firstObserved := c.population.Phases(issue)
	timeline := phaseTimeline{spans: spans, firstObserved: firstObserved}
	c.phases[issue.Key] = timeline
	return timeline
}

func (c *computation) phasesOf(issue *Issue) []PhaseSpan {
	return c.timelineOf(issue).spans
}

func (c *computation) rootOf(issue *Issue) *Issue {
	if root := c.population.Issues[c.treeRoot(issue.Key)]; root != nil {
		return root
	}
	return issue
}

func (c *computation) viewOf(issue *Issue) *issueView {
	if view, held := c.views[issue.Key]; held {
		return view
	}
	root := c.rootOf(issue)
	view := &issueView{
		population:  c.population,
		issue:       issue,
		root:        root,
		timeline:    c.phasesOf(issue),
		childPhase:  map[string][]PhaseSpan{},
		childWorked: map[string][]Span{},
		end:         c.population.issueEnd(issue),
	}
	for _, key := range root.Children {
		child := c.population.Issues[key]
		if child == nil || child.Key == issue.Key {
			continue
		}
		view.children = append(view.children, child)
		if root.Key != issue.Key {
			continue
		}
		view.childPhase[child.Key] = c.phasesOf(child)
		view.childWorked[child.Key] = c.barSpansOf(child)
	}
	c.views[issue.Key] = view
	return view
}

func (c *computation) workedSpansOf(issue *Issue) []Span {
	return c.workedOf(issue).worked
}

func (c *computation) barSpansOf(issue *Issue) []Span {
	if held, computed := c.barSpans[issue.Key]; computed {
		return held
	}
	held := subtract(c.workedSpansOf(issue), phaseSpansOf(c.phasesOf(issue), phaseQueued))
	c.barSpans[issue.Key] = held
	return held
}

func (c *computation) workedOf(issue *Issue) workTimeRow {
	if held, computed := c.workTimes[issue.Key]; computed {
		return held
	}
	held := c.computeWorkTime(issue)
	c.workTimes[issue.Key] = held
	return held
}

func (c *computation) computeWorkTime(issue *Issue) workTimeRow {
	start, ok := firstWorkerEvent(issue)
	if !ok {
		return workTimeRow{}
	}
	end := c.population.issueEnd(issue)
	timeline := c.phasesOf(issue)
	life := []Span{{From: start, To: end}}
	parked := intersect(c.population.parkedSpans(issue), life)
	queued := intersect(queuedSpans(timeline), life)
	out := intersect(outOfWorkflowSpans(timeline), life)
	worked := subtract(subtract(subtract(life, parked), queued), out)
	return workTimeRow{
		started: start,
		hours:   hours(totalOf(worked)),
		parked:  hours(totalOf(parked)),
		queued:  hours(totalOf(queued)),
		worked:  worked,
		ok:      true,
	}
}

func firstWorkerEvent(issue *Issue) (time.Time, bool) {
	var first time.Time
	for _, at := range issue.FirstRoleEvent {
		if first.IsZero() || at.Before(first) {
			first = at
		}
	}
	if !first.IsZero() {
		return first, true
	}
	for _, handoff := range issue.Handoffs {
		if first.IsZero() || handoff.At.Before(first) {
			first = handoff.At
		}
	}
	return first, !first.IsZero()
}

func (c *computation) barPartsOf(issue *Issue) map[string]BarPart {
	view := c.viewOf(issue)
	shared := c.barSpansOf(issue)
	issueBars := barsOf(stepRolesOf(view.timeline))
	parts := make(map[string]BarPart, len(issueBars))
	for _, bar := range issueBars {
		spans := intersect(bar.spansOf(view.timeline), shared)
		segments := view.split(spans)
		parts[bar.Role] = BarPart{Hours: round(segments.total()), HoldsHours: len(spans) > 0, Segments: segments}
	}
	return parts
}

type reworkRow struct {
	reviewRounds                              int
	sentBack                                  bool
	implementingAfterFirst, testingAfterFirst float64
}

func (c *computation) reworkOf(issue *Issue) reworkRow {
	phases := c.timelineOf(issue)
	row := reworkRow{reviewRounds: reviewRounds(issue, phases), sentBack: sentBackOnce(issue, phases)}
	if at, reviewed := firstReview(issue, phases); reviewed {
		after := intersect(c.barSpansOf(issue), []Span{{From: at, To: c.population.issueEnd(issue)}})
		row.implementingAfterFirst = hours(totalOf(intersect(phaseSpansOf(phases.spans, legion.PhaseImplementing), after)))
		row.testingAfterFirst = hours(totalOf(intersect(phaseSpansOf(phases.spans, legion.PhaseTesting), after)))
	}
	return row
}

func (c *computation) slotWaitHours(issue *Issue, sampled []PhaseSpan) float64 {
	life := []Span{{From: issue.CreatedAt, To: c.population.issueEnd(issue)}}
	waited := intersect(phaseSpansOf(sampled, phaseQueued), life)
	return hours(totalOf(subtract(waited, c.population.parkedSpans(issue))))
}

func (c *computation) idleByRole(issue *Issue, sampled []PhaseSpan) map[string]float64 {
	end := c.population.issueEnd(issue)
	holding := intersect(c.workedSpansOf(issue), c.population.slotSpans(issue, end))
	idle := make(map[string]float64, len(bars)-1)
	for _, bar := range bars {
		if bar.Role == barNoRole {
			continue
		}
		inBar := intersect(holding, phaseSpansOf(sampled, bar.Phases...))
		working := markSpans(issue.Observed[legion.ClaimFieldPrefix+bar.Role], end, claimWorking)
		idle[bar.Role] = hours(totalOf(subtract(inBar, working)))
	}
	return idle
}

func reviewRounds(issue *Issue, timeline phaseTimeline) int {
	rounds := statusEntries(timeline.statusesBefore(issue), statusNeedsReview)
	for index := timeline.firstObserved; index < len(timeline.spans); index++ {
		if timeline.spans[index].Phase == legion.PhaseReviewing && (index == 0 || timeline.spans[index-1].Phase != legion.PhaseReviewing) {
			rounds++
		}
	}
	return rounds
}

var sentBackPhases = []string{
	legion.PhaseTesting, legion.PhaseReviewing, legion.PhaseAccepting,
	legion.PhaseRetro, legion.PhaseMerging, legion.PhaseAwaitingMerge,
}

func sentBackOnce(issue *Issue, timeline phaseTimeline) bool {
	statuses := timeline.statusesBefore(issue)
	if statusMoved(slices.DeleteFunc(slices.Clone(statuses), issue.stepStatus), sentBackStatuses, statusImplementing) {
		return true
	}
	for _, run := range issue.Runs {
		if run.Returned && run.End != nil {
			return true
		}
	}
	for index := max(timeline.firstObserved, 1); index < len(timeline.spans); index++ {
		if timeline.spans[index].Phase != legion.PhaseImplementing {
			continue
		}
		before := index - 1
		for before > 0 && timeline.spans[before].Phase == legion.PhaseAwaitingChildren {
			before--
		}
		if slices.Contains(sentBackPhases, timeline.spans[before].Phase) {
			return true
		}
	}
	return false
}

func firstEntry(timeline []PhaseSpan, phase string) (time.Time, bool) {
	for _, span := range timeline {
		if span.Phase == phase {
			return span.Span.From, true
		}
	}
	return time.Time{}, false
}

func firstReview(issue *Issue, timeline phaseTimeline) (time.Time, bool) {
	if at, entered := firstStatusEntry(timeline.statusesBefore(issue), statusNeedsReview); entered {
		return at, true
	}
	return firstEntry(timeline.spans[timeline.firstObserved:], legion.PhaseReviewing)
}

func (c *computation) classify(filed Filed) FiledIssue {
	row := FiledIssue{
		Key: filed.Key, At: filed.At,
		Filer: filed.Filer.Role, FilerIssue: filed.Filer.Issue,
	}
	if filed.Filer.Controller {
		row.Class = ClassByTheController
		return row
	}
	row.Class = ClassOutOfTree
	filer := c.population.Issues[filed.Filer.Issue]
	if filer == nil {
		return row
	}
	row.FilerPhase = tablePhase(phaseAt(c.phasesOf(filer), filed.At))
	root := c.treeRoot(filer.Key)
	if filed.Parent == "" || c.treeRoot(filed.Parent) != root {
		return row
	}
	implementer, started := filer.FirstRoleEvent["implementer"]
	if !started || filed.At.Before(implementer) {
		row.Class = ClassInTreeAtDesign
		return row
	}
	row.Class = ClassInTreeLater
	return row
}

func phaseAt(timeline []PhaseSpan, at time.Time) string {
	for _, span := range timeline {
		if !at.Before(span.Span.From) && at.Before(span.Span.To) {
			return span.Phase
		}
	}
	return ""
}

func tablePhase(phase string) string {
	if slices.Contains(mergerPhases, phase) {
		return legion.PhaseMerging
	}
	return phase
}

func quantile(sorted measures.SortedSamples, q float64) float64 {
	if sorted.Len() == 0 {
		return 0
	}
	return round(sorted.Quantile(q))
}

func hours(spent time.Duration) float64 {
	return round(spent.Hours())
}

func round(value float64) float64 {
	return math.Round(value*1e4) / 1e4
}

func rounded(segments Segments) Segments {
	return Segments{
		WaitingOnPerson:   round(segments.WaitingOnPerson),
		InATurn:           round(segments.InATurn),
		CIWait:            round(segments.CIWait),
		WaitingOnChildren: round(segments.WaitingOnChildren),
		Idle:              round(segments.Idle),
	}
}
