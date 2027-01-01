package holdrecord

import (
	"errors"
	"fmt"
	"hash/maphash"
	"os"
	"slices"
	"strings"
	"testing"
)

type modelRules struct {
	rules
	Name                         string
	Step1Recorded                bool
	AbortMoveBeforeDone          bool
	AtomicAdmit                  bool
	Step1Whole                   bool
	ExpectedMap                  bool
	PrepareMarksUnresolved       bool
	CompletionSurvivesRowRestore bool
	DiskGoneRestore              bool
	RestoreBack                  bool
	PrepareRowLoss               bool
}

var currentModel = modelRules{rules: currentRules, Name: "current", Step1Recorded: true, AbortMoveBeforeDone: true,
	AtomicAdmit: true, Step1Whole: true, ExpectedMap: true, PrepareMarksUnresolved: true, CompletionSurvivesRowRestore: true,
	DiskGoneRestore: true, RestoreBack: true, PrepareRowLoss: true}

const (
	classTwoWrites   = "ITEM-1 (admission and intent as two writes: a command admitted before the completion writes its intent after it, and the hold is stranded)"
	classTwoRun      = "ITEM-1 (two commands past their intent at once)"
	classOutside     = "ITEM-1 (the row is released while another command runs)"
	classPending     = "NEW-P (complete while another command's intent is pending)"
	classStop        = "STOP (a refusal without a stop entry leaves an intent that no command can end)"
	classAbortDone   = "the gate on v49 (abort's done entry before its row move)"
	classAbortCrash  = "the gate on v49 (a crash between abort's done entry and its row move)"
	classR27A        = "R27-A ("
	classR27ASel     = "R27-A (selection-recovery's second cycle: replay --final cannot run again)"
	classR27CReread  = "R27-C (step 1's disk ids are re-read, not recorded)"
	classR27CNoProve = "R27-C (no correct prove can pass against a re-read step 1)"
	classR27E        = "R27-E (a restore lands after a prove's check or its done entry)"
	classR27F        = "R27-F (a logical name with no start needs restore --key, which the table does not name)"
	classR28ASet     = "R28-A (hold set is no command: a crash between its writes, or a command run during its restart, strands the hold)"
	classR28AConv    = "R28-A (convert stops for a name with no safe start, and ErrBusy refuses the replay that gives it one)"
	classR28APrep    = "R28-A (restore --prepare stops for a name with no start, and restore --key requires its done entry)"
	classR28B        = "R28-B (a restore on a target the latest prove did not name, after completion: no prove is admitted)"
	classR28C        = "R28-C (a row restored after completion: release's hold_gen check refuses for good)"
	classR28H        = "R28-H (a disk judged against a target the step-1 map lacks)"
	classWayOut      = "WAY-OUT (a command that fails for good after its intent strands the hold: no command the table admits ends it)"
	classEveryRun    = "EVERY-RUN (a rerun's stop records its own run alone: hold release moves the row as unchanged over an earlier run's change)"
	classOrphan      = "ORPHAN (a row lost in prepare and restored released leaves its hold's cohort, and its journal when written, and no command ends them)"
)

const releasedOverAChange = "the row is released as unchanged over a change outside the journal"

type modelWalk struct {
	want       string
	wantIn     []string
	fail       bool
	ownRunOnly bool
}

func currentModelBut(rule string, change func(*modelRules)) modelRules {
	r := currentModel
	r.Name = currentModel.Name + "-" + rule
	if change != nil {
		change(&r)
	}
	return r
}

type modelTable struct {
	decide    func(d Done, req modelRequest) error
	final     func(w Workflow, command string) bool
	stoppable func(w Workflow, command string) bool
	decided   *modelDecided
}

type modelDecided struct {
	byJournal map[modelJournal]*modelAnswers
	last      modelJournal
	answers   *modelAnswers
}

type modelAnswers [numCmds << 3]uint8

const (
	answerAdmitted = 1 + iota
	answerRefused
)

func (a modelAsk) index() int {
	i := int(a.cmd) << 3
	if a.disksMoved {
		i |= 1
	}
	if a.rowReleased {
		i |= 2
	}
	if a.plain {
		i |= 4
	}
	return i
}

func (t modelTable) admits(sc modelScenario, j modelJournal, a modelAsk) bool {
	d := t.decided
	if d.answers == nil || d.last != j {
		answers, ok := d.byJournal[j]
		if !ok {
			answers = new(modelAnswers)
			d.byJournal[j] = answers
		}
		d.last, d.answers = j, answers
	}
	switch d.answers[a.index()] {
	case answerAdmitted:
		return true
	case answerRefused:
		return false
	}
	ok := t.decide(toDone(sc, j), a.request()) == nil
	d.answers[a.index()] = answerRefused
	if ok {
		d.answers[a.index()] = answerAdmitted
	}
	return ok
}

func tableOf(r modelRules) modelTable {
	if r == currentModel {
		return modelTable{
			decide: func(d Done, req modelRequest) error {
				if req.Plain {
					return fmt.Errorf("the current rules model no plain prove, and Decide has none")
				}
				return Decide(d, req.Request)
			},
			final:     Final,
			stoppable: Stoppable,
		}
	}
	t := tableFor(r.rules)
	return modelTable{decide: t.Decide, final: t.Final, stoppable: t.Stoppable}
}

func startLabel(sc modelScenario, s modelState) string {
	l := "start: prepare"
	switch {
	case s.Unresolved:
		l += ", a logical name with no start"
	case s.NoStart:
		l += ", a cohort member with no safe start"
	case sc.Hub:
		l += ", a hub"
	}
	return l
}

var stateSeed = maphash.MakeSeed()

type modelVisited struct {
	node map[uint64]int32
	hash func(modelState) uint64
}

func (v modelVisited) find(s modelState, stateOf func(int32) *modelState) (int32, uint64, bool) {
	for h := v.hash(s); ; h++ {
		j, ok := v.node[h]
		if !ok {
			return -1, h, false
		}
		if *stateOf(j) == s {
			return j, h, true
		}
	}
}

type modelReading struct {
	journal modelJournal
	cur     [2]modelDisk
}

type modelUnsafe struct {
	kind string
	to   int32
}

const nodeChunk = 1 << 14

type nodeList[T any] struct {
	chunks [][]T
	n      int32
}

func (l *nodeList[T]) add(v T) int32 {
	last := len(l.chunks) - 1
	if last < 0 || len(l.chunks[last]) == nodeChunk {
		var chunk []T
		if last >= 0 {
			chunk = make([]T, 0, nodeChunk)
		}
		l.chunks = append(l.chunks, chunk)
		last++
	}
	l.chunks[last] = append(l.chunks[last], v)
	l.n++
	return l.n - 1
}

func (l *nodeList[T]) at(i int32) *T { return &l.chunks[i/nodeChunk][i%nodeChunk] }

func explore(r modelRules, t modelTable, sc modelScenario, bound int, record func(modelViolation)) (int, []string) {
	type node struct {
		s      modelState
		parent int32
		label  int32
	}
	var nodes nodeList[node]
	var labels []string
	labelIDs := map[string]int32{}
	labelOf := func(l string) int32 {
		id, ok := labelIDs[l]
		if !ok {
			id = int32(len(labels))
			labels = append(labels, l)
			labelIDs[l] = id
		}
		return id
	}
	visited := modelVisited{node: map[uint64]int32{}, hash: func(s modelState) uint64 { return maphash.Comparable(stateSeed, s) }}
	stateOf := func(j int32) *modelState { return &nodes.at(j).s }
	reach := func(s modelState, parent int32, label string) int32 {
		j, h, ok := visited.find(s, stateOf)
		if !ok {
			j = nodes.add(node{s, parent, labelOf(label)})
			visited.node[h] = j
		}
		return j
	}
	var opFrom []int
	var opTo []int32
	var traceBuf []string
	trace := func(i int32) []string {
		n := 0
		for j := i; j >= 0; j = nodes.at(j).parent {
			n++
		}
		traceBuf = slices.Grow(traceBuf[:0], n+1)[:n]
		for j := i; j >= 0; j = nodes.at(j).parent {
			n--
			traceBuf[n] = labels[nodes.at(j).label]
		}
		return traceBuf
	}
	for _, s := range sc.Init {
		s = canon(s)
		reach(s, -1, startLabel(sc, s))
	}
	var differ []string
	add := func(kind string, s modelState, tr []string) {
		record(modelViolation{sc.Name, kind, classify(r, sc, kind, s, tr), tr})
	}
	seenUnsafe := map[modelUnsafe]bool{}
	t.decided = &modelDecided{byJournal: map[modelJournal]*modelAnswers{}}
	readings := map[modelReading]string{}
	current := r == currentModel
	var edges []modelEdge
	for i := int32(0); i < nodes.n; i++ {
		s := nodes.at(i).s
		opFrom = append(opFrom, len(opTo))
		if current {
			k := modelReading{s.modelJournal, s.Cur}
			why, seen := readings[k]
			if !seen {
				why = disagreement(sc, s.modelJournal, s.Cur)
				readings[k] = why
			}
			if why != "" && len(differ) < 5 {
				differ = append(differ, why+", after "+strings.Join(trace(i), " -> "))
			}
		}
		if s.Complete && (!t.final(sc.W, s.Last.String()) || pendingAtCompletion(s) != 0) {
			add("no false completion", s, trace(i))
		}
		if running(s) >= 2 {
			add("two commands past their intent at once", s, trace(i))
		}
		edges = next(r, t, sc, s, bound, edges[:0])
		for _, e := range edges {
			to := canon(e.to)
			j := reach(to, i, e.label)
			if e.op {
				opTo = append(opTo, j)
			}
			if e.unsafe != "" {
				if u := (modelUnsafe{e.unsafe, j}); !seenUnsafe[u] {
					seenUnsafe[u] = true
					add(e.unsafe, to, append(trace(i), e.label))
				}
			}
		}
	}
	opFrom = append(opFrom, len(opTo))
	n := nodes.n
	revStart := make([]int, n+1)
	for _, j := range opTo {
		revStart[j+1]++
	}
	for j := range n {
		revStart[j+1] += revStart[j]
	}
	revFrom := make([]int32, len(opTo))
	fill := slices.Clone(revStart[:n])
	for i := range n {
		for _, j := range opTo[opFrom[i]:opFrom[i+1]] {
			revFrom[fill[j]] = i
			fill[j]++
		}
	}
	good := make([]bool, n)
	var q []int32
	for i := range n {
		if s := &nodes.at(i).s; s.Row == 'R' && s.PrepLost != 'O' && s.PrepLost != 'N' {
			good[i] = true
			q = append(q, i)
		}
	}
	for len(q) > 0 {
		j := q[0]
		q = q[1:]
		for _, i := range revFrom[revStart[j]:revStart[j+1]] {
			if !good[i] {
				good[i] = true
				q = append(q, i)
			}
		}
	}
	for i := range n {
		if !good[i] {
			add("liveness", nodes.at(i).s, trace(i))
		}
	}
	return int(n), differ
}

type modelRun struct {
	states, total int
	byWorkflow    map[string]int
	byClass       map[string]int
	classIn       map[string]map[string]int
	shortest      map[string]modelViolation
	differ        []string
}

func runModel(r modelRules, bound int, fail, ownRunOnly bool) modelRun {
	t := tableOf(r)
	out := modelRun{byWorkflow: map[string]int{}, byClass: map[string]int{}, classIn: map[string]map[string]int{},
		shortest: map[string]modelViolation{}}
	record := func(x modelViolation) {
		out.total++
		out.byClass[x.Class]++
		if out.classIn[x.Class] == nil {
			out.classIn[x.Class] = map[string]int{}
		}
		out.classIn[x.Class][x.Workflow]++
		if s, ok := out.shortest[x.Class]; !ok || len(x.Trace) < len(s.Trace) {
			x.Trace = slices.Clone(x.Trace)
			out.shortest[x.Class] = x
		}
	}
	for _, sc := range scenarios(r, fail, ownRunOnly) {
		n, differ := explore(r, t, sc, bound, record)
		out.states += n
		out.byWorkflow[sc.Name] = n
		out.differ = append(out.differ, differ...)
	}
	return out
}

func (m modelRun) found(want string) int {
	n := 0
	for c, k := range m.byClass {
		if strings.HasPrefix(c, want) {
			n += k
		}
	}
	return n
}

var failWalks = make(chan struct{}, 4)

func walkModel(t *testing.T, r modelRules, w modelWalk) {
	t.Helper()
	if w.fail {
		failWalks <- struct{}{}
		defer func() { <-failWalks }()
	}
	checkWalk(t, r, w, runModel(r, 2, w.fail, w.ownRunOnly))
}

func checkWalk(t *testing.T, r modelRules, w modelWalk, got modelRun) {
	t.Helper()
	if got.states == 0 {
		t.Fatalf("rules %s explored no states", r.Name)
	}
	for c, n := range got.byClass {
		if strings.HasPrefix(c, "UNCLASSIFIED") {
			t.Errorf("rules %s found %d counterexamples of no named class, the shortest %s", r.Name, n,
				strings.Join(got.shortest[c].Trace, " -> "))
		}
	}
	for _, why := range got.differ {
		t.Errorf("rules %s: the package's reading differs from the model's: %s", r.Name, why)
	}
	if w.want == "" {
		for c, v := range got.shortest {
			t.Errorf("rules %s found %d counterexamples of %s, the shortest (%s, %s): %s",
				r.Name, got.byClass[c], c, v.Workflow, v.Kind, strings.Join(v.Trace, " -> "))
		}
		return
	}
	if n := got.found(w.want); n == 0 {
		t.Errorf("control %s found no counterexample of its class %s", r.Name, w.want)
	} else {
		t.Logf("control %s found %d counterexamples of its class %s, in %v, the shortest (%s): %s", r.Name, n, w.want,
			got.classIn[w.want], got.shortest[w.want].Workflow, strings.Join(got.shortest[w.want].Trace, " -> "))
	}
	for _, workflow := range w.wantIn {
		if got.classIn[w.want][workflow] == 0 {
			t.Errorf("control %s found no %s in %s", r.Name, w.want, workflow)
		}
	}
}

// TestTheHoldJournalModelWithoutAtomicAdmit is the first of the tests that Bazel deals to the shards
// of holdrecord_model_test by their order in this file, one to each shard in turn. The walks with
// fail set are the long ones: keep them spread, since no check reports a shard that holds too many.
func TestTheHoldJournalModelWithoutAtomicAdmit(t *testing.T) {
	t.Parallel()
	walkModel(t, currentModelBut("AtomicAdmit", func(r *modelRules) { r.AtomicAdmit = false }), modelWalk{want: classTwoWrites})
}

func TestTheHoldJournalModel(t *testing.T) {
	walk := modelWalk{fail: true}
	if os.Getenv("HOLDRECORD_MODEL_BOUND3") == "1" {
		t.Run("at bound 3", func(t *testing.T) {
			checkWalk(t, currentModel, walk, runModel(currentModel, 3, walk.fail, walk.ownRunOnly))
		})
	}
	t.Parallel()
	walkModel(t, currentModel, walk)
}

func TestTheHoldJournalModelWithoutReleasedPrepareAbort(t *testing.T) {
	t.Parallel()
	walkModel(t, currentModelBut("ReleasedPrepareAbort", func(r *modelRules) { r.ReleasedPrepareAbort = false }), modelWalk{want: classOrphan, fail: true})
}

func TestTheHoldJournalModelWithoutDiskGoneRestore(t *testing.T) {
	t.Parallel()
	walkModel(t, currentModelBut("DiskGoneRestore", func(r *modelRules) { r.DiskGoneRestore = false }), modelWalk{want: classWayOut, wantIn: []string{"hub-restore"}, fail: true})
}

func TestTheHoldJournalModelWithoutStopEntries(t *testing.T) {
	t.Parallel()
	walkModel(t, currentModelBut("StopEntries", func(r *modelRules) { r.StopEntries = false }), modelWalk{want: classStop})
}

func TestTheHoldJournalModelWithoutWayOut(t *testing.T) {
	t.Parallel()
	walkModel(t, currentModelBut("WayOut", func(r *modelRules) { r.WayOut = false }), modelWalk{want: classWayOut, fail: true, wantIn: []string{"cutover", "rollback", "selection-recovery",
		"buckets-recreate", "buckets-restore", "streams-update", "streams-census"}})
}

func TestTheHoldJournalModelOfARunsOwnChangesAlone(t *testing.T) {
	t.Parallel()
	walkModel(t, currentModelBut("OwnRunOnly", nil), modelWalk{want: classEveryRun, fail: true, ownRunOnly: true})
}

func TestTheHoldJournalModelWithoutStep1Whole(t *testing.T) {
	t.Parallel()
	walkModel(t, currentModelBut("Step1Whole", func(r *modelRules) { r.Step1Whole = false }), modelWalk{want: classR28H})
}

func TestTheHoldJournalModelWithoutStep1Recorded(t *testing.T) {
	t.Parallel()
	walkModel(t, currentModelBut("Step1Recorded", func(r *modelRules) { r.Step1Recorded = false }), modelWalk{want: classR27CReread})
}

func TestTheHoldJournalModelWithoutEveryCommandStoppable(t *testing.T) {
	t.Parallel()
	walkModel(t, currentModelBut("EveryCommandStoppable", func(r *modelRules) { r.EveryCommandStoppable = false }), modelWalk{want: classWayOut, fail: true, wantIn: []string{"cutover", "rollback", "selection-recovery",
		"streams-update", "streams-census"}})
}

func TestTheHoldJournalModelWithoutReleasedNoJournalAbort(t *testing.T) {
	t.Parallel()
	walkModel(t, currentModelBut("ReleasedNoJournalAbort", func(r *modelRules) { r.ReleasedNoJournalAbort = false }), modelWalk{want: classOrphan, fail: true})
}

func TestTheHoldJournalModelWithoutRestoreBack(t *testing.T) {
	t.Parallel()
	walkModel(t, currentModelBut("RestoreBack", func(r *modelRules) { r.RestoreBack = false }), modelWalk{want: classWayOut, wantIn: []string{"hub-restore"}, fail: true})
}

func TestTheHoldJournalModelKeepsWhetherADoneEntryFollowedReleasesStop(t *testing.T) {
	t.Parallel()
	sc := modelScenario{W: WorkflowSelectionRecovery}
	s := modelState{Row: 'H', modelJournal: modelJournal{Rec: true, Ever: modelCmds(0).with(cmdSet).with(cmdCreateBucketAfterLoss).with(cmdReplayFinal),
		Last: cmdReplayFinal, Complete: true, StopLatest: modelCmds(0).with(cmdRelease)}}
	table := tableOf(currentModel)
	abort := func(s modelState) error {
		return table.decide(toDone(sc, s.modelJournal), modelAsk{cmd: cmdAbort}.request())
	}
	if err := abort(s); err != nil {
		t.Errorf("abort after release's stop answered %v, want admitted", err)
	}
	s.Slots[0] = modelSlot{Cmd: cmdReplayFinal}
	if err := abort(finish(table, sc, writeIntent(s, cmdReplayFinal), 0)); !errors.Is(err, ErrAlreadyDone) {
		t.Errorf("abort after a final replay that followed release's stop answered %v, want ErrAlreadyDone", err)
	}
}

func TestTheHoldJournalModelWithoutAbortAfterReleaseStop(t *testing.T) {
	t.Parallel()
	walkModel(t, currentModelBut("AbortAfterReleaseStop", func(r *modelRules) { r.AbortAfterReleaseStop = false }), modelWalk{want: classWayOut, fail: true, wantIn: []string{"cutover", "rollback",
		"buckets-recreate", "buckets-restore", "streams-update", "streams-census", "hub-restore"}})
}

func TestTheHoldJournalModelWithoutProveEpochs(t *testing.T) {
	t.Parallel()
	walkModel(t, currentModelBut("ProveEpochs", func(r *modelRules) { r.ProveEpochs = false }), modelWalk{want: classR27E})
}

func TestTheHoldJournalModelWithoutAfterCompleteStrict(t *testing.T) {
	t.Parallel()
	walkModel(t, currentModelBut("AfterCompleteStrict", func(r *modelRules) { r.AfterCompleteStrict = false }), modelWalk{want: classR27A})
}

func TestTheHoldJournalModelWithoutConvertStoppable(t *testing.T) {
	t.Parallel()
	walkModel(t, currentModelBut("ConvertStoppable", func(r *modelRules) { r.EveryCommandStoppable, r.ConvertStoppable = false, false }), modelWalk{want: classR28AConv})
}

func TestTheHoldJournalModelWithoutSerialize(t *testing.T) {
	t.Parallel()
	walkModel(t, currentModelBut("Serialize", func(r *modelRules) { r.Serialize = false }), modelWalk{want: classTwoRun})
}

func TestTheHoldJournalModelWithoutExpectedMap(t *testing.T) {
	t.Parallel()
	walkModel(t, currentModelBut("ExpectedMap", func(r *modelRules) { r.ExpectedMap = false }), modelWalk{want: classR28B})
}

func TestTheHoldJournalModelWithoutSelRecFinalRepeatable(t *testing.T) {
	t.Parallel()
	walkModel(t, currentModelBut("SelRecFinalRepeatable", func(r *modelRules) { r.SelRecFinalRepeatable = false }), modelWalk{want: classR27ASel})
}

func TestTheHoldJournalModelWithoutAbortMoveBeforeDone(t *testing.T) {
	t.Parallel()
	walkModel(t, currentModelBut("AbortMoveBeforeDone", func(r *modelRules) { r.AbortMoveBeforeDone = false }), modelWalk{want: classAbortDone})
}

func TestTheHoldJournalModelWithoutHubAbortAfterStop(t *testing.T) {
	t.Parallel()
	walkModel(t, currentModelBut("HubAbortAfterStop", func(r *modelRules) { r.HubAbortAfterStop = false }), modelWalk{want: classWayOut, wantIn: []string{"hub-restore"}, fail: true})
}

func TestTheHoldJournalModelWithoutCompletionSurvivesRowRestore(t *testing.T) {
	t.Parallel()
	walkModel(t, currentModelBut("CompletionSurvivesRowRestore", func(r *modelRules) { r.CompletionSurvivesRowRestore = false }), modelWalk{want: classR28C})
}

func TestTheHoldJournalModelWithoutRestoreKeyInTable(t *testing.T) {
	t.Parallel()
	walkModel(t, currentModelBut("RestoreKeyInTable", func(r *modelRules) { r.WayOut, r.RestoreKeyInTable = false, false }), modelWalk{want: classR27F})
}

func TestTheHoldJournalModelWithoutPrepareMarksUnresolved(t *testing.T) {
	t.Parallel()
	walkModel(t, currentModelBut("PrepareMarksUnresolved", func(r *modelRules) { r.WayOut, r.EveryCommandStoppable, r.PrepareMarksUnresolved = false, false, false }), modelWalk{want: classR28APrep})
}

func TestTheHoldJournalModelWithoutSetCommand(t *testing.T) {
	t.Parallel()
	walkModel(t, currentModelBut("SetCommand", func(r *modelRules) { r.SetCommand = false }), modelWalk{want: classR28ASet})
}
