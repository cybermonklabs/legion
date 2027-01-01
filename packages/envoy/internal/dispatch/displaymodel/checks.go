package displaymodel

import (
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// CheckPassStands is the one line that answers the gate's question for a check: whether a pass
// of it stands at what it compared its results with, against the check's words now, and from
// which roles. Roles is empty for every answer but model.PassStandsYes. A pass whose check's words
// moved does not stand, and a retracted result counts for nothing. A pass recorded by a session
// that held no role of its recording issue (CheckResult.Role "") names no role: NoRole says
// that such a pass stands, and no role "" is ever in Roles.
//
// A `before_merge` check has as subjects the open pull request heads it applies to, or if none
// is open, the final head of the applicable pull request that merged last. A check that names
// branches applies to those branches; one that names none applies to branches no check names.
// A check with `ci_repo` applies only within that repository. A pass stands only when one stands
// at each subject. Reason is no_pull_request_on_branches when a branch-named check matches no
// head, or an unnamed check has heads in scope but none apply. A failed read or unknown merge
// order leaves the answer unknown.
//
// At a named commit (`?at=`), a `before_merge` check has no subjects and ignores branch scope.
// It answers as a subject at that commit does, with Results and
// Commit as below. Reason is model.PassStandsReasonFail if only a fail stands,
// model.PassStandsReasonNoResult if nothing stands, and model.PassStandsReasonPassAndFail if both count.
// Dispatch reads CI at that commit in each repository where it heads an open or merged pull
// request of the issue. If any of those reads fails, Reason is model.PassStandsReasonReadFailed.
// Otherwise the first matching head supplies `ci`, and results at that commit decide the verdict.
// With no matching head (not_derived_at), or no head to read at all (no_head), Dispatch reads no
// run at the named commit and answers from the results recorded at that commit alone.
//
// A code check with `after_merge` or `default_branch` counts both verdicts at its deciding commit
// until an explicit supersession replaces one result for that branch. Both results remain readable.
// Equally recent candidates with no conflicting verdict give unknown for same_recorded_time.
type CheckPassStands struct {
	Answer   string                    `json:"answer" enum:"yes,no,unknown"`
	Roles    []string                  `json:"roles,omitempty"`
	NoRole   bool                      `json:"no_role,omitempty"`
	Reason   string                    `json:"reason,omitempty" enum:"pass_and_fail,fail,no_result,not_placed,read_failed,program_not_named,no_deploy,deploy_not_merged,no_result_from_deploy,no_pull_request_on_branches,same_recorded_time"`
	Subjects []model.PassStandsSubject `json:"subjects,omitempty"`
	Results  []string                  `json:"results,omitempty"`
	Commit   string                    `json:"commit,omitempty"`
	Deploy   *CheckDeploy              `json:"deploy,omitempty"`
}

// CheckReport is what CI's test reports say of a `before_merge` check that a test declares at a
// pull request head (Commit, of pull request PullRequest), where the reports decide the check and
// an agent's result of it does not count. Tests lists the declaring tests of the report that
// decided State, with the check revision each declared; the run that reported them is RunID's
// attempt RunAttempt, which Workflow ran and Publisher sent, and TestedCommit is the commit that
// run checked out. State is none where no report at Commit declares the check yet; MissingTests
// then names every declaring test of the list Dispatch chose, and otherwise the declaring tests
// that the deciding report did not hold. Reason says why a state other than pass does not pass.
type CheckReport struct {
	Commit       string            `json:"commit"`
	PullRequest  int               `json:"pull_request"`
	State        string            `json:"state" enum:"pass,fail,unknown,stale,not_run,none"`
	Reason       string            `json:"reason,omitempty"`
	RunID        int64             `json:"run_id,omitempty"`
	RunAttempt   int               `json:"run_attempt,omitempty"`
	RunKind      string            `json:"run_kind,omitempty" enum:"pull_request"`
	Workflow     string            `json:"workflow,omitempty"`
	Publisher    string            `json:"publisher,omitempty"`
	TestedCommit string            `json:"tested_commit,omitempty"`
	RunURL       string            `json:"run_url,omitempty"`
	Tests        []CheckReportTest `json:"tests"`
	MissingTests []string          `json:"missing_tests,omitempty"`
}

// CheckReportTest is one declaring test in a CheckReport: its outcome in the report, the check
// revision it declared, and whether that revision is the check's revision now (fresh) or not
// (stale).
type CheckReportTest struct {
	TestID    string `json:"test_id"`
	Outcome   string `json:"outcome" enum:"pass,fail,not_run"`
	Revision  int    `json:"revision"`
	Freshness string `json:"freshness" enum:"fresh,stale"`
}

// CheckResult is one result recorded against a `check` block of an issue's Verification
// document (check_results). IssueKey is the issue it was recorded on, which may be a descendant
// of CheckIssueKey, the issue whose Verification document holds the check. CheckVersion and
// CheckSHA256 are the block's changed_version and text_sha256 when the result was recorded.
// A block respelled by another renderer can have a new digest and keep its changed version
// (refs.BlockIndexing.KeepRespelled). CommitStands, CheckWordsMoved and Retracted are
// absent from the record's own answer. Role is the role that the recording session held on IssueKey when the
// result was recorded, as the Legion daemon published it (issue_role_session_holders). It is ""
// for a person or a session with no role. When proven sessions are on, it is also "" if the
// credential did not prove the session or the daemon did not publish the holder with its own
// proof. The role a request names is never stored.
// A result Dispatch derives from a CI check run holds "ci" (the
// producer, never a role a session held). A row recorded by an earlier release holds the role its
// request named. RequestID is the request the attempt answered, as the recording request named
// it (`step/<Legion step record id>` or `delivery/<delivery id>`), and AttemptID the attempt
// Dispatch numbered it under that request and check when it recorded it
// (`<request id>/<check issue>/<check block id>/<n>`); each is absent where the request named
// none. Ran is false for an attempt that did not run, whose verdict is fail, and absent where
// the request did not say. CommitRepoID is GitHub's id of the check's repository, as GitHub answered
// for its name when an after_merge or default_branch result was written in it (CommitRepo empty or
// naming it), and 0 where the write did not learn it.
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
	RunBranch       string                      `json:"run_branch,omitempty" description:"The branch recorded with the measurement, independent of the branch used to compare its commit."`
	Observed        string                      `json:"observed"`
	CommitSHA       string                      `json:"commit_sha"`
	CarriedFrom     *string                     `json:"carried_from,omitempty" description:"The earlier pull request head of a carried pass."`
	NegativeControl string                      `json:"negative_control"`
	Failed          int                         `json:"failed"`
	Skipped         int                         `json:"skipped"`
	Excluded        int                         `json:"excluded"`
	Verdict         string                      `json:"verdict"`
	Screenshots     []string                    `json:"screenshots"`
	Session         string                      `json:"session"`
	Actor           model.Actor                 `json:"actor"`
	CreatedAt       time.Time                   `json:"created_at"`
	RecordedAt      time.Time                   `json:"-"`
	EventSeq        *int64                      `json:"event_seq,omitempty"`
	RequestID       string                      `json:"request_id,omitempty"`
	AttemptID       string                      `json:"attempt_id,omitempty"`
	Ran             *bool                       `json:"ran,omitempty"`
	NotCounted      string                      `json:"not_counted,omitempty"`
	CommitRepo      *string                     `json:"-"`
	CommitRepoID    int64                       `json:"-"`
	CheckSubject    string                      `json:"-"`
	CheckProgram    string                      `json:"-"`
	ObservedTree    DisplayTree                 `json:"observed_tree,omitempty"`
	CommitStands    *model.ResultCommitStands   `json:"commit_stands,omitempty"`
	CheckWordsMoved *bool                       `json:"check_words_moved,omitempty"`
	Retracted       *model.CheckResultRetracted `json:"retracted,omitempty"`
	Supersession    *CheckResultSupersession    `json:"supersession,omitempty"`
	Currency        string                      `json:"currency,omitempty" enum:"current,older" description:"A compatibility field answered only by GET /api/v1/issues/{key}/results with no ?at=, for dispatch clients older than pi-envoy 17.1.0, which print it beside each result and read none of commit_stands, check_words_moved and retracted; read those instead. current: commit_stands is at_basis, check_words_moved is false and no retraction stands. older: commit_stands is other_commit, or it is at_basis and check_words_moved is true. Left out otherwise (commit_stands unknown, a retracted result at its basis under the check's words now). It is removed once no client older than pi-envoy 17.1.0 is in use."`

	CIAbsent           bool  `json:"-"`
	CISuperseded       int16 `json:"-"`
	CISupersedingRunID int64 `json:"-"`
}

// OrderTime is the insertion time. Historical visibility uses CreatedAt, shared with the event.
func (r CheckResult) OrderTime() time.Time {
	if r.RecordedAt.IsZero() {
		return r.CreatedAt
	}
	return r.RecordedAt
}

type CheckMeasurementContext struct {
	Branch      string `json:"branch" required:"true"`
	Environment string `json:"environment" required:"true"`
}

type CheckResultSupersession struct {
	Supersedes             string                  `json:"supersedes"`
	Reason                 string                  `json:"reason"`
	EarlierContext         CheckMeasurementContext `json:"earlier_context"`
	LaterContext           CheckMeasurementContext `json:"later_context"`
	LegacyBranchesAttested bool                    `json:"legacy_branches_attested,omitempty" description:"The signed-in actor attested to historical run branches missing from the measurements."`
	Actor                  model.Actor             `json:"actor"`
	CreatedAt              time.Time               `json:"created_at"`
}

// CheckBlock is one `check` block of a Verification document as a result read shows it: where it
// lives, its attributes, the version its words last changed in and their digest, and every
// result recorded against it from any issue, newest first. CICheck is the block's `ci_check` as
// stored, spaces included. A blank value is served as stored, not as "", so CICheck is "" only
// where the block stores no `ci_check` or an empty one. CIRepo is the block's `ci_repo` as
// written: the repository, owner/repo, whose heads and branches the check applies to, and ""
// where the block names none. CI describes the selected run of `ci_check`, if any; an agent's
// result for a check that names a CI job is a recorded result, not a derived CI result. CIUnread is true while
// CI, or the CI of any of the check's heads, has state unread. It says so whatever PassStands
// answers, since a fail at another head, or an answer that leaves Subjects out, hides that head. In
// a read at a named commit, the CI of another commit does not count. It is absent where no CI read
// failed, on a check that CI does not prove, and in a read at a cut. Text is the block's
// words with each link's text and no link target: every word that writes a URL with a scheme
// is dropped, and each dispatch:// address stays as written; TextTree is the block's own
// content whole, links and references kept, as the reader is shown it, present only for a
// caller that sent `Dispatch-Trees: 1`. Subject is what the check reads, its `subject` as stored:
// code, production or graph, and "" where the block names none, which reads as code. Program is
// the deployed program it reads, its `program` as stored, "" where it names none. Serves is the
// references the block's `serves` attribute names, each as the block writes it, in the block's
// order, and absent on a block that names none. Repo is the repository of the issue that owns the
// check, IssueKey, as the results read resolves it (refs.IssueRepository): that issue's own
// repository, the nearest one above it, or its project's default, the repository a basis of
// ComparedWith names no repo for. A result recorded from another issue does not change it. It is
// absent where no repository resolves for the issue, where the resolve did not answer, and in a
// read at a cut. Report is present on a `before_merge` check that names no CI job where a test
// declares it at a head the check is compared with, or at the named commit: CI's test report
// there decides PassStands, and Dispatch keeps an agent's result of the check but does not count
// it (CheckResult.NotCounted). Where tests declare it at several heads, Report is the first head
// whose report does not pass, or else the first head.
type CheckBlock struct {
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
	RequiredWords   string             `json:"-"`
	CI              *model.CheckCI     `json:"ci,omitempty"`
	CIUnread        bool               `json:"ci_unread,omitempty" description:"True while the check's ci, or the CI of any of its heads, is unread. Left out otherwise."`
	Version         int                `json:"version"`
	SHA256          string             `json:"sha256"`
	Results         []CheckResult      `json:"results"`
	ResultCount     *int               `json:"result_count,omitempty"`
	ComparedWith    []model.CheckBasis `json:"compared_with"`
	ComparedNothing string             `json:"compared_nothing,omitempty" enum:"no_pull_request_or_branch,repository_unreadable,no_github_reader,read_failed,not_merged,no_pull_request_on_branches"`
	PassStands      CheckPassStands    `json:"pass_stands"`
	Report          *CheckReport       `json:"report,omitempty"`
}
