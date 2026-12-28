package githubapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/ratelimit"
)

const Prefix = "/api/github/rest/"

// SourceHeader names, on each answer the proxy relays or makes, where it came from: SourceStored
// for an answer from Facts, SourceGitHub for GitHub's. The dashboard reads a head's check runs and
// workflow runs in several requests; where the answers' sources differ it reads both lists again
// with SourceHeader set to SourceGitHub on each request, which the proxy answers from GitHub alone,
// so it never joins a stored list to GitHub's.
const (
	SourceHeader = "X-Dispatch-Source"
	SourceStored = "stored"
	SourceGitHub = "github"
)

var readable = regexp.MustCompile(`^repos/([A-Za-z0-9_.-]+)/([A-Za-z0-9_.-]+)/(?:(?<reference>pulls|issues)/[0-9]+|commits/(?<checks>[0-9A-Fa-f]{7,64})/check-runs|(?<runs>actions/runs))$`)

var (
	referenceGroup = readable.SubexpIndex("reference")
	checksGroup    = readable.SubexpIndex("checks")
	runsGroup      = readable.SubexpIndex("runs")
)

var pageQuery = regexp.MustCompile(`^(per_page|page)=[0-9]+$`)

var workflowRunsQuery = regexp.MustCompile(`^(head_sha)=(?:[0-9A-Fa-f]{40}|[0-9A-Fa-f]{64})$|^(per_page|page)=[0-9]+$`)

const workflowRunsCommit = "head_sha"

const (
	codeMethodNotAllowed = "METHOD_NOT_ALLOWED"
	codePathRefused      = "GITHUB_PATH_REFUSED"
	codeAppNotInstalled  = "GITHUB_APP_NOT_INSTALLED"
	codeTokenUnavailable = "GITHUB_TOKEN_UNAVAILABLE"
	codeUpstream         = "GITHUB_UPSTREAM"
	codeRateLimited      = "GITHUB_RATE_LIMITED"
	codeInternal         = "INTERNAL_ERROR"
)

const (
	proxyResponseLimit   = 1 << 20
	trimmedResponseLimit = 16 << 20
)

// workflowRuns is a commit's workflow runs as the proxy answers them, from GitHub's answer or from
// Facts.
type workflowRuns struct {
	TotalCount   int           `json:"total_count"`
	WorkflowRuns []WorkflowRun `json:"workflow_runs"`
}

// WorkflowRun is one workflow run as the proxy answers it: its check suite, its event and its
// workflow file, which the dashboard joins check runs to (GitHubLink's newestCheckRuns). The CI
// record stores a workflow run's file and not its display name, so the file is the workflow's key.
type WorkflowRun struct {
	CheckSuiteID int64  `json:"check_suite_id"`
	Event        string `json:"event"`
	Path         string `json:"path"`
}

// checkRuns is a commit's check runs as the proxy answers them, from GitHub's answer or from Facts.
type checkRuns struct {
	CheckRuns []CheckRun `json:"check_runs"`
}

// CheckRun is one check run as the proxy answers it: the fields the dashboard reads, as GitHub
// writes them, null where GitHub writes null.
type CheckRun struct {
	ID         int64     `json:"id"`
	Name       string    `json:"name"`
	Status     string    `json:"status"`
	Conclusion *string   `json:"conclusion"`
	App        *GitHubID `json:"app"`
	CheckSuite *GitHubID `json:"check_suite"`
}

// GitHubID is an object GitHub names by its id alone here: a check run's App or check suite.
type GitHubID struct {
	ID int64 `json:"id"`
}

type kind struct {
	group  int
	query  func(rawQuery string) bool
	trim   func(body []byte) ([]byte, error)
	stales func(owner, repo, group string) func(path string) bool
	stored storedAnswer
	// permissions are the installation token's permissions, by GitHub's name, that a stored answer
	// of the kind needs: the one GitHub's read of it needs, and for a head's check runs and workflow
	// runs both lists', which the dashboard joins, so neither is stored while the other cannot be.
	permissions []string
}

var headPermissions = []string{"checks", "actions"}

var kinds = []kind{
	{group: referenceGroup, query: func(rawQuery string) bool { return rawQuery == "" }, stored: storedPullRequest, permissions: []string{"pull_requests"}},
	{
		group:       checksGroup,
		query:       func(rawQuery string) bool { return queryHolds(rawQuery, pageQuery, "") },
		trim:        trimmedTo[checkRuns]("check runs"),
		stales:      workflowRunsOfCommit,
		stored:      storedCheckRuns,
		permissions: headPermissions,
	},
	{
		group:       runsGroup,
		query:       workflowRunsOfOneCommit,
		trim:        trimmedTo[workflowRuns]("workflow runs"),
		stored:      storedWorkflowRuns,
		permissions: headPermissions,
	},
}

func kindOf(match []string) (kind, string) {
	for _, read := range kinds {
		if match[read.group] != "" {
			return read, match[read.group]
		}
	}
	panic("githubapi: a path readable matches fills no group of a kind")
}

func queryHolds(rawQuery string, allowed *regexp.Regexp, required string) bool {
	if rawQuery == "" {
		return required == ""
	}
	seen := map[string]bool{}
	for _, parameter := range strings.Split(rawQuery, "&") {
		match := allowed.FindStringSubmatch(parameter)
		if match == nil {
			return false
		}
		name := strings.Join(match[1:], "")
		if seen[name] {
			return false
		}
		seen[name] = true
	}
	return required == "" || seen[required]
}

func workflowRunsOfOneCommit(rawQuery string) bool {
	return queryHolds(rawQuery, workflowRunsQuery, workflowRunsCommit)
}

func workflowRunsOfCommit(owner, repo, commit string) func(path string) bool {
	prefix := "/repos/" + owner + "/" + repo + "/actions/runs?"
	return func(path string) bool {
		rawQuery, ok := strings.CutPrefix(path, prefix)
		if !ok {
			return false
		}
		query, err := url.ParseQuery(rawQuery)
		sha := query.Get(workflowRunsCommit)
		return err == nil && len(sha) >= len(commit) && strings.EqualFold(sha[:len(commit)], commit)
	}
}

func trimmedTo[T any](what string) func(body []byte) ([]byte, error) {
	return func(body []byte) ([]byte, error) {
		var answer T
		if err := json.Unmarshal(body, &answer); err != nil {
			return nil, &undecodable{what: what, err: err}
		}
		written, err := json.Marshal(answer)
		return append(written, '\n'), err
	}
}

type undecodable struct {
	what string
	err  error
}

func (u *undecodable) answer() string {
	return "GitHub answered the " + u.what + " with a body that does not decode"
}

func (u *undecodable) Error() string { return u.answer() + ": " + u.err.Error() }
func (u *undecodable) Unwrap() error { return u.err }

// ProxyREST answers a GitHub read of the dashboard: from facts where facts holds the answer (nil
// holds none), else from GitHub as the App's installation. gate and itemGate are the caller's. A
// repository that only projects hidden from the caller name answers as one the App is not installed
// on, before anything is asked of GitHub. An item that belongs to a hidden project answers as one the
// repository does not hold, after the repository's own failures and before the facts or GitHub are
// asked for it. The caller's access can end while the read waits, and one reader's wait brings the
// answer of every reader who joined it, so both are asked again after each wait.
//
// An item whose kind Dispatch never observed (api.RepositoryItemUse.UnobservedKind) is decided on an
// issue's path from the body of a read made for this caller: a proven issue is served, and anything
// else answers as missing. A pull request found that way goes to each of observed.
//
// GitHub redirects the old name of a repository, and an issue that moved to another repository. So a
// caller from whom something is hidden is also judged by the repository and item that the read ended
// at, before any answer, a failure included. A repository that can't be named there may be hidden, so
// it answers as hidden.
func ProxyREST(w http.ResponseWriter, r *http.Request, client *githubapp.Client, facts Facts, gate api.RepositoryGate, itemGate api.RepositoryItemGate, observed ...api.ObservedPullRequestQueuer) {
	proxyREST(w, r, client, facts, gate, itemGate, proxyResponses, observed...)
}

func proxyREST(w http.ResponseWriter, r *http.Request, client *githubapp.Client, facts Facts, gate api.RepositoryGate, itemGate api.RepositoryItemGate, cache *responseCache, observed ...api.ObservedPullRequestQueuer) {
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		api.WriteJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "the GitHub proxy reads only: use GET", "code": codeMethodNotAllowed})
		return
	}
	path := strings.TrimPrefix(r.URL.Path, Prefix)
	match := readable.FindStringSubmatch(path)
	if match == nil {
		refusePath(w)
		return
	}
	owner, repo := match[1], match[2]
	name := owner + "/" + repo
	read, group := kindOf(match)
	if _, _, err := refs.ParseGitHubRepo(name); err != nil || !read.query(r.URL.RawQuery) {
		refusePath(w)
		return
	}
	target := "/" + path
	if r.URL.RawQuery != "" {
		target += "?" + r.URL.RawQuery
	}
	repositoryUse := func(repository string) (refs.RepositoryUse, bool) {
		use, err := gate(r.Context(), repository)
		if err != nil {
			if !accesslog.ClosedByClient(w, err) {
				slog.Error("dispatch: GitHub proxy could not read which projects name a repository", "path", target, "error", api.LoggedRepositoryFault(err))
			}
			api.WriteJSON(w, http.StatusInternalServerError, map[string]string{"error": "the GitHub proxy could not read which projects name the repository", "code": codeInternal})
			return refs.RepositoryUse{}, false
		}
		return use, true
	}
	admitted := func() bool {
		if client == nil {
			return true
		}
		use, ok := repositoryUse(name)
		if ok && use.Hidden() {
			appNotInstalled(w, name, false)
			return false
		}
		return ok
	}
	if !admitted() {
		return
	}
	repository := responseKey{client: client, path: name}
	if suspended, ok := cache.knownAbsent(repository); ok {
		appNotInstalled(w, name, suspended)
		return
	}
	token, grants, err := client.RepositoryTokenGrants(r.Context(), owner, repo)
	if !admitted() {
		return
	}
	if limited, ok := githubapp.AsRateLimit(err); ok {
		rateLimited(w, target, limited)
		return
	}
	switch {
	case errors.Is(err, githubapp.ErrNoAppKey):
		slog.Warn("dispatch: GitHub proxy has no App key", "path", target)
		api.WriteJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "the GitHub App is not configured", "code": codeTokenUnavailable})
		return
	case errors.Is(err, githubapp.ErrNoInstallation), errors.Is(err, githubapp.ErrInstallationSuspended):
		suspended := errors.Is(err, githubapp.ErrInstallationSuspended)
		cache.rememberAbsent(repository, suspended)
		appNotInstalled(w, name, suspended)
		return
	case err != nil:
		if !accesslog.ClosedByClient(w, err) {
			slog.Warn("dispatch: GitHub proxy could not mint an installation token", "path", target, "repository", name, "error", err)
		}
		api.WriteJSON(w, http.StatusBadGateway, map[string]string{"error": "GitHub installation token: " + err.Error(), "code": codeUpstream})
		return
	}
	item := api.RepositoryItem{Kind: api.RepositoryItemNumber, ID: path[strings.LastIndexByte(path, '/')+1:]}
	if read.group == checksGroup {
		item = api.RepositoryItem{Kind: api.RepositoryItemCommit, ID: group}
	} else if read.group == runsGroup {
		item = api.RepositoryItem{Kind: api.RepositoryItemCommit, ID: r.URL.Query().Get(workflowRunsCommit)}
	}
	itemUse := func(repository string, item api.RepositoryItem) (api.RepositoryItemUse, bool) {
		use, err := itemGate(r.Context(), repository, item)
		if err != nil {
			if !accesslog.ClosedByClient(w, err) {
				slog.Error("dispatch: GitHub proxy could not read an item's protection", "path", target, "error", api.LoggedRepositoryFault(err))
			}
			api.WriteJSON(w, http.StatusInternalServerError, map[string]string{"error": "the GitHub proxy could not read the item's protection", "code": codeInternal})
			return api.RepositoryItemUse{}, false
		}
		return use, true
	}
	var use api.RepositoryItemUse
	itemAdmitted := func() bool {
		var ok bool
		if use, ok = itemUse(name, item); !ok {
			return false
		}
		if use.Hidden || use.UnobservedKind && group != "issues" {
			missingItem(w, read, group)
			return false
		}
		return true
	}
	if !itemAdmitted() {
		return
	}
	if facts != nil && read.stored != nil && r.Header.Get(SourceHeader) != SourceGitHub &&
		!slices.ContainsFunc(read.permissions, func(permission string) bool { return !grants.Reads(permission) }) {
		body, ok, err := read.stored(r.Context(), facts, storedTarget{repository: name, group: group, path: path, rawQuery: r.URL.RawQuery})
		if !admitted() || !itemAdmitted() {
			return
		}
		switch {
		case err != nil:
			if !accesslog.ClosedByClient(w, err) {
				slog.Warn("dispatch: GitHub proxy could not read the stored facts, so it reads GitHub", "path", target, "error", api.LoggedRepositoryFault(err))
			}
		case ok:
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set(SourceHeader, SourceStored)
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(body)
			return
		}
	}
	var stales func(path string) bool
	if read.stales != nil {
		stales = read.stales(owner, repo, group)
	}
	fetchOf := func(address string, trim func(body []byte) ([]byte, error)) func(context.Context, string) (proxyResponse, error) {
		limit := int64(proxyResponseLimit)
		if trim != nil {
			limit = trimmedResponseLimit
		}
		return func(ctx context.Context, etag string) (proxyResponse, error) {
			body, status, header, final, err := client.ReadConditionalWithin(ctx, token, address, etag, limit)
			if err == nil {
				if limited := githubapp.RateLimit(status, header, body); limited != nil {
					err = limited
				}
			}
			if err != nil {
				var incomplete *githubapp.ResponseReadError
				if errors.As(err, &incomplete) {
					return proxyResponse{status: incomplete.Status, final: final}, err
				}
				return proxyResponse{final: final}, err
			}
			contentType := header.Get("Content-Type")
			if status == http.StatusOK && trim != nil {
				if body, err = trim(body); err != nil {
					return proxyResponse{final: final}, err
				}
				contentType = "application/json"
			}
			return proxyResponse{body: body, status: status, contentType: contentType, etag: header.Get("ETag"), final: final}, nil
		}
	}
	nameOf := func(id int64) string {
		if facts != nil {
			stored, ok, err := facts.RepositoryName(r.Context(), id)
			if err == nil && ok {
				return stored
			}
			if err != nil && !accesslog.ClosedByClient(w, err) {
				slog.Warn("dispatch: GitHub proxy could not read a renamed repository's stored name, so it reads GitHub", "path", target, "error", api.LoggedRepositoryFault(err))
			}
		}
		address := "/repositories/" + strconv.FormatInt(id, 10)
		answer, err := cache.read(r.Context(), responseKey{client: client, path: address}, nil, fetchOf(address, trimmedTo[namedRepository]("repository")))
		var named namedRepository
		switch {
		case err != nil:
			if !accesslog.ClosedByClient(w, err) {
				slog.Warn("dispatch: GitHub proxy could not name the repository that GitHub redirected a read to", "path", target, "error", api.LoggedRepositoryFault(err))
			}
		case answer.status != http.StatusOK || json.Unmarshal(answer.body, &named) != nil:
			slog.Warn("dispatch: GitHub proxy could not name the repository that GitHub redirected a read to", "path", target, "status", answer.status)
		}
		return named.FullName
	}
	unprovenElsewhere := false
	redirectAdmitted := func(final string) bool {
		if use.EveryProject || final == "" || final == "/"+path {
			return true
		}
		id, repository, there, ok := addressedBy(final, item)
		if !ok {
			missingItem(w, read, group)
			return false
		}
		if id != 0 {
			repository = nameOf(id)
			if !admitted() || !itemAdmitted() {
				return false
			}
		}
		_, _, err := refs.ParseGitHubRepo(repository)
		hidden := err != nil
		if !hidden {
			destination, ok := repositoryUse(repository)
			if !ok {
				return false
			}
			hidden = destination.Hidden()
		}
		if hidden {
			// GitHub gives a renamed repository by its id, and a moved issue under its new repository's name.
			if id != 0 && there == item {
				appNotInstalled(w, name, false)
			} else {
				missingItem(w, read, group)
			}
			return false
		}
		moved, ok := itemUse(repository, there)
		if !ok {
			return false
		}
		if moved.Hidden || moved.UnobservedKind && group != "issues" {
			missingItem(w, read, group)
			return false
		}
		unprovenElsewhere = unprovenElsewhere || moved.UnobservedKind
		return true
	}
	fetch := fetchOf(target, read.trim)
	var answer proxyRead
	asked := false
	for {
		readAnswer := cache.read
		if use.UnobservedKind || unprovenElsewhere {
			asked, readAnswer = true, cache.ask
		}
		answer, err = readAnswer(r.Context(), responseKey{client: client, path: target}, stales, fetch)
		if !admitted() || !itemAdmitted() {
			return
		}
		// The address that the body came from is judged last, so no wait for a name comes after it.
		if answer.failedFinal != answer.final && !redirectAdmitted(answer.failedFinal) || !redirectAdmitted(answer.final) {
			return
		}
		if asked || !use.UnobservedKind && !unprovenElsewhere {
			break
		}
	}
	provenIssue := false
	if use.UnobservedKind || unprovenElsewhere {
		found, ok := itemIn(answer.proxyResponse)
		provenIssue = ok && !found.pull
		if found.pull {
			for _, queue := range observed {
				if err := queue(r.Context(), found.repository, found.number); err != nil && !accesslog.ClosedByClient(w, err) {
					slog.Error("dispatch: GitHub proxy could not queue a pull request to have its words read", "path", target, "error", api.LoggedRepositoryFault(err))
				}
			}
		}
	}
	if unprovenElsewhere && !provenIssue {
		missingItem(w, read, group)
		return
	}
	if answer.failedStatus != 0 || answer.limited != nil || answer.failedErr != nil {
		seconds := int64(answer.keptAge / time.Second)
		w.Header().Set("Age", strconv.FormatInt(seconds, 10))
		const kept = "dispatch: GitHub proxy served a kept answer"
		switch {
		case answer.limited != nil:
			slog.Warn(kept, "path", target, "age_seconds", seconds, "limit", answer.limited)
		case answer.failedErr != nil:
			slog.Warn(kept, "path", target, "age_seconds", seconds, "error", answer.failedErr)
		default:
			slog.Warn(kept, "path", target, "age_seconds", seconds, "status", answer.failedStatus)
		}
	} else if limited, ok := githubapp.AsRateLimit(err); ok {
		rateLimited(w, target, limited)
		return
	}
	if answer.status/100 == 5 {
		slog.Warn("dispatch: GitHub proxy read failed", "path", target, "status", answer.status)
		api.WriteJSON(w, http.StatusBadGateway, map[string]string{"error": "GitHub answered " + strconv.Itoa(answer.status), "code": codeUpstream})
		return
	}
	if err != nil {
		if !accesslog.ClosedByClient(w, err) {
			slog.Warn("dispatch: GitHub proxy read failed", "path", target, "error", err)
		}
		message := "GitHub read failed"
		var tooLarge *githubapp.ResponseTooLargeError
		var bad *undecodable
		switch {
		case errors.As(err, &tooLarge):
			message = tooLarge.Error()
		case errors.As(err, &bad):
			message = bad.answer()
		}
		api.WriteJSON(w, http.StatusBadGateway, map[string]string{"error": message, "code": codeUpstream})
		return
	}
	if use.UnobservedKind && !provenIssue {
		missingItem(w, read, group)
		return
	}
	if answer.contentType != "" {
		w.Header().Set("Content-Type", answer.contentType)
	}
	w.Header().Set(SourceHeader, SourceGitHub)
	w.WriteHeader(answer.status)
	_, _ = w.Write(answer.body)
}

type namedRepository struct {
	FullName string `json:"full_name"`
}

var addressPattern = regexp.MustCompile(`^/(?:repositories/([1-9][0-9]*)|repos/([A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+))/(?:(?:pulls|issues)/([0-9]+)|commits/[0-9A-Fa-f]+/check-runs|actions/runs)$`)

// addressedBy is the repository, by its id or by its owner/name, and the item of it that the final
// address of a read of asked gives. No redirect changes a commit.
func addressedBy(final string, asked api.RepositoryItem) (id int64, repository string, item api.RepositoryItem, ok bool) {
	match := addressPattern.FindStringSubmatch(final)
	if match == nil {
		return 0, "", api.RepositoryItem{}, false
	}
	if match[1] != "" {
		var err error
		if id, err = strconv.ParseInt(match[1], 10, 64); err != nil {
			return 0, "", api.RepositoryItem{}, false
		}
	}
	if match[3] != "" {
		asked.ID = match[3]
	}
	return id, match[2], asked, true
}

var itemAddress = regexp.MustCompile(`^https://github\.com/([A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+)/(issues|pull)/([1-9][0-9]*)$`)

type gitHubItem struct {
	repository string
	number     int
	pull       bool
}

func itemIn(answer proxyResponse) (gitHubItem, bool) {
	var body struct {
		HTMLURL     string          `json:"html_url"`
		PullRequest json.RawMessage `json:"pull_request"`
	}
	if answer.status != http.StatusOK || json.Unmarshal(answer.body, &body) != nil {
		return gitHubItem{}, false
	}
	match := itemAddress.FindStringSubmatch(body.HTMLURL)
	if match == nil {
		return gitHubItem{}, false
	}
	number, err := strconv.Atoi(match[3])
	_, _, repoErr := refs.ParseGitHubRepo(match[1])
	if err != nil || repoErr != nil {
		return gitHubItem{}, false
	}
	return gitHubItem{repository: match[1], number: number, pull: match[2] == "pull" || len(body.PullRequest) != 0}, true
}

func missingItem(w http.ResponseWriter, read kind, group string) {
	w.Header().Set(SourceHeader, SourceGitHub)
	if read.group == runsGroup {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("{\"total_count\":0,\"workflow_runs\":[]}\n"))
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	if read.group == checksGroup {
		w.WriteHeader(http.StatusUnprocessableEntity)
		_, _ = fmt.Fprintf(w, `{"message":"No commit found for SHA: %s","documentation_url":"https://docs.github.com/rest/checks/runs#list-check-runs-for-a-git-reference","status":"422"}`, group)
		return
	}
	documentation := "https://docs.github.com/rest/issues/issues#get-an-issue"
	if group == "pulls" {
		documentation = "https://docs.github.com/rest/pulls/pulls#get-a-pull-request"
	}
	w.WriteHeader(http.StatusNotFound)
	_, _ = fmt.Fprintf(w, `{"message":"Not Found","documentation_url":%q,"status":"404"}`, documentation)
}

func refusePath(w http.ResponseWriter) {
	api.WriteJSON(w, http.StatusNotFound, map[string]string{"error": "the GitHub proxy reads a pull request, an issue, a commit's check runs or a commit's workflow runs only", "code": codePathRefused})
}

func appNotInstalled(w http.ResponseWriter, repository string, suspended bool) {
	var message string
	if suspended {
		message = "the GitHub App installation on " + repository + " is suspended"
	} else {
		message = "the GitHub App is not installed on " + repository
	}
	api.WriteJSON(w, http.StatusNotFound, map[string]string{"error": message, "code": codeAppNotInstalled})
}

func rateLimited(w http.ResponseWriter, path string, limited *githubapp.RateLimitError) {
	slog.Warn("dispatch: GitHub proxy answered a rate limit", "path", path, "limit", limited)
	seconds := strconv.Itoa(ratelimit.RetryAfterSeconds(limited.Wait))
	w.Header().Set("Retry-After", seconds)
	api.WriteJSON(w, http.StatusServiceUnavailable, map[string]string{
		"error": "GitHub rate-limited the App; retry after " + seconds + "s",
		"code":  codeRateLimited,
	})
}
