// Package rules decides, for a call the gateway receives, which route it reads and whether its
// caller may make it: the route's kind, its repository and whether its answer can never change
// (Classify); the token it goes out on and whether GitHub's accepted permissions must be checked
// against the caller's afterwards (Authorize); and that check (ParseAccepted, Satisfies). It reads
// no network and holds no state, so every rule is a function a test calls.
package rules

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

// Host is the GitHub host a call is for.
type Host string

const (
	HostAPI     Host = "api"     // api.github.com
	HostUploads Host = "uploads" // uploads.github.com
)

// Request is what Classify reads of a call: its host, its method, its path as escaped on the wire,
// its raw query, and its Accept and X-GitHub-Api-Version.
type Request struct {
	Host                                       Host
	Method, RawPath, Query, Accept, APIVersion string
}

// RouteKind is the part of GitHub's API a route reads, which decides how a grant's scope applies.
type RouteKind int

const (
	RouteRepo         RouteKind = iota + 1 // /repos/{owner}/{repo} and below
	RouteRepoByID                          // /repositories/{id} and below, which names its repository by id
	RouteAccount                           // /user, /users/{username}, /orgs/{org} and below
	RouteInstallation                      // /installation and below
	RouteApp                               // /app and /app-manifests, the App's own routes
	RouteGraphQL                           // /graphql
	RouteSearch                            // /search and below
	RouteRateLimit                         // /rate_limit
	RouteOther                             // every other path
)

// Immutability says whether a route's 200 can ever change.
type Immutability int

const (
	Mutable         Immutability = iota
	ImmutableAlways              // a read whose URL names its content by full SHA
)

// Route is a call as Classify reads it. Template is a fixed string for each shape GitHub documents
// that the gateway knows ("other" for any other), so a metric label made of it holds no value of a
// call. Owner and Repo are a RouteRepo's, lowercase; RepoID a RouteRepoByID's.
type Route struct {
	Template    string
	Kind        RouteKind
	Owner, Repo string
	RepoID      int64
	Read        bool // GET or HEAD
	Immutable   Immutability
}

// ErrPathRefused is the error of every path Classify refuses: one that does not begin with a slash,
// holds an empty segment (a doubled or trailing slash), an encoded slash or backslash, a dot
// segment, a control character or a percent sign that encodes nothing, names a repository by a name
// GitHub does not give one or by an id that is no positive number, or carries a query that does not
// parse. Each is a spelling GitHub and the gateway could read as two different paths.
var ErrPathRefused = errors.New("the gateway refuses the path")

func refusePath(format string, args ...any) error {
	return fmt.Errorf("%w: "+format, append([]any{ErrPathRefused}, args...)...)
}

// Classify reads a call's route.
func Classify(r Request) (Route, error) {
	segs, err := pathSegments(r.RawPath)
	if err != nil {
		return Route{}, err
	}
	query, err := url.ParseQuery(r.Query)
	if err != nil {
		return Route{}, refusePath("the query does not parse: %v", err)
	}
	rt := Route{Template: "other", Kind: RouteOther, Read: r.Method == http.MethodGet || r.Method == http.MethodHead}
	switch {
	case len(segs) == 0:
		rt.Template = "/"
	case segs[0] == "repos" && len(segs) >= 3:
		if !repositoryName(segs[1]) || !repositoryName(segs[2]) {
			return Route{}, refusePath("%q/%q is no repository name GitHub gives", segs[1], segs[2])
		}
		rt.Kind, rt.Owner, rt.Repo = RouteRepo, asciiLower(segs[1]), asciiLower(segs[2])
		rt.Template, rt.Immutable = repositoryRoute("/repos/{owner}/{repo}", segs[3:], query, rt.Read)
	case segs[0] == "repositories" && len(segs) >= 2:
		id, err := strconv.ParseInt(segs[1], 10, 64)
		if err != nil || id <= 0 || strconv.FormatInt(id, 10) != segs[1] {
			return Route{}, refusePath("repository id %q is no positive number", segs[1])
		}
		rt.Kind, rt.RepoID = RouteRepoByID, id
		rt.Template, rt.Immutable = repositoryRoute("/repositories/{id}", segs[2:], query, rt.Read)
	case segs[0] == "app" || segs[0] == "app-manifests":
		rt.Kind, rt.Template = RouteApp, known(appTemplates, segs)
	case segs[0] == "installation":
		rt.Kind, rt.Template = RouteInstallation, known(installationTemplates, segs)
	case segs[0] == "search":
		rt.Kind, rt.Template = RouteSearch, known(searchTemplates, segs)
	case len(segs) == 1 && segs[0] == "rate_limit":
		rt.Kind, rt.Template = RouteRateLimit, "/rate_limit"
	case len(segs) == 1 && segs[0] == "graphql":
		rt.Kind, rt.Template = RouteGraphQL, "/graphql"
	case segs[0] == "user", segs[0] == "users" && len(segs) >= 2, segs[0] == "orgs" && len(segs) >= 2:
		rt.Kind, rt.Template = RouteAccount, known(accountTemplates, segs)
	default:
		rt.Template = known(otherTemplates, segs)
	}
	return rt, nil
}

// pathSegments splits an escaped path into its decoded segments, refusing every spelling
// ErrPathRefused names. "/" alone has none.
func pathSegments(raw string) ([]string, error) {
	if raw == "/" {
		return nil, nil
	}
	if !strings.HasPrefix(raw, "/") {
		return nil, refusePath("%q does not begin with a slash", raw)
	}
	parts := strings.Split(raw[1:], "/")
	for i, part := range parts {
		if part == "" {
			return nil, refusePath("%q holds an empty segment", raw)
		}
		lower := strings.ToLower(part)
		if strings.Contains(lower, "%2f") || strings.Contains(lower, "%5c") {
			return nil, refusePath("%q holds an encoded slash or backslash", raw)
		}
		for _, b := range []byte(part) {
			if b <= ' ' || b == 0x7f || b == '\\' {
				return nil, refusePath("%q holds a byte no escaped path holds", raw)
			}
		}
		decoded, err := url.PathUnescape(part)
		if err != nil {
			return nil, refusePath("%q does not unescape: %v", raw, err)
		}
		if decoded == "." || decoded == ".." {
			return nil, refusePath("%q holds a dot segment", raw)
		}
		for _, b := range []byte(decoded) {
			if b < ' ' || b == 0x7f {
				return nil, refusePath("%q holds a control character", raw)
			}
		}
		parts[i] = decoded
	}
	return parts, nil
}

// repositoryName reports whether s is an owner or a repository name as GitHub gives them: ASCII
// letters, digits, '-', '_' and '.', so that no case folding but ASCII's can make two names one.
func repositoryName(s string) bool {
	for _, c := range []byte(s) {
		if !('a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || '0' <= c && c <= '9' || c == '-' || c == '_' || c == '.') {
			return false
		}
	}
	return s != ""
}

func asciiLower(s string) string {
	b := []byte(s)
	for i, c := range b {
		if 'A' <= c && c <= 'Z' {
			b[i] = c + 'a' - 'A'
		}
	}
	return string(b)
}

// repositoryRoute is the template and the immutability of the segments below a repository's root,
// which prefix names.
func repositoryRoute(prefix string, rest []string, query url.Values, read bool) (string, Immutability) {
	for _, tmpl := range repositoryTemplates {
		vars, ok := tmpl.match(rest)
		if !ok {
			continue
		}
		template := prefix
		if tmpl.pattern != "" {
			template += "/" + tmpl.label
		}
		if !read {
			return template, Mutable
		}
		return template, immutability(tmpl.pattern, vars, query)
	}
	return "other", Mutable
}

// immutability is the rule of what a read's URL names by full SHA, whose 200 is the same forever:
// a compare of two full SHAs, a commit, a file's contents at a full SHA, and a git object. A
// branch, a tag or a short SHA names what can move; every other route, logs and attempts among
// them, answers what can change.
func immutability(pattern string, vars map[string]string, query url.Values) Immutability {
	full := false
	switch pattern {
	case "compare/{basehead}":
		full = fullSHAPair(vars["basehead"])
	case "commits/{ref}":
		full = fullSHA(vars["ref"])
	case "contents/{path...}":
		refs := query["ref"]
		full = len(refs) == 1 && fullSHA(refs[0])
	case "git/blobs/{file_sha}", "git/trees/{tree_sha}", "git/commits/{commit_sha}", "git/tags/{tag_sha}":
		for _, v := range vars {
			full = fullSHA(v)
		}
	}
	if full {
		return ImmutableAlways
	}
	return Mutable
}

// fullSHA reports whether s is a whole object name in lowercase hex: SHA-1's 40 digits or
// SHA-256's 64.
func fullSHA(s string) bool {
	if len(s) != 40 && len(s) != 64 {
		return false
	}
	for _, c := range []byte(s) {
		if !('0' <= c && c <= '9' || 'a' <= c && c <= 'f') {
			return false
		}
	}
	return true
}

// fullSHAPair reports whether a compare's {base}...{head} or {base}..{head} names two full SHAs of
// one hash.
func fullSHAPair(basehead string) bool {
	base, head, ok := strings.Cut(basehead, "...")
	if !ok {
		base, head, ok = strings.Cut(basehead, "..")
	}
	return ok && fullSHA(base) && fullSHA(head) && len(base) == len(head)
}

// template is a route shape: literal segments, "{name}" for one segment, and a last "{name...}"
// for one or more. Its label is the pattern with "{name...}" written "{name}".
type template struct {
	pattern, label string
	segs           []string
}

func templates(patterns ...string) []template {
	out := make([]template, len(patterns))
	for i, p := range patterns {
		out[i] = template{pattern: p, label: strings.ReplaceAll(p, "...}", "}")}
		if p != "" {
			out[i].segs = strings.Split(p, "/")
		}
	}
	return out
}

// match reports whether segs have the template's shape, and the values of its variables.
func (t template) match(segs []string) (map[string]string, bool) {
	vars := map[string]string{}
	for i, s := range t.segs {
		if name, ok := strings.CutSuffix(strings.TrimPrefix(s, "{"), "...}"); ok && strings.HasPrefix(s, "{") {
			if i >= len(segs) {
				return nil, false
			}
			vars[name] = strings.Join(segs[i:], "/")
			return vars, true
		}
		if i >= len(segs) {
			return nil, false
		}
		if strings.HasPrefix(s, "{") {
			vars[strings.Trim(s, "{}")] = segs[i]
		} else if s != segs[i] {
			return nil, false
		}
	}
	return vars, len(segs) == len(t.segs)
}

// known is the label of the first of ts whose pattern, a whole path here, segs match, or "other".
func known(ts []template, segs []string) string {
	for _, t := range ts {
		if _, ok := t.match(segs); ok {
			return "/" + t.label
		}
	}
	return "other"
}

// repositoryTemplates are the routes below a repository's root that the gateway labels, each more
// specific one before a variable one it would also match. A route of no shape here is labelled
// "other" and is still a route of its repository.
var repositoryTemplates = templates(
	"",
	"compare/{basehead}",
	"commits", "commits/{ref}", "commits/{ref}/check-runs", "commits/{ref}/check-suites", "commits/{ref}/status",
	"commits/{ref}/statuses", "commits/{ref}/pulls", "commits/{ref}/comments",
	"contents", "contents/{path...}", "readme", "readme/{dir...}",
	"git/blobs/{file_sha}", "git/trees/{tree_sha}", "git/commits/{commit_sha}", "git/tags/{tag_sha}",
	"git/ref/{ref...}", "git/refs", "git/refs/{ref...}", "git/matching-refs/{ref...}",
	"branches", "branches/{branch...}", "tags", "tarball/{ref...}", "zipball/{ref...}",
	"releases", "releases/latest", "releases/tags/{tag}", "releases/{release_id}", "releases/{release_id}/assets",
	"pulls", "pulls/comments", "pulls/comments/{comment_id}", "pulls/{pull_number}", "pulls/{pull_number}/files",
	"pulls/{pull_number}/commits", "pulls/{pull_number}/reviews", "pulls/{pull_number}/reviews/{review_id}",
	"pulls/{pull_number}/reviews/{review_id}/comments", "pulls/{pull_number}/comments",
	"pulls/{pull_number}/requested_reviewers", "pulls/{pull_number}/merge",
	"issues", "issues/comments", "issues/comments/{comment_id}", "issues/events", "issues/{issue_number}",
	"issues/{issue_number}/comments", "issues/{issue_number}/events", "issues/{issue_number}/labels",
	"issues/{issue_number}/timeline",
	"labels", "labels/{name}", "milestones", "milestones/{milestone_number}",
	"check-runs/{check_run_id}", "check-runs/{check_run_id}/annotations", "check-suites/{check_suite_id}",
	"check-suites/{check_suite_id}/check-runs", "statuses/{sha}",
	"actions/runs", "actions/runs/{run_id}", "actions/runs/{run_id}/attempts/{attempt_number}",
	"actions/runs/{run_id}/attempts/{attempt_number}/jobs", "actions/runs/{run_id}/attempts/{attempt_number}/logs",
	"actions/runs/{run_id}/jobs", "actions/runs/{run_id}/logs", "actions/runs/{run_id}/artifacts",
	"actions/runs/{run_id}/timing", "actions/jobs/{job_id}", "actions/jobs/{job_id}/logs",
	"actions/artifacts", "actions/artifacts/{artifact_id}", "actions/artifacts/{artifact_id}/{archive_format}",
	"actions/workflows", "actions/workflows/{workflow_id}", "actions/workflows/{workflow_id}/runs",
	"actions/variables", "actions/variables/{name}",
	"collaborators", "collaborators/{username}/permission", "contributors", "deployments",
	"deployments/{deployment_id}/statuses", "environments", "events", "forks", "hooks", "languages", "license",
	"rulesets", "rules/branches/{branch...}", "teams", "topics",
)

var appTemplates = templates(
	"app", "app/installations", "app/installations/{installation_id}", "app/installations/{installation_id}/access_tokens",
)

var installationTemplates = templates("installation/repositories", "installation/token")

var searchTemplates = templates(
	"search/code", "search/commits", "search/issues", "search/labels", "search/repositories", "search/topics", "search/users",
)

var accountTemplates = templates(
	"user", "user/installations", "user/orgs", "user/repos",
	"users/{username}", "users/{username}/repos", "users/{username}/orgs",
	"orgs/{org}", "orgs/{org}/repos", "orgs/{org}/members", "orgs/{org}/teams", "orgs/{org}/installation",
)

var otherTemplates = templates("meta", "octocat", "zen", "emojis", "versions")
