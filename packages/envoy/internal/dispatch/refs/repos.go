package refs

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
)

// The two halves of a repository GitHub could hold, copied from the daemon's own reading of the
// same grammar (packages/daemon/internal/ghrepo's ownerName and repositoryName): packages/envoy
// cannot import packages/daemon, and the two gates of one product must hold a repository to one
// rule, so the rule is written out here with its source named, once for the whole server
// (SplitGitHubRepo names the places that read it, and GitHubOwnerPattern and GitHubNamePattern
// hold it for a SQL pattern as well). An owner is a letter or digit and then up to 38 letters,
// digits, hyphens and underscores, which is looser than GitHub's sign-up form on purpose: that
// form's rule, single hyphens with none leading or trailing, binds new accounts alone, and GitHub
// still serves a login with a doubled hyphen (`hello--world`, the organisation `foo--bar`), one
// ending in a hyphen (`ArtOfCode-`) and a managed user's `_<shortcode>` (`mona-cat_octo`), whose
// repositories an issue has to be able to name. A repository's own name is 1 to 100 letters,
// digits, `.`, `-` and `_`, the most GitHub allows. The pattern holds the characters alone and
// gitHubName the 100, where the daemon's pattern holds both: that is where the bound is written,
// not a difference in the names either rule takes, since each puts the bound to the name as it is
// given. A route bounds the name it stores because it lower-cases the name and trims one `.git`
// off it (ExternalRepo) before it puts the name to this rule: `acme/<100 characters>.git`
// is written for that repository and stored as its 100 characters. The names the two rules take
// differ in two places, both in a trailing `.git`, which a clone URL carries and GitHub strips
// from a name at creation, and in nothing else. The daemon's ghrepo.Parse refuses every name
// that ends in a lower-case `.git`, where this rule takes one that passes it as it is and once
// that `.git` is trimmed (SplitGitHubRepo), since a name stored can still end in one: a route
// trims one `.git` and no more, so `acme/x.git.git` written is `acme/x.git` stored, which this
// rule takes and Parse refuses. And this rule finds that suffix in any letter case, lower-casing
// the name before it trims (`strings.ToLower` before `strings.TrimSuffix`), where Parse finds a
// lower-case `.git` alone (`strings.CutSuffix`): `acme/x.GIT` is taken by both, here once `x`
// passes the rule too, and `acme/.GIT`, `acme/..GIT` and `acme/...GIT`, which are empty, `.` and
// `..` once that suffix is trimmed, are refused here and taken by Parse as they are. Both letter
// cases are written out in the patterns because the grammar is the grammar whatever the case, so
// a name GitHub holds is taken however it was typed. The two names `.` and `..`, which no working
// copy could hold and which a GitHub path reads as a dot segment, are refused beside the
// patterns, where a pattern would state them worse.
//
// GitHubOwnerPattern and GitHubNamePattern are the owner's and the name's patterns of the grammar
// above, neither anchored nor grouped, so that a Go regexp and a SQL one are built from one text
// and cannot hold a name to two rules: this package anchors them for its own reads, and a
// statement that matches a name in SQL puts them in its own pattern. They are written in what
// RE2 and Postgres' advanced regular expressions read alike, bracket expressions and a bounded
// repeat, and hold no quote, so they go into a SQL string literal as they are. The name's bound
// of 100 and the two names `.` and `..` are no part of them (gitHubName holds those).
const (
	GitHubOwnerPattern = `[A-Za-z0-9][A-Za-z0-9_-]{0,38}`
	GitHubNamePattern  = `[A-Za-z0-9._-]+`
)

var (
	repoOwnerPattern = regexp.MustCompile(`^` + GitHubOwnerPattern + `$`)
	repoNamePattern  = regexp.MustCompile(`^` + GitHubNamePattern + `$`)
)

// repoNameMax is the most characters GitHub allows in a repository's own name.
const repoNameMax = 100

// gitHubOwner answers whether owner is a login GitHub serves, by the grammar above.
func gitHubOwner(owner string) bool {
	return repoOwnerPattern.MatchString(owner)
}

// gitHubName answers whether name is a repository name GitHub allows, by the grammar above:
// 1 to 100 letters, digits, `.`, `-` and `_`, and neither `.` nor `..`. It reads one name as it
// is; SplitGitHubRepo puts a name to it as a GitHub path carries it and once one trailing `.git`
// is trimmed.
func gitHubName(name string) bool {
	return name != "." && name != ".." && len(name) <= repoNameMax && repoNamePattern.MatchString(name)
}

// ErrNotGitHubRepo is SplitGitHubRepo's refusal: a name no repository GitHub could hold is
// called, which no read of GitHub, made now or later, can find.
var ErrNotGitHubRepo = errors.New("not an owner/name GitHub allows")

// SplitGitHubRepo splits full, an `owner/name` as a GitHub path is built from it, into the two
// halves that path takes, each held to the names GitHub allows: the owner to gitHubOwner, and the
// name to gitHubName twice, as it is and once one trailing `.git` is trimmed. The bound is the
// name's as it goes into the path, so `acme/<96 characters>.git` is taken and
// `acme/<100 characters>.git`, whose name would reach GitHub as 104 characters, is refused. The
// trimmed name is held to the rule as well because GitHub strips a trailing `.git` from a name at
// creation, and a name Dispatch stores can end in one (ExternalRepo trims one `.git` and no
// more): `acme/.git.git` and `acme/...git.git` written are `acme/.git` and `acme/...git` stored,
// which are empty and `..` once that `.git` is trimmed, so no repository GitHub holds is called
// by them, and this refuses them. A route that takes a name from a person canonicalises it first
// and puts the form it stores to this (ParseGitHubRepo), so a name written with the suffix is
// bounded as it is stored: `acme/<100 characters>.git` written is the 100 characters. The halves
// come back as full spells them, so a caller keeps its own case and its own suffix; the refusal
// is ErrNotGitHubRepo, naming full.
//
// It is the rule the routes and these readers read. The API routes that take a repository from a
// person put the canonical form they store to it and refuse a name it refuses, each through
// ParseGitHubRepo (api's parseSourceRepo, and parseIssueRepo, which an issue's own repository
// and a project's default repository are read by). Delivery, wherever it turns a stored name into a
// GitHub path, cireconcile's splitRepo, the architecture importer's resolve and api's readCIRuns
// each refuse one there, so a name stored before the routes held it to the rule, or by direct
// SQL, reaches GitHub through none of them. Delivery's linked pull requests
// (linkedPullRequestTerms) read a link's owner and name in SQL by the same patterns
// (GitHubOwnerPattern, GitHubNamePattern), and refuse a name of `.` or `..` there; a read that
// puts such a repository into a GitHub path splits it here. One reader does not put the name to
// it: the Legion metrics' readMergeTimes (legion/metrics/population.go) splits
// delivery_pull_requests.repo with strings.Cut into delivery.FetchPullRequest's path. Those rows
// are written from the names GitHub itself gives, so only a name planted there by direct SQL
// reaches GitHub through that read.
func SplitGitHubRepo(full string) (owner, name string, err error) {
	owner, name, found := strings.Cut(full, "/")
	if !found || !gitHubOwner(owner) || !gitHubName(name) || !gitHubName(strings.TrimSuffix(strings.ToLower(name), ".git")) {
		return "", "", fmt.Errorf("repository %q is %w: an owner of letters, digits, - and _, and a name of 1 to 100 letters, digits, ., - and _ that is not . or .., nor empty, . or .. once a trailing .git is trimmed", full, ErrNotGitHubRepo)
	}
	return owner, name, nil
}

// RepoKey is the key a repository's rows are compared by without case: repo in the form Dispatch
// stores one it reads (ParseExternalRepo, which lower-cases it and trims one trailing `.git` off
// its name), where repo has that shape, and else repo lower-cased. The results read keys each head
// of a check CI proves by it, and the architecture importer each version of a repository's CI
// checks map (ci_check_maps.repo) and the row that names the version in force
// (ci_check_map_heads.repo), so the read finds the rows the import stored.
func RepoKey(repo string) string {
	if parsed, ok := ParseExternalRepo(repo); ok {
		return parsed
	}
	return strings.ToLower(repo)
}
