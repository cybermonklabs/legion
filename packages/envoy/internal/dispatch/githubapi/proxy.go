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
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/ratelimit"
)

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

func ProxyREST(w http.ResponseWriter, r *http.Request, client *githubapp.Client) {
	proxyREST(w, r, client, proxyResponses)
}

func proxyREST(w http.ResponseWriter, r *http.Request, client *githubapp.Client, cache *responseCache) {
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		apirefusal.Write(w, r, apirefusal.V1, apicode.MethodNotAllowed, "the GitHub proxy reads only: use GET")
		return
	}
	path := strings.TrimPrefix(r.URL.Path, Prefix)
	match := readable.FindStringSubmatch(path)
	if match == nil {
		refusePath(w, r)
		return
	}
	owner, repo := match[1], match[2]
	name := owner + "/" + repo
	read, group := kindOf(match)
	if _, _, err := refs.ParseGitHubRepo(name); err != nil || !read.query(r.URL.RawQuery) {
		refusePath(w, r)
		return
	}
	target := "/" + path
	if r.URL.RawQuery != "" {
		target += "?" + r.URL.RawQuery
	}
	repository := responseKey{client: client, path: name}
	if suspended, ok := cache.knownAbsent(repository); ok {
		appNotInstalled(w, r, name, suspended)
		return
	}
	token, err := client.RepositoryToken(r.Context(), owner, repo)
	if limited, ok := githubapp.AsRateLimit(err); ok {
		rateLimited(w, r, target, limited)
		return
	}
	switch {
	case errors.Is(err, githubapp.ErrNoAppKey):
		slog.Warn("dispatch: GitHub proxy has no App key", "path", target)
		apirefusal.Write(w, r, apirefusal.V1, apicode.GitHubTokenUnavailable, "the GitHub App is not configured")
		return
	case errors.Is(err, githubapp.ErrNoInstallation), errors.Is(err, githubapp.ErrInstallationSuspended):
		suspended := errors.Is(err, githubapp.ErrInstallationSuspended)
		cache.rememberAbsent(repository, suspended)
		appNotInstalled(w, r, name, suspended)
		return
	case err != nil:
		if !accesslog.ClosedByClient(w, err) {
			slog.Warn("dispatch: GitHub proxy could not mint an installation token",
				append([]any{"path", target, "repository", name}, apirefusal.LogFields(err)...)...)
		}
		apirefusal.Write(w, r, apirefusal.V1, apicode.GitHubUpstream, "GitHub installation token could not be minted")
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
			slog.Warn(kept, append([]any{"path", target, "age_seconds", seconds}, apirefusal.LogFields(answer.failedErr)...)...)
		default:
			slog.Warn(kept, "path", target, "age_seconds", seconds, "status", answer.failedStatus)
		}
	} else if limited, ok := githubapp.AsRateLimit(err); ok {
		rateLimited(w, r, target, limited)
		return
	}
	if answer.status/100 == 5 {
		slog.Warn("dispatch: GitHub proxy read failed", "path", target, "status", answer.status)
		apirefusal.Write(w, r, apirefusal.V1, apicode.GitHubUpstream, "GitHub answered "+strconv.Itoa(answer.status))
		return
	}
	if err != nil {
		if !accesslog.ClosedByClient(w, err) {
			slog.Warn("dispatch: GitHub proxy read failed", append([]any{"path", target}, apirefusal.LogFields(err)...)...)
		}
		message := "GitHub read failed"
		var tooLarge *githubapp.ResponseTooLargeError
		var bad *undecodable
		switch {
		case errors.As(err, &tooLarge):
			message = fmt.Sprintf("GitHub response body exceeds the %d-byte limit", tooLarge.Limit)
		case errors.As(err, &bad):
			message = bad.answer()
		}
		apirefusal.Write(w, r, apirefusal.V1, apicode.GitHubUpstream, message)
		return
	}
	if answer.contentType != "" {
		w.Header().Set("Content-Type", answer.contentType)
	}
	w.WriteHeader(answer.status)
	_, _ = w.Write(answer.body)
}

func refusePath(w http.ResponseWriter, r *http.Request) {
	apirefusal.Write(w, r, apirefusal.V1, apicode.GitHubPathRefused, "the GitHub proxy reads a pull request, an issue, a commit's check runs or a commit's workflow runs only")
}

func appNotInstalled(w http.ResponseWriter, r *http.Request, repository string, suspended bool) {
	var message string
	if suspended {
		message = "the GitHub App installation on " + repository + " is suspended"
	} else {
		message = "the GitHub App is not installed on " + repository
	}
	apirefusal.Write(w, r, apirefusal.V1, apicode.GitHubAppNotInstalled, message)
}

func rateLimited(w http.ResponseWriter, r *http.Request, path string, limited *githubapp.RateLimitError) {
	slog.Warn("dispatch: GitHub proxy answered a rate limit", append([]any{"path", path}, apirefusal.LogFields(limited)...)...)
	seconds := strconv.Itoa(ratelimit.RetryAfterSeconds(limited.Wait))
	w.Header().Set("Retry-After", seconds)
	apirefusal.Write(w, r, apirefusal.V1, apicode.GitHubRateLimited, "GitHub rate-limited the App; retry after "+seconds+"s")
}
