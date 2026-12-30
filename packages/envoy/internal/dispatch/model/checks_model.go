package model

import (
	"time"
)

// CheckBasisNamed, CheckBasisPullRequest and CheckBasisBranch are the kinds of thing a check's
// results are compared with: the one commit a reader named in `at`, the head of a pull request
// Dispatch holds for the check's issue, and a branch of the check's issue's repository or, for
// one result, of a repository the issue links a pull request in (CheckBasis.Repo).
const (
	CheckBasisNamed       = "named"
	CheckBasisPullRequest = "pull_request"
	CheckBasisBranch      = "branch"
)

// BasisLearnedReadAt and BasisLearnedUpdatedAt say which time a basis learned from a pull
// request carries: BasisLearnedReadAt is pull_request_heads.checked_at, when Dispatch last read
// the pull request from GitHub, and BasisLearnedUpdatedAt is event_at, the pull request's own
// update time as its newest webhook event carried it. The later of the two is the one shown, so
// a head a webhook moved after the last complete read prints GitHub's own time and never an
// older read time.
const (
	BasisLearnedReadAt    = "read_at"
	BasisLearnedUpdatedAt = "updated_at"
)

// ReasonNoPullRequestOrBranch, ReasonRepositoryUnreadable, ReasonReadFailed and ReasonNotMerged
// are why a check names nothing to compare its results with (displaymodel.CheckBlock.ComparedNothing), and the
// middle two why a result's commit cannot be placed (ResultCommitStands.Reason). They are kept
// apart because each is a different thing for a reader to do: there is no pull request and no
// branch to compare with, the App cannot read the repository, a read Dispatch makes did not
// answer, or no merge of the issue's work into a repository's default branch is known.
const (
	ReasonNoPullRequestOrBranch = "no_pull_request_or_branch"
	ReasonRepositoryUnreadable  = "repository_unreadable"
	ReasonReadFailed            = "read_failed"
	ReasonNotMerged             = "not_merged"
	// ReasonNoPullRequestOnBranches means no open or merged pull request is on a branch the check applies to.
	ReasonNoPullRequestOnBranches = "no_pull_request_on_branches"
)

// CommitAtBasis, CommitOtherCommit and CommitUnknown are where one result's commit stands: at
// one of the commits the check named, at another commit, or not known with the reason.
const (
	CommitAtBasis     = "at_basis"
	CommitOtherCommit = "other_commit"
	CommitUnknown     = "unknown"
)

// CurrencyCurrent and CurrencyOlder are the two words of displaymodel.CheckResult.Currency, the
// compatibility field the results read answers for `dispatch` clients older than pi-envoy
// 17.1.0. Those clients print the field beside each result and read nothing of the comparison
// (api/results_currency.go).
const (
	CurrencyCurrent = "current"
	CurrencyOlder   = "older"
)

// PassStandsYes, PassStandsNo and PassStandsUnknown answer the gate's question for one check:
// whether a pass of it stands at what the check compared its results with.
const (
	PassStandsYes     = "yes"
	PassStandsNo      = "no"
	PassStandsUnknown = "unknown"
)

// CheckBasis is one commit or branch a check's results are compared with. Commit is set for a
// `named` and a `pull_request` basis, Branch for a `branch` one, and PullRequest is the number
// of the pull request whose head the commit is. Merged is set on a `pull_request` basis whose
// pull request merged, whose commit is its final head: a reader tells it from an open pull
// request's head, and counts it apart. Repo is the `owner/repo` of a basis in a linked
// repository, one the check's issue links a pull request in and does not resolve to: the head
// of a pull request the issue links there, and a branch of it where the issue has a merged
// linked pull request. It is empty for every other basis, which is of the repository the
// check's issue resolves to or is the commit a reader named, so a reader can tell pull request
// #7 or branch main of the linked repository from those of the issue's own. A `pull_request` basis
// of a pull request of a fork's parent names the parent in Repo, and its head's commit is the
// fork's (HeadRepo).
//
// MergeCommit names the merge that brought the issue's work to the default branch, whether
// directly or by landing another branch. A result stands only at a branch commit that contains
// the required merge. A branch basis names none where no merge
// is asked of its commits (the default branch of a `default_branch` check of an issue with no
// merged pull request anywhere), where no commit of it can count (a branch of the issue's own
// repository where its only merges are linked), and where Dispatch cannot learn or order the
// merge now.
type CheckBasis struct {
	Kind        string          `json:"kind" enum:"named,pull_request,branch"`
	Repo        string          `json:"repo,omitempty"`
	Commit      string          `json:"commit,omitempty"`
	Branch      string          `json:"branch,omitempty"`
	MergeCommit string          `json:"merge_commit,omitempty"`
	PullRequest *int            `json:"pull_request,omitempty"`
	Merged      bool            `json:"merged,omitempty"`
	LearnedAt   *BasisLearnedAt `json:"learned_at,omitempty"`
	HeadRepo    string          `json:"-"`
}

// BasisLearnedAt is when Dispatch last learned a pull request's head and which time that is
// (BasisLearnedReadAt, BasisLearnedUpdatedAt). A basis Dispatch learned neither way carries
// none.
type BasisLearnedAt struct {
	At   time.Time `json:"at"`
	Kind string    `json:"kind" enum:"read_at,updated_at"`
}

// PassStandsSubject is one head a `before_merge` check's pass must stand at, and its state:
// PassStandsYes where a pass stands there; PassStandsNo with PassSubjectReasonFail where only a
// fail stands there, or PassSubjectReasonNoResult where nothing does; PassStandsUnknown with
// PassStandsReasonPassAndFail where a pass and a fail that count at one commit of a `before_merge`
// check, from any role, make that commit's state unknown, or with PassSubjectReasonReadFailed
// where the check is one CI proves and GitHub's check runs at that head could not be read. Roles
// names each role whose pass counts there, for PassStandsYes alone, and NoRole says that a pass of
// a session that held no role counts there. Results holds the ids of the
// results that decide the state: for PassStandsYes the newest pass of each role in Roles and,
// where NoRole is set, the newest pass of a session with no role, for
// PassStandsNo with PassSubjectReasonFail the newest fail, for PassStandsReasonPassAndFail the
// newest pass and the newest fail, and for PassSubjectReasonNoResult and
// PassSubjectReasonReadFailed none. CI is the read of a check CI proves at that head, in the
// repository of that head's pull request, and is absent for every other check.
type PassStandsSubject struct {
	Basis   CheckBasis `json:"basis"`
	Answer  string     `json:"answer" enum:"yes,no,unknown"`
	Reason  string     `json:"reason,omitempty" enum:"fail,no_result,pass_and_fail,read_failed"`
	Roles   []string   `json:"roles,omitempty"`
	NoRole  bool       `json:"no_role,omitempty"`
	Results []string   `json:"results,omitempty"`
	CI      *CheckCI   `json:"ci,omitempty"`
}

type CheckReportTest struct {
	TestID    string `json:"test_id"`
	Outcome   string `json:"outcome" enum:"pass,fail,not_run"`
	Revision  int    `json:"revision"`
	Freshness string `json:"freshness" enum:"fresh,stale"`
}

type CheckReportObservation struct {
	ReportID        int64             `json:"report_id"`
	RunID           int64             `json:"run_id"`
	RunAttempt      int               `json:"run_attempt"`
	RunKind         string            `json:"run_kind" enum:"pull_request,group,main"`
	State           string            `json:"state" enum:"pass,fail,unknown,not_run,stale,none"`
	Tests           []CheckReportTest `json:"tests"`
	Applicable      bool              `json:"applicable"`
	AttemptConflict bool              `json:"attempt_conflict"`
}

type CheckReport struct {
	RunID        int64                    `json:"run_id"`
	RunAttempt   int                      `json:"run_attempt"`
	RunKind      string                   `json:"run_kind" enum:",pull_request,group,main"`
	RunURL       string                   `json:"run_url,omitempty"`
	Tests        []CheckReportTest        `json:"tests"`
	MissingTests []string                 `json:"missing_tests,omitempty"`
	Reason       string                   `json:"reason"`
	History      []CheckReportObservation `json:"history,omitempty"`
}

// The reasons a pass_stands answer and its subjects give. PassStandsReasonPassAndFail is a pass
// and a fail that count at one commit, from any role. PassSubjectReasonReadFailed is a subject
// alone: the check runs at that head, of a check CI proves, could not be read.
// PassStandsReasonReadFailed is the check's own: a read that decides it did not answer, with no
// subject to name it at (displaymodel.CheckPassStands). PassStandsReasonFail, PassStandsReasonNoResult and
// PassStandsReasonNotPlaced are an `after_merge` or `default_branch` check's own: its newest
// result that counts is a fail, no result counts, or its newest result is one Dispatch could not
// place. A `before_merge` check read at one commit a reader named gives PassStandsReasonFail and
// PassStandsReasonNoResult too, for that commit alone.
const (
	PassStandsReasonPassAndFail      = "pass_and_fail"
	PassStandsReasonReadFailed       = "read_failed"
	PassStandsReasonFail             = "fail"
	PassStandsReasonNoResult         = "no_result"
	PassStandsReasonNotPlaced        = "not_placed"
	PassStandsReasonSameRecordedTime = "same_recorded_time"
	PassSubjectReasonFail            = "fail"
	PassSubjectReasonNoResult        = "no_result"
	PassSubjectReasonReadFailed      = "read_failed"
)

// ResultCommitStands is where one result's commit stands against what its check compared with:
// CommitAtBasis with the basis it matched, CommitOtherCommit, or CommitUnknown with the reason
// (ReasonRepositoryUnreadable, ReasonReadFailed). It says nothing about the check's words,
// which displaymodel.CheckResult.CheckWordsMoved answers on its own. Repo is the `owner/repo` of the linked
// repository an other_commit or unknown answer is about: the one the result's commit is taken to
// be of (displaymodel.CheckResult.CommitRepo), one the check's issue links a pull request in and does not
// resolve to, which decided the answer, so a reader names that repository and not the issue's
// own. It is empty for every answer about the issue's own repository, and for at_basis, whose
// basis names a linked repository itself (CheckBasis.Repo).
// It is also empty for a linked result left unknown by another repository's failed discovery.
type ResultCommitStands struct {
	Answer string      `json:"answer" enum:"at_basis,other_commit,unknown"`
	Basis  *CheckBasis `json:"basis,omitempty"`
	Reason string      `json:"reason,omitempty" enum:"repository_unreadable,read_failed"`
	Repo   string      `json:"repo,omitempty"`
}

// CheckResultRetracted is the retraction one result carries on a read of the results
// (check_result_retractions): why the result is wrong, who said so and when. The result itself
// is neither updated nor deleted, so a reader sees both records.
type CheckResultRetracted struct {
	Reason    string    `json:"reason"`
	Actor     Actor     `json:"actor"`
	CreatedAt time.Time `json:"created_at"`
}

// SpecCheckResultKindRun is the kind of every result of a check of the spec files, whether a CI
// job wrote it with its results token or Dispatch's own read of a CI-results run wrote it: one run
// of the check's test (SpecCheckResult.Kind).
const SpecCheckResultKindRun = "run"

// SpecCheckResult is one result of a check of the spec files at the commit a CI run tested, which
// a CI job wrote with its results token (POST /api/v1/projects/{key}/results) or Dispatch's own
// read of a CI-results run wrote (SpecCheckRecorder names which): Dispatch's id and record number
// for it, its kind, and the in-toto statement of the run. Seq orders the results as Dispatch
// recorded them, and the read orders by it. Nothing updates a stored result: another run, attempt
// or leg is another one.
type SpecCheckResult struct {
	ID          string               `json:"id"`
	Seq         int64                `json:"seq"`
	Kind        string               `json:"kind"`
	Attestation SpecCheckAttestation `json:"attestation"`
}

// SpecCheckAttestation is an in-toto Statement v1 (https://in-toto.io/Statement/v1): the subject
// it read, a commit of a repository, and the predicate of a spec check's result.
type SpecCheckAttestation struct {
	Type          string               `json:"_type"`
	Subject       []AttestationSubject `json:"subject"`
	PredicateType string               `json:"predicateType"`
	Predicate     SpecCheckPredicate   `json:"predicate"`
}

// AttestationSubject is one subject of an in-toto statement: its name and its digests by
// algorithm. A spec check result's one subject is git+https://github.com/<repository> with the
// digest gitCommit, the commit the job tested.
type AttestationSubject struct {
	Name   string            `json:"name"`
	Digest map[string]string `json:"digest"`
}

// SpecCheckPredicate is what a spec check's result says. Dispatch writes every field from the
// results token or its own read of the run, from GitHub and from the spec files at the commit,
// except Verdict and Observed, which the job wrote: Check and ProcedureDigest are the check as the
// files hold it, Test its test part, Job and Leg the name of the run's check run cut at its last
// " (", Run the run the result was written in, and Recorder who wrote it.
type SpecCheckPredicate struct {
	Project         string            `json:"project"`
	Check           string            `json:"check"`
	ProcedureDigest string            `json:"procedure_digest"`
	Test            SpecCheckTest     `json:"test"`
	Verdict         string            `json:"verdict"`
	Observed        string            `json:"observed"`
	Job             string            `json:"job"`
	Leg             string            `json:"leg"`
	Run             SpecCheckRun      `json:"run"`
	Recorder        SpecCheckRecorder `json:"recorder"`
	RecordedAt      time.Time         `json:"recorded_at"`
}

// SpecCheckRun is the GitHub Actions run a result was written in, as its token names it or as
// Dispatch read it.
type SpecCheckRun struct {
	Repository        string `json:"repository"`
	WorkflowRef       string `json:"workflow_ref"`
	Ref               string `json:"ref"`
	EventName         string `json:"event_name"`
	RunID             string `json:"run_id"`
	Attempt           int    `json:"attempt"`
	CheckRunID        string `json:"check_run_id"`
	RunnerEnvironment string `json:"runner_environment"`
}

// SpecCheckRecorder is who wrote a result. A result a CI job wrote with its results token (POST
// /api/v1/projects/{key}/results) names the session of the run's workflow and the broker's
// principal of it, as the token proved them, and no Read. A result Dispatch wrote from its own read
// of a CI-results run names that read: the one session every such result carries
// (dispatch:ci-results-read), the principal of the run's workflow in the broker's spelling, and
// Read, the run and attempt read. It names no person: the airlock authenticated a run, or Dispatch
// read one, and the person a result entry names is the broker's configuration, who ran no test.
// Read is the one member a release before it does not know, and a reader that knows only Session
// and Principal reads both on every result.
type SpecCheckRecorder struct {
	Session   string        `json:"session"`
	Principal string        `json:"principal"`
	Read      SpecCheckRead `json:"read,omitzero"`
}

// SpecCheckRead names Dispatch's read of a CI-results run, on a result that read wrote: the run's
// repository (owner/name, lowercased), its id and the attempt read, the key the read is recorded
// once under. A result a results token wrote carries none.
type SpecCheckRead struct {
	Repository string `json:"repository"`
	RunID      string `json:"run_id"`
	Attempt    int    `json:"attempt"`
}

// SpecCheckRunRead is one read Dispatch recorded of an attempt of a CI-results run
// (spec_check_run_reads): the run's repository (owner/name, lowercased), its id and the attempt
// read, spelled as the recorder.read of a result that read wrote spells them; the path of the
// run's own workflow file and its event as GitHub names them; the outcome, recorded (the read
// wrote the run's results) or refused (the run failed a condition of the read and it wrote
// none); a refusal's code and words, each the empty string on a recorded read; how many results
// the read wrote, 0 on a refusal; and when its row was written, in UTC.
type SpecCheckRunRead struct {
	SpecCheckRead
	WorkflowPath string    `json:"workflow_path"`
	Event        string    `json:"event"`
	Outcome      string    `json:"outcome" enum:"recorded,refused"`
	ReasonCode   string    `json:"reason_code"`
	Reason       string    `json:"reason"`
	Results      int       `json:"results"`
	ReadAt       time.Time `json:"read_at"`
}

// CheckResultRetraction is the record that says one stored result is wrong
// (check_result_retractions). It names the result and keeps the reason and the actor. The
// result itself is neither updated nor deleted, so a reader sees both records. One result
// takes one retraction, which the table's key holds.
type CheckResultRetraction struct {
	ResultID  string    `json:"result_id"`
	Reason    string    `json:"reason"`
	Session   string    `json:"session"`
	Actor     Actor     `json:"actor"`
	CreatedAt time.Time `json:"created_at"`
	EventSeq  *int64    `json:"event_seq,omitempty"`
}

// CheckCI is what Dispatch read of the GitHub check run a check CI proves names, at one head of
// the check's issue, in the repository of that head's pull request: the run's name, the state of
// the check, the case that decided it (a conclusion GitHub wrote, or one of the cases of no
// conclusion), one sentence naming that case, and the line the pull-request body carries for the
// check. With no named commit, Dispatch reads it at each subject, and each subject carries its
// own read. The check's own `ci` comes from the highest-numbered open pull request in scope or
// the sole merged subject. A check that carries `ci_repo` is read at the heads of the issue's
// pull requests in that repository
// alone.
//
// With `?at=`, Dispatch reads the issue-wide heads: every open head, or if none is open, the
// final head of the latest merge, of the check's `ci_repo` alone where it carries one. It also
// reads the named commit in each repository among those where it heads an open or merged pull
// request of the issue. The first matching head supplies `ci`. The check's pass_stands, not its
// `ci`, is the verdict for that commit.
//
// Commit and Repo name the head the read is of: its commit, and the repository of the pull
// request whose head it is, where the check runs were read. Two repositories may hold one commit,
// each with runs of its own there, so a reader tells the reads of one head apart by both. Neither
// is set where Dispatch read no head (the cases no_head and read_failed), but for one: in the case
// no_head, where the check carries `ci_repo`, Repo names that repository, the one whose CI runs
// the check's `ci_check`, though Dispatch read no head there. In a read at a commit that heads no
// open or merged pull request of the issue, or none in the check's `ci_repo` where it carries one
// (the case not_derived_at), Commit is that commit and Repo is not set: Dispatch read no check run
// there. Result is the id of the
// result the read derived from the run (displaymodel.CheckResult.ID, `ci-run:` and the check run's id), set
// where the run passed or failed and only there: a reader picks the derived result of a head by
// this id, never by the words of Line. URL links to the GitHub job that produced Result.
// It is empty when Result is empty or GitHub supplies no link.
type CheckCI struct {
	Run    string `json:"run"`
	State  string `json:"state" enum:"pass,fail,no_result,unread"`
	Case   string `json:"case"`
	Detail string `json:"detail"`
	Line   string `json:"line"`
	Commit string `json:"commit,omitempty"`
	Repo   string `json:"repo,omitempty"`
	Result string `json:"result,omitempty"`
	URL    string `json:"url,omitempty"`
}

// CheckResultEventPayload is the payload of result.recorded, appended on the check's issue: the
// result, the issue it was recorded on (Issue, which is the check's issue only when the result
// was recorded there) and the check it proves.
type CheckResultEventPayload struct {
	ResultID        string `json:"result_id"`
	Issue           string `json:"issue"`
	CheckIssue      string `json:"check_issue"`
	CheckArtifactID string `json:"check_artifact_id"`
	CheckBlockID    string `json:"check_block_id"`
	CheckVersion    int    `json:"check_version"`
	When            string `json:"when"`
	Verdict         string `json:"verdict"`
	Role            string `json:"role"`
	CommitSHA       string `json:"commit_sha"`
}

// CheckResultRetractedEventPayload is the payload of result.retracted, appended on the check's
// issue as result.recorded is: the retracted result, the issue it was recorded on (Issue, which
// is the check's issue only when the result was recorded there), the check it claimed to prove,
// and why it is wrong.
type CheckResultRetractedEventPayload struct {
	ResultID     string `json:"result_id"`
	Issue        string `json:"issue"`
	CheckIssue   string `json:"check_issue"`
	CheckBlockID string `json:"check_block_id"`
	CommitSHA    string `json:"commit_sha"`
	Reason       string `json:"reason"`
}

// CheckStatesActor writes every check.state_changed: a system actor, since the state is what
// Dispatch computed from the results, not something a person or a session wrote. Broker.Notify is
// false for a system actor, so the event reaches no inbox; the outbox still publishes it.
var CheckStatesActor = Actor{Kind: "system", ID: "dispatch-check-states"}
