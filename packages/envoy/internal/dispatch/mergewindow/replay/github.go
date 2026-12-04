package replay

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

// The fake GitHub's App: its id, its one installation and the repository id it answers.
const (
	fakeAppID          = 1
	fakeInstallationID = 1
	fakeRepositoryID   = 1
)

// The GraphQL queries the fake GitHub tells apart (Request.Query).
const (
	queryQueue   = "queue"
	querySearch  = "search"
	queryDirect  = "direct"
	queryReviews = "reviews"
)

// unreadCursor is the cursor of the reviews page the fake answers where a pull request's reviews
// are unread: the read of that page answers no pull request.
const unreadCursor = "the record's reviews are unread"

// gitHubFailure is GitHub's own text for a query it could not run.
const gitHubFailure = "Something went wrong while executing your query."

// fakeGitHub is the replay's GitHub: an http.Handler answering every request the window
// reconcile (delivery.WindowReconcile's Pass and Refresh), Dispatch's attribution
// (delivery.Attributor.RefreshPullRequestHead) and the merge window's evaluator make, from the
// record's state at the replay's clock: the App, its installation, the installation's
// repositories and token mints, the repository, the default branch's rules, the reconcile's
// GraphQL queries, the check runs' creates, patches and reads, and a pull request and its commits.
// It keeps the check runs the evaluator posts and logs every request it serves. A request it does
// not know is answered 404 and logged as unexpected. An Unread of the record makes the read it
// names fail as GitHub's failure would, within its span alone:
//
//   - the reviews of #n: the search includes an open #n whose state is read whatever its recorded
//     reviews say, #n's reviews answer a further page, and the read of that page answers no pull
//     request, so the reconcile marks #n's reviews alone unread;
//   - the state of #n: the search leaves #n out, the direct read answers it null with an error at
//     its field, and its REST read answers 502;
//   - the stack of #n: its stack field answers null with an error at that field;
//   - the queue: the read of the merge queue answers an error and no data.
type fakeGitHub struct {
	rec   *Record
	clock clock.Clock

	mu         sync.Mutex
	requests   []Request
	unexpected []Request
	posts      []Post             // each create and patch since the last take (takePosts)
	runs       map[int64]*Post    // each run as it stands: its create, with the output of its last patch
	headRuns   map[string][]int64 // each head's run ids in the order they were created, which is id order
	nextRun    int64
	writers    map[string]bool // the checks tokens it minted
}

func newFakeGitHub(rec *Record, c clock.Clock) *fakeGitHub {
	return &fakeGitHub{rec: rec, clock: c, runs: map[int64]*Post{}, headRuns: map[string][]int64{}, nextRun: 1000, writers: map[string]bool{}}
}

// ServeHTTP answers one request and logs it.
func (g *fakeGitHub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	now := g.clock.Now()
	body, _ := io.ReadAll(io.LimitReader(r.Body, 8<<20))
	request := Request{At: now, Method: r.Method, Host: r.Host, Path: r.URL.Path}
	g.mu.Lock()
	defer g.mu.Unlock()
	status, answer, known := g.route(now, r, body, &request)
	g.requests = append(g.requests, request)
	if !known {
		g.unexpected = append(g.unexpected, request)
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(answer)
}

// route answers one request at now: its status, its JSON answer, and whether the route is one
// the fake knows. It names a GraphQL query's kind in request. The caller holds the lock.
func (g *fakeGitHub) route(now time.Time, r *http.Request, body []byte, request *Request) (int, any, bool) {
	path := r.URL.Path
	repo := "/repos/" + g.rec.Repo
	tail, own := strings.CutPrefix(path, repo)
	own = own && (tail == "" || strings.HasPrefix(tail, "/"))
	switch {
	case r.Method == http.MethodGet && path == "/app":
		return http.StatusOK, map[string]any{"id": fakeAppID, "slug": "merge-window-replay"}, true
	case r.Method == http.MethodGet && own && tail == "/installation":
		return http.StatusOK, g.installation(), true
	case r.Method == http.MethodGet && path == fmt.Sprintf("/app/installations/%d", fakeInstallationID):
		return http.StatusOK, g.installation(), true
	case r.Method == http.MethodPost && path == fmt.Sprintf("/app/installations/%d/access_tokens", fakeInstallationID):
		return g.mint(body)
	case r.Method == http.MethodGet && own && tail == "":
		return http.StatusOK, map[string]any{"id": fakeRepositoryID, "full_name": g.rec.Repo}, true
	case r.Method == http.MethodGet && path == "/installation/repositories":
		return http.StatusOK, map[string]any{"total_count": 1, "repositories": []any{map[string]any{"id": fakeRepositoryID, "full_name": g.rec.Repo}}}, true
	case r.Method == http.MethodPost && path == "/graphql":
		return g.graphQL(now, body, request)
	case r.Method == http.MethodGet && own && strings.HasPrefix(tail, "/rules/branches/"):
		return http.StatusOK, g.rules(r), true
	case own && tail == "/check-runs" && r.Method == http.MethodPost:
		return g.createRun(now, r, body)
	case own && strings.HasPrefix(tail, "/check-runs/") && r.Method == http.MethodPatch:
		return g.patchRun(now, r, tail, body)
	case own && strings.HasPrefix(tail, "/commits/") && strings.HasSuffix(tail, "/check-runs") && r.Method == http.MethodGet:
		return g.observeRuns(r, tail)
	case own && strings.HasPrefix(tail, "/pulls/") && r.Method == http.MethodGet:
		return g.pull(now, tail)
	}
	return http.StatusNotFound, map[string]any{"message": "Not Found"}, false
}

// installation is the App's one installation, which grants the reads and the check writes the
// window needs.
func (g *fakeGitHub) installation() map[string]any {
	return map[string]any{"id": fakeInstallationID, "app_id": fakeAppID, "app_slug": "merge-window-replay",
		"permissions": map[string]string{"contents": "read", "metadata": "read", "pull_requests": "read", "checks": "write"}}
}

// mint mints an installation token: a read token for a mint that names no repository, a checks
// token or a contents token for one scoped to the record's repository. Its expiry is an hour of the
// wall clock, the clock the App client checks it against.
func (g *fakeGitHub) mint(body []byte) (int, any, bool) {
	var grant struct {
		RepositoryIDs []int             `json:"repository_ids"`
		Permissions   map[string]string `json:"permissions"`
	}
	if err := json.Unmarshal(body, &grant); err != nil || len(grant.Permissions) == 0 {
		return http.StatusUnprocessableEntity, map[string]any{"message": "permissions required"}, true
	}
	answer := map[string]any{"expires_at": time.Now().Add(time.Hour).UTC().Format(time.RFC3339), "permissions": grant.Permissions}
	switch {
	case len(grant.RepositoryIDs) == 0:
		answer["token"] = "ghs_replay_read"
	case len(grant.RepositoryIDs) != 1 || grant.RepositoryIDs[0] != fakeRepositoryID:
		return http.StatusUnprocessableEntity, map[string]any{"message": "the token must be scoped to the repository"}, true
	case grant.Permissions["checks"] == "write":
		token := fmt.Sprintf("ghs_replay_checks_%d", len(g.writers)+1)
		g.writers[token] = true
		answer["token"] = token
	default:
		answer["token"] = "ghs_replay_contents"
	}
	if len(grant.RepositoryIDs) == 1 {
		answer["repositories"] = []any{map[string]any{"id": fakeRepositoryID, "full_name": g.rec.Repo}}
		answer["repository_selection"] = "selected"
	}
	return http.StatusCreated, answer, true
}

// rules answers the default branch's rules: the record's required checks, one
// required_status_checks rule, on the first page alone.
func (g *fakeGitHub) rules(r *http.Request) []any {
	branch := strings.TrimPrefix(r.URL.Path, "/repos/"+g.rec.Repo+"/rules/branches/")
	page, _ := strconv.Atoi(r.URL.Query().Get("page"))
	if branch != g.rec.DefaultBranch || page > 1 || len(g.rec.RequiredChecks) == 0 {
		return []any{}
	}
	checks := make([]any, len(g.rec.RequiredChecks))
	for i, name := range g.rec.RequiredChecks {
		checks[i] = map[string]any{"context": name}
	}
	return []any{map[string]any{"type": "required_status_checks", "parameters": map[string]any{"required_status_checks": checks}}}
}

// graphQL answers the reconcile's four queries at now: the merge queue, the search of approved
// open pull requests, the direct read of numbered ones, and a further page of one's reviews.
func (g *fakeGitHub) graphQL(now time.Time, body []byte, request *Request) (int, any, bool) {
	var q struct {
		Query     string         `json:"query"`
		Variables map[string]any `json:"variables"`
	}
	if err := json.Unmarshal(body, &q); err != nil {
		return http.StatusBadRequest, map[string]any{"message": "Problems parsing JSON"}, false
	}
	data := map[string]any{"rateLimit": map[string]any{"cost": 1}}
	var errs []any
	switch {
	case strings.Contains(q.Query, "mergeQueue"):
		request.Query = queryQueue
		if _, unread := g.rec.UnreadAt(UnreadQueue, now, func(Unread) bool { return true }); unread {
			return http.StatusOK, map[string]any{"data": nil, "errors": []any{map[string]any{"type": "INTERNAL", "message": gitHubFailure}}}, true
		}
		data["repository"] = g.queue(now)
	case strings.Contains(q.Query, "search("):
		request.Query = querySearch
		nodes := []any{}
		for i := range g.rec.Pulls {
			p := &g.rec.Pulls[i]
			// A pull request not opened by now, not open then, or with neither a review by then nor
			// its reviews unread then is none the search finds, whatever else PullAt would say of it.
			if now.Before(p.Opened) {
				continue
			}
			if v, ok := last(p.States, func(v StateAt) time.Time { return v.At }, now); ok && v.State != "open" {
				continue
			}
			reviewsUnread := g.unread(UnreadReviews, p.Number, now)
			if !reviewsUnread && (len(p.Reviews) == 0 || p.Reviews[0].SubmittedAt.After(now)) {
				continue
			}
			s, ok := g.rec.PullAt(p.Number, now)
			if !ok || s.State != "open" || !reviewsUnread && !approved(s) || g.unread(UnreadState, p.Number, now) {
				continue
			}
			node, stackRefused := g.node(p, s, now)
			if stackRefused {
				errs = append(errs, refusal([]any{"search", "nodes", len(nodes), "stack"}))
			}
			nodes = append(nodes, node)
		}
		data["search"] = map[string]any{"pageInfo": map[string]any{"hasNextPage": false, "endCursor": nil}, "nodes": nodes}
	case strings.Contains(q.Query, "$number:Int!"):
		request.Query = queryReviews
		// The fake answers every pull request's reviews on one page, so the only further page it
		// is asked for is the one an unread fact's answer named: that read answers no pull request.
		var pull any
		if cursor, _ := q.Variables["cursor"].(string); cursor != unreadCursor {
			pull = map[string]any{"latestOpinionatedReviews": map[string]any{"pageInfo": map[string]any{"hasNextPage": false, "endCursor": nil}, "nodes": []any{}}}
		}
		data["repository"] = map[string]any{"pullRequest": pull}
	case strings.Contains(q.Query, "pullRequest(number:$n0)"):
		request.Query = queryDirect
		repository := map[string]any{"nameWithOwner": g.rec.Repo}
		for i := 0; ; i++ {
			number, ok := q.Variables[fmt.Sprintf("n%d", i)].(float64)
			if !ok {
				break
			}
			alias := fmt.Sprintf("p%d", i)
			n := int(number)
			p, held := g.rec.Pull(n)
			s, opened := g.rec.PullAt(n, now)
			switch {
			case !held || !opened:
				repository[alias] = nil
				errs = append(errs, map[string]any{"type": "NOT_FOUND", "message": fmt.Sprintf("Could not resolve to a PullRequest with the number of %d.", n), "path": []any{"repository", alias}})
			case g.unread(UnreadState, n, now):
				repository[alias] = nil
				errs = append(errs, refusal([]any{"repository", alias}))
			default:
				node, stackRefused := g.node(p, s, now)
				if stackRefused {
					errs = append(errs, refusal([]any{"repository", alias, "stack"}))
				}
				repository[alias] = node
			}
		}
		data["repository"] = repository
	default:
		return http.StatusNotFound, map[string]any{"message": "Not Found"}, false
	}
	answer := map[string]any{"data": data}
	if errs != nil {
		answer["errors"] = errs
	}
	return http.StatusOK, answer, true
}

// refusal is GitHub's error for a field it could not answer, at path.
func refusal(path []any) map[string]any {
	return map[string]any{"type": "INTERNAL", "message": gitHubFailure, "path": path}
}

// queue is the repository with its default branch, that branch's head and its merge queue at
// now. The record holds no merge group's commit, so each entry names its pull request and no head
// commit.
func (g *fakeGitHub) queue(now time.Time) map[string]any {
	type entry struct {
		entered time.Time
		number  int
		head    string
	}
	holds := func(stay QueueStay) bool {
		return !stay.Entered.After(now) && (stay.Left == nil || now.Before(*stay.Left))
	}
	var queued []entry
	for i := range g.rec.Pulls {
		p := &g.rec.Pulls[i]
		// A pull request with no stay in force at now is not queued (PullState.Queued), and one
		// not opened by then is none.
		first := slices.IndexFunc(p.Queue, holds)
		if first < 0 || now.Before(p.Opened) {
			continue
		}
		s, _ := g.rec.PullAt(p.Number, now)
		for _, stay := range p.Queue[first:] {
			if holds(stay) {
				queued = append(queued, entry{stay.Entered, p.Number, s.Head})
			}
		}
	}
	slices.SortFunc(queued, func(a, b entry) int { return cmp.Or(a.entered.Compare(b.entered), cmp.Compare(a.number, b.number)) })
	nodes := make([]any, len(queued))
	for i, e := range queued {
		nodes[i] = map[string]any{"headCommit": nil, "pullRequest": map[string]any{"number": e.number, "headRefOid": e.head}}
	}
	return map[string]any{"nameWithOwner": g.rec.Repo,
		"defaultBranchRef": map[string]any{"name": g.rec.DefaultBranch, "target": map[string]any{"oid": g.rec.MainAt(now)}},
		"mergeQueue":       map[string]any{"entries": map[string]any{"pageInfo": map[string]any{"hasNextPage": false, "endCursor": nil}, "nodes": nodes}}}
}

// node is pull request p at s as the reconcile's selection reads it, with the writers' reviews
// alone, as every read of the reconcile asks; and whether its stack field is refused (an unread
// stack).
func (g *fakeGitHub) node(p *Pull, s PullState, now time.Time) (map[string]any, bool) {
	reviews := []any{}
	for _, v := range s.Reviews {
		if !v.WriteAccess {
			continue
		}
		reviews = append(reviews, map[string]any{"databaseId": v.ID, "state": v.State, "submittedAt": v.SubmittedAt.UTC().Format(time.RFC3339Nano),
			"author": map[string]any{"login": v.Author}, "commit": map[string]any{"oid": v.Commit}})
	}
	page := map[string]any{"hasNextPage": false, "endCursor": nil}
	if g.unread(UnreadReviews, p.Number, now) {
		page = map[string]any{"hasNextPage": true, "endCursor": unreadCursor}
	}
	var stack any
	stackRefused := g.unread(UnreadStack, p.Number, now)
	if !stackRefused && s.Stack != nil && s.Stack.Number != nil {
		stack = map[string]any{"number": *s.Stack.Number, "baseRefName": s.Stack.Trunk}
	}
	return map[string]any{"number": p.Number, "state": strings.ToUpper(s.State), "updatedAt": s.UpdatedAt.UTC().Format(time.RFC3339),
		"headRefOid": s.Head, "headRefName": p.HeadRef, "baseRefName": s.Base, "isCrossRepository": cross(g.rec.Repo, p.HeadRepo),
		"isDraft": s.Draft, "stack": stack,
		"latestOpinionatedReviews": map[string]any{"pageInfo": page, "nodes": reviews}}, stackRefused
}

// unread is whether the record holds the fact kind of pull request n unread at now.
func (g *fakeGitHub) unread(kind string, n int, now time.Time) bool {
	_, unread := g.rec.UnreadAt(kind, now, func(u Unread) bool { return u.Pull == n })
	return unread
}

// approved is whether GitHub's search finds s approved: an approval of an account that can write
// to the repository stands, and no such account's latest opinion asks for changes.
func approved(s PullState) bool {
	writers := slices.DeleteFunc(slices.Clone(s.Reviews), func(v Review) bool { return !v.WriteAccess })
	return slices.ContainsFunc(writers, func(v Review) bool { return v.State == "APPROVED" }) &&
		!slices.ContainsFunc(writers, func(v Review) bool { return v.State == "CHANGES_REQUESTED" })
}

// cross is whether a head repository is another than repo: a fork's, or one GitHub no longer names.
func cross(repo, headRepo string) bool {
	return headRepo == "" || !strings.EqualFold(headRepo, repo)
}

// createRun keeps a check run the evaluator creates, with the replay's time.
func (g *fakeGitHub) createRun(now time.Time, r *http.Request, body []byte) (int, any, bool) {
	if !g.writers[bearer(r)] {
		return http.StatusForbidden, map[string]any{"message": "Resource not accessible by integration"}, true
	}
	var run struct {
		Name       string `json:"name"`
		HeadSHA    string `json:"head_sha"`
		Conclusion string `json:"conclusion"`
		Output     struct{ Title, Summary string }
	}
	if err := json.Unmarshal(body, &run); err != nil || run.Name != mergewindow.CheckRunName {
		return http.StatusUnprocessableEntity, map[string]any{"message": "Invalid request."}, true
	}
	g.nextRun++
	post := Post{At: now, Head: run.HeadSHA, Method: http.MethodPost, Conclusion: run.Conclusion, Title: run.Output.Title, Summary: run.Output.Summary, RunID: g.nextRun}
	g.posts = append(g.posts, post)
	g.runs[post.RunID] = &post
	g.headRuns[post.Head] = append(g.headRuns[post.Head], post.RunID)
	return http.StatusCreated, map[string]any{"id": post.RunID}, true
}

// patchRun keeps the evaluator's patch of a check run's output.
func (g *fakeGitHub) patchRun(now time.Time, r *http.Request, tail string, body []byte) (int, any, bool) {
	if !g.writers[bearer(r)] {
		return http.StatusForbidden, map[string]any{"message": "Resource not accessible by integration"}, true
	}
	id, _ := strconv.ParseInt(strings.TrimPrefix(tail, "/check-runs/"), 10, 64)
	run := g.runs[id]
	var patch struct {
		Output struct{ Title, Summary string }
	}
	if run == nil || json.Unmarshal(body, &patch) != nil {
		return http.StatusNotFound, map[string]any{"message": "Not Found"}, true
	}
	post := Post{At: now, Head: run.Head, Method: http.MethodPatch, Conclusion: run.Conclusion, Title: patch.Output.Title, Summary: patch.Output.Summary, RunID: id}
	g.posts = append(g.posts, post)
	// A patch changes the run's output; the run keeps the time it completed at, its create's.
	run.Title, run.Summary = post.Title, post.Summary
	return http.StatusOK, map[string]any{"id": id}, true
}

// observeRuns answers the evaluator's read of the window's check runs at one head: its latest
// run alone (filter=latest), or every run, a page of 100 at a time.
func (g *fakeGitHub) observeRuns(r *http.Request, tail string) (int, any, bool) {
	head, _ := strings.CutSuffix(strings.TrimPrefix(tail, "/commits/"), "/check-runs")
	ids := g.headRuns[head]
	if r.URL.Query().Get("filter") == "latest" && len(ids) > 0 {
		latest := ids[0]
		for _, id := range ids[1:] {
			if !g.runs[id].At.Before(g.runs[latest].At) {
				latest = id
			}
		}
		ids = []int64{latest}
	}
	page, _ := strconv.Atoi(r.URL.Query().Get("page"))
	start := min(max(page-1, 0)*100, len(ids))
	end := min(start+100, len(ids))
	runs := []any{}
	for _, id := range ids[start:end] {
		run := g.runs[id]
		runs = append(runs, map[string]any{"id": id, "name": mergewindow.CheckRunName, "head_sha": head, "conclusion": run.Conclusion,
			"completed_at": run.At.UTC().Format(time.RFC3339), "app": map[string]any{"id": fakeAppID},
			"output": map[string]any{"title": run.Title, "summary": run.Summary}})
	}
	return http.StatusOK, map[string]any{"total_count": len(ids), "check_runs": runs}, true
}

// pull answers the REST read of a pull request, or of its commits, that Dispatch's attribution
// makes. The record holds no commit messages, so a pull request's commits answer none.
func (g *fakeGitHub) pull(now time.Time, tail string) (int, any, bool) {
	number, rest, _ := strings.Cut(strings.TrimPrefix(tail, "/pulls/"), "/")
	n, err := strconv.Atoi(number)
	if err != nil || (rest != "" && rest != "commits") {
		return http.StatusNotFound, map[string]any{"message": "Not Found"}, false
	}
	p, held := g.rec.Pull(n)
	s, opened := g.rec.PullAt(n, now)
	switch {
	case !held || !opened:
		return http.StatusNotFound, map[string]any{"message": "Not Found"}, true
	case g.unread(UnreadState, n, now):
		return http.StatusBadGateway, map[string]any{"message": "Server Error"}, true
	case rest == "commits":
		return http.StatusOK, []any{}, true
	}
	var headRepo any
	if p.HeadRepo != "" {
		headRepo = map[string]any{"full_name": p.HeadRepo}
	}
	state := "open"
	if s.State != "open" {
		state = "closed"
	}
	answer := map[string]any{"number": n, "title": s.Title, "body": s.Body, "html_url": p.URL, "state": state,
		"merged": s.State == "merged", "updated_at": s.UpdatedAt.UTC().Format(time.RFC3339),
		"head": map[string]any{"ref": p.HeadRef, "sha": s.Head, "repo": headRepo}, "base": map[string]any{"ref": s.Base}}
	if s.State == "merged" {
		answer["merge_commit_sha"] = p.MergeCommit
		answer["merged_at"] = s.MergedAt.UTC().Format(time.RFC3339)
	}
	return http.StatusOK, answer, true
}

// bearer is the token a request carries.
func bearer(r *http.Request) string {
	return strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
}

// served is every request the fake served, and those it did not know, in order.
func (g *fakeGitHub) served() (requests, unexpected []Request) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.requests), slices.Clone(g.unexpected)
}

// takePosts is every create and patch kept since the last take, in order; the fake keeps none of
// them after.
func (g *fakeGitHub) takePosts() []Post {
	g.mu.Lock()
	defer g.mu.Unlock()
	posts := g.posts
	g.posts = nil
	return posts
}

// ciRecords is the replay's CI record bucket (delivery.CIRecords): a head's record holds the
// record's runs of the required checks at that head started by the replay's clock, each completed
// where it completed by then, and is absent where no run started yet. An Unread of a head's checks
// makes its read fail within its span.
type ciRecords struct {
	rec   *Record
	clock clock.Clock
}

// Head answers sha's record as delivery.CIRecords does.
func (c ciRecords) Head(_ context.Context, _, _, number, sha string) (cistore.State, bool, error) {
	n, _ := strconv.Atoi(number)
	now := c.clock.Now()
	if c.rec.checksUnread(n, sha, now) {
		return cistore.State{}, false, fmt.Errorf("the CI record of %s cannot be read", sha)
	}
	state, present, _, err := c.rec.ciState(n, sha, now)
	return state, present, err
}

// checksUnread is whether the record holds the checks of pull request n at sha unread at t.
func (r *Record) checksUnread(n int, sha string, t time.Time) bool {
	_, unread := r.UnreadAt(UnreadChecks, t, func(u Unread) bool {
		return (u.Pull == 0 || u.Pull == n) && (u.Head == "" || u.Head == sha)
	})
	return unread
}

// ciState is the CI record of pull request n's head sha at t: of each check name, its run of the
// highest id started by t, completed where it completed by then and in progress otherwise. Its
// generation counts the starts and completions by t. present is false where no run started by
// t, and settled is whether no run of the record is in progress.
func (r *Record) ciState(n int, sha string, t time.Time) (state cistore.State, present, settled bool, err error) {
	p, ok := r.Pull(n)
	if !ok {
		return cistore.State{}, false, false, nil
	}
	type check struct {
		Name       string `json:"name"`
		ID         int64  `json:"check_run_id"`
		Status     string `json:"status"`
		Conclusion string `json:"conclusion"`
		ObservedAt string `json:"observed_at"`
	}
	checks := map[string]check{}
	generation := 0
	settled = true
	for _, run := range p.Checks {
		if run.Head != sha || run.StartedAt.After(t) {
			continue
		}
		generation++
		c := check{Name: run.Name, ID: run.ID, Status: "in_progress", ObservedAt: stamp(run.StartedAt)}
		if run.CompletedAt != nil && !run.CompletedAt.After(t) {
			generation++
			c.Status, c.Conclusion, c.ObservedAt = "completed", run.Conclusion, stamp(*run.CompletedAt)
		}
		if held, ok := checks[run.Name]; !ok || held.ID < run.ID {
			checks[run.Name] = c
		}
	}
	if len(checks) == 0 {
		return cistore.State{}, false, false, nil
	}
	for _, c := range checks {
		settled = settled && c.Status == "completed"
	}
	owner, name, _ := strings.Cut(r.Repo, "/")
	raw, err := json.Marshal(map[string]any{"owner": owner, "repo": name, "number": strconv.Itoa(n), "sha": sha,
		"checks": checks, "generation": generation})
	if err != nil {
		return cistore.State{}, false, false, err
	}
	if err := json.Unmarshal(raw, &state); err != nil {
		return cistore.State{}, false, false, err
	}
	return state, true, settled, nil
}
