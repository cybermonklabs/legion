package githubfake

import (
	"cmp"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// route is one endpoint the server calls: its method and path pattern, the sample its answer
// waits by, the counter it is charged to, and its answer. A pattern's {name} is one path
// segment, and a last {name...} is the rest of the path, for a branch or a file path that holds
// slashes.
type route struct {
	method   string
	pattern  string
	sample   string
	resource string
	// free is a call GitHub charges no counter for.
	free     bool
	answer   func(c *call) answer
	class    string
	segments []string
}

// call is one request a route answers: its path's parameters, the installation of its token, and
// the counters its token spends (an installation's or a user's), nil for a token that spends none.
type call struct {
	fake         *Fake
	request      *http.Request
	params       map[string]string
	installation *installation
	budgets      budgets
}

// The App the fake is, as GET /app and each installation name it.
const (
	appID   = 1
	appSlug = "githubfake"
)

// actionsAppID and actionsAppSlug are GitHub Actions' App, which the check runs of a head are of.
const (
	actionsAppID   = 15368
	actionsAppSlug = "github-actions"
)

// permissions are what each installation grants: what Dispatch's reads and writes ask for, the
// check runs, comments, closes and cancels it writes included.
var permissions = map[string]string{
	"actions": "write", "checks": "write", "contents": "read", "issues": "write", "metadata": "read",
	"pull_requests": "write", "statuses": "read",
}

// recorded is the time every object the fake makes up was created at.
var recorded = time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)

// routes are the REST paths and GraphQL's path that the Dispatch server sends: every request its
// GitHub clients send (the packages that build requests on DISPATCH_GITHUB_API_BASE), the paths
// their own methods build and the paths the server's other packages build and hand to githubapp's
// generic reads. TestTheFakeAnswersEachEndpointTheServerCallsAndCountsIt reads them from the
// server's code. A path the server comes to call that no route names shows in a run's counts as
// unhandled.
var routes = compile([]route{
	{method: "GET", pattern: "/app", answer: func(*call) answer {
		return jsonAnswer(http.StatusOK, map[string]any{"id": appID, "slug": appSlug, "name": appSlug, "owner": map[string]string{"login": appSlug}})
	}},
	{method: "GET", pattern: "/app/installations", answer: func(c *call) answer {
		from, to, link := paginate(c.request, len(c.fake.installations))
		list := []any{}
		for _, held := range c.fake.installations[from:to] {
			list = append(list, held.payload())
		}
		return withLink(jsonAnswer(http.StatusOK, list), link)
	}},
	{method: "GET", pattern: "/app/installations/{installation}", answer: func(c *call) answer {
		held := c.fake.installationByID(c.params["installation"])
		if held == nil {
			return notFound()
		}
		return jsonAnswer(http.StatusOK, held.payload())
	}},
	{method: "POST", pattern: "/app/installations/{installation}/access_tokens", answer: (*call).mint},
	{method: "GET", pattern: "/repos/{owner}/{repo}/installation", answer: func(c *call) answer {
		held := c.fake.byOwner[strings.ToLower(c.params["owner"])]
		if held == nil {
			return notFound()
		}
		return jsonAnswer(http.StatusOK, held.payload())
	}},
	{method: "GET", pattern: "/app/hook/deliveries", answer: emptyListAnswer},
	{method: "POST", pattern: "/app/hook/deliveries/{delivery}/attempts", answer: acceptedAnswer},
	{method: "GET", pattern: "/installation/repositories", answer: func(c *call) answer {
		if c.installation == nil {
			return jsonAnswer(http.StatusUnauthorized, map[string]string{"message": "Bad credentials"})
		}
		from, to, link := paginate(c.request, len(c.installation.repositories))
		list := []any{}
		for _, full := range c.installation.repositories[from:to] {
			list = append(list, repositoryPayload(full))
		}
		return withLink(jsonAnswer(http.StatusOK, map[string]any{
			"total_count": len(c.installation.repositories), "repository_selection": "all", "repositories": list,
		}), link)
	}},
	{method: "POST", pattern: "/graphql", resource: graphql, answer: (*call).graphQL},
	{method: "GET", pattern: "/rate_limit", free: true, answer: (*call).rateLimit},
	// A user access token's account (githuboauth), which the fake makes of the token, and the
	// revocation of the token, which the App's OAuth client sends with basic authentication.
	{method: "GET", pattern: "/user", answer: (*call).user},
	{method: "DELETE", pattern: "/applications/{client_id}/token", answer: func(*call) answer { return noContent() }},
	{method: "GET", pattern: "/repos/{owner}/{repo}", sample: repositoryClass, answer: func(c *call) answer {
		return jsonAnswer(http.StatusOK, repositoryPayload(c.repository()))
	}},
	{method: "GET", pattern: "/repos/{owner}/{repo}/commits/{ref}", answer: func(c *call) answer {
		sha := c.params["ref"]
		if !wholeSHA.MatchString(sha) {
			sha = c.fake.branchSHA(c.repository(), sha)
		}
		if strings.Contains(c.request.Header.Get("Accept"), "vnd.github.sha") {
			return answer{status: http.StatusOK, body: []byte(sha), header: http.Header{"Content-Type": {"application/vnd.github.sha; charset=utf-8"}}}
		}
		return jsonAnswer(http.StatusOK, commitPayload(sha))
	}},
	{method: "GET", pattern: "/repos/{owner}/{repo}/commits/{sha}/check-runs", sample: checkRunsClass, answer: (*call).checkRuns},
	{method: "GET", pattern: "/repos/{owner}/{repo}/commits/{sha}/check-suites", answer: func(*call) answer {
		return jsonAnswer(http.StatusOK, map[string]any{"total_count": 0, "check_suites": []any{}})
	}},
	{method: "GET", pattern: "/repos/{owner}/{repo}/commits/{sha}/status", answer: func(c *call) answer {
		return jsonAnswer(http.StatusOK, map[string]any{"state": "success", "sha": c.params["sha"], "total_count": 0, "statuses": []any{}})
	}},
	{method: "GET", pattern: "/repos/{owner}/{repo}/commits/{sha}/pulls", sample: commitPullsClass, answer: emptyListAnswer},
	{method: "GET", pattern: "/repos/{owner}/{repo}/compare/{basehead}", sample: compareClass, answer: func(c *call) answer {
		// Dispatch reads page 2 of one commit a page, which carries the comparison's status and
		// no file list.
		base, head, _ := strings.Cut(c.params["basehead"], "...")
		status := c.fake.compare(c.repository(), base, head)
		ahead, behind := 0, 0
		switch status {
		case "ahead":
			ahead = 1
		case "behind":
			behind = 1
		case "diverged":
			ahead, behind = 1, 1
		}
		sha := head
		if !wholeSHA.MatchString(sha) {
			sha = c.fake.branchSHA(c.repository(), head)
		}
		return jsonAnswer(http.StatusOK, map[string]any{
			"status": status, "ahead_by": ahead, "behind_by": behind, "total_commits": ahead,
			"commits": []any{commitPayload(sha)}, "files": []any{},
		})
	}},
	{method: "GET", pattern: "/repos/{owner}/{repo}/git/ref/heads/{branch...}", answer: func(c *call) answer {
		return jsonAnswer(http.StatusOK, map[string]any{
			"ref":    "refs/heads/" + c.params["branch"],
			"object": map[string]string{"sha": c.fake.branchSHA(c.repository(), c.params["branch"]), "type": "commit"},
		})
	}},
	{method: "GET", pattern: "/repos/{owner}/{repo}/git/commits/{sha}", answer: func(c *call) answer {
		sha := c.params["sha"]
		return jsonAnswer(http.StatusOK, map[string]any{
			"sha": sha, "tree": map[string]string{"sha": shaOf(c.repository() + ":" + sha)}, "message": "Commit " + sha,
		})
	}},
	{method: "GET", pattern: "/repos/{owner}/{repo}/git/trees/{tree}", answer: func(c *call) answer {
		return jsonAnswer(http.StatusOK, map[string]any{"sha": shaOf(c.repository() + ":" + c.params["tree"]), "tree": []any{}, "truncated": false})
	}},
	{method: "GET", pattern: "/repos/{owner}/{repo}/git/blobs/{sha}", answer: func(c *call) answer {
		return jsonAnswer(http.StatusOK, map[string]any{"sha": c.params["sha"], "size": 0, "encoding": "base64", "content": ""})
	}},
	{method: "GET", pattern: "/repos/{owner}/{repo}/contents/{path...}", answer: func(c *call) answer {
		file := c.params["path"]
		return jsonAnswer(http.StatusOK, map[string]any{
			"type": "file", "name": path.Base(file), "path": file, "sha": shaOf(c.repository() + ":" + file),
			"size": 0, "encoding": "base64", "content": "",
		})
	}},
	{method: "GET", pattern: "/repos/{owner}/{repo}/rules/branches/{branch...}", answer: emptyListAnswer},
	{method: "GET", pattern: "/repos/{owner}/{repo}/pulls/{number}", sample: pullRequestClass, answer: func(c *call) answer {
		return c.pullRequest("")
	}},
	{method: "PATCH", pattern: "/repos/{owner}/{repo}/pulls/{number}", answer: func(c *call) answer {
		var change struct {
			State string `json:"state"`
		}
		_ = json.NewDecoder(io.LimitReader(c.request.Body, 1<<20)).Decode(&change)
		return c.pullRequest(change.State)
	}},
	// A merge, at once or in the background: the merge commit is the one a merged head's read
	// answers (pullRequest), and a background merge has merged when it is read.
	{method: "PUT", pattern: "/repos/{owner}/{repo}/pulls/{number}/merge", answer: func(c *call) answer {
		commit, ok := c.mergeCommit()
		if !ok {
			return notFound()
		}
		return jsonAnswer(http.StatusOK, map[string]any{"sha": commit, "merged": true, "message": "Pull Request successfully merged"})
	}},
	{method: "PUT", pattern: "/repos/{owner}/{repo}/pulls/{number}/merge-async", answer: func(c *call) answer {
		return jsonAnswer(http.StatusAccepted, map[string]any{"uuid": shaOf(c.repository() + "#" + c.params["number"] + "@merge-async")})
	}},
	{method: "GET", pattern: "/repos/{owner}/{repo}/pulls/{number}/merge-async/{id}", answer: func(c *call) answer {
		commit, ok := c.mergeCommit()
		if !ok {
			return notFound()
		}
		return jsonAnswer(http.StatusOK, map[string]any{"status": "merged", "details": map[string]any{"sha": commit, "message": ""}})
	}},
	{method: "GET", pattern: "/repos/{owner}/{repo}/pulls/{number}/commits", answer: func(c *call) answer {
		number, err := strconv.Atoi(c.params["number"])
		if err != nil {
			return notFound()
		}
		from, to, link := paginate(c.request, 1)
		list := []any{}
		if from < to {
			list = append(list, commitPayload(c.fake.pullOf(c.repository(), number).head))
		}
		return withLink(jsonAnswer(http.StatusOK, list), link)
	}},
	{method: "GET", pattern: "/repos/{owner}/{repo}/pulls/{number}/files", answer: emptyListAnswer},
	{method: "GET", pattern: "/repos/{owner}/{repo}/issues/{number}", answer: func(c *call) answer {
		number, err := strconv.Atoi(c.params["number"])
		if err != nil {
			return notFound()
		}
		return jsonAnswer(http.StatusOK, map[string]any{
			"number": number, "state": "open", "title": "Issue " + c.params["number"], "labels": []any{},
			"html_url": "https://github.com/" + c.repository() + "/issues/" + c.params["number"], "user": map[string]string{"login": appSlug},
		})
	}},
	{method: "GET", pattern: "/repos/{owner}/{repo}/issues/{number}/events", answer: emptyListAnswer},
	{method: "GET", pattern: "/repos/{owner}/{repo}/issues/{number}/comments", answer: emptyListAnswer},
	{method: "POST", pattern: "/repos/{owner}/{repo}/issues/{number}/comments", answer: func(c *call) answer {
		var comment struct {
			Body string `json:"body"`
		}
		_ = json.NewDecoder(io.LimitReader(c.request.Body, 1<<20)).Decode(&comment)
		id := c.fake.newID()
		return jsonAnswer(http.StatusCreated, map[string]any{
			"id": id, "body": comment.Body, "created_at": time.Now().UTC(),
			"html_url":                 "https://github.com/" + c.repository() + "/pull/" + c.params["number"] + "#issuecomment-" + strconv.FormatInt(id, 10),
			"user":                     map[string]string{"login": appSlug + "[bot]"},
			"performed_via_github_app": map[string]int{"id": appID},
		})
	}},
	{method: "GET", pattern: "/repos/{owner}/{repo}/check-runs/{id}", answer: func(c *call) answer {
		id, err := strconv.ParseInt(c.params["id"], 10, 64)
		if err != nil {
			return notFound()
		}
		return jsonAnswer(http.StatusOK, map[string]any{
			"id": id, "name": "check", "head_sha": shaOf(c.repository() + "/check-runs/" + c.params["id"]),
			"status": "completed", "conclusion": "success", "app": map[string]int{"id": appID},
		})
	}},
	// The fake's runs succeed, so none has an annotation.
	{method: "GET", pattern: "/repos/{owner}/{repo}/check-runs/{id}/annotations", answer: emptyListAnswer},
	{method: "POST", pattern: "/repos/{owner}/{repo}/check-runs", answer: func(c *call) answer {
		var run struct {
			Name    string `json:"name"`
			HeadSHA string `json:"head_sha"`
		}
		_ = json.NewDecoder(io.LimitReader(c.request.Body, 1<<20)).Decode(&run)
		return jsonAnswer(http.StatusCreated, map[string]any{
			"id": c.fake.newID(), "name": run.Name, "head_sha": run.HeadSHA, "status": "completed", "app": map[string]int{"id": appID},
		})
	}},
	{method: "PATCH", pattern: "/repos/{owner}/{repo}/check-runs/{id}", answer: func(c *call) answer {
		id, err := strconv.ParseInt(c.params["id"], 10, 64)
		if err != nil {
			return notFound()
		}
		return jsonAnswer(http.StatusOK, map[string]any{"id": id, "app": map[string]int{"id": appID}})
	}},
	{method: "GET", pattern: "/repos/{owner}/{repo}/actions/workflows", answer: emptyListOf("workflows")},
	{method: "GET", pattern: "/repos/{owner}/{repo}/actions/workflows/{workflow}/runs", answer: (*call).workflowRuns},
	{method: "GET", pattern: "/repos/{owner}/{repo}/actions/runs", answer: emptyListOf("workflow_runs")},
	{method: "GET", pattern: "/repos/{owner}/{repo}/actions/runs/{run}", answer: func(c *call) answer {
		return c.workflowRun("1")
	}},
	{method: "GET", pattern: "/repos/{owner}/{repo}/actions/runs/{run}/jobs", answer: emptyListOf("jobs")},
	{method: "GET", pattern: "/repos/{owner}/{repo}/actions/runs/{run}/attempts/{attempt}", answer: func(c *call) answer {
		return c.workflowRun(c.params["attempt"])
	}},
	{method: "GET", pattern: "/repos/{owner}/{repo}/actions/runs/{run}/attempts/{attempt}/jobs", answer: emptyListOf("jobs")},
	{method: "GET", pattern: "/repos/{owner}/{repo}/actions/runs/{run}/artifacts", answer: emptyListOf("artifacts")},
	// The fake lists no artifact, so the download of one is of an artifact it does not hold.
	{method: "GET", pattern: "/repos/{owner}/{repo}/actions/artifacts", answer: emptyListOf("artifacts")},
	{method: "GET", pattern: "/repos/{owner}/{repo}/actions/artifacts/{artifact}/zip", answer: func(*call) answer { return notFound() }},
	{method: "POST", pattern: "/repos/{owner}/{repo}/actions/runs/{run}/force-cancel", answer: acceptedAnswer},
})

// compile names each route's class, its method and pattern, and splits its pattern.
func compile(table []route) []route {
	for i := range table {
		table[i].class = table[i].method + " " + strings.ReplaceAll(table[i].pattern, "...}", "}")
		table[i].segments = strings.Split(strings.TrimPrefix(table[i].pattern, "/"), "/")
	}
	return table
}

// match is the route that answers r and its path's parameters, each unescaped, so a branch
// escaped as one segment (release%2Fv1) and one sent as two (release/v1) read alike.
func match(r *http.Request) (route, map[string]string, bool) {
	segments := strings.Split(strings.TrimPrefix(r.URL.EscapedPath(), "/"), "/")
	for _, candidate := range routes {
		if candidate.method != r.Method {
			continue
		}
		if params, ok := matchSegments(candidate.segments, segments); ok {
			return candidate, params, true
		}
	}
	return route{}, nil, false
}

func matchSegments(pattern, segments []string) (map[string]string, bool) {
	params := map[string]string{}
	for i, want := range pattern {
		name, isParam := strings.CutPrefix(want, "{")
		name, _ = strings.CutSuffix(name, "}")
		if rest, isRest := strings.CutSuffix(name, "..."); isParam && isRest {
			if i >= len(segments) || segments[i] == "" {
				return nil, false
			}
			parts := make([]string, 0, len(segments)-i)
			for _, segment := range segments[i:] {
				unescaped, err := url.PathUnescape(segment)
				if err != nil {
					return nil, false
				}
				parts = append(parts, unescaped)
			}
			params[rest] = strings.Join(parts, "/")
			return params, true
		}
		if i >= len(segments) {
			return nil, false
		}
		if !isParam {
			if segments[i] != want {
				return nil, false
			}
			continue
		}
		unescaped, err := url.PathUnescape(segments[i])
		if err != nil || unescaped == "" {
			return nil, false
		}
		params[name] = unescaped
	}
	return params, len(pattern) == len(segments)
}

var wholeSHA = regexp.MustCompile(`^[0-9a-f]{40}$`)

// paginate is the items [from, to) of a listing of total that r's per_page and page ask for
// (GitHub's default 30 and largest 100), and the Link header GitHub sends with it: next and last
// on a page before the last, first and prev on a page after the first.
func paginate(r *http.Request, total int) (from, to int, link string) {
	query := r.URL.Query()
	perPage, err := strconv.Atoi(query.Get("per_page"))
	if err != nil || perPage < 1 {
		perPage = 30
	}
	perPage = min(perPage, 100)
	page, err := strconv.Atoi(query.Get("page"))
	if err != nil || page < 1 {
		page = 1
	}
	pages := max((total+perPage-1)/perPage, 1)
	from = min((page-1)*perPage, total)
	to = min(from+perPage, total)
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	at := func(n int) string {
		query.Set("page", strconv.Itoa(n))
		return "<" + scheme + "://" + r.Host + r.URL.EscapedPath() + "?" + query.Encode() + ">"
	}
	var links []string
	if page < pages {
		links = append(links, at(page+1)+`; rel="next"`, at(pages)+`; rel="last"`)
	}
	if page > 1 {
		links = append(links, at(1)+`; rel="first"`, at(min(page-1, pages))+`; rel="prev"`)
	}
	return from, to, strings.Join(links, ", ")
}

func withLink(answer answer, link string) answer {
	if link != "" {
		answer.header.Set("Link", link)
	}
	return answer
}

func emptyListAnswer(*call) answer { return jsonAnswer(http.StatusOK, []any{}) }

func acceptedAnswer(*call) answer { return jsonAnswer(http.StatusAccepted, map[string]any{}) }

// emptyListOf is the answer of a listing GitHub wraps under key with its total_count, holding
// nothing.
func emptyListOf(key string) func(*call) answer {
	return func(*call) answer {
		return jsonAnswer(http.StatusOK, map[string]any{"total_count": 0, key: []any{}})
	}
}

// repository is the call's owner/name.
func (c *call) repository() string { return c.params["owner"] + "/" + c.params["repo"] }

func (f *Fake) installationByID(id string) *installation {
	n, err := strconv.ParseInt(id, 10, 64)
	if err != nil {
		return nil
	}
	return f.byID[n]
}

// newID is an id for an object the fake makes, its own among the fake's.
func (f *Fake) newID() int64 {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.created++
	return 1_000_000 + f.created
}

func (held *installation) payload() map[string]any {
	return map[string]any{
		"id": held.id, "app_id": appID, "app_slug": appSlug, "repository_selection": "all", "permissions": permissions,
		"account": map[string]string{"login": held.owner, "type": "Organization"},
	}
}

func repositoryPayload(full string) map[string]any {
	owner, name, _ := strings.Cut(full, "/")
	return map[string]any{
		"id": repositoryID(full), "name": name, "full_name": full, "owner": map[string]string{"login": owner},
		"private": false, "archived": false, "visibility": "public", "default_branch": "main",
		"html_url": "https://github.com/" + full,
	}
}

// repositoryID is the id the fake gives full_name full, the same on each read and mint.
func repositoryID(full string) int64 {
	sum := sha256.Sum256([]byte(full))
	return int64(binary.BigEndian.Uint32(sum[:4]))
}

func commitPayload(sha string) map[string]any {
	signature := map[string]any{"name": appSlug, "email": appSlug + "@example.invalid", "date": recorded}
	return map[string]any{"sha": sha, "commit": map[string]any{"author": signature, "committer": signature, "message": "Commit " + sha[:7]}}
}

// mint mints an installation token with the permissions the request asks for, or the
// installation's whole grant where it asks for none, as GitHub does: the server refuses a token
// wider than it asked. A request that names repositories, by name or by id, gets GitHub's answer
// for a token of those alone, a selected selection that lists them, and one that names a
// repository the installation does not hold gets GitHub's refusal; the server refuses a token of
// an unrestricted selection where it asked for one repository.
func (c *call) mint() answer {
	held := c.fake.installationByID(c.params["installation"])
	if held == nil {
		return notFound()
	}
	var asked struct {
		Permissions   map[string]string `json:"permissions"`
		Repositories  []string          `json:"repositories"`
		RepositoryIDs []int64           `json:"repository_ids"`
	}
	_ = json.NewDecoder(io.LimitReader(c.request.Body, 1<<20)).Decode(&asked)
	granted := asked.Permissions
	if len(granted) == 0 {
		granted = permissions
	}
	selected, known := held.selected(asked.Repositories, asked.RepositoryIDs)
	if !known {
		return jsonAnswer(http.StatusUnprocessableEntity, map[string]string{
			"message": "There is at least one repository that does not exist or is not accessible to the parent installation.",
		})
	}
	secret := make([]byte, 18)
	_, _ = rand.Read(secret)
	token := "ghs_" + hex.EncodeToString(secret)
	app := c.fake.appOf(c.request)
	c.fake.mu.Lock()
	c.fake.tokens[token] = held
	if app != "" {
		c.fake.tokenApps[token] = app
	}
	c.fake.mu.Unlock()
	minted := map[string]any{
		"token": token, "expires_at": time.Now().UTC().Add(time.Hour).Truncate(time.Second), "permissions": granted,
		"repository_selection": "all",
	}
	if selected != nil {
		list := make([]any, 0, len(selected))
		for _, full := range selected {
			list = append(list, repositoryPayload(full))
		}
		minted["repository_selection"], minted["repositories"] = "selected", list
	}
	return jsonAnswer(http.StatusCreated, minted)
}

// selected is the installation's repositories that names (each a repository's name under the
// installation's owner, as GitHub's mint takes it) and ids name, in the installation's order: nil
// where the request names none, and false where it names one the installation does not hold.
func (held *installation) selected(names []string, ids []int64) ([]string, bool) {
	if len(names) == 0 && len(ids) == 0 {
		return nil, true
	}
	byName := map[string]bool{}
	for _, name := range names {
		byName[strings.ToLower(held.owner+"/"+name)] = false
	}
	byID := map[int64]bool{}
	for _, id := range ids {
		byID[id] = false
	}
	picked := []string{}
	for _, full := range held.repositories {
		_, named := byName[strings.ToLower(full)]
		_, numbered := byID[repositoryID(full)]
		if named {
			byName[strings.ToLower(full)] = true
		}
		if numbered {
			byID[repositoryID(full)] = true
		}
		if named || numbered {
			picked = append(picked, full)
		}
	}
	for _, found := range byName {
		if !found {
			return nil, false
		}
	}
	for _, found := range byID {
		if !found {
			return nil, false
		}
	}
	return picked, true
}

// rateLimit is GET /rate_limit: the counters the token spends as they stand (its installation's or
// its user's), which the call does not charge.
func (c *call) rateLimit() answer {
	start, reset := c.fake.windowAt(time.Now())
	resources := map[string]any{}
	for _, resource := range []string{core, graphql} {
		limit, used := CoreLimit, 0
		if resource == graphql {
			limit = GraphQLLimit
		}
		if c.budgets != nil {
			c.fake.mu.Lock()
			counter := c.budgets[resource]
			if last := len(counter.windows) - 1; last >= 0 && counter.windows[last].Start.Equal(start) {
				used = counter.windows[last].Used
			}
			c.fake.mu.Unlock()
		}
		resources[resource] = map[string]any{"limit": limit, "used": used, "remaining": max(limit-used, 0), "reset": reset.Unix(), "resource": resource}
	}
	return jsonAnswer(http.StatusOK, map[string]any{"resources": resources, "rate": resources[core]})
}

// headCheckRuns are the check runs of the head at sha of repository: as many as counts draws for
// that sha (drawCount), each made of the sha and its place, so every read of a head answers the
// same runs.
func headCheckRuns(counts []int, repository, sha string) []CheckRun {
	count := drawCount(counts, sha)
	seed := sha256.Sum256([]byte(sha))
	base := int64(binary.BigEndian.Uint64(seed[:8]) >> 24)
	runs := make([]CheckRun, 0, count)
	for i := range count {
		name := "check-" + strconv.Itoa(i+1)
		at := recorded.Add(time.Duration(i) * time.Minute)
		runs = append(runs, CheckRun{
			ID: base*1000 + int64(i+1), Name: name, Status: "completed", Conclusion: "success",
			StartedAt: at, CompletedAt: at.Add(time.Minute),
			URL:          "https://github.com/" + repository + "/actions/runs/" + strconv.FormatInt(base, 10),
			CheckSuiteID: base, AppID: actionsAppID, AppSlug: actionsAppSlug, Title: name,
		})
	}
	return runs
}

// checkRuns is a page of the check runs of the head at sha (headCheckRuns). check_name and app_id
// narrow them as GitHub's do.
func (c *call) checkRuns() answer {
	sha := c.params["sha"]
	query := c.request.URL.Query()
	runs := []any{}
	for _, run := range headCheckRuns(c.fake.checkRuns, c.repository(), sha) {
		if wanted := query.Get("check_name"); wanted != "" && wanted != run.Name {
			continue
		}
		if wanted := query.Get("app_id"); wanted != "" && wanted != strconv.FormatInt(run.AppID, 10) {
			continue
		}
		runs = append(runs, map[string]any{
			"id": run.ID, "name": run.Name, "head_sha": sha, "status": run.Status, "conclusion": run.Conclusion,
			"started_at": run.StartedAt, "completed_at": run.CompletedAt,
			"details_url":   run.URL,
			"output":        map[string]any{"title": run.Title, "summary": run.Summary, "text": nil, "annotations_count": 0},
			"check_suite":   map[string]int64{"id": run.CheckSuiteID},
			"app":           map[string]any{"id": run.AppID, "slug": run.AppSlug, "name": "GitHub Actions"},
			"pull_requests": []any{},
		})
	}
	from, to, link := paginate(c.request, len(runs))
	return withLink(jsonAnswer(http.StatusOK, map[string]any{"total_count": len(runs), "check_runs": runs[from:to]}), link)
}

// pullRequest is the pull request the call names, in state, at its head (pullOf); where state is
// "", in the state the fake holds it in: closed for a closed head of the copy, else open. One the
// fake knows merged is closed and merged at its merge time, by its author and with its labels where
// the fake was told of the merge, whatever state.
func (c *call) pullRequest(state string) answer {
	number, err := strconv.Atoi(c.params["number"])
	if err != nil {
		return notFound()
	}
	full := c.repository()
	facts := c.fake.pullOf(full, number)
	if state == "" {
		state = "open"
		if facts.closed {
			state = "closed"
		}
	}
	created, updated, merged, mergedAt, mergeCommit, author, labels := recorded, recorded, false, any(nil), any(nil), appSlug, []any{}
	if facts.merged != nil {
		at := facts.merged.at
		state, created, updated, merged, mergedAt, mergeCommit = "closed", at.Add(-time.Hour), at, true, at, facts.merged.commit
		author = cmp.Or(facts.merged.author, author)
		for _, name := range facts.merged.labels {
			labels = append(labels, map[string]string{"name": name})
		}
	}
	return jsonAnswer(http.StatusOK, map[string]any{
		"number": number, "state": state, "title": "Pull request " + c.params["number"], "body": "",
		"html_url": "https://github.com/" + full + "/pull/" + c.params["number"], "user": map[string]string{"login": author},
		"labels": labels, "merged": merged, "merged_at": mergedAt, "merge_commit_sha": mergeCommit, "locked": false,
		"created_at": created, "updated_at": updated, "additions": 0, "deletions": 0, "changed_files": 0,
		"head": map[string]any{"ref": "head-" + c.params["number"], "sha": facts.head, "repo": map[string]string{"full_name": full}},
		"base": map[string]any{"ref": defaultBranch, "repo": map[string]any{"full_name": full, "archived": false}},
	})
}

// mergeCommit is the commit a merge of the pull request the call names makes on its base: the one
// a merge the fake was told of made, or MergeCommitSHA; ok is false for a number that is none.
func (c *call) mergeCommit() (string, bool) {
	number, err := strconv.Atoi(c.params["number"])
	if err != nil {
		return "", false
	}
	if facts := c.fake.pullOf(c.repository(), number); facts.merged != nil {
		return facts.merged.commit, true
	}
	return MergeCommitSHA(c.repository(), number), true
}

// workflowRun is the run the call names at attempt, completed.
func (c *call) workflowRun(attempt string) answer {
	id, err := strconv.ParseInt(c.params["run"], 10, 64)
	number, attemptErr := strconv.Atoi(attempt)
	if err != nil || attemptErr != nil {
		return notFound()
	}
	full := c.repository()
	return jsonAnswer(http.StatusOK, map[string]any{
		"id": id, "run_attempt": number, "name": "ci", "path": ".github/workflows/ci.yaml", "event": "push",
		"head_sha": shaOf(full + "/runs/" + c.params["run"]), "head_branch": "main", "status": "completed", "conclusion": "success",
		"created_at": recorded, "updated_at": recorded.Add(10 * time.Minute), "run_started_at": recorded,
		"html_url":   "https://github.com/" + full + "/actions/runs/" + c.params["run"],
		"repository": map[string]string{"full_name": full}, "head_repository": map[string]string{"full_name": full},
		"head_commit": map[string]any{"timestamp": recorded}, "pull_requests": []any{}, "referenced_workflows": []any{},
	})
}

// user is GET /user: the account of the bearer, a user access token (accountOf); GitHub answers
// 401 to a request with no token.
func (c *call) user() answer {
	scheme, token, _ := strings.Cut(c.request.Header.Get("Authorization"), " ")
	if token == "" || !strings.EqualFold(scheme, "bearer") && !strings.EqualFold(scheme, "token") {
		return jsonAnswer(http.StatusUnauthorized, map[string]string{"message": "Requires authentication"})
	}
	id, login := accountOf(token)
	return jsonAnswer(http.StatusOK, map[string]any{"id": id, "login": login, "type": "User"})
}

// accountOf is the GitHub account a user access token acts for, made of the token, so each read
// of one token answers one account and its calls spend one user's counters.
func accountOf(token string) (id int64, login string) {
	sum := sha256.Sum256([]byte(token))
	return int64(binary.BigEndian.Uint32(sum[:4])), "user-" + hex.EncodeToString(sum[:4])
}
