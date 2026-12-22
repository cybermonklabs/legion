package cievents

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/githubreads"
	"github.com/sjawhar/envoy/internal/dispatch/lanerepair"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/metrics"
)

// RepairCaller is the caller kind every GitHub call of the repair step counts under.
const RepairCaller = "ci_repair"

// CIRepairReadsPerPass is the most GitHub requests one pass of the repair step spends: one an
// object, a listing one a page. The pass chooses its reads by their estimate, and the GitHub client
// refuses every request past the budget (githubreads.WithBudget), so a listing longer than its
// stored count, a token mint or a redirect cannot carry the pass over it. An object the budget does
// not reach, or whose read it cut, waits for the next pass.
const CIRepairReadsPerPass = 100

// maxListingPages is the most pages one listing of a suite's runs reads (the suite_runs reader),
// so the most a listing spends of a pass's budget.
const maxListingPages = 30

// stuckAfter is how long the intake may go without a commit while dispatch-ci holds messages it
// has not delivered before the step takes it as stuck and reads nothing.
const stuckAfter = 2 * time.Minute

// longestWait is the longest wait between two reads of one need: the wait doubles from W up to it.
const longestWait = 6 * time.Hour

// giveUpAfter is how long after its origin a need that was read gives up.
const giveUpAfter = 24 * time.Hour

// Waits are the repair's waits (plan D7). W is the quiet a head keeps before the quiet-head
// fallback (need 9) reads at it, and the least wait between two reads of one need. G is the grace
// after a later event proves an object owed before it is read, the skew between that event's
// delivery and the object's own. GJob is the same grace after a job's completed delivery, before
// its check run is read.
type Waits struct{ W, G, GJob time.Duration }

// DefaultWaits are production's waits: W, the 10 minutes the listener waits after a head's last
// event; G and GJob, 2 minutes each, the floor below which a measured skew does not lower them.
var DefaultWaits = Waits{W: 10 * time.Minute, G: 2 * time.Minute, GJob: 2 * time.Minute}

// RepairStep refreshes the indexed repair frontier, selects reasons due by the intake's cutoff,
// and publishes GitHub's answers on the CI lane for intake to apply. It writes no CI facts.
// The delivery reconcile runs the step; a need that gives up owes a check-state update.
type RepairStep struct {
	Pool      *store.Pool
	Publisher *lanerepair.Publisher
	Waits     Waits
	// ReadsPerPass is the most GitHub requests one pass sends; 0 is CIRepairReadsPerPass.
	ReadsPerPass int
	Logger       *slog.Logger
	// Now is the step's clock; nil is the system's.
	Now func() time.Time

	answers *metrics.Counter

	mu     sync.Mutex
	seen   map[giveUpKey]bool // the give-ups the previous successful noteGaveUp found
	primed bool               // whether a noteGaveUp of this process has succeeded
	gaveUp []metrics.GaugeSample
}

// NewRepairStep is a step reading through publisher with waits, which logs to logger and keeps
// its gauge envoy_dispatch_ci_repair_gave_up_objects and the answers counter on registry.
func NewRepairStep(pool *store.Pool, publisher *lanerepair.Publisher, waits Waits, logger *slog.Logger, registry *metrics.Registry) *RepairStep {
	s := &RepairStep{Pool: pool, Publisher: publisher, Waits: waits, Logger: logger, answers: RepairAnswers(registry)}
	registry.NewGaugeSetFunc("envoy_dispatch_ci_repair_gave_up_objects",
		"CI objects whose repair gave up 24 hours after the event that made them owed, by whether they can hold "+
			"the listener's settlement and whether their head is an open pull request's",
		func() []metrics.GaugeSample {
			s.mu.Lock()
			defer s.mu.Unlock()
			return slices.Clone(s.gaveUp)
		})
	return s
}

func (s *RepairStep) now() time.Time {
	if s.Now != nil {
		return s.Now().UTC()
	}
	return time.Now().UTC()
}

func (s *RepairStep) log() *slog.Logger {
	if s.Logger != nil {
		return s.Logger
	}
	return slog.Default()
}

// owed is one row of ci_repair_needs with its due time.
type owed struct {
	object    lanerepair.Object
	suiteID   int64
	need      int
	origin    time.Time
	due       time.Time
	neverRead bool
	canHold   bool
	requests  int
}

// key is the object a need reads: one read an object a pass. A check run, suite, workflow run or
// job is its id, whatever head names it; a status context is its repository, commit and context,
// since every status object's id is 0.
func (n owed) key() lanerepair.Object {
	o := n.object
	o.Repo = strings.ToLower(o.Repo)
	if o.Kind != contracts.GithubStatusKind {
		o.HeadSHA = ""
	}
	return o
}

// Run is one pass, bounded by deadline. It reads nothing where the intake is stuck, where
// dispatch-ci's info cannot be read, or where no message bounds the cutoff. It reads each object
// once, under its earliest due need, and at most one object of need 9 a head, those that can hold
// the listener's settlement first, then those never read, then the earliest due. Needs never read
// come first, the earliest due first, then needs read before, until CIRepairReadsPerPass requests
// are spent or the deadline passes. It sets the gave-up gauge and logs each new give-up once.
func (s *RepairStep) Run(ctx context.Context, deadline time.Time) {
	if s == nil || s.Pool == nil || s.Publisher == nil {
		return
	}
	ctx, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	reads := githubreads.WithBudget(ctx, s.readsPerPass())
	if err := s.runFrontier(ctx, reads, time.Now().UTC(), s.now()); err != nil {
		s.log().Error("dispatch ci repair: frontier pass failed", "error", err)
	}
}

// readsPerPass is the step's request budget for one pass.
func (s *RepairStep) readsPerPass() int {
	if s.ReadsPerPass > 0 {
		return s.ReadsPerPass
	}
	return CIRepairReadsPerPass
}

// repairCutoff is the time due needs are compared with: now where dispatch-ci holds no message
// it has not delivered and no fetched message is uncommitted; otherwise the least of the oldest
// uncommitted message's publish time and the newest fetched one's, so no need is read while a
// message that may answer it waits in the stream or in the intake. false: read nothing this pass,
// as where the durable holds messages and the intake has committed nothing for stuckAfter.
func repairCutoff(ctx context.Context, q store.Queryer, now time.Time, pending uint64) (time.Time, bool, error) {
	var lastCommit, oldestOpen, fetched *time.Time
	if err := q.QueryRow(ctx, `select max(last_commit_at), min(oldest_open_published_at),
			max(fetched_published_at) filter (where worker = 0)
		from ci_event_positions where durable = 'dispatch-ci'`).Scan(&lastCommit, &oldestOpen, &fetched); err != nil {
		return time.Time{}, false, err
	}
	if pending > 0 && (lastCommit == nil || now.Sub(*lastCommit) > stuckAfter) {
		return time.Time{}, false, nil
	}
	if pending == 0 && oldestOpen == nil {
		return now, true, nil
	}
	var cutoff *time.Time
	for _, at := range []*time.Time{oldestOpen, fetched} {
		if at != nil && (cutoff == nil || at.Before(*cutoff)) {
			cutoff = at
		}
	}
	if cutoff == nil {
		return time.Time{}, false, nil
	}
	return cutoff.UTC(), true, nil
}

// reasons are the repair message reasons of the needs that are not overdue reads.
var reasons = map[int]string{3: contracts.RepairSuiteShort, 4: contracts.RepairUnresolved, 5: contracts.RepairBodyOmitted}

// read reads n's object once and publishes the answers under n's need; a listing (need 3) first
// sets its result from the record's rows of the suite. A read GitHub gave no answer to publishes
// nothing, so the need is due again next pass.
func (s *RepairStep) read(ctx context.Context, n owed) {
	fields := lanerepair.Fields{Reason: contracts.RepairOverdue, Need: strconv.Itoa(n.need)}
	if reason, ok := reasons[n.need]; ok {
		fields.Reason = reason
	}
	logged := []any{"kind", n.object.Kind, "repo", n.object.Repo, "head_sha", n.object.HeadSHA, "object_id", n.object.ID,
		"object_name", n.object.Name, "attempt", n.object.Attempt, "need", n.need}
	if n.object.Kind != lanerepair.SuiteRuns {
		if _, err := s.Publisher.Repair(ctx, n.object, fields, RepairCaller); err != nil {
			s.log().Error("dispatch ci repair: read an owed object", append(logged, "error", err)...)
		}
		return
	}
	held, err := s.listedRuns(ctx, n.object.ID, n.object.Attempt)
	if err != nil {
		s.log().Error("dispatch ci repair: read the suite's runs before its listing", append(logged, "error", err)...)
		return
	}
	read, err := s.Publisher.Read(ctx, n.object, RepairCaller)
	if err != nil {
		s.log().Error("dispatch ci repair: list a short suite's runs", append(logged, "error", err)...)
		return
	}
	fields.ListingResult = listingResult(read.Answers, held)
	if _, err := s.Publisher.PublishRead(ctx, read, fields); err != nil {
		// No last message reaches the intake, which would count the listing: it is counted here.
		s.answers.Inc([2]string{"need", fields.Need}, [2]string{"result", contracts.ListingFailed})
		s.log().Error("dispatch ci repair: publish a short suite's listing", append(logged, "error", err)...)
	}
}

// listedRun is what a listing's answer is compared with: a held run's status, conclusion and
// completion, and whether the record places it in the listing's attempt.
type listedRun struct {
	status, conclusion string
	completedAt        *time.Time
	placed             bool
}

// listedRuns are the runs the record holds of suite, by id, each with whether it is placed in
// attempt: every held run where attempt is 1 or none, else those its workflow_job row, or else a
// listing, places in it (Head.Placed). A run nothing places is not placed.
func (s *RepairStep) listedRuns(ctx context.Context, suite int64, attempt int) (map[int64]listedRun, error) {
	rows, err := s.Pool.Query(ctx, `select r.check_run_id, r.status, r.conclusion, r.completed_at,
			$2::integer <= 1 or coalesce(coalesce(j.run_attempt, r.listed_attempt) = $2::integer, false)
		from ci_check_runs r left join ci_workflow_jobs j on j.job_id = r.check_run_id
		where r.check_suite_id = $1 and not r.stub`, suite, attempt)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	held := map[int64]listedRun{}
	for rows.Next() {
		var id int64
		var run listedRun
		if err := rows.Scan(&id, &run.status, &run.conclusion, &run.completedAt, &run.placed); err != nil {
			return nil, err
		}
		held[id] = run
	}
	return held, rows.Err()
}

// listingResult is a listing's result from its answers and the runs held before it (plan D7): failed
// where a page failed; changed where a listed run is not held, is held with another status,
// conclusion or completion, or is held not placed in the listing's attempt; nothing_new otherwise.
func listingResult(answers []lanerepair.Answer, held map[int64]listedRun) string {
	changed := false
	for _, answer := range answers {
		if answer.Status != http.StatusOK || answer.Phase == contracts.RepairPhaseToken {
			return contracts.ListingFailed
		}
		if answer.Kind == contracts.GithubCheckSuite {
			continue // An empty listing's read of the suite: it lists no run.
		}
		run, ok := held[answer.ID]
		var listed struct {
			Status      string     `json:"status"`
			Conclusion  *string    `json:"conclusion"`
			CompletedAt *time.Time `json:"completed_at"`
		}
		if !ok || !run.placed || answer.TooLarge || json.Unmarshal(answer.Body, &listed) != nil {
			changed = true
			continue
		}
		conclusion := ""
		if listed.Conclusion != nil {
			conclusion = *listed.Conclusion
		}
		if listed.Status != run.status || conclusion != run.conclusion || instant(listed.CompletedAt) != instant(run.completedAt) {
			changed = true
		}
	}
	if changed {
		return contracts.ListingChanged
	}
	return contracts.ListingNothingNew
}

// oweHead owes the check states of every pull request whose head or former head sha is in repo,
// so their settles read the head's record again.
func oweHead(ctx context.Context, pool interface {
	Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
}, repo, sha string) error {
	_, err := pool.Exec(ctx, `select check_states_owe_pull_request(p.repo, p.number) from (
			select h.repo, h.number from pull_request_heads h where lower(h.repo) = lower($1) and h.head_sha = $2
			union
			select f.repo, f.number from pull_request_former_heads f where lower(f.repo) = lower($1) and f.head_sha = $2
		) p`, repo, sha)
	if err != nil {
		return fmt.Errorf("cievents: owe the check states at %s %s: %w", repo, sha, err)
	}
	return nil
}

// giveUpKey is one given-up object at one head: a status context's id is 0, and one object can give
// up at two heads.
type giveUpKey struct {
	kind, repo, sha, name string
	id                    int64
	attempt               int32
}

// givenUp is one object whose need gave up by a pass's time, as noteGaveUp logs it.
type givenUp struct {
	key               giveUpKey
	repo              string
	need              int32
	origin, gaveUp    time.Time
	canHold, headOpen bool
}

type giveUpHead struct{ repo, sha string }

type giveUpReport struct {
	complete bool
	counts   map[[2]bool]int64
	current  map[giveUpKey]bool
	fresh    []givenUp
}

// Read all verified history from the pass snapshot before a GitHub answer can change
// the facts. Only a complete report can replace the gauge. A partial report keeps
// the previous identities at heads this snapshot could not refresh.
func (s *RepairStep) collectGiveUps(ctx context.Context, q store.Queryer, now time.Time, query string, complete bool) (giveUpReport, error) {
	report := giveUpReport{complete: complete, counts: map[[2]bool]int64{}, current: map[giveUpKey]bool{}}
	rows, err := q.Query(ctx, query, now)
	if err != nil {
		return report, err
	}
	defer rows.Close()
	s.mu.Lock()
	seen, primed := s.seen, s.primed
	s.mu.Unlock()
	for rows.Next() {
		var g givenUp
		var readAt time.Time
		if err := rows.Scan(&g.key.kind, &g.repo, &g.key.sha, &g.key.id, &g.key.name, &g.key.attempt, &g.need, &g.origin,
			&g.gaveUp, &readAt, &g.canHold, &g.headOpen); err != nil {
			return report, err
		}
		g.key.repo = strings.ToLower(g.repo)
		report.counts[[2]bool{g.canHold, g.headOpen}]++
		report.current[g.key] = true
		if !seen[g.key] && (primed || now.Sub(maxTime(g.gaveUp, readAt)) < giveUpAfter) {
			report.fresh = append(report.fresh, g)
		}
	}
	if err := rows.Err(); err != nil {
		return report, err
	}
	rows.Close()
	if complete || len(seen) == 0 {
		return report, nil
	}
	var repos, heads []string
	missing := map[giveUpHead]bool{}
	for key := range seen {
		head := giveUpHead{key.repo, key.sha}
		if !report.current[key] && !missing[head] {
			missing[head] = true
			repos, heads = append(repos, head.repo), append(heads, head.sha)
		}
	}
	if len(repos) == 0 {
		return report, nil
	}
	unknown, err := collect(ctx, q, `select h.repo, h.sha from unnest($1::text[], $2::text[]) h(repo, sha)
		where not ci_repair_frontier_head_ready(h.repo, h.sha)`,
		func(h *giveUpHead) []any { return []any{&h.repo, &h.sha} }, repos, heads)
	if err != nil {
		return report, err
	}
	clear(missing)
	for _, head := range unknown {
		missing[head] = true
	}
	for key := range seen {
		if missing[giveUpHead{key.repo, key.sha}] {
			report.current[key] = true
		}
	}
	return report, nil
}

func (s *RepairStep) noteGaveUpFrom(ctx context.Context, now time.Time, query string) error {
	report, err := s.collectGiveUps(ctx, s.Pool, now, query, true)
	if err != nil {
		return err
	}
	return s.applyGiveUps(ctx, report)
}

// Publish the gauge, owe affected heads and log each new give-up, in that order.
// A failed owe leaves the new give-ups unacknowledged for the next pass.
func (s *RepairStep) applyGiveUps(ctx context.Context, report giveUpReport) error {
	if report.complete {
		s.setGaveUp(report.counts)
	}
	owed := make(map[giveUpHead]bool)
	for _, g := range report.fresh {
		h := giveUpHead{g.key.repo, g.key.sha}
		if owed[h] {
			continue
		}
		owed[h] = true
		if err := oweHead(ctx, s.Pool, h.repo, h.sha); err != nil {
			return err
		}
	}
	for _, g := range report.fresh {
		s.log().Warn("dispatch ci repair: gave up", "kind", g.key.kind, "repo", g.repo, "head_sha", g.key.sha,
			"object_id", g.key.id, "object_name", g.key.name, "attempt", g.key.attempt, "need", g.need, "origin", g.origin,
			"gave_up_at", g.gaveUp, "can_hold", g.canHold, "head_open", g.headOpen)
	}
	s.mu.Lock()
	s.seen = report.current
	s.primed = s.primed || report.complete
	s.mu.Unlock()
	return nil
}

// setGaveUp sets the gave-up gauge from counts, by can_hold and head_open.
func (s *RepairStep) setGaveUp(counts map[[2]bool]int64) {
	samples := make([]metrics.GaugeSample, 0, 4)
	for _, canHold := range []bool{false, true} {
		for _, headOpen := range []bool{false, true} {
			samples = append(samples, metrics.GaugeSample{
				Labels: [][2]string{{"can_hold", strconv.FormatBool(canHold)}, {"head_open", strconv.FormatBool(headOpen)}},
				Value:  counts[[2]bool{canHold, headOpen}],
			})
		}
	}
	s.mu.Lock()
	s.gaveUp = samples
	s.mu.Unlock()
}

// maxTime is the later of a and b.
func maxTime(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}

// repairAnswers holds the one answers counter of each registry, which the intake and the repair
// step both count on.
var repairAnswers sync.Map

// RepairAnswers is registry's counter envoy_dispatch_ci_repair_answers_total{need, result}, made on
// the first call for registry: the intake counts each repair answer it applies (CountRepairAnswer),
// and the step counts a listing whose publish failed, which reaches no intake.
func RepairAnswers(registry *metrics.Registry) *metrics.Counter {
	if registry == nil {
		return nil
	}
	counter, _ := repairAnswers.LoadOrStore(registry, sync.OnceValue(func() *metrics.Counter {
		return registry.NewCounter("envoy_dispatch_ci_repair_answers_total",
			"Repair answers the CI intake applied, by the need that read them and their result: changed, nothing_new "+
				"or failed for a read, listed for each run a listing names, and a listing's result once, on its last message")
	}))
	return counter.(func() *metrics.Counter)()
}

// CountRepairAnswer counts result's repair answer on counter where the step read it under a need:
// a listing's run (need 3) as listed, and the listing's result once, on its last message; any other
// read as failed where GitHub answered no 200, changed where it changed the record, nothing_new
// otherwise. A replay, a backfill answer and a refused or parked message count nothing.
func CountRepairAnswer(counter *metrics.Counter, result Result) {
	answer := result.Repair
	if counter == nil || answer == nil || !answer.IsRead() || answer.Need == "" || result.Refused != "" || result.Parked != "" {
		return
	}
	need := [2]string{"need", answer.Need}
	if answer.Need == "3" {
		if answer.Kind == contracts.GithubCheckRun && answer.Status == http.StatusOK {
			counter.Inc(need, [2]string{"result", "listed"})
		}
		if answer.ListingLast && answer.ListingResult != "" {
			counter.Inc(need, [2]string{"result", answer.ListingResult})
		}
		return
	}
	outcome := contracts.ListingNothingNew
	switch {
	case answer.Status != http.StatusOK || answer.Phase == contracts.RepairPhaseToken:
		outcome = contracts.ListingFailed
	case slices.ContainsFunc(result.Applied, func(a Applied) bool { return a.Changed }):
		outcome = contracts.ListingChanged
	}
	counter.Inc(need, [2]string{"result", outcome})
}
