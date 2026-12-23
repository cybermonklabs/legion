package githubapi

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/ratelimit"
)

// Prefix is the route the web app reads GitHub under: /api/github/rest/<GitHub API path>.
const Prefix = "/api/github/rest/"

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
)

const (
	proxyResponseLimit   = 1 << 20
	trimmedResponseLimit = 16 << 20
)

type workflowRuns struct {
	TotalCount   int `json:"total_count"`
	WorkflowRuns []struct {
		CheckSuiteID int64  `json:"check_suite_id"`
		Event        string `json:"event"`
		Name         string `json:"name"`
	} `json:"workflow_runs"`
}

type checkRuns struct {
	CheckRuns []struct {
		ID         int64   `json:"id"`
		Name       string  `json:"name"`
		Status     string  `json:"status"`
		Conclusion *string `json:"conclusion"`
		App        *struct {
			ID int64 `json:"id"`
		} `json:"app"`
		CheckSuite *struct {
			ID int64 `json:"id"`
		} `json:"check_suite"`
	} `json:"check_runs"`
}

type kind struct {
	group  int
	query  func(rawQuery string) bool
	trim   func(body []byte) ([]byte, error)
	stales func(owner, repo, group string) func(path string) bool
}

var kinds = []kind{
	{group: referenceGroup, query: func(rawQuery string) bool { return rawQuery == "" }},
	{
		group:  checksGroup,
		query:  func(rawQuery string) bool { return queryHolds(rawQuery, pageQuery, "") },
		trim:   trimmedTo[checkRuns]("check runs"),
		stales: workflowRunsOfCommit,
	},
	{group: runsGroup, query: workflowRunsOfOneCommit, trim: trimmedTo[workflowRuns]("workflow runs")},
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

// ProxyREST answers GET Prefix<path> with GitHub's answer to GET /<path>, read with an
// installation token of the App installation covering the path's repository. A workflow-runs or
// check-runs read GitHub answers 200 is trimmed to workflowRuns or checkRuns, and a body that does
// not decode as such is 502 GITHUB_UPSTREAM. A GitHub 5xx, read rate limit or read with no answer
// serves a kept answer up to ten minutes after validation. Without one, a 5xx or a read with no
// answer becomes 502 GITHUB_UPSTREAM, and a limit becomes 503 GITHUB_RATE_LIMITED with Retry-After.
// Other GitHub answers pass through.
// A method other than GET is 405; a path, name or query the proxy does not read is 404
// GITHUB_PATH_REFUSED. A missing or suspended installation is 404 GITHUB_APP_NOT_INSTALLED and a
// deployment without an App key is 503 GITHUB_TOKEN_UNAVAILABLE. Token failures are not served
// from cache.
// Each 5xx and each kept answer logs at WARN, except when the reader closed its request first
// (accesslog.ClosedByClient). The caller has already established that a person is asking.
func ProxyREST(w http.ResponseWriter, r *http.Request, client *githubapp.Client) {
	proxyREST(w, r, client, proxyResponses)
}

func proxyREST(w http.ResponseWriter, r *http.Request, client *githubapp.Client, cache *responseCache) {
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
	repository := responseKey{client: client, path: name}
	if suspended, ok := cache.knownAbsent(repository); ok {
		appNotInstalled(w, name, suspended)
		return
	}
	token, err := client.RepositoryToken(r.Context(), owner, repo)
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
	limit := int64(proxyResponseLimit)
	if read.trim != nil {
		limit = trimmedResponseLimit
	}
	var stales func(path string) bool
	if read.stales != nil {
		stales = read.stales(owner, repo, group)
	}
	answer, err := cache.read(r.Context(), responseKey{client: client, path: target}, stales, func(ctx context.Context, etag string) (proxyResponse, error) {
		body, status, header, err := client.ReadConditionalWithin(ctx, token, target, etag, limit)
		if err == nil {
			if limited := githubapp.RateLimit(status, header, body); limited != nil {
				err = limited
			}
		}
		if err != nil {
			var incomplete *githubapp.ResponseReadError
			if errors.As(err, &incomplete) {
				return proxyResponse{status: incomplete.Status}, err
			}
			return proxyResponse{}, err
		}
		contentType := header.Get("Content-Type")
		if status == http.StatusOK && read.trim != nil {
			if body, err = read.trim(body); err != nil {
				return proxyResponse{}, err
			}
			contentType = "application/json"
		}
		return proxyResponse{body: body, status: status, contentType: contentType, etag: header.Get("ETag")}, nil
	})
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
	if answer.contentType != "" {
		w.Header().Set("Content-Type", answer.contentType)
	}
	w.WriteHeader(answer.status)
	_, _ = w.Write(answer.body)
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
