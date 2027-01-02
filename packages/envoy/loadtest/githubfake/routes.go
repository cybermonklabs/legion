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

type route struct {
	method   string
	pattern  string
	sample   string
	resource string
	free     bool
	answer   func(c *call) answer
	class    string
	segments []string
}

type call struct {
	fake         *Fake
	request      *http.Request
	params       map[string]string
	installation *installation
	budgets      budgets
}

const (
	appID   = 1
	appSlug = "githubfake"
)

const (
	actionsAppID   = 15368
	actionsAppSlug = "github-actions"
)

var permissions = map[string]string{
	"actions": "write", "checks": "write", "contents": "read", "issues": "write", "metadata": "read",
	"pull_requests": "write", "statuses": "read",
}

var recorded = time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)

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
			list = append(list, c.fake.repositoryPayload(full))
		}
		return withLink(jsonAnswer(http.StatusOK, map[string]any{
			"total_count": len(c.installation.repositories), "repository_selection": "all", "repositories": list,
		}), link)
	}},
	{method: "POST", pattern: "/graphql", resource: graphql, answer: (*call).graphQL},
	{method: "GET", pattern: "/rate_limit", free: true, answer: (*call).rateLimit},
	{method: "GET", pattern: "/user", answer: (*call).user},
	{method: "DELETE", pattern: "/applications/{client_id}/token", answer: func(*call) answer { return noContent() }},
	{method: "GET", pattern: "/repos/{owner}/{repo}", sample: repositoryClass, answer: func(c *call) answer {
		return jsonAnswer(http.StatusOK, c.fake.repositoryPayload(c.repository()))
	}},
	{method: "GET", pattern: "/repos/{owner}/{repo}/commits", answer: func(c *call) answer {
		sha := cmp.Or(c.request.URL.Query().Get("sha"), defaultBranch)
		if !wholeSHA.MatchString(sha) {
			sha = c.fake.branchSHA(c.repository(), sha)
		}
		return oneCommit(c.request, sha)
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
	{method: "GET", pattern: "/repos/{owner}/{repo}/commits/{sha}/check-suites", answer: (*call).checkSuites},
	{method: "GET", pattern: "/repos/{owner}/{repo}/commits/{sha}/status", answer: func(c *call) answer {
		return jsonAnswer(http.StatusOK, map[string]any{"state": "success", "sha": c.params["sha"], "total_count": 0, "statuses": []any{}})
	}},
	{method: "GET", pattern: "/repos/{owner}/{repo}/commits/{sha}/statuses", answer: emptyListAnswer},
	{method: "GET", pattern: "/repos/{owner}/{repo}/check-suites/{suite}", answer: func(*call) answer { return notFound() }},
	{method: "GET", pattern: "/repos/{owner}/{repo}/check-suites/{suite}/check-runs", answer: emptyListOf("check_runs")},
	{method: "GET", pattern: "/repos/{owner}/{repo}/commits/{sha}/pulls", sample: commitPullsClass, answer: emptyListAnswer},
	{method: "GET", pattern: "/repos/{owner}/{repo}/compare/{basehead}", sample: compareClass, answer: func(c *call) answer {
		base, head, _ := strings.Cut(c.params["basehead"], "...")
		status, mergeBase := c.fake.compare(c.repository(), base, head)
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
			"merge_base_commit": commitPayload(mergeBase), "commits": []any{commitPayload(sha)}, "files": []any{},
		})
	}},
	{method: "GET", pattern: "/repos/{owner}/{repo}/git/ref/heads/{branch...}", answer: func(c *call) answer {
		return jsonAnswer(http.StatusOK, map[string]any{
			"ref":    "refs/heads/" + c.params["branch"],
			"object": map[string]string{"sha": c.fake.branchSHA(c.repository(), c.params["branch"]), "type": "commit"},
		})
	}},
	{method: "GET", pattern: "/repos/{owner}/{repo}/git/ref/tags/{tag...}", answer: func(c *call) answer {
		ref := "refs/tags/" + c.params["tag"]
		return jsonAnswer(http.StatusOK, map[string]any{
			"ref": ref, "object": map[string]string{"sha": c.fake.branchSHA(c.repository(), ref), "type": "commit"},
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
	{method: "GET", pattern: "/repos/{owner}/{repo}/branches/{branch...}", answer: func(c *call) answer {
		return jsonAnswer(http.StatusOK, map[string]any{
			"name": c.params["branch"], "commit": commitPayload(c.fake.branchSHA(c.repository(), c.params["branch"])), "protected": false,
			"protection": map[string]any{
				"enabled": false, "required_status_checks": map[string]any{"enforcement_level": "off", "contexts": []any{}, "checks": []any{}},
			},
		})
	}},
	{method: "GET", pattern: "/repos/{owner}/{repo}/rules/branches/{branch...}", answer: emptyListAnswer},
	{method: "GET", pattern: "/repos/{owner}/{repo}/rulesets/{id}", answer: func(c *call) answer {
		id, err := strconv.ParseInt(c.params["id"], 10, 64)
		if err != nil || id <= 0 {
			return notFound()
		}
		return jsonAnswer(http.StatusOK, map[string]any{
			"id": id, "name": "ruleset-" + c.params["id"], "target": "branch", "source_type": "Repository", "source": c.repository(),
			"enforcement": "active", "bypass_actors": []any{}, "current_user_can_bypass": "never",
			"conditions": map[string]any{"ref_name": map[string][]string{"include": {"~ALL"}, "exclude": {}}},
			"rules":      []any{}, "created_at": recorded, "updated_at": time.Now().UTC().Truncate(time.Second),
		})
	}},
	{method: "GET", pattern: "/repos/{owner}/{repo}/pulls", answer: func(c *call) answer {
		head, list := c.request.URL.Query().Get("head"), []any{}
		for _, number := range c.fake.openPulls(c.repository()) {
			if head == "" || head == c.params["owner"]+":"+headBranch(number) {
				list = append(list, c.fake.pullRequestPayload(c.repository(), number, ""))
			}
		}
		from, to, link := paginate(c.request, len(list))
		return withLink(jsonAnswer(http.StatusOK, list[from:to]), link)
	}},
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
		return oneCommit(c.request, c.fake.pullOf(c.repository(), number).head)
	}},
	{method: "GET", pattern: "/repos/{owner}/{repo}/pulls/{number}/files", answer: emptyListAnswer},
	{method: "GET", pattern: "/repos/{owner}/{repo}/issues/{number}", answer: func(c *call) answer {
		number, err := strconv.Atoi(c.params["number"])
		if err != nil {
			return notFound()
		}
		pull := c.fake.pullRequestPayload(c.repository(), number, "")
		return jsonAnswer(http.StatusOK, map[string]any{
			"number": number, "state": pull["state"], "title": pull["title"], "labels": pull["labels"],
			"html_url": pull["html_url"], "user": pull["user"], "repository_url": "https://api.github.com/repos/" + c.repository(),
			"pull_request": map[string]any{"html_url": pull["html_url"], "merged_at": pull["merged_at"]},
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
	{method: "POST", pattern: "/repos/{owner}/{repo}/issues/{number}/labels", answer: func(c *call) answer {
		var added struct {
			Labels []string `json:"labels"`
		}
		_ = json.NewDecoder(io.LimitReader(c.request.Body, 1<<20)).Decode(&added)
		labels := make([]map[string]string, len(added.Labels))
		for i, name := range added.Labels {
			labels[i] = map[string]string{"name": name}
		}
		return jsonAnswer(http.StatusOK, labels)
	}},
	{method: "DELETE", pattern: "/repos/{owner}/{repo}/issues/{number}/labels/{name}", answer: emptyListAnswer},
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
	{method: "GET", pattern: "/repos/{owner}/{repo}/actions/workflows/{workflow}", answer: func(c *call) answer {
		path := c.params["workflow"]
		if !strings.Contains(path, "/") {
			path = ".github/workflows/" + path
		}
		return jsonAnswer(http.StatusOK, map[string]any{"path": path})
	}},
	{method: "GET", pattern: "/repos/{owner}/{repo}/actions/workflows/{workflow}/runs", answer: (*call).workflowRuns},
	{method: "GET", pattern: "/repos/{owner}/{repo}/actions/runs", answer: (*call).commitWorkflowRuns},
	{method: "GET", pattern: "/repos/{owner}/{repo}/actions/runs/{run}", answer: func(c *call) answer {
		return c.workflowRun("1")
	}},
	{method: "GET", pattern: "/repos/{owner}/{repo}/actions/runs/{run}/jobs", answer: emptyListOf("jobs")},
	{method: "GET", pattern: "/repos/{owner}/{repo}/actions/runs/{run}/attempts/{attempt}", answer: func(c *call) answer {
		return c.workflowRun(c.params["attempt"])
	}},
	{method: "GET", pattern: "/repos/{owner}/{repo}/actions/runs/{run}/attempts/{attempt}/jobs", answer: emptyListOf("jobs")},
	{method: "GET", pattern: "/repos/{owner}/{repo}/actions/runs/{run}/artifacts", answer: emptyListOf("artifacts")},
	{method: "GET", pattern: "/repos/{owner}/{repo}/actions/jobs/{job}", answer: (*call).workflowJob},
	{method: "GET", pattern: "/repos/{owner}/{repo}/actions/artifacts/{artifact}/zip", answer: func(*call) answer { return notFound() }},
	{method: "POST", pattern: "/repos/{owner}/{repo}/actions/runs/{run}/force-cancel", answer: acceptedAnswer},
})

func compile(table []route) []route {
	for i := range table {
		table[i].class = table[i].method + " " + strings.ReplaceAll(table[i].pattern, "...}", "}")
		table[i].segments = strings.Split(strings.TrimPrefix(table[i].pattern, "/"), "/")
	}
	return table
}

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

func emptyListOf(key string) func(*call) answer {
	return func(*call) answer {
		return jsonAnswer(http.StatusOK, map[string]any{"total_count": 0, key: []any{}})
	}
}

func (c *call) repository() string { return c.params["owner"] + "/" + c.params["repo"] }

func (f *Fake) installationByID(id string) *installation {
	n, err := strconv.ParseInt(id, 10, 64)
	if err != nil {
		return nil
	}
	return f.byID[n]
}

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

func (f *Fake) repositoryPayload(full string) map[string]any {
	owner, name, _ := strings.Cut(full, "/")
	return map[string]any{
		"id": f.repositoryID(full), "name": name, "full_name": full, "owner": map[string]string{"login": owner},
		"private": false, "archived": false, "visibility": "public", "default_branch": "main",
		"html_url": "https://github.com/" + full,
	}
}

func commitPayload(sha string) map[string]any {
	signature := map[string]any{"name": appSlug, "email": appSlug + "@example.invalid", "date": recorded}
	return map[string]any{"sha": sha, "commit": map[string]any{"author": signature, "committer": signature, "message": "Commit " + sha[:7]}}
}

func oneCommit(r *http.Request, sha string) answer {
	from, to, link := paginate(r, 1)
	list := []any{}
	if from < to {
		list = append(list, commitPayload(sha))
	}
	return withLink(jsonAnswer(http.StatusOK, list), link)
}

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
	selected, known := c.fake.selected(held, asked.Repositories, asked.RepositoryIDs)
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
			list = append(list, c.fake.repositoryPayload(full))
		}
		minted["repository_selection"], minted["repositories"] = "selected", list
	}
	return jsonAnswer(http.StatusCreated, minted)
}

func (f *Fake) selected(held *installation, names []string, ids []int64) ([]string, bool) {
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
		id := f.repositoryID(full)
		_, named := byName[strings.ToLower(full)]
		_, numbered := byID[id]
		if named {
			byName[strings.ToLower(full)] = true
		}
		if numbered {
			byID[id] = true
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
			limit = counter.answeredLimit()
			if last := len(counter.windows) - 1; last >= 0 && counter.windows[last].Start.Equal(start) {
				used = counter.windows[last].Used
			}
			c.fake.mu.Unlock()
		}
		resources[resource] = map[string]any{"limit": limit, "used": used, "remaining": max(limit-used, 0), "reset": reset.Unix(), "resource": resource}
	}
	return jsonAnswer(http.StatusOK, map[string]any{"resources": resources, "rate": resources[core]})
}

func (c *call) checkRuns() answer {
	sha := c.params["sha"]
	query := c.request.URL.Query()
	ci := c.fake.headCI(c.repository(), sha)
	runs := []any{}
	for _, run := range ci.runs {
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
			"app":           actionsApp(),
			"pull_requests": []any{},
		})
	}
	from, to, link := paginate(c.request, len(runs))
	return withLink(jsonAnswer(http.StatusOK, map[string]any{"total_count": len(runs), "check_runs": runs[from:to]}), link)
}

func (c *call) pullRequest(state string) answer {
	number, err := strconv.Atoi(c.params["number"])
	if err != nil {
		return notFound()
	}
	return jsonAnswer(http.StatusOK, c.fake.pullRequestPayload(c.repository(), number, state))
}

func headBranch(number int) string { return "head-" + strconv.Itoa(number) }

func (f *Fake) pullRequestPayload(full string, number int, state string) map[string]any {
	facts := f.pullOf(full, number)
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
	return map[string]any{
		"id": facts.id, "number": number, "state": state, "title": facts.title, "body": "",
		"html_url": "https://github.com/" + full + "/pull/" + strconv.Itoa(number), "user": map[string]string{"login": author},
		"labels": labels, "merged": merged, "merged_at": mergedAt, "merge_commit_sha": mergeCommit, "locked": false,
		"created_at": created, "updated_at": updated, "additions": 0, "deletions": 0, "changed_files": 0,
		"head": map[string]any{"ref": headBranch(number), "sha": facts.head, "repo": map[string]any{"id": facts.repositoryID, "full_name": full}},
		"base": map[string]any{"ref": defaultBranch, "sha": f.branchSHA(full, defaultBranch),
			"repo": map[string]any{"id": facts.repositoryID, "full_name": full, "archived": false}},
	}
}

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

func (c *call) workflowJob() answer {
	id, err := strconv.ParseInt(c.params["job"], 10, 64)
	if err != nil {
		return notFound()
	}
	return jsonAnswer(http.StatusOK, map[string]any{
		"id": id, "run_id": id, "run_attempt": 1, "name": "ci", "head_sha": shaOf(c.repository() + "/runs/" + c.params["job"]),
		"status": "completed", "conclusion": "success", "started_at": recorded, "completed_at": recorded.Add(10 * time.Minute),
	})
}

func (c *call) user() answer {
	scheme, token, _ := strings.Cut(c.request.Header.Get("Authorization"), " ")
	if token == "" || !strings.EqualFold(scheme, "bearer") && !strings.EqualFold(scheme, "token") {
		return jsonAnswer(http.StatusUnauthorized, map[string]string{"message": "Requires authentication"})
	}
	id, login := accountOf(token)
	return jsonAnswer(http.StatusOK, map[string]any{"id": id, "login": login, "type": "User"})
}

func accountOf(token string) (id int64, login string) {
	sum := sha256.Sum256([]byte(token))
	return int64(binary.BigEndian.Uint32(sum[:4])), "user-" + hex.EncodeToString(sum[:4])
}
