package cievents

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/lanerepair"
)

// WholeCaller is the caller kind of the repair's reads of whole commits, apart from RepairCaller. The
// pass's bounds and the stop at CIRepairUsedCeiling count both together.
const WholeCaller = "ci_repair_whole"

const (
	commitWhole        = "commit_whole"
	wholeNeed          = "whole"
	wholeReadMost      = 20
	leastWholeRequests = 3
)

var errWholeReadCut = fmt.Errorf("the read of a whole commit stops at %d requests", wholeReadMost)

type wholePlan struct {
	requests int
	statuses bool
}

func (s *RepairStep) planWhole(ctx context.Context, refs []HeadRef) ([]wholePlan, error) {
	asked := askHeads(refs)
	return collect(ctx, s.Pool, `select (greatest((checks.runs + $3::bigint - 1) / $3::bigint, 1) + greatest((suites.n + $3::bigint - 1) / $3::bigint, 1)
				+ greatest((workflows.n + $3::bigint - 1) / $3::bigint, 1) + workflows.earlier
				+ case when workflows.queued then greatest((statuses.n + $3::bigint - 1) / $3::bigint, 1) else 0 end)::integer, workflows.queued
		from unnest($1::text[], $2::text[]) with ordinality q(repo, head_sha, place)
		cross join lateral (select count(*) as n from ci_check_suites s where lower(s.repo) = q.repo and s.head_sha = q.head_sha) suites
		cross join lateral (
			select coalesce(sum(greatest(of.held, s.latest_check_runs_count)), 0)::bigint as runs
			from (select x.check_suite_id, count(*) filter (where not coalesce(coalesce(j.run_attempt, x.listed_attempt) < ci_suite_newest_attempt(x.check_suite_id), false)) as held
				from ci_check_runs x left join ci_workflow_jobs j on j.job_id = x.check_run_id
				where lower(x.repo) = q.repo and x.head_sha = q.head_sha and not x.stub group by x.check_suite_id) of
			full join (select check_suite_id, latest_check_runs_count from ci_check_suites
				where lower(repo) = q.repo and head_sha = q.head_sha and not stub) s using (check_suite_id)) checks
		cross join lateral (select count(*) as n from ci_commit_statuses c where lower(c.repo) = q.repo and c.head_sha = q.head_sha) statuses
		cross join lateral (
			select count(*) as n, coalesce(bool_or(r.queued), false) as queued, coalesce(sum(r.newest - 1 - (select count(*) from ci_workflow_runs e
				where e.run_id = r.run_id and e.run_attempt < r.newest and (e.gone or not e.stub and e.status = 'completed'))), 0)::bigint as earlier
			from (select w.run_id, max(w.run_attempt) as newest, bool_or(w.event = 'merge_group') as queued from ci_workflow_runs w
				where lower(w.repo) = q.repo and w.head_sha = q.head_sha group by w.run_id) r) workflows
		order by q.place`, func(p *wholePlan) []any { return []any{&p.requests, &p.statuses} }, asked.repos, asked.shas, int64(lanerepair.ObjectsPerPage))
}

func (s *RepairStep) oweWhole(ctx context.Context, commits []silentRow) ([]owed, error) {
	reads, tooLarge, err := s.wholeReadsOf(ctx, commits)
	if err != nil {
		return nil, err
	}
	return reads, s.storeSilent(ctx, tooLarge)
}

func (s *RepairStep) wholeReadsOf(ctx context.Context, commits []silentRow) (reads []owed, tooLarge []silentRow, err error) {
	if len(commits) == 0 {
		return nil, nil, nil
	}
	refs := make([]HeadRef, len(commits))
	for i, c := range commits {
		refs[i] = c.ref
	}
	plans, err := s.planWhole(ctx, refs)
	if err != nil {
		return nil, nil, fmt.Errorf("count the requests of %d whole reads: %w", len(refs), err)
	}
	at := s.now()
	for i, c := range commits {
		if plans[i].requests > wholeReadMost {
			c.wholeReads, c.readAt = wholeReadsPerMessage, &at
			tooLarge = append(tooLarge, c)
			continue
		}
		_, due := c.next(s.Waits)
		reads = append(reads, owed{object: lanerepair.Object{Kind: commitWhole, Repo: c.ref.Repo, HeadSHA: c.ref.SHA}, origin: c.counts, due: due,
			neverRead: c.wholeReads == 0, requests: plans[i].requests, whole: &c, statuses: plans[i].statuses})
	}
	return reads, tooLarge, nil
}

type listedRunAttempt struct {
	ID      int64  `json:"id"`
	Attempt int    `json:"run_attempt"`
	SuiteID int64  `json:"check_suite_id"`
	Status  string `json:"status"`
}

type wholeRead struct {
	step     *RepairStep
	reads    *installationReads
	ctx      context.Context
	token    string
	read     lanerepair.Read
	requests int
	runs     []listedRunAttempt
	goesOn   bool
	toTheEnd bool
}

func (w *wholeRead) stops() bool { return w.goesOn && !w.toTheEnd }

func (s *RepairStep) readWhole(sc *accountScan, n owed) {
	r, c, silent := sc.reads, *n.whole, sc.reads.pass.silent
	w, from := &wholeRead{step: s, reads: r, ctx: githubrate.WithCaller(r.ctx, WholeCaller), toTheEnd: c.compares != nil}, s.now()
	err := w.run(n.object, n.statuses)
	silent.wholeRequests.Add(int64(w.requests))
	if r.deferred(err) || errors.Is(err, errWholeReadCut) {
		return
	}
	at := s.now()
	switch {
	case err != nil:
		status := statusOf(err)
		if status == 0 || status != c.refused {
			s.log().Warn("dispatch ci repair: GitHub gave no whole answer for a commit", "repo", c.ref.Repo, "head_sha", c.ref.SHA, "status", status, "error", err)
		}
		c.ended, c.asked, c.refused = nil, &at, cmp.Or(status, c.refused)
	case w.goesOn:
		c.ended, c.asked, c.askNext = nil, &at, c.compares != nil
	default:
		c.wholeReads, c.readAt, c.refused, c.askNext = c.wholeReads+1, &at, 0, c.compares != nil
		silent.wholeReads.Add(1)
	}
	var also []func(context.Context, pgx.Tx) error
	if err == nil && w.toTheEnd {
		also = append(also, func(ctx context.Context, tx pgx.Tx) error { return storeGapRead(ctx, tx, c.ref, from, at) })
	}
	if err := s.storeSilent(r.ctx, []silentRow{c}, also...); err != nil {
		sc.err = errors.Join(sc.err, fmt.Errorf("store the whole read of %s: %w", c.ref.SHA, err))
	}
}

func statusOf(err error) int {
	if refused, ok := errors.AsType[*githubapp.StatusError](err); ok {
		return refused.Status
	}
	return 0
}

func (w *wholeRead) run(commit lanerepair.Object, statuses bool) error {
	var err error
	if w.read, w.token, err = w.step.Publisher.BeginRead(w.ctx, commit); err != nil {
		return err
	}
	if err := w.list(lanerepair.WorkflowRuns(), w.takeWorkflowRuns); err != nil || w.stops() {
		return err
	}
	if err := w.list(lanerepair.CheckSuites(), func(suites []lanerepair.ListedObject) error {
		return w.publishEach(contracts.GithubCheckSuite, suites)
	}); err != nil {
		return err
	}
	if err := w.list(lanerepair.CheckRuns("latest"), w.takeCheckRuns); err != nil {
		return err
	}
	if statuses {
		if err := w.list(lanerepair.Statuses(), w.publishStatuses); err != nil {
			return err
		}
	}
	return w.readEarlierAttempts()
}

func (w *wholeRead) begin() error {
	if w.requests == wholeReadMost {
		return errWholeReadCut
	}
	w.requests++
	return nil
}

func (w *wholeRead) list(of lanerepair.List, take func([]lanerepair.ListedObject) error) error {
	owner, name, err := w.read.Object.OwnerRepo()
	if err != nil {
		return err
	}
	err = w.step.Publisher.GitHub.ReadListPages(w.ctx, w.token, of.Path(owner, name, w.read.Object.HeadSHA), lanerepair.ObjectsPerPage, 0,
		githubapp.PollResponseLimit, w.begin, func(page []byte) (bool, error) {
			objects, err := of.Objects(page)
			if err != nil {
				return false, err
			}
			err = take(objects)
			return w.stops() && of.Kind == contracts.GithubWorkflowRun, err
		})
	if refused, ok := errors.AsType[*githubapp.StatusError](err); ok {
		if limited := githubapp.RateLimit(refused.Status, nil, []byte(refused.Body)); limited != nil {
			err = limited
		}
	}
	if err != nil {
		return fmt.Errorf("read the %s of the commit: %w", of, err)
	}
	return nil
}

func (w *wholeRead) takeWorkflowRuns(listed []lanerepair.ListedObject) error {
	for _, object := range listed {
		var run listedRunAttempt
		if err := json.Unmarshal(object.Body, &run); err != nil {
			return fmt.Errorf("decode workflow run %d: %w", object.ID, err)
		}
		w.runs, w.goesOn = append(w.runs, run), w.goesOn || run.Status != "completed"
	}
	return w.publishEach(contracts.GithubWorkflowRun, listed)
}

func (w *wholeRead) takeCheckRuns(listed []lanerepair.ListedObject) error {
	var suites []int64
	answers := map[int64][]lanerepair.Answer{}
	for _, object := range listed {
		var run struct {
			Status string `json:"status"`
			Suite  struct {
				ID int64 `json:"id"`
			} `json:"check_suite"`
		}
		if err := json.Unmarshal(object.Body, &run); err != nil {
			return fmt.Errorf("decode check run %d: %w", object.ID, err)
		}
		if answers[run.Suite.ID] == nil {
			suites = append(suites, run.Suite.ID)
		}
		w.goesOn = w.goesOn || run.Status != "completed"
		answers[run.Suite.ID] = append(answers[run.Suite.ID], lanerepair.Answer{Kind: contracts.GithubCheckRun, ID: object.ID, Status: http.StatusOK,
			Body: object.Body})
	}
	for _, suite := range suites {
		attempt := 1
		if at := slices.IndexFunc(w.runs, func(run listedRunAttempt) bool { return run.SuiteID == suite }); at >= 0 {
			attempt = w.runs[at].Attempt
		}
		if err := w.publish(lanerepair.Object{Kind: lanerepair.SuiteRuns, ID: suite, Attempt: attempt}, answers[suite]); err != nil {
			return err
		}
	}
	return nil
}

func (w *wholeRead) publishEach(kind string, listed []lanerepair.ListedObject) error {
	for _, object := range listed {
		if err := w.publish(lanerepair.Object{Kind: kind, ID: object.ID}, []lanerepair.Answer{{Kind: kind, ID: object.ID, Status: http.StatusOK,
			Body: object.Body}}); err != nil {
			return err
		}
	}
	return nil
}

func (w *wholeRead) publishStatuses(listed []lanerepair.ListedObject) error {
	for _, object := range listed {
		var status contracts.StatusListEntry
		if err := json.Unmarshal(object.Body, &status); err != nil {
			return fmt.Errorf("decode status %d: %w", object.ID, err)
		}
		if status.Context == nil {
			return fmt.Errorf("status %d names no context", object.ID)
		}
		if err := w.publish(lanerepair.Object{Kind: contracts.GithubStatusKind, Name: contracts.CheckNameKey(*status.Context)}, []lanerepair.Answer{{
			Kind: contracts.GithubStatusKind, Status: http.StatusOK, Body: contracts.StatusListAnswerBody([]contracts.StatusListEntry{status})}}); err != nil {
			return err
		}
	}
	return nil
}

func (w *wholeRead) publish(object lanerepair.Object, answers []lanerepair.Answer) error {
	read := w.read
	object.Repo, object.HeadSHA = read.Object.Repo, read.Object.HeadSHA
	read.Object, read.Answers = object, answers
	acks, err := w.step.Publisher.PublishRead(w.ctx, read, lanerepair.Fields{Reason: contracts.RepairOverdue, Need: wholeNeed})
	w.reads.counts.needBytes.Add(bytesOf(acks))
	return err
}

func (w *wholeRead) readEarlierAttempts() error {
	ids := make([]int64, len(w.runs))
	for i, run := range w.runs {
		ids[i] = run.ID
	}
	type attempt struct {
		run    int64
		number int
	}
	ended, err := collect(w.ctx, w.step.Pool, `select run_id, run_attempt from ci_workflow_runs
		where run_id = any($1) and (gone or not stub and status = 'completed')`, func(a *attempt) []any { return []any{&a.run, &a.number} }, ids)
	if err != nil {
		return fmt.Errorf("read the ended attempts of %d workflow runs: %w", len(ids), err)
	}
	for _, run := range w.runs {
		for number := 1; number < run.Attempt; number++ {
			if slices.Contains(ended, attempt{run.ID, number}) {
				continue
			}
			if err := w.begin(); err != nil {
				return err
			}
			object := w.read.Object
			object.Kind, object.ID, object.Attempt = contracts.GithubWorkflowRun, run.ID, number
			answers, err := readWorkflowRun(w.ctx, w.step.Publisher.GitHub, w.token, object)
			if err != nil {
				return err
			}
			if err := w.publish(object, answers); err != nil {
				return err
			}
		}
	}
	return nil
}

func (sc *accountScan) owe(reads []owed) {
	if len(reads) != 0 {
		sc.due = append(sc.due, reads...)
		slices.SortStableFunc(sc.due, byTurn)
	}
}
