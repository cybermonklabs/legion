package model

import (
	"encoding/json"
	"strings"

	"github.com/sjawhar/envoy/internal/contracts"
)

// SpecCheckTest is the test part of a check: the runner and the selector that pick one test, and
// the job whose reports alone count for the check.
type SpecCheckTest struct {
	Runner   string `json:"runner"`
	Selector string `json:"selector"`
	Job      string `json:"job"`
}

// CheckBranchSet is the parsed branch entries a results comparison matches heads against.
type CheckBranchSet map[CheckBranch]struct{}

// Matches reports whether a branch-only or repository-qualified entry matches the head.
func (branches CheckBranchSet) Matches(repo, ref string) bool {
	if len(branches) == 0 {
		return false
	}
	if _, ok := branches[CheckBranch{Ref: ref}]; ok {
		return true
	}
	_, ok := branches[CheckBranch{Repo: strings.ToLower(repo), Ref: ref}]
	return ok
}

// MatchesQualified reports whether an entry qualified with repo names ref: the real head branch of
// a pull request whose head is repo's (a fork's), which an unqualified entry never matches.
func (branches CheckBranchSet) MatchesQualified(repo, ref string) bool {
	if len(branches) == 0 || ref == "" {
		return false
	}
	_, ok := branches[CheckBranch{Repo: strings.ToLower(repo), Ref: ref}]
	return ok
}

// CIStatePass, CIStateFail, CIStateNoResult and CIStateUnread are what the read of a check CI
// proves answered (CheckCI.State): the named run passed, it failed, nothing the read found proves
// the check either way, or a read that decides it did not answer: GitHub's, or Dispatch's own read
// of when each merged pull request of an issue with none open merged, where it cannot tell which
// of them is the newest (the case read_failed). Only a pass and a fail carry a result.
const (
	CIStatePass     = "pass"
	CIStateFail     = "fail"
	CIStateNoResult = "no_result"
	CIStateUnread   = "unread"
)

// CheckStateChangedEventType is the event Dispatch appends on a check's issue each time the state
// of one of its `before_merge` checks at an open head, or at a head an open pull request has left,
// changes.
const CheckStateChangedEventType = "check.state_changed"

// CheckStateChangedEventPayload is the payload of check.state_changed, appended on the check's
// issue: the state of one before_merge check at one head, as passStandsOf computed it. The head is
// open, or one an open pull request has left (a former head): PullRequests names the open pull
// requests at the head, or that were at it.
// Check, CheckVersion and State are nil in the set form: the event that tells a head's set of
// checks when no check's own event tells it (a head with no check, a check removed).
// CheckArtifactID is nil where the issue has no Verification document.
type CheckStateChangedEventPayload struct {
	Issue           string                                `json:"issue"`
	CheckArtifactID *string                               `json:"check_artifact_id"`
	Repo            string                                `json:"repo"`
	Head            string                                `json:"head"`
	PullRequests    []int                                 `json:"pull_requests"`
	Checks          []string                              `json:"checks"`
	Check           *string                               `json:"check"`
	CheckVersion    *int                                  `json:"check_version"`
	State           *string                               `json:"state" enum:"yes,no,unknown"`
	Reason          string                                `json:"reason" enum:",fail,no_result,pass_and_fail,read_failed"`
	Roles           []string                              `json:"roles"`
	Results         []string                              `json:"results"`
	ResultSources   []contracts.DispatchCheckResultSource `json:"result_sources,omitempty"`
	CICase          string                                `json:"ci_case" enum:",success,failure,timed_out,action_required,startup_failure,stale,neutral,skipped,cancelled,job_recorded,not_completed,absent,no_head,github_unreadable,read_failed,not_started,ambiguous"`
	FailedCIRunIDs  []int64                               `json:"failed_ci_run_ids,omitempty"`
	Serial          int64                                 `json:"serial"`
	Quiet           bool                                  `json:"quiet,omitempty"`
}

// MarshalJSON writes each required list a writer left nil as [], never null: every reader of the event
// reads its lists as arrays, and @legion/contracts' schema refuses null for any of them.
func (payload CheckStateChangedEventPayload) MarshalJSON() ([]byte, error) {
	type encoded CheckStateChangedEventPayload
	shape := encoded(payload)
	if shape.PullRequests == nil {
		shape.PullRequests = []int{}
	}
	for _, list := range []*[]string{&shape.Checks, &shape.Roles, &shape.Results} {
		if *list == nil {
			*list = []string{}
		}
	}
	return json.Marshal(shape)
}
