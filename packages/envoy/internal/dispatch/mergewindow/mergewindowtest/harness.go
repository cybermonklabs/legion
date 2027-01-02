package mergewindowtest

import (
	"context"
	"crypto/sha1"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/checknames"
	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/cievents/cieventstest"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/githubtest"
)

// Repo is the repository the harness's window judges: the origin fixture's, o/r.
const Repo = "o/r"

// RepositoryID is GitHub's id of Repo as the fake GitHub answers it: in its repository read
// (GET /repos/o/r), as the base repository of each pull request read, and as the id Issue
// records for each project that names Repo, as Dispatch records it from that repository read
// (project_repository_ids). It is crc32.ChecksumIEEE(Repo)+1, the id the api tests' fixtures
// (testPullIDs) give a repository, so the head rows of Repo they write agree with the harness.
const RepositoryID int64 = 282951027

// PullRequestID is GitHub's id of Repo's pull request number as the fake GitHub answers it and
// the head rows the harness writes carry it: RepositoryID*1_000_000_000+number, as the api tests'
// fixtures (testPullID) give it.
func PullRequestID(number int) int64 { return RepositoryID*1_000_000_000 + int64(number) }

// Review is one reviewer's latest opinion of a pull request as the fake GitHub holds it: the
// reviewer, the commit it was given on, and WriteAccess, whether the reviewer can write to Repo. A
// read that asks for the writers' reviews alone (latestOpinionatedReviews(writersOnly: true)) is
// answered only the reviews with WriteAccess, and a read that does not ask is answered every one,
// as GitHub answers them: GitHub counts no approval of an account that cannot write. ID and
// SubmittedAt are the review's id and time, the fake's own where zero; Approve gives them the ones
// its event carries, so the event and the read are of one review. Dismissed is a review dismissed
// since.
type Review struct {
	Reviewer, Commit string
	WriteAccess      bool
	State            string
	ID               int64
	SubmittedAt      time.Time
	Dismissed        bool
}

// PullStack is the GitHub stack a pull request is in, as the fake answers it: its number and its
// trunk.
type PullStack struct {
	Number int
	Trunk  string
}

// Pull is one pull request as the fake GitHub answers the reconcile's reads of it. Cross is whether
// its head branch is a fork's, Draft whether it is a draft, Stack its GitHub stack (nil for none),
// Approvals its reviewers' latest opinions, one per reviewer, and Mergeable GitHub's mergeable
// answer (MERGEABLE, CONFLICTING or UNKNOWN; "" answers none, as before GitHub computes one).
// MoreReviewPages leaves the reviews incomplete by answering no pull request for their next page.
// Body and Commits, the messages of its commits in order, are what the REST reads of it answer
// (ServePullReads): the commit list names Head as its last commit's SHA, as GitHub's list of the
// pull request's current head does, and answers CommitsStatus instead where that is not zero.
// HeadRepoDeleted answers its head repository as null, as GitHub answers a pull request whose fork
// was deleted.
// UpdatedAt and LastEditedAt are GitHub's updatedAt, its last change of any kind, and
// lastEditedAt, the last edit of its body, which the list read answers where they are not zero;
// the REST read answers UpdatedAt as updated_at, and 2026-01-01T00:00:00Z where it is zero.
type Pull struct {
	Number                              int
	Head, HeadRef, BaseRef, Title, Body string
	Commits                             []string
	Labels                              []string
	Cross, Queued, Draft                bool
	Stack                               *PullStack
	Approvals                           []Review
	MoreReviewPages                     bool
	Mergeable                           string
	ReviewDecision                      string
	ChangedFiles                        *int
	UpdatedAt, LastEditedAt             time.Time
	HeadRepoDeleted                     bool
	CommitsStatus                       int
}

// PostedCheckRun is one create (POST) or patch (PATCH) of a check run the fake GitHub took, and
// the token it carried. ExternalID is the external_id a create sent, which GitHub lists with the
// run.
type PostedCheckRun struct {
	Method                                              string
	Name, Status                                        string
	ID                                                  int64
	Head, Conclusion, Title, Summary, Token, ExternalID string
	CompletedAt                                         time.Time
}

// GitHub is the harness's fake GitHub: the App's installation and token mint, the reconcile's
// queue, open pull request list, direct and rules reads, and the check runs the evaluator posts.
// It also answers a search of approved open pull requests, for a negative control whose
// reconcile searches.
type GitHub struct {
	t                                              *testing.T
	mu                                             sync.Mutex
	pulls                                          map[int]Pull
	branch, base                                   string
	comparison                                     string
	private                                        bool
	checks                                         string
	nextRun                                        int64
	runs                                           map[int64]string
	runApps                                        map[int64]int64
	runReadStatus                                  int
	runReads                                       int
	appReadStatus                                  int
	posted                                         []PostedCheckRun
	failMethod                                     string
	failStatus                                     int
	failCount                                      int
	failBody                                       string
	writers                                        map[string]bool
	scopedRepos                                    []string
	attempts                                       int
	minted                                         map[string]bool
	servePulls                                     bool
	pullReads                                      []PullRead
	pullGates                                      map[int]chan struct{}
	refusedPullState                               map[int]bool
	queueFailures                                  int
	queuePullsHidden, staleSearch                  bool
	checkCreateFault                               *CheckCreateFault
	publicationReads                               int
	publicationReadStatus, publicationReadFailures int
	publicationAppReads                            int
	checkMintRepo                                  string
	checkMintStatus, checkMintFailures             int
	checkMintRetryAfter                            time.Duration
	checkMints                                     map[string]int
	tokenNow                                       func() time.Time
	installations                                  map[string]int64

	requiredChecks    []string
	requiredCheckApps map[string][]int64
	headRollups       map[string][]mergewindow.GitHubCheckEvidence
	mergeRollups      map[[2]string][]mergewindow.GitHubCheckEvidence
	reviewDue         map[int]bool
	codeOwnerReview   bool
	counter           *githubtest.Counter
	graphQLQueries    []string

	rulesReads, rulesNotModified   int
	rulesFailures, rulesFailStatus int
	duringRulesRead                func()
}

// RulesReads counts the reads of the rules of a default branch (main in Repo, other names in the
// tests that configure other repositories), and of them those GitHub answered 304 Not Modified to a
// matching If-None-Match. Every branch has the same rules.
func (g *GitHub) RulesReads() (reads, notModified int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.rulesReads, g.rulesNotModified
}

// FailRulesReads makes the next n reads of the rules of a default branch answer status.
func (g *GitHub) FailRulesReads(n, status int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.rulesFailures, g.rulesFailStatus = n, status
}

// DuringRulesRead runs f once, during the next read of the rules of a default branch, before
// GitHub answers it: what f changes, the read answers.
func (g *GitHub) DuringRulesRead(f func()) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.duringRulesRead = f
}

// ChangeRequiredChecks changes the checks the rules of main require, as a ruleset's change on GitHub
// does: no recorded read and no observation of a pull request changes with it.
func (g *GitHub) ChangeRequiredChecks(names ...string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.requiredChecks = slices.Clone(names)
}

func (g *GitHub) GraphQLQueries() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.graphQLQueries)
}

// CheckMints counts every Checks write mint requested for repo, including refused mints.
func (g *GitHub) CheckMints(repo string) int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.checkMints[repo]
}

// SetInstallation makes id the App's installation on every repository of owner, as GitHub's
// installation lookup of a repository answers it, where every owner's is installation 1 at the
// start: the tokens of owner's repositories are then minted on, and scoped to, id.
func (g *GitHub) SetInstallation(owner string, id int64) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.installations == nil {
		g.installations = map[string]int64{}
	}
	g.installations[owner] = id
}

// FailQueueReads makes the next n reads of the merge queue answer a GraphQL error and no data, as
// GitHub answers a query it could not run.
func (g *GitHub) FailQueueReads(n int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.queueFailures = n
}

// HideQueuePulls makes each queue read answer every entry without a pull request, as GitHub
// does when the token cannot see the pull request: the read is incomplete, not refused.
func (g *GitHub) HideQueuePulls() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.queuePullsHidden = true
}

// StaleSearch makes each later search of approved open pull requests answer no pull request at
// all, as a search index that trails every approval does. The reconcile reads the list of open
// pull requests, which this leaves as it is, so only a reconcile that searches misses them.
func (g *GitHub) StaleSearch() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.staleSearch = true
}

// SetPull makes p the pull request the fake answers by p.Number.
func (g *GitHub) SetPull(p Pull) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.pulls[p.Number] = p
}

func (g *GitHub) update(n int, change func(*Pull)) {
	g.mu.Lock()
	defer g.mu.Unlock()
	p := g.pulls[n]
	p.Number = n
	change(&p)
	g.pulls[n] = p
}

// SetChecksPermission is the access to Checks each token the fake mints holds ("write" at the
// start; "" for none).
func (g *GitHub) SetChecksPermission(access string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.checks = access
}

// RefuseWrites makes the next count writes of method fail after reaching GitHub.
func (g *GitHub) RefuseWrites(method string, status, count int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.failMethod, g.failStatus, g.failCount, g.failBody = method, status, count, ""
}

// RefuseWritesWithBody makes the next count writes return the given response body.
func (g *GitHub) RefuseWritesWithBody(method string, status, count int, body string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.failMethod, g.failStatus, g.failCount, g.failBody = method, status, count, body
}

// SetRunApp changes the creating App reported for a run.
func (g *GitHub) SetRunApp(id, appID int64) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.runApps == nil {
		g.runApps = make(map[int64]int64)
	}
	g.runApps[id] = appID
}

// RefuseRunRead makes subsequent single-run reads return status; zero restores reads.
func (g *GitHub) RefuseRunRead(status int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.runReadStatus = status
}

// RefuseAppRead makes subsequent App identity reads return status; zero restores reads.
func (g *GitHub) RefuseAppRead(status int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.appReadStatus = status
}

// RunReads returns the number of single-run reads.
func (g *GitHub) RunReads() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.runReads
}

func (g *GitHub) runApp(id int64) int64 {
	if appID, ok := g.runApps[id]; ok {
		return appID
	}
	return 1
}

// RefusePublicationReads refuses only the next count check-run observations, not writes or
// the queue/fact reads that justify a hold.
func (g *GitHub) RefusePublicationReads(status, count int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.publicationReadStatus, g.publicationReadFailures = status, count
}

// RefuseCheckMints makes the next count mints of a Checks write token for repo answer status,
// after reaching GitHub.
func (g *GitHub) RefuseCheckMints(repo string, status, count int) {
	g.RefuseCheckMintsAfter(repo, status, 0, count)
}

// RefuseCheckMintsAfter is RefuseCheckMints with a Retry-After of wait, in whole seconds, on each
// refusal, the wait GitHub names for a rate-limited request; none where wait is zero.
func (g *GitHub) RefuseCheckMintsAfter(repo string, status int, wait time.Duration, count int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.checkMintRepo, g.checkMintStatus, g.checkMintRetryAfter, g.checkMintFailures = repo, status, wait, count
}

// DateTokensOn has the fake end each token it mints an hour after now, such as a test's fake
// clock, in place of an hour after the wall clock.
func (g *GitHub) DateTokensOn(now func() time.Time) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.tokenNow = now
}

func (g *GitHub) installationAnswer(id int64) map[string]any {
	return map[string]any{"id": id, "app_slug": "merge-window-test", "permissions": map[string]string{"contents": "read", "metadata": "read", "pull_requests": "read", "checks": g.checks}}
}

// Attempts counts writes received, including refused writes.
func (g *GitHub) Attempts() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.attempts
}

// CheckCreateFault interrupts one matching create at the HTTP boundary. Before runs after the
// request arrives but before GitHub accepts it; After runs after acceptance but before its answer.
// Neither holds the fake's mutex. LoseResponse accepts the run but returns an unreadable answer.
// Status, where it is not zero, accepts the run and answers that status in place of 201, as a hop
// in front of GitHub can answer a request GitHub took.
type CheckCreateFault struct {
	Head, Conclusion string
	Before, After    func()
	LoseResponse     bool
	Status           int
}

func (g *GitHub) FaultNextCheckCreate(fault CheckCreateFault) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.checkCreateFault = &fault
}

// LatestCheckRun reads the highest accepted create id at head, including later output patches.
// This is a conservative acceptance-order probe, not a claim about hosted required-check order.
func (g *GitHub) LatestCheckRun(head string) (PostedCheckRun, bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.latestCheckRun(head)
}

// PublicationRequests includes the App lookup as well as every filtered/history page.
func (g *GitHub) PublicationRequests() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.publicationReads + g.publicationAppReads
}

func (g *GitHub) PublicationReads() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.publicationReads
}

func (g *GitHub) latestCheckRun(head string) (PostedCheckRun, bool) {
	var latest PostedCheckRun
	for _, p := range g.posted {
		if p.Head != head {
			continue
		}
		if p.Method == http.MethodPost && p.ID > latest.ID {
			latest = p
		} else if p.Method == http.MethodPatch && p.ID == latest.ID {
			latest.Title, latest.Summary = p.Title, p.Summary
			if p.Conclusion != "" {
				latest.Conclusion = p.Conclusion
			}
		}
	}
	return latest, latest.ID != 0
}

// PullRead is one REST read of a pull request the fake was asked (GET /repos/o/r/pulls/...): its
// path and the token it carried.
type PullRead struct{ Path, Token string }

// ServePullReads makes the fake answer the REST read of each pull request it holds, and of its
// commits, as GitHub does, where it answers 404 otherwise: the one read of a pull request
// Dispatch's attribution makes (delivery.Attributor.RefreshPullRequestHead). The pull request is
// open at the head it holds, its head repository Repo unless it is a fork's, its title Title, its
// body Body and its commits' messages Commits, with GitHub's ids, as GitHub always answers them:
// its own (PullRequestID) and its base repository's, Repo's (RepositoryID). A number the fake does
// not hold is 404.
func (g *GitHub) ServePullReads() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.servePulls = true
}

// Edit changes pull request n as the fake answers it, as a change on GitHub that sends no event.
func (g *GitHub) Edit(n int, change func(*Pull)) { g.update(n, change) }

// RefusePullState makes GitHub refuse the GraphQL state of pull request n until cleared.
func (g *GitHub) RefusePullState(n int, refuse bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.refusedPullState == nil {
		g.refusedPullState = make(map[int]bool)
	}
	g.refusedPullState[n] = refuse
}

// HoldPullReads holds each REST read of pull request n, once the fake has recorded it
// (PullReads), until release is called or the read's request ends.
func (g *GitHub) HoldPullReads(n int) (release func()) {
	gate := make(chan struct{})
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.pullGates == nil {
		g.pullGates = map[int]chan struct{}{}
	}
	g.pullGates[n] = gate
	return sync.OnceFunc(func() { close(gate) })
}

// PullReads is every REST read of a pull request the fake was asked, in order, a held one from the
// moment it arrived.
func (g *GitHub) PullReads() []PullRead {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.pullReads)
}

// Minted is whether token is an installation token the fake minted.
func (g *GitHub) Minted(token string) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.minted[token]
}

func (g *GitHub) recordPullRead(r *http.Request) {
	number, _, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/repos/"+Repo+"/pulls/"), "/")
	n, _ := strconv.Atoi(number)
	g.mu.Lock()
	g.pullReads = append(g.pullReads, PullRead{Path: r.URL.Path, Token: strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")})
	gate := g.pullGates[n]
	g.mu.Unlock()
	if gate != nil {
		select {
		case <-gate:
		case <-r.Context().Done():
		}
	}
}

// compareAnswer serves GitHub's comparison of a base and a head
// (GET /repos/o/r/compare/{base}...{head}), which the attribution reads to learn a head's own
// commits where the pull request's numbered list proves another head or none (an empty list
// included). It answers the commits of the pull request whose head is the comparison's head.
// It takes no lock: serve holds g.mu across its whole switch, so a route that locks again
// deadlocks the request rather than failing it, and every answer it calls, pullAnswer among them,
// reads the fake's state under that one lock.
func (g *GitHub) compareAnswer(w http.ResponseWriter, path string) {
	spec := strings.TrimPrefix(path, "/repos/"+Repo+"/compare/")
	_, head, found := strings.Cut(spec, "...")
	if !found {
		g.encode(w, http.StatusNotFound, map[string]any{"message": "Not Found"})
		return
	}
	if unescaped, err := url.PathUnescape(head); err == nil {
		head = unescaped
	}
	var messages []string
	for _, p := range g.pulls {
		if p.Head == head {
			messages = p.Commits
			break
		}
	}
	commits := make([]any, len(messages))
	for i, message := range messages {
		sha := fmt.Sprintf("%040x", i+1)
		if i == len(messages)-1 {
			sha = head
		}
		commits[i] = map[string]any{"sha": sha, "commit": map[string]any{"message": message, "author": map[string]any{"date": "2026-01-01T00:00:00Z"}}}
	}
	g.encode(w, http.StatusOK, map[string]any{"status": g.comparison, "total_commits": len(commits), "commits": commits})
}

func (g *GitHub) pullAnswer(w http.ResponseWriter, path string) {
	number, tail, _ := strings.Cut(strings.TrimPrefix(path, "/repos/"+Repo+"/pulls/"), "/")
	n, err := strconv.Atoi(number)
	p, held := g.pulls[n]
	switch {
	case !g.servePulls || err != nil || !held || (tail != "" && tail != "commits"):
		g.encode(w, http.StatusNotFound, map[string]any{"message": "Not Found"})
	case tail == "commits" && p.CommitsStatus != 0:
		g.encode(w, p.CommitsStatus, map[string]any{"message": http.StatusText(p.CommitsStatus)})
	case tail == "commits":
		commits := make([]any, len(p.Commits))
		for i, message := range p.Commits {
			sha := fmt.Sprintf("%040x", i+1)
			if i == len(p.Commits)-1 {
				sha = p.Head
			}
			commits[i] = map[string]any{"sha": sha, "commit": map[string]any{"message": message, "author": map[string]any{"date": "2026-01-01T00:00:00Z"}}}
		}
		g.encode(w, http.StatusOK, commits)
	default:
		var headRepo any = map[string]any{"full_name": Repo}
		if p.Cross {
			headRepo = map[string]any{"full_name": "fork/r"}
		}
		if p.HeadRepoDeleted {
			headRepo = nil
		}
		var changed int
		if p.ChangedFiles != nil {
			changed = *p.ChangedFiles
		}
		updated := "2026-01-01T00:00:00Z"
		if !p.UpdatedAt.IsZero() {
			updated = p.UpdatedAt.UTC().Format(time.RFC3339)
		}
		g.encode(w, http.StatusOK, map[string]any{
			"id": PullRequestID(n), "number": n, "title": p.Title, "body": p.Body, "html_url": fmt.Sprintf("https://github.com/%s/pull/%d", Repo, n),
			"state": "open", "merged": false, "updated_at": updated,
			"changed_files": changed,
			"head":          map[string]any{"ref": p.HeadRef, "sha": p.Head, "repo": headRepo},
			"base":          map[string]any{"ref": p.BaseRef, "repo": map[string]any{"id": RepositoryID, "full_name": Repo}},
		})
	}
}

// CIRecords is the harness's fake of Dispatch's CI record (cievents.HeadsReader). A head has no
// record until Failed, Running, Queued, Lacks or Add gives it one; Absent and Refuse can override
// that record. Each run Failed, Running, Queued and Lacks give is GitHub Actions', in one check
// suite.
type CIRecords struct {
	mu       sync.Mutex
	heads    map[string]cievents.Head
	nextRun  int64
	absent   map[string]bool
	refused  map[string]bool
	observed *GitHub
}

// Replace gives head the record as it is, a record present again at a generation one past the
// last, and GitHub's check rollup at head the same runs and commit statuses.
func (c *CIRecords) Replace(head string, record cievents.Head) {
	c.mu.Lock()
	defer c.mu.Unlock()
	record.Generation = c.heads[head].Generation + 1
	record.Known = true
	c.heads[head], c.absent[head], c.refused[head] = record, false, false
	c.publishRollup(head, record.Runs, record.Statuses)
}

// Failed gives head's record the failed checks names, a record present again. Every other check
// the record holds passed, ci-ok, the check the harness's repository requires, among them, so a
// head's record holds a passing run of each required check unless names fails it.
func (c *CIRecords) Failed(head string, names ...string) {
	c.give(head, "ci-ok", names, func(run *cievidence.CheckRun) { run.Conclusion = cievidence.ConclusionFailure })
}

// Running gives head's record the checks names still running, each a run with no conclusion yet,
// a record present again. Every other check the record holds passed, as Failed leaves them.
func (c *CIRecords) Running(head string, names ...string) {
	c.give(head, "ci-ok", names, func(run *cievidence.CheckRun) { run.Status, run.Conclusion = cievidence.RunInProgress, "" })
}

// Queued gives head's record the checks names queued, each a run that has not started, a record
// present again. Every other check the record holds passed, as Failed leaves them.
func (c *CIRecords) Queued(head string, names ...string) {
	c.give(head, "ci-ok", names, func(run *cievidence.CheckRun) { run.Status, run.Conclusion = cievidence.RunQueued, "" })
}

// Lacks gives head's record no run of the checks names, a record present again that holds a
// passing run of lint. Every other check the record holds passed, as Failed leaves them.
func (c *CIRecords) Lacks(head string, names ...string) {
	c.give(head, "lint", names, nil)
}

// Add adds runs, as they are, to head's record beside the runs it holds, a record present again, at
// a generation one past the last: runs of another App, such as the approval check's run by its App
// or a run of the window's own check, which Failed, Running and Lacks give none of. A later Failed,
// Running or Lacks passes them as it passes every run the record holds.
func (c *CIRecords) Add(head string, runs ...cievidence.CheckRun) {
	c.mu.Lock()
	defer c.mu.Unlock()
	record := c.heads[head]
	record.Runs = append(slices.Clone(record.Runs), runs...)
	record.Known = true
	record.Generation++
	c.heads[head], c.absent[head], c.refused[head] = record, false, false
	c.publishRollup(head, record.Runs, record.Statuses)
}

func (c *CIRecords) give(head, always string, names []string, named func(*cievidence.CheckRun)) {
	c.mu.Lock()
	defer c.mu.Unlock()
	record := c.heads[head]
	for _, name := range append([]string{always}, names...) {
		if !slices.ContainsFunc(record.Runs, func(run cievidence.CheckRun) bool { return run.Name == name }) {
			c.nextRun++
			record.Runs = append(record.Runs, cievidence.CheckRun{ID: c.nextRun, Name: name, AppID: 15368, AppSlug: "github-actions",
				CheckSuiteID: 1, URL: fmt.Sprintf("https://github.com/%s/runs/%d", Repo, c.nextRun), StartedAt: contracts.CIOKEvidenceEnd.Add(-time.Hour)})
		}
	}
	runs := make([]cievidence.CheckRun, 0, len(record.Runs))
	for _, run := range record.Runs {
		run.Status, run.Conclusion = cievidence.RunCompleted, cievidence.ConclusionSuccess
		if slices.Contains(names, run.Name) {
			if named == nil {
				continue
			}
			named(&run)
		}
		runs = append(runs, run)
	}
	record.Runs, record.Known = runs, true
	record.Generation++
	c.heads[head], c.absent[head], c.refused[head] = record, false, false
	c.publishRollup(head, runs, record.Statuses)
}

func (c *CIRecords) publishRollup(head string, runs []cievidence.CheckRun, statuses []cievidence.Status) {
	if c.observed == nil {
		return
	}
	checks := make([]mergewindow.GitHubCheckEvidence, 0, len(runs)+len(statuses))
	for _, run := range runs {
		checks = append(checks, mergewindow.GitHubCheckEvidence{Name: run.Name, App: run.AppID,
			Run: run.ID, State: strings.ToUpper(string(run.Status)), Conclusion: strings.ToUpper(string(run.Conclusion))})
	}
	for _, status := range statuses {
		checks = append(checks, mergewindow.GitHubCheckEvidence{Name: status.Context, State: strings.ToUpper(string(status.State)), At: status.CreatedAt})
	}
	c.observed.SetHeadRollup(head, checks...)
}

// Absent makes head's record absent, as before any CI event of it reached Dispatch.
func (c *CIRecords) Absent(head string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.absent[head], c.refused[head] = true, false
}

// Refuse makes every read of head's record fail.
func (c *CIRecords) Refuse(head string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.refused[head] = true
}

// Read answers head's record as cievents.StoreReader does.
func (c *CIRecords) Read(_ context.Context, _, sha string) (cievents.Head, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.read(sha)
}

// ReadHeads answers the record of each of refs, in their order, as Read does, all from one view of
// the records, as cievents.StoreReader reads them in one snapshot. Where the read of any head fails,
// it answers no head and that failure, as a failed statement of the store's leaves every head unread.
func (c *CIRecords) ReadHeads(_ context.Context, refs []cievents.HeadRef) ([]cievents.Head, error) {
	if len(refs) == 0 {
		return nil, nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	heads := make([]cievents.Head, len(refs))
	for i, ref := range refs {
		head, err := c.read(ref.SHA)
		if err != nil {
			return nil, err
		}
		heads[i] = head
	}
	return heads, nil
}

func (c *CIRecords) read(sha string) (cievents.Head, error) {
	switch {
	case c.refused[sha]:
		return cievents.Head{}, fmt.Errorf("the CI record of %s cannot be read", sha)
	case c.absent[sha]:
		return cievents.Head{}, nil
	}
	record := c.heads[sha]
	record.Runs = slices.Clone(record.Runs)
	return record, nil
}

type headRow struct {
	head, headRef, baseRef, issue string
	headRepo                      string
	reviewID                      int
	draft                         bool
}

// Harness is the merge window end to end over a test database: the intake's record of events
// (Deliver), the reconcile (Reconcile), the evaluator (Pass) with a real conflict worker over the
// origin fixture, and a fake GitHub that records what the evaluator posts (Posted). Attributor is
// the one the evaluator loads its snapshots by, and, with ReadsHeads, the one the reconcile writes
// head rows by.
type Harness struct {
	t          *testing.T
	Store      *store.Store
	Origin     *Origin
	GitHub     *GitHub
	CI         *CIRecords
	Clock      *clocktest.Fake
	Evaluator  *mergewindow.Evaluator
	Attributor *delivery.Attributor
	client     *githubapp.Client
	work       string
	mu         sync.Mutex
	heads      map[int]*headRow
	reviews    int
	Counter    *githubtest.Counter
	// Rules is the reader of the rules of main that the evaluator reads at each decision and the
	// reconcile's readiness reads share (delivery.NewBranchRulesReader), on the harness's clock.
	Rules        *delivery.BranchRulesReader
	reader       cievents.Reader
	readsOnClock bool
	readsHeads   bool
	mergeBot     bool
}

// Option configures a Harness NewHarness builds.
type Option func(*Harness)

// CountGitHub serves the fake GitHub through a githubtest.Counter, Harness.Counter, by which every
// client of the harness reaches it, so a test counts the reads of GitHub the window makes by kind.
func CountGitHub() Option {
	return func(h *Harness) {
		h.GitHub.counter = githubtest.NewCounter(h.t, githubtest.Spec{Handle: h.GitHub.serve})
		h.Counter = h.GitHub.counter
	}
}

// WithCIReader has the reconcile (Reconcile, Refresh) read Dispatch's CI record through reader in
// place of CIRecords, such as the record a database holds (cievents.StoreReader).
func WithCIReader(reader cievents.Reader) Option {
	return func(h *Harness) { h.reader = reader }
}

func (h *Harness) ReadOnClock() { h.readsOnClock = true }

// ReadsHeads has the reconcile write the head rows it reads through Attributor, which serves
// Repo's merge window (WindowReconcile.WithHeads, Attributor.WithMergeWindow), as Dispatch's
// reconcile does. With mergeBot, Repo is a repository whose merge bot is on, as Dispatch configures
// one: Attributor stores its pull requests' body claims (Attributor.WithMergeBotClaims), the
// reconcile reads every open pull request (WindowReconcile.WithEveryPullRequest), and the evaluator
// judges each by its claim (Attributor.LoadEveryWindowSnapshot, Evaluator.ClaimRepos).
func ReadsHeads(mergeBot bool) Option {
	return func(h *Harness) { h.readsHeads, h.mergeBot = true, mergeBot }
}

// NewPublicationGitHub serves check writes without setting up a conflict-worker repository, and
// answers a client of it with options.
func NewPublicationGitHub(t *testing.T, options ...githubapp.Option) (*GitHub, *githubapp.Client) {
	t.Helper()
	gh := &GitHub{t: t, checks: "write", nextRun: 1000, runs: map[int64]string{}}
	return gh, appClient(t, gh, options...)
}

// NewHarness seeds the caller's migrated test database with Repo at the origin's main, read
// just now and requiring ci-ok. It starts a conflict worker over the origin fixture and an
// evaluator for Repo on a held fake clock.
func NewHarness(t *testing.T, database *store.Store, options ...Option) *Harness {
	t.Helper()
	cieventstest.ServeForTest(t, database.Pool)
	origin := NewOrigin(t)
	worker := httptest.NewServer(conflicts.NewHandler(t.TempDir(), origin.URL(), 4))
	t.Cleanup(worker.Close)
	gh := &GitHub{t: t, pulls: map[int]Pull{}, branch: "main", base: origin.SHA("main"), checks: "write", nextRun: 1000, runs: map[int64]string{}, requiredChecks: []string{"ci-ok"},
		requiredCheckApps: map[string][]int64{"ci-ok": {RequiredCheckApp}, checknames.MergeWindowCheck: {1}},
		headRollups:       map[string][]mergewindow.GitHubCheckEvidence{},
		mergeRollups:      map[[2]string][]mergewindow.GitHubCheckEvidence{}, reviewDue: map[int]bool{}}
	h := &Harness{t: t, Store: database, Origin: origin, GitHub: gh, CI: &CIRecords{heads: map[string]cievents.Head{}, absent: map[string]bool{}, refused: map[string]bool{}, observed: gh},
		Clock: clocktest.Held(), heads: map[int]*headRow{}}
	h.reader = h.CI
	for _, option := range options {
		option(h)
	}
	h.client = appClient(t, gh)
	h.Attributor = delivery.NewAttributor()
	load := h.Attributor.LoadWindowSnapshot
	var claimRepos []string
	if h.readsHeads {
		h.Attributor.WithMergeWindow([]string{Repo})
	}
	if h.mergeBot {
		h.Attributor.WithMergeBotClaims([]string{Repo})
		load, claimRepos = h.Attributor.LoadEveryWindowSnapshot, []string{Repo}
	}
	h.Rules = delivery.NewBranchRulesReader(h.client, h.Clock)
	h.Evaluator = &mergewindow.Evaluator{
		Pool: database.Pool, GitHub: h.client, Worker: conflicts.NewClient(worker.URL, worker.Client()), Repos: []string{Repo}, Clock: h.Clock,
		Rules:      h.Rules,
		ClaimRepos: claimRepos,
		Load: func(ctx context.Context, repo string, now time.Time) (mergewindow.Snapshot, error) {
			s, err := load(ctx, database.Pool, repo, now)
			s.Producer = mergewindow.AdmissionProducer{App: 1, Check: checknames.MergeWindowCheck}
			return s, err
		},
	}
	h.Exec(`insert into merge_window_repositories (repo, followed_branch, followed_commit, required_checks, read_at) values ($1, 'main', $2, $3, now())`, Repo, origin.SHA("main"), gh.requiredChecks)
	h.RecordDefaultBranch("main")
	h.ReadGitHubSweep()
	return h
}

// Exec runs statement on the harness's database, failing the test on an error, and answers its
// command tag.
func (h *Harness) Exec(statement string, args ...any) pgconn.CommandTag {
	h.t.Helper()
	tag, err := h.Store.Pool.Exec(h.t.Context(), statement, args...)
	if err != nil {
		h.t.Fatalf("%s: %v", strings.TrimSpace(statement), err)
	}
	return tag
}

// RecordDefaultBranch makes branch the default branch that Dispatch knows, at the commit that the
// window followed so far.
func (h *Harness) RecordDefaultBranch(branch string) {
	h.t.Helper()
	if tag := h.Exec(`with followed as (
			update merge_window_repositories set followed_branch = $2, read_at = statement_timestamp() where repo = $1
			returning repo, followed_branch, followed_commit, read_at
		), named as (
			insert into repository_default_branches (repo, default_branch, read_at) select repo, followed_branch, read_at from followed
			on conflict (repo) do update set default_branch = excluded.default_branch, read_at = excluded.read_at
		)
		insert into workflow_task_readiness_base_tips (repo, base_ref, sha, observed_at) select repo, followed_branch, followed_commit, read_at from followed
		on conflict (repo, base_ref) do update set sha = excluded.sha, observed_at = excluded.observed_at, pushed_sha = null, pushed_at = null`,
		Repo, branch); tag.RowsAffected() != 1 {
		h.t.Fatalf("record %s as the default branch of %s: %s", branch, Repo, tag)
	}
}

// RecordBase makes commit the newest one of the default branch that Dispatch knows, with no push
// and no read of GitHub.
func (h *Harness) RecordBase(commit string) {
	h.t.Helper()
	if tag := h.Exec(`with followed as (
			update merge_window_repositories set followed_commit = $2, base_moved_at = statement_timestamp() where repo = $1
			returning repo, followed_branch, followed_commit, base_moved_at
		)
		insert into workflow_task_readiness_base_tips (repo, base_ref, sha, observed_at) select repo, followed_branch, followed_commit, base_moved_at from followed
		on conflict (repo, base_ref) do update set sha = excluded.sha, observed_at = excluded.observed_at, pushed_sha = null, pushed_at = null`,
		Repo, commit); tag.RowsAffected() != 1 {
		h.t.Fatalf("record %s as the newest commit of %s: %s", commit, Repo, tag)
	}
}

// RequireChecks sets the repository's required checks, in the recorded read and in the fake
// GitHub's rules answer, which each decision reads (Rules).
func (h *Harness) RequireChecks(names ...string) {
	h.t.Helper()
	names = append([]string{}, names...)
	h.GitHub.mu.Lock()
	h.GitHub.requiredChecks = names
	h.GitHub.mu.Unlock()
	h.Exec(`update merge_window_repositories set required_checks = $2 where repo = $1`, Repo, names)
	h.ReadGitHubSweep()
}

// PinChecks makes the fake GitHub's rules take each of names from app alone (GitHub.PinCheck), and
// records those rules in Repo's row, which a running holder's limit starts by, with no merge queue.
func (h *Harness) PinChecks(app int64, names ...string) {
	h.t.Helper()
	h.GitHub.mu.Lock()
	for _, name := range names {
		h.GitHub.requiredCheckApps[name] = []int64{app}
	}
	encoded, err := json.Marshal(h.GitHub.requiredCheckApps)
	h.GitHub.mu.Unlock()
	if err != nil {
		h.t.Fatal(err)
	}
	h.Exec(`update merge_window_repositories set required_check_apps = $2::jsonb, merge_queue = false where repo = $1`, Repo, string(encoded))
}

// RequireCodeOwnerReview makes the fake's rules require one approving review and a code owner's
// review. The test supplies GitHub's resulting decision; the fake does not derive it from paths.
func (h *Harness) RequireCodeOwnerReview() {
	h.t.Helper()
	h.GitHub.mu.Lock()
	defer h.GitHub.mu.Unlock()
	h.GitHub.codeOwnerReview, h.GitHub.servePulls = true, true
}

// Issue writes issue key of project, open, at priority (none for a negative priority) and board
// rank rank, as a new issue or over the one there. The window ranks it by that board rank, then
// its creation time, then its key; its priority orders nothing. A project Issue makes has Repo as
// its default repository, so the issue is one of Repo's, which a pull request's claim or key must
// name; a project the test made before keeps its own. Issue records RepositoryID for each project
// that names Repo (recordRepositoryID), as Dispatch records it when a project's default
// repository is written, so a pull request of Repo credits the issue.
func (h *Harness) Issue(key, project string, priority int, rank string) {
	h.t.Helper()
	number, err := strconv.Atoi(key[strings.LastIndex(key, "-")+1:])
	if err != nil {
		h.t.Fatalf("issue key %q has no number", key)
	}
	var stored *int
	if priority >= 0 {
		stored = &priority
	}
	h.Exec(`insert into projects (key, name, default_assignee, default_repo) values ($1, $1, 'alice', $2) on conflict do nothing`, project, Repo)
	h.Exec(`
		insert into issues (key, project_key, number, title, status, priority, created_by, rank)
		values ($1, $2, $3, $1, 'todo', $4, '{"kind":"system","id":"merge-window-test"}', $5)
		on conflict (key) do update set priority = excluded.priority, rank = excluded.rank`, key, project, number, stored, rank)
	h.recordRepositoryID()
}

// recordRepositoryID records RepositoryID, GitHub's id of Repo, for each project that names Repo
// as its default repository or as an issue's own, by the statement Dispatch records it with from
// GitHub's repository read (delivery's recordProjectRepositoryIDs): a recorded id never changes.
func (h *Harness) recordRepositoryID() {
	h.t.Helper()
	h.Exec(`insert into project_repository_ids (project, repo, repository_id)
		select n.project, lower($1), nullif($2::bigint, 0) from (select key from projects where lower(default_repo) = lower($1)
			union select project_key from issues where lower(repo) = lower($1)) n(project)
		on conflict (project, repo) do update set repository_id = excluded.repository_id
		where project_repository_ids.repository_id is null and excluded.repository_id is not null`, Repo, RepositoryID)
}

// SetPrivate makes Repo private, or public, as the fake answers the read of its queue and as the
// recorded read holds it, so a pass before the reconcile's next read judges it so too. A harness
// starts with Repo public.
func (h *Harness) SetPrivate(private bool) {
	h.t.Helper()
	h.GitHub.mu.Lock()
	h.GitHub.private = private
	h.GitHub.mu.Unlock()
	h.Exec(`update merge_window_repositories set private = $2 where repo = $1`, Repo, private)
}

// BlockedBy records issue as blocked by each of targets: each target is a start prerequisite of
// issue, and inherits its rank while both are unfinished.
func (h *Harness) BlockedBy(issue string, targets ...string) {
	h.t.Helper()
	h.Exec(`insert into issue_links (issue_key, kind, target_key) select $1, 'blocked_by', unnest($2::text[])`, issue, targets)
}

// Done closes issue key: a link to or from it lends no rank any more.
func (h *Harness) Done(key string) {
	h.t.Helper()
	h.Exec(`update issues set status = 'done', closed_at = now() where key = $1`, key)
}

// Dependents writes n open issues of project, <project>-1 to <project>-n, low on the board, each
// blocked by issue: issue's unfinished dependency closure holds them all, so with n past
// deliveryrank.MaxClosure the window reads no rank of issue. Production writes one issue in a
// statement, so these writes run without its statement_timeout, and with the triggers
// issues_embeddings_enqueue and search_coverage_issues_rows switched off. PostgreSQL refuses to
// switch a trigger while the transaction's inserts still owe task_progress_owe_issues, so the
// switches stand outside it.
func (h *Harness) Dependents(issue, project string, n int) {
	h.t.Helper()
	h.Exec(`insert into projects (key, name, default_assignee) values ($1, $1, 'alice') on conflict do nothing`, project)
	h.Exec(`alter table issues disable trigger issues_embeddings_enqueue, disable trigger search_coverage_issues_rows`)
	ctx := h.t.Context()
	if err := pgx.BeginFunc(ctx, h.Store.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `select set_config('statement_timeout', '0', true)`); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
			insert into issues (key, project_key, number, title, status, created_by, rank)
			select $1::text || '-' || n, $1::text, n, 'dependent ' || n, 'todo', '{"kind":"system","id":"merge-window-test"}', 'z' || lpad(n::text, 8, '0')
			from generate_series(1, $2::int) n`, project, n); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `
			insert into issue_links (issue_key, kind, target_key)
			select $1::text || '-' || n, 'blocked_by', $3::text from generate_series(1, $2::int) n`, project, n, issue)
		return err
	}); err != nil {
		h.t.Fatalf("write %d dependents of %s: %v", n, issue, err)
	}
	h.Exec(`alter table issues enable trigger issues_embeddings_enqueue, enable trigger search_coverage_issues_rows`)
}

// SettleRulesetWake moves each ruleset wake of Repo an hour back, past its settle margin
// (mergewindow.RulesSettle), as if the margin had passed: a readiness read and a record of the
// rules after it are then current.
func (h *Harness) SettleRulesetWake() {
	h.t.Helper()
	h.Exec(`update merge_window_readiness_policy_fences set recorded_at = recorded_at - interval '1 hour' where repo = $1`, Repo)
}

// Deliver records one envelope payload of Repo as the intake does: a pr payload first writes the
// pull request's head row (UpsertPullRequestHead) with GitHub's ids of it (RepositoryID,
// PullRequestID), as the listener's envelope of every pull request event carries them, linked to
// the issue its harness-only field issue_key names, a read that found none where that is ""; then
// the payload goes through delivery's RecordEnvelope.
func (h *Harness) Deliver(payload map[string]any) {
	h.t.Helper()
	ctx := h.t.Context()
	payload["repo"] = Repo
	if payload["kind"] == "pr" {
		number, _ := strconv.Atoi(fmt.Sprint(payload["number"]))
		head := delivery.PullRequestHead{
			Repo: Repo, Number: number, HeadSHA: fmt.Sprint(payload["head_sha"]), HeadRef: fmt.Sprint(payload["head_ref"]),
			BaseRef: fmt.Sprint(payload["base_ref"]), State: "open", Title: fmt.Sprint(payload["title"]),
			URL:              fmt.Sprintf("https://github.com/%s/pull/%d", Repo, number),
			PullRepositoryID: RepositoryID, PullRequestID: PullRequestID(number),
		}
		now := time.Now()
		head.CheckedAt, head.AttributionComplete = &now, true
		if key, _ := payload["issue_key"].(string); key != "" {
			head.IssueKey = &key
		}
		if err := delivery.UpsertPullRequestHead(ctx, h.Store.Pool, nil, head); err != nil {
			h.t.Fatalf("write the head row of #%d: %v", number, err)
		}
	}
	encoded, err := json.Marshal(payload)
	if err != nil {
		h.t.Fatal(err)
	}
	if _, err := h.forTest(h.windowReconcile()).RecordEnvelope(ctx, string(encoded)); err != nil {
		h.t.Fatalf("record %s: %v", encoded, err)
	}
}

func (h *Harness) pr(n int, action string) map[string]any {
	h.mu.Lock()
	defer h.mu.Unlock()
	row := h.heads[n]
	if row == nil {
		h.t.Fatalf("pull request #%d was never opened", n)
	}
	payload := map[string]any{"kind": "pr", "action": action, "number": strconv.Itoa(n), "head_sha": row.head, "head_ref": row.headRef,
		"base_ref": row.baseRef, "draft": strconv.FormatBool(row.draft), "issue_key": row.issue, "title": fmt.Sprintf("feat: pull request %d", n), "head_repo": row.headRepo}
	return payload
}

// Open delivers pull request n's opening at head, on branch headRef into baseRef, linked to
// issue ("" for a read that found none), from a branch of Repo.
func (h *Harness) Open(n int, issue, head, headRef, baseRef string) {
	h.t.Helper()
	h.OpenFrom(n, issue, head, headRef, baseRef, Repo)
}

// OpenLinked opens the pull request and stores the issue's exact external link to it.
func (h *Harness) OpenLinked(n int, issue, head, headRef, baseRef string) {
	h.t.Helper()
	h.Open(n, issue, head, headRef, baseRef)
	h.Exec(`insert into issue_external_links (issue_key, url, kind) values ($1, $2, 'url')`,
		issue, fmt.Sprintf("https://github.com/%s/pull/%d", Repo, n))
}

// OpenFrom is Open from a branch of headRepo, a fork where it is not Repo. The fake GitHub holds
// the pull request from then on, and answers isCrossRepository for it whatever the event said: an
// event that names no head repository leaves it unknown to Dispatch, never to GitHub.
func (h *Harness) OpenFrom(n int, issue, head, headRef, baseRef, headRepo string) {
	h.t.Helper()
	h.OpenOnGitHub(n, issue, head, headRef, baseRef, headRepo)
	h.Deliver(h.pr(n, "opened"))
	h.ReadGitHub(n)
}

// OpenOnGitHub gives the fake GitHub and later deliveries a pull request, leaving its opening
// for the caller to record. OpenFrom also writes the opening through intake.
func (h *Harness) OpenOnGitHub(n int, issue, head, headRef, baseRef, headRepo string) {
	h.mu.Lock()
	h.heads[n] = &headRow{head: head, headRef: headRef, baseRef: baseRef, issue: issue, headRepo: headRepo}
	h.mu.Unlock()
	h.GitHub.update(n, func(p *Pull) {
		p.Head, p.HeadRef, p.BaseRef, p.Cross = head, headRef, baseRef, headRepo != Repo
		p.ReviewDecision, p.Mergeable = "REVIEW_REQUIRED", mergewindow.MergeableYes
	})
}

// Push delivers a push of pull request n to head. GitHub takes a pushed pull request out of the
// merge queue, so a push of a queued one changes the fake's queue too and drives the refresh its
// event requests (refresh).
func (h *Harness) Push(n int, head string) {
	h.t.Helper()
	if h.PushUnread(n, head) {
		h.refresh()
	} else {
		h.ReadGitHub(n)
	}
}

// PushUnread is Push with no refresh: the queue move a push of a queued pull request makes waits
// for a read, as before the reconcile reads the queue the push wakes it for. It answers whether
// the pull request was queued.
func (h *Harness) PushUnread(n int, head string) bool {
	h.t.Helper()
	h.mu.Lock()
	h.heads[n].head = head
	h.mu.Unlock()
	var queued bool
	h.GitHub.update(n, func(p *Pull) { queued, p.Head, p.Queued = p.Queued, head, false })
	h.Deliver(h.pr(n, "synchronize"))
	return queued
}

// JournalPush writes the journal's row of a push of pull request n to head at at, and delivers
// nothing.
func (h *Harness) JournalPush(n int, head string, at time.Time) {
	h.t.Helper()
	h.Exec(`insert into merge_window_events (repo, number, head, kind, source, source_id, event_at, recorded_at)
		values ($1, $2, $3, 'push', 'github', $3, $4, clock_timestamp())`, Repo, n, head, at)
}

// Enqueue and Dequeue change the authoritative fake first, deliver the queue invalidation,
// then drive the same queue refresh the reconcile runner drives on its dedicated wake (refresh).
// Enqueue answers the head of the merge group the fake's queue reports for n (queueGroupHead).
func (h *Harness) Enqueue(n int) string {
	h.queue(n, true)
	return queueGroupHead(h.pr(n, "enqueued")["head_sha"].(string))
}
func (h *Harness) Dequeue(n int) { h.queue(n, false) }

func (h *Harness) queue(n int, queued bool) {
	h.t.Helper()
	if err := h.TryQueue(n, queued); err != nil {
		h.t.Fatalf("refresh the window's reads: %v", err)
	}
}

// TryQueue is Enqueue (queued) or Dequeue, answering the error of the refresh the move drives
// rather than failing the test, for a refresh whose read of the queue GitHub refuses.
func (h *Harness) TryQueue(n int, queued bool) error {
	h.t.Helper()
	h.MoveUnread(n, queued)
	return h.windowReconcile().Refresh(h.t.Context())
}

// MoveUnread is a move of pull request n into the merge queue (queued) or out of it that no read
// has answered yet: it changes the fake's queue and delivers the move, and drives no refresh, as
// before the reconcile reads the queue the move wakes it for. A move that delivers what the last
// read already found, a late delivery of an enqueue, is one too.
func (h *Harness) MoveUnread(n int, queued bool) {
	h.t.Helper()
	payload := h.pr(n, "enqueued")
	if !queued {
		payload["action"] = "dequeued"
	}
	head := payload["head_sha"].(string)
	h.GitHub.update(n, func(p *Pull) { p.Head, p.Queued = head, queued })
	h.Deliver(payload)
}

// Stack delivers the listener's read of pull request n's GitHub stack: stack number, with trunk.
// The fake GitHub answers the same stack.
func (h *Harness) Stack(n, number int, trunk string) {
	h.t.Helper()
	h.GitHub.update(n, func(p *Pull) { p.Stack = &PullStack{Number: number, Trunk: trunk} })
	payload := h.pr(n, "edited")
	payload["stack_read"], payload["stack_number"], payload["stack_base_ref"] = "true", strconv.Itoa(number), trunk
	h.Deliver(payload)
	h.ReadGitHub(n)
}

// Retarget changes a pull request's base and removes it from the fake GitHub queue.
// Dispatch can request a queue read when the edit changes a queued request's known base.
func (h *Harness) Retarget(n int, base string) {
	h.t.Helper()
	h.mu.Lock()
	h.heads[n].baseRef = base
	h.mu.Unlock()
	h.GitHub.update(n, func(p *Pull) { p.BaseRef, p.Queued = base, false })
	h.Deliver(h.pr(n, "edited"))
}

// Retitle delivers an edit of pull request n's title and labels.
func (h *Harness) Retitle(n int, title string, labels ...string) {
	h.t.Helper()
	payload := h.pr(n, "edited")
	payload["title"], payload["labels"] = title, labels
	h.Deliver(payload)
	h.GitHub.update(n, func(p *Pull) { p.Title, p.Labels = title, slices.Clone(labels) })
	h.ReadGitHub(n)
}

// Draft delivers pull request n's conversion to a draft (draft) or back to ready for review, as
// GitHub sends it, then reads the fake GitHub, which answers the same from then on.
func (h *Harness) Draft(n int, draft bool) {
	h.t.Helper()
	h.mu.Lock()
	h.heads[n].draft = draft
	h.mu.Unlock()
	h.GitHub.update(n, func(p *Pull) { p.Draft = draft })
	action := "ready_for_review"
	if draft {
		action = "converted_to_draft"
	}
	h.Deliver(h.pr(n, action))
	h.ReadGitHub(n)
}

// Approve delivers alice's review, then reads the fake GitHub's review decision.
// The event alone invalidates the previously observed decision.
func (h *Harness) Approve(n int, commit string) {
	h.t.Helper()
	h.ApproveAs(n, "alice", commit)
}

// ApproveAs is Approve by reviewer, an account that can write to Repo, in place of alice.
func (h *Harness) ApproveAs(n int, reviewer, commit string) {
	h.t.Helper()
	h.review(n, reviewer, commit, "APPROVED")
	h.refresh()
}

// RequestChanges is reviewer's request for changes of pull request n at commit, reviewer an
// account that can write to Repo, delivered as Approve delivers an approval: the fake GitHub holds
// it as reviewer's latest opinion first, then its event is delivered, then the refresh that event
// requests reads the writers' reviews.
func (h *Harness) RequestChanges(n int, reviewer, commit string) {
	h.t.Helper()
	h.review(n, reviewer, commit, "CHANGES_REQUESTED")
	h.refresh()
}

// ApproveUnread is Approve with no refresh: the fake GitHub holds the approval and its event is
// delivered, and the approval counts only once a refresh reads the writers' reviews (Refresh), as
// before the reconcile reads the reviews the event wakes it for.
func (h *Harness) ApproveUnread(n int, commit string) {
	h.t.Helper()
	h.review(n, "alice", commit, "APPROVED")
}

func (h *Harness) review(n int, reviewer, commit, state string) {
	h.t.Helper()
	h.mu.Lock()
	h.reviews++
	id := h.reviews
	h.heads[n].reviewID = id
	h.mu.Unlock()
	at := time.Now().UTC().Add(time.Duration(id) * time.Millisecond)
	h.GitHub.update(n, func(p *Pull) {
		others := slices.DeleteFunc(slices.Clone(p.Approvals), func(r Review) bool { return r.Reviewer == reviewer })
		p.Approvals = append(others, Review{Reviewer: reviewer, Commit: commit, WriteAccess: true, State: state, ID: int64(id), SubmittedAt: at})
		p.ReviewDecision = state
	})
	h.Deliver(map[string]any{"kind": "review", "action": "submitted", "number": strconv.Itoa(n), "author": reviewer, "review_id": strconv.Itoa(id),
		"state": strings.ToLower(state), "commit_id": commit, "head_sha": commit, "submitted_at": at.Format(time.RFC3339Nano)})
	h.GitHub.mu.Lock()
	h.GitHub.reviewDue[n] = true
	h.GitHub.mu.Unlock()
}

// Refresh is the reconcile's refresh (refresh) for a test that delivered events with no refresh
// (ApproveUnread, PushUnread, MoveUnread): one refresh reads what they all left due, as the
// reconcile's runner, which refreshes at most once each wake gap and keeps a wake that arrives
// during a refresh, reads together every approval the wakes before it left due.
func (h *Harness) Refresh() {
	h.t.Helper()
	h.refresh()
}

// Dismiss delivers the dismissal of pull request n's last review, which the fake GitHub holds as
// dismissed first. Its event revokes standing readiness.
func (h *Harness) Dismiss(n int) {
	h.t.Helper()
	h.mu.Lock()
	id := int64(h.heads[n].reviewID)
	h.mu.Unlock()
	h.dismiss(n, id, func(r Review) bool { return r.ID == id })
}

// DismissOf is Dismiss of reviewer's latest review of pull request n, whatever review came after it.
func (h *Harness) DismissOf(n int, reviewer string) {
	h.t.Helper()
	h.dismiss(n, 0, func(r Review) bool { return r.Reviewer == reviewer })
}

func (h *Harness) dismiss(n int, id int64, which func(Review) bool) {
	h.t.Helper()
	h.mu.Lock()
	head := h.heads[n].head
	h.mu.Unlock()
	reviewer := "alice"
	h.GitHub.update(n, func(p *Pull) {
		p.Approvals = slices.Clone(p.Approvals)
		for i := range p.Approvals {
			if which(p.Approvals[i]) {
				p.Approvals[i].Dismissed = true
				id, reviewer = p.Approvals[i].ID, p.Approvals[i].Reviewer
			}
		}
		p.ReviewDecision = "REVIEW_REQUIRED"
	})
	h.Deliver(map[string]any{"kind": "review", "action": "dismissed", "number": strconv.Itoa(n), "author": reviewer, "review_id": strconv.FormatInt(id, 10), "head_sha": head})
	h.ReadGitHub(n)
}

// Settle gives head's record failed, the failed checks of pull request n at head, every other
// check of it (CIRecords.Failed), ci-ok among them, passed, and records the window's view of it as
// the CI intake does after the batch that changed it (SettleAsRecorded).
func (h *Harness) Settle(n int, head string, failed ...string) {
	h.t.Helper()
	h.CI.Failed(head, failed...)
	h.SettleAsRecorded(n, head)
}

// SettleAsRecorded records the window's view of head's record as it stands, which
// CIRecords.Running or CIRecords.Lacks gives it, for each open pull request whose head it is, pull
// request n among them, as the CI intake records it after a batch that changed that record
// (delivery.CIWindow.RecordHead).
func (h *Harness) SettleAsRecorded(n int, head string) {
	h.t.Helper()
	window := delivery.CIWindow{Repos: []string{Repo}}
	ctx := h.t.Context()
	if h.readsOnClock {
		ctx = h.forTest(h.windowReconcile()).ReadAt(ctx)
	}
	if err := window.RecordHead(ctx, h.Store.Pool, h.CI, Repo, head); err != nil {
		h.t.Fatalf("record the window's view of #%d at %s: %v", n, head, err)
	}
	h.refreshReadiness(n, head)
}

// RecordChecks writes view as the window's checks of pull request n at head, read, as the CI intake
// writes a view it took (delivery.CIWindow.RecordHead), for a view the fake record cannot give,
// such as one with commit statuses merged into it (cievents.WindowChecks.MergeStatuses).
func (h *Harness) RecordChecks(n int, head string, view cievents.WindowChecks) {
	h.t.Helper()
	encoded, err := json.Marshal(view)
	if err != nil {
		h.t.Fatal(err)
	}
	failed := slices.Sorted(maps.Keys(view.Failed))
	if failed == nil {
		failed = []string{}
	}
	h.Exec(`
		insert into pull_request_event_window_checks (repo, number, head_sha, settlement, failed_checks)
		select $1, $2, $3, jsonb_set($4::jsonb, '{evidence}', to_jsonb(stamp)), $5
		from ci_window_evidence_stamp($1, $3) stamp
		on conflict (repo, number, head_sha) do update set settlement = excluded.settlement, failed_checks = excluded.failed_checks,
			unread = false, updated_at = now()`, Repo, n, head, encoded, failed)
	h.refreshReadiness(n, head)
}

func (h *Harness) refreshReadiness(n int, head string) {
	h.GitHub.mu.Lock()
	current, reviewDue := h.GitHub.pulls[n].Head, h.GitHub.reviewDue[n]
	h.GitHub.mu.Unlock()
	if !reviewDue && current == head {
		h.ReadGitHub(n)
	}
}

// PushMain delivers a push of the default branch from before to after, which the fake GitHub's
// default branch holds first.
func (h *Harness) PushMain(before, after string) {
	h.t.Helper()
	h.PushBranch("main", before, after)
}

// PushBranch delivers a push of branch from before to after. Where branch is the fake GitHub's
// default branch, that branch holds after first.
func (h *Harness) PushBranch(branch, before, after string) {
	h.t.Helper()
	h.GitHub.mu.Lock()
	if branch == h.GitHub.branch {
		h.GitHub.base = after
	}
	h.GitHub.mu.Unlock()
	h.Deliver(map[string]any{"kind": "push", "ref": "refs/heads/" + branch, "before": before, "after": after})
}

// RenameDefaultBranch makes name the fake GitHub's default branch, at the same commit.
func (g *GitHub) RenameDefaultBranch(name string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.branch = name
}

// AnswerComparisons makes the fake GitHub give status, such as "behind", as the relation of any two
// commits it is asked to compare.
func (g *GitHub) AnswerComparisons(status string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.comparison = status
}

// MoveMain moves the head of the default branch that the fake GitHub answers to head and delivers
// no push. For a repository that the merge window does not read, Dispatch records no head of that
// branch from its pushes, so a test of one needs none.
func (h *Harness) MoveMain(head string) {
	h.t.Helper()
	h.GitHub.mu.Lock()
	h.GitHub.base = head
	h.GitHub.mu.Unlock()
}

// MergeGroup delivers the checks GitHub asks of a merge group at head.
func (h *Harness) MergeGroup(head string) {
	h.t.Helper()
	h.Deliver(map[string]any{"kind": "merge_group", "action": "checks_requested", "head_sha": head, "head_ref": "gh-readonly-queue/main/pr-1", "base_sha": h.Origin.SHA("main")})
}

// Work answers the harness's worktree of the origin, a clone with every named fixture commit and
// every commit Commit made before it, which Commit wrote into the origin alone; Commit makes each
// later commit in it too. It clones the worktree once on first use under h.mu.
func (h *Harness) Work() string {
	h.t.Helper()
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.work == "" {
		h.work = h.Origin.Clone(h.t)
	}
	return h.work
}

// Commit commits files, each path with its content, on parent in the origin, and answers its SHA.
// While the harness has no worktree, Commit writes the commit into the origin alone
// (commitOnOrigin), with no clone, under h.mu; a worktree Work makes, under h.mu too, clones the
// origin, so it holds every commit Commit made before it. Once a worktree exists, Commit also
// makes each commit in it (Origin.Commit).
func (h *Harness) Commit(parent, message string, files map[string]string) string {
	h.t.Helper()
	h.mu.Lock()
	if h.work == "" {
		defer h.mu.Unlock()
		return h.Origin.commitOnOrigin(h.t, parent, message, files)
	}
	h.mu.Unlock()
	return h.Origin.Commit(h.t, h.Work(), parent, message, files)
}

type testWindow interface {
	WithClock(clock.Clock) *delivery.WindowReconcile
	ReadAt(context.Context) context.Context
	RecordEnvelope(ctx context.Context, payload string) (bool, error)
	CaughtUp() *delivery.WindowReconcile
}

func (h *Harness) forTest(reconcile *delivery.WindowReconcile) testWindow {
	h.t.Helper()
	window, ok := any(reconcile).(testWindow)
	if !ok {
		h.t.Fatal("this harness calls methods that only a build with -tags testhooks has")
	}
	return window
}

// CaughtUp gives reconcile a feed whose events are all applied.
func (h *Harness) CaughtUp(reconcile *delivery.WindowReconcile) *delivery.WindowReconcile {
	h.t.Helper()
	return h.forTest(reconcile).CaughtUp()
}

func (h *Harness) windowReconcile() *delivery.WindowReconcile {
	reconcile := delivery.NewWindowReconcile(h.Store.Pool, h.client, h.reader, []string{Repo}, nil).WithBranchRules(h.Rules)
	if h.readsOnClock {
		h.forTest(reconcile).WithClock(h.Clock)
	}
	if h.readsHeads {
		reconcile.WithHeads(h.Attributor, nil)
	}
	if h.mergeBot {
		reconcile.WithEveryPullRequest([]string{Repo})
	}
	return reconcile
}

// TryReconcile is Reconcile answering the reconcile's error, for a pass a read GitHub refuses
// ends.
func (h *Harness) TryReconcile() error {
	h.t.Helper()
	if _, err := h.reconcile().Sweep(h.t.Context()); err != nil {
		return err
	}
	h.ReadGitHubSweep()
	return nil
}

// Reconcile runs one pass of the window reconcile of Repo against the fake GitHub and CIRecords.
func (h *Harness) Reconcile() {
	h.t.Helper()
	if err := h.TryReconcile(); err != nil {
		h.t.Fatalf("the window reconcile: %v", err)
	}
}

func (h *Harness) reconcile() *delivery.WindowReconcile {
	h.t.Helper()
	if _, err := h.Store.Pool.Exec(h.t.Context(), `update merge_window_repositories set complete_read_at = null where repo = $1`, Repo); err != nil {
		h.t.Fatalf("have %s owe a complete read: %v", Repo, err)
	}
	return h.CaughtUp(h.windowReconcile())
}

func (h *Harness) refresh() {
	h.t.Helper()
	if err := h.windowReconcile().Refresh(h.t.Context()); err != nil {
		h.t.Fatalf("refresh the window's reads: %v", err)
	}
	h.GitHub.mu.Lock()
	var due []int
	for n := range h.GitHub.reviewDue {
		due = append(due, n)
	}
	clear(h.GitHub.reviewDue)
	h.GitHub.mu.Unlock()
	slices.Sort(due)
	h.ReadGitHub(due...)
}

// Pass runs one pass of the evaluator and answers when it says the next is due.
func (h *Harness) Pass() time.Time {
	h.t.Helper()
	return h.Evaluator.PassUnder(h.t.Context(), h.Evaluator.Pool, 2*time.Second)
}

// Posted is every create and patch the fake GitHub took, in order.
func (h *Harness) Posted() []PostedCheckRun {
	return h.GitHub.Posted()
}

// LandLatePatch records a PATCH that GitHub applies after the caller lost its answer.
func (g *GitHub) LandLatePatch(run PostedCheckRun) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.posted = append(g.posted, run)
}

func (g *GitHub) Posted() []PostedCheckRun {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.posted)
}

func appClient(t *testing.T, gh *GitHub, options ...githubapp.Option) *githubapp.Client {
	return appClientWithID(t, gh, 1, options...)
}

func appClientWithID(t *testing.T, gh *GitHub, id int64, options ...githubapp.Option) *githubapp.Client {
	t.Helper()
	_, pemText := githubtest.Key(t)
	var base string
	if gh.counter != nil {
		base = gh.counter.URL()
	} else {
		base = githubtest.Server(t, githubtest.Spec{Handle: gh.serve})
	}
	client, err := githubapp.New(&auth.AppConfig{ID: id, ClientID: "Iv1.mergewindow", PEM: pemText}, base, options...)
	if err != nil || client == nil {
		t.Fatalf("the App client: %v", err)
	}
	return client
}

// GitHubClient is another process's client of the same fake App, with its own token cache.
func (h *Harness) GitHubClient(options ...githubapp.Option) *githubapp.Client {
	return appClient(h.t, h.GitHub, options...)
}

// GitHubClientWithID creates a client with the given configured numeric App ID.
func (h *Harness) GitHubClientWithID(id int64) *githubapp.Client {
	return appClientWithID(h.t, h.GitHub, id)
}

func (g *GitHub) serve(w http.ResponseWriter, r *http.Request) {
	path := r.URL.Path
	if r.Method == http.MethodGet && strings.HasPrefix(path, "/repos/"+Repo+"/pulls/") {
		g.recordPullRead(r)
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if strings.Contains(path, "/check-runs") && (r.Method == http.MethodPost || r.Method == http.MethodPatch) {
		g.attempts++
		token := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		writer, known := g.writers[token]
		if !known {
			g.t.Error("check write did not use a scoped Checks write token")
			g.encode(w, http.StatusForbidden, map[string]any{"message": "read-only token"})
			return
		}
		if !writer {
			g.encode(w, http.StatusUnauthorized, map[string]any{"message": "bad credentials"})
			return
		}
		if g.failCount > 0 && r.Method == g.failMethod {
			g.failCount--
			if g.failStatus == http.StatusUnauthorized {
				g.writers[token] = false
			}
			if g.failStatus == http.StatusNotFound && r.Method == http.MethodPatch {
				id, _ := strconv.ParseInt(path[strings.LastIndex(path, "/")+1:], 10, 64)
				delete(g.runs, id)
			}
			body := g.failBody
			if body == "" {
				body = `{"message":"injected check write refusal"}`
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(g.failStatus)
			_, _ = w.Write([]byte(body))
			return
		}
	}
	switch {
	case r.Method == http.MethodGet && path == "/app":
		g.publicationAppReads++
		if g.appReadStatus != 0 {
			g.encode(w, g.appReadStatus, map[string]any{"message": "App read failed"})
			return
		}
		g.encode(w, http.StatusOK, map[string]any{"id": 1, "slug": "merge-window-test"})
	case r.Method == http.MethodGet && strings.HasSuffix(path, "/check-runs") && strings.Contains(path, "/commits/"):
		g.publicationReads++
		filter := r.URL.Query().Get("filter")
		checkName := r.URL.Query().Get("check_name")
		if (checkName != checknames.MergeWindowCheck && checkName != checknames.DispatchVerificationCheck) || (filter != "latest" && filter != "all") || r.URL.Query().Get("per_page") != "100" {
			g.t.Errorf("unbounded or unfiltered check observation: %s", r.URL)
		}
		if g.publicationReadFailures > 0 {
			g.publicationReadFailures--
			g.encode(w, g.publicationReadStatus, map[string]any{"message": "injected publication read refusal"})
			return
		}
		_, suffix, _ := strings.Cut(path, "/commits/")
		head, _, _ := strings.Cut(suffix, "/")
		accepted := map[int64]PostedCheckRun{}
		var ids []int64
		for _, p := range g.posted {
			if p.Head != head || p.Name != checkName {
				continue
			}
			if appID := r.URL.Query().Get("app_id"); appID != "" && appID != strconv.FormatInt(g.runApp(p.ID), 10) {
				continue
			}
			if _, exists := g.runs[p.ID]; !exists {
				continue
			}
			if p.Method == http.MethodPost {
				accepted[p.ID] = p
				ids = append(ids, p.ID)
			} else {
				run := accepted[p.ID]
				run.Title, run.Summary = p.Title, p.Summary
				if p.Conclusion != "" {
					run.Conclusion = p.Conclusion
				}
				accepted[p.ID] = run
			}
		}
		if filter == "latest" && len(ids) > 0 {
			latest := ids[0]
			for _, id := range ids[1:] {
				a, b := accepted[id], accepted[latest]
				if a.CompletedAt.After(b.CompletedAt) || (a.CompletedAt.Equal(b.CompletedAt) && id > latest) {
					latest = id
				}
			}
			ids = []int64{latest}
		}
		total := len(ids)
		page, _ := strconv.Atoi(r.URL.Query().Get("page"))
		start := min(max(page-1, 0)*100, total)
		end := min(start+100, total)
		if filter == "all" && end < total {
			githubtest.LinkNextPage(w, r, max(page, 1)+1)
		}
		runs := []any{}
		for _, id := range ids[start:end] {
			run := accepted[id]
			runs = append(runs, map[string]any{"id": run.ID, "name": run.Name, "head_sha": head,
				"conclusion": run.Conclusion, "completed_at": run.CompletedAt, "app": map[string]any{"id": g.runApp(id)},
				"external_id": run.ExternalID, "output": map[string]any{"title": run.Title, "summary": run.Summary}})
		}
		g.encode(w, http.StatusOK, map[string]any{"total_count": total, "check_runs": runs})
	case r.Method == http.MethodGet && strings.HasPrefix(path, "/repos/"+Repo+"/check-runs/"):
		g.runReads++
		if g.runReadStatus != 0 {
			g.encode(w, g.runReadStatus, map[string]any{"message": "read failed"})
			return
		}
		id, _ := strconv.ParseInt(path[strings.LastIndex(path, "/")+1:], 10, 64)
		head, ok := g.runs[id]
		if !ok {
			g.encode(w, http.StatusNotFound, map[string]any{"message": "Not Found"})
			return
		}
		g.encode(w, http.StatusOK, map[string]any{"id": id, "name": checknames.MergeWindowCheck, "head_sha": head, "app": map[string]any{"id": g.runApp(id)}})
	case r.Method == http.MethodGet && strings.HasSuffix(path, "/installation"):
		owner, _, _ := strings.Cut(strings.TrimPrefix(path, "/repos/"), "/")
		id := g.installations[owner]
		if id == 0 {
			id = 1
		}
		g.encode(w, http.StatusOK, g.installationAnswer(id))
	case r.Method == http.MethodGet && strings.HasPrefix(path, "/app/installations/") && strings.Count(path, "/") == 3:
		// GitHub's read of an installation's grant, which the client makes where it knows the
		// installation but not its grant: a repository-read token (the rules reader's) was minted
		// for the installation before its Checks write token.
		id, err := strconv.ParseInt(strings.TrimPrefix(path, "/app/installations/"), 10, 64)
		if err != nil {
			g.encode(w, http.StatusNotFound, map[string]any{"message": "Not Found"})
			return
		}
		g.encode(w, http.StatusOK, g.installationAnswer(id))
	case r.Method == http.MethodGet && strings.HasPrefix(path, "/repos/") && strings.Count(path, "/") == 3:
		repo := strings.TrimPrefix(path, "/repos/")
		g.encode(w, http.StatusOK, map[string]any{"id": g.repositoryID(repo), "full_name": repo})
	case r.Method == http.MethodGet && strings.HasPrefix(path, "/app/installations/") && strings.Count(path, "/") == 3:
		id, err := strconv.ParseInt(strings.TrimPrefix(path, "/app/installations/"), 10, 64)
		if err != nil || id <= 0 {
			g.encode(w, http.StatusNotFound, map[string]any{"message": "Not Found"})
			return
		}
		g.encode(w, http.StatusOK, g.installationAnswer(id))
	case r.Method == http.MethodPost && strings.HasPrefix(path, "/app/installations/") && strings.HasSuffix(path, "/access_tokens"):
		var grant struct {
			RepositoryIDs []int64           `json:"repository_ids"`
			Permissions   map[string]string `json:"permissions"`
		}
		if err := json.NewDecoder(r.Body).Decode(&grant); err != nil || len(grant.Permissions) == 0 {
			g.t.Errorf("token mint must request explicit permissions: %v", err)
			g.encode(w, http.StatusUnprocessableEntity, map[string]any{"message": "permissions required"})
			return
		}
		allowed := map[string]string{"contents": "read", "metadata": "read", "pull_requests": "read", "checks": g.checks}
		for name, access := range grant.Permissions {
			if maximum := allowed[name]; maximum != access && !(maximum == "write" && access == "read") {
				g.encode(w, http.StatusUnprocessableEntity, map[string]any{"message": "permission is not granted to this installation"})
				return
			}
		}
		token := "fake merge-window read token"
		var scope []map[string]any
		if len(grant.RepositoryIDs) > 0 {
			id := grant.RepositoryIDs[0]
			name, known := g.scopedRepo(id)
			if len(grant.RepositoryIDs) != 1 || !known || len(grant.Permissions) != 1 {
				g.t.Errorf("invalid scoped mint: %+v", grant)
				g.encode(w, http.StatusUnprocessableEntity, map[string]any{"message": "token must be scoped"})
				return
			}
			scope = []map[string]any{{"id": id, "full_name": name}}
		}
		switch {
		case grant.Permissions["checks"] == "write":
			if len(scope) != 1 {
				g.t.Error("writer was not scoped to a repository")
				g.encode(w, http.StatusUnprocessableEntity, map[string]any{"message": "writer must be scoped"})
				return
			}
			if g.checkMints == nil {
				g.checkMints = map[string]int{}
			}
			g.checkMints[scope[0]["full_name"].(string)]++
			if g.checkMintFailures > 0 && scope[0]["full_name"] == g.checkMintRepo {
				g.checkMintFailures--
				if g.checkMintRetryAfter > 0 {
					w.Header().Set("Retry-After", strconv.Itoa(int(g.checkMintRetryAfter/time.Second)))
				}
				g.encode(w, g.checkMintStatus, map[string]any{"message": "injected check token mint refusal"})
				return
			}
			if g.writers == nil {
				g.writers = make(map[string]bool)
			}
			token = fmt.Sprintf("fake merge-window checks token %d", len(g.writers)+1)
			g.writers[token] = true
		case len(scope) == 1 && grant.Permissions["contents"] == "read":
			token = "fake merge-window contents token"
		}
		if g.minted == nil {
			g.minted = map[string]bool{}
		}
		g.minted[token] = true
		minted := time.Now()
		if g.tokenNow != nil {
			minted = g.tokenNow()
		}
		g.encode(w, http.StatusCreated, map[string]any{"token": token, "expires_at": minted.Add(time.Hour).Format(time.RFC3339), "permissions": grant.Permissions, "repositories": scope})
	case r.Method == http.MethodPost && path == "/graphql":
		g.graphQL(w, r)
	case r.Method == http.MethodGet && strings.Contains(path, "/rules/branches/"):
		g.rulesReads++
		if during := g.duringRulesRead; during != nil {
			g.duringRulesRead = nil
			g.mu.Unlock()
			during()
			g.mu.Lock()
		}
		if g.rulesFailures > 0 {
			g.rulesFailures--
			g.encode(w, g.rulesFailStatus, map[string]any{"message": "injected rules read failure"})
			return
		}
		rules := g.rulesBody()
		body, err := json.Marshal(rules)
		if err != nil {
			g.t.Error(err)
		}
		etag := fmt.Sprintf(`"%x"`, sha1.Sum(body))
		w.Header().Set("ETag", etag)
		if r.Header.Get("If-None-Match") == etag {
			g.rulesNotModified++
			w.WriteHeader(http.StatusNotModified)
			return
		}
		g.encode(w, http.StatusOK, rules)
	case r.Method == http.MethodGet && path == "/repos/"+Repo+"/git/ref/heads/"+g.branch && commitid.Valid(g.base):
		g.encode(w, http.StatusOK, map[string]any{
			"ref":    "refs/heads/" + g.branch,
			"object": map[string]string{"sha": g.base, "type": "commit"},
		})
	case r.Method == http.MethodGet && strings.HasPrefix(path, "/repos/"+Repo+"/compare/"):
		g.compareAnswer(w, path)
	case r.Method == http.MethodPost && strings.HasSuffix(path, "/check-runs"):
		var run struct {
			Name, Status, Conclusion string
			HeadSHA                  string `json:"head_sha"`
			ExternalID               string `json:"external_id"`
			Output                   struct{ Title, Summary string }
			CompletedAt              time.Time `json:"completed_at"`
		}
		if err := json.NewDecoder(r.Body).Decode(&run); err != nil || (run.Name != checknames.MergeWindowCheck && run.Name != checknames.DispatchVerificationCheck) || run.Status != "completed" || !commitid.Valid(run.HeadSHA) {
			g.t.Errorf("a check run create the window should not make: %+v, %v", run, err)
		}
		var fault *CheckCreateFault
		if f := g.checkCreateFault; f != nil && f.Head == run.HeadSHA && f.Conclusion == run.Conclusion {
			fault, g.checkCreateFault = f, nil
			if f.Before != nil {
				g.mu.Unlock()
				f.Before()
				g.mu.Lock()
			}
		}
		g.nextRun++
		id := g.nextRun
		g.runs[id] = run.HeadSHA
		g.posted = append(g.posted, PostedCheckRun{Method: http.MethodPost, ID: id, Name: run.Name, Status: run.Status, Head: run.HeadSHA, Conclusion: run.Conclusion, Title: run.Output.Title, Summary: run.Output.Summary,
			Token: strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "), ExternalID: run.ExternalID, CompletedAt: run.CompletedAt})
		if fault != nil {
			if fault.After != nil {
				g.mu.Unlock()
				fault.After()
				g.mu.Lock()
			}
			if fault.LoseResponse {
				w.WriteHeader(http.StatusCreated)
				_, _ = w.Write([]byte(`{"id":`))
				return
			}
			if fault.Status != 0 {
				g.encode(w, fault.Status, map[string]any{"message": "injected answer to a create GitHub took"})
				return
			}
		}
		g.encode(w, http.StatusCreated, map[string]any{"id": id})
	case r.Method == http.MethodPatch && strings.Contains(path, "/check-runs/"):
		id, _ := strconv.ParseInt(path[strings.LastIndex(path, "/")+1:], 10, 64)
		var patch struct {
			Conclusion, Status string
			Output             struct{ Title, Summary string }
		}
		head, ok := g.runs[id]
		if err := json.NewDecoder(r.Body).Decode(&patch); err != nil || !ok {
			g.t.Errorf("a patch of run %d: %v (known run %v)", id, err, ok)
		}
		g.posted = append(g.posted, PostedCheckRun{Method: http.MethodPatch, ID: id, Name: g.latestCheckName(id), Status: patch.Status, Conclusion: patch.Conclusion, Head: head, Title: patch.Output.Title, Summary: patch.Output.Summary,
			Token: strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")})
		g.encode(w, http.StatusOK, map[string]any{"id": id})
	case r.Method == http.MethodGet && strings.HasPrefix(path, "/repos/"+Repo+"/pulls/"):
		g.pullAnswer(w, path)
	default:
		githubtest.Unexpected(g.t, w, r)
	}
}

func (g *GitHub) latestCheckName(id int64) string {
	for _, run := range g.posted {
		if run.Method == http.MethodPost && run.ID == id {
			return run.Name
		}
	}
	return ""
}

// repositoryID is GitHub's id of repo as the fake answers its repository read: RepositoryID for
// Repo, and for another repository its place among the others the fake was asked of, from 1. The
// caller holds g.mu.
func (g *GitHub) repositoryID(repo string) int64 {
	if strings.EqualFold(repo, Repo) {
		return RepositoryID
	}
	index := slices.Index(g.scopedRepos, repo)
	if index < 0 {
		index = len(g.scopedRepos)
		g.scopedRepos = append(g.scopedRepos, repo)
	}
	return int64(index + 1)
}

// scopedRepo is the repository whose repository read answered id (repositoryID), which a token
// mint scoped to id covers. The caller holds g.mu.
func (g *GitHub) scopedRepo(id int64) (string, bool) {
	switch {
	case id == RepositoryID:
		return Repo, true
	case id > 0 && id <= int64(len(g.scopedRepos)):
		return g.scopedRepos[id-1], true
	}
	return "", false
}

func (g *GitHub) encode(w http.ResponseWriter, status int, v any) {
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(v); err != nil {
		g.t.Errorf("encode the fake GitHub's answer: %v", err)
	}
}

func (g *GitHub) node(p Pull, query string) map[string]any {
	project := func(list []Review, writersOnly bool) []any {
		reviews := []any{}
		for i, a := range list {
			if writersOnly && !a.WriteAccess {
				continue
			}
			id, at, state := a.ID, a.SubmittedAt, a.State
			if state == "" {
				state = "APPROVED"
			}
			if id == 0 {
				id = int64(100*p.Number + i + 1)
			}
			if at.IsZero() {
				at = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
			}
			if a.Dismissed {
				state = "DISMISSED"
			}
			node := map[string]any{"databaseId": id, "state": state, "submittedAt": at.Format(time.RFC3339Nano),
				"author": map[string]any{"login": a.Reviewer}, "commit": map[string]any{"oid": a.Commit}}
			reviews = append(reviews, node)
		}
		return reviews
	}
	var stack any
	if p.Stack != nil {
		stack = map[string]any{"number": p.Stack.Number, "baseRefName": p.Stack.Trunk}
	}
	node := map[string]any{"number": p.Number, "state": "OPEN", "headRefOid": p.Head, "headRefName": p.HeadRef, "baseRefName": p.BaseRef,
		"isCrossRepository": p.Cross, "isDraft": p.Draft, "isInMergeQueue": p.Queued, "stack": stack,
		"title": p.Title, "labels": map[string]any{"nodes": labelNodes(p.Labels)}}
	if p.Mergeable != "" {
		node["mergeable"] = p.Mergeable
	}
	if !p.UpdatedAt.IsZero() {
		node["updatedAt"] = p.UpdatedAt.UTC().Format(time.RFC3339)
	}
	if !p.LastEditedAt.IsZero() {
		node["lastEditedAt"] = p.LastEditedAt.UTC().Format(time.RFC3339)
	}
	if p.ReviewDecision == "NONE" {
		node["reviewDecision"] = nil
	} else if p.ReviewDecision != "" {
		node["reviewDecision"] = p.ReviewDecision
	}
	if strings.Contains(query, "latestOpinionatedReviews(") {
		node["latestOpinionatedReviews"] = map[string]any{"pageInfo": map[string]any{"hasNextPage": p.MoreReviewPages, "endCursor": "page-1"},
			"nodes": project(p.Approvals, strings.Contains(query, "writersOnly:true"))}
	}
	return node
}

func (p Pull) approved() bool {
	return slices.ContainsFunc(p.Approvals, func(a Review) bool { return a.WriteAccess && !a.Dismissed && (a.State == "" || a.State == "APPROVED") })
}

func queueGroupHead(head string) string {
	return fmt.Sprintf("%x", sha1.Sum([]byte("merge group of "+head)))
}

func labelNodes(names []string) []any {
	nodes := make([]any, len(names))
	for i, name := range names {
		nodes[i] = map[string]any{"name": name}
	}
	return nodes
}

func (g *GitHub) graphQL(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Query     string         `json:"query"`
		Variables map[string]any `json:"variables"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		g.t.Errorf("decode a GraphQL request: %v", err)
	}
	g.graphQLQueries = append(g.graphQLQueries, body.Query)
	data := map[string]any{"rateLimit": map[string]any{"cost": 1, "remaining": 4999}}
	var errs []any
	refuse := func(path ...any) {
		errs = append(errs, map[string]any{
			"type": "FORBIDDEN", "message": "Resource not accessible by integration", "path": path,
		})
	}
	switch {
	case strings.Contains(body.Query, "mergeQueue"):
		if g.queueFailures > 0 {
			g.queueFailures--
			g.encode(w, http.StatusOK, map[string]any{"data": nil, "errors": []any{map[string]any{"type": "INTERNAL", "message": "Something went wrong while executing your query."}}})
			return
		}
		var entries []any
		for _, p := range g.sorted() {
			if p.Queued {
				var pull any = map[string]any{"number": p.Number, "headRefOid": p.Head}
				if g.queuePullsHidden {
					pull = nil
				}
				entries = append(entries, map[string]any{"headCommit": map[string]any{"oid": queueGroupHead(p.Head)}, "pullRequest": pull,
					"position": len(entries) + 1, "state": "AWAITING_CHECKS"})
			}
		}
		data["repository"] = map[string]any{"nameWithOwner": Repo, "isPrivate": g.private, "defaultBranchRef": map[string]any{"name": g.branch, "target": map[string]any{"oid": g.base}},
			"mergeQueue": map[string]any{"entries": map[string]any{"pageInfo": map[string]any{"hasNextPage": false}, "nodes": entries}}}
	case strings.Contains(body.Query, "pullRequests(states:OPEN"):
		pulls := g.sorted()
		cursor, _ := body.Variables["cursor"].(string)
		start, _ := strconv.Atoi(cursor)
		end := min(start+100, len(pulls))
		nodes := make([]any, end-start)
		for i, p := range pulls[start:end] {
			if g.refusedPullState[p.Number] {
				refuse("repository", "pullRequests", "nodes", i)
				continue
			}
			nodes[i] = g.node(p, body.Query)
		}
		data["repository"] = map[string]any{"nameWithOwner": Repo,
			"pullRequests": map[string]any{"pageInfo": map[string]any{"hasNextPage": end < len(pulls), "endCursor": strconv.Itoa(end)}, "nodes": nodes}}
	case strings.Contains(body.Query, "search("):
		var nodes []any
		for _, p := range g.sorted() {
			if p.approved() && !g.staleSearch {
				nodes = append(nodes, g.node(p, body.Query))
			}
		}
		data["search"] = map[string]any{"pageInfo": map[string]any{"hasNextPage": false}, "nodes": nodes}
	default:
		repository := map[string]any{"nameWithOwner": Repo}
		for i := 0; ; i++ {
			n, ok := body.Variables[fmt.Sprintf("n%d", i)].(float64)
			if !ok {
				break
			}
			alias := fmt.Sprintf("p%d", i)
			if g.refusedPullState[int(n)] {
				repository[alias] = nil
				refuse("repository", alias)
				continue
			}
			if p, found := g.pulls[int(n)]; found {
				repository[alias] = g.node(p, body.Query)
				continue
			}
			repository[alias] = nil
			errs = append(errs, map[string]any{"type": "NOT_FOUND", "message": fmt.Sprintf("Could not resolve to a PullRequest with the number of %d.", int(n)), "path": []any{"repository", alias}})
		}
		data["repository"] = repository
	}
	response := map[string]any{"data": data}
	if errs != nil {
		response["errors"] = errs
	}
	g.encode(w, http.StatusOK, response)
}

func (g *GitHub) sorted() []Pull {
	var pulls []Pull
	for n := 0; len(pulls) < len(g.pulls); n++ {
		if p, ok := g.pulls[n]; ok {
			pulls = append(pulls, p)
		}
	}
	return pulls
}
