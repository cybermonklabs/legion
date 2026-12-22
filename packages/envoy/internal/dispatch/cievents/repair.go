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

	"github.com/jackc/pgx/v5"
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

// RepairStep is one pass of the CI repair (plan D7): it reads ci_repair_needs, keeps the needs due
// by the intake's cutoff, reads each owed object from GitHub once, and publishes GitHub's answer on
// the CI lane, where the intake applies it. It writes none of the record and keeps no store, queue
// or timer of its own: the delivery reconcile's pass runs it (delivery.Reconcile.WithCIRepair). Its
// one write is the check-state mark of a head a need gave up at (noteGaveUp).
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
	start := s.now()
	if s.candidateInstalled(ctx) {
		s.runCandidate(ctx, reads, start)
		return
	}
	if err := s.noteGaveUp(ctx, start); err != nil {
		s.log().Error("dispatch ci repair: read the needs that gave up", "error", err)
	}
	cutoff, ok, err := s.cutoff(ctx, start)
	if err != nil {
		s.log().Error("dispatch ci repair: read the intake's position; nothing is read this pass", "error", err)
		return
	}
	if !ok {
		s.log().Warn("dispatch ci repair: the intake is stuck or holds no position; nothing is read this pass")
		return
	}
	due, err := s.dueNeeds(ctx, cutoff, start)
	if err != nil {
		s.log().Error("dispatch ci repair: read the needs", "error", err)
		return
	}
	s.readDue(ctx, reads, cutoff, start, due)
}

// readDue reads the pass's due needs: the expired receipts' debts first, then each chosen object
// within the budget.
func (s *RepairStep) readDue(ctx, reads context.Context, cutoff, start time.Time, due []owed) {
	chosen := choose(due)
	debts, through, err := s.expiredReceiptNeeds(ctx, cutoff, start)
	if err != nil {
		s.log().Error("dispatch ci repair: prove the receipt's copy left the stream", "error", err)
	}
	for object, debt := range debts {
		if ctx.Err() != nil {
			break
		}
		if err := s.readExpiredReceipt(reads, debt, through); err != nil {
			s.log().Error("dispatch ci repair: expired copy remains unread", "kind", object.Kind,
				"repo", object.Repo, "sha", debt.object.HeadSHA, "object_id", object.ID, "attempt", object.Attempt, "error", err)
		}
	}
	spent, read := 0, 0
	for _, n := range withinBudget(chosen, s.readsPerPass()-len(debts)) {
		if ctx.Err() != nil {
			break
		}
		if _, wasDue := debts[n.key()]; wasDue {
			continue
		}
		spent += n.requests
		read++
		s.read(reads, n)
	}
	s.log().Info("dispatch ci repair: pass", "cutoff", cutoff, "due", len(chosen), "read", read, "requests", spent,
		"left", len(chosen)-read)
}

// readsPerPass is the step's request budget for one pass.
func (s *RepairStep) readsPerPass() int {
	if s.ReadsPerPass > 0 {
		return s.ReadsPerPass
	}
	return CIRepairReadsPerPass
}

// withinBudget is the first of chosen, in their order, whose requests sum to at most budget: one an
// object, a listing's pages. The first that does not fit ends the pass's reads, so a later, smaller
// read never goes before it.
func withinBudget(chosen []owed, budget int) []owed {
	spent := 0
	for i, n := range chosen {
		if spent+n.requests > budget {
			return chosen[:i]
		}
		spent += n.requests
	}
	return chosen
}

// cutoff is the time due needs are compared with (plan D7): now where dispatch-ci holds no message
// it has not delivered and no fetched message is uncommitted; otherwise the least of the oldest
// uncommitted message's publish time and the newest fetched one's, so no need is read while a
// message that may answer it waits in the stream or in the intake. false: read nothing this pass,
// as where the durable holds messages and the intake has committed nothing for stuckAfter.
func (s *RepairStep) cutoff(ctx context.Context, now time.Time) (time.Time, bool, error) {
	pending, exists, err := s.Publisher.Pending(ctx)
	if err != nil {
		return time.Time{}, false, err
	}
	if !exists {
		return time.Time{}, false, nil
	}
	var lastCommit, oldestOpen, fetched *time.Time
	if err := s.Pool.QueryRow(ctx, `select max(last_commit_at), min(oldest_open_published_at),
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

// dueNeedsSQL is dueNeeds' query.
const dueNeedsSQL = `select kind, object_id, object_name, repo, head_sha, suite_id, attempt, need,
			origin, due, never_read, can_hold, requests
		from (
			select n.*, (n.read_at is null or n.read_at < n.origin) as never_read,
				case when n.read_at is null or n.read_at < n.origin then
					n.origin + case n.need
						when 4 then interval '0' when 5 then interval '0'
						when 6 then $3::bigint * interval '1 microsecond'
						when 9 then ($2::bigint + $1::bigint) * interval '1 microsecond'
						else $2::bigint * interval '1 microsecond' end
				else n.read_at + least(greatest($1::bigint * interval '1 microsecond', n.read_at - n.origin),
					$6::bigint * interval '1 microsecond') end as due
			from ci_repair_needs n
			where n.gave_up_at is null or n.gave_up_at > $5
		) d
		where d.due <= $4
			and (d.need <> 9 or d.head_last_delivery_at is null
				or d.head_last_delivery_at + $1::bigint * interval '1 microsecond' <= $4)
			and not exists (select 1 from ci_receipt_debts r
				where r.repo = lower(d.repo) and r.head_sha = d.head_sha and r.kind = d.kind
					and r.object_id = d.object_id and r.context = d.object_name and r.attempt = d.attempt
					and d.origin <= r.received_at
					and (r.claimed_through >= r.raw_seq or
						r.received_at <= $7 and r.stream_epoch =
							(select stream_epoch from ci_event_positions where durable = 'dispatch-ci' and worker = 0)
						and exists (select 1 from ci_receipt_uncovered u where
							(u.repo, u.head_sha, u.kind, u.object_id, u.context, u.attempt, u.stream_epoch, u.delivery_guid) =
							(r.repo, r.head_sha, r.kind, r.object_id, r.context, r.attempt, r.stream_epoch, r.delivery_guid))))
		order by d.never_read desc, d.due, d.need`

// dueNeeds are the needs of ci_repair_needs due by cutoff and not given up by now, with their due
// times (plan D7): a need never read after its origin is due at its origin plus G (GJob for need 6;
// nothing for needs 4 and 5; G plus W for need 9); one read after its origin at its read time plus
// the larger of W and the time from origin to that read, at most longestWait. Need 9 is due only at
// a head with no delivery within W of the cutoff.
func (s *RepairStep) dueNeeds(ctx context.Context, cutoff, now time.Time) ([]owed, error) {
	rows, err := s.Pool.Query(ctx, dueNeedsSQL,
		s.Waits.W.Microseconds(), s.Waits.G.Microseconds(), s.Waits.GJob.Microseconds(), cutoff, now,
		longestWait.Microseconds(), cutoff.Add(-contracts.GitHubCICopyTTL))
	if err != nil {
		return nil, err
	}
	return collectOwed(rows)
}

// collectOwed scans the due query's rows.
func collectOwed(rows pgx.Rows) ([]owed, error) {
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (owed, error) {
		var n owed
		var kind string
		var attempt int32
		var requests int32
		err := row.Scan(&kind, &n.object.ID, &n.object.Name, &n.object.Repo, &n.object.HeadSHA, &n.suiteID, &attempt,
			&n.need, &n.origin, &n.due, &n.neverRead, &n.canHold, &requests)
		n.object.Kind, n.object.Attempt = kind, int(attempt)
		n.requests = min(max(int(requests), 1), maxListingPages)
		return n, err
	})
}

// choose orders due (as dueNeeds orders it: never read first, then by due time) into the reads of
// one pass: each object under its earliest due need, and at most one object of need 9 a head,
// those that can hold the listener's settlement first, then those never read, then the earliest due.
func choose(due []owed) []owed {
	earliest := map[lanerepair.Object]owed{}
	for _, n := range due {
		if held, ok := earliest[n.key()]; !ok || n.due.Before(held.due) || n.due.Equal(held.due) && n.need < held.need {
			earliest[n.key()] = n
		}
	}
	quiet := map[string]owed{}
	var chosen []owed
	for _, n := range earliest {
		if n.need != 9 {
			chosen = append(chosen, n)
			continue
		}
		head := strings.ToLower(n.object.Repo) + "@" + n.object.HeadSHA
		if held, ok := quiet[head]; !ok || quietFirst(n, held) {
			quiet[head] = n
		}
	}
	for _, n := range quiet {
		chosen = append(chosen, n)
	}
	slices.SortFunc(chosen, func(a, b owed) int {
		switch {
		case a.neverRead != b.neverRead:
			if a.neverRead {
				return -1
			}
			return 1
		case !a.due.Equal(b.due):
			return a.due.Compare(b.due)
		case a.need != b.need:
			return a.need - b.need
		}
		return strings.Compare(fmt.Sprint(a.key()), fmt.Sprint(b.key()))
	})
	return chosen
}

// quietFirst reports whether a comes before b for the one need-9 read of a head: an object that
// can hold the listener's settlement first, then one never read, then the earliest due.
func quietFirst(a, b owed) bool {
	switch {
	case a.canHold != b.canHold:
		return a.canHold
	case a.neverRead != b.neverRead:
		return a.neverRead
	case !a.due.Equal(b.due):
		return a.due.Before(b.due)
	}
	return fmt.Sprint(a.key()) < fmt.Sprint(b.key())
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

// noteGaveUp sets the gave-up gauge from the objects whose need gave up by now, by can_hold and
// head_open, and logs each new give-up once: an object at a head that the previous successful pass
// of this process did not find given up. The first pass of a process takes as new those whose
// give-up or newest read falls in the 24 hours before it, so a need first read more than a day
// after its origin, which gives up the moment it is read, is new too. A give-up writes nothing to
// the record, yet its head now reads the repair_gave_up gap, so for each new one it owes the check
// states of every pull request whose head or former head that is (oweHead). The set of give-ups
// seen moves only when the query and every owe succeed: a failed pass leaves its give-ups new for
// the next. The set is the process's own: another process that takes the reconcile lease, and a
// restart, logs and owes the last 24 hours' give-ups again.
func (s *RepairStep) noteGaveUp(ctx context.Context, now time.Time) error {
	return s.noteGaveUpFrom(ctx, s.Pool, gaveUpSQL, now)
}

// noteGaveUpFrom is noteGaveUp with its query, query, run on q.
func (s *RepairStep) noteGaveUpFrom(ctx context.Context, q repairQuerier, query string, now time.Time) error {
	rows, err := q.Query(ctx, query, now)
	if err != nil {
		return err
	}
	defer rows.Close()
	s.mu.Lock()
	seen, primed := s.seen, s.primed
	s.mu.Unlock()
	counts := map[[2]bool]int64{}
	current := map[giveUpKey]bool{}
	var fresh []givenUp
	for rows.Next() {
		var g givenUp
		var readAt time.Time
		if err := rows.Scan(&g.key.kind, &g.repo, &g.key.sha, &g.key.id, &g.key.name, &g.key.attempt, &g.need, &g.origin,
			&g.gaveUp, &readAt, &g.canHold, &g.headOpen); err != nil {
			return err
		}
		g.key.repo = strings.ToLower(g.repo)
		counts[[2]bool{g.canHold, g.headOpen}]++
		current[g.key] = true
		isNew := !seen[g.key]
		if !primed {
			isNew = now.Sub(maxTime(g.gaveUp, readAt)) < giveUpAfter
		}
		if isNew {
			fresh = append(fresh, g)
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	rows.Close()
	s.setGaveUp(counts)
	type head struct{ repo, sha string }
	var owed []head
	for _, g := range fresh {
		if h := (head{g.key.repo, g.key.sha}); !slices.Contains(owed, h) {
			owed = append(owed, h)
		}
	}
	for _, h := range owed {
		if err := oweHead(ctx, s.Pool, h.repo, h.sha); err != nil {
			return err
		}
	}
	for _, g := range fresh {
		s.log().Warn("dispatch ci repair: gave up", "kind", g.key.kind, "repo", g.repo, "head_sha", g.key.sha,
			"object_id", g.key.id, "object_name", g.key.name, "attempt", g.key.attempt, "need", g.need, "origin", g.origin,
			"gave_up_at", g.gaveUp, "can_hold", g.canHold, "head_open", g.headOpen)
	}
	s.mu.Lock()
	s.seen, s.primed = current, true
	s.mu.Unlock()
	return nil
}

// gaveUpSQL is noteGaveUp's query of the needs that gave up by $1.
const gaveUpSQL = `select distinct on (n.kind, lower(n.repo), n.head_sha, n.object_id, n.object_name, n.attempt)
			n.kind, n.repo, n.head_sha, n.object_id, n.object_name, n.attempt, n.need, n.origin, n.gave_up_at,
			coalesce(n.read_at, n.gave_up_at), n.can_hold,
			exists (select 1 from pull_request_heads h
				where lower(h.repo) = lower(n.repo) and h.head_sha = n.head_sha and h.state = 'open')
		from ci_repair_needs n
		where n.gave_up_at <= $1
		order by n.kind, lower(n.repo), n.head_sha, n.object_id, n.object_name, n.attempt, n.gave_up_at`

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
