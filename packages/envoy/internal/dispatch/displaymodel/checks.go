package displaymodel

import (
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type CheckPassStands struct {
	Answer   string                    `json:"answer" enum:"yes,no,unknown"`
	Roles    []string                  `json:"roles,omitempty"`
	NoRole   bool                      `json:"no_role,omitempty"`
	Reason   string                    `json:"reason,omitempty" enum:"pass_and_fail,fail,no_result,not_placed,read_failed,program_not_named,no_deploy,deploy_not_merged,no_result_from_deploy,no_pull_request_on_branches"`
	Subjects []model.PassStandsSubject `json:"subjects,omitempty"`
	Results  []string                  `json:"results,omitempty"`
	Commit   string                    `json:"commit,omitempty"`
	Deploy   *CheckDeploy              `json:"deploy,omitempty"`
}

type CheckResult struct {
	ID              string                      `json:"id"`
	IssueKey        string                      `json:"issue_key"`
	CheckIssueKey   string                      `json:"check_issue_key"`
	CheckArtifactID string                      `json:"check_artifact_id"`
	CheckBlockID    string                      `json:"check_block_id"`
	CheckVersion    int                         `json:"check_version"`
	CheckSHA256     string                      `json:"check_sha256"`
	Role            string                      `json:"role"`
	Surface         string                      `json:"surface"`
	Run             string                      `json:"run"`
	Observed        string                      `json:"observed"`
	CommitSHA       string                      `json:"commit_sha"`
	NegativeControl string                      `json:"negative_control"`
	Failed          int                         `json:"failed"`
	Skipped         int                         `json:"skipped"`
	Excluded        int                         `json:"excluded"`
	Verdict         string                      `json:"verdict"`
	Screenshots     []string                    `json:"screenshots"`
	Session         string                      `json:"session"`
	Actor           model.Actor                 `json:"actor"`
	CreatedAt       time.Time                   `json:"created_at"`
	EventSeq        *int64                      `json:"event_seq,omitempty"`
	NotCounted      string                      `json:"not_counted,omitempty"`
	CommitRepo      *string                     `json:"-"`
	CheckSubject    string                      `json:"-"`
	CheckProgram    string                      `json:"-"`
	ObservedTree    DisplayTree                 `json:"observed_tree,omitempty"`
	CommitStands    *model.ResultCommitStands   `json:"commit_stands,omitempty"`
	CheckWordsMoved *bool                       `json:"check_words_moved,omitempty"`
	Retracted       *model.CheckResultRetracted `json:"retracted,omitempty"`
	Currency        string                      `json:"currency,omitempty" enum:"current,older" description:"A compatibility field answered only by GET /api/v1/issues/{key}/results with no ?at=, for dispatch clients older than pi-envoy 17.1.0, which print it beside each result and read none of commit_stands, check_words_moved and retracted; read those instead. current: commit_stands is at_basis, check_words_moved is false and no retraction stands. older: commit_stands is other_commit, or it is at_basis and check_words_moved is true. Left out otherwise (commit_stands unknown, a retracted result at its basis under the check's words now). It is removed once no client older than pi-envoy 17.1.0 is in use."`
}

type CheckBlock struct {
	BlockID         string             `json:"block_id"`
	Ref             string             `json:"ref"`
	IssueKey        string             `json:"issue_key"`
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
	Version         int                `json:"version"`
	SHA256          string             `json:"sha256"`
	Results         []CheckResult      `json:"results"`
	ComparedWith    []model.CheckBasis `json:"compared_with"`
	ComparedNothing string             `json:"compared_nothing,omitempty" enum:"no_pull_request_or_branch,repository_unreadable,read_failed,not_merged,no_pull_request_on_branches"`
	PassStands      CheckPassStands    `json:"pass_stands"`
}
