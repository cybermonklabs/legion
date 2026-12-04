package replay

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"slices"
	"strings"
	"sync/atomic"
	"time"
)

// The recorder's GitHub reads, after the ScaleWindowSim collector
// (dispatch://INFRA-7584/artifact/windowsim-collector-logic-txt): the population by two walks of
// the repository's pull requests and a search of each day of the window; each pull request's
// timeline, reviews and writers, each connection paged by itself; the heads and push times from
// the repository activity, a fork's from its timeline, each commit's push bounded by its first
// pull_request check suite (reading a commit alone by oid where the pull request's commits no
// longer list it); where the activity misses a move of the default branch, its
// first-parent history and the merged pull requests whose merge commits it holds, and where it
// misses a move of a pull request's branch, the first pull_request check suite of the commit it
// moved to; the required checks' runs at each head; the required checks from the default branch's
// rules.

// pullFields are the fields of a pull request the population walks and the search read.
const pullFields = `number url title createdAt updatedAt closedAt mergedAt headRefName headRefOid baseRefName isDraft ` +
	`isCrossRepository headRepository{nameWithOwner} mergeCommit{oid}`

// pullsQuery is a page of the repository's pull requests, the most recently updated first:
// $states null reads every state, [OPEN] the open ones.
const pullsQuery = `query RecorderPulls($owner:String!,$name:String!,$after:String,$states:[PullRequestState!]){` +
	rateLimitSelection + `repository(owner:$owner,name:$name){nameWithOwner defaultBranchRef{name target{oid}} ` +
	`pullRequests(first:100,after:$after,states:$states,orderBy:{field:UPDATED_AT,direction:DESC}){` +
	`pageInfo{hasNextPage endCursor} nodes{` + pullFields + `}}}}`

// searchQuery is a page of a search of pull requests. Its search is $q, not $query, which
// `gh api graphql -f` takes for the query itself.
const searchQuery = `query RecorderSearch($q:String!,$after:String){` + rateLimitSelection +
	`search(type:ISSUE,first:100,after:$after,query:$q){issueCount pageInfo{hasNextPage endCursor} ` +
	`nodes{...on PullRequest{` + pullFields + `}}}}`

// searchCap is the most results GitHub's search reads of one query.
const searchCap = 1000

// timelineItemTypes are the timeline items the recorder reads. HeadRefRenamedEvent is no item
// type GitHub answers, so a branch rename is not read.
const timelineItemTypes = `ADDED_TO_MERGE_QUEUE_EVENT,REMOVED_FROM_MERGE_QUEUE_EVENT,HEAD_REF_FORCE_PUSHED_EVENT,` +
	`PULL_REQUEST_COMMIT,BASE_REF_CHANGED_EVENT,READY_FOR_REVIEW_EVENT,CONVERT_TO_DRAFT_EVENT,CLOSED_EVENT,REOPENED_EVENT,` +
	`MERGED_EVENT,REVIEW_DISMISSED_EVENT,RENAMED_TITLE_EVENT,ADDED_TO_STACK_EVENT,REMOVED_FROM_STACK_EVENT`

// timelineNodes is the selection of each timeline item.
const timelineNodes = `__typename ` +
	`...on AddedToMergeQueueEvent{createdAt} ` +
	`...on RemovedFromMergeQueueEvent{createdAt reason} ` +
	`...on HeadRefForcePushedEvent{createdAt afterCommit{oid}} ` +
	`...on PullRequestCommit{commit{oid committedDate}} ` +
	`...on BaseRefChangedEvent{createdAt previousRefName currentRefName} ` +
	`...on ReadyForReviewEvent{createdAt} ` +
	`...on ConvertToDraftEvent{createdAt} ` +
	`...on ClosedEvent{createdAt} ` +
	`...on ReopenedEvent{createdAt} ` +
	`...on MergedEvent{createdAt commit{oid}} ` +
	`...on ReviewDismissedEvent{createdAt previousReviewState review{databaseId}} ` +
	`...on RenamedTitleEvent{createdAt previousTitle currentTitle} ` +
	`...on AddedToStackEvent{createdAt stackNumber} ` +
	`...on RemovedFromStackEvent{createdAt stackNumber}`

// connection is one of a pull request's connections the recorder pages: its field (with its
// alias), the arguments it re-sends on each page, its selection, and the operation that reads a
// page of it alone. writersOnly is refused on reviews, so the writers are a connection of their
// own.
type connection struct {
	operation, field, key, args, selection string
}

var (
	writersConnection = connection{operation: "RecorderWriters", field: "writers:latestOpinionatedReviews", key: "writers",
		args: ",writersOnly:true", selection: `pageInfo{hasNextPage endCursor} nodes{author{login}}`}
	reviewsConnection = connection{operation: "RecorderReviews", field: "reviews", key: "reviews",
		selection: `totalCount pageInfo{hasNextPage endCursor} nodes{databaseId author{login} state submittedAt commit{oid}}`}
	// timelineConnection selects no totalCount: GitHub counts items the itemTypes filter leaves
	// out (21 for the 16 items of cybermonklabs/legion#6263 on 2026-12-03).
	timelineConnection = connection{operation: "RecorderTimeline", field: "timelineItems", key: "timelineItems",
		args: ",itemTypes:[" + timelineItemTypes + "]", selection: `pageInfo{hasNextPage endCursor} nodes{` + timelineNodes + `}`}
)

// first is c's first page as the pull request's own query selects it.
func (c connection) first() string {
	return c.field + `(first:100` + c.args + `){` + c.selection + `} `
}

// page is the query of c's page after $after.
func (c connection) page() string {
	return `query ` + c.operation + `($owner:String!,$name:String!,$number:Int!,$after:String!){` + rateLimitSelection +
		`repository(owner:$owner,name:$name){pullRequest(number:$number){` + c.field + `(first:100,after:$after` + c.args +
		`){` + c.selection + `}}}}`
}

// pullQuery is one pull request with the first page of each of its connections.
var pullQuery = `query RecorderPull($owner:String!,$name:String!,$number:Int!){` + rateLimitSelection +
	`repository(owner:$owner,name:$name){pullRequest(number:$number){` + pullFields + ` body stack{number baseRefName} ` +
	writersConnection.first() + reviewsConnection.first() + timelineConnection.first() + `}}}`

// commitsQuery is a page of a pull request's commits, each with its first ten check suites and the
// event of each one's workflow run. The recorder reads it of a fork's pull request, and of one
// whose branch's repository activity breaks (readPushBounds).
const commitsQuery = `query RecorderCommits($owner:String!,$name:String!,$number:Int!,$after:String){` + rateLimitSelection +
	`repository(owner:$owner,name:$name){pullRequest(number:$number){commits(first:100,after:$after){pageInfo{hasNextPage endCursor} ` +
	`nodes{commit{oid committedDate checkSuites(first:10){pageInfo{hasNextPage} nodes{createdAt workflowRun{event}}}}}}}}}`

// commitSuitesQuery is one commit by oid, with its commit date and its first ten check suites and
// the event of each one's workflow run. readCommitPushBound reads it where a pull request's commits
// list does not hold a commit (for instance, after a later force push replaced it).
const commitSuitesQuery = `query RecorderCommitSuites($owner:String!,$name:String!,$oid:GitObjectID!){` + rateLimitSelection +
	`repository(owner:$owner,name:$name){object(oid:$oid){...on Commit{committedDate ` +
	`checkSuites(first:10){pageInfo{hasNextPage} nodes{createdAt workflowRun{event}}}}}}}`

// historyQuery is a page of the history of the commit $oid, newest first, each commit with its
// commit date and its parents, two at most. readMain follows its first parents across a break of
// the default branch's repository activity (fillMain).
const historyQuery = `query RecorderHistory($owner:String!,$name:String!,$oid:GitObjectID!,$after:String){` + rateLimitSelection +
	`repository(owner:$owner,name:$name){object(oid:$oid){...on Commit{history(first:100,after:$after){pageInfo{hasNextPage endCursor} ` +
	`nodes{oid committedDate parents(first:2){nodes{oid}}}}}}}}`

// historyPages is the most pages of a commit's history fillMain reads: 1,000 commits.
const historyPages = 10

// ghPull is a pull request as GitHub answers it.
type ghPull struct {
	Number            int        `json:"number"`
	URL               string     `json:"url"`
	Title             string     `json:"title"`
	Body              string     `json:"body"`
	CreatedAt         time.Time  `json:"createdAt"`
	UpdatedAt         time.Time  `json:"updatedAt"`
	ClosedAt          *time.Time `json:"closedAt"`
	MergedAt          *time.Time `json:"mergedAt"`
	HeadRefName       string     `json:"headRefName"`
	HeadRefOid        string     `json:"headRefOid"`
	BaseRefName       string     `json:"baseRefName"`
	IsDraft           bool       `json:"isDraft"`
	IsCrossRepository bool       `json:"isCrossRepository"`
	HeadRepository    *struct {
		NameWithOwner string `json:"nameWithOwner"`
	} `json:"headRepository"`
	MergeCommit *ghObject `json:"mergeCommit"`
}

// ghObject is a git object GitHub names by its oid.
type ghObject struct {
	Oid string `json:"oid"`
}

// ghStack is a pull request's native stack as GitHub answers it now.
type ghStack struct {
	Number      int    `json:"number"`
	BaseRefName string `json:"baseRefName"`
}

// pageInfo is a connection's paging.
type pageInfo struct {
	HasNextPage bool   `json:"hasNextPage"`
	EndCursor   string `json:"endCursor"`
}

// ghConnection is one page of a connection.
type ghConnection[T any] struct {
	TotalCount *int     `json:"totalCount"`
	PageInfo   pageInfo `json:"pageInfo"`
	Nodes      []T      `json:"nodes"`
}

// ghAuthor is a review's author; GitHub answers null for a deleted account.
type ghAuthor struct {
	Login string `json:"login"`
}

// login is the author's login, "ghost" (GitHub's name for a deleted account) for none.
func login(a *ghAuthor) string {
	if a == nil || a.Login == "" {
		return "ghost"
	}
	return a.Login
}

type ghWriter struct {
	Author *ghAuthor `json:"author"`
}

type ghReview struct {
	DatabaseID  int64      `json:"databaseId"`
	Author      *ghAuthor  `json:"author"`
	State       string     `json:"state"`
	SubmittedAt *time.Time `json:"submittedAt"`
	Commit      *ghObject  `json:"commit"`
}

// ghItem is a timeline item: the fields of every type the recorder reads, each type filling its
// own.
type ghItem struct {
	Typename            string     `json:"__typename"`
	CreatedAt           *time.Time `json:"createdAt"`
	Reason              string     `json:"reason"`
	AfterCommit         *ghObject  `json:"afterCommit"`
	PreviousRefName     string     `json:"previousRefName"`
	CurrentRefName      string     `json:"currentRefName"`
	PreviousTitle       string     `json:"previousTitle"`
	CurrentTitle        string     `json:"currentTitle"`
	PreviousReviewState string     `json:"previousReviewState"`
	StackNumber         int        `json:"stackNumber"`
	Commit              *struct {
		Oid           string     `json:"oid"`
		CommittedDate *time.Time `json:"committedDate"`
	} `json:"commit"`
	Review *struct {
		DatabaseID int64 `json:"databaseId"`
	} `json:"review"`
}

// ghCommitSuites is a commit's date and first ten check suites as commitsQuery and
// commitSuitesQuery answer them.
type ghCommitSuites struct {
	Oid           string    `json:"oid"`
	CommittedDate time.Time `json:"committedDate"`
	CheckSuites   *struct {
		PageInfo pageInfo `json:"pageInfo"`
		Nodes    []struct {
			CreatedAt time.Time `json:"createdAt"`
			// WorkflowRun is null for a suite no GitHub Actions workflow made.
			WorkflowRun *struct {
				Event string `json:"event"`
			} `json:"workflowRun"`
		} `json:"nodes"`
	} `json:"checkSuites"`
}

// ghPullCommit is a commit of a pull request as commitsQuery answers it.
type ghPullCommit struct {
	Commit ghCommitSuites `json:"commit"`
}

// ghHistoryCommit is a commit of a history as historyQuery answers it.
type ghHistoryCommit struct {
	Oid           string    `json:"oid"`
	CommittedDate time.Time `json:"committedDate"`
	Parents       struct {
		Nodes []ghObject `json:"nodes"`
	} `json:"parents"`
}

// pushBound is the span a commit became a pull request's head in: not before its commit date, and
// not after the creation of its first check suite of a pull_request or pull_request_target workflow
// run, which GitHub creates when the pull request's head moves to the commit.
type pushBound struct {
	committed, suite time.Time
}

// pullRead is one pull request of the population as the recorder reads it.
type pullRead struct {
	ghPull
	// detail is whether the pull request's own query was read; else ghPull is a walk's answer.
	detail bool
	// stack is its native stack as GitHub answers it at ReadAt.
	stack *ghStack
	// The pages of its connections, each read only where its flag says so.
	writers                                map[string]bool
	reviews                                []ghReview
	timeline                               []ghItem
	writersRead, reviewsRead, timelineRead bool
	// pushBounds is, of a fork's pull request and of one whose branch's repository activity breaks,
	// the push bound of each of its commits a first pull_request check suite bounds, by oid
	// (readPushBounds); nil where its commits are unread or not read.
	pushBounds map[string]pushBound
	pull       Pull
	// resolved is Dispatch's resolve of the pull request, as of the read, and candidates the
	// issue keys whose event logs may attribute it (recorder_dispatch.go).
	resolved   resolution
	candidates []string
}

// span is the part of the window the pull request is open in or after: from its opening, or
// From, to To.
func (p *pullRead) span(r *recorder) (time.Time, time.Time) {
	return latest(p.CreatedAt, r.rec.From), r.rec.To
}

// unreadPull records each kind of fact of p as unread over p's span, err saying why.
func (r *recorder) unreadPull(p *pullRead, err error, kinds ...string) {
	from, to := p.span(r)
	facts := make([]string, 0, len(kinds))
	for _, kind := range kinds {
		fact := pullFact(kind, p.Number)
		facts = append(facts, fact)
		r.addUnread(Unread{Fact: fact, Pull: p.Number, Kind: kind, From: from, To: to})
	}
	r.note("%s: unread: %v", strings.Join(facts, ", "), err)
}

// pullFact names a pull request's fact of one kind, as an Unread names it.
func pullFact(kind string, n int) string {
	switch kind {
	case UnreadReviews:
		return fmt.Sprintf("the reviews of #%d", n)
	case UnreadQueue:
		return fmt.Sprintf("the merge queue stays of #%d", n)
	case UnreadStack:
		return fmt.Sprintf("the stack of #%d", n)
	default:
		return fmt.Sprintf("the timeline of #%d", n)
	}
}

// inWindow is whether GitHub's answer p is a pull request open at some time in [From, To) by its
// creation and its last close.
func (r *recorder) inWindow(p ghPull) bool {
	return p.Number > 0 && p.CreatedAt.Before(r.rec.To) && (p.ClosedAt == nil || !p.ClosedAt.Before(r.rec.From))
}

// nullable is cursor as a GraphQL variable: null for the first page.
func nullable(cursor string) any {
	if cursor == "" {
		return nil
	}
	return cursor
}

// advance is the cursor of the page after one read after the cursor after: "" where the page was
// the last, and a refusal where GitHub's cursor did not advance.
func advance(info pageInfo, after, what string) (string, error) {
	switch {
	case !info.HasNextPage:
		return "", nil
	case info.EndCursor == "" || info.EndCursor == after:
		return "", refuse("GitHub's cursor of %s did not advance past %q", what, after)
	}
	return info.EndCursor, nil
}

// readPopulation reads the pull requests open at some time in the window: a walk of every pull
// request, most recently updated first, back past From; a walk of the open ones, since a dormant
// open pull request was updated before From; and a search of each day of the window, which
// cross-checks the walks. The union is the population; the record's notes name each pull request
// one finds and the other misses.
func (r *recorder) readPopulation(ctx context.Context) error {
	walked := map[int]ghPull{}
	if err := r.walkPulls(ctx, nil, walked); err != nil {
		return err
	}
	if err := r.walkPulls(ctx, []string{"OPEN"}, walked); err != nil {
		return err
	}
	if err := r.crossCheck(ctx, walked); err != nil {
		return err
	}
	for _, n := range slices.Sorted(maps.Keys(walked)) {
		r.pulls = append(r.pulls, &pullRead{ghPull: walked[n]})
	}
	return nil
}

// walkPulls walks the repository's pull requests of states (nil: every state), most recently
// updated first, into found: every state's walk stops at the first page that ends before From.
func (r *recorder) walkPulls(ctx context.Context, states []string, found map[int]ghPull) error {
	what := "the pull requests of " + r.owner + "/" + r.name
	after := ""
	for {
		var answer struct {
			Repository *struct {
				NameWithOwner    string `json:"nameWithOwner"`
				DefaultBranchRef *struct {
					Name   string   `json:"name"`
					Target ghObject `json:"target"`
				} `json:"defaultBranchRef"`
				PullRequests ghConnection[ghPull] `json:"pullRequests"`
			} `json:"repository"`
		}
		variables := map[string]any{"owner": r.owner, "name": r.name, "after": nullable(after), "states": states}
		if err := r.graphQL(ctx, pullsQuery, variables, &answer); err != nil {
			return err
		}
		repo := answer.Repository
		switch {
		case repo == nil:
			return refuse("GitHub holds no repository %s/%s", r.owner, r.name)
		case repo.DefaultBranchRef == nil:
			return refuse("GitHub names no default branch of %s", repo.NameWithOwner)
		}
		r.rec.Repo, r.rec.DefaultBranch, r.defaultHead = repo.NameWithOwner, repo.DefaultBranchRef.Name, repo.DefaultBranchRef.Target.Oid
		nodes := repo.PullRequests.Nodes
		for _, p := range nodes {
			if r.inWindow(p) {
				found[p.Number] = p
			}
		}
		if states == nil && len(nodes) > 0 && nodes[len(nodes)-1].UpdatedAt.Before(r.rec.From) {
			return nil
		}
		if repo.PullRequests.PageInfo.HasNextPage && len(nodes) == 0 {
			return refuse("GitHub answered an empty page of %s before its end", what)
		}
		next, err := advance(repo.PullRequests.PageInfo, after, what)
		if err != nil || next == "" {
			return err
		}
		after = next
	}
}

// crossCheck searches each day of the window for the pull requests created and closed on it,
// notes each one the walks found and the search did not (of the days searched) and each one the
// search found and the walks did not, and adds the latter to walked. A day whose search over its
// cap is refused; one whose read fails is noted and not cross-checked.
func (r *recorder) crossCheck(ctx context.Context, walked map[int]ghPull) error {
	const day = 24 * time.Hour
	first := r.rec.From.Truncate(day)
	searched := map[int]ghPull{}
	unchecked := map[time.Time]bool{}
	for d := first; d.Before(r.rec.To); d = d.Add(day) {
		for _, qualifier := range []string{"created", "closed"} {
			query := fmt.Sprintf("repo:%s is:pr %s:%s", r.rec.Repo, qualifier, d.Format(time.DateOnly))
			if err := r.search(ctx, query, searched); err != nil {
				if fatal(ctx, err) {
					return err
				}
				r.note("the search %q is unread (%v): the pull requests created or closed on %s are not cross-checked", query, err, d.Format(time.DateOnly))
				unchecked[d] = true
			}
		}
	}
	checked := func(at *time.Time) bool {
		if at == nil {
			return false
		}
		d := at.UTC().Truncate(day)
		return !d.Before(first) && d.Before(r.rec.To) && !unchecked[d]
	}
	for _, n := range slices.Sorted(maps.Keys(walked)) {
		p := walked[n]
		if _, found := searched[n]; !found && (checked(&p.CreatedAt) || checked(p.ClosedAt)) {
			r.note("#%d: the population walks found it, and GitHub's search of the day it was created or closed did not", n)
		}
	}
	for _, n := range slices.Sorted(maps.Keys(searched)) {
		if _, found := walked[n]; !found {
			r.note("#%d: GitHub's search found it, and neither population walk did; the record holds it", n)
			walked[n] = searched[n]
		}
	}
	return nil
}

// search reads every page of a search into found, refusing a search over its cap.
func (r *recorder) search(ctx context.Context, query string, found map[int]ghPull) error {
	after := ""
	for {
		var answer struct {
			Search struct {
				IssueCount int      `json:"issueCount"`
				PageInfo   pageInfo `json:"pageInfo"`
				Nodes      []ghPull `json:"nodes"`
			} `json:"search"`
		}
		if err := r.graphQL(ctx, searchQuery, map[string]any{"q": query, "after": nullable(after)}, &answer); err != nil {
			return err
		}
		s := answer.Search
		if s.IssueCount > searchCap {
			return refuse("GitHub's search %q answers %d results, over the %d one search reads", query, s.IssueCount, searchCap)
		}
		for _, p := range s.Nodes {
			if r.inWindow(p) {
				found[p.Number] = p
			}
		}
		next, err := advance(s.PageInfo, after, "the search "+query)
		if err != nil || next == "" {
			return err
		}
		after = next
	}
}

// readPulls reads each pull request's own query and its connections, and folds them into its
// history but its heads, checks and attribution.
func (r *recorder) readPulls(ctx context.Context) error {
	total := len(r.pulls)
	started := time.Now()
	var done atomic.Int64
	err := r.runParallel(ctx, max(r.opt.Concurrency, 1), total, func(ctx context.Context, sub *recorder, i int) error {
		p := r.pulls[i]
		if err := sub.readPull(ctx, p); err != nil {
			return err
		}
		sub.buildPull(p)
		if n := done.Add(1); n%50 == 0 && int(n) < total {
			r.logInfo("recording pull requests", "done", n, "total", total, "seconds", roundSeconds(time.Since(started)))
		}
		return nil
	})
	if err != nil {
		return err
	}
	r.note("each review's WriteAccess is whether its author is among the writers GitHub's latestOpinionatedReviews(writersOnly: true) answered at ReadAt, not at the review's time; an author whose every review is a comment is never among them")
	r.note("each pull request's Bodies hold its body as GitHub answered it at ReadAt, from its opening")
	return nil
}

// readPull reads p's own query and pages each of its connections, and of a fork's pull request
// whose timeline is read the push bounds of its commits (readPushBounds). A read that fails makes
// its facts unread: the whole pull request's where its own query fails, else the reviews where the
// writers or the reviews fail, and the timeline, the queue, the stack and the reviews (their
// dismissals) where the timeline fails.
func (r *recorder) readPull(ctx context.Context, p *pullRead) error {
	n := p.Number
	var answer struct {
		Repository struct {
			PullRequest *struct {
				ghPull
				Stack    *ghStack               `json:"stack"`
				Writers  ghConnection[ghWriter] `json:"writers"`
				Reviews  ghConnection[ghReview] `json:"reviews"`
				Timeline ghConnection[ghItem]   `json:"timelineItems"`
			} `json:"pullRequest"`
		} `json:"repository"`
	}
	err := r.graphQL(ctx, pullQuery, map[string]any{"owner": r.owner, "name": r.name, "number": n}, &answer)
	if err == nil && answer.Repository.PullRequest == nil {
		err = fmt.Errorf("GitHub answers no pull request #%d", n)
	}
	if err != nil {
		if fatal(ctx, err) {
			return err
		}
		r.unreadPull(p, err, UnreadState, UnreadReviews, UnreadQueue, UnreadStack)
		return nil
	}
	got := answer.Repository.PullRequest
	p.ghPull, p.detail, p.stack = got.ghPull, true, got.Stack

	writers, err := readRest(ctx, r, writersConnection, n, got.Writers)
	if err != nil && fatal(ctx, err) {
		return err
	}
	if p.writersRead = err == nil; p.writersRead {
		p.writers = map[string]bool{}
		for _, w := range writers {
			p.writers[login(w.Author)] = true
		}
	} else {
		r.unreadPull(p, fmt.Errorf("its writers: %w", err), UnreadReviews)
	}

	reviews, err := readRest(ctx, r, reviewsConnection, n, got.Reviews)
	if err != nil && fatal(ctx, err) {
		return err
	}
	if p.reviewsRead = err == nil; p.reviewsRead {
		p.reviews = reviews
	} else {
		r.unreadPull(p, err, UnreadReviews)
	}

	timeline, err := readRest(ctx, r, timelineConnection, n, got.Timeline)
	if err != nil && fatal(ctx, err) {
		return err
	}
	if p.timelineRead = err == nil; p.timelineRead {
		p.timeline = timeline
	} else {
		r.unreadPull(p, err, UnreadState, UnreadQueue, UnreadStack, UnreadReviews)
	}
	if !p.IsCrossRepository || !p.timelineRead {
		return nil
	}
	listed, unbounded, err := r.readPushBounds(ctx, p)
	switch {
	case err != nil && fatal(ctx, err):
		return err
	case err != nil:
		r.note("#%d: the check suites of its commits are unread (%v), so each head its timeline gives by a commit is held from the commit's date, its push time unread to the next head",
			n, err)
		return nil
	}
	for _, it := range p.timeline {
		if it.Typename != "PullRequestCommit" || it.Commit == nil || it.Commit.CommittedDate == nil {
			continue
		}
		oid := it.Commit.Oid
		if !headSHA(oid) || listed[oid] {
			continue
		}
		listed[oid] = true
		b, ok, tooMany, err := r.readCommitPushBound(ctx, oid)
		switch {
		case err != nil && fatal(ctx, err):
			return err
		case err != nil:
			r.note("#%d: %s: %v, so it is held as a head from its commit date, its push time unread to the next head",
				n, short(oid), err)
		case tooMany:
			unbounded = append(unbounded, oid)
		case ok:
			p.pushBounds[oid] = b
		}
	}
	if len(unbounded) > 0 {
		r.note("#%d: %s: each holds more check suites than the ten read, so its first pull_request check suite is not known: it is held as a head from its commit date, its push time unread to the next head",
			n, shortList(unbounded))
	}
	return nil
}

// shortList is the first seven digits of each of shas, joined by commas.
func shortList(shas []string) string {
	out := make([]string, len(shas))
	for k, sha := range shas {
		out[k] = short(sha)
	}
	return strings.Join(out, ", ")
}

// commitPushBound is c's push bound from its check suites: the earliest suite of a pull_request
// or pull_request_target workflow run among the ten read. tooMany is true where the commit's
// suites run past the ten read (no bound).
func commitPushBound(c ghCommitSuites) (bound pushBound, ok, tooMany bool) {
	if c.CheckSuites == nil {
		return pushBound{}, false, false
	}
	if c.CheckSuites.PageInfo.HasNextPage {
		return pushBound{}, false, true
	}
	var first time.Time
	for _, s := range c.CheckSuites.Nodes {
		if s.WorkflowRun == nil || s.WorkflowRun.Event != "pull_request" && s.WorkflowRun.Event != "pull_request_target" {
			continue
		}
		if first.IsZero() || s.CreatedAt.Before(first) {
			first = s.CreatedAt
		}
	}
	if first.IsZero() {
		return pushBound{}, false, false
	}
	return pushBound{committed: c.CommittedDate, suite: first}, true, false
}

// readCommitPushBound reads oid alone (commitSuitesQuery) and answers its push bound by the same
// rule as readPushBounds: the earliest check suite of a pull_request or pull_request_target
// workflow run among the ten read. tooMany is true where the commit holds more suites than the ten
// read. It answers an error where the read fails or GitHub holds no commit at oid.
func (r *recorder) readCommitPushBound(ctx context.Context, oid string) (bound pushBound, ok, tooMany bool, err error) {
	var answer struct {
		Repository struct {
			Object *ghCommitSuites `json:"object"`
		} `json:"repository"`
	}
	variables := map[string]any{"owner": r.owner, "name": r.name, "oid": oid}
	if err := r.graphQL(ctx, commitSuitesQuery, variables, &answer); err != nil {
		return pushBound{}, false, false, fmt.Errorf("its check suites read by oid are unread (%w)", err)
	}
	if answer.Repository.Object == nil || answer.Repository.Object.CheckSuites == nil {
		return pushBound{}, false, false, fmt.Errorf("GitHub holds no commit %s", short(oid))
	}
	bound, ok, tooMany = commitPushBound(*answer.Repository.Object)
	return bound, ok, tooMany, nil
}

// readPushBounds pages the commits of p, a fork's pull request whose timeline gives its heads or
// one whose branch's repository activity breaks, and keeps the push bound of each one that has a
// check suite of a pull_request or pull_request_target workflow run among the ten read: from its
// commit date to the earliest such suite's creation. It answers the oids of the commits GitHub
// listed for p, and those whose suites run past the ten read (which get no bound). Where a page's
// read fails p gets no bound at all, and it answers the read's error; the caller notes what
// follows.
func (r *recorder) readPushBounds(ctx context.Context, p *pullRead) (listed map[string]bool, unbounded []string, err error) {
	n := p.Number
	what := fmt.Sprintf("the commits of #%d", n)
	bounds := map[string]pushBound{}
	listed = map[string]bool{}
	for after := ""; ; {
		var answer struct {
			Repository struct {
				PullRequest *struct {
					Commits ghConnection[ghPullCommit] `json:"commits"`
				} `json:"pullRequest"`
			} `json:"repository"`
		}
		variables := map[string]any{"owner": r.owner, "name": r.name, "number": n, "after": nullable(after)}
		err := r.graphQL(ctx, commitsQuery, variables, &answer)
		if err == nil && answer.Repository.PullRequest == nil {
			err = fmt.Errorf("GitHub answers no pull request #%d", n)
		}
		next := ""
		if err == nil {
			commits := answer.Repository.PullRequest.Commits
			for _, node := range commits.Nodes {
				c := node.Commit
				listed[c.Oid] = true
				b, ok, tooMany := commitPushBound(c)
				switch {
				case tooMany:
					unbounded = append(unbounded, c.Oid)
				case ok:
					bounds[c.Oid] = b
				}
			}
			next, err = advance(commits.PageInfo, after, what)
		}
		if err != nil {
			return nil, nil, err
		}
		if next == "" {
			break
		}
		after = next
	}
	p.pushBounds = bounds
	return listed, unbounded, nil
}

// readRest is the nodes of pull request n's connection c: those of its first page, then each
// page after it, refusing a cursor that does not advance. Where GitHub counts the connection, its
// pages must hold that count.
func readRest[T any](ctx context.Context, r *recorder, c connection, n int, first ghConnection[T]) ([]T, error) {
	what := fmt.Sprintf("the %s of #%d", c.key, n)
	nodes := first.Nodes
	info, after := first.PageInfo, ""
	for {
		next, err := advance(info, after, what)
		if err != nil {
			return nil, err
		}
		if next == "" {
			break
		}
		var answer struct {
			Repository struct {
				PullRequest map[string]json.RawMessage `json:"pullRequest"`
			} `json:"repository"`
		}
		variables := map[string]any{"owner": r.owner, "name": r.name, "number": n, "after": next}
		if err := r.graphQL(ctx, c.page(), variables, &answer); err != nil {
			return nil, err
		}
		raw, ok := answer.Repository.PullRequest[c.key]
		if !ok {
			return nil, fmt.Errorf("GitHub's page of %s after %q holds no %s", what, next, c.key)
		}
		var page ghConnection[T]
		if err := json.Unmarshal(raw, &page); err != nil {
			return nil, fmt.Errorf("decode GitHub's page of %s: %w", what, err)
		}
		nodes = append(nodes, page.Nodes...)
		info, after = page.PageInfo, next
	}
	if first.TotalCount != nil && len(nodes) != *first.TotalCount {
		return nil, fmt.Errorf("GitHub counts %d %s of #%d and its pages hold %d", *first.TotalCount, c.key, n, len(nodes))
	}
	return nodes, nil
}

// buildPull folds what was read of p into its history: its states, bases, drafts, titles and
// body, reviews, queue stays and stacks, and its merge commit. Its heads, checks and attribution
// come later.
func (r *recorder) buildPull(p *pullRead) {
	pull := Pull{Number: p.Number, HeadRef: p.HeadRefName, URL: p.URL, Opened: p.CreatedAt}
	if p.HeadRepository != nil {
		pull.HeadRepo = p.HeadRepository.NameWithOwner
	}
	var items []ghItem
	for _, it := range p.timeline {
		if it.CreatedAt != nil {
			items = append(items, it)
		}
	}
	slices.SortStableFunc(items, func(a, b ghItem) int { return a.CreatedAt.Compare(*b.CreatedAt) })

	pull.States = r.foldStates(p, items)
	pull.Bases = []BaseAt{{At: p.CreatedAt, Ref: p.BaseRefName}}
	pull.Drafts = []DraftAt{{At: p.CreatedAt, Draft: p.IsDraft}}
	pull.Titles = []TextAt{{At: p.CreatedAt, Text: p.Title}}
	if p.detail {
		pull.Bodies = []TextAt{{At: p.CreatedAt, Text: p.Body}}
	}
	if p.timelineRead {
		pull.Bases, pull.Drafts, pull.Titles = foldBases(p, items), foldDrafts(p, items), foldTitles(p, items)
		pull.Queue = r.foldQueue(p, items)
		pull.Stacks = r.foldStacks(p, items)
	}
	if p.reviewsRead && p.writersRead && p.timelineRead {
		pull.Reviews = r.reviewsOf(p, items)
	}
	if p.MergeCommit != nil {
		pull.MergeCommit = p.MergeCommit.Oid
	}
	for _, it := range items {
		if it.Typename == "MergedEvent" && it.Commit != nil && pull.MergeCommit == "" {
			pull.MergeCommit = it.Commit.Oid
		}
	}
	p.pull = pull
	// Nothing reads the pages of its reviews and writers after this fold.
	p.reviews, p.writers = nil, nil
}

// foldStates is p's states from its timeline: open at its creation, then each close, reopen and
// merge, a close at its merge's time being the merge's. Where the timeline ends open and GitHub
// answers it closed now (not merged) with a closedAt after its last state change, it closes at
// closedAt (GitHub records no ClosedEvent when it closes a pull request whose base branch is
// deleted) and notes the rule. Where the timeline is unread they are its state now, at its last
// close. Any other fold that ends in another state than GitHub's now is noted, and its state
// unread.
func (r *recorder) foldStates(p *pullRead, items []ghItem) []StateAt {
	now := "open"
	switch {
	case p.MergedAt != nil:
		now = "merged"
	case p.ClosedAt != nil:
		now = "closed"
	}
	states := []StateAt{{At: p.CreatedAt, State: "open"}}
	if !p.timelineRead {
		switch now {
		case "merged":
			states = append(states, StateAt{At: *p.MergedAt, State: now})
		case "closed":
			states = append(states, StateAt{At: *p.ClosedAt, State: now})
		}
		return states
	}
	// A merged pull request stays merged: GitHub's ClosedEvent of a merge comes at the merge's own
	// second or the next (#3831: merged at :29, closed at :30), and no close after a merge is a
	// state of its own.
	var merged *time.Time
	for _, it := range items {
		if it.Typename == "MergedEvent" && it.CreatedAt != nil && (merged == nil || it.CreatedAt.Before(*merged)) {
			merged = it.CreatedAt
		}
	}
	for _, it := range items {
		state := ""
		switch it.Typename {
		case "ClosedEvent":
			if merged == nil || it.CreatedAt.Before(*merged) {
				state = "closed"
			}
		case "ReopenedEvent":
			state = "open"
		case "MergedEvent":
			state = "merged"
		}
		if state != "" && state != states[len(states)-1].State {
			states = append(states, StateAt{At: *it.CreatedAt, State: state})
		}
	}
	if last := states[len(states)-1]; last.State != now {
		fact := fmt.Sprintf("the state of #%d", p.Number)
		if last.State == "open" && now == "closed" && p.ClosedAt.After(last.At) {
			states = append(states, StateAt{At: *p.ClosedAt, State: "closed"})
			r.note("%s: closed at %s from closedAt: its timeline ends open with no ClosedEvent, and GitHub answers it closed now", fact, stamp(*p.ClosedAt))
			return states
		}
		from, to := p.span(r)
		r.addUnread(Unread{Fact: fact, Pull: p.Number, Kind: UnreadState, From: from, To: to})
		r.note("%s: unread: its timeline ends %s, and GitHub answers it %s now", fact, last.State, now)
	}
	return states
}

// foldBases is p's base over time: its first change's previous base at its creation (its base
// now where none changed), then each change's base.
func foldBases(p *pullRead, items []ghItem) []BaseAt {
	var changes []ghItem
	for _, it := range items {
		if it.Typename == "BaseRefChangedEvent" {
			changes = append(changes, it)
		}
	}
	bases := []BaseAt{{At: p.CreatedAt, Ref: p.BaseRefName}}
	if len(changes) > 0 {
		bases[0].Ref = changes[0].PreviousRefName
	}
	for _, c := range changes {
		if c.CurrentRefName != bases[len(bases)-1].Ref {
			bases = append(bases, BaseAt{At: *c.CreatedAt, Ref: c.CurrentRefName})
		}
	}
	return bases
}

// foldDrafts is p's draft flag over time: at its creation the opposite of its first draft
// event's (its flag now where it has none), then each event's.
func foldDrafts(p *pullRead, items []ghItem) []DraftAt {
	drafts := []DraftAt{{At: p.CreatedAt, Draft: p.IsDraft}}
	seen := false
	for _, it := range items {
		var draft bool
		switch it.Typename {
		case "ReadyForReviewEvent":
		case "ConvertToDraftEvent":
			draft = true
		default:
			continue
		}
		if !seen {
			drafts[0].Draft, seen = !draft, true
		}
		if draft != drafts[len(drafts)-1].Draft {
			drafts = append(drafts, DraftAt{At: *it.CreatedAt, Draft: draft})
		}
	}
	return drafts
}

// foldTitles is p's title over time: its first rename's previous title at its creation (its
// title now where it was never renamed), then each rename's.
func foldTitles(p *pullRead, items []ghItem) []TextAt {
	titles := []TextAt{{At: p.CreatedAt, Text: p.Title}}
	seen := false
	for _, it := range items {
		if it.Typename != "RenamedTitleEvent" {
			continue
		}
		if !seen {
			titles[0].Text, seen = it.PreviousTitle, true
		}
		if it.CurrentTitle != titles[len(titles)-1].Text {
			titles = append(titles, TextAt{At: *it.CreatedAt, Text: it.CurrentTitle})
		}
	}
	return titles
}

// foldQueue is p's merge queue stays: each AddedToMergeQueueEvent opens one, which the next
// RemovedFromMergeQueueEvent closes with its reason, or its merge with the reason "merged". GitHub
// cannot add a queued pull request to the queue, so an AddedToMergeQueueEvent while a stay is open
// says that p left the queue at a time its timeline does not give: the open stay closes at this
// event with no reason, p's queue stays are unread from its entry to this event, and a new stay
// opens at this event.
func (r *recorder) foldQueue(p *pullRead, items []ghItem) []QueueStay {
	var stays []QueueStay
	queued := false
	for _, it := range items {
		at := *it.CreatedAt
		switch it.Typename {
		case "AddedToMergeQueueEvent":
			if queued {
				open := &stays[len(stays)-1]
				open.Left = &at
				fact := pullFact(UnreadQueue, p.Number)
				r.addUnread(Unread{Fact: fact, Pull: p.Number, Kind: UnreadQueue, From: open.Entered, To: at})
				r.note("%s: unread from %s to %s: its timeline adds it to the merge queue again then, with no removal since it entered; GitHub cannot add a queued pull request to the queue, so it left the queue at a time its timeline does not give, and its stay ends at the new entry with no reason",
					fact, stamp(open.Entered), stamp(at))
			}
			stays, queued = append(stays, QueueStay{Entered: at}), true
		case "RemovedFromMergeQueueEvent":
			if !queued {
				r.note("#%d: its timeline removes it from the merge queue at %s while it is not queued", p.Number, stamp(at))
				continue
			}
			stays[len(stays)-1].Left, stays[len(stays)-1].Reason, queued = &at, it.Reason, false
		case "MergedEvent":
			if queued {
				stays[len(stays)-1].Left, stays[len(stays)-1].Reason, queued = &at, "merged", false
			}
		}
	}
	return stays
}

// foldStacks is p's native stack over time from its stack events in time order. It refuses an
// event that names no stack, an addition while in another stack, a removal from a stack it is
// not in, and a fold that ends in another stack than GitHub answers now: then the stack is unread
// over p's span. The trunk is the current stack's base branch: GitHub answers no other, so a
// stack p is no longer in has an empty Trunk and its span is unread.
func (r *recorder) foldStacks(p *pullRead, items []ghItem) []StackAt {
	n := p.Number
	unread := func(format string, args ...any) []StackAt {
		r.unreadPull(p, fmt.Errorf(format, args...), UnreadStack)
		return nil
	}
	var stacks []StackAt
	var current *int
	for _, it := range items {
		at, number := *it.CreatedAt, it.StackNumber
		switch it.Typename {
		case "AddedToStackEvent", "RemovedFromStackEvent":
			if number <= 0 {
				return unread("its %s at %s names no stack", it.Typename, stamp(at))
			}
		default:
			continue
		}
		if it.Typename == "AddedToStackEvent" {
			switch {
			case current == nil:
				current = &number
				stacks = append(stacks, StackAt{At: at, Number: current})
			case *current != number:
				return unread("its timeline adds it to stack %d at %s while it is in stack %d", number, stamp(at), *current)
			}
			continue
		}
		if current == nil || *current != number {
			return unread("its timeline removes it from stack %d at %s, which it is not in", number, stamp(at))
		}
		current = nil
		stacks = append(stacks, StackAt{At: at})
	}
	switch {
	case current == nil && p.stack != nil:
		return unread("its timeline ends in no stack, and GitHub answers stack %d now", p.stack.Number)
	case current != nil && (p.stack == nil || p.stack.Number != *current):
		return unread("its timeline ends in stack %d, and GitHub answers %s now", *current, stackWords(p.stack))
	}
	for k := range stacks {
		switch s := &stacks[k]; {
		case s.Number == nil:
		case p.stack != nil && *s.Number == p.stack.Number:
			s.Trunk = p.stack.BaseRefName
		default:
			to := r.rec.To
			if k+1 < len(stacks) {
				to = stacks[k+1].At
			}
			fact := pullFact(UnreadStack, n)
			r.addUnread(Unread{Fact: fact, Pull: n, Kind: UnreadStack, From: s.At, To: to})
			r.note("%s: unread from %s to %s: it was in stack %d, which it has left, and GitHub answers the trunk of its current stack alone",
				fact, stamp(s.At), stamp(to), *s.Number)
		}
	}
	return stacks
}

// stackWords names a stack GitHub answers.
func stackWords(s *ghStack) string {
	if s == nil {
		return "no stack"
	}
	return fmt.Sprintf("stack %d", s.Number)
}

// reviewsOf is p's submitted reviews by submission time: each one's opinion as submitted (a
// dismissed review's from its dismissal), its dismissal's time from the timeline, and whether
// its author is among the writers. A review the record cannot hold (no commit, an opinion it does
// not know) makes the reviews unread.
func (r *recorder) reviewsOf(p *pullRead, items []ghItem) []Review {
	type dismissal struct {
		at       time.Time
		previous string
	}
	dismissed := map[int64]dismissal{}
	for _, it := range items {
		if it.Typename == "ReviewDismissedEvent" && it.Review != nil {
			dismissed[it.Review.DatabaseID] = dismissal{at: *it.CreatedAt, previous: it.PreviousReviewState}
		}
	}
	var reviews []Review
	for _, v := range p.reviews {
		if v.State == "PENDING" || v.SubmittedAt == nil {
			continue
		}
		review := Review{ID: v.DatabaseID, Author: login(v.Author), State: v.State, SubmittedAt: *v.SubmittedAt}
		if v.Commit != nil {
			review.Commit = v.Commit.Oid
		}
		if d, ok := dismissed[v.DatabaseID]; ok {
			review.DismissedAt = &d.at
			if v.State == "DISMISSED" {
				review.State = d.previous
			}
		}
		if !slices.Contains([]string{"APPROVED", "CHANGES_REQUESTED", "COMMENTED"}, review.State) || !shaPattern.MatchString(review.Commit) || review.ID <= 0 {
			r.unreadPull(p, fmt.Errorf("review %d by %s reads as %s at the commit %q", v.DatabaseID, review.Author, review.State, review.Commit), UnreadReviews)
			continue
		}
		review.WriteAccess = p.writers[review.Author]
		reviews = append(reviews, review)
	}
	slices.SortStableFunc(reviews, func(a, b Review) int {
		return cmp.Or(a.SubmittedAt.Compare(b.SubmittedAt), cmp.Compare(a.ID, b.ID))
	})
	return reviews
}

// activityItem is one item of the repository activity.
type activityItem struct {
	ID        int64     `json:"id"`
	Type      string    `json:"activity_type"`
	Ref       string    `json:"ref"`
	Before    string    `json:"before"`
	After     string    `json:"after"`
	Timestamp time.Time `json:"timestamp"`
}

// zeroSHA is the before of a branch's creation and the after of its deletion.
var zeroSHA = strings.Repeat("0", 40)

// headSHA is whether sha is a commit a ref can point at.
func headSHA(sha string) bool { return sha != zeroSHA && shaPattern.MatchString(sha) }

// activityPath is the first page of the repository activity, newest first.
const activityPath = "repos/%s/activity?per_page=100&time_period=month&direction=desc"

// readActivity walks the repository activity back past From, and from it reads the default
// branch's head over time and each pull request's head over time with its push times. Where a
// branch's activity breaks it reads what GitHub's other records give of the break: the default
// branch's first-parent history (fillMain), a pull request's commits and, where a commit is no
// longer listed, its object by oid (readPushBounds, readCommitPushBound).
func (r *recorder) readActivity(ctx context.Context) error {
	items, err := r.walkActivity(ctx)
	if err != nil {
		return err
	}
	r.activityItems = len(items)
	r.activity = map[string][]activityItem{}
	for k := len(items) - 1; k >= 0; k-- {
		r.activity[items[k].Ref] = append(r.activity[items[k].Ref], items[k])
	}
	for _, chain := range r.activity {
		chainOrder(chain)
	}
	r.coverage = items[len(items)-1].Timestamp
	if err := r.readMain(ctx); err != nil {
		return err
	}
	// Nothing reads a pull request's timeline and push bounds after its heads, nor the activity
	// after the last pull request's heads.
	var forks, early []string
	for _, p := range r.pulls {
		if p.IsCrossRepository {
			heads, unread := timelineHeads(p, r.rec.To)
			p.pull.Heads = heads
			p.timeline, p.pushBounds = nil, nil
			r.unreadPushTimes(p, unread)
			forks = append(forks, fmt.Sprintf("#%d", p.Number))
			continue
		}
		if p.CreatedAt.Before(r.coverage) {
			early = append(early, fmt.Sprintf("#%d", p.Number))
		}
		heads, err := r.activityHeads(ctx, p)
		if err != nil {
			return err
		}
		p.pull.Heads = heads
		p.timeline, p.pushBounds = nil, nil
	}
	r.activity = nil
	if len(forks) > 0 {
		r.note("%s: a fork's branch is no part of the repository activity, so the heads come from the timeline: a force push's after at its time; "+
			"a commit at the creation of its first check suite of a pull_request or pull_request_target workflow run, its push time unread from its commit date to then; "+
			"else a commit at its commit date, which is no push time, its push time unread to the next head. The head at the opening is the newest of them by then",
			strings.Join(forks, ", "))
	}
	if len(early) > 0 {
		r.note("%s: opened before the repository activity read begins at %s, so the first head is the head at %s",
			strings.Join(early, ", "), stamp(r.coverage), stamp(r.coverage))
	}
	r.checkMerges()
	return nil
}

// walkActivity reads the repository activity, newest first, page by page by its next links,
// until a page ends before From. It refuses a page out of descending order, a repeated page, and
// a walk that ends before it reaches From: GitHub's retention ends after it.
func (r *recorder) walkActivity(ctx context.Context) ([]activityItem, error) {
	path := fmt.Sprintf(activityPath, r.rec.Repo)
	seen := map[string]bool{path: true}
	var items []activityItem
	for {
		var page []activityItem
		next, err := r.rest(ctx, path, &page)
		if err != nil {
			return nil, err
		}
		if len(page) == 0 {
			return nil, refuse("GitHub's repository activity of %s answered an empty page (%s) before the walk reached %s", r.rec.Repo, path, stamp(r.rec.From))
		}
		for k := 1; k < len(page); k++ {
			if page[k].Timestamp.After(page[k-1].Timestamp) {
				return nil, refuse("GitHub's repository activity of %s is not in descending order: on the page %s, item %d at %s follows one at %s",
					r.rec.Repo, path, page[k].ID, stamp(page[k].Timestamp), stamp(page[k-1].Timestamp))
			}
		}
		if n := len(items); n > 0 && page[0].Timestamp.After(items[n-1].Timestamp) {
			return nil, refuse("GitHub's repository activity of %s is not in descending order: the page %s begins at %s, after the last page's end at %s",
				r.rec.Repo, path, stamp(page[0].Timestamp), stamp(items[n-1].Timestamp))
		}
		items = append(items, page...)
		if page[len(page)-1].Timestamp.Before(r.rec.From) {
			return items, nil
		}
		switch {
		case next == "":
			return nil, refuse("GitHub's repository activity of %s ends at %s, after the window's start %s: its retention does not reach the window",
				r.rec.Repo, stamp(page[len(page)-1].Timestamp), stamp(r.rec.From))
		case seen[next]:
			return nil, refuse("GitHub's repository activity of %s repeats the page %s", r.rec.Repo, next)
		}
		seen[next] = true
		path = next
	}
}

// chainOrder orders a ref's items of one time, which GitHub answers in no order the chain needs,
// so that each one's before is the after of the item before it where one of them is.
func chainOrder(chain []activityItem) {
	for i := 1; i < len(chain); i++ {
		if chain[i].Before == chain[i-1].After {
			continue
		}
		for j := i + 1; j < len(chain) && chain[j].Timestamp.Equal(chain[i].Timestamp); j++ {
			if chain[j].Before == chain[i-1].After {
				chain[i], chain[j] = chain[j], chain[i]
				break
			}
		}
	}
}

// headAt is a ref's head at t by its chain: the after of its last item at or before t, else the
// before of its first item, else now (no item moved it since the activity begins); and the index
// of that last item, -1 for none.
func headAt(chain []activityItem, t time.Time, now string) (string, int) {
	k := -1
	for i, item := range chain {
		if item.Timestamp.After(t) {
			break
		}
		k = i
	}
	switch {
	case k >= 0:
		return chain[k].After, k
	case len(chain) > 0:
		return chain[0].Before, k
	}
	return now, k
}

// followChain calls move on each item of chain after k and before To. An item that repeats the
// one before it is skipped; at one whose before is not the after of the item before it, a break,
// it first calls gap with the two. It answers gap's error, which ends the record.
func (r *recorder) followChain(chain []activityItem, k int, gap func(previous, item activityItem) error, move func(activityItem)) error {
	for i := k + 1; i < len(chain) && chain[i].Timestamp.Before(r.rec.To); i++ {
		item := chain[i]
		if i > 0 {
			previous := chain[i-1]
			if item.Before == previous.Before && item.After == previous.After {
				continue
			}
			if item.Before != previous.After {
				if err := gap(previous, item); err != nil {
					return err
				}
			}
		}
		move(item)
	}
	return nil
}

// breakWords says a break of a branch's repository activity at item.
func breakWords(previous, item activityItem) string {
	return fmt.Sprintf("the repository activity's %s %d at %s moves %s from %s, and the item before it left it at %s",
		item.Type, item.ID, stamp(item.Timestamp), item.Ref, short(item.Before), short(previous.After))
}

// unreadBreak makes a branch's head unread across a break of its activity, from the item before to
// item (an Unread of kind state named fact), and notes it with why GitHub's other records do not
// read it.
func (r *recorder) unreadBreak(fact string, pull int, previous, item activityItem, why string) {
	r.addUnread(Unread{Fact: fact, Pull: pull, Kind: UnreadState, From: previous.Timestamp, To: item.Timestamp})
	r.note("%s: unread from %s to %s: %s; %s", fact, stamp(previous.Timestamp), stamp(item.Timestamp), breakWords(previous, item), why)
}

// readMain reads the default branch's head over time from its activity: its head at From, then
// the after of each push, force push and merge queue merge at its time. Across a break of the
// activity it holds the moves fillMain reads from the first-parent history, each at its pull
// request's merge (one at or before From is the head at From); where fillMain reads none, the head
// is unread from the item before to the break, and the notes say why.
func (r *recorder) readMain(ctx context.Context) error {
	const fact = "the default branch"
	branch := r.rec.DefaultBranch
	chain := r.activity["refs/heads/"+branch]
	head, k := headAt(chain, r.rec.From, r.defaultHead)
	if !headSHA(head) {
		return refuse("the repository activity gives no head of %s at %s", branch, stamp(r.rec.From))
	}
	main := []MainAt{{At: r.rec.From, SHA: head}}
	merges := r.mergeMoves()
	gap := func(previous, item activityItem) error {
		moves, err := r.fillMain(ctx, previous, item, merges)
		if err != nil {
			if fatal(ctx, err) {
				return err
			}
			r.unreadBreak(fact, 0, previous, item, fmt.Sprintf("its first-parent history does not fill the break: %v", err))
			return nil
		}
		words := make([]string, len(moves))
		for i, m := range moves {
			if m.at.After(r.rec.From) {
				main = append(main, MainAt{At: m.at, SHA: m.sha})
			} else {
				main[0].SHA = m.sha
			}
			head = m.sha
			words[i] = fmt.Sprintf("%s of #%d (merged at %s) at %s", short(m.sha), m.pull, stamp(m.merged), stamp(m.at))
		}
		r.note("%s: read from %s to %s by its first-parent history: %s; the commits after %s up to %s along its first parents are the merge commits of pull requests merged in between, "+
			"and the head moves to each, oldest first, at its pull request's merge, or at the move before it where that is later: %s",
			fact, stamp(previous.Timestamp), stamp(item.Timestamp), breakWords(previous, item), short(previous.After), short(item.Before), strings.Join(words, ", "))
		return nil
	}
	err := r.followChain(chain, k, gap, func(item activityItem) {
		switch item.Type {
		case "push", "force_push", "merge_queue_merge":
			if headSHA(item.After) && item.After != head {
				main, head = append(main, MainAt{At: item.Timestamp, SHA: item.After}), item.After
			}
		}
	})
	if err != nil {
		return err
	}
	r.rec.Main = main
	return nil
}

// mainMove is a move of the default branch fillMain reads: to sha, the merge commit of pull
// request pull, which merged at merged; at is when the head moves to it.
type mainMove struct {
	sha        string
	pull       int
	merged, at time.Time
}

// mergeMoves is the move to the merge commit of each pull request of the record that merged, at
// its merge by its states, by the merge commit.
func (r *recorder) mergeMoves() map[string]mainMove {
	moves := map[string]mainMove{}
	for _, p := range r.pulls {
		k := slices.IndexFunc(p.pull.States, func(s StateAt) bool { return s.State == "merged" })
		if k >= 0 && p.pull.MergeCommit != "" {
			merged := p.pull.States[k].At
			moves[p.pull.MergeCommit] = mainMove{sha: p.pull.MergeCommit, pull: p.Number, merged: merged, at: merged}
		}
	}
	return moves
}

// fillMain reads the default branch's moves across a break of its activity, where the item before
// left it at x and item moves it from y: it follows y's first parents back to x through y's
// history (historyQuery), page by page, historyPages pages at most. Where it reaches x and each
// commit after x up to y is the merge commit of a pull request of the record merged in the break
// (after the item before, at or before item), it answers their moves oldest first, each at its
// pull request's merge, made non-decreasing along the history: on cybermonklabs/legion GitHub
// stamped #5399 merged at 2026-11-25T16:06:40Z and its first parent, #5491's merge commit, at
// 16:06:41Z. Else it answers why not: a commit that no such pull request merged, a history that
// does not reach x, a failed read, or a refusal, which ends the record. merges is mergeMoves.
func (r *recorder) fillMain(ctx context.Context, previous, item activityItem, merges map[string]mainMove) ([]mainMove, error) {
	x, y := previous.After, item.Before
	if !headSHA(x) || !headSHA(y) {
		return nil, errors.New("the break begins or ends at no commit")
	}
	// firstParent is each commit read, by oid: its first parent, "" for a root.
	firstParent := map[string]string{}
	var moves []mainMove
	at, read := y, 0
	var last time.Time
	for after, pages := "", 0; ; pages++ {
		if pages == historyPages {
			return nil, fmt.Errorf("its history read from %s, %d commits back to one committed at %s, does not reach %s by first parents", short(y), read, stamp(last), short(x))
		}
		var answer struct {
			Repository struct {
				Object *struct {
					History *ghConnection[ghHistoryCommit] `json:"history"`
				} `json:"object"`
			} `json:"repository"`
		}
		variables := map[string]any{"owner": r.owner, "name": r.name, "oid": y, "after": nullable(after)}
		if err := r.graphQL(ctx, historyQuery, variables, &answer); err != nil {
			return nil, fmt.Errorf("its history from %s is unread: %w", short(y), err)
		}
		object := answer.Repository.Object
		if object == nil || object.History == nil {
			return nil, fmt.Errorf("GitHub holds no commit %s", short(y))
		}
		for _, c := range object.History.Nodes {
			firstParent[c.Oid] = ""
			if len(c.Parents.Nodes) > 0 {
				firstParent[c.Oid] = c.Parents.Nodes[0].Oid
			}
			read, last = read+1, c.CommittedDate
		}
		for {
			parent, ok := firstParent[at]
			if !ok {
				break
			}
			m, ok := merges[at]
			switch {
			case !ok:
				return nil, fmt.Errorf("%s, a first parent between %s and %s, is the merge commit of no pull request of the record that merged", short(at), short(x), short(y))
			case !m.merged.After(previous.Timestamp) || m.merged.After(item.Timestamp):
				return nil, fmt.Errorf("%s is the merge commit of #%d, merged at %s, outside the break", short(at), m.pull, stamp(m.merged))
			case parent == "":
				return nil, fmt.Errorf("its first parents from %s end at the root %s before they reach %s", short(y), short(at), short(x))
			}
			moves = append(moves, m)
			if at = parent; at == x {
				slices.Reverse(moves)
				for k := 1; k < len(moves); k++ {
					moves[k].at = latest(moves[k].at, moves[k-1].at)
				}
				return moves, nil
			}
		}
		next, err := advance(object.History.PageInfo, after, "the history of "+short(y))
		if err != nil {
			return nil, err
		}
		if next == "" {
			return nil, fmt.Errorf("its history from %s ends before its first parents reach %s", short(y), short(x))
		}
		after = next
	}
}

// activityHeads is a pull request's head over time from its branch's activity: its head at its
// opening (at the activity's start, for one opened before it), then the after of each push,
// force push or creation of its branch while it is open, at its time. Across a break of the
// activity it bounds the push of the commit the break moves from by the commit's first
// pull_request check suite (readPushBounds, read at the first break alone, and readCommitPushBound
// by oid where the pull request's commits do not list it): where one bounds it within the break
// while the pull request is open, the commit is its head from the suite's creation, and the head
// is unread from the later of the item before and the commit's date to then; else the head is
// unread from the item before to the break, and the notes say why. Where several commits were
// pushed in the break, only the one the break moves from is known to have been the head, so it
// bounds that one alone. It answers only an error that ends the record.
func (r *recorder) activityHeads(ctx context.Context, p *pullRead) ([]HeadAt, error) {
	n := p.Number
	fact := fmt.Sprintf("the head of #%d", n)
	chain := r.activity["refs/heads/"+p.HeadRefName]
	start := latest(p.CreatedAt, r.coverage)
	head, k := headAt(chain, start, p.HeadRefOid)
	if !headSHA(head) {
		fromTimeline, _ := timelineHeads(p, r.rec.To)
		head = fromTimeline[0].SHA
		to := r.rec.To
		if k+1 < len(chain) {
			to = chain[k+1].Timestamp
		}
		r.addUnread(Unread{Fact: fact, Pull: n, Kind: UnreadState, From: start, To: to})
		r.note("%s: unread from %s: the repository activity leaves its branch %s deleted at its opening; its timeline gives %s",
			fact, stamp(start), p.HeadRefName, short(head))
	}
	heads := []HeadAt{{At: p.CreatedAt, SHA: head}}
	// commits is what readPushBounds read of p's commits, at the first break, and each commit read
	// alone by oid because p's commits did not list it, with the error of that read (nil where it
	// answered).
	var commits struct {
		read      bool
		listed    map[string]bool
		unbounded []string
		err       error
		byOID     map[string]error
	}
	gap := func(previous, item activityItem) error {
		y := item.Before
		if !headSHA(y) {
			r.unreadBreak(fact, n, previous, item, "it moves the branch from no commit")
			return nil
		}
		if !commits.read {
			commits.read = true
			commits.listed, commits.unbounded, commits.err = r.readPushBounds(ctx, p)
			if commits.err != nil && fatal(ctx, commits.err) {
				return commits.err
			}
		}
		_, readByOID := commits.byOID[y]
		if commits.err == nil && !commits.listed[y] && !readByOID {
			b, ok, tooMany, err := r.readCommitPushBound(ctx, y)
			if err != nil && fatal(ctx, err) {
				return err
			}
			if commits.byOID == nil {
				commits.byOID = map[string]error{}
			}
			commits.byOID[y], readByOID = err, true
			switch {
			case err != nil:
				// The read's error stands in byOID.
			case tooMany:
				commits.unbounded = append(commits.unbounded, y)
			case ok:
				p.pushBounds[y] = b
			}
		}
		b, bound := p.pushBounds[y]
		why := ""
		switch {
		case commits.err != nil:
			why = fmt.Sprintf("the check suites of its commits are unread (%v)", commits.err)
		case commits.byOID[y] != nil:
			why = commits.byOID[y].Error()
		case slices.Contains(commits.unbounded, y):
			why = "it holds more check suites than the ten read, so its first pull_request check suite is not known"
		case !bound:
			if readByOID {
				why = "GitHub answers it by oid with no check suite of a pull_request or pull_request_target workflow run among the ten read"
			} else {
				why = fmt.Sprintf("it is no commit of #%d that GitHub answers with a check suite of a pull_request or pull_request_target workflow run among the ten read", n)
			}
		case !b.suite.After(previous.Timestamp) || b.suite.After(item.Timestamp) || !r.openAt(p, b.suite):
			why = fmt.Sprintf("its first pull_request check suite, created at %s, is not within the break while #%d is open", stamp(b.suite), n)
		}
		if why != "" {
			r.unreadBreak(fact, n, previous, item, fmt.Sprintf("no check suite bounds the push of %s: %s", short(y), why))
			return nil
		}
		from := latest(previous.Timestamp, b.committed)
		r.addUnread(Unread{Fact: fact, Pull: n, Kind: UnreadState, From: from, To: b.suite})
		how := ""
		if readByOID {
			how = " (read by oid)"
		}
		r.note("%s: %s from %s, unread from %s to then: %s; the first check suite of a pull_request or pull_request_target workflow run at %s%s was created at %s, "+
			"and its push came after the item before and after its commit date %s",
			fact, short(y), stamp(b.suite), stamp(from), breakWords(previous, item), short(y), how, stamp(b.suite), stamp(b.committed))
		if y != head {
			heads, head = append(heads, HeadAt{At: b.suite, SHA: y}), y
		}
		return nil
	}
	err := r.followChain(chain, k, gap, func(item activityItem) {
		switch item.Type {
		case "push", "force_push", "branch_creation":
		default:
			return
		}
		if headSHA(item.After) && item.After != head && r.openAt(p, item.Timestamp) {
			heads, head = append(heads, HeadAt{At: item.Timestamp, SHA: item.After}), item.After
		}
	})
	return heads, err
}

// openAt is whether p is open at t by its states.
func (r *recorder) openAt(p *pullRead, t time.Time) bool {
	s, ok := last(p.pull.States, func(s StateAt) time.Time { return s.At }, t)
	return ok && s.State == "open"
}

// pushSpan is a span in which a pull request's head moved at a time the record does not hold.
type pushSpan struct {
	from, to time.Time
}

// timelineHeads is a pull request's head over time from its timeline, up to to, and the spans its
// push times are unread in. Each force push gives its after at its own time, which is its push
// time. Each commit with a push bound (readPushBounds) gives itself at its suite's creation, its
// push time unread from its commit date (or the opening) to then. Each other commit gives itself
// at its commit date, which is no push time: its push time is unread from then to the next head
// (or to). Its head at its opening is the newest of them by their times by then (else the first,
// else its head now), its push time unread as its own witness's is, from the opening; a force push
// at the opening is exact.
func timelineHeads(p *pullRead, to time.Time) (heads []HeadAt, unread []pushSpan) {
	type witness struct {
		at    time.Time
		sha   string
		exact bool
		// bounded is whether a check suite bounds the push, which lies in [committed, at].
		bounded   bool
		committed time.Time
	}
	var witnesses []witness
	for _, it := range p.timeline {
		switch {
		case it.Typename == "PullRequestCommit" && it.Commit != nil && it.Commit.CommittedDate != nil:
			w := witness{at: *it.Commit.CommittedDate, sha: it.Commit.Oid}
			if b, ok := p.pushBounds[w.sha]; ok {
				w.at, w.bounded, w.committed = b.suite, true, b.committed
			}
			witnesses = append(witnesses, w)
		case it.Typename == "HeadRefForcePushedEvent" && it.AfterCommit != nil && it.CreatedAt != nil:
			witnesses = append(witnesses, witness{at: *it.CreatedAt, sha: it.AfterCommit.Oid, exact: true})
		}
	}
	slices.SortStableFunc(witnesses, func(a, b witness) int { return a.at.Compare(b.at) })
	first := witness{sha: p.HeadRefOid}
	for i, w := range witnesses {
		if (i == 0 || !w.at.After(p.CreatedAt)) && headSHA(w.sha) {
			first = w
		}
	}
	head := first.sha
	heads = []HeadAt{{At: p.CreatedAt, SHA: head}}
	held := []witness{first}
	for _, w := range witnesses {
		if w.at.After(p.CreatedAt) && w.sha != head && headSHA(w.sha) {
			heads, held, head = append(heads, HeadAt{At: w.at, SHA: w.sha}), append(held, w), w.sha
		}
	}
	for i, w := range held {
		switch {
		case w.exact && (i > 0 || w.at.Equal(p.CreatedAt)):
		case w.bounded:
			unread = append(unread, pushSpan{from: latest(w.committed, p.CreatedAt), to: w.at})
		default:
			end := to
			if i+1 < len(heads) {
				end = heads[i+1].At
			}
			unread = append(unread, pushSpan{from: heads[i].At, to: end})
		}
	}
	return heads, unread
}

// unreadPushTimes makes each of spans unread: an Unread of kind state naming "the push time of
// #n". A span outside the window, or one that ends where it starts, makes none.
func (r *recorder) unreadPushTimes(p *pullRead, spans []pushSpan) {
	for _, s := range spans {
		r.addUnread(Unread{Fact: fmt.Sprintf("the push time of #%d", p.Number), Pull: p.Number, Kind: UnreadState, From: s.from, To: s.to})
	}
}

// checkMerges notes each pull request merged in the window whose merge commit the default
// branch's heads never hold.
func (r *recorder) checkMerges() {
	heads := map[string]bool{}
	for _, m := range r.rec.Main {
		heads[m.SHA] = true
	}
	for _, p := range r.pulls {
		for _, s := range p.pull.States {
			if s.State == "merged" && !s.At.Before(r.rec.From) && s.At.Before(r.rec.To) && !heads[p.pull.MergeCommit] {
				r.note("#%d merged at %s, and its merge commit %s is never a head of %s in the window", p.Number, stamp(s.At), short(p.pull.MergeCommit), r.rec.DefaultBranch)
			}
		}
	}
}

// readRequiredChecks reads the required checks of the default branch from its rules, as GitHub
// answers them at ReadAt and as Dispatch's window reads them (delivery.WindowReconcile): each
// required_status_checks context and each code_scanning rule's tools, in one sorted set without
// empty names. Where the read fails every pull request's checks are unread over the window.
func (r *recorder) readRequiredChecks(ctx context.Context) error {
	branch := r.rec.DefaultBranch
	segments := strings.Split(branch, "/")
	for k := range segments {
		segments[k] = url.PathEscape(segments[k])
	}
	path := "repos/" + r.rec.Repo + "/rules/branches/" + strings.Join(segments, "/")
	seen := map[string]bool{}
	var names []string
	for path != "" {
		if seen[path] {
			return refuse("GitHub's rules of %s repeat the page %s", branch, path)
		}
		seen[path] = true
		var rules []struct {
			Type       string `json:"type"`
			Parameters *struct {
				RequiredStatusChecks []struct {
					Context string `json:"context"`
				} `json:"required_status_checks"`
				CodeScanningTools []struct {
					Tool string `json:"tool"`
				} `json:"code_scanning_tools"`
			} `json:"parameters"`
		}
		next, err := r.rest(ctx, path, &rules)
		if err != nil {
			if fatal(ctx, err) {
				return err
			}
			fact := "the required checks of " + branch
			r.addUnread(Unread{Fact: fact, Kind: UnreadChecks, From: r.rec.From, To: r.rec.To})
			r.note("%s: unread: %v", fact, err)
			return nil
		}
		for _, rule := range rules {
			if rule.Parameters == nil {
				continue
			}
			switch rule.Type {
			case "required_status_checks":
				for _, check := range rule.Parameters.RequiredStatusChecks {
					names = append(names, check.Context)
				}
			case "code_scanning":
				for _, tool := range rule.Parameters.CodeScanningTools {
					names = append(names, tool.Tool)
				}
			}
		}
		path = next
	}
	names = slices.DeleteFunc(names, func(name string) bool { return name == "" })
	slices.Sort(names)
	r.rec.RequiredChecks = slices.Compact(names)
	return nil
}

// checkBatch is how many heads one query of check runs reads.
const checkBatch = 20

// ghCheckRun is a check run as GitHub answers it.
type ghCheckRun struct {
	DatabaseID  int64      `json:"databaseId"`
	Name        string     `json:"name"`
	Status      string     `json:"status"`
	Conclusion  string     `json:"conclusion"`
	StartedAt   *time.Time `json:"startedAt"`
	CompletedAt *time.Time `json:"completedAt"`
}

// ghCommitChecks is a commit's check suites, each with one connection of runs per required check
// name (r0, r1, ...).
type ghCommitChecks struct {
	CheckSuites *struct {
		PageInfo pageInfo                              `json:"pageInfo"`
		Nodes    []map[string]ghConnection[ghCheckRun] `json:"nodes"`
	} `json:"checkSuites"`
}

// checksQuery reads the runs of each required check at each of shas, by alias: c0, c1, ... for
// the commits, r0, r1, ... for the names.
func checksQuery(shas, names []string) string {
	var b strings.Builder
	b.WriteString(`query RecorderChecks($owner:String!,$name:String!){` + rateLimitSelection + `repository(owner:$owner,name:$name){`)
	for k, sha := range shas {
		fmt.Fprintf(&b, `c%d:object(oid:"%s"){...on Commit{checkSuites(first:50){pageInfo{hasNextPage} nodes{`, k, sha)
		for j, name := range names {
			literal, _ := json.Marshal(name)
			fmt.Fprintf(&b, `r%d:checkRuns(first:20,filterBy:{checkName:%s}){pageInfo{hasNextPage} nodes{databaseId name status conclusion startedAt completedAt}} `, j, literal)
		}
		b.WriteString(`}}}} `)
	}
	b.WriteString(`}}`)
	return b.String()
}

// readCheckRuns reads the runs of the required checks at each head a pull request holds in the
// window, 20 heads a query. A head whose runs are not read (its query failed, GitHub holds no such
// commit, or its runs run past a page) has its checks unread over each span a pull request holds
// it.
func (r *recorder) readCheckRuns(ctx context.Context) error {
	names := r.rec.RequiredChecks
	if len(names) == 0 {
		return nil
	}
	type held struct {
		pull     *pullRead
		from, to time.Time
	}
	spans := map[string][]held{}
	var shas []string
	for _, p := range r.pulls {
		heads := p.pull.Heads
		for i, h := range heads {
			from, to := latest(h.At, r.rec.From), r.rec.To
			if i+1 < len(heads) {
				to = earliest(heads[i+1].At, to)
			}
			if !from.Before(to) {
				continue
			}
			if _, seen := spans[h.SHA]; !seen {
				shas = append(shas, h.SHA)
			}
			spans[h.SHA] = append(spans[h.SHA], held{pull: p, from: from, to: to})
		}
	}
	unread := func(sha string, err error) {
		for _, s := range spans[sha] {
			fact := fmt.Sprintf("the checks of #%d at %s", s.pull.Number, short(sha))
			r.addUnread(Unread{Fact: fact, Pull: s.pull.Number, Head: sha, Kind: UnreadChecks, From: s.from, To: s.to})
		}
		r.note("the checks at %s: unread: %v", short(sha), err)
	}
	// checkAnswer is what one head's read gave: its parsed runs, or why it is unread. Decoding
	// into runs inside readHeads drops GitHub's raw suite nodes as each batch finishes.
	type checkAnswer struct {
		runs []CheckRun
		err  error
	}
	var batches [][]string
	for start := 0; start < len(shas); start += checkBatch {
		batches = append(batches, shas[start:min(start+checkBatch, len(shas))])
	}
	r.checkHeads = len(shas)
	r.checkBatches = len(batches)
	// answers[i] is the answer of each head of batches[i], in its order. A batch whose query fails
	// (GitHub refuses a query that is too large: "Resource limits for this query exceeded") is read
	// again one head at a time, so one heavy head leaves only its own checks unread.
	answers := make([][]checkAnswer, len(batches))
	readHeads := func(ctx context.Context, sub *recorder, heads []string) ([]checkAnswer, error) {
		var answer struct {
			Repository map[string]*ghCommitChecks `json:"repository"`
		}
		if err := sub.graphQL(ctx, checksQuery(heads, names), map[string]any{"owner": r.owner, "name": r.name}, &answer); err != nil {
			return nil, err
		}
		out := make([]checkAnswer, len(heads))
		for k, sha := range heads {
			runs, err := headRuns(sha, names, answer.Repository[fmt.Sprintf("c%d", k)])
			out[k] = checkAnswer{runs: runs, err: err}
		}
		return out, nil
	}
	err := r.runParallel(ctx, max(r.opt.Concurrency, 1), len(batches), func(ctx context.Context, sub *recorder, i int) error {
		got, err := readHeads(ctx, sub, batches[i])
		if err == nil {
			answers[i] = got
			return nil
		}
		if fatal(ctx, err) {
			return err
		}
		answers[i] = make([]checkAnswer, len(batches[i]))
		for k, sha := range batches[i] {
			one, err := readHeads(ctx, sub, []string{sha})
			switch {
			case err == nil:
				answers[i][k] = one[0]
			case fatal(ctx, err):
				return err
			default:
				answers[i][k] = checkAnswer{err: err}
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	for i, batch := range batches {
		for k, sha := range batch {
			got := answers[i][k]
			if got.err != nil {
				unread(sha, got.err)
				continue
			}
			for j := range got.runs {
				if was, clamped := startNoLaterThanEnd(&got.runs[j]); clamped {
					r.note("the run %d of %s at %s completed at %s, before the %s GitHub gives as its start: its start is recorded as its completion",
						got.runs[j].ID, got.runs[j].Name, short(sha), stamp(*got.runs[j].CompletedAt), stamp(was))
				}
			}
			given := map[*pullRead]bool{}
			for _, s := range spans[sha] {
				if !given[s.pull] {
					given[s.pull] = true
					s.pull.pull.Checks = append(s.pull.pull.Checks, got.runs...)
				}
			}
		}
	}
	for _, p := range r.pulls {
		slices.SortFunc(p.pull.Checks, func(a, b CheckRun) int {
			return cmp.Or(a.StartedAt.Compare(b.StartedAt), cmp.Compare(a.ID, b.ID))
		})
		p.pull.Checks = slices.CompactFunc(p.pull.Checks, func(a, b CheckRun) bool { return a.ID == b.ID && a.Head == b.Head })
	}
	return nil
}

// startNoLaterThanEnd sets run's start to its completion where GitHub gives a completion before the
// start (a few seconds, on a skipped run, in a sample read; the record would fail its own
// validation), and answers the start it gave. The completion is the fact the replay acts on, and a
// run starts no later than it ends.
func startNoLaterThanEnd(run *CheckRun) (was time.Time, clamped bool) {
	if run.CompletedAt == nil || !run.CompletedAt.Before(run.StartedAt) {
		return run.StartedAt, false
	}
	was, run.StartedAt = run.StartedAt, *run.CompletedAt
	return was, true
}

// headRuns is the runs of the required checks at sha from GitHub's answer for it: each run that
// started, its status and conclusion in REST's lower case.
func headRuns(sha string, names []string, got *ghCommitChecks) ([]CheckRun, error) {
	switch {
	case got == nil || got.CheckSuites == nil:
		return nil, fmt.Errorf("GitHub holds no commit %s", sha)
	case got.CheckSuites.PageInfo.HasNextPage:
		return nil, errors.New("its check suites run past one page of 50")
	}
	var runs []CheckRun
	for _, suite := range got.CheckSuites.Nodes {
		for j, name := range names {
			page := suite[fmt.Sprintf("r%d", j)]
			if page.PageInfo.HasNextPage {
				return nil, fmt.Errorf("the runs of %s in one check suite run past one page of 20", name)
			}
			for _, run := range page.Nodes {
				if run.StartedAt == nil || run.Name != name {
					continue
				}
				runs = append(runs, CheckRun{Head: sha, Name: run.Name, ID: run.DatabaseID, Status: strings.ToLower(run.Status),
					Conclusion: strings.ToLower(run.Conclusion), StartedAt: *run.StartedAt, CompletedAt: run.CompletedAt})
			}
		}
	}
	return runs, nil
}
