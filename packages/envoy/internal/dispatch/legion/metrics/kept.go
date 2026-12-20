package metrics

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
)

// Kept is what one Legion facts consumer keeps of each issue's inputs between its computations
// (dispatch://INFRA-4847, R9; INFRA-7766's R6), so a computation reads the inputs of the issues
// its consumer's feeds named and the observations written since its last computation, and not the
// whole history of every issue of its scope (ReadIssues). The consumer owns it: one per process,
// held only while that process's passes follow each other, and every rule of when an input stops
// being true (Forget, ForgetProject, ForgetKeyed, Clear) is the consumer's, which reads the feeds
// that say so (legionfacts' keptInputs).
//
// It keeps three parts of each issue of a project, each held or not on its own, and nothing a
// computation derives from them:
//
//   - the observations: every mark legion_observations holds of the issue, by field, as
//     readObservations reads them. A computation reads the rows written after the newest id the
//     kept marks cover (through) and adds each to the issue it names (readObservationsSince), so
//     no input of a feed takes them away.
//   - the keyed inputs: the first event of each role, the handoffs, the status marks, the ask turns
//     with the title of the session that opened each, the runs and plans with the counts of their
//     tuples, and the merge time, each as its read answers it for the issue alone.
//   - whether the issue carries Legion phase work (legion.PhaseWorkOf), which the tree walk reads
//     of an issue the scope holds and of the issues above each filing.
//
// The tree each issue stands in, its children, the ask turns that count for it and its place in
// the waiting line are a computation's own, from the project's reads it makes every time (read).
//
// Its memory is bounded by budget, a count of the rows it holds: each issue it holds is a row, and
// each mark and each row of a keyed input is one more. An issue it holds for its phase work alone,
// as the issues above a filing are, so costs the budget a row like any other, and no issue it holds
// costs nothing. A computation that leaves it over its budget forgets the issues used longest ago,
// whole, until it holds at most nine tenths of the budget, and a forgotten issue is read cold the
// next time a computation's scope holds it.
//
// It holds no part of an issue longer than KeptAge after the computation that read that part: a
// computation forgets each part, of each issue it asks about, that was read that long before its
// own moment (age), and reads that part cold. Each part ages from its own read, so the phase work
// read for an issue above a filing does not age the issue's history, which a later computation
// read whole. An input of an issue no feed names can move, an event's status rewritten in place in
// the log among them, and the age bounds how long a computation answers from the input it held.
//
// It is not safe for concurrent use: the consumer's passes run one at a time, and a computation
// plans its reads before they start and keeps their answers after they all end (read).
type Kept struct {
	budget  int
	rows    int
	issues  map[keptKey]*keptIssue
	through int64
	used    uint64
	marked  int
	values  map[string]string
}

// KeptAge is how long after Kept read a part of an issue a computation still answers from it: an
// hour, so a process reads each issue's history it keeps whole again at most once an hour (Kept),
// against the thousands of computations an hour production runs (dispatch://INFRA-4847, R9: about
// 2,700 an hour on 2026-12-18).
const KeptAge = time.Hour

// keptKey is one issue of one project: the observations of an issue are its project's daemon's
// (readObservations reads them by project), and every other input of it is read by its key alone.
type keptKey struct{ project, issue string }

// keptIssue is what Kept holds of one issue: its observations (nil where not held), its keyed
// inputs (nil where not held), its phase work where phaseKnown, the moment of the computation that
// read each of the three, from which that part ages out (KeptAge), how many rows it holds and the
// computation that last used it.
type keptIssue struct {
	observed   map[string][]Mark
	keyed      *keyedInputs
	phaseKnown bool
	phaseWork  bool
	observedAt time.Time
	keyedAt    time.Time
	phaseAt    time.Time
	rows       int
	used       uint64
}

// keyedInputs is an issue's inputs that its own reads by key answer, as Issue holds them, and its
// ask turns before the tree rule keeps the ones that count (askTurn).
type keyedInputs struct {
	firstRoleEvent map[string]time.Time
	handoffs       []Handoff
	statusMarks    []Mark
	runs           []StepRun
	runTuples      int64
	plans          []RunPlan
	planTuples     int64
	askTurns       []askTurn
	mergedAt       *time.Time
}

// rows is how many rows the keyed inputs hold, one for the merge time and the counts.
func (k *keyedInputs) rows() int {
	return 1 + len(k.firstRoleEvent) + len(k.handoffs) + len(k.statusMarks) + len(k.runs) + len(k.plans) + len(k.askTurns)
}

// internedValueBytes is the longest observation value Kept shares between the marks that hold
// it, and internedValues the most values it shares: the values a daemon repeats (a claim's
// `"working"`, a phase, a slot) are short and few, and a longer one (a wait's reason) is kept as
// read.
const (
	internedValueBytes = 64
	internedValues     = 4096
)

// NewKept is an empty Kept that holds at most budget rows.
func NewKept(budget int) *Kept {
	return &Kept{budget: budget, issues: map[keptKey]*keptIssue{}, values: map[string]string{}}
}

// Rows is how many rows the kept inputs hold, and Issues how many issues hold any.
func (k *Kept) Rows() int   { return k.rows }
func (k *Kept) Issues() int { return len(k.issues) }

// Forget takes the keyed inputs and the phase work of each of keys of project away: an input of
// the issue that its observations do not carry moved, or may have (legionfacts' readPage). Its
// observations stay.
func (k *Kept) Forget(project string, keys []string) {
	for _, key := range keys {
		if one := k.issues[keptKey{project, key}]; one != nil {
			k.forgetKeyed(keptKey{project, key}, one)
		}
	}
}

// ForgetKeyed takes the keyed inputs and the phase work of every issue away, and keeps every
// issue's observations: a workflow write may have committed while no listener heard its signal
// (legionfacts' WorkflowSignals.compare).
func (k *Kept) ForgetKeyed() {
	for key, one := range k.issues {
		k.forgetKeyed(key, one)
	}
}

// ForgetProject takes every input of every issue of project away: the project is read whole, which
// is how an input no feed names reaches the stored rows (legionfacts' legionProjects).
func (k *Kept) ForgetProject(project string) {
	for key, one := range k.issues {
		if key.project == project {
			k.drop(key, one)
		}
	}
}

// Clear takes everything away, the newest id the observations cover with it: the process cannot
// know what moved since its last pass (legionfacts' keptInputs.judge).
func (k *Kept) Clear() {
	clear(k.issues)
	clear(k.values)
	k.rows, k.marked, k.through = 0, 0, 0
}

// forgetKeyed takes one issue's keyed inputs and phase work away, and the issue where it then
// holds nothing.
func (k *Kept) forgetKeyed(key keptKey, one *keptIssue) {
	if one.keyed != nil {
		k.account(one, -one.keyed.rows())
		one.keyed = nil
	}
	one.phaseKnown, one.phaseWork = false, false
	if one.observed == nil {
		k.drop(key, one)
	}
}

// drop takes one issue away whole.
func (k *Kept) drop(key keptKey, one *keptIssue) {
	k.account(one, -one.rows)
	if one.observed != nil {
		k.marked--
	}
	delete(k.issues, key)
}

// account adds rows to what one issue and Kept hold.
func (k *Kept) account(one *keptIssue, rows int) {
	one.rows += rows
	k.rows += rows
}

// keptPlan is what one computation reads cold, which Kept does not hold: the scope's issues
// whose keyed inputs it reads (keyed) and whose observations it reads whole (observed), and the
// issues whose phase work it reads (phase). since is whether it reads the observations written
// after through, and otherwise it reads the newest id the log holds (readObservationsSince).
type keptPlan struct {
	keyed, observed, phase []string
	since                  bool
	through                int64
}

// plan is what a computation of project over scope, which asks the tree rule about the issues
// placed, reads cold. A nil Kept holds nothing and keeps nothing, so every issue is cold and the
// computation reads no observation by id (ReadProject).
func (k *Kept) plan(project string, scope, placed []string) keptPlan {
	if k == nil {
		return keptPlan{keyed: scope, observed: scope, phase: placed}
	}
	plan := keptPlan{keyed: []string{}, observed: []string{}, phase: []string{}, since: k.marked > 0, through: k.through}
	for _, key := range scope {
		one := k.issues[keptKey{project, key}]
		if one == nil || one.keyed == nil {
			plan.keyed = append(plan.keyed, key)
		}
		if one == nil || one.observed == nil {
			plan.observed = append(plan.observed, key)
		}
	}
	for _, key := range placed {
		if one := k.issues[keptKey{project, key}]; one == nil || !one.phaseKnown {
			plan.phase = append(plan.phase, key)
		}
	}
	return plan
}

// keptMark is one row of legion_observations a computation read by its id, after the newest id
// the kept marks covered (readObservationsSince).
type keptMark struct {
	project, issue, field string
	mark                  Mark
}

// keep takes what a computation of project read cold into Kept, adds the observations it read by
// id to the issues Kept held before it, and gives the population, from Kept, every input it did
// not read: the keyed inputs of each issue of scope plan.keyed leaves out, with their ask turns
// before the tree rule keeps any, the observations of each plan.observed leaves out, and the phase
// work of each issue of placed plan.phase leaves out. through is the newest id of
// legion_observations the computation's snapshot holds, which the kept marks cover from now on.
// Each part it takes is read at the population's moment (population.To), from which that part ages
// out (KeptAge); the rows read by id add to held marks and age nothing. Each issue the computation
// used is the newest used, and the issues used longest ago are forgotten until Kept is within its
// budget.
func (k *Kept) keep(project string, population *Population, plan keptPlan, since []keptMark, through int64, scope, placed []string) {
	k.used++
	for _, row := range since {
		one := k.issues[keptKey{row.project, row.issue}]
		if one == nil || one.observed == nil {
			continue
		}
		marks := one.observed[row.field]
		at := slices.IndexFunc(marks, func(held Mark) bool { return held.At.After(row.mark.At) })
		mark := Mark{At: row.mark.At, Value: k.intern(row.mark.Value)}
		if at < 0 {
			marks = append(marks, mark)
		} else {
			marks = slices.Insert(marks, at, mark)
		}
		one.observed[row.field] = marks
		k.account(one, 1)
	}
	k.through = max(k.through, through)

	turns := map[string][]askTurn{}
	for _, turn := range population.askTurns {
		turns[turn.issue] = append(turns[turn.issue], turn)
	}
	for _, key := range plan.observed {
		issue := population.Issues[key]
		if issue == nil {
			continue
		}
		one := k.issue(project, key)
		observed := make(map[string][]Mark, len(issue.Observed))
		rows := 0
		for field, marks := range issue.Observed {
			for index := range marks {
				marks[index].Value = k.intern(marks[index].Value)
			}
			observed[field] = slices.Clone(marks)
			rows += len(marks)
		}
		issue.Observed = observed
		one.observed, one.observedAt = observed, population.To
		k.marked++
		k.account(one, rows)
	}
	for _, key := range plan.keyed {
		issue := population.Issues[key]
		if issue == nil {
			continue
		}
		one := k.issue(project, key)
		one.keyed = &keyedInputs{
			firstRoleEvent: issue.FirstRoleEvent, handoffs: issue.Handoffs, statusMarks: issue.StatusMarks,
			runs: issue.Runs, runTuples: issue.RunTuples, plans: issue.Plans, planTuples: issue.PlanTuples,
			askTurns: turns[key], mergedAt: issue.MergedAt,
		}
		one.keyedAt = population.To
		k.account(one, one.keyed.rows())
	}
	for _, key := range plan.phase {
		if population.Issues[key] == nil {
			continue
		}
		one := k.issue(project, key)
		_, carries := population.phaseWork[key]
		one.phaseKnown, one.phaseWork, one.phaseAt = true, carries, population.To
	}

	if population.phaseWork == nil {
		population.phaseWork = map[string]struct{}{}
	}
	read := func(keys []string) map[string]bool {
		set := make(map[string]bool, len(keys))
		for _, key := range keys {
			set[key] = true
		}
		return set
	}
	keyed, observed, phase := read(plan.keyed), read(plan.observed), read(plan.phase)
	for _, key := range scope {
		issue, one := population.Issues[key], k.issues[keptKey{project, key}]
		if issue == nil || one == nil {
			continue
		}
		one.used = k.used
		if !keyed[key] && one.keyed != nil {
			held := one.keyed
			issue.FirstRoleEvent, issue.Handoffs, issue.StatusMarks = held.firstRoleEvent, held.handoffs, held.statusMarks
			issue.Runs, issue.RunTuples, issue.Plans, issue.PlanTuples = held.runs, held.runTuples, held.plans, held.planTuples
			issue.MergedAt = held.mergedAt
			population.askTurns = append(population.askTurns, held.askTurns...)
		}
		if !observed[key] && one.observed != nil {
			issue.Observed = one.observed
		}
	}
	for _, key := range placed {
		one := k.issues[keptKey{project, key}]
		if one == nil {
			continue
		}
		one.used = k.used
		if !phase[key] && one.phaseKnown && one.phaseWork {
			population.phaseWork[key] = struct{}{}
		}
	}
	k.evict()
}

// issue is the kept issue of key of project, made where Kept holds none and charged the row every
// issue Kept holds costs its budget.
func (k *Kept) issue(project, key string) *keptIssue {
	one := k.issues[keptKey{project, key}]
	if one == nil {
		one = &keptIssue{}
		k.issues[keptKey{project, key}] = one
		k.account(one, 1)
	}
	return one
}

// age forgets each part of each issue of keys of project that Kept read KeptAge or more before now,
// so the computation at now reads that part cold, and the issue where it then holds no part. A nil
// Kept holds nothing.
func (k *Kept) age(project string, keys []string, now time.Time) {
	if k == nil {
		return
	}
	old := func(at time.Time) bool { return now.Sub(at) >= KeptAge }
	for _, key := range keys {
		id := keptKey{project, key}
		one := k.issues[id]
		if one == nil {
			continue
		}
		if one.observed != nil && old(one.observedAt) {
			marks := 0
			for _, field := range one.observed {
				marks += len(field)
			}
			k.account(one, -marks)
			one.observed = nil
			k.marked--
		}
		if one.keyed != nil && old(one.keyedAt) {
			k.account(one, -one.keyed.rows())
			one.keyed = nil
		}
		if one.phaseKnown && old(one.phaseAt) {
			one.phaseKnown, one.phaseWork = false, false
		}
		if one.observed == nil && one.keyed == nil && !one.phaseKnown {
			k.drop(id, one)
		}
	}
}

// intern is value, shared with every mark Kept holds of the same value where it is short.
func (k *Kept) intern(value string) string {
	if len(value) > internedValueBytes {
		return value
	}
	if held, ok := k.values[value]; ok {
		return held
	}
	if len(k.values) < internedValues {
		k.values[value] = value
	}
	return value
}

// evict forgets the issues used longest ago, whole, while Kept holds more than its budget, down
// to nine tenths of it, so a computation just over the budget does not forget an issue on every
// computation after it.
func (k *Kept) evict() {
	if k.rows <= k.budget {
		return
	}
	keys := make([]keptKey, 0, len(k.issues))
	for key := range k.issues {
		keys = append(keys, key)
	}
	slices.SortFunc(keys, func(a, b keptKey) int {
		if c := cmp.Compare(k.issues[a].used, k.issues[b].used); c != 0 {
			return c
		}
		return cmp.Or(cmp.Compare(a.project, b.project), cmp.Compare(a.issue, b.issue))
	})
	target := k.budget - k.budget/10
	for _, key := range keys {
		if k.rows <= target {
			return
		}
		k.drop(key, k.issues[key])
	}
}

// observationsSincePage is the most rows one statement of readObservationsSince reads: the
// statement is sent again after a full page, so a computation after a long gap reads every row
// written since, a page at a time, and the plan of each page is a range of the primary key under a
// generic plan as under the plan for its values.
const observationsSincePage int64 = 10000

// newestObservationStatement is readObservationsSince's read of the newest id of
// legion_observations, one backward probe of its primary key: a text of its own, so a reader of
// the instance's statements tells it from the feed's read of the log's head.
const newestObservationStatement = `select coalesce(max(observation.id), 0) from legion_observations observation`

// readObservationsSince reads, in tx, the rows of legion_observations the computation adds to the
// issues Kept holds, and the newest id of the log tx's snapshot holds, which the kept marks cover
// once the computation keeps them (Kept.keep). Where Kept holds marks of some issue (plan.since)
// it reads every row after plan.through, of every project, in id order, a page at a time, through
// the primary key: the rows written since the process's last computation, each read once over the
// computations of the process. Otherwise it reads the newest id alone (newestObservationStatement),
// and the computation reads each issue of its scope whole (readObservations).
//
// Every insert this build makes into legion_observations takes the observations' lock right before
// it draws its ids and holds it to its commit (legion.ObservationsLockKey), so the ids are commit
// order: a snapshot that holds a row holds every row of a lower id, and the rows after the newest
// id a snapshot held are exactly the rows it did not hold. The previous release's intake takes no
// such lock, and a row it commits below an id a computation read is one the kept marks miss until
// the project is read whole, which the consumer does once no process of another build serves
// (legionfacts' legionProjects), and which forgets the project's kept inputs (Kept.ForgetProject).
func readObservationsSince(ctx context.Context, tx pgx.Tx, plan keptPlan) ([]keptMark, int64, error) {
	if !plan.since {
		var newest int64
		if err := tx.QueryRow(ctx, newestObservationStatement).Scan(&newest); err != nil {
			return nil, 0, fmt.Errorf("read the newest Legion observation: %w", err)
		}
		return nil, newest, nil
	}
	var since []keptMark
	through := plan.through
	for {
		rows, err := tx.Query(ctx, `
			select id, project, issue_key, field, value::text, observed_at
			from legion_observations
			where id > $1
			order by id
			limit $2
		`, through, observationsSincePage)
		if err != nil {
			return nil, 0, fmt.Errorf("read the Legion observations after %d: %w", through, err)
		}
		var read int64
		var row keptMark
		var id int64
		if _, err := pgx.ForEachRow(rows, []any{&id, &row.project, &row.issue, &row.field, &row.mark.Value, &row.mark.At}, func() error {
			since = append(since, row)
			through, read = id, read+1
			return nil
		}); err != nil {
			return nil, 0, fmt.Errorf("read the Legion observations after %d: %w", plan.through, err)
		}
		if read < observationsSincePage {
			return since, through, nil
		}
	}
}
