package githubapi

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/httpanswer"
	"github.com/sjawhar/envoy/internal/dispatch/platform/refusalform"
	"github.com/sjawhar/envoy/internal/dispatch/reponame"
	"github.com/sjawhar/envoy/internal/ratelimit"
)

const Prefix = "/api/github/rest/"

// GitHubProxyCaller is the caller kind of every call to GitHub the proxy makes, which the routes
// package tags apart from the API's (api.TagGitHubCalls).
const GitHubProxyCaller = "proxy"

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

var readable = regexp.MustCompile(`^repos/([A-Za-z0-9_.-]+)/([A-Za-z0-9_.-]+)/(?:(?<reference>pulls|issues)/[0-9]+|commits/(?<checks>` + commitid.AbbreviatedPattern(7) + `)/check-runs|(?<runs>actions/runs))$`)

var (
	referenceGroup = readable.SubexpIndex("reference")
	checksGroup    = readable.SubexpIndex("checks")
	runsGroup      = readable.SubexpIndex("runs")
)

var pageQuery = regexp.MustCompile(`^(per_page|page)=[0-9]+$`)

var workflowRunsQuery = regexp.MustCompile(`^(head_sha)=` + commitid.EitherCasePattern() + `$|^(per_page|page)=[0-9]+$`)

const workflowRunsCommit = "head_sha"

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
	// sharesSpellings is set where one answer serves every spelling of the repository's name,
	// which GitHub reads case-insensitively. A head's check runs and workflow runs keep their
	// spelling: a changed check-runs answer stales the workflow runs of its own spelling only.
	sharesSpellings bool
	sight           func(r *http.Request, reader Reader, repository string, match []string) (Sight, error)
	answeredSight   func(ctx context.Context, reader Reader, answer proxyResponse) (Sight, error)
	missing         func(match []string) proxyResponse
}

var headPermissions = []string{"checks", "actions"}

var kinds = []kind{
	{
		group:           referenceGroup,
		query:           func(rawQuery string) bool { return rawQuery == "" },
		stored:          storedPullRequest,
		permissions:     []string{"pull_requests"},
		sharesSpellings: true,
		sight:           sightOfNumber,
		answeredSight:   answeredSightOfNumber,
		missing:         missingNumber,
	},
	{
		group:       checksGroup,
		query:       func(rawQuery string) bool { return queryHolds(rawQuery, pageQuery, "") },
		trim:        trimmedTo[checkRuns]("check runs"),
		stales:      workflowRunsOfCommit,
		stored:      storedCheckRuns,
		permissions: headPermissions,
		sight: func(r *http.Request, reader Reader, repository string, match []string) (Sight, error) {
			return reader.Commit(r.Context(), repository, match[checksGroup])
		},
		missing: func(match []string) proxyResponse {
			return gitHubRefusal(http.StatusUnprocessableEntity, "No commit found for SHA: "+match[checksGroup], "checks/runs#list-check-runs-for-a-git-reference")
		},
	},
	{
		group:       runsGroup,
		query:       workflowRunsOfOneCommit,
		trim:        trimmedTo[workflowRuns]("workflow runs"),
		stored:      storedWorkflowRuns,
		permissions: headPermissions,
		sight: func(r *http.Request, reader Reader, repository string, _ []string) (Sight, error) {
			return reader.Commit(r.Context(), repository, r.URL.Query().Get(workflowRunsCommit))
		},
		missing: func([]string) proxyResponse {
			return proxyResponse{status: http.StatusOK, contentType: "application/json", body: []byte(`{"total_count":0,"workflow_runs":[]}` + "\n")}
		},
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
// holds none), else from GitHub as the App's installation.
//
// Requests for one path, or for one pull request or issue in any case of its repository's name,
// share one read of GitHub, by a flight of its own and not by singleflight: an answer that outdates
// other paths also marks the reads of them that still run as stale, and singleflight shows neither
// the keys that run nor a call's state.
//
// What reader hides (nil hides nothing) answers what GitHub answers for a number or a commit that it
// does not have, or for a repository that it does not know, before the facts or GitHub are asked. So
// does a pull request or an issue that reader hides by its title or its branch, as GitHub answers them.
//
// GitHub sends a read under a repository's old name, or of an issue that moved, on to another address. What reader hides at the
// address that answered answers as missing too, whatever GitHub answered there, a failure included. Where GitHub fails to name the
// repository that answered, that failure is the answer, whether reader hides the repository or not.
func ProxyREST(w http.ResponseWriter, r *http.Request, client *githubapp.Client, facts Facts, reader Reader) {
	proxyREST(w, r, client, facts, reader, proxyResponses)
}

func proxyREST(w http.ResponseWriter, r *http.Request, client *githubapp.Client, facts Facts, reader Reader, cache *responseCache) {
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		apirefusal.Write(w, r, refusalform.V1, apicode.MethodNotAllowed, "the GitHub proxy reads only: use GET")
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
	if _, _, err := reponame.ParseGitHubRepo(name); err != nil || !read.query(r.URL.RawQuery) {
		refusePath(w, r)
		return
	}
	if reader != nil && answeredHidden(w, r, reader, read, name, match) {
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
	token, grants, err := client.RepositoryTokenGrants(r.Context(), owner, repo)
	if limited, ok := githubapp.AsRateLimit(err); ok {
		rateLimited(w, r, target, limited)
		return
	}
	switch {
	case errors.Is(err, githubapp.ErrNoAppKey):
		slog.Warn("dispatch: GitHub proxy has no App key", "path", target)
		apirefusal.Write(w, r, refusalform.V1, apicode.GitHubTokenUnavailable, "the GitHub App is not configured")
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
		apirefusal.Write(w, r, refusalform.V1, apicode.GitHubUpstream, "GitHub installation token could not be minted")
		return
	}
	if facts != nil && read.stored != nil && r.Header.Get(SourceHeader) != SourceGitHub &&
		!slices.ContainsFunc(read.permissions, func(permission string) bool { return !grants.Reads(permission) }) {
		body, ok, err := read.stored(r.Context(), facts, storedTarget{repository: name, group: group, path: path, rawQuery: r.URL.RawQuery})
		switch {
		case err != nil:
			if !accesslog.ClosedByClient(w, err) {
				slog.Warn("dispatch: GitHub proxy could not read the stored facts, so it reads GitHub",
					append([]any{"path", target}, apirefusal.LogFields(err)...)...)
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
	fetch := func(target string, trim func(body []byte) ([]byte, error)) func(context.Context, string) (proxyResponse, error) {
		limit := int64(proxyResponseLimit)
		if trim != nil {
			limit = trimmedResponseLimit
		}
		return func(ctx context.Context, etag string) (proxyResponse, error) {
			body, status, header, final, err := client.ReadConditionalWithin(ctx, token, target, etag, limit)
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
	nameOf := func(id string) (string, error) {
		target := "/repositories/" + id
		httpanswer.DeclareReadBound(w, cache.readTimeout+httpanswer.OwnBoundMargin)
		answer, err := cache.read(r.Context(), responseKey{client: client, path: target}, nil, fetch(target, trimmedTo[namedRepository]("repository")))
		if answeredFailure(w, r, target, answer, err) {
			return "", errAnswered
		}
		var named namedRepository
		if answer.status != http.StatusOK || json.Unmarshal(answer.body, &named) != nil || named.FullName == "" {
			slog.Warn("dispatch: GitHub names no repository for a redirected read, so the proxy answers it as missing", "path", target, "status", answer.status)
		}
		return named.FullName, nil
	}
	unseen := func(sight Sight, err error) bool {
		return errors.Is(err, errAnswered) || answeredUnseen(w, r, read, name, match, sight, err)
	}
	ask := func(target string) (answer proxyRead, answered bool) {
		httpanswer.DeclareReadBound(w, cache.readTimeout+httpanswer.OwnBoundMargin)
		key := responseKey{client: client, path: target}
		if read.sharesSpellings {
			key.path = "/repos/" + strings.ToLower(name) + strings.TrimPrefix(target, "/repos/"+name)
		}
		answer, err := cache.read(r.Context(), key, stales, fetch(target, read.trim))
		if reader != nil && answer.final != "" && unseen(redirectedSight(r, reader, read, target, answer.final, nameOf)) {
			return answer, true
		}
		return answer, answeredFailure(w, r, target, answer, err)
	}
	answer, answered := ask(target)
	if answered {
		return
	}
	if reader != nil && read.answeredSight != nil && answer.status == http.StatusOK {
		if unseen(read.answeredSight(r.Context(), reader, answer.proxyResponse)) {
			return
		}
		if match[referenceGroup] != "" && answersPullAsIssue(answer.proxyResponse) {
			pull, answered := ask("/repos/" + name + "/pulls/" + numberNamed(match))
			if answered {
				return
			}
			if pull.status != http.StatusOK {
				pull.write(w)
				return
			}
			if unseen(read.answeredSight(r.Context(), reader, pull.proxyResponse)) {
				return
			}
		}
	}
	answer.write(w)
}

func (p proxyRead) kept() bool { return p.failedStatus != 0 || p.failedErr != nil }

func (p proxyRead) write(w http.ResponseWriter) {
	if p.kept() {
		w.Header().Set("Age", strconv.FormatInt(int64(p.keptAge/time.Second), 10))
	}
	p.proxyResponse.write(w)
}

func answeredFailure(w http.ResponseWriter, r *http.Request, target string, answer proxyRead, err error) bool {
	if answer.kept() {
		seconds := int64(answer.keptAge / time.Second)
		const kept = "dispatch: GitHub proxy served a kept answer"
		if answer.failedErr != nil {
			slog.Warn(kept, append([]any{"path", target, "age_seconds", seconds}, apirefusal.LogFields(answer.failedErr)...)...)
		} else {
			slog.Warn(kept, "path", target, "age_seconds", seconds, "status", answer.failedStatus)
		}
	} else if limited, ok := githubapp.AsRateLimit(err); ok {
		rateLimited(w, r, target, limited)
		return true
	}
	if answer.status/100 == 5 {
		slog.Warn("dispatch: GitHub proxy read failed", "path", target, "status", answer.status)
		apirefusal.Write(w, r, refusalform.V1, apicode.GitHubUpstream, "GitHub answered "+strconv.Itoa(answer.status))
		return true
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
			message = tooLarge.LimitText()
		case errors.As(err, &bad):
			message = bad.answer()
		}
		apirefusal.Write(w, r, refusalform.V1, apicode.GitHubUpstream, message)
		return true
	}
	return false
}

func refusePath(w http.ResponseWriter, r *http.Request) {
	apirefusal.Write(w, r, refusalform.V1, apicode.GitHubPathRefused, "the GitHub proxy reads a pull request, an issue, a commit's check runs or a commit's workflow runs only")
}

func appNotInstalled(w http.ResponseWriter, r *http.Request, repository string, suspended bool) {
	var message string
	if suspended {
		message = "the GitHub App installation on " + repository + " is suspended"
	} else {
		message = "the GitHub App is not installed on " + repository
	}
	apirefusal.Write(w, r, refusalform.V1, apicode.GitHubAppNotInstalled, message)
}

func rateLimited(w http.ResponseWriter, r *http.Request, path string, limited *githubapp.RateLimitError) {
	slog.Warn("dispatch: GitHub proxy answered a rate limit", append([]any{"path", path}, apirefusal.LogFields(limited)...)...)
	seconds := strconv.Itoa(ratelimit.RetryAfterSeconds(limited.Wait))
	w.Header().Set("Retry-After", seconds)
	apirefusal.Write(w, r, refusalform.V1, apicode.GitHubRateLimited, "GitHub rate-limited the App; retry after "+seconds+"s")
}
