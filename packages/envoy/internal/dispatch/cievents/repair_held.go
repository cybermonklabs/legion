package cievents

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/githubreads"
	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
)

// HeldReadsLease is held while the loop for re-runs reads. The delivery reconcile holds its own lease for a
// whole pass, so the two cannot share one.
const HeldReadsLease = "ci-held-reads"

// HeldReadsPerFiveMinutes and HeldReadsPerPassWindow bound what the loop for re-runs sends to all
// installations together, in any 5 minutes and in any CIRepairPassWindow.
const (
	HeldReadsPerFiveMinutes = 40
	HeldReadsPerPassWindow  = 300
)

const (
	heldQuiet        = 10 * time.Second
	heldLooksAgain   = 10 * time.Second
	heldLeaseAgain   = time.Second
	heldFailedAgain  = time.Minute
	heldPassGap      = time.Second
	heldReadsLast    = 30 * time.Second
	heldAnswersLast  = 5 * time.Second
	heldAnswersEvery = 250 * time.Millisecond
	heldTriesKept    = 24 * time.Hour
	heldCredentials  = 2
)

var errListLeftToThePass = errors.New("GitHub did not give the whole list; the need stays for the next pass")

type suiteAttempt struct {
	suite   int64
	attempt int
}

type heldCommit struct {
	revision      uint64
	created, look time.Time
}

type heldReads struct {
	step        *RepairStep
	leases      duty.Leases
	commits     map[HeadRef]heldCommit
	tried       map[suiteAttempt]time.Time
	holds       staleHolds
	answersLast time.Duration
}

func newHeldReads(s *RepairStep, leases duty.Leases) *heldReads {
	return &heldReads{step: s, leases: leases, commits: map[HeadRef]heldCommit{}, tried: map[suiteAttempt]time.Time{}}
}

// RunHeld runs the loop for re-runs until ctx ends. wake is signalled where the listener's requests or the
// lane's serving may have changed.
func (s *RepairStep) RunHeld(ctx context.Context, leases duty.Leases, wake <-chan struct{}) {
	if s == nil || s.Pool == nil || s.Publisher == nil || s.ListenerRequests == nil {
		return
	}
	duty.RunWoken(ctx, duty.WokenLoop{Wake: wake, MinGap: heldPassGap, Pass: newHeldReads(s, leases).pass})
}

func (h *heldReads) pass(ctx context.Context) (next time.Time) {
	now := h.step.now()
	if err := h.lookAtDue(ctx, now); err != nil {
		if ctx.Err() == nil {
			h.step.log().Warn("dispatch ci repair: the loop for re-runs cannot look at the commits that the listener asks for; it tries again",
				"after", heldFailedAgain.String(), "error", err)
		}
		return now.Add(heldFailedAgain)
	}
	for _, commit := range h.commits {
		if !commit.look.IsZero() && (next.IsZero() || commit.look.Before(next)) {
			next = commit.look
		}
	}
	return next
}

func (h *heldReads) lookAtDue(ctx context.Context, now time.Time) error {
	serving, err := Serving(ctx, h.step.Pool)
	if err != nil {
		return fmt.Errorf("read whether the lane serves: %w", err)
	}
	if !serving {
		clear(h.commits)
		return nil
	}
	if err := h.follow(ctx, now); err != nil {
		return err
	}
	maps.DeleteFunc(h.tried, func(_ suiteAttempt, at time.Time) bool { return now.Sub(at) > heldTriesKept })
	var refs []HeadRef
	for ref, commit := range h.commits {
		if len(refs) < lookGroup && !commit.look.IsZero() && !commit.look.After(now) {
			refs = append(refs, ref)
		}
	}
	if len(refs) == 0 {
		return nil
	}
	m, err := h.step.intakeMoment(ctx)
	if err != nil {
		return err
	}
	if !m.known {
		h.lookAt(refs, now.Add(heldFailedAgain))
		return nil
	}
	due, err := h.due(ctx, m, refs)
	if err != nil || len(due) == 0 {
		return err
	}
	refs = refs[:0]
	for _, n := range due {
		if ref := n.head(); !slices.Contains(refs, ref) {
			refs = append(refs, ref)
		}
	}
	if !duty.ExclusiveFenced(ctx, h.step.log(), h.leases, HeldReadsLease, time.Time{}, 0, func(ctx context.Context) {
		err = h.read(ctx, m, refs)
	}) {
		h.lookAt(refs, now.Add(heldLeaseAgain))
		return nil
	}
	if err != nil {
		h.lookAt(refs, now.Add(heldFailedAgain))
	}
	return err
}

func (h *heldReads) lookAt(refs []HeadRef, at time.Time) {
	for _, ref := range refs {
		commit := h.commits[ref]
		commit.look = at
		h.commits[ref] = commit
	}
}

func (h *heldReads) follow(ctx context.Context, now time.Time) error {
	requests, err := h.step.ListenerRequests(ctx)
	if err != nil {
		return fmt.Errorf("list the listener's requests: %w", err)
	}
	asked := make(map[HeadRef]heldCommit, len(requests))
	for _, request := range requests {
		ref := HeadRef{Repo: strings.ToLower(request.Head.Owner + "/" + request.Head.Repo), SHA: request.Head.SHA}
		if held := asked[ref]; held.revision < request.Revision {
			asked[ref] = heldCommit{revision: request.Revision, created: request.Created, look: now}
		}
	}
	for ref, commit := range asked {
		if held, ok := h.commits[ref]; ok && held.revision == commit.revision {
			asked[ref] = held
		}
	}
	h.commits = asked
	return nil
}

type heldRow struct {
	needRow
	message *time.Time
}

func (n owed) head() HeadRef {
	return HeadRef{Repo: strings.ToLower(n.object.Repo), SHA: n.object.HeadSHA}
}

func (n owed) suiteAttempt() suiteAttempt {
	return suiteAttempt{suite: n.object.ID, attempt: n.object.Attempt}
}

func (h *heldReads) needs(ctx context.Context, m intakeMoment, refs []HeadRef) (rows []heldRow, err error) {
	asked := askHeads(refs)
	if err := h.step.underNeedsLimit(ctx, readOfReruns, "begin read only", func(ctx context.Context, tx pgx.Tx) (err error) {
		rows, err = collect(ctx, tx, `select needs.*, newest.message
			from unnest($8::text[], $9::text[]) q(repo, head_sha)
			cross join lateral (`+needRows(`ci_repair_needs n where lower(n.repo) = q.repo and n.head_sha = q.head_sha and n.need = 3 and n.attempt > 1 offset 0`)+`) needs
			cross join `+fmt.Sprintf(newestOf, "q")+` newest`, func(r *heldRow) []any {
			return append(r.columns(), &r.message)
		}, append(h.step.needWaits(m.answersThrough), asked.repos, asked.shas)...)
		return err
	}); err != nil {
		return nil, fmt.Errorf("read the needs of the commits that the listener asks for: %w", err)
	}
	return rows, nil
}

func (h *heldReads) due(ctx context.Context, m intakeMoment, refs []HeadRef) ([]owed, error) {
	rows, err := h.needs(ctx, m, refs)
	if err != nil {
		return nil, err
	}
	h.lookAt(refs, time.Time{})
	lookBy := func(ref HeadRef, at time.Time) {
		if commit := h.commits[ref]; commit.look.IsZero() || at.Before(commit.look) {
			h.lookAt([]HeadRef{ref}, at)
		}
	}
	for _, ref := range refs {
		if h.commits[ref].created.After(m.cutoff) {
			lookBy(ref, m.now.Add(heldLooksAgain))
		}
	}
	var due []owed
	wait := min(heldQuiet, h.step.Waits.G)
	for _, r := range rows {
		if _, tried := h.tried[r.suiteAttempt()]; tried || !r.neverRead || r.heldBack || r.gaveUp != nil && !r.gaveUp.After(m.now) {
			continue
		}
		quiet := utc(r.message).Add(wait)
		switch {
		case quiet.After(m.now):
			lookBy(r.head(), quiet)
		case quiet.After(m.cutoff):
			lookBy(r.head(), m.now.Add(heldLooksAgain))
		default:
			n := r.owed
			n.requests, n.leftToThePass = min(max(n.requests, 1), suiteRunsMaxPages), true
			due = append(due, n)
		}
	}
	slices.SortFunc(due, byTurn)
	return due, nil
}

func (h *heldReads) read(ctx context.Context, m intakeMoment, refs []HeadRef) error {
	due, err := h.due(ctx, m, refs)
	if err != nil || len(due) == 0 {
		return err
	}
	s, start := h.step, time.Now()
	fit, most, err := s.recordHeld(ctx, due)
	if err != nil {
		return fmt.Errorf("record the lists before the first request; none is sent: %w", err)
	}
	for _, n := range due {
		h.tried[n.suiteAttempt()] = m.now
	}
	listed, sent := h.list(ctx, start, fit, most)
	s.log().Info("dispatch ci repair: listed the runs of suites that ran again", "suites", len(due), "lists", len(listed),
		"requests", sent, "most", most, "left_to_the_pass", len(due)-len(listed))
	h.untilApplied(ctx, m, refs, listed)
	return nil
}

func (h *heldReads) list(ctx context.Context, start time.Time, fit []owed, most int) (listed map[suiteAttempt]bool, sent int) {
	s, p, left := h.step, newRepairPass(start, heldReadsLast), most
	ctx, cancel := context.WithDeadline(ctx, start.Add(heldReadsLast))
	defer cancel()
	p.beginOnce.Do(func() { p.sends = true })
	listed = map[suiteAttempt]bool{}
	for _, n := range fit {
		account, _, _ := strings.Cut(n.object.Repo, "/")
		r := s.installationOf(ctx, p, account)
		r.needs, r.holds = true, &h.holds
		r.ctx = githubreads.WithBudget(r.ctx, left)
		if state, deferred := s.readable(ctx, p, r, n.object); state == repoReadable && !deferred && !r.halted() && !r.needsStopped.Load() &&
			fitsIn(n.requests, r.roomOn(onREST)) && s.readDue(&accountScan{reads: r, due: []owed{n}}, 0) {
			listed[n.suiteAttempt()] = true
		}
		left = r.left()
	}
	return listed, most - left
}

func (h *heldReads) untilApplied(ctx context.Context, m intakeMoment, refs []HeadRef, listed map[suiteAttempt]bool) {
	if len(listed) == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, cmp.Or(h.answersLast, heldAnswersLast))
	defer cancel()
	tick := time.NewTicker(heldAnswersEvery)
	defer tick.Stop()
	for {
		rows, err := h.needs(ctx, m, refs)
		if err != nil || !slices.ContainsFunc(rows, func(r heldRow) bool { return r.neverRead && listed[r.suiteAttempt()] }) {
			return
		}
		select {
		case <-tick.C:
		case <-ctx.Done():
			return
		}
	}
}

type begunReads struct{ passes, held, heldInWindow, heldLately int }

func (b begunReads) asPasses() int {
	return b.passes + (b.held+CIRepairReadsPerPass-1)/CIRepairReadsPerPass
}

func (b begunReads) roomForHeld() int {
	return min(HeldReadsPerFiveMinutes-b.heldLately, HeldReadsPerPassWindow-b.heldInWindow,
		CIRepairPassesPerHour*CIRepairReadsPerPass-CIRepairReadsPerPass*b.passes-b.held)
}

func countBegun(ctx context.Context, tx pgx.Tx) (b begunReads, err error) {
	if _, err := advisorystore.LockCIRepairPasses().Exec(ctx, tx); err != nil {
		return b, err
	}
	if _, err := tx.Exec(ctx, `delete from ci_repair_passes where started_at <= clock_timestamp()
			- ($1::bigint + case when held_requests > 0 then $2::bigint else 0 end) * interval '1 microsecond'`,
		CIRepairPassWindow.Microseconds(), heldReadsLast.Microseconds()); err != nil {
		return b, err
	}
	err = tx.QueryRow(ctx, `select count(*) filter (where held_requests = 0),
			coalesce(sum(held_requests) filter (where started_at > clock_timestamp() - $1::bigint * interval '1 microsecond'), 0),
			coalesce(sum(held_requests), 0),
			coalesce(sum(held_requests) filter (where started_at > clock_timestamp() - $2::bigint * interval '1 microsecond'), 0)
		from ci_repair_passes`, CIRepairPassWindow.Microseconds(), (5*time.Minute+heldReadsLast).Microseconds()).
		Scan(&b.passes, &b.held, &b.heldInWindow, &b.heldLately)
	return b, err
}

func (s *RepairStep) recordHeld(ctx context.Context, due []owed) (fit []owed, most int, err error) {
	err = duty.WriteFenced(ctx, s.Pool, pgx.TxOptions{}, func(tx pgx.Tx) error {
		begun, err := countBegun(ctx, tx)
		if err != nil {
			return err
		}
		if fit, most = heldThatFit(due, begun.roomForHeld()); most == 0 {
			return nil
		}
		_, err = tx.Exec(ctx, `insert into ci_repair_passes (started_at, held_requests) values (clock_timestamp(), $1)`, most)
		return err
	})
	if err != nil {
		return nil, 0, err
	}
	return fit, most, nil
}

func heldThatFit(due []owed, room int) (fit []owed, most int) {
	paid := map[string]bool{}
	for _, n := range due {
		requests := n.requests
		if !paid[n.object.Repo] {
			requests += heldCredentials
		}
		if most+requests > room {
			continue
		}
		paid[n.object.Repo], most, fit = true, most+requests, append(fit, n)
	}
	return fit, most
}
