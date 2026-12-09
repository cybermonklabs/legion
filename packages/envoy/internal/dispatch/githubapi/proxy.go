// Package githubapi answers the web app's GitHub reads: a pull request's or issue's state, and a
// commit's checks and the workflow runs that made them, read as the GitHub App installation that
// covers the repository.
package githubapi

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"math"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
)

// Prefix is the route the web app reads GitHub under: /api/github/rest/<GitHub API path>.
const Prefix = "/api/github/rest/"

// readable are the GitHub API paths the web app reads, and the only ones the proxy forwards: a
// pull request or an issue (the group named reference; an issue also answers for a pull request),
// the check runs of a commit (checks, which holds the commit), and the workflow runs of one commit
// (runs). Each kind takes only the query reads names for it. The App can read more of a
// repository than that, and none of the rest is shown anywhere.
var readable = regexp.MustCompile(`^repos/([A-Za-z0-9_.-]+)/([A-Za-z0-9_.-]+)/(?:(?<reference>pulls|issues)/[0-9]+|commits/(?<checks>[0-9A-Fa-f]{7,64})/check-runs|(?<runs>actions/runs))$`)

// The indexes of readable's groups, one for each kind of read.
var (
	referenceGroup = readable.SubexpIndex("reference")
	checksGroup    = readable.SubexpIndex("checks")
	runsGroup      = readable.SubexpIndex("runs")
)

// pageQuery is each parameter a check-runs read may carry, as sent: the page size and the page.
var pageQuery = regexp.MustCompile(`^(per_page|page)=[0-9]+$`)

// workflowRunsQuery is each parameter a workflow-runs read may carry, as sent: the commit's full
// sha and the page. The read must name workflowRunsCommit.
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

const (
	// proxyResponseLimit is the client's ordinary 1 MiB read limit, for an answer the proxy
	// forwards as GitHub sent it.
	proxyResponseLimit = 1 << 20
	// trimmedResponseLimit bounds GitHub's answer to a read the proxy trims before forwarding or
	// keeping it: a commit's workflow runs and its check runs. GitHub writes each workflow run's
	// repository, head repository and head commit (about 12.8 KB a run on cybermonklabs/legion),
	// so a page of 100 runs passes 1 MiB; this leaves room for 100 runs whose shared head commit
	// message is long. A check run carries its App (about 1.4 KB) and its output's summary and
	// text, so a page of 100 check runs with long summaries passes 1 MiB too.
	trimmedResponseLimit = 16 << 20
)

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
// passes on and keeps: per run in GitHub's order, its id, name, status and conclusion (null while
// it runs), and the ids of its App and its check suite (each null when GitHub gives none). The
// rest of a run, its App's description and its output above all, is about 3.4 KB of the 3.5 KB
// GitHub writes for it, so a page of 100 runs as GitHub sends it is larger than the cache keeps of
// one answer (proxyCacheBodyLimit), and trimmed is about 15 KB.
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

// A kind is one kind of read the web app makes: the group of readable its path fills, and what the
// proxy does with it.
type kind struct {
	group int
	// query reports whether the read may carry rawQuery. It holds a read to the parameters the
	// web app sends, so the proxy forwards, with a credential every person shares, only the reads
	// the web app makes, and a parameter it never sends (a pull request's ?per_page, a check-runs
	// filter) is refused rather than forwarded. It bounds the names, not the values: each
	// per_page and page a reader sends is its own key and entry of the cache.
	query func(rawQuery string) bool
	// trim, when set, is what the proxy forwards and keeps of GitHub's 200: the members the web
	// app reads, read under trimmedResponseLimit. Without it GitHub's answer passes through whole,
	// read under proxyResponseLimit.
	trim func(body []byte) ([]byte, error)
	// stales, when set, names by path, from the repository and the group's text, the reads a
	// changed 200 of this one makes stale (responseCache.read).
	stales func(owner, repo, group string) func(path string) bool
}

// kinds are the reads the web app makes, one for each group of readable.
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

// kindOf is the kind of read match, a match of readable, makes, and the text of its group.
func kindOf(match []string) (kind, string) {
	for _, read := range kinds {
		if match[read.group] != "" {
			return read, match[read.group]
		}
	}
	panic("githubapi: a path readable matches fills no group of a kind")
}

// queryHolds reports whether rawQuery carries only parameters allowed matches, as sent, each at
// most once, and carries required unless required is empty. An empty rawQuery carries none.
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

// workflowRunsOfOneCommit reports whether rawQuery reads the workflow runs of one commit and
// nothing else: head_sha as a full sha, and at most per_page and page beside it.
func workflowRunsOfOneCommit(rawQuery string) bool {
	return queryHolds(rawQuery, workflowRunsQuery, workflowRunsCommit)
}

// workflowRunsOfCommit names the workflow-runs reads of commit (a sha, perhaps abbreviated) in
// owner/repo. The web app joins a commit's check runs to those runs by check suite (newestCheckRuns
// in GitHubLink.tsx), reading the check runs first, so after the check runs change, a workflow-runs
// answer from before the change would key a new run's check as an App's.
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

// trimmedTo is the trim of a read whose answer the web app reads as T: GitHub's 200 decoded as T
// and written back, so only T's members leave the server. A body that does not decode is an
// *undecodable naming what.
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

// undecodable is a trimmed read's 200 whose body does not decode as what the web app reads, which
// the proxy answers 502 GITHUB_UPSTREAM: its words name what GitHub answered, and the log line also
// says why.
type undecodable struct {
	what string
	err  error
}

// answer is the words the reader is answered with.
func (u *undecodable) answer() string {
	return "GitHub answered the " + u.what + " with a body that does not decode"
}

func (u *undecodable) Error() string { return u.answer() + ": " + u.err.Error() }
func (u *undecodable) Unwrap() error { return u.err }

// Gate is the proxy's gate's answer for one read of a repository: Hidden, whether the person
// asking may not see it, and Held, whether the read is held to it (githubapp.HoldToRepository), so
// that a redirect GitHub answers with is followed to that repository alone. With no private project
// and no limited member nothing is hidden and nothing held, and the proxy reads every repository
// and follows GitHub's redirects as it did before a project could be private.
type Gate struct {
	Hidden, Held bool
}

// ProxyREST answers GET Prefix<path> with GitHub's answer to GET /<path>, read with an
// installation token of the App installation covering the path's repository. A workflow-runs or
// check-runs read GitHub answers 200 is trimmed to workflowRuns or checkRuns, and a body that does
// not decode as such is 502 GITHUB_UPSTREAM; every other answer, and a trimmed read's answer of any
// other status, passes through as GitHub sent it, but a rate limit. Any other method is 405; a
// path the web app does not read, or a query its kind does not take, is 404 GITHUB_PATH_REFUSED;
// a repository the App is not installed on, or a deployment with no App key, is 503
// GITHUB_TOKEN_UNAVAILABLE, and so is a held read (Gate.Held) GitHub redirects to any repository
// but the one the path names (githubapp.ErrRedirectedOffRepository), whose redirect is not
// followed. A rate limit is 503 GITHUB_RATE_LIMITED with Retry-After: GitHub's answer to the token
// mint or to the read, or a limit another request or process already met (githubapp.Limits), in
// which case GitHub is not asked. A failed token mint or read is logged at WARN, but for a reader
// that closed its request first, whose access-log line says 499 instead
// (accesslog.ClosedByClient). The caller has already established that a person is asking.
//
// gate answers, for the repository the path names (its owner and name as the path spells them),
// whether the person asking may not see it and whether the read is held to it (Gate); an error
// from it is logged and answered 500 INTERNAL. It is asked before GitHub is sent anything, and
// after the one answer every repository shares, a deployment with no App key's. A hidden
// repository sends GitHub no request (no installation lookup, no token mint, no read) and answers
// what a repository the App is not installed on answers when GitHub is not asked either: that the
// App is not installed on it while the cache remembers it as one (responseCache.knownAbsent), else
// the rate limit while a limit is in force on the App's scope (githubapp.Client.HeldLimit), where
// the installation lookup of an uninstalled repository is held unsent, and otherwise that the App
// is not installed on it. A held read keeps its answers, its shared reads and the repositories it
// found with no installation apart from those of the reads that are not held (responseKey.held),
// since those follow GitHub's redirects.
func ProxyREST(w http.ResponseWriter, r *http.Request, client *githubapp.Client, gate func(owner, repo string) (Gate, error)) {
	proxyREST(w, r, client, gate, proxyResponses)
}

func proxyREST(w http.ResponseWriter, r *http.Request, client *githubapp.Client, gate func(owner, repo string) (Gate, error), cache *responseCache) {
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		api.WriteJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "the GitHub proxy reads only: use GET", "code": codeMethodNotAllowed})
		return
	}
	path := strings.TrimPrefix(r.URL.Path, Prefix)
	match := readable.FindStringSubmatch(path)
	var read kind
	var group string
	if match != nil {
		read, group = kindOf(match)
	}
	if match == nil || match[1] == "." || match[1] == ".." || match[2] == "." || match[2] == ".." || !read.query(r.URL.RawQuery) {
		api.WriteJSON(w, http.StatusNotFound, map[string]string{"error": "the GitHub proxy reads a pull request, an issue, a commit's check runs or a commit's workflow runs only", "code": codePathRefused})
		return
	}
	owner, repo := match[1], match[2]
	// A nil client is the deployment with no App key (githubapp.ErrNoAppKey), which answers every
	// repository alike.
	if client == nil {
		unavailable(w, "the GitHub App is not configured")
		return
	}
	sight, err := gate(owner, repo)
	if err != nil {
		slog.Error("dispatch: GitHub proxy could not read whether the caller sees the repository", "repository", owner+"/"+repo, "error", err)
		api.WriteJSON(w, apicode.InternalError.Status(), map[string]string{"error": "internal server error", "code": apicode.InternalError.Name()})
		return
	}
	repository := responseKey{client: client, path: owner + "/" + repo, held: sight.Held}
	if cache.knownAbsent(repository) {
		notInstalled(w, owner, repo)
		return
	}
	if sight.Hidden {
		if limited := client.HeldLimit(r.Context(), githubapp.AppScope); limited != nil {
			rateLimited(w, limited)
			return
		}
		notInstalled(w, owner, repo)
		return
	}
	// A held read sends GitHub every request held to the repository the gate passed
	// (githubapp.HoldToRepository): GitHub redirects an old name of a renamed or transferred
	// repository to that repository as it is now, which the gate never read, so such a redirect is
	// not followed and answers as a repository the App is not installed on. A read that is not held
	// follows GitHub's redirects, as every read did before a project could be private.
	ctx := r.Context()
	if sight.Held {
		ctx = githubapp.HoldToRepository(ctx, owner, repo)
	}
	token, err := client.RepositoryToken(ctx, owner, repo)
	if limited, ok := githubapp.AsRateLimit(err); ok {
		rateLimited(w, limited)
		return
	}
	switch {
	// githubapp.ErrRedirectedOffRepository, a held installation lookup's refused redirect, wraps
	// ErrNoInstallation.
	case errors.Is(err, githubapp.ErrNoInstallation):
		cache.rememberAbsent(repository)
		notInstalled(w, owner, repo)
		return
	case err != nil:
		if !accesslog.ClosedByClient(w, err) {
			slog.Warn("dispatch: GitHub proxy could not mint an installation token", "repository", owner+"/"+repo, "error", err)
		}
		api.WriteJSON(w, http.StatusBadGateway, map[string]string{"error": "GitHub installation token: " + err.Error(), "code": codeUpstream})
		return
	}
	target := "/" + path
	if r.URL.RawQuery != "" {
		target += "?" + r.URL.RawQuery
	}
	limit := int64(proxyResponseLimit)
	if read.trim != nil {
		limit = trimmedResponseLimit
	}
	var stales func(path string) bool
	if read.stales != nil {
		stales = read.stales(owner, repo, group)
	}
	answer, err := cache.read(ctx, responseKey{client: client, path: target, held: sight.Held}, stales, func(ctx context.Context, etag string) (proxyResponse, error) {
		body, status, header, err := client.ReadConditionalWithin(ctx, token, target, etag, limit)
		if err == nil {
			if limited := githubapp.RateLimit(status, header, body); limited != nil {
				err = limited
			}
		}
		if err != nil {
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
	if limited, ok := githubapp.AsRateLimit(err); ok {
		rateLimited(w, limited)
		return
	}
	if errors.Is(err, githubapp.ErrRedirectedOffRepository) {
		notInstalled(w, owner, repo)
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

func unavailable(w http.ResponseWriter, message string) {
	api.WriteJSON(w, http.StatusServiceUnavailable, map[string]string{"error": message, "code": codeTokenUnavailable})
}

// notInstalled answers owner/repo as a repository the App is not installed on. A repository the
// viewer does not see answers through it too, so the two answers cannot differ.
func notInstalled(w http.ResponseWriter, owner, repo string) {
	unavailable(w, "the GitHub App is not installed on "+owner+"/"+repo)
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
