package store_test

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/versions"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

const (
	runStartsOtherStatement runStartsStatement = -1 - iota
	runStartsBeginStatement
	runStartsCommitStatement
)

var runStartsFirstPosition = runStartsPosition{artifactID: "00000000-0000-0000-0000-000000000000"}

func (s runStartsStatement) String() string {
	switch s {
	case runStartsSelection:
		return "selection"
	case runStartsTextRead:
		return "text read"
	case runStartsValueWrite:
		return "value write"
	case runStartsRecordWrite:
		return "record write"
	case runStartsHoldDelete:
		return "hold deletion"
	case runStartsCommitStatement:
		return "commit"
	}
	return "statement"
}

type runStartsActKind int

const (
	runStartsActValue runStartsActKind = iota
	runStartsActAdd
	runStartsActDocument
	runStartsActDelete
)

type runStartsAct struct {
	kind     runStartsActKind
	position runStartsPosition
	value    string
	versions []runStartsVersion
	costs    []time.Duration
}

func (a runStartsAct) String() string {
	switch a.kind {
	case runStartsActValue:
		return fmt.Sprintf("another writer stores %s for version %d of %s", a.value, a.position.number, a.position.artifactID)
	case runStartsActAdd:
		return fmt.Sprintf("an earlier build adds %v costing %v to %s", a.versions, a.costs, a.position.artifactID)
	case runStartsActDocument:
		return fmt.Sprintf("an earlier build writes document %s, %v costing %v", a.position.artifactID, a.versions, a.costs)
	}
	return fmt.Sprintf("another writer deletes the versions of %s", a.position.artifactID)
}

type runStartsCut struct {
	statement runStartsStatement
	reads     int
	cancel    bool
}

func (c runStartsCut) at(statement runStartsStatement, reads int) bool {
	if statement != c.statement {
		return false
	}
	if statement == runStartsTextRead {
		return reads == c.reads
	}
	return reads >= c.reads
}

func (c runStartsCut) String() string {
	how := "the deadline"
	if c.cancel {
		how = "a cancel"
	}
	return fmt.Sprintf("%s at the first %v after %d text reads", how, c.statement, c.reads)
}

type runStartsRace struct {
	write int
	pick  int
	act   runStartsAct
}

func (r runStartsRace) String() string {
	return fmt.Sprintf("at its value write %d, on the written or held version %d of it, %v", r.write, r.pick, r.act)
}

type runStartsPlan struct {
	before    []runStartsAct
	selection time.Duration
	cut       *runStartsCut
	race      *runStartsRace
}

func (p runStartsPlan) String() string {
	parts := []string{fmt.Sprintf("selections of %v", p.selection)}
	for _, act := range p.before {
		parts = append(parts, "before it "+act.String())
	}
	if p.cut != nil {
		parts = append(parts, p.cut.String())
	}
	if p.race != nil {
		parts = append(parts, p.race.String())
	}
	return strings.Join(parts, ", ")
}

type runStartsSchedule struct {
	name      string
	bound     time.Duration
	histories map[string][]runStartsVersion
	costs     map[runStartsPosition]time.Duration
	passes    []runStartsPlan
	named     bool
}

func (s runStartsSchedule) String() string {
	var shown strings.Builder
	fmt.Fprintf(&shown, "%s, passes of %v;", s.name, s.bound)
	for _, artifactID := range slices.Sorted(maps.Keys(s.histories)) {
		fmt.Fprintf(&shown, " document %s %v costing", artifactID, s.histories[artifactID])
		for number := 1; number <= len(s.histories[artifactID]); number++ {
			fmt.Fprintf(&shown, " %v", s.costs[runStartsPosition{artifactID, number}])
		}
		shown.WriteString(";")
	}
	for i, plan := range s.passes {
		fmt.Fprintf(&shown, " pass %d: %v;", i+1, plan)
	}
	return shown.String()
}

type runStartsStep struct {
	statement runStartsStatement
	positions []runStartsPosition
	waiting   []bool
	after     runStartsPosition
	limit     int
	cut       bool
	ended     bool
	failed    bool
	changed   bool
}

func (s *runStartsStep) finished() bool {
	return s.ended && !s.failed && !s.cut
}

type runStartsPassRecord struct {
	fill       store.TaskRunStartsFill
	err        error
	steps      []*runStartsStep
	passedOver *runStartsPosition
}

func (r runStartsPassRecord) textReads() [][]runStartsPosition {
	var reads [][]runStartsPosition
	for _, step := range r.steps {
		if step.statement == runStartsTextRead {
			reads = append(reads, step.positions)
		}
	}
	return reads
}

type runStartsScheduleRun struct {
	t            *testing.T
	named        bool
	db           *store.Store
	traced       *store.Store
	trace        *runStartsTrace
	clock        runStartsClock
	filler       *store.TaskRunStartsFiller
	histories    map[string][]runStartsVersion
	costs        map[runStartsPosition]time.Duration
	written      map[string]map[int]string
	deleted      map[string]bool
	passedOver   map[runStartsPosition]int
	foundWaiting map[runStartsPosition]int
	movedPast    map[runStartsPosition]bool
	passes       []runStartsPassRecord
}

func runRunStartsSchedule(t *testing.T, db *store.Store, schedule runStartsSchedule) *runStartsScheduleRun {
	t.Helper()
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("the schedule: %v", schedule)
		}
	})
	r := &runStartsScheduleRun{
		t: t, db: db, named: schedule.named, filler: &store.TaskRunStartsFiller{},
		histories: map[string][]runStartsVersion{}, costs: maps.Clone(schedule.costs), written: map[string]map[int]string{},
		deleted: map[string]bool{}, passedOver: map[runStartsPosition]int{}, foundWaiting: map[runStartsPosition]int{}, movedPast: map[runStartsPosition]bool{},
	}
	for _, artifactID := range slices.Sorted(maps.Keys(schedule.histories)) {
		r.histories[artifactID] = slices.Clone(schedule.histories[artifactID])
		seedRunStartsHistory(t, db, artifactID, r.histories[artifactID])
	}
	r.traced, r.trace = tracedRunStarts(t, db)
	r.clock = newRunStartsClock(schedule.bound, func(position runStartsPosition) time.Duration { return r.costs[position] })
	for number := 1; !t.Failed(); number++ {
		plan := runStartsPlan{selection: runStartsSelectionCost}
		if number <= len(schedule.passes) {
			plan = schedule.passes[number-1]
		} else if number > len(schedule.passes)+80 {
			t.Fatalf("the fill had neither ended nor stopped storing after %d passes, while versions %v owe their task run starts", number-1, r.owed(runStartsHeld(t, r.db)))
		}
		if waits := r.pass(number, plan); waits && number >= len(schedule.passes) {
			break
		}
	}
	if !t.Failed() {
		r.requireEnd()
	}
	return r
}

func (r *runStartsScheduleRun) pass(number int, plan runStartsPlan) bool {
	t := r.t
	t.Helper()
	for _, act := range plan.before {
		r.apply(act)
	}
	held := runStartsHeld(t, r.db)
	over := r.over(held)
	owed := r.owed(held)
	waiting := r.rememberedWaiting(owed, held, over)
	clock := r.clock
	clock.selection = plan.selection
	deadline := clock.fake.Now().Add(clock.bound)
	parent, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	ctx, stop := clock.fake.WithTimeout(parent, clock.bound)
	defer stop()
	var record runStartsPassRecord
	batch := map[runStartsPosition]bool{}
	others := map[runStartsPosition]bool{}
	reads, writes, cut, raced, fired := 0, 0, false, false, false
	r.trace.watchEnds(func(data pgx.TraceQueryEndData, _ uint32) {
		for i := len(record.steps) - 1; i >= 0; i-- {
			if !record.steps[i].ended {
				record.steps[i].ended, record.steps[i].failed = true, data.Err != nil
				record.steps[i].changed = record.steps[i].changed || store.ReadSQLState(data.Err).Is(pgerrcode.DeadlockDetected)
				return
			}
		}
	})
	r.trace.watch(func(data pgx.TraceQueryStartData, _ uint32) {
		step := r.step(data, batch)
		record.steps = append(record.steps, step)
		inTime := clock.fake.Now().Before(deadline)
		if plan.cut != nil && !cut && plan.cut.at(step.statement, reads) {
			cut, step.cut = true, true
			if plan.cut.cancel {
				cancel()
			} else if left := deadline.Sub(clock.fake.Now()); left > 0 {
				clock.fake.Advance(left)
			}
		}
		if step.statement == runStartsValueWrite {
			if writes++; plan.race != nil && !raced && writes == plan.race.write {
				raced = true
				act := plan.race.act
				act.position = step.positions[plan.race.pick%len(step.positions)]
				if r.apply(act) {
					step.changed, fired = true, true
					if act.kind == runStartsActValue {
						others[act.position] = true
					}
				}
			}
		}
		clock.charge(data)
		if inTime && !clock.fake.Now().Before(deadline) {
			step.cut = true
		}
		if step.statement == runStartsTextRead {
			reads++
		}
	})
	record.fill, record.err = r.filler.Fill(ctx, r.traced.Pool, clock.fake.Now, deadline)
	r.trace.watch(nil)
	r.trace.watchEnds(nil)
	if record.err != nil && ctx.Err() == nil {
		t.Fatalf("pass %d returned %v, which is neither its deadline nor a cancel", number, record.err)
	}
	if r.named && plan.cut != nil && !cut {
		t.Errorf("pass %d sent no statement at which its plan's cut, %v, could fall", number, plan.cut)
	}
	if r.named && plan.race != nil && !fired {
		t.Errorf("pass %d's race, %v, changed nothing", number, plan.race)
	}
	byDeadline := record.err != nil && errors.Is(ctx.Err(), context.DeadlineExceeded)
	after := runStartsHeld(t, r.db)
	stored := record.fill.Batches != 0
	for position := range after {
		if !held[position] && !others[position] {
			stored = true
		}
	}
	first := slices.IndexFunc(record.steps, func(step *runStartsStep) bool { return step.statement == runStartsTextRead })
	for _, step := range record.steps {
		if step.statement != runStartsTextRead {
			continue
		}
		for i, position := range step.positions {
			if by, ok := over.versions[position]; ok {
				t.Errorf("pass %d read the text of version %d of %s, which pass %d passed over and which stays owed: the process need not fill it and reads no text of it while it stays owed",
					number, position.number, position.artifactID, by)
			}
			switch {
			case !step.finished():
			case !step.waiting[i]:
				delete(r.foundWaiting, position)
			case r.foundWaiting[position] != 0:
				t.Errorf("pass %d found version %d of %s waiting for a value, which pass %d found too, and that value is still not stored: the process remembers each version a read found waiting",
					number, position.number, position.artifactID, r.foundWaiting[position])
			default:
				r.foundWaiting[position] = number
			}
		}
	}
	alone := runStartsReadsBeforeStoring(record.steps)
	if len(alone) > 1 {
		t.Errorf("pass %d read versions %v in one run of a batch before a commit of it stored or recorded a version: until one has, each read takes one version and its batch commits before the next read starts",
			number, alone)
	}
	moved, fresh, again, wrap := r.movedStartPast(record, first, owed, waiting, over)
	firstRead := first >= 0 && first < runStartsSecondSelection(record.steps)
	wrapped := wrap >= 0 && (first < 0 || wrap < first)
	if firstRead && len(alone) <= 1 && byDeadline {
		if read := record.steps[first]; (!read.finished() || !read.waiting[0]) && !slices.ContainsFunc(record.steps[first+1:], func(step *runStartsStep) bool {
			return step.statement == runStartsBeginStatement || step.statement == runStartsCommitStatement && step.ended && !step.failed
		}) {
			record.passedOver = &read.positions[0]
			r.passedOver[read.positions[0]] = number
		}
	}
	waits := record.fill.Ended || record.err == nil && !stored
	for position := range others {
		held[position] = true
	}
	if must, mustFill := r.mustFill(r.owed(held), over); mustFill && !stored {
		switch {
		case record.err == nil:
			t.Errorf("pass %d ran to its end and stored and recorded nothing, while the process must fill version %d of %s", number, must.number, must.artifactID)
		case byDeadline && !r.charged(record, first, again, fresh, wrapped):
			t.Errorf("pass %d, which its deadline ended before it stored or recorded any version while the process must fill version %d of %s, did none of these: pass over the version of its first read, find with its first read that the version waits for a value, run the batch of its first read again because another writer's value, a delete or a deadlock changed it, go on from the first document after its selections passed the last one before it read any version, or move its start past a version, skipped unread because the process remembers that it waits for a value or that it passed it over, that, in the round of that move, no earlier pass moved past except in runs of batches that the earlier pass then ran again because another writer's value, a delete or a deadlock changed them; it moved past %v and read %v",
				number, must.number, must.artifactID, moved, record.textReads())
		}
	}
	if left := r.owed(after); record.fill.Ended && len(left) != 0 {
		t.Errorf("pass %d said the fill ended, while versions %v owe their task run starts", number, left)
	}
	r.passes = append(r.passes, record)
	return waits
}

func (r *runStartsScheduleRun) step(data pgx.TraceQueryStartData, batch map[runStartsPosition]bool) *runStartsStep {
	step := &runStartsStep{statement: runStartsOtherStatement}
	switch {
	case data.SQL == "begin":
		step.statement = runStartsBeginStatement
		clear(batch)
	case data.SQL == "commit":
		step.statement = runStartsCommitStatement
	case runStartsSelection.sent(data):
		step.statement, step.after, step.limit = runStartsSelection, runStartsSelectedAfter(data), runStartsLimit(data)
	case runStartsTextRead.sent(data):
		step.statement, step.positions = runStartsTextRead, runStartsPositions(data)
		for _, position := range step.positions {
			waits := r.waits(position, batch)
			step.waiting = append(step.waiting, waits)
			batch[position] = waits
		}
	case runStartsValueWrite.sent(data):
		step.statement, step.positions = runStartsValueWrite, append(runStartsPositions(data), runStartsHeldPositions(data)...)
	case runStartsRecordWrite.sent(data):
		step.statement = runStartsRecordWrite
	case runStartsHoldDelete.sent(data):
		step.statement = runStartsHoldDelete
	}
	return step
}

func (r *runStartsScheduleRun) waits(position runStartsPosition, batch map[runStartsPosition]bool) bool {
	version := r.histories[position.artifactID][position.number-1]
	if version.kind != runStartsTasks || len(version.tasks) == 0 || position.number == 1 {
		return false
	}
	previous := runStartsPosition{position.artifactID, position.number - 1}
	if waits, read := batch[previous]; read {
		return waits
	}
	return runStartsRead[bool](r.t, r.db, `
		select (v.markdown is not null or f.text_form is not null) and f.task_run_starts is null
		       and not exists (select from task_run_starts_fill_unreadable u where u.version_id = v.id)
		from artifact_versions v left join artifact_version_forms f on f.version_id = v.id
		where v.artifact_id = $1 and v.number = $2`, previous.artifactID, previous.number)
}

func (r *runStartsScheduleRun) apply(act runStartsAct) bool {
	t := r.t
	t.Helper()
	artifactID := act.position.artifactID
	switch {
	case act.kind == runStartsActDocument:
		if _, ok := r.histories[artifactID]; ok {
			return false
		}
		r.histories[artifactID] = slices.Clone(act.versions)
		seedRunStartsHistory(t, r.db, artifactID, act.versions)
		for i, cost := range act.costs {
			r.costs[runStartsPosition{artifactID, i + 1}] = cost
		}
		return true
	case r.deleted[artifactID] || r.histories[artifactID] == nil:
		return false
	case act.kind == runStartsActValue:
		tag, err := r.db.Pool.Exec(testwait.Context(t), `
			insert into artifact_version_forms (version_id, task_run_starts)
			select id, $3::jsonb from artifact_versions where artifact_id = $1 and number = $2
			on conflict (version_id) do update set task_run_starts = excluded.task_run_starts
			where artifact_version_forms.task_run_starts is null`, artifactID, act.position.number, act.value)
		if err != nil {
			t.Fatalf("%v: %v", act, err)
		}
		if tag.RowsAffected() == 0 {
			return false
		}
		if r.written[artifactID] == nil {
			r.written[artifactID] = map[int]string{}
		}
		r.written[artifactID][act.position.number] = act.value
	case act.kind == runStartsActAdd:
		for i, version := range act.versions {
			number := len(r.histories[artifactID]) + 1
			addRunStartsVersion(t, r.db, artifactID, number, version)
			r.histories[artifactID] = append(r.histories[artifactID], version)
			r.costs[runStartsPosition{artifactID, number}] = act.costs[i]
		}
	default:
		runStartsExec(t, r.db, versions.DeleteVersionsOf, artifactID)
		r.deleted[artifactID] = true
	}
	return true
}

type runStartsPassedOver struct {
	versions  map[runStartsPosition]int
	documents map[string]int
}

func (r *runStartsScheduleRun) over(held map[runStartsPosition]bool) runStartsPassedOver {
	over := runStartsPassedOver{versions: map[runStartsPosition]int{}, documents: map[string]int{}}
	for position, by := range r.passedOver {
		if held[position] || r.deleted[position.artifactID] {
			continue
		}
		over.versions[position] = by
		if lowest := over.documents[position.artifactID]; lowest == 0 || position.number < lowest {
			over.documents[position.artifactID] = position.number
		}
	}
	return over
}

func (o runStartsPassedOver) exempts(position runStartsPosition) bool {
	lowest := o.documents[position.artifactID]
	return lowest != 0 && position.number >= lowest
}

func (r *runStartsScheduleRun) owed(held map[runStartsPosition]bool) []runStartsPosition {
	var owed []runStartsPosition
	for artifactID, history := range r.histories {
		if r.deleted[artifactID] {
			continue
		}
		for i, version := range history {
			position := runStartsPosition{artifactID, i + 1}
			if version.kind != runStartsBinary && version.kind != runStartsNewer && !held[position] {
				owed = append(owed, position)
			}
		}
	}
	slices.SortFunc(owed, func(a, b runStartsPosition) int {
		return cmp.Or(strings.Compare(a.artifactID, b.artifactID), cmp.Compare(a.number, b.number))
	})
	return owed
}

func (r *runStartsScheduleRun) mustFill(owed []runStartsPosition, over runStartsPassedOver) (runStartsPosition, bool) {
	expected := map[string][]runStartsOutcome{}
	for _, position := range owed {
		if over.exempts(position) {
			continue
		}
		if expected[position.artifactID] == nil {
			expected[position.artifactID] = expectedRunStarts(r.histories[position.artifactID], r.written[position.artifactID])
		}
		if want := expected[position.artifactID][position.number-1]; want.starts != nil || want.unreadable {
			return position, true
		}
	}
	return runStartsPosition{}, false
}

func (r *runStartsScheduleRun) rememberedWaiting(owed []runStartsPosition, held map[runStartsPosition]bool, over runStartsPassedOver) map[runStartsPosition]bool {
	waiting := map[runStartsPosition]bool{}
	for _, position := range owed {
		previous := runStartsPosition{position.artifactID, position.number - 1}
		if !over.exempts(position) && r.foundWaiting[position] != 0 && !held[previous] &&
			r.histories[previous.artifactID][previous.number-1].kind != runStartsBinary {
			waiting[position] = true
		}
	}
	return waiting
}

func (r *runStartsScheduleRun) charged(record runStartsPassRecord, first int, again, fresh, wrapped bool) bool {
	return fresh || again || wrapped || record.passedOver != nil || first >= 0 && record.steps[first].finished() && record.steps[first].waiting[0]
}

func runStartsSecondSelection(steps []*runStartsStep) int {
	selections := 0
	for i, step := range steps {
		if step.statement == runStartsSelection {
			if selections++; selections == 2 {
				return i
			}
		}
	}
	return len(steps)
}

func (r *runStartsScheduleRun) movedStartPast(record runStartsPassRecord, first int, owed []runStartsPosition, waiting map[runStartsPosition]bool, over runStartsPassedOver) ([]runStartsPosition, bool, bool, int) {
	before := record.steps
	var read *runStartsPosition
	if first >= 0 {
		before, read = record.steps[:first], &record.steps[first].positions[0]
	}
	last := -1
	for i, step := range before {
		if step.statement == runStartsSelection {
			last = i
		}
	}
	var moved []runStartsPosition
	fresh, start, wrap, again, firstAgain := false, -1, -1, false, false
	for i, step := range record.steps {
		if step.statement == runStartsBeginStatement {
			again = runStartsRunAgain(record.steps[i+1:])
		}
		if i == first {
			firstAgain = again
		}
		if step.statement != runStartsSelection {
			continue
		}
		switch {
		case start < 0:
			start = i
			if step.after == runStartsFirstPosition {
				clear(r.movedPast)
			}
		case wrap < 0 && step.after == runStartsFirstPosition && record.steps[start].after != runStartsFirstPosition:
			wrap = i
			clear(r.movedPast)
		}
		if i >= len(before) || !step.finished() {
			continue
		}
		window, skipping := 0, ""
		for _, position := range owed {
			if !runStartsPositionAfter(position, step.after) {
				continue
			}
			if read != nil && i == last && !runStartsPositionAfter(*read, position) {
				break
			}
			if over.exempts(position) {
				if skipping != "" && skipping != position.artifactID {
					break
				}
				skipping = position.artifactID
			} else if skipping != "" {
				break
			}
			if (waiting[position] || skipping != "") && !slices.Contains(moved, position) {
				moved = append(moved, position)
				fresh = fresh || !r.movedPast[position]
				if !again {
					r.movedPast[position] = true
				}
			}
			if window++; window == step.limit {
				break
			}
		}
	}
	return moved, fresh, firstAgain, wrap
}

func runStartsRunAgain(rest []*runStartsStep) bool {
	changed := false
	for _, step := range rest {
		switch {
		case step.statement == runStartsCommitStatement && step.ended && !step.failed:
			return false
		case step.statement == runStartsBeginStatement:
			return changed
		}
		changed = changed || step.changed
	}
	return false
}

func runStartsReadsBeforeStoring(steps []*runStartsStep) []runStartsPosition {
	var run []runStartsPosition
	gives := false
	for _, step := range steps {
		switch step.statement {
		case runStartsBeginStatement:
			run, gives = nil, false
		case runStartsTextRead:
			if run = append(run, step.positions...); len(run) > 1 {
				return run
			}
		case runStartsValueWrite, runStartsRecordWrite:
			gives = true
		case runStartsCommitStatement:
			if gives && step.ended && !step.failed {
				return nil
			}
		}
	}
	return run
}

func runStartsPositionAfter(position, other runStartsPosition) bool {
	return position.artifactID > other.artifactID || position.artifactID == other.artifactID && position.number > other.number
}

func (r *runStartsScheduleRun) requireEnd() {
	t := r.t
	t.Helper()
	held := runStartsHeld(t, r.db)
	over := r.over(held)
	for _, artifactID := range slices.Sorted(maps.Keys(r.histories)) {
		if r.deleted[artifactID] {
			continue
		}
		want, got := expectedRunStarts(r.histories[artifactID], r.written[artifactID]), runStartsOutcomes(t, r.db, artifactID)
		if len(got) != len(want) {
			t.Errorf("document %s holds %d versions, want %d", artifactID, len(got), len(want))
			continue
		}
		for i := range want {
			position := runStartsPosition{artifactID, i + 1}
			if over.exempts(position) && got[i].starts == nil && !got[i].unreadable {
				continue
			}
			_, valued := r.written[artifactID][i+1]
			if (got[i].starts == nil) != (want[i].starts == nil) || !maps.Equal(got[i].starts, want[i].starts) || !valued && got[i].unreadable != want[i].unreadable {
				t.Errorf("version %d of %s holds %v, want %v: the process must fill each version but those it need not fill (history %v, values other writers stored %v, versions passed over and still owed %v)",
					i+1, artifactID, got[i], want[i], r.histories[artifactID], r.written[artifactID], over.versions)
			}
		}
	}
	if owed, want := runStartsOwed(t, r.db), len(r.owed(held)) != 0; owed != want {
		t.Errorf("TaskRunStartsOwed reads %t at the end, want %t: versions %v owe their task run starts", owed, want, r.owed(held))
	}
}

func TestTheTaskRunStartsFillFillsEachVersionItMustFillOverGeneratedSchedules(t *testing.T) {
	t.Parallel()
	schedules := runStartsBlockingSchedules()
	for i := range schedules {
		schedules[i].named = true
	}
	for seed := uint64(1); seed <= 16; seed++ {
		schedules = append(schedules, generateRunStartsSchedule(seed))
	}
	for _, schedule := range schedules {
		t.Run(schedule.name, func(t *testing.T) {
			t.Parallel()
			runRunStartsSchedule(t, store.OpenLatestMigratedTestStore(t), schedule)
		})
	}
}

func runStartsBlockingSchedules() []runStartsSchedule {
	second, third, fifth := runStartsDoc(2), runStartsDoc(3), runStartsDoc(5)
	first := runStartsDoc(1)
	return []runStartsSchedule{
		{
			name:      "a deadline in the read of a batch that another writer's value made run again",
			bound:     30 * time.Second,
			histories: map[string][]runStartsVersion{second: {{kind: runStartsUnparsed}, runStartsTask("review")}, third: {runStartsTask("review")}},
			costs:     map[runStartsPosition]time.Duration{{second, 1}: 10 * time.Second, {second, 2}: 21 * time.Second, {third, 1}: time.Second},
			passes: []runStartsPlan{
				{selection: runStartsSelectionCost},
				{selection: runStartsSelectionCost, race: &runStartsRace{write: 1, pick: 1, act: runStartsAct{kind: runStartsActValue, value: `{"review": 1}`}}},
			},
		},
		{
			name:  "an earlier version that waits for a value behind a version whose read outlasts a pass",
			bound: 30 * time.Second,
			histories: map[string][]runStartsVersion{
				first:  {{kind: runStartsNewer, tasks: []string{"review"}}, runStartsTask("review"), runStartsTask("review")},
				second: {runStartsTask("review")},
			},
			costs: map[runStartsPosition]time.Duration{{first, 2}: time.Second, {first, 3}: 31 * time.Second, {second, 1}: time.Second},
			passes: []runStartsPlan{
				{selection: runStartsSelectionCost},
				{selection: runStartsSelectionCost, before: []runStartsAct{{kind: runStartsActValue, position: runStartsPosition{first, 1}, value: `{"review": 1}`}}},
			},
		},
		{
			name:      "versions written behind the start of a pass whose first leg finds none owed",
			bound:     30 * time.Second,
			histories: map[string][]runStartsVersion{second: {runStartsTask("review")}, fifth: {runStartsTask("review")}},
			costs:     map[runStartsPosition]time.Duration{{second, 1}: time.Second, {fifth, 1}: 40 * time.Second},
			passes: []runStartsPlan{
				{selection: runStartsSelectionCost},
				{selection: runStartsSelectionCost, before: []runStartsAct{
					{kind: runStartsActValue, position: runStartsPosition{fifth, 1}, value: `{"review": 1}`},
					{kind: runStartsActAdd, position: runStartsPosition{second, 0}, versions: repeatRunStarts(2, runStartsTask("review")), costs: []time.Duration{10 * time.Second, 21 * time.Second}},
				}},
			},
		},
		{
			name:      "a first read that does not fit the pass of a pass that started at the first document",
			bound:     30 * time.Second,
			histories: map[string][]runStartsVersion{first: repeatRunStarts(2, runStartsTask("review")), second: {runStartsTask("review")}},
			costs:     map[runStartsPosition]time.Duration{{first, 1}: 26 * time.Second, {first, 2}: time.Second, {second, 1}: time.Second},
			passes:    []runStartsPlan{{selection: 5 * time.Second}},
		},
		{
			name:      "a deadline in the write of a pass's first batch",
			bound:     30 * time.Second,
			histories: map[string][]runStartsVersion{first: repeatRunStarts(2, runStartsTask("review")), second: {runStartsTask("review")}},
			costs:     map[runStartsPosition]time.Duration{{first, 1}: time.Second, {first, 2}: time.Second, {second, 1}: time.Second},
			passes:    []runStartsPlan{{selection: runStartsSelectionCost, cut: &runStartsCut{statement: runStartsValueWrite, reads: 1}}},
		},
		{
			name:  "a deadline in the commit of a pass's first batch, whose read found its version waiting",
			bound: 30 * time.Second,
			histories: map[string][]runStartsVersion{
				first:  {{kind: runStartsNewer, tasks: []string{"review"}}, runStartsTask("review")},
				second: {runStartsTask("review")},
			},
			costs: map[runStartsPosition]time.Duration{{first, 2}: time.Second, {second, 1}: time.Second},
			passes: []runStartsPlan{
				{selection: runStartsSelectionCost, cut: &runStartsCut{statement: runStartsCommitStatement, reads: 1}},
				{selection: runStartsSelectionCost},
				{selection: runStartsSelectionCost, before: []runStartsAct{{kind: runStartsActValue, position: runStartsPosition{first, 1}, value: `{"review": 1}`}}},
			},
		},
		{
			name:      "a read that fits a fresh pass after a walk past versions remembered waiting that leaves it no time",
			bound:     30 * time.Second,
			histories: map[string][]runStartsVersion{first: append([]runStartsVersion{{kind: runStartsNewer, tasks: []string{"review"}}}, repeatRunStarts(3, runStartsTask("review"))...)},
			costs:     map[runStartsPosition]time.Duration{{first, 2}: time.Second, {first, 3}: time.Second, {first, 4}: time.Second},
			passes: []runStartsPlan{
				{selection: runStartsSelectionCost},
				{selection: 2 * time.Second, before: []runStartsAct{{kind: runStartsActDocument, position: runStartsPosition{artifactID: second},
					versions: []runStartsVersion{runStartsTask("review")}, costs: []time.Duration{25 * time.Second}}}},
				{selection: 2 * time.Second},
			},
		},
		{
			name:      "a read that fits a fresh pass after a skip of only a version the process passed over",
			bound:     30 * time.Second,
			histories: map[string][]runStartsVersion{first: {runStartsTask("review")}, second: {runStartsTask("review")}},
			costs:     map[runStartsPosition]time.Duration{{first, 1}: 31 * time.Second, {second, 1}: 27 * time.Second},
			passes:    []runStartsPlan{{selection: runStartsSelectionCost}, {selection: 2 * time.Second}, {selection: 2 * time.Second}},
		},
		{
			name:  "a pass whose selections walk only a version the process passed over until its deadline",
			bound: 30 * time.Second,
			histories: map[string][]runStartsVersion{
				first: {runStartsTask("review")}, second: {runStartsTask("review")}, third: {runStartsTask("review")},
			},
			costs: map[runStartsPosition]time.Duration{{first, 1}: 31 * time.Second, {second, 1}: 31 * time.Second, {third, 1}: time.Second},
			passes: []runStartsPlan{
				{selection: runStartsSelectionCost}, {selection: runStartsSelectionCost}, {selection: runStartsSelectionCost}, {selection: 16 * time.Second},
			},
		},
		{
			name:  "an empty committed batch before the pass stored or recorded a version",
			bound: 30 * time.Second,
			histories: map[string][]runStartsVersion{
				first:  {{kind: runStartsNewer, tasks: []string{"review"}}, runStartsTask("review")},
				second: repeatRunStarts(2, runStartsTask("review")),
			},
			costs:  map[runStartsPosition]time.Duration{{first, 2}: time.Second, {second, 1}: time.Second, {second, 2}: time.Second},
			passes: []runStartsPlan{{selection: runStartsSelectionCost}},
		},
		{
			name:      "a deadline in the record write of a pass's first batch",
			bound:     30 * time.Second,
			histories: map[string][]runStartsVersion{first: {{kind: runStartsUnparsed}, runStartsTask("review")}, second: {runStartsTask("review")}},
			costs:     map[runStartsPosition]time.Duration{{first, 1}: time.Second, {first, 2}: time.Second, {second, 1}: time.Second},
			passes:    []runStartsPlan{{selection: runStartsSelectionCost, cut: &runStartsCut{statement: runStartsRecordWrite, reads: 1}}},
		},
		{
			name:      "a deadline in the deletion of the empty form row a batch held",
			bound:     30 * time.Second,
			histories: map[string][]runStartsVersion{first: {{kind: runStartsUnparsed}, runStartsTask("review")}, second: {runStartsTask("review")}},
			costs:     map[runStartsPosition]time.Duration{{first, 1}: time.Second, {first, 2}: time.Second, {second, 1}: time.Second},
			passes:    []runStartsPlan{{selection: runStartsSelectionCost, cut: &runStartsCut{statement: runStartsHoldDelete, reads: 2}}},
		},
		{
			name:  "a read from the selection after a first selection that found nothing and went on from the first document",
			bound: 30 * time.Second,
			histories: map[string][]runStartsVersion{
				first: {{kind: runStartsNewer, tasks: []string{"review"}}, runStartsTask("review"), runStartsTask("review")},
			},
			costs: map[runStartsPosition]time.Duration{{first, 2}: 27 * time.Second, {first, 3}: 31 * time.Second},
			passes: []runStartsPlan{
				{selection: 2 * time.Second},
				{selection: 2 * time.Second},
				{selection: 2 * time.Second, before: []runStartsAct{
					{kind: runStartsActValue, position: runStartsPosition{first, 1}, value: `{"review": 1}`},
					{kind: runStartsActValue, position: runStartsPosition{first, 3}, value: `{"review": 3}`},
				}},
				{selection: 2 * time.Second},
			},
		},
	}
}

func generateRunStartsSchedule(seed uint64) runStartsSchedule {
	random := rand.New(rand.NewPCG(seed, 7368))
	schedule := runStartsSchedule{
		name: fmt.Sprintf("seed %d", seed), bound: 30 * time.Second,
		histories: map[string][]runStartsVersion{}, costs: map[runStartsPosition]time.Duration{},
	}
	var documents []string
	for document := range 2 + random.IntN(4) {
		artifactID := runStartsDoc(10 * (document + 1))
		history := generateRunStartsHistory(random)
		if random.IntN(3) == 0 {
			history = append([]runStartsVersion{{kind: runStartsNewer, tasks: []string{"review"}}}, history...)
		}
		schedule.histories[artifactID] = history
		for number := 1; number <= len(history); number++ {
			schedule.costs[runStartsPosition{artifactID, number}] = generateRunStartsCost(random)
		}
		documents = append(documents, artifactID)
	}
	values := []string{`{}`, `{"review": 1}`, `{"merge": 2, "review": 3}`}
	for pass := range 2 + random.IntN(6) {
		plan := runStartsPlan{selection: []time.Duration{runStartsSelectionCost, 400 * time.Millisecond, 2 * time.Second}[random.IntN(3)]}
		if pass > 0 && random.IntN(100) < 40 {
			artifactID := documents[random.IntN(len(documents))]
			number := 1 + random.IntN(len(schedule.histories[artifactID]))
			if schedule.histories[artifactID][0].kind == runStartsNewer && random.IntN(2) == 0 {
				number = 1
			}
			plan.before = append(plan.before, runStartsAct{kind: runStartsActValue, position: runStartsPosition{artifactID, number}, value: values[random.IntN(len(values))]})
		}
		if pass > 0 && random.IntN(100) < 25 {
			act := runStartsAct{kind: runStartsActAdd, position: runStartsPosition{artifactID: documents[random.IntN(len(documents))]}}
			for range 1 + random.IntN(2) {
				act.versions = append(act.versions, generateRunStartsAddedVersion(random))
				act.costs = append(act.costs, generateRunStartsCost(random))
			}
			plan.before = append(plan.before, act)
		}
		if pass > 0 && random.IntN(100) < 15 {
			act := runStartsAct{kind: runStartsActDocument, position: runStartsPosition{artifactID: runStartsDoc(10*(1+random.IntN(len(documents))) - 5)}}
			for range 1 + random.IntN(4) {
				act.versions = append(act.versions, generateRunStartsAddedVersion(random))
				act.costs = append(act.costs, generateRunStartsCost(random))
			}
			plan.before = append(plan.before, act)
		}
		if random.IntN(100) < 40 {
			cut := runStartsCut{
				statement: []runStartsStatement{runStartsSelection, runStartsTextRead, runStartsValueWrite, runStartsRecordWrite, runStartsHoldDelete, runStartsCommitStatement}[random.IntN(6)],
				reads:     random.IntN(4),
				cancel:    random.IntN(5) == 0,
			}
			if cut.statement != runStartsTextRead && !cut.cancel {
				cut.reads = max(cut.reads, 1)
			}
			plan.cut = &cut
		}
		if random.IntN(100) < 30 {
			race := runStartsRace{write: 1 + random.IntN(2), pick: random.IntN(4), act: runStartsAct{kind: runStartsActValue, value: values[random.IntN(len(values))]}}
			if random.IntN(5) == 0 {
				race.act.kind = runStartsActDelete
			}
			plan.race = &race
		}
		schedule.passes = append(schedule.passes, plan)
	}
	return schedule
}

func generateRunStartsCost(random *rand.Rand) time.Duration {
	switch pick := random.IntN(100); {
	case pick < 55:
		return time.Duration(10+random.IntN(990)) * time.Millisecond
	case pick < 80:
		return time.Duration(1000+random.IntN(7000)) * time.Millisecond
	case pick < 92:
		return time.Duration(8000+random.IntN(19000)) * time.Millisecond
	case pick < 97:
		return time.Duration(27000+random.IntN(2900)) * time.Millisecond
	}
	return time.Duration(31000+random.IntN(19000)) * time.Millisecond
}

func generateRunStartsAddedVersion(random *rand.Rand) runStartsVersion {
	switch pick := random.IntN(100); {
	case pick < 60:
		return runStartsTask([][]string{{"review"}, {"merge"}, {"review", "merge"}}[random.IntN(3)]...)
	case pick < 75:
		return runStartsVersion{kind: runStartsNoTask}
	case pick < 85:
		return runStartsVersion{kind: runStartsEmpty}
	}
	return runStartsVersion{kind: runStartsUnparsed}
}
