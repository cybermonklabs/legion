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
// A `before_merge` check compared with heads has subjects, the heads a pass must stand at: each
// open pull request's head, or where the issue has none, the newest merged one's final head. A
// pass stands only when one stands at each subject, and Subjects says the state of each. Reason
// is model.PassStandsReasonPassAndFail where the answer is unknown because a pass and a fail that count
// at one commit, from any role, make that commit's state unknown (R4), and
// model.PassStandsReasonReadFailed where it is unknown because a read Dispatch makes did not answer:
// the check runs of a check CI proves that has no subject, or the time each merged pull request of
// an issue with none open merged, so that Dispatch cannot tell which of them is the newest. Read at
// one commit a reader named (`?at=`), a `before_merge` check has no subjects and answers as a
// subject at that commit does: model.PassStandsReasonFail where only a fail stands there,
// model.PassStandsReasonNoResult where nothing does and model.PassStandsReasonPassAndFail where both count
// there, with Results and Commit as below; a check CI proves is read there only where the named
// commit is the head of an open or a merged pull request of the issue (ciHeadsOf), in each
// repository whose pull request it heads: model.PassStandsReasonReadFailed where any of those reads
// did not answer, whatever the others read, and otherwise it answers from the read at the first
// head that commit is. Where the commit heads no pull request (not_derived_at), or the issue holds
// no open or merged pull request head at all (no_head), Dispatch reads no run there and it
// answers from the results recorded at that commit alone.
//
// An `after_merge` or a `default_branch` check is decided by its newest result that counts
// (R19): Reason is model.PassStandsReasonFail where that result is a fail, model.PassStandsReasonNoResult
// where no result counts, model.PassStandsReasonPassAndFail where a pass and a fail count at its
// commit, model.PassStandsReasonNotPlaced where the newest result is one Dispatch could not place, and
// model.PassStandsReasonReadFailed where the check compares with nothing for a read that did not
// answer. Results names the results that decide the answer, where the rule that answers names
// them, and Commit is their commit, absent where Results is empty.
type CheckPassStands struct {
	Answer   string                    `json:"answer" enum:"yes,no,unknown"`
	Roles    []string                  `json:"roles,omitempty"`
	NoRole   bool                      `json:"no_role,omitempty"`
	Reason   string                    `json:"reason,omitempty" enum:"pass_and_fail,fail,no_result,not_placed,read_failed,program_not_named,no_deploy,deploy_not_merged,no_result_from_deploy"`
	Subjects []model.PassStandsSubject `json:"subjects,omitempty"`
	Results  []string                  `json:"results,omitempty"`
	Commit   string                    `json:"commit,omitempty"`
	Deploy   *CheckDeploy              `json:"deploy,omitempty"`
}

// CheckResult is one result recorded against a `check` block of an issue's Verification
// document (check_results). IssueKey is the issue it was recorded on, which may be a descendant
// of CheckIssueKey, the issue whose Verification document holds the check. CheckVersion and
// CheckSHA256 are the block's changed_version and text_sha256 when the result was recorded, so
// a read can tell a result whose check has been reworded since: one whose check's digest and
// version both moved, since a block respelled by another renderer version takes a new digest
// and keeps its changed version (refs.BlockIndexing.KeepRespelled). CommitStands,
// CheckWordsMoved and Retracted are read when the results are read and are absent from the
// record's own answer. Role is the role that the recording session held on IssueKey when the
// result was recorded, as the Legion daemon published it (issue_role_session_holders), and "" for a
// session or a person that held none, or for a session whose credential did not prove it on a
// project that records proven sessions; the role a request names is never stored.
// A result Dispatch derives from a CI check run holds "ci" (the
// producer, never a role a session held). A row recorded by an earlier release holds the role its
// request named.
type CheckResult struct {
	ID              string      `json:"id"`
	IssueKey        string      `json:"issue_key"`
	CheckIssueKey   string      `json:"check_issue_key"`
	CheckArtifactID string      `json:"check_artifact_id"`
	CheckBlockID    string      `json:"check_block_id"`
	CheckVersion    int         `json:"check_version"`
	CheckSHA256     string      `json:"check_sha256"`
	Role            string      `json:"role"`
	Surface         string      `json:"surface"`
	Run             string      `json:"run"`
	Observed        string      `json:"observed"`
	CommitSHA       string      `json:"commit_sha"`
	NegativeControl string      `json:"negative_control"`
	Failed          int         `json:"failed"`
	Skipped         int         `json:"skipped"`
	Excluded        int         `json:"excluded"`
	Verdict         string      `json:"verdict"`
	Screenshots     []string    `json:"screenshots"`
	Session         string      `json:"session"`
	Actor           model.Actor `json:"actor"`
	CreatedAt       time.Time   `json:"created_at"`
	EventSeq        *int64      `json:"event_seq,omitempty"`
	// NotCounted is why this result counts for nothing, where it does. No surface counts such a
	// result as evidence, a reader prints it after "It counts for nothing: ", and it is left out of
	// the JSON on every result that counts.
	NotCounted string `json:"not_counted,omitempty"`
	// CommitRepo is the linked repository the record route took CommitSHA to be of
	// (check_results.commit_repo), one the check's issue links a pull request in and does not
	// resolve to: one with an open or merged linked pull request that GitHub said holds the
	// commit, and no other. A linked read that did not answer, where no repository was shown to
	// hold the commit, and a failed read of the issue's links store no row at all. It is nil for
	// every other result: a commit of the issue's own repository, a commit whose read there did
	// not answer and that no linked repository was shown to hold, and a result nothing was asked
	// about. The results read compares a branch check's result with that repository's branches,
	// reads a `before_merge` result's pull requests through it, and decides such a result by it
	// where it is set, and names it in CommitStands.Repo where it decided an other_commit or
	// unknown answer. It is no part of the wire shape.
	CommitRepo *string `json:"-"`
	// CheckSubject and CheckProgram snapshot the resolved block for deploy event recipients.
	// They are stored facts, not recorder input or fields on a result's wire shape.
	CheckSubject string `json:"-"`
	CheckProgram string `json:"-"`
	// ObservedTree is the ProseMirror tree Observed is shown as, present only on the results read
	// for a caller that sent `Dispatch-Trees: 1`.
	ObservedTree DisplayTree `json:"observed_tree,omitempty"`
	// CommitStands is where this result's commit stands against what its check compared with,
	// and CheckWordsMoved whether the check's words moved after the result was recorded, which
	// CheckSHA256 and CheckVersion beside the check's SHA256 and Version decide: the words moved
	// where both differ (api's comparisonReader.answer says why). They are two facts and two
	// fields: a result at the compared commit under an older wording is both, and one word for
	// both would hide which.
	CommitStands    *model.ResultCommitStands   `json:"commit_stands,omitempty"`
	CheckWordsMoved *bool                       `json:"check_words_moved,omitempty"`
	Retracted       *model.CheckResultRetracted `json:"retracted,omitempty"`
	// Currency is a compatibility field, derived from the three above only on GET
	// /api/v1/issues/{key}/results with no ?at=, for dispatch clients older than pi-envoy
	// 17.1.0. It is left out wherever neither word is true (api/results_currency.go), and
	// removed once no client older than pi-envoy 17.1.0 is in use.
	Currency string `json:"currency,omitempty" enum:"current,older" description:"A compatibility field answered only by GET /api/v1/issues/{key}/results with no ?at=, for dispatch clients older than pi-envoy 17.1.0, which print it beside each result and read none of commit_stands, check_words_moved and retracted; read those instead. current: commit_stands is at_basis, check_words_moved is false and no retraction stands. older: commit_stands is other_commit, or it is at_basis and check_words_moved is true. Left out otherwise (commit_stands unknown, a retracted result at its basis under the check's words now). It is removed once no client older than pi-envoy 17.1.0 is in use."`
}

// CheckBlock is one `check` block of a Verification document as a result read shows it: where it
// lives, its attributes, the version its words last changed in and their digest, and every
// result recorded against it from any issue, newest first. CICheck, CITarget and CITest are the
// block's `ci_check`, `ci_target` and `ci_test` as stored, spaces included. They are "" only where
// the attribute is absent or empty. CIConfig is `ci_config` as stored, except that a blank or
// space-only value is "" and omitted. CITarget names one absolute Bazel test target, CITest an
// optional exact reported case, and CIConfig an exact set of declared --config names other than
// ci. Lookup trims surrounding selector spaces, normalizes only the main-repository @@// prefix
// to //, and reads configuration names as a sorted set. CIRepo is the block's `ci_repo` as
// written: the repository, owner/repo, whose CI proves the job or target check, and "" where the
// block names none. CI is Dispatch's read of the named GitHub job or the stored target evidence,
// set only for a check CI proves. CI.Run is the job's name or the normalized target label. A pass
// or fail derives a result from that job or target evidence.
// Text is the block's words with each link's text
// and no link target: every word that writes a URL with a scheme is dropped, and each dispatch://
// address stays as written; TextTree is the block's own
// content whole, links and references kept, as the reader is shown it, present only for a
// caller that sent `Dispatch-Trees: 1`. Subject is what the check reads, its `subject` as stored:
// code, production or graph, and "" where the block names none, which reads as code. Program is
// the deployed program it reads, its `program` as stored, "" where it names none. Serves is the
// references the block's `serves` attribute names, each as the block writes it, in the block's
// order, and absent on a block that names none.
type CheckBlock struct {
	BlockID         string         `json:"block_id"`
	Ref             string         `json:"ref"`
	IssueKey        string         `json:"issue_key"`
	ArtifactID      string         `json:"artifact_id"`
	Text            string         `json:"text"`
	TextTree        DisplayTree    `json:"text_tree,omitempty"`
	When            string         `json:"when"`
	Surface         string         `json:"surface"`
	Run             string         `json:"run"`
	NegativeControl string         `json:"negative_control"`
	Serves          []string       `json:"serves,omitempty"`
	CICheck         string         `json:"ci_check,omitempty"`
	CIRepo          string         `json:"ci_repo,omitempty"`
	Subject         string         `json:"subject,omitempty" enum:"code,production,graph"`
	Program         string         `json:"program,omitempty"`
	CITarget        string         `json:"ci_target,omitempty"`
	CITest          string         `json:"ci_test,omitempty"`
	CIConfig        string         `json:"ci_config,omitempty"`
	CI              *model.CheckCI `json:"ci,omitempty"`
	Version         int            `json:"version"`
	SHA256          string         `json:"sha256"`
	Results         []CheckResult  `json:"results"`
	// ComparedWith is every commit and branch this check's results are compared with, in the
	// order they are asked about, and ComparedNothing is why there are none where it is empty
	// (model.ReasonNoPullRequestOrBranch, model.ReasonRepositoryUnreadable, model.ReasonReadFailed,
	// model.ReasonNotMerged).
	ComparedWith    []model.CheckBasis `json:"compared_with"`
	ComparedNothing string             `json:"compared_nothing,omitempty" enum:"no_pull_request_or_branch,repository_unreadable,read_failed,not_merged"`
	PassStands      CheckPassStands    `json:"pass_stands"`
}
