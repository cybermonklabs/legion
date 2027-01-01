package mergewindow

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/checknames"
	"github.com/sjawhar/envoy/cievidence"
)

const unreadCodeOwnersPrefix = "changed files or CODEOWNERS data for #"

// QueuePlaceUnread is whether pr's queue place was not read at Head: it may be in the merge queue
// though no read says so. The loader marks UnreadQueue while a queued row's queue_head differs
// from Head; a QueueHead that is not "" and differs from Head is unread on its own too, so a
// snapshot that carries it without that mark is still unread.
func QueuePlaceUnread(pr PullRequest) bool {
	return queuePlaceUnread(&pr)
}

// queuePlaceUnread is QueuePlaceUnread read through a pointer, so the window's predicates, which
// run for each pair of pull requests, copy no PullRequest to ask it.
func queuePlaceUnread(pr *PullRequest) bool {
	return slices.Contains(pr.Unread, UnreadQueue) || pr.QueueHead != "" && pr.QueueHead != pr.Head
}

func queuedAndRead(pr *PullRequest) bool {
	return pr.Queued && !queuePlaceUnread(pr)
}

// Ready applies the spec's rule of a ready pull request with required, the repository's required
// checks, and approval, the deployment's approval check, which with required decides the
// repository's mode (ApprovalCheck.CheckMode). A queued pull request is ready on the "queued"
// basis whatever else is known, its checks and its approval included, in both modes, since queued
// work lands, but only while its queue place was read: a queue place that was not read is never
// that basis. Otherwise a draft is not ready, and a state fact that was not read at the head
// answers Unread rather than a verdict. A pull request GitHub answered CONFLICTING at its head and
// base (MergeableConflicting) is then not ready, whatever its approval, so it holds nothing.
//
// In review mode a reviews fact that was not read then answers Unread. Each standing approval
// counts, at the commit it approved and at every later head, whatever commits follow it, as GitHub
// counts an approval it has not dismissed under rules that neither dismiss an approval on a push
// nor require an approval of the last push. The base's review rules (PullRequest.ReviewRules)
// decide how many such approvals, by distinct reviewers, it needs, one at least, and each set of
// owners of its change at Head (PullRequest.CodeOwners) needs one by a member, or, for a set that
// names a team, GitHub's review decision APPROVED at Head; no writer's request for changes may
// stand (reviewApproval). The pull request is ready since the last of those needs came to hold, by
// the standing approvals that a record dates (Approval.At). Review rules no complete read of this
// release recorded, and a parameter of the base's pull_request rules that Ready does not enforce,
// in either mode, answer Unread (unenforcedRule).
//
// In check mode approval is only the approval check's run by its App at Head, concluded success
// (PullRequest.ApprovalCheck), and the pull request is ready since that run completed. Reviews
// supply nothing, and an unread reviews fact holds nothing, while an unread approval check answers
// Unread. No approval check carries across a merge of the base: the check's writer posts the
// check at the resulting head.
//
// With an approval, in either mode, a checks fact must have been read at Head, since a view of an
// older head says nothing of it, and every required check except merge-window, Legion merge order,
// merge-bot unless the rules take it from an App other than the bot's own, and, in check mode, the
// approval check must have passed there (requiredChecksRefusal). Review rules or code
// owners not read do not hide those checks: a check
// not read or not passed answers before them, so a pull request whose check failed holds nothing
// as not ready rather than as not judged. A pull request
// not ready by its approval, a draft and a conflicting one included, answers Unread while its
// queue place was not read, since it may be queued. Ready judges rules that pin no check to an
// App; ReadyWithChecks takes the rules' pins, by which a pinned check passes only by its App's run.
func Ready(pr PullRequest, required []string, approval ApprovalCheck) Readiness {
	return ReadyWithChecks(pr, required, required, nil, approval)
}

// ReadyWithChecks uses the ruleset to select the approval source and checks for head readiness,
// with apps, the Apps the rules take each required check from alone (BranchRules.CheckApps).
func ReadyWithChecks(pr PullRequest, rules, checks []string, apps map[string][]int64, approval ApprovalCheck) Readiness {
	if queuedAndRead(&pr) {
		return Readiness{Ready: true, Basis: "queued"}
	}
	var readiness Readiness
	if !pr.Draft {
		readiness = ApprovalReadinessWithChecks(pr, rules, checks, apps, approval)
	}
	if !readiness.Ready && readiness.Unread == "" && QueuePlaceUnread(pr) {
		return pr.unreadAs(UnreadQueue, fmt.Sprintf("the queue of #%d", pr.Number))
	}
	return readiness
}

func (pr PullRequest) unreadAs(fact, text string) Readiness {
	return Readiness{Unread: text, Fact: fact, Cause: pr.UnreadCauses[fact]}
}

func (pr PullRequest) stateUnread() bool {
	return pr.FactsHead != pr.Head || slices.Contains(pr.Unread, UnreadState)
}

// ApprovalReadiness is Ready's rule without its queued basis, which the merge bot also uses:
// the head's state and GitHub's conflict answer, the approval of the repository's mode, then
// the checks at Head, each check that apps (BranchRules.CheckApps) pins to an App from that App's
// run alone. Fact identifies an unread fact and Failed a required check that did not pass.
func ApprovalReadiness(pr PullRequest, required []string, apps map[string][]int64, approval ApprovalCheck) Readiness {
	return ApprovalReadinessWithChecks(pr, required, required, apps, approval)
}

// ApprovalReadinessWithChecks keeps approval-source selection tied to the ruleset.
func ApprovalReadinessWithChecks(pr PullRequest, rules, checks []string, apps map[string][]int64, approval ApprovalCheck) Readiness {
	approved, approvalCheck, settled := approvalFacts(pr, rules, approval)
	if settled {
		return approved
	}
	short := pr.Head[:min(7, len(pr.Head))]
	if name := unreadRequiredStatus(pr, checks, apps, approvalCheck); name != "" {
		r := pr.unreadAs(UnreadChecks, fmt.Sprintf("the checks of #%d at %s", pr.Number, short))
		r.approvalBasis = approved.Basis
		r.UnreadRequiredStatus = name
		return r
	}
	if pr.ChecksHead == "" || pr.ChecksHead != pr.Head || slices.Contains(pr.Unread, UnreadChecks) {
		return pr.unreadAs(UnreadChecks, fmt.Sprintf("the checks of #%d at %s", pr.Number, short))
	}
	if name, refusal := requiredChecksRefusal(pr, checks, apps, approvalCheck); refusal != "" {
		return Readiness{Reason: refusal + " at " + short, Failed: name, Copied: true}
	}
	return approved
}

func unreadRequiredStatus(pr PullRequest, required []string, apps map[string][]int64, approval ApprovalCheck) string {
	for _, name := range required {
		if !IsMergeOutputCheck(name) && name != checknames.MergeBotCheck && name != approval.Name &&
			len(apps[name]) == 0 && slices.Contains(pr.LostStatusContexts, name) {
			return name
		}
	}
	return ""
}

func approvalFacts(pr PullRequest, rules []string, approval ApprovalCheck) (approved Readiness, approvalCheck ApprovalCheck, settled bool) {
	short := pr.Head[:min(7, len(pr.Head))]
	if pr.stateUnread() {
		return pr.unreadAs(UnreadState, fmt.Sprintf("the state of #%d at %s", pr.Number, short)), ApprovalCheck{}, true
	}
	if pr.Mergeable == MergeableConflicting {
		return Readiness{Reason: fmt.Sprintf("GitHub answers that #%d at %s conflicts with %s", pr.Number, short, pr.BaseRef), Copied: true}, ApprovalCheck{}, true
	}
	checkMode := approval.CheckMode(rules)
	if checkMode {
		approvalCheck = approval
	}
	if slices.Contains(pr.Unread, UnreadReviewRules) {
		approved = Readiness{Unread: fmt.Sprintf("the review rules of #%d's base", pr.Number), Fact: UnreadReviewRules}
	} else if r := unenforcedRule(pr, checkMode); r.Unread != "" {
		return r, approvalCheck, true
	} else if checkMode {
		approved = checkApproval(pr, approval, short)
	} else {
		approved = reviewApproval(pr)
	}
	return approved, approvalCheck, !approved.Ready && approved.Fact != UnreadCodeOwners && approved.Fact != UnreadReviewRules
}

func RunningHolder(pr PullRequest, rules, checks []string, apps map[string][]int64, approval ApprovalCheck) ([]RunningCheck, bool) {
	if pr.Draft || pr.Queued || QueuePlaceUnread(pr) || pr.Mergeable != MergeableYes || pr.ReviewDecision != ReviewDecisionApproved {
		return nil, false
	}
	approved, approvalCheck, _ := approvalFacts(pr, rules, approval)
	if !approved.Ready || pr.ChecksHead == "" || pr.ChecksHead != pr.Head || slices.Contains(pr.Unread, UnreadChecks) {
		return nil, false
	}
	if slices.Contains(rules, checknames.MergeBotCheck) && !slices.Contains(checks, checknames.MergeBotCheck) {
		checks = append(slices.Clone(checks), checknames.MergeBotCheck)
	}
	return RunningRequiredChecks(pr, checks, apps, approvalCheck)
}
func reviewApproval(pr PullRequest) Readiness {
	if slices.Contains(pr.Unread, UnreadReviews) {
		return pr.unreadAs(UnreadReviews, fmt.Sprintf("the reviews of #%d", pr.Number))
	}
	short := pr.Head[:min(7, len(pr.Head))]
	if len(pr.ChangesRequested) > 0 {
		return Readiness{Reason: fmt.Sprintf("changes requested by %s stand at %s", strings.Join(pr.ChangesRequested, ", "), short)}
	}
	var approved string
	for _, a := range pr.Approvals {
		if approved == "" || a.Commit == pr.Head {
			approved = a.Commit
		}
	}
	need := max(1, pr.ReviewRules.Approvals)
	stand, since := approvalsSince(pr.Approvals, need, func(string) bool { return true })
	if stand < need {
		if need > 1 {
			return Readiness{Reason: fmt.Sprintf("%d of the %d approvals its base's rules require stand at %s", stand, need, short)}
		}
		return Readiness{}
	}
	if slices.Contains(pr.Unread, UnreadCodeOwners) {
		return Readiness{Unread: fmt.Sprintf("%s%d", unreadCodeOwnersPrefix, pr.Number), Fact: UnreadCodeOwners}
	}
	for _, set := range pr.CodeOwners {
		met, at, refusal := ownersStand(pr, set, short)
		if !met {
			return refusal
		}
		if at.After(since) {
			since = at
		}
	}
	return Readiness{Ready: true, Basis: "approved at " + approved[:min(7, len(approved))], Since: since}
}

func ownersStand(pr PullRequest, set CodeOwnerSet, short string) (met bool, at time.Time, refusal Readiness) {
	member := func(reviewer string) bool { return slices.Contains(set.Members, strings.ToLower(reviewer)) }
	if n, dated := approvalsSince(pr.Approvals, 1, member); n == 1 {
		return true, dated, Readiness{}
	}
	switch {
	case set.Team && pr.ReviewDecision == ReviewDecisionApproved:
		return true, time.Time{}, Readiness{}
	case set.Team && pr.ReviewDecision == "":
		return false, time.Time{}, Readiness{Unread: fmt.Sprintf("GitHub's review decision of #%d at %s", pr.Number, short), Fact: UnreadCodeOwners}
	case slices.ContainsFunc(set.Owners, func(owner string) bool { return !strings.HasPrefix(owner, "@") }):
		return false, time.Time{}, Readiness{Unread: ownersFact(set.Path, pr.Number), Fact: UnreadCodeOwners, Copied: true}
	}
	reason := fmt.Sprintf("no approval by an owner of %s (%s) stands at %s", set.Path, strings.Join(set.Owners, " "), short)
	if set.Team {
		reason += ", and GitHub's review decision is " + pr.ReviewDecision
	}
	return false, time.Time{}, Readiness{Reason: reason, Copied: true}
}

func approvalsSince(approvals []Approval, need int, counts func(reviewer string) bool) (int, time.Time) {
	earliest := map[string]time.Time{}
	for _, a := range approvals {
		reviewer := strings.ToLower(a.Reviewer)
		if !counts(reviewer) {
			continue
		}
		if at, seen := earliest[reviewer]; !seen || !a.At.IsZero() && (at.IsZero() || a.At.Before(at)) {
			earliest[reviewer] = a.At
		}
	}
	var dated []time.Time
	for _, at := range earliest {
		if !at.IsZero() {
			dated = append(dated, at)
		}
	}
	slices.SortFunc(dated, time.Time.Compare)
	var since time.Time
	if len(dated) >= need {
		since = dated[need-1]
	}
	return min(len(earliest), need), since
}

func unenforcedRule(pr PullRequest, checkMode bool) Readiness {
	rules, rule := pr.ReviewRules, ""
	switch {
	case rules.LastPushApproval:
		rule = RuleLastPushApproval
	case rules.ThreadResolution:
		rule = RuleThreadResolution
	case rules.RequiredReviewers:
		rule = RuleRequiredReviewers
	case checkMode && rules.Approvals > 0:
		rule = RuleApprovals
	case checkMode && rules.CodeOwners:
		rule = RuleCodeOwners
	default:
		return Readiness{}
	}
	return Readiness{Unread: fmt.Sprintf("the rule %s of #%d's base", rule, pr.Number), Fact: rule}
}

func checkApproval(pr PullRequest, approval ApprovalCheck, short string) Readiness {
	if slices.Contains(pr.Unread, UnreadApprovalCheck) {
		return pr.unreadAs(UnreadApprovalCheck, fmt.Sprintf("the approval check of #%d at %s", pr.Number, short))
	}
	run := pr.ApprovalCheck
	if run == nil || run.Head != pr.Head || run.AppID != approval.AppID {
		return Readiness{Reason: fmt.Sprintf("no run of the approval check %s by App %d at %s", approval.Name, approval.AppID, short), Copied: true}
	}
	switch cievidence.Conclusion(run.Conclusion).Class() {
	case cievidence.ClassPass:
		return Readiness{Ready: true, Basis: fmt.Sprintf("approval check %s passed at %s", approval.Name, short), Since: run.CompletedAt, Copied: true}
	case cievidence.ClassNotCompleted:
		return Readiness{Reason: fmt.Sprintf("the approval check %s is still running at %s", approval.Name, short), Copied: true}
	default:
		return Readiness{Reason: fmt.Sprintf("the approval check %s concluded %s at %s", approval.Name, run.Conclusion, short), Copied: true}
	}
}

func requiredChecksRefusal(pr PullRequest, required []string, apps map[string][]int64, approvalCheck ApprovalCheck) (string, string) {
	for _, name := range required {
		pins := apps[name]
		switch {
		case name == checknames.MergeBotCheck:
			if pins = otherAppsMergeBot(pins); len(pins) == 0 {
				continue
			}
		case IsMergeOutputCheck(name):
			continue
		}
		var stands string
		switch {
		case len(pins) != 0:
			for _, app := range pins {
				if name == approvalCheck.Name && app == approvalCheck.AppID {
					continue
				}
				if stands = pinnedCheckRefusal(pr.CheckRuns, name, app); stands != "" {
					break
				}
			}
			if stands == "" {
				continue
			}
			if reason := pr.NotPassedChecks[name]; reason != "" {
				stands = "reads " + reason
			}
		case approvalCheck.Name != "" && name == approvalCheck.Name:
			continue
		case slices.Contains(pr.FailedChecks, name):
			stands = "failed"
		case slices.Contains(pr.PassedChecks, name):
			continue
		case slices.Contains(pr.RunningChecks, name):
			stands = "is still running"
		case pr.NotPassedChecks[name] != "":
			stands = "reads " + pr.NotPassedChecks[name]
		default:
			stands = "has no passing run"
		}
		return name, "the required check " + name + " " + stands
	}
	return "", ""
}

func pinnedCheckRefusal(runs []CheckRun, name string, app int64) string {
	run, found := checkRunOfApp(runs, name, app)
	if !found {
		return fmt.Sprintf("has no run from App %d", app)
	}
	if run.Failed {
		return "failed"
	}
	switch cievidence.Conclusion(run.Conclusion).Class() {
	case cievidence.ClassNotCompleted:
		return "is still running"
	case cievidence.ClassPass, cievidence.ClassNoResult:
		return ""
	default:
		return "has no passing run"
	}
}

func settledNotReady(pr PullRequest, r Readiness, checks []string, apps map[string][]int64, approvalCheck ApprovalCheck, strict bool) bool {
	switch r.Fact {
	case UnreadState, UnreadReviews, UnreadApprovalCheck, UnreadReviewRules, UnreadCodeOwners,
		RuleApprovals, RuleCodeOwners, RuleLastPushApproval, RuleThreadResolution, RuleRequiredReviewers:
	default:
		return false
	}
	if r.Unread == "" || pr.Queued || QueuePlaceUnread(pr) ||
		pr.ChecksHead == "" || pr.ChecksHead != pr.Head || slices.Contains(pr.Unread, UnreadChecks) ||
		unreadRequiredStatus(pr, checks, apps, approvalCheck) != "" {
		return false
	}
	if name, _ := requiredChecksRefusal(pr, checks, apps, approvalCheck); name != "" {
		return true
	}
	if !strict {
		return false
	}
	_, failed := FirstUnsuccessfulCheck(pr, checks, apps)
	return failed
}

func approvalRefused(pr PullRequest, approval ApprovalCheck, checkMode bool) bool {
	if pr.Queued || QueuePlaceUnread(pr) {
		return false
	}
	short := pr.Head[:min(7, len(pr.Head))]
	if checkMode {
		approved := checkApproval(pr, approval, short)
		return !approved.Ready && approved.Unread == ""
	}
	if slices.Contains(pr.Unread, UnreadReviews) {
		return false
	}
	need := 1
	if !slices.Contains(pr.Unread, UnreadReviewRules) {
		need = max(1, pr.ReviewRules.Approvals)
	}
	if stand, _ := approvalsSince(pr.Approvals, need, func(string) bool { return true }); len(pr.ChangesRequested) > 0 || stand < need {
		return true
	}
	return !slices.Contains(pr.Unread, UnreadCodeOwners) && slices.ContainsFunc(pr.CodeOwners, func(set CodeOwnerSet) bool {
		met, _, refusal := ownersStand(pr, set, short)
		return !met && refusal.Unread == ""
	})
}
