package cievents

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// The reasons a Gap gives.
const (
	// GapUnresolved: two completed states of the run differ and no read answer has settled them.
	GapUnresolved = "unresolved"
	// GapBodyOmitted: the lane carried a delivery of the run or suite as a marker, its body left
	// out, and no read answer since has read it.
	GapBodyOmitted = "body_omitted"
	// GapGone: GitHub answered 404 or 410 to a read of the run or suite itself.
	GapGone = "gone"
	// GapSuiteMissing: a suite's completion is owed. The newest workflow-run attempt of the suite
	// the record holds is stored completed, and either a stored run names the suite and the record
	// does not hold it, or the record holds it not completed by that attempt (Suite.Current
	// false).
	GapSuiteMissing = "suite_missing"
	// GapSuiteRunning: the suite runs: a stored run names a suite
	// the record does not hold and the newest attempt of that suite it holds is not completed (or
	// none is held), or the record holds the suite not completed by its newest attempt
	// (Suite.Current false: in progress, or completed by an earlier attempt) and that attempt is
	// not stored completed. A held suite of another App that no stored run names is no gap: GitHub
	// queues one on every push for each App that may write checks (Suite.canHold). GitHub sends a
	// GitHub Actions suite's check_suite only once it completes, so this gap is normal while the
	// suite runs.
	GapSuiteRunning = "suite_running"
	// GapNoWorkflowRun: a GitHub Actions suite with no workflow-run attempt whose check_suite_id is
	// its id.
	GapNoWorkflowRun = "no_workflow_run"
	// GapAttemptMissing: a GitHub Actions suite whose attempts do not run from 1 without a hole.
	GapAttemptMissing = "attempt_missing"
	// GapSuiteShort: a suite whose current completion counts more runs of its newest attempt than
	// the record holds (Suite.Short).
	GapSuiteShort = "suite_short"
	// GapRepairGaveUp: the repair read an object it owed and gave up 24 hours after the event that
	// made it owed (ci_repair_needs' gave_up_at), the object still owed.
	GapRepairGaveUp = "repair_gave_up"
	// GapStatusBeforeLaneGap: at an open pull request's current head or a merge-group head, a status
	// context that nothing proves since the greatest gap_to of the recorded lane gaps
	// (ci_event_gaps): a newer status of it may have been lost in the gap. A newer status proves
	// it, and at an open head an answer that holds a status of it (StatusHandler). A context with a
	// marker alone holds no status, and has its marker's gap alone (GapBodyOmitted).
	GapStatusBeforeLaneGap = "status_before_lane_gap"
	// GapLaneNotActive: no activation of the lane is recorded yet (ci_lane_controls), so the
	// record reads no head whole. It touches every name of the head.
	GapLaneNotActive = "lane_not_active"
	// GapLaneSuspended: the lane's latest control is a suspension, recorded before copies went off,
	// so the record reads no head whole until the next activation. It touches every name.
	GapLaneSuspended = "lane_suspended"
	// GapLaneNotServing: the operator has not recorded that the latest activation serves
	// (SetServing), which needs its full backfill, so the record reads no head whole. It touches
	// every name. The backfill that comes before that record asks without it (Head.AsServed).
	GapLaneNotServing = "lane_not_serving"
	// GapBeforeActivation: a stored fact whose GitHub source time is not more than 5 minutes after
	// the latest activation's time, or unknown: no proof that it is the newest
	// of its name or context, since a newer one may have come while the lane did not carry every
	// delivery. The source time is a status's created_at, a check run's suite's created_at (never
	// the run's started_at, which its App may set), a suite's created_at, and a workflow run
	// attempt's run_started_at, a job's that of its own attempt. A fact of the same name or context
	// made after supersedes it, and a complete backfill read made after the activation clears every
	// such gap of the head (ci_lane_covers).
	GapBeforeActivation = "before_activation"
	// GapHeadBeforeActivation: the head as a whole is held after the latest activation:
	// it holds a fact made before the activation by its GitHub source time, or held one
	// that a newer fact replaced (ci_lane_head_holds), so deliveries of it may have been lost before
	// the activation. It touches every name, and only a complete backfill read made after the
	// activation (ci_lane_covers) clears it.
	GapHeadBeforeActivation = "head_before_activation"
	GapCICopyNotApplied     = "ci_copy_not_applied"
)

// Gap is one entry of Head.Missing: what keeps the names it touches from reading as passed.
// SuiteID is the check suite it is of (0 where unknown or for a status context); Name the check-run
// name or status context it touches, "" where its names are not known; Reason one of the Gap
// reasons. FromStatus says a commit status alone holds it: a status context's own gap, or the head
// held as a whole by statuses alone. The check selection leaves such a gap out (Head.Checks), since
// a commit status proves no check; the merge window and the backfill read it.
type Gap struct {
	SuiteID    int64
	Name       string
	Reason     string
	FromStatus bool
}

// Head is the CI record of one head (lower(repo), sha): every run the record holds a state of,
// ordered by check-run id; every suite it holds a state of, ordered by id; Placed, the attempt of
// its suite's workflow run each run id is placed in, by the run's ci_workflow_jobs row or else the
// filter=latest listing that named it (listed_attempt), and no run's attempt inferred from its id;
// UnheldAttempts, the newest workflow-run attempt it holds of each suite that a run names and it
// does not hold;
// Statuses, the newest status of each context the record holds a status of, in any state, with no
// creator, by context;
// Known, whether the record holds any row of the head; StatusOnly, whether its only rows are
// commit statuses; Missing, its gaps; and Generation, the stream sequence of the newest stream
// position among its rows, epoch first.
type Head struct {
	Runs           []cievidence.CheckRun
	Suites         []Suite
	Placed         map[int64]int
	UnheldAttempts map[int64]int
	Statuses       []cievidence.Status
	Known          bool
	StatusOnly     bool
	Missing        []Gap
	Generation     uint64
	StreamEpoch    int64
}

// Suite is one check suite as the record holds it: the fields check_suite owns; its
// newest attempt, the highest run_attempt of the workflow-run attempts whose own check_suite_id is
// its id (1 with none held); CompletedAttempt, the newest attempt the record held when it stored the
// suite's completed state (0 while it is not stored completed); and Workflow, the facts its workflow
// run's attempts give, nil for a suite no attempt names (a suite of another App).
//
// Current and Short are the store's rule, the one the CI repair's needs read too (the functions
// ci_suite_current and ci_suite_short). Current: the suite is stored completed by its newest
// attempt n. For n = 1 a completion always is; for n > 1 it is where its updated_at is after attempt
// n's run_started_at; where the two are the same second, or the start is not stored, lane order
// decides: the completion is current only where the intake stored it after attempt n's row
// (CompletedAttempt >= n) and no run placed in attempt n started or completed after its updated_at.
// A completion that is not current is an earlier attempt's, and the suite reads as running. Short:
// a current completion holds fewer check-run ids of its newest attempt than its
// latest_check_runs_count: for attempt 1 every held id of the suite counts (every held
// id of a suite of another App, which has no attempts); for a later attempt n only the ids placed in
// attempt n (Head.Placed). Names play no part.
type Suite struct {
	ID, AppID                                   int64
	AppSlug, Status, Conclusion, HeadBranch     string
	LatestRuns, NewestAttempt, CompletedAttempt int
	ListsPullRequest                            bool
	UpdatedAt                                   time.Time
	Workflow                                    *Workflow
	Current, Short                              bool
}

// Workflow is what a suite's workflow-run attempts say of it: the newest attempt's workflow file,
// event and run id, and the attempts, oldest first, the newest 100.
type Workflow struct {
	Path, Event string
	RunID       int64
	Attempts    []Attempt
}

// Attempt is one attempt of a suite's workflow run: its number, its first start (zero where none is
// stored), and whether it is stored completed.
type Attempt struct {
	Number    int
	StartedAt time.Time
	Completed bool
}

// Whole reports whether no gap touches any name of the head.
func (h Head) Whole() bool { return len(h.Missing) == 0 }

// AsServed is h as it reads once the operator serves the latest activation: without the gap of a
// lane that does not serve.
func (h Head) AsServed() Head {
	h.Missing = slices.DeleteFunc(slices.Clone(h.Missing), func(gap Gap) bool { return gap.Reason == GapLaneNotServing })
	return h
}

// Touched is the first gap that touches the check-run name or status context name, and whether one
// does. A gap of a name touches that name; a gap whose names are not known touches every name of its
// suite and every name the record does not hold at the head, or every name where its suite is
// unknown.
func (h Head) Touched(name string) (Gap, bool) {
	for _, gap := range h.Touching(name) {
		return gap, true
	}
	return Gap{}, false
}

// Touching is every gap that touches the check-run name or status context name, in the order the
// record holds them. A caller that knows the App a name's runs must carry reads each gap's suite
// to leave out a suite of another App, whose runs prove nothing for the name (SelectionInput).
func (h Head) Touching(name string) []Gap {
	var touching []Gap
	for _, gap := range h.Missing {
		switch {
		case gap.Name != "":
			if gap.Name == name {
				touching = append(touching, gap)
			}
		case gap.SuiteID == 0 || !h.holds(name, 0) || h.holds(name, gap.SuiteID):
			touching = append(touching, gap)
		}
	}
	return touching
}

func (h Head) holds(name string, suiteID int64) bool {
	if suiteID == 0 && slices.ContainsFunc(h.Statuses, func(status cievidence.Status) bool { return status.Context == name }) {
		return true
	}
	return slices.ContainsFunc(h.Runs, func(run cievidence.CheckRun) bool {
		return run.Name == name && (suiteID == 0 || run.CheckSuiteID == suiteID)
	})
}

// ReadCheckRunIdentity returns the recorded name and head commit of a repository's check run.
// It returns pgx.ErrNoRows when the record lacks either field.
func ReadCheckRunIdentity(ctx context.Context, q store.Queryer, repo string, id int64) (name, headSHA string, err error) {
	err = q.QueryRow(ctx, `select name, head_sha from ci_check_runs
		where check_run_id = $1 and lower(repo) = lower($2) and not stub and name <> '' and head_sha <> ''`,
		id, repo).Scan(&name, &headSHA)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return "", "", fmt.Errorf("cievents: read check run %d of %s: %w", id, repo, err)
	}
	return name, headSHA, err
}

// SuiteEvents is the event that started each suite of the head's check runs that a workflow run is
// stored for, by suite id. It names a suite that still runs too, which Suites leaves out.
func (h Head) SuiteEvents(ctx context.Context, q store.Queryer) (map[int64]string, error) {
	var ids []int64
	for _, run := range h.Runs {
		ids = append(ids, run.CheckSuiteID)
	}
	attempts, err := collect(ctx, q, suiteAttempts, (*attemptRow).scanTargets, ids)
	if err != nil {
		return nil, fmt.Errorf("cievents: read the events of %d suites: %w", len(ids), err)
	}
	events := map[int64]string{}
	for _, attempt := range attempts {
		events[attempt.CheckSuiteID] = attempt.Event
	}
	return events, nil
}

// HeadRef names a head by its repository, as owner/name, and its commit.
type HeadRef struct{ Repo, SHA string }

type askedHeads struct{ repos, shas []string }

func askHeads(refs []HeadRef) askedHeads {
	asked := askedHeads{repos: make([]string, len(refs)), shas: make([]string, len(refs))}
	for i, ref := range refs {
		asked.repos[i], asked.shas[i] = ref.Repo, ref.SHA
	}
	return asked
}

func (a askedHeads) String() string {
	if len(a.shas) == 1 {
		return a.repos[0] + "@" + a.shas[0]
	}
	return strconv.Itoa(len(a.shas)) + " heads"
}

const eachAsked = `unnest($1::text[], $2::text[]) with ordinality asked(repo, sha, place)`

const askedRepositories = `asked as materialized (select * from ` + eachAsked + `),
	named as materialized (
		select repo, public.ci_evidence_repository_id(repo) as id from (select distinct repo from asked) repository)`

const runsOfHead = `select ` + runSelect + ` from ci_check_runs
		where head_sha = asked.sha and (lower(repo) = lower(asked.repo) or repository_id = named.id) offset 0`

const headRows = `with ` + askedRepositories + `
	select asked.place, run.*
	from asked join named on named.repo = asked.repo cross join lateral (
		` + runsOfHead + `) run
	order by asked.place, run.check_run_id`

const jobAttempts = `select job_id, run_attempt from ci_workflow_jobs where job_id = any($1)`

type jobAttempt struct {
	id      int64
	attempt int
}

func (r *jobAttempt) scanTargets() []any { return []any{&r.id, &r.attempt} }

const headSuites = `with held as materialized (
		select asked.place, suite.* from ` + eachAsked + ` cross join lateral (
			select * from ci_check_suites where lower(repo) = lower(asked.repo) and head_sha = asked.sha offset 0) suite),
	elsewhere as materialized (
		select place, id from unnest($3::bigint[], $4::bigint[]) named(place, id)
		where (place, id) not in (select place, check_suite_id from held))
	select place, ` + suiteSelect + ` from (
		select * from held
		union all
		select elsewhere.place, suite.* from elsewhere cross join lateral (
			select * from ci_check_suites where check_suite_id = elsewhere.id offset 0) suite) suite
	order by place, check_suite_id`

const completedSuites = `select check_suite_id, rule.current, rule.current and ci_suite_short(check_suite_id, latest_check_runs_count)
	from ci_check_suites cross join lateral (
		select ci_suite_current(check_suite_id, updated_at, completed_attempt) as current offset 0) rule
	where check_suite_id = any($1)`

type completedSuite struct {
	id             int64
	current, short bool
}

func (r *completedSuite) scanTargets() []any { return []any{&r.id, &r.current, &r.short} }

const suiteAttempts = `select ` + attemptSelect + ` from ci_workflow_runs where check_suite_id = any($1) and not stub
	order by check_suite_id, run_attempt, run_id`

// Read is the CI record of repo (owner/name) at the commit sha: its runs, suites and
// placements, and Missing, every gap:
//
//   - a run the record holds unresolved, stored from a marker with no read since (body omitted),
//     or gone: a run of known name touches its own name; a gone run touches every name of its
//     suite; a run the record knows no name or suite of touches every name;
//   - a stored run names a suite the record does not hold (GapSuiteRunning while the newest
//     workflow-run attempt of the suite the record holds is not completed, else GapSuiteMissing);
//   - a GitHub Actions suite with no workflow-run attempt, or whose attempts do not run from 1
//     without a hole (the run keeps its newest 100, so a suite holding 100 counts from its oldest);
//   - a suite held but not completed by its newest attempt (Suite.Current), where it is GitHub
//     Actions' or names no App, or a stored run names it: GapSuiteMissing where that attempt is
//     stored completed, else GapSuiteRunning;
//   - a suite completed by its newest attempt and short of its runs (Suite.Short);
//   - a suite stored from a marker with no read since, or gone;
//   - a status context stored from a marker with no later status of it since (GapBodyOmitted);
//   - at an open pull request's current head or a merge-group head, a status context that nothing
//     proves since the greatest gap_to of the recorded lane gaps (GapStatusBeforeLaneGap);
//   - an object whose repair gave up (GapRepairGaveUp, readGaveUp);
//   - while the lane is active and no backfill read made after its latest activation covered the
//     head, each stored fact made before that activation by its GitHub source time, of a name or
//     context no fact made after supersedes (GapBeforeActivation): a status context touches its
//     context; a check run, and a job, its run's name; a suite, and a workflow run attempt, its
//     suite's names;
//   - the lane's gap, added after every other gap, so a name's own gap is the one Touched answers:
//     before the first activation (GapLaneNotActive), while suspended (GapLaneSuspended) or until
//     the operator serves the latest activation (GapLaneNotServing).
//
// A suite's gap touches its suite's names and every name the record does not hold at the head; a
// status context's gap touches that context. A stub row is no object of the head: a stub suite reads
// as a suite the record does not hold, and a gone stub of a run touches the names of the suite its
// workflow job names, and every name where none does.
func Read(ctx context.Context, q store.Queryer, repo, sha string) (Head, error) {
	heads, err := ReadHeads(ctx, q, []HeadRef{{Repo: repo, SHA: sha}})
	if err != nil {
		return Head{}, err
	}
	return heads[0], nil
}

type headRecord struct {
	Head
	lane         laneState
	cutoff       time.Time
	ruled        bool
	held         []runRow
	gone         []*runRow
	named        []int64
	stored       map[int64]bool
	suiteCreated map[int64]*time.Time
	marks        []Gap
	newest       position
	laneHolds    []Gap
	anyBefore    bool
	anyRead      bool
}

type snapshots interface {
	InSnapshot(ctx context.Context, read func(pgx.Tx) error) error
}

// ReadHeads is what Read answers for each of refs, in their order. The number of its statements does not grow with refs, so a
// statement that fails leaves every head unread.
//
// It asks ci_repair_needs, which is slow, only about a head that can have a given-up repair. A repair gives up on an object only after
// a read of it, and what it owes either leaves a gap of its own in the record or is a run or a workflow run's attempt that is a stub
// or not completed. It asks the store's functions ci_suite_current and ci_suite_short only about a suite that its first attempt and
// the head's runs do not prove complete.
//
// Its statements share one snapshot. A job that the intake stored between the read of the runs and the read of their suites would
// complete the suite and be missing from the runs, so a head with a failed job would read as passed. Where q is a store.Pool, the
// snapshot is ReadHeads' own. A caller's transaction must be REPEATABLE READ or SERIALIZABLE: in any other, each statement has a
// snapshot of its own, and ReadHeads refuses to answer. ReadEvidence answers there.
func ReadHeads(ctx context.Context, q store.Queryer, refs []HeadRef) ([]Head, error) {
	if len(refs) == 0 {
		return nil, nil
	}
	pool, opens := q.(snapshots)
	if !opens {
		return readHeads(ctx, q, refs)
	}
	var heads []Head
	err := pool.InSnapshot(ctx, func(tx pgx.Tx) (err error) {
		heads, err = readHeads(ctx, tx, refs)
		return err
	})
	return heads, err
}

func readHeads(ctx context.Context, q store.Queryer, refs []HeadRef) ([]Head, error) {
	asked := askHeads(refs)
	lanes, err := lanesOf(ctx, q, asked)
	if err != nil {
		return nil, fmt.Errorf("cievents: read the lane's state at %s: %w", asked, err)
	}
	if isolation := lanes[0].isolation; isolation != "repeatable read" && isolation != "serializable" {
		return nil, fmt.Errorf("cievents: read the record of %s: its statements need one snapshot, and the transaction is %s", asked, isolation)
	}
	rows, err := q.Query(ctx, headRows, asked.repos, asked.shas)
	held, err := byHead(rows, err, asked, (*runRow).scanTargets)
	if err != nil {
		return nil, fmt.Errorf("cievents: read the record of %s: %w", asked, err)
	}
	attempts, err := attemptsOfJobs(ctx, q, held)
	if err != nil {
		return nil, fmt.Errorf("cievents: read the jobs of %s: %w", asked, err)
	}
	records := make([]headRecord, len(refs))
	var goneStubs []int64
	for i := range records {
		record := &records[i]
		record.lane, record.held = lanes[i], held[i]
		record.cutoff, record.ruled = record.lane.cutoff()
		goneStubs = append(goneStubs, record.addRuns(attempts)...)
	}
	stubSuites, err := suitesOfJobs(ctx, q, goneStubs)
	if err != nil {
		return nil, fmt.Errorf("cievents: read the record of %s: %w", asked, err)
	}
	for i := range records {
		records[i].addGone(stubSuites)
	}
	if err := readSuites(ctx, q, asked, records); err != nil {
		return nil, fmt.Errorf("cievents: read the suites of %s: %w", asked, err)
	}
	if err := readRunSources(ctx, q, records); err != nil {
		return nil, fmt.Errorf("cievents: read the source times of %s: %w", asked, err)
	}
	if err := readStatuses(ctx, q, asked, records); err != nil {
		return nil, fmt.Errorf("cievents: read the statuses of %s: %w", asked, err)
	}
	if err := readGaveUp(ctx, q, asked, records); err != nil {
		return nil, fmt.Errorf("cievents: read the given-up repairs of %s: %w", asked, err)
	}
	applyReceiptGaps(records)
	heads := make([]Head, len(records))
	for i := range records {
		heads[i] = records[i].finish()
	}
	return heads, nil
}

func attemptsOfJobs(ctx context.Context, q store.Queryer, held [][]runRow) (map[int64]int, error) {
	var ids []int64
	for i := range held {
		for j := range held[i] {
			if !held[i][j].Stub {
				ids = append(ids, held[i][j].ID)
			}
		}
	}
	if len(ids) == 0 {
		return nil, nil
	}
	jobs, err := collect(ctx, q, jobAttempts, (*jobAttempt).scanTargets, ids)
	attempts := make(map[int64]int, len(jobs))
	for _, job := range jobs {
		attempts[job.id] = job.attempt
	}
	return attempts, err
}

func (r *headRecord) addRuns(attempts map[int64]int) (goneStubs []int64) {
	r.Placed = map[int64]int{}
	for i := range r.held {
		run := &r.held[i]
		r.anyRead = r.anyRead || run.ReadAt != nil
		if run.Stub {
			if run.Gone {
				r.gone = append(r.gone, run)
				goneStubs = append(goneStubs, run.ID)
			}
			continue
		}
		r.Known = true
		r.newest.see(run.StreamEpoch, run.StreamSeq)
		if attempt, ok := attempts[run.ID]; ok {
			r.Placed[run.ID] = attempt
		} else if run.ListedAttempt != nil {
			r.Placed[run.ID] = int(*run.ListedAttempt)
		}
		isNamed := run.Status != ""
		if isNamed {
			r.Runs = append(r.Runs, run.checkRun())
			if run.CheckSuiteID != 0 {
				r.named = append(r.named, run.CheckSuiteID)
			}
		}
		if run.Unresolved {
			r.Missing = append(r.Missing, Gap{SuiteID: run.CheckSuiteID, Name: run.Name, Reason: GapUnresolved})
		}
		if run.BodyOmitted {
			gap := Gap{Reason: GapBodyOmitted}
			if isNamed {
				gap.SuiteID, gap.Name = run.CheckSuiteID, run.Name
			}
			r.Missing = append(r.Missing, gap)
		}
		if run.Gone {
			r.gone = append(r.gone, run)
		}
	}
	slices.Sort(r.named)
	r.named = slices.Compact(r.named)
	return goneStubs
}

func (r *headRecord) addGone(stubSuites map[int64]int64) {
	for _, run := range r.gone {
		if run.Stub {
			r.Missing = append(r.Missing, Gap{SuiteID: stubSuites[run.ID], Reason: GapGone})
			continue
		}
		r.Missing = append(r.Missing, r.goneGaps(run)...)
	}
}

func (r *headRecord) finish() Head {
	if r.ruled && (r.lane.heldRow || r.anyBefore || len(r.laneHolds) > 0) {
		byCheck := r.lane.heldByCheck || r.anyBefore || slices.ContainsFunc(r.laneHolds, func(gap Gap) bool { return !gap.FromStatus })
		r.laneHolds = append(r.laneHolds, Gap{Reason: GapHeadBeforeActivation, FromStatus: !byCheck})
	}
	r.Missing = append(r.Missing, r.laneHolds...)
	if gap, ok := r.lane.gap(); ok {
		r.Missing = append(r.Missing, gap)
	}
	r.Generation, r.StreamEpoch = uint64(r.newest.seq), r.newest.epoch
	return r.Head
}

const headGaveUp = `select asked.place, owed.* from ` + eachAsked + ` cross join lateral (
		select distinct kind, object_id, object_name, suite_id from ci_repair_needs
		where lower(repo) = lower(asked.repo) and head_sha = asked.sha and gave_up_at <= now()) owed
	where asked.place = any($3::bigint[]) or exists (select 1 from (
		select read_at, stub, status from ci_workflow_runs
		where lower(repo) = lower(asked.repo) and head_sha = asked.sha offset 0) run
		where run.read_at is not null and (run.stub or run.status <> 'completed'))
	order by asked.place, kind, object_id, object_name`

type gaveUpRow struct {
	kind, name string
	id, suite  int64
}

func (r *gaveUpRow) scanTargets() []any { return []any{&r.kind, &r.id, &r.name, &r.suite} }

func (r *headRecord) mayHaveGivenUp() bool {
	return r.anyRead && (len(r.Missing) > 0 ||
		slices.ContainsFunc(r.held, func(run runRow) bool { return run.Stub || run.Status != statusCompleted }))
}

func readGaveUp(ctx context.Context, q store.Queryer, asked askedHeads, records []headRecord) error {
	var places []int64
	for i := range records {
		if records[i].mayHaveGivenUp() {
			places = append(places, int64(i+1))
		}
	}
	rows, err := q.Query(ctx, headGaveUp, asked.repos, asked.shas, places)
	owed, err := byHead(rows, err, asked, (*gaveUpRow).scanTargets)
	if err != nil {
		return err
	}
	for i := range records {
		record := &records[i]
		for _, row := range owed[i] {
			gap := Gap{SuiteID: row.suite, Name: row.name, Reason: GapRepairGaveUp, FromStatus: row.kind == contracts.GithubStatusKind}
			if row.kind == contracts.GithubCheckRun {
				if at := slices.IndexFunc(record.held, func(run runRow) bool { return run.ID == row.id && !run.Stub && run.Name != "" }); at >= 0 {
					gap.SuiteID, gap.Name = record.held[at].CheckSuiteID, record.held[at].Name
				}
			}
			record.Missing = append(record.Missing, gap)
		}
	}
	return nil
}

func readSuites(ctx context.Context, q store.Queryer, asked askedHeads, records []headRecord) error {
	var places, ids []int64
	for i := range records {
		for range records[i].named {
			places = append(places, int64(i+1))
		}
		ids = append(ids, records[i].named...)
	}
	rows, err := q.Query(ctx, headSuites, asked.repos, asked.shas, places, ids)
	suites, err := byHead(rows, err, asked, (*suiteRow).scanTargets)
	if err != nil {
		return err
	}
	for i := range suites {
		for j := range suites[i] {
			ids = append(ids, suites[i][j].ID)
		}
	}
	slices.Sort(ids)
	ids = slices.Compact(ids)
	var attempts []attemptRow
	if len(ids) > 0 {
		attempts, err = collect(ctx, q, suiteAttempts, (*attemptRow).scanTargets, ids)
		if err != nil {
			return err
		}
	}
	bySuite := map[int64][]attemptRow{}
	for _, a := range attempts {
		bySuite[a.CheckSuiteID] = append(bySuite[a.CheckSuiteID], a)
	}
	completed, err := readCompletedSuites(ctx, q, records, suites, bySuite)
	if err != nil {
		return err
	}
	var cut []Suite
	for i := range records {
		record := &records[i]
		record.addSuites(suites[i], bySuite, completed)
		for _, suite := range record.Suites {
			if _, below := suite.attemptsGap(); below > 0 {
				cut = append(cut, suite)
			}
		}
	}
	whole, err := heldBelow(ctx, q, cut)
	if err != nil {
		return err
	}
	for i := range records {
		records[i].addSuiteGaps(bySuite, whole)
	}
	return nil
}

func readCompletedSuites(ctx context.Context, q store.Queryer, records []headRecord, suites [][]suiteRow, bySuite map[int64][]attemptRow) (map[int64]completedSuite, error) {
	completed := map[int64]completedSuite{}
	var unproved []int64
	for i := range suites {
		for j := range suites[i] {
			suite := &suites[i][j]
			switch {
			case suite.Stub || suite.Status != statusCompleted:
			case records[i].provesComplete(suite, bySuite[suite.ID]):
				completed[suite.ID] = completedSuite{id: suite.ID, current: true}
			default:
				unproved = append(unproved, suite.ID)
			}
		}
	}
	if len(unproved) == 0 {
		return completed, nil
	}
	asked, err := collect(ctx, q, completedSuites, (*completedSuite).scanTargets, unproved)
	for _, suite := range asked {
		completed[suite.id] = suite
	}
	return completed, err
}

func (r *headRecord) provesComplete(suite *suiteRow, attempts []attemptRow) bool {
	if len(attempts) > 0 && attempts[len(attempts)-1].Attempt > 1 {
		return false
	}
	runs := 0
	for i := range r.held {
		if run := &r.held[i]; !run.Stub && run.CheckSuiteID == suite.ID {
			runs++
		}
	}
	return runs >= int(suite.LatestRuns)
}

func (r *headRecord) addSuites(suites []suiteRow, bySuite map[int64][]attemptRow, completed map[int64]completedSuite) {
	see := func(attempts []attemptRow) {
		for i := range attempts {
			r.Known = true
			r.newest.see(attempts[i].StreamEpoch, attempts[i].StreamSeq)
		}
	}
	for _, id := range r.named {
		see(bySuite[id])
	}
	runSuites := map[int64]*time.Time{}
	for i := range r.held {
		if run := &r.held[i]; run.SuiteCreatedAt != nil {
			runSuites[run.CheckSuiteID] = run.SuiteCreatedAt
		}
	}
	r.stored, r.suiteCreated = make(map[int64]bool, len(suites)), make(map[int64]*time.Time, len(suites))
	for i := range suites {
		suite := &suites[i]
		r.anyRead = r.anyRead || suite.ReadAt != nil
		attempts := bySuite[suite.ID]
		see(attempts)
		if suite.Stub {
			if suite.Gone {
				r.marks = append(r.marks, Gap{SuiteID: suite.ID, Reason: GapGone})
			}
			continue
		}
		r.Known = true
		r.stored[suite.ID] = true
		source := suite.CreatedAt
		if source == nil {
			source = runSuites[suite.ID]
		}
		r.suiteCreated[suite.ID] = source
		r.newest.see(suite.StreamEpoch, suite.StreamSeq)
		if r.ruled && (!madeAfter(source, r.cutoff) || !newestAttemptsAfter(attempts, r.cutoff)) {
			r.laneHolds = append(r.laneHolds, Gap{SuiteID: suite.ID, Reason: GapBeforeActivation})
			r.anyBefore = true
		}
		if suite.BodyOmitted {
			r.marks = append(r.marks, Gap{SuiteID: suite.ID, Reason: GapBodyOmitted})
		}
		if suite.Gone {
			r.marks = append(r.marks, Gap{SuiteID: suite.ID, Reason: GapGone})
		}
		if suite.Status != "" {
			held := suite.suite(attempts)
			held.Current, held.Short = completed[suite.ID].current, completed[suite.ID].short
			r.Suites = append(r.Suites, held)
		}
	}
}

func (r *headRecord) addSuiteGaps(bySuite map[int64][]attemptRow, whole map[int64]bool) {
	for _, id := range r.named {
		if r.stored[id] {
			continue
		}
		reason := GapSuiteRunning
		if attempts := bySuite[id]; len(attempts) > 0 {
			newest := attempts[len(attempts)-1]
			if r.UnheldAttempts == nil {
				r.UnheldAttempts = map[int64]int{}
			}
			r.UnheldAttempts[id] = int(newest.Attempt)
			if newest.Status == statusCompleted {
				reason = GapSuiteMissing
			}
		}
		r.Missing = append(r.Missing, Gap{SuiteID: id, Reason: reason})
	}
	for _, s := range r.Suites {
		if reason, _ := s.attemptsGap(); reason != "" && !whole[s.ID] {
			r.Missing = append(r.Missing, Gap{SuiteID: s.ID, Reason: reason})
		}
		switch {
		case !s.Current:
			if s.canHold() || slices.Contains(r.named, s.ID) {
				r.Missing = append(r.Missing, Gap{SuiteID: s.ID, Reason: s.notCurrentReason()})
			}
		case s.Short:
			r.Missing = append(r.Missing, Gap{SuiteID: s.ID, Reason: GapSuiteShort})
		}
	}
	r.Missing = append(r.Missing, r.marks...)
}

func newestAttemptsAfter(attempts []attemptRow, cutoff time.Time) bool {
	newest := map[int64]attemptRow{}
	for _, a := range attempts {
		if held, ok := newest[a.RunID]; !ok || a.Attempt > held.Attempt {
			newest[a.RunID] = a
		}
	}
	for _, a := range newest {
		if !madeAfter(a.RunStartedAt, cutoff) {
			return false
		}
	}
	return true
}

const jobSources = `select j.job_id, w.run_started_at from ci_workflow_jobs j left join lateral (
		select run_started_at from ci_workflow_runs where run_id = j.run_id and run_attempt = j.run_attempt and not stub offset 0) w on true
	where j.job_id = any($1)`

func readRunSources(ctx context.Context, q store.Queryer, records []headRecord) error {
	var ids []int64
	for i := range records {
		if !records[i].ruled {
			continue
		}
		for j := range records[i].held {
			if run := &records[i].held[j]; !run.Stub && run.Status != "" {
				ids = append(ids, run.ID)
			}
		}
	}
	if len(ids) == 0 {
		return nil
	}
	rows, err := q.Query(ctx, jobSources, ids)
	if err != nil {
		return err
	}
	jobStarted := map[int64]*time.Time{}
	var id int64
	var started *time.Time
	if _, err := pgx.ForEachRow(rows, []any{&id, &started}, func() error {
		jobStarted[id] = started
		return nil
	}); err != nil {
		return err
	}
	for i := range records {
		if records[i].ruled {
			records[i].addRunSources(jobStarted)
		}
	}
	return nil
}

func (r *headRecord) addRunSources(jobStarted map[int64]*time.Time) {
	after := map[string]bool{}
	before := map[string]Gap{}
	var order []string
	for i := range r.held {
		run := &r.held[i]
		if run.Stub || run.Status == "" {
			continue
		}
		source := run.SuiteCreatedAt
		if source == nil {
			source = r.suiteCreated[run.CheckSuiteID]
		}
		made := madeAfter(source, r.cutoff)
		if started, ok := jobStarted[run.ID]; ok && !madeAfter(started, r.cutoff) {
			made = false
		}
		if !made {
			r.anyBefore = true
		}
		switch {
		case made:
			after[run.Name] = true
		case before[run.Name] == (Gap{}):
			before[run.Name] = Gap{SuiteID: run.CheckSuiteID, Name: run.Name, Reason: GapBeforeActivation}
			order = append(order, run.Name)
		}
	}
	for _, name := range order {
		if !after[name] {
			r.laneHolds = append(r.laneHolds, before[name])
		}
	}
}

func (s Suite) canHold() bool {
	return s.AppID == 0 || contracts.GithubSuiteCanHold(strconv.FormatInt(s.AppID, 10))
}

func (s Suite) notCurrentReason() string {
	if w := s.Workflow; w != nil && len(w.Attempts) > 0 && w.Attempts[len(w.Attempts)-1].Completed {
		return GapSuiteMissing
	}
	return GapSuiteRunning
}

func (s Suite) attemptsGap() (reason string, below int) {
	if strconv.FormatInt(s.AppID, 10) != contracts.GithubActionsAppID {
		return "", 0
	}
	w := s.Workflow
	if w == nil || len(w.Attempts) == 0 {
		return GapNoWorkflowRun, 0
	}
	first := w.Attempts[0].Number
	for i, attempt := range w.Attempts {
		if attempt.Number != first+i {
			return GapAttemptMissing, 0
		}
	}
	if first != 1 && len(w.Attempts) < maxAttempts {
		return GapAttemptMissing, first
	}
	return "", 0
}

const attemptsBelow = `select cut.suite, (select count(distinct run_attempt) from ci_workflow_runs
		where run_id = cut.run and check_suite_id <> cut.suite and run_attempt < cut.below) = cut.below - 1
	from unnest($1::bigint[], $2::bigint[], $3::bigint[]) cut(run, suite, below)`

func heldBelow(ctx context.Context, q store.Queryer, cut []Suite) (map[int64]bool, error) {
	if len(cut) == 0 {
		return nil, nil
	}
	var runs, suites, below []int64
	for _, suite := range cut {
		_, oldest := suite.attemptsGap()
		runs, suites, below = append(runs, suite.Workflow.RunID), append(suites, suite.ID), append(below, int64(oldest))
	}
	rows, err := q.Query(ctx, attemptsBelow, runs, suites, below)
	if err != nil {
		return nil, fmt.Errorf("read the earlier attempts of workflow runs: %w", err)
	}
	whole := make(map[int64]bool, len(cut))
	var suite int64
	var held bool
	if _, err := pgx.ForEachRow(rows, []any{&suite, &held}, func() error {
		whole[suite] = held
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read the earlier attempts of workflow runs: %w", err)
	}
	return whole, nil
}

func (r *suiteRow) suite(attempts []attemptRow) Suite {
	s := Suite{
		ID: r.ID, AppID: r.AppID, AppSlug: r.AppSlug, Status: r.Status, Conclusion: r.Conclusion, HeadBranch: r.HeadBranch,
		LatestRuns: int(r.LatestRuns), NewestAttempt: 1, ListsPullRequest: r.ListsPullRequest, UpdatedAt: r.UpdatedAt.UTC(),
	}
	if r.CompletedAttempt != nil {
		s.CompletedAttempt = int(*r.CompletedAttempt)
	}
	if len(attempts) == 0 {
		return s
	}
	w := &Workflow{}
	for _, a := range attempts {
		number := int(a.Attempt)
		if n := len(w.Attempts); n > 0 && w.Attempts[n-1].Number == number {
			continue
		}
		w.Attempts = append(w.Attempts, Attempt{Number: number, StartedAt: utc(a.RunStartedAt), Completed: a.Status == statusCompleted})
	}
	w.Attempts = w.Attempts[max(len(w.Attempts)-maxAttempts, 0):]
	newest := attempts[len(attempts)-1]
	w.Path, w.Event, w.RunID = newest.Path, newest.Event, newest.RunID
	s.NewestAttempt, s.Workflow = int(newest.Attempt), w
	return s
}

func collect[T any](ctx context.Context, q store.Queryer, query string, targets func(*T) []any, args ...any) ([]T, error) {
	rows, err := q.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (T, error) {
		var r T
		return r, row.Scan(targets(&r)...)
	})
}

func byHead[T any](rows pgx.Rows, err error, asked askedHeads, targets func(*T) []any) ([][]T, error) {
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	heads := make([][]T, len(asked.shas))
	for rows.Next() {
		var place int
		var row T
		if err := rows.Scan(append([]any{&place}, targets(&row)...)...); err != nil {
			return nil, err
		}
		heads[place-1] = append(heads[place-1], row)
	}
	return heads, rows.Err()
}

type position struct{ epoch, seq int64 }

func (p *position) see(epoch, seq int64) {
	if !positionAfter(p.epoch, p.seq, epoch, seq) {
		p.epoch, p.seq = epoch, seq
	}
}

func (h *Head) goneGaps(r *runRow) []Gap {
	if r.Status == "" || r.CheckSuiteID == 0 {
		return []Gap{{Reason: GapGone}}
	}
	var names []string
	for _, run := range h.Runs {
		if run.CheckSuiteID == r.CheckSuiteID && !slices.Contains(names, run.Name) {
			names = append(names, run.Name)
		}
	}
	gaps := make([]Gap, 0, len(names))
	for _, name := range names {
		gaps = append(gaps, Gap{SuiteID: r.CheckSuiteID, Name: name, Reason: GapGone})
	}
	return gaps
}

func suitesOfJobs(ctx context.Context, q store.Queryer, ids []int64) (map[int64]int64, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	rows, err := q.Query(ctx, `select j.job_id, coalesce(w.check_suite_id, 0) from ci_workflow_jobs j cross join lateral (
			select check_suite_id from ci_workflow_runs where run_id = j.run_id and run_attempt = j.run_attempt and not stub offset 0) w
		where j.job_id = any($1)`, ids)
	if err != nil {
		return nil, fmt.Errorf("read the suites of gone check runs: %w", err)
	}
	suites := make(map[int64]int64, len(ids))
	var id, suite int64
	if _, err := pgx.ForEachRow(rows, []any{&id, &suite}, func() error {
		suites[id] = suite
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read the suites of gone check runs: %w", err)
	}
	return suites, nil
}

// RecordParkedRead records a repair answer the intake parked, msg, as a read of the object it
// names, so it counts as a read for the repair's wait: the object's read_at (the
// answer's read time, or the message's publish time where it names none), read_status 0 and
// read_phase, on its row, or on a stub where the record lacks it, whose position and claim are the
// message's: a check run or a check suite by its id, a workflow run's attempt by the run's id and
// the answer's attempt (the newest attempt held where the answer names none, attempt 0's stub where
// it holds none), and a status context, by its repository, commit and context, where the record
// holds it. A newer read already recorded stays. It writes nothing for a replay, which reads
// nothing, or for a kind with no table in this build.
func RecordParkedRead(ctx context.Context, tx pgx.Tx, msg Message) error {
	r := msg.Repair
	if r == nil || !r.IsRead() || (r.ObjectID <= 0 && r.Kind != contracts.GithubStatusKind) {
		return nil
	}
	readAt := r.ReadAt
	if readAt.IsZero() {
		readAt = msg.PublishedAt
	}
	args := []any{r.ObjectID, clean(r.Repo), clean(r.HeadSHA), msg.PublishedAt, readAt, nullText(clean(r.Phase)),
		int64(msg.StreamSeq), msg.StreamEpoch, clean(msg.ID)}
	var statement string
	switch r.Kind {
	case contracts.GithubCheckRun:
		statement = `insert into ci_check_runs (check_run_id, repo, head_sha, stub, first_stored_at, last_message_at,
				read_at, read_status, read_phase, stream_seq, stream_epoch, delivery)
			values ($1, $2, $3, true, $4, $4, $5, 0, $6, $7, $8, $9)
			on conflict (check_run_id) do update set read_at = excluded.read_at, read_status = 0, read_phase = excluded.read_phase
			where ci_check_runs.read_at is null or ci_check_runs.read_at <= excluded.read_at`
	case contracts.GithubCheckSuite:
		statement = `insert into ci_check_suites (check_suite_id, repo, head_sha, stub, first_stored_at, last_message_at,
				read_at, read_status, read_phase, stream_seq, stream_epoch, delivery)
			values ($1, $2, $3, true, $4, $4, $5, 0, $6, $7, $8, $9)
			on conflict (check_suite_id) do update set read_at = excluded.read_at, read_status = 0, read_phase = excluded.read_phase
			where ci_check_suites.read_at is null or ci_check_suites.read_at <= excluded.read_at`
	case contracts.GithubWorkflowRun:
		statement = `insert into ci_workflow_runs (run_id, run_attempt, repo, head_sha, stub, first_stored_at, last_message_at,
				read_at, read_status, read_phase, stream_seq, stream_epoch, delivery)
			values ($1, coalesce(nullif($10::integer, 0),
				(select max(run_attempt) from ci_workflow_runs where run_id = $1 and not stub), 0),
				$2, $3, true, $4, $4, $5, 0, $6, $7, $8, $9)
			on conflict (run_id, run_attempt) do update set read_at = excluded.read_at, read_status = 0,
				read_phase = excluded.read_phase
			where ci_workflow_runs.read_at is null or ci_workflow_runs.read_at <= excluded.read_at`
		args = append(args, r.Attempt)
	case contracts.GithubStatusKind:
		statement = `update ci_commit_statuses set read_at = $1, read_status = 0, read_phase = $2
			where lower(repo) = lower($3) and head_sha = $4 and context = $5 and (read_at is null or read_at <= $1)`
		args = []any{readAt, nullText(clean(r.Phase)), clean(r.Repo), clean(r.HeadSHA), clean(r.ObjectName)}
	default:
		return nil
	}
	if _, err := tx.Exec(ctx, statement, args...); err != nil {
		return fmt.Errorf("cievents: record the parked read of %s %d: %w", r.Kind, r.ObjectID, err)
	}
	return nil
}
