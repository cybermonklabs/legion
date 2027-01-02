package displaymodel

import (
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// CheckLine is the short line of one check of an issue's Verification. CheckWithHeads holds the rest.
type CheckLine struct {
	BlockID         string           `json:"block_id"`
	Ref             string           `json:"ref"`
	Text            string           `json:"text"`
	TextTree        DisplayTree      `json:"text_tree,omitempty"`
	When            string           `json:"when"`
	Branches        []string         `json:"branches,omitempty"`
	Subject         string           `json:"subject,omitempty" enum:"code,production,graph"`
	Serves          []string         `json:"serves,omitempty"`
	Version         int              `json:"version"`
	Repo            string           `json:"repo,omitempty"`
	CIUnread        bool             `json:"ci_unread,omitempty" description:"True while the check's CI run, or that of any of its heads, is unread. Left out otherwise."`
	PassStands      *CheckPassStands `json:"pass_stands,omitempty" description:"Whether a pass of the check stands, and why not. It names no heads: include=check_heads gives those as subjects."`
	DecidingResults []DecidingResult `json:"deciding_results" description:"The results that tell the state of the check, newest first. They are not all its results: GET /api/v2/results lists those. The list holds the newest result, the results that pass_stands and the check's CI run name, and, of the results that count, the newest, the newest that is not retracted, the newest of these under the present words, and the newest of these at each commit that stands. So it holds a fixed number of results and one for each commit that stands. At a past time it holds the newest result alone."`
	ResultCount     int              `json:"result_count" description:"How many results are recorded for the check, as GET /api/v2/results with this issue and check counts them."`
}

// DecidingResult is a result in a CheckLine, without its texts and its actor.
type DecidingResult struct {
	ID              string     `json:"id"`
	Verdict         string     `json:"verdict" enum:"pass,fail"`
	CommitSHA       string     `json:"commit_sha"`
	CreatedAt       time.Time  `json:"created_at"`
	CommitAnswer    string     `json:"commit_answer,omitempty" enum:"at_basis,other_commit,unknown" description:"Where the result's commit stands: the answer of commit_stands in GET /api/v2/results?include=standing."`
	CheckWordsMoved *bool      `json:"check_words_moved,omitempty" description:"Whether the words of the check changed after the result."`
	NotCounted      string     `json:"not_counted,omitempty" description:"Why the result counts for nothing. Left out where it counts."`
	RetractedAt     *time.Time `json:"retracted_at,omitempty" description:"When the result was retracted. Left out where it was not."`
}

// CheckWithHeads is one check of an issue's Verification with every member of CheckBlock but its
// recorded results: what it was compared with, how it stands at each head, and the results that
// Dispatch reads from CI runs and records nowhere.
type CheckWithHeads struct {
	BlockID         string             `json:"block_id"`
	Ref             string             `json:"ref"`
	IssueKey        string             `json:"issue_key"`
	Repo            string             `json:"repo,omitempty"`
	ArtifactID      string             `json:"artifact_id"`
	Text            string             `json:"text"`
	TextTree        DisplayTree        `json:"text_tree,omitempty"`
	When            string             `json:"when"`
	Surface         string             `json:"surface"`
	Run             string             `json:"run"`
	NegativeControl string             `json:"negative_control"`
	Serves          []string           `json:"serves,omitempty"`
	Branches        []string           `json:"branches,omitempty"`
	CICheck         string             `json:"ci_check,omitempty"`
	CIRepo          string             `json:"ci_repo,omitempty"`
	Subject         string             `json:"subject,omitempty" enum:"code,production,graph"`
	Program         string             `json:"program,omitempty"`
	CI              *model.CheckCI     `json:"ci,omitempty"`
	CIUnread        bool               `json:"ci_unread,omitempty" description:"True while the check's ci, or the CI of any of its heads, is unread. Left out otherwise."`
	Version         int                `json:"version"`
	SHA256          string             `json:"sha256"`
	CIResults       []CheckResult      `json:"ci_results" description:"The results that Dispatch reads from the CI runs of the check, one for each head that has one. GET /api/v2/results does not list them, since they are not recorded."`
	ResultCount     int                `json:"result_count" description:"How many results are recorded for the check, as GET /api/v2/results with this issue and check counts them. It counts none of ci_results."`
	ComparedWith    []model.CheckBasis `json:"compared_with,omitzero" description:"The commits that the check's results are compared with."`
	ComparedNothing string             `json:"compared_nothing,omitempty" enum:"no_pull_request,no_repository,repository_unreadable,no_github_reader,read_failed,not_merged,no_pull_request_on_branches" description:"Why there is nothing to compare the results with."`
	PassStands      *CheckPassStands   `json:"pass_stands,omitempty"`
}
