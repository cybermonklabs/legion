// Package githubapi answers the web app's GitHub reads: a pull request's or issue's state, and a
// commit's checks and the workflow runs that made them, read as the GitHub App installation that
// covers the repository.
package githubapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
)

// Prefix is the route the web app reads GitHub under: /api/github/rest/<GitHub API path>.
const Prefix = "/api/github/rest/"

// readable are the GitHub API paths the web app reads, and the only ones the proxy forwards: a
// pull request, an issue (which also answers for a pull request), the check runs of a commit, and
// the workflow runs (`actions/runs`, the group named runs) whose query names one commit, held to
// workflowRunsQuery. The App can read more of a repository than that, and none of the rest is
// shown anywhere.
var readable = regexp.MustCompile(`^repos/([A-Za-z0-9_.-]+)/([A-Za-z0-9_.-]+)/(?:pulls/[0-9]+|issues/[0-9]+|commits/[0-9A-Fa-f]{7,64}/check-runs|(?<runs>actions/runs))$`)

// runsGroup is the index of readable's group that a workflow-runs read fills.
var runsGroup = readable.SubexpIndex("runs")

// workflowRunsQuery is each parameter a workflow-runs read may carry, as sent: the commit's full
// sha and the page. The read must name workflowRunsCommit, and no parameter may repeat.
var workflowRunsQuery = regexp.MustCompile(`^(head_sha)=[0-9A-Fa-f]{40}$|^(per_page|page)=[0-9]+$`)

// workflowRunsCommit is the parameter that names the commit, which a workflow-runs read must carry.
const workflowRunsCommit = "head_sha"

// The codes of the proxy's own refusals; any other answer is GitHub's, passed through.
const (
	codeMethodNotAllowed = "METHOD_NOT_ALLOWED"
	codePathRefused      = "GITHUB_PATH_REFUSED"
	codeTokenUnavailable = "GITHUB_TOKEN_UNAVAILABLE"
	codeUpstream         = "GITHUB_UPSTREAM"
	codeRateLimited      = "GITHUB_RATE_LIMITED"
)

// trimmedResponseLimit bounds GitHub's answer to a read the proxy trims before forwarding or
// keeping it: a commit's workflow runs and its check runs. GitHub writes each workflow run's
// repository, head repository and head commit (about 12.8 KB a run on cybermonklabs/legion), so a
// page of 100 runs passes the client's 1 MiB default; this leaves room for 100 runs whose shared
// head commit message is long. A check run carries its App (about 1.4 KB) and its output's summary
// and text, so a page of 100 check runs with long summaries passes 1 MiB too.
const trimmedResponseLimit = 16 << 20

// workflowRuns is the part of GitHub's workflow-runs answer the web app reads, and all of it the
// proxy passes on: the count and, per run in GitHub's order, its check suite, triggering event and
// workflow name. The rest of a run (its head commit's message and author, the actor, the
// repository) is never shown, so it never leaves the server.
type workflowRuns struct {
	TotalCount   int `json:"total_count"`
	WorkflowRuns []struct {
		CheckSuiteID int64  `json:"check_suite_id"`
		Event        string `json:"event"`
		Name         string `json:"name"`
	} `json:"workflow_runs"`
}

// checkRuns is the part of GitHub's check-runs answer the web app reads, and all of it the proxy
// passes on and keeps: the count and, per run in GitHub's order, its id, name, status and
// conclusion (null while it runs), and the ids of its App and its check suite (each null when
// GitHub gives none). The rest of a run, its App's description and its output above all, is about
// 3.4 KB of the 3.5 KB GitHub writes for it, so a page of 100 runs as GitHub sends it is larger
// than the cache keeps of one answer (proxyCacheBodyLimit), and trimmed is about 15 KB.
type checkRuns struct {
	TotalCount int `json:"total_count"`
	CheckRuns  []struct {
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

var (
	errWorkflowRunsDecode = errors.New("GitHub answered the workflow runs with a body that does not decode")
	errCheckRunsDecode    = errors.New("GitHub answered the check runs with a body that does not decode")
)

// trimmed is body decoded as T and written back as JSON, so only T's members leave the server; a
// body that does not decode is decodeErr, wrapping the decoder's error for the log.
func trimmed[T any](body []byte, decodeErr error) ([]byte, error) {
	var answer T
	if err := json.Unmarshal(body, &answer); err != nil {
		return nil, fmt.Errorf("%w: %w", decodeErr, err)
	}
	written, err := json.Marshal(answer)
	return append(written, '\n'), err
}

// workflowRunsOfOneCommit reports whether rawQuery reads the workflow runs of one commit and
// nothing else: head_sha as a full sha, and at most per_page and page beside it.
func workflowRunsOfOneCommit(rawQuery string) bool {
	seen := map[string]bool{}
	for _, parameter := range strings.Split(rawQuery, "&") {
		match := workflowRunsQuery.FindStringSubmatch(parameter)
		if match == nil {
			return false
		}
		name := match[1] + match[2]
		if seen[name] {
			return false
		}
		seen[name] = true
	}
	return seen[workflowRunsCommit]
}

// ProxyREST answers GET Prefix<path> with GitHub's answer to GET /<path>, read with an
// installation token of the App installation covering the path's repository. A workflow-runs or
// check-runs read GitHub answers 200 is trimmed to workflowRuns or checkRuns, and a body that does
// not decode as such is 502 GITHUB_UPSTREAM; every other answer, and a trimmed read's answer of any
// other status, passes through as GitHub sent it, but a rate limit. Any other method is 405; a
// path the web app does not read, or a workflow-runs read whose query is not one commit's head_sha
// and its page, is 404 GITHUB_PATH_REFUSED; a repository the App is not installed on, or a
// deployment with no App key, is 503 GITHUB_TOKEN_UNAVAILABLE. A rate limit is 503
// GITHUB_RATE_LIMITED with Retry-After:
// GitHub's answer to the token mint or to the read, or a limit another request or process already
// met (githubapp.Limits), in which case GitHub is not asked. A failed token mint or read is logged
// at WARN, but for a reader that closed its request first, whose access-log line says 499 instead
// (readerLeft). The caller has already established that a person is asking.
func ProxyREST(w http.ResponseWriter, r *http.Request, client *githubapp.Client) {
	proxyREST(w, r, client, &proxyResponses)
}

func proxyREST(w http.ResponseWriter, r *http.Request, client *githubapp.Client, cache *responseCache) {
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		api.WriteJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "the GitHub proxy reads only: use GET", "code": codeMethodNotAllowed})
		return
	}
	path := strings.TrimPrefix(r.URL.Path, Prefix)
	match := readable.FindStringSubmatch(path)
	if match == nil || match[1] == "." || match[1] == ".." || match[2] == "." || match[2] == ".." ||
		(match[runsGroup] != "" && !workflowRunsOfOneCommit(r.URL.RawQuery)) {
		api.WriteJSON(w, http.StatusNotFound, map[string]string{"error": "the GitHub proxy reads a pull request, an issue, a commit's check runs or a commit's workflow runs only", "code": codePathRefused})
		return
	}
	owner, repo := match[1], match[2]
	token, err := client.RepositoryToken(r.Context(), owner, repo)
	if limited, ok := githubapp.AsRateLimit(err); ok {
		rateLimited(w, limited)
		return
	}
	switch {
	case errors.Is(err, githubapp.ErrNoAppKey):
		unavailable(w, "the GitHub App is not configured")
		return
	case errors.Is(err, githubapp.ErrNoInstallation):
		unavailable(w, "the GitHub App is not installed on "+owner+"/"+repo)
		return
	case err != nil:
		if !readerLeft(w, err) {
			slog.Warn("dispatch: GitHub proxy could not mint an installation token", "repository", owner+"/"+repo, "error", err)
		}
		api.WriteJSON(w, http.StatusBadGateway, map[string]string{"error": "GitHub installation token: " + err.Error(), "code": codeUpstream})
		return
	}
	target := "/" + path
	if r.URL.RawQuery != "" {
		target += "?" + r.URL.RawQuery
	}
	trimsWorkflowRuns, trimsCheckRuns := match[runsGroup] != "", strings.HasSuffix(path, "/check-runs")
	answer, err := cache.read(r.Context(), responseKey{client: client, path: target}, func(ctx context.Context, etag string) (proxyResponse, error) {
		limit := int64(proxyResponseLimit)
		if trimsWorkflowRuns || trimsCheckRuns {
			limit = trimmedResponseLimit
		}
		body, status, header, err := client.ReadConditionalWithin(ctx, token, target, etag, limit)
		if err == nil {
			if limited := githubapp.RateLimit(status, header, body); limited != nil {
				err = limited
			}
		}
		contentType := header.Get("Content-Type")
		if err == nil && status == http.StatusOK && (trimsWorkflowRuns || trimsCheckRuns) {
			if trimsWorkflowRuns {
				body, err = trimmed[workflowRuns](body, errWorkflowRunsDecode)
			} else {
				body, err = trimmed[checkRuns](body, errCheckRunsDecode)
			}
			if err != nil {
				return proxyResponse{}, err
			}
			contentType = "application/json"
		}
		return proxyResponse{body: body, status: status, contentType: contentType, etag: header.Get("ETag")}, err
	})
	if limited, ok := githubapp.AsRateLimit(err); ok {
		rateLimited(w, limited)
		return
	}
	if err != nil {
		if !readerLeft(w, err) {
			slog.Warn("dispatch: GitHub proxy read failed", "path", target, "error", err)
		}
		var tooLarge *githubapp.ResponseTooLargeError
		switch {
		case errors.As(err, &tooLarge):
			api.WriteJSON(w, http.StatusBadGateway, map[string]string{"error": tooLarge.Error(), "code": codeUpstream})
		case errors.Is(err, errWorkflowRunsDecode):
			api.WriteJSON(w, http.StatusBadGateway, map[string]string{"error": errWorkflowRunsDecode.Error(), "code": codeUpstream})
		case errors.Is(err, errCheckRunsDecode):
			api.WriteJSON(w, http.StatusBadGateway, map[string]string{"error": errCheckRunsDecode.Error(), "code": codeUpstream})
		default:
			api.WriteJSON(w, http.StatusBadGateway, map[string]string{"error": "GitHub read failed", "code": codeUpstream})
		}
		return
	}
	if answer.contentType != "" {
		w.Header().Set("Content-Type", answer.contentType)
	}
	w.WriteHeader(answer.status)
	_, _ = w.Write(answer.body)
}

func unavailable(w http.ResponseWriter, message string) {
	api.WriteJSON(w, http.StatusServiceUnavailable, map[string]string{"error": message, "code": codeTokenUnavailable})
}

// readerLeft reports whether err is the reader's own leaving: it closed its request before its
// answer (a closed tab, a page that navigated away), as api's closedByClient reads it for the
// API's routes, so err is context.Canceled and the request's own context has ended. When it is, its
// access-log line says 499 (accesslog.MarkClosedByClient), and one debug line stands in for the WARN
// a failed token mint or read logs: GitHub did not fail, and nobody waits for the answer. A
// GitHub failure that reaches a reader whose request has also ended is still GitHub's, and a
// cancel the reader did not cause leaves the request's context live: both report false. The
// caller still writes the answer it writes for any other failure, since net/http also ends the
// request's context when a client only half-closes its side and still reads, and such a client
// would take an empty 200 for success.
func readerLeft(w http.ResponseWriter, err error) bool {
	if !errors.Is(err, context.Canceled) || !accesslog.MarkClosedByClient(w) {
		return false
	}
	slog.Debug("dispatch: GitHub proxy reader closed its request before its answer")
	return true
}

// rateLimited answers a GitHub rate limit: 503 GITHUB_RATE_LIMITED, Retry-After the whole seconds
// left of GitHub's wait (at least one), so a client that honours the header waits as GitHub asks,
// and the code tells any client the refusal is a rate limit rather than an outage.
func rateLimited(w http.ResponseWriter, limited *githubapp.RateLimitError) {
	seconds := max(int64(math.Ceil(limited.Wait.Seconds())), 1)
	w.Header().Set("Retry-After", strconv.FormatInt(seconds, 10))
	api.WriteJSON(w, http.StatusServiceUnavailable, map[string]string{
		"error": "GitHub rate-limited the App; retry after " + (time.Duration(seconds) * time.Second).String(),
		"code":  codeRateLimited,
	})
}
