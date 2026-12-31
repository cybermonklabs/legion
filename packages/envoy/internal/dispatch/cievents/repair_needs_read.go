package cievents

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/lanerepair"
)

const stuckAfter = 2 * time.Minute

var reasons = map[int]string{3: contracts.RepairSuiteShort, 4: contracts.RepairUnresolved, 5: contracts.RepairBodyOmitted}

func (s *RepairStep) listNeeds(ctx context.Context) ([]owed, error) {
	now := s.now()
	cutoff, ok, err := s.cutoff(ctx, now)
	if err != nil {
		return nil, fmt.Errorf("read the intake's position: %w", err)
	}
	if !ok {
		s.log().Warn("dispatch ci repair: the intake is stuck or holds no position; no owed object is read this pass")
		return nil, nil
	}
	pending, err := s.Publisher.AnswersPending(ctx)
	if err != nil {
		return nil, err
	}
	answersThrough, _, err := s.appliedThrough(ctx, lanerepair.AnswersDurable, pending, now)
	if err != nil {
		return nil, fmt.Errorf("read the position of the repair's answers: %w", err)
	}
	due, err := s.dueNeeds(ctx, cutoff, answersThrough, now)
	if err != nil {
		return nil, fmt.Errorf("read the needs: %w", err)
	}
	if err := s.noteGapReads(ctx, answersThrough, now); err != nil {
		return nil, fmt.Errorf("note the reads after a gap: %w", err)
	}
	return due, nil
}

func (s *RepairStep) readNeeds(ctx context.Context, p *repairPass, due []owed) {
	if len(due) == 0 || s.streamRoom(ctx, &p.needsStop) != nil {
		return
	}
	accounts := map[string][]owed{}
	for _, n := range choose(due) {
		account, _, _ := strings.Cut(strings.ToLower(n.object.Repo), "/")
		accounts[account] = append(accounts[account], n)
	}
	var wg sync.WaitGroup
	for account, needs := range accounts {
		r := s.readsOf(ctx, p, account, min(NeedReadsPerPass, s.readsPerPass()), &p.needsStop)
		r.needs = true
		p.needs[account] = r
		wg.Go(func() { s.readAccountNeeds(ctx, p, r, needs) })
	}
	wg.Wait()
}

type needQueue struct {
	needs []owed
	next  int
}

func (s *RepairStep) nextNeed(ctx context.Context, p *repairPass, r *installationReads, q *needQueue) (owed, bool) {
	for q.next < len(q.needs) {
		n := q.needs[q.next]
		state, deferred := s.readable(ctx, p, r, n.object)
		if deferred || r.halted() || ctx.Err() != nil || state == repoReadable && r.left() == 0 {
			break
		}
		q.next++
		if state == repoReadable && s.fits(r, n) {
			return n, true
		}
	}
	return owed{}, false
}

func (s *RepairStep) fits(r *installationReads, n owed) bool {
	if n.requests == 1 {
		return true
	}
	if r.left() < n.requests {
		return false
	}
	count, known := r.knownCount(installationLimit{r.installation, limitOf(n.object.Kind)})
	return known && repairRoom(repairMoment{window: count.Window, counted: true, outstanding: count.Charges}) >= n.requests
}

func (s *RepairStep) readAccountNeeds(ctx context.Context, p *repairPass, r *installationReads, needs []owed) {
	read, queue := 0, &needQueue{needs: needs}
	for {
		n, ok := s.nextNeed(ctx, p, r, queue)
		if !ok {
			break
		}
		err := s.readNeed(r.ctx, n)
		if err == nil {
			read++
			continue
		}
		if !r.deferred(err) {
			o := n.object
			s.log().Warn("dispatch ci repair: an owed object remains unread", "kind", o.Kind, "repo", o.Repo, "head_sha", o.HeadSHA,
				"object_id", o.ID, "object_name", o.Name, "attempt", o.Attempt, "need", n.need, "error", err)
		}
	}
	s.log().Info("dispatch ci repair: owed objects", "account", r.account, "installation", r.installation, "due", len(needs),
		"read", read, "requests", r.admitted, "left", len(needs)-read)
}

func (s *RepairStep) readNeed(ctx context.Context, n owed) error {
	fields := lanerepair.Fields{Reason: contracts.RepairOverdue, Need: strconv.Itoa(n.need)}
	if reason, ok := reasons[n.need]; ok {
		fields.Reason = reason
	}
	listing := n.object.Kind == lanerepair.SuiteRuns
	var held map[int64]listedRun
	if listing {
		var err error
		if held, err = s.listedRuns(ctx, n.object.ID, n.object.Attempt); err != nil {
			return fmt.Errorf("read the suite's runs before its listing: %w", err)
		}
	}
	read, _, err := s.Publisher.ReadInEpoch(ctx, n.object, RepairCaller, 0, nil)
	if err != nil {
		return err
	}
	if listing {
		fields.ListingResult = listingResult(read.Answers, held)
	}
	if _, err := s.Publisher.PublishRead(ctx, read, fields); err != nil {
		if listing {
			s.answers.Inc([2]string{"need", fields.Need}, [2]string{"result", contracts.ListingFailed})
		}
		return err
	}
	return nil
}

func (s *RepairStep) cutoff(ctx context.Context, now time.Time) (time.Time, bool, error) {
	pending, exists, err := s.Publisher.Pending(ctx)
	if err != nil || !exists {
		return time.Time{}, false, err
	}
	through, lastCommit, err := s.appliedThrough(ctx, copyPositionKey(s.Publisher.CopyStream()), pending, now)
	if err != nil || pending > 0 && (lastCommit == nil || now.Sub(*lastCommit) > stuckAfter) {
		return time.Time{}, false, err
	}
	return through, !through.IsZero(), nil
}

func (s *RepairStep) appliedThrough(ctx context.Context, position string, pending uint64, now time.Time) (through time.Time,
	lastCommit *time.Time, err error) {
	var oldestOpen, fetched *time.Time
	if err := s.Pool.QueryRow(ctx, `select max(last_commit_at), min(oldest_open_published_at),
			max(fetched_published_at) filter (where worker = 0)
		from ci_event_positions where durable = $1`, position).Scan(&lastCommit, &oldestOpen, &fetched); err != nil {
		return time.Time{}, nil, err
	}
	switch {
	case pending == 0 && oldestOpen == nil:
		through = now
	case oldestOpen != nil && (fetched == nil || oldestOpen.Before(*fetched)):
		through = oldestOpen.UTC()
	case fetched != nil:
		through = fetched.UTC()
	}
	return through, lastCommit, nil
}

type listedRun struct {
	status, conclusion string
	completedAt        *time.Time
	placed             bool
}

func (s *RepairStep) listedRuns(ctx context.Context, suite int64, attempt int) (map[int64]listedRun, error) {
	type row struct {
		id int64
		listedRun
	}
	rows, err := collect(ctx, s.Pool, `select r.check_run_id, r.status, r.conclusion, r.completed_at,
			$2::integer <= 1 or coalesce(coalesce(j.run_attempt, r.listed_attempt) = $2::integer, false)
		from ci_check_runs r left join ci_workflow_jobs j on j.job_id = r.check_run_id
		where r.check_suite_id = $1 and not r.stub`, func(r *row) []any {
		return []any{&r.id, &r.status, &r.conclusion, &r.completedAt, &r.placed}
	}, suite, attempt)
	if err != nil {
		return nil, err
	}
	held := make(map[int64]listedRun, len(rows))
	for _, r := range rows {
		held[r.id] = r.listedRun
	}
	return held, nil
}

func isHeld(answer lanerepair.Answer, held map[int64]listedRun) bool {
	run, ok := held[answer.ID]
	var listed struct {
		Status      string     `json:"status"`
		Conclusion  string     `json:"conclusion"`
		CompletedAt *time.Time `json:"completed_at"`
	}
	if !ok || !run.placed || answer.TooLarge || json.Unmarshal(answer.Body, &listed) != nil {
		return false
	}
	return listed.Status == run.status && listed.Conclusion == run.conclusion && instant(listed.CompletedAt) == instant(run.completedAt)
}

func listingResult(answers []lanerepair.Answer, held map[int64]listedRun) string {
	result := contracts.ListingNothingNew
	for _, answer := range answers {
		if answer.Status != http.StatusOK || answer.Phase == contracts.RepairPhaseToken {
			return contracts.ListingFailed
		}
		if answer.Kind != contracts.GithubCheckSuite && !isHeld(answer, held) {
			result = contracts.ListingChanged
		}
	}
	return result
}
