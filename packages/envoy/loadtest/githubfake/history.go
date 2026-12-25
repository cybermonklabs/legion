package githubfake

import "time"

// HistoryPath takes a History (POST): each repository it names is answered from that history from
// then on, in place of what the fake held for it. MovesPath takes a Move (POST), RulesPath a Rule
// (POST), and CIMadePath answers, to a GET, when every head's CI was last made. GitHub has none of
// these paths, so no request of the server's reaches them, and the fake counts no request to them.
const (
	HistoryPath = "/_githubfake/history"
	MovesPath   = "/_githubfake/moves"
	RulesPath   = "/_githubfake/rules"
)

// History is one modelled history of some repositories: the commits, branches and pull requests
// the fake answers each read of them from, and the events a load test feeds describe.
type History struct {
	Repositories []RepositoryHistory `json:"repositories"`
}

// RepositoryHistory is one repository's history: its commits, each after its parents, the commit
// each branch is at when the fake is told it, and its pull requests. A commit no branch reaches
// is still a commit the fake answers, as GitHub answers a commit of a deleted branch, until a
// Move puts it on one.
type RepositoryHistory struct {
	Repository    string            `json:"repo"`
	DefaultBranch string            `json:"default_branch"`
	Commits       []Commit          `json:"commits"`
	Branches      map[string]string `json:"branches"`
	Pulls         []Pull            `json:"pulls"`
}

// Commit is one commit: its sha, its parents (the first the branch it was made on), its message
// and when it was made.
type Commit struct {
	SHA     string    `json:"sha"`
	Parents []string  `json:"parents"`
	Message string    `json:"message"`
	At      time.Time `json:"at"`
}

// Pull is one pull request: its own commits, oldest first, the last of them its head; the branch
// it merges into; its state (open, closed or merged); and, merged, its merge commit, when it
// merged and who merged it.
type Pull struct {
	Number      int       `json:"number"`
	Title       string    `json:"title"`
	Author      string    `json:"author"`
	HeadRef     string    `json:"head_ref"`
	BaseRef     string    `json:"base_ref"`
	Commits     []string  `json:"commits"`
	State       string    `json:"state"`
	MergeCommit string    `json:"merge_commit,omitempty"`
	MergedAt    time.Time `json:"merged_at,omitzero"`
}

// Move puts a branch of a repository the fake holds a history of at Tip, a commit of that
// history: a push, forced or not, as GitHub records it. With Merge, the move is the merge of that
// pull request, whose merge commit Tip is.
type Move struct {
	Repository string     `json:"repo"`
	Branch     string     `json:"branch"`
	Tip        string     `json:"tip"`
	Merge      *MoveMerge `json:"merge,omitempty"`
}

// MoveMerge is the pull request a Move merges, who merged it and when.
type MoveMerge struct {
	Number int       `json:"number"`
	Author string    `json:"author"`
	At     time.Time `json:"at"`
}

// MoveRecord is one move of a branch the fake took, as a GET of MovesPath lists them in the order
// it took them: a Move, or a merge it was told of (MergesPath) that moved its base, with the pull
// request it merged (Merge, 0 for a push), the commit the branch moved to and when the fake took it.
type MoveRecord struct {
	Repository string    `json:"repo"`
	Branch     string    `json:"branch"`
	Tip        string    `json:"tip"`
	Merge      int       `json:"merge,omitempty"`
	At         time.Time `json:"at"`
}

// Rule counts the requests of one route class (as Counts.Requests names classes) to one
// repository whose path after the repository names each of Names (Match "all", the default) or
// one of them (Match "any"), and answers the first Times of them Status in place of the read.
// Status 0 only counts; a rule with a Status and no Times is refused. A rule armed under an ID
// another rule holds replaces it.
type Rule struct {
	ID         string   `json:"id"`
	Class      string   `json:"class"`
	Repository string   `json:"repo"`
	Names      []string `json:"names"`
	Match      string   `json:"match,omitempty"`
	Status     int      `json:"status,omitempty"`
	Times      int      `json:"times,omitempty"`
}

// The two ways a Rule matches its Names.
const (
	RuleMatchAll = "all"
	RuleMatchAny = "any"
)

// RuleCounts is what one rule has counted since it was armed: the requests it matched, and of
// them those it answered its Status.
type RuleCounts struct {
	Matched int `json:"matched"`
	Refused int `json:"refused"`
}

// The dependencies of a results answer each request is counted under (Counts.Dependencies): a
// head's CI (check runs, check suites, workflow runs and jobs, commit statuses), a commit's pull
// requests, a repository's default branch (GET /repos/{owner}/{repo}), a pull request's merge
// state (GET .../pulls/{number}), commit messages (a pull request's commits, a commit, and a
// comparison of 100 or more commits a page), whether a commit is on a branch (a comparison of
// fewer a page with a branch on one side, and a branch's ref), a comparison of two fixed commits
// in the one shape a results read may send (per_page=1&page=2 and nothing else), a comparison of
// two fixed commits of fewer than 100 a page in any other shape, the App's token path
// (installations and token mints), and every other request.
const (
	DependencyCI                  = "ci"
	DependencyCommitPulls         = "commit_pulls"
	DependencyDefaultBranch       = "default_branch"
	DependencyMergeState          = "merge_state"
	DependencyCommitMessages      = "commit_messages"
	DependencyOnBranch            = "on_branch"
	DependencyFixedComparison     = "fixed_comparison"
	DependencyComparisonOtherPage = "comparison_other_page"
	DependencyToken               = "token"
	DependencyOther               = "other"
)
