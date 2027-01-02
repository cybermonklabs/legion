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

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/githubreads"
	"github.com/sjawhar/envoy/internal/dispatch/githubsend"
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

var (
	heldShare       = githubsend.Share{Key: "ci-repair-held-reads", Limit: HeldReadsPerPassWindow, Window: passShareWindow + heldReadsLast.Round(time.Minute)}
	heldLatelyShare = githubsend.Share{Key: "ci-repair-held-reads:5-minutes", Limit: HeldReadsPerFiveMinutes,
		Window: 5*time.Minute + time.Minute + heldReadsLast.Round(time.Minute)}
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
	requests    []contracts.CIReadRequest
	commits     map[HeadRef]heldCommit
	tried       map[suiteAttempt]time.Time
	holds       staleHolds
	answersLast time.Duration
}

func newHeldReads(s *RepairStep, leases duty.Leases) *heldReads {
	return &heldReads{step: s, leases: leases, commits: map[HeadRef]heldCommit{}, tried: map[suiteAttempt]time.Time{}}
}

// RunHeld runs the loop for re-runs until ctx ends, whichever readers serve. wake is signalled where the
// listener's requests may have changed.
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
	due, _, err := h.due(ctx, m, refs)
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
		ref := requestedHead(request)
		if held := asked[ref]; held.revision < request.Revision {
			asked[ref] = heldCommit{revision: request.Revision, created: request.Created, look: now}
		}
	}
	for ref, commit := range asked {
		if held, ok := h.commits[ref]; ok && held.revision == commit.revision {
			asked[ref] = held
		}
	}
	h.commits, h.requests = asked, requests
	return nil
}

func requestedHead(request contracts.CIReadRequest) HeadRef {
	return HeadRef{Repo: strings.ToLower(request.Head.Owner + "/" + request.Head.Repo), SHA: request.Head.SHA}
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
	if err := h.step.underNeedsLimit(ctx, readOfReruns, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) (err error) {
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

func (h *heldReads) due(ctx context.Context, m intakeMoment, refs []HeadRef) (due []owed, starts []judgedCommit, err error) {
	rows, err := h.needs(ctx, m, refs)
	if err != nil {
		return nil, nil, err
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
	isQuiet := func(ref HeadRef, last *time.Time) bool {
		quiet := utc(last).Add(min(heldQuiet, h.step.Waits.G))
		switch {
		case quiet.After(m.now):
			lookBy(ref, quiet)
		case quiet.After(m.cutoff):
			lookBy(ref, m.now.Add(heldLooksAgain))
		default:
			return true
		}
		return false
	}
	for _, r := range rows {
		if _, tried := h.tried[r.suiteAttempt()]; tried || !r.neverRead || r.heldBack || r.gaveUp != nil && !r.gaveUp.After(m.now) {
			continue
		}
		if isQuiet(r.head(), r.message) {
			n := r.owed
			n.requests, n.leftToThePass = min(max(n.requests, 1), suiteRunsMaxPages), true
			due = append(due, n)
		}
	}
	whole, starts, err := h.wholeReads(ctx, m, refs, isQuiet)
	if err != nil {
		return nil, nil, err
	}
	due = append(due, whole...)
	slices.SortFunc(due, byTurn)
	return due, starts, nil
}

func (h *heldReads) wholeReads(ctx context.Context, m intakeMoment, refs []HeadRef, isQuiet func(HeadRef, *time.Time) bool) (reads []owed, starts []judgedCommit, err error) {
	current, err := h.step.currentRequests(ctx, slices.DeleteFunc(slices.Clone(h.requests), func(request contracts.CIReadRequest) bool {
		return !slices.Contains(refs, requestedHead(request))
	}))
	if err != nil {
		return nil, nil, fmt.Errorf("read which of the listener's requests are current: %w", err)
	}
	facts, err := h.step.factsOf(ctx, current)
	if err != nil {
		return nil, nil, fmt.Errorf("judge the commits that the listener asks for: %w", err)
	}
	waiting, err := h.step.waitsForReads(ctx, m, current)
	if err != nil {
		return nil, nil, fmt.Errorf("read what the commits that the listener asks for wait for: %w", err)
	}
	var rows []silentRow
	for _, f := range facts {
		counted := f.hasRow && !utc(f.heard).After(utc(f.message))
		if f.open || waiting[f.ref] || h.commits[f.ref].created.After(m.cutoff) || counted && f.silentRow.wholeReads > 0 || !isQuiet(f.ref, f.last) {
			continue
		}
		row := f.silentRow
		if !counted {
			row = f.startsOver(true, latest(utc(f.heard), utc(f.storedAt)))
			starts = append(starts, judgedCommit{silentRow: row})
		}
		rows = append(rows, row)
	}
	reads, _, err = h.step.wholeReadsOf(ctx, rows)
	return reads, starts, err
}

func (h *heldReads) startRows(ctx context.Context, m intakeMoment, starts []judgedCommit, fit []owed) error {
	starts = slices.DeleteFunc(starts, func(j judgedCommit) bool {
		return !slices.ContainsFunc(fit, func(n owed) bool { return n.whole != nil && n.whole.ref == j.ref })
	})
	if len(starts) == 0 {
		return nil
	}
	var through time.Time
	if err := h.step.Pool.QueryRow(ctx, `select coalesce(max(judged_through), $1) from ci_silent_commits`, m.cutoff.Add(-silentRowLasts)).Scan(&through); err != nil {
		return err
	}
	return h.step.writeJudged(ctx, starts, nil, through)
}

func (h *heldReads) read(ctx context.Context, m intakeMoment, refs []HeadRef) error {
	due, starts, err := h.due(ctx, m, refs)
	if err != nil || len(due) == 0 {
		return err
	}
	s, start := h.step, time.Now()
	fit, most, err := s.recordHeld(ctx, due)
	if err != nil {
		return fmt.Errorf("record the lists before the first request; none is sent: %w", err)
	}
	if err := h.startRows(ctx, m, starts, fit); err != nil {
		return fmt.Errorf("store the commits before their whole reads; none is read: %w", err)
	}
	for _, n := range due {
		if n.whole == nil {
			h.tried[n.suiteAttempt()] = m.now
		}
	}
	listed, whole, sent, err := h.list(ctx, start, fit, most)
	s.log().Info("dispatch ci repair: read what the listener asks for", "due", len(due), "lists", len(listed), "whole_reads", whole,
		"requests", sent, "most", most, "left_to_the_pass", len(due)-len(listed)-whole)
	h.untilApplied(ctx, m, refs, listed)
	return err
}

func (h *heldReads) list(ctx context.Context, start time.Time, fit []owed, most int) (listed map[suiteAttempt]bool, whole, sent int, err error) {
	s, p, left := h.step, newRepairPass(start, heldReadsLast), most
	ctx, cancel := context.WithDeadline(ctx, start.Add(heldReadsLast))
	defer cancel()
	p.beginOnce.Do(func() { p.sends = true })
	p.silent = &silentWork{}
	listed = map[suiteAttempt]bool{}
	for _, n := range fit {
		account, _, _ := strings.Cut(n.object.Repo, "/")
		r := s.installationOf(ctx, p, account)
		r.needs, r.holds = true, &h.holds
		r.ctx = githubreads.WithBudget(r.ctx, left)
		sc := &accountScan{reads: r, due: []owed{n}}
		if state, deferred := s.readable(ctx, p, r, n.object); state == repoReadable && !deferred && !r.halted() && !r.needsStopped.Load() &&
			fitsIn(n.requests, r.roomOn(onREST)) && s.readDue(sc, 0) {
			listed[n.suiteAttempt()] = true
		}
		err, left = errors.Join(err, sc.err), r.left()
	}
	return listed, int(p.silent.wholeReads.Load()), most - left, err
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

type begunReads struct {
	minute                   time.Time
	passes, held, heldLately int
}

func (b begunReads) asPasses() int {
	return b.passes + (b.held+CIRepairReadsPerPass-1)/CIRepairReadsPerPass
}

func (b begunReads) roomForHeld() int {
	return min(HeldReadsPerFiveMinutes-b.heldLately, HeldReadsPerPassWindow-b.held,
		CIRepairPassesPerHour*CIRepairReadsPerPass-CIRepairReadsPerPass*b.passes-b.held)
}

func countBegun(ctx context.Context, tx pgx.Tx) (b begunReads, err error) {
	if err := githubsend.Lock(ctx, tx, passShare.Key, heldShare.Key, heldLatelyShare.Key); err != nil {
		return b, err
	}
	if b.minute, err = githubsend.Minute(ctx, tx); err != nil {
		return b, err
	}
	var used [3]int64
	for i, share := range []githubsend.Share{passShare, heldShare, heldLatelyShare} {
		if used[i], err = githubsend.Used(ctx, tx, b.minute, share); err != nil {
			return b, err
		}
	}
	b.passes, b.held, b.heldLately = int(used[0]), int(used[1]), int(used[2])
	return b, nil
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
		return githubsend.CountUses(ctx, tx, begun.minute, int64(most), heldShare, heldLatelyShare)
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
