package cireconcile

import (
	"context"
	"strconv"
	"time"

	"github.com/google/go-github/v93/github"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

const (
	// openingWait is how long an opened pull request waits for the first message of CI that its opening
	// started. In 123 openings of one day that message came at most 101 seconds after the opening. Before
	// it, a run that the opening is about to replace would read as the whole result.
	openingWait = 2 * time.Minute

	// openingLookEvery is how often an opening that waits for a read of GitHub is looked at again.
	openingLookEvery = time.Minute

	// openingPassLasts is how long after it was taken a pass of the repair may send: the repair's bound
	// counts on the 5 minutes that a pass sends at most.
	openingPassLasts = 5 * time.Minute

	// openingRequests is the fewest requests that a whole read of a commit sends: its check runs, its
	// suites, its statuses and its workflow runs.
	openingRequests = 4
)

const openingsQuery = `
	select h.repo, h.number, h.head_sha, h.event_at
	from pull_request_heads h
	where h.state = 'open' and h.ci_read_sha is distinct from h.head_sha and h.ci_read_whole_sha = h.head_sha
	order by h.event_at, h.repo, h.number`

const openingReadQuery = `
	update pull_request_heads
	set ci_read_sha = head_sha, ci_read_version = coalesce(nullif(ci_head_version, 0), 1), ci_read_whole_sha = null
	where lower(repo) = lower($1) and number = $2 and head_sha = $3 and ci_read_whole_sha = $3`

const reopenedQuery = `
	select coalesce(bool_or(reopen_event_at is not null), false)
	from pull_request_heads where lower(repo) = lower($1) and number = $2`

func isOpening(request contracts.CIReadRequest) bool { return request.Revision == 0 }

// placeOf is when a read request takes its place in the queue. An opening takes it openingWait after its
// event, so however many pull requests open at once, no request that is older than that waits behind them.
func placeOf(request contracts.CIReadRequest) time.Time {
	if isOpening(request) {
		return request.Created.Add(openingWait)
	}
	return request.Created
}

func (r *Reconciler) listOpenings(ctx context.Context, writer Writer) []contracts.CIReadRequest {
	if r.Pool == nil {
		return nil
	}
	type opening struct {
		repo   string
		number int
		sha    string
		at     *time.Time
	}
	rows, err := r.Pool.Query(ctx, openingsQuery)
	if err != nil {
		r.Logger.Warn("ci verify did not list the opened pull requests to read", "error", err)
		return nil
	}
	openings, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (o opening, err error) {
		return o, row.Scan(&o.repo, &o.number, &o.sha, &o.at)
	})
	if err != nil {
		r.Logger.Warn("ci verify did not list the opened pull requests to read", "error", err)
		return nil
	}
	now := r.clock()
	r.openingMu.Lock()
	looked := r.openingLooked
	r.openingLooked = make(map[contracts.CIHead]time.Time, len(looked))
	r.openingMu.Unlock()
	var due []contracts.CIReadRequest
	for _, o := range openings {
		owner, name, err := refs.SplitGitHubRepo(o.repo)
		if err != nil {
			continue
		}
		request := contracts.CIReadRequest{Head: contracts.CIHead{Owner: owner, Repo: name, Number: strconv.Itoa(o.number), SHA: o.sha}}
		if o.at != nil {
			request.Created = *o.at
		}
		if at, waits := looked[request.Head]; waits && now.Before(at.Add(openingLookEvery)) {
			r.lookedAt(request.Head, at)
			continue
		}
		if now.Before(request.Created.Add(openingWait)) && !r.toldSince(writer, request) {
			continue
		}
		due = append(due, request)
	}
	return due
}

func (r *Reconciler) lookedAt(head contracts.CIHead, at time.Time) {
	r.openingMu.Lock()
	defer r.openingMu.Unlock()
	remember(&r.openingLooked, head, at)
}

func (r *Reconciler) toldSince(writer Writer, request contracts.CIReadRequest) bool {
	head := request.Head
	record, err := writer.ReadHead(head.Owner, head.Repo, head.Number, head.SHA)
	if err != nil {
		r.Logger.Warn("ci verify did not read the record of an opened pull request", "repository", head.Owner+"/"+head.Repo, "pr", head.Number, "sha", head.SHA, "error", err)
		return false
	}
	return record.Found && !record.LastEvent().Before(request.Created)
}

type recordTells int

const (
	tellsPart recordTells = iota
	tellsSinceLane
	tellsAll
)

// tellFromRecord writes what Dispatch's own record holds of an opened pull request's commit to the
// listener's record, and reports whether that is all GitHub has so far (tellsAll), all since the start of the
// CI lane (tellsSinceLane), or less. Where it is less than all, it writes only to a record that the
// listener already holds: the listener settles that one by itself, and each run it lacks would be missing
// there.
func (r *Reconciler) tellFromRecord(ctx context.Context, writer Writer, request contracts.CIReadRequest, standing *headStanding) (tells recordTells, read requestedRead) {
	head := request.Head
	repo := head.Owner + "/" + head.Repo
	unread := func(err error) (recordTells, requestedRead) {
		return tellsPart, requestedRead{what: "Dispatch's own record of the commit was not read", err: err}
	}
	commit, err := cievents.ReadOpened(ctx, r.Pool, repo, head.SHA, request.Created)
	if err != nil {
		return unread(err)
	}
	var reopened bool
	if err := r.Pool.QueryRow(ctx, reopenedQuery, repo, head.Number).Scan(&reopened); err != nil {
		return unread(err)
	}
	held, err := writer.ReadHead(head.Owner, head.Repo, head.Number, head.SHA)
	if err != nil {
		return unread(err)
	}
	switch {
	case !commit.HoldsEverySoFar(request.Created):
	case commit.MayPredateLane(request.Created, reopened):
		tells = tellsSinceLane
	default:
		tells = tellsAll
	}
	if tells != tellsAll && (!held.Found || !commit.Known) {
		return tells, requestedRead{}
	}
	pull := pullHead{owner: head.Owner, repo: head.Repo, number: head.Number, sha: head.SHA}
	return tells, r.land(ctx, writer, pull, answerOf(commit), request.Created, standing, nil)
}

func answerOf(commit cievents.OpenedCommit) headAnswer {
	answer := headAnswer{listed: true, attempts: map[int64]int{}}
	at := func(t time.Time) *github.Timestamp {
		if t.IsZero() {
			return nil
		}
		return &github.Timestamp{Time: t}
	}
	rerun, runs := map[int64]bool{}, map[int64]int{}
	for _, run := range commit.Workflows {
		rerun[run.SuiteID] = run.Attempt > 1
		answer.workflowRuns = append(answer.workflowRuns, githubapp.HeadWorkflowRun{
			ID: run.ID, CheckSuiteID: run.SuiteID, Event: run.Event, Path: run.Path, RunAttempt: run.Attempt,
			RunStartedAt: restGitHubTime(at(run.StartedAt)), Status: run.Status, UpdatedAt: restGitHubTime(at(run.UpdatedAt)),
		})
	}
	for _, run := range commit.Runs {
		runs[run.CheckSuiteID]++
		if attempt, placed := commit.Placed[run.ID]; placed && rerun[run.CheckSuiteID] {
			answer.attempts[run.ID] = attempt
		}
		answer.runs = append(answer.runs, github.CheckRun{
			ID: new(run.ID), Name: new(run.Name), HeadSHA: new(commit.SHA), Status: new(string(run.Status)),
			Conclusion: new(string(run.Conclusion)), StartedAt: at(run.StartedAt), CompletedAt: at(run.CompletedAt), HTMLURL: new(run.URL),
			App: &github.App{ID: new(run.AppID)}, CheckSuite: &github.CheckSuite{ID: new(run.CheckSuiteID)},
		})
	}
	for _, suite := range commit.Suites {
		listed := github.CheckSuite{
			ID: new(suite.ID), HeadSHA: new(commit.SHA), Status: new(suite.Status), Conclusion: new(suite.Conclusion),
			App: &github.App{ID: new(suite.AppID)}, UpdatedAt: at(suite.UpdatedAt), PullRequests: []*github.PullRequest{},
		}
		if suite.LatestRuns > 0 || runs[suite.ID] == 0 {
			listed.LatestCheckRunsCount = new(int64(suite.LatestRuns))
		}
		if suite.ListsPullRequest {
			listed.PullRequests = append(listed.PullRequests, &github.PullRequest{})
		}
		answer.suites = append(answer.suites, listed)
	}
	for _, status := range commit.Statuses {
		answer.statuses = append(answer.statuses, github.RepoStatus{
			Context: new(status.Context), State: new(string(status.State)), CreatedAt: at(status.CreatedAt),
			TargetURL: new(status.TargetURL), Description: new(status.Description),
		})
	}
	return answer
}

// takeOpeningRead reports whether an opening may send a whole read to GitHub now, out of a pass of the
// CI repair (cievents.TakeOpeningPass). Where it may not, the opening waits in its row.
func (r *Reconciler) takeOpeningRead(ctx context.Context) (bool, error) {
	r.openingMu.Lock()
	defer r.openingMu.Unlock()
	now := r.clock()
	if r.openingRoom < openingRequests || now.After(r.openingPassAt.Add(openingPassLasts)) {
		taken, err := cievents.TakeOpeningPass(ctx, r.Pool)
		if err != nil || !taken {
			return false, err
		}
		r.openingRoom, r.openingPassAt = cievents.CIRepairReadsPerPass, now
	}
	r.openingRoom -= openingRequests
	return true, nil
}

func (r *Reconciler) countOpeningRead(requests int) {
	r.openingMu.Lock()
	defer r.openingMu.Unlock()
	r.openingRoom -= requests - openingRequests
}

func (r *Reconciler) endRead(ctx context.Context, writer Writer, request contracts.CIReadRequest) error {
	if !isOpening(request) {
		return writer.DoneReading(ctx, request)
	}
	number, err := strconv.Atoi(request.Head.Number)
	if err != nil {
		return err
	}
	_, err = r.Pool.Exec(ctx, openingReadQuery, request.Head.Owner+"/"+request.Head.Repo, number, request.Head.SHA)
	return err
}
