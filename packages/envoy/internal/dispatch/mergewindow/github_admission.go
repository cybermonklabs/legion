package mergewindow

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/checknames"
	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/contracts"
)

// AdmissionProducer names the check runs of Dispatch's own that the admission treats apart. App and
// Check are the check the caller will publish after admission: App identifies that producer, not
// the App that reads the pull request, and no source is exempt when App is zero. DispatchApp is
// Dispatch's own GitHub App, which the setting DISPATCH_APP_ID names: a required `Dispatch
// verification` counts only from it, beside each App the rules take it from, and with
// DispatchApp zero it never passes. R1 leaves the bot's and the window's own checks out of
// readiness, whoever reads it (outputApp): merge-bot from MergeBotApp, and the window's check, by
// either of its names, from the App the window posts it from.
type AdmissionProducer struct {
	App         int64
	Check       string
	DispatchApp int64
}

// AdmissionPolicy selects any check evidence needed in addition to the
// branch's effective GitHub rules.
type AdmissionPolicy uint8

const (
	BranchRulesAdmission AdmissionPolicy = iota
	RequireHeadCIOK
)

// UnreadMergeability identifies a readiness answer with no answer of Dispatch's git worker whether
// the head merges with the head of the default branch (PullRequest.GitConflict). GitHub's own
// conflict result counts for nothing: GitHub keeps a test merge commit on an older base for up to
// 12 hours after another pull request merges.
const UnreadMergeability = "mergeable"

func conflictResultOf(number int) string {
	return fmt.Sprintf("the git worker's conflict result for #%d", number)
}

func (p AdmissionProducer) ownsName(name string) bool {
	return p.App > 0 && p.Check != "" && name == p.Check
}

// outputApp is the App whose runs of the required check name the admission counts for nothing, and
// where a rule takes name from that App alone, the check holds nothing; zero where name is no
// output of Dispatch's. R1's only exceptions are merge-bot and the window's check, which the bot
// and the window post: the caller's own check comes from App; merge-bot from MergeBotApp; and the
// window's check, under either name (merge-window, or Legion merge order, its name under
// INFRA-4843), from App where the caller is the window, else from DispatchApp, the App the window
// posts from. A check of that name from any other App counts as any other check.
func (p AdmissionProducer) outputApp(name string) int64 {
	switch {
	case p.ownsName(name):
		return p.App
	case name == checknames.MergeBotCheck:
		return MergeBotApp
	case !windowCheck(name):
		return 0
	case windowCheck(p.Check) && p.App > 0:
		return p.App
	}
	return p.DispatchApp
}

// CountsForNothing is whether a result of the required check name, from app (zero for a commit
// status), is one the admission counts for nothing (admissionChecks): a run from the check's output
// App (outputApp), or any result of a check whose rules take it from that App alone (pins), which
// holds nothing. A new result of such a check asks nothing of readiness, so the reader of GitHub's
// facts keeps the checks it read beside it.
func (p AdmissionProducer) CountsForNothing(name string, app int64, pins []int64) bool {
	out := p.outputApp(name)
	return out > 0 && (app == out || len(pins) == 1 && pins[0] == out)
}

func windowCheck(name string) bool {
	return name == checknames.MergeWindowCheck || name == checknames.MergeOrderCheck
}

// WindowReadiness applies the GitHub rule without withdrawing a confirmed queue entry.
func WindowReadiness(pr PullRequest, base string, producer AdmissionProducer, policy AdmissionPolicy) Readiness {
	if queuedAndRead(&pr) {
		return Readiness{Ready: true, Basis: "queued"}
	}
	r := GitHubAdmission(pr, base, producer, policy)
	if !r.Ready && r.Unread == "" && QueuePlaceUnread(pr) {
		return pr.unreadAs(UnreadQueue, fmt.Sprintf("the queue of #%d", pr.Number))
	}
	return r
}

func (pr *PullRequest) gitHubReadinessAt(base string) *GitHubReadiness {
	o := pr.GitHubReadiness
	if o == nil || pr.Head == "" || o.Head != pr.Head || o.BaseRef != pr.BaseRef ||
		base == "" || o.Base != base && !pr.ReadinessBeforePush || StateUnread(*pr) {
		return nil
	}
	return o
}

func (pr PullRequest) owedReadFact() string {
	return fmt.Sprintf("the GitHub facts of #%d, not read since %s", pr.Number, pr.ReadOwedSince.UTC().Format(time.RFC3339))
}

// StateUnread is whether p's GitHub state is not read now: its last read failed (UnreadState), or
// a read it owes has passed GitHubReadBound (ReadOwedSince). Its draft flag is then the last
// read's, and GitHub may have changed it since.
func StateUnread(p PullRequest) bool {
	return slices.Contains(p.Unread, UnreadState) || p.ReadOwedSince != nil
}

// GitHubAdmission evaluates the observed GitHub facts, and Dispatch's git worker's answer for the
// conflict with the default branch (PullRequest.GitConflict) in place of GitHub's mergeable field.
// It cannot authorize an enqueue, a merge, or a post. The window adds queue and hold decisions; the
// bot adds Dispatch's gates.
func GitHubAdmission(pr PullRequest, base string, producer AdmissionProducer, policy AdmissionPolicy) Readiness {
	if pr.ReadOwedSince != nil {
		return pr.unreadAs(UnreadState, pr.owedReadFact())
	}
	if pr.Draft {
		return Readiness{Reason: "a draft pull request"}
	}
	o := pr.gitHubReadinessAt(base)
	if o == nil {
		return pr.unreadAs(UnreadState, fmt.Sprintf("the GitHub facts of #%d at its current head and base", pr.Number))
	}
	if pr.GitConflictsAt(base) {
		return Readiness{Reason: fmt.Sprintf("git answers that #%d conflicts with %s", pr.Number, pr.GitConflict.Branch), Copied: true}
	}
	switch o.Review {
	case "REVIEW_REQUIRED":
		return Readiness{Reason: "GitHub requires a review"}
	case "CHANGES_REQUESTED":
		return Readiness{Reason: "GitHub reports changes requested"}
	}
	if !pr.gitCleanAt(base) {
		return pr.gitConflictUnread(base)
	}
	ref := pr.BaseRef
	if pr.Stack != nil {
		ref = pr.Stack.Trunk
	}
	rules := o.Rules
	if rules == nil || !rules.Checks.Read || ref == "" || rules.Ref != ref || slices.Contains(pr.Unread, UnreadStack) ||
		slices.Contains(pr.Unread, UnreadReviewRules) {
		return pr.unreadAs(UnreadReviewRules, fmt.Sprintf("the effective rules for #%d", pr.Number))
	}
	var basis string
	switch o.Review {
	case "APPROVED":
		basis = "GitHub approved"
	case "NONE":
		if rules.Reviews.Approvals != 0 {
			return pr.unreadAs(UnreadReviews, fmt.Sprintf("GitHub's review decision for #%d", pr.Number))
		}
		basis = "no general review required"
	default:
		return pr.unreadAs(UnreadReviews, fmt.Sprintf("GitHub's review decision for #%d", pr.Number))
	}
	if r := admissionChecks(pr, o, producer, policy); !r.Ready {
		return r
	}
	return Readiness{Ready: true, Basis: basis}
}

// admissionChecks reads each required check at the pull request's head, as GitHub's rules require
// it there, and none at GitHub's test merge commit, which GitHub may keep on an older base.
func admissionChecks(pr PullRequest, o *GitHubReadiness, producer AdmissionProducer, policy AdmissionPolicy) Readiness {
	rules := o.Rules
	for _, name := range rules.Required {
		pins := rules.Checks.CheckApps[name]
		verification := name == checknames.DispatchVerificationCheck
		if verification && producer.DispatchApp > 0 && !slices.Contains(pins, producer.DispatchApp) {
			pins = append(slices.Clone(pins), producer.DispatchApp)
		}
		app := producer.outputApp(name)
		if app > 0 && len(pins) == 1 && pins[0] == app {
			continue
		}
		if o.HeadChecks == nil || o.HeadChecks.Commit != pr.Head {
			return pr.unreadAs(UnreadChecks, fmt.Sprintf("the required checks of #%d", pr.Number))
		}
		if verification && producer.DispatchApp <= 0 {
			return Readiness{Failed: name, Reason: "the required check " + name + " counts only from Dispatch's App, which no setting names", Copied: true}
		}
		if policy == RequireHeadCIOK && name == contracts.CIOKJob && len(pins) == 0 {
			return Readiness{Failed: name, Reason: "the required check " + name + " has no App pin", Copied: true}
		}
		if why := requiredGitHubCheck(name, pins, app, o.HeadChecks.Contexts); why != "" {
			return Readiness{Failed: name, Reason: "the required check " + name + " " + why, Copied: true}
		}
	}
	return Readiness{Ready: true}
}

func requiredGitHubCheck(name string, pins []int64, ownApp int64, checks []GitHubCheckEvidence) string {
	if len(pins) != 0 {
		for _, app := range pins {
			if ownApp > 0 && app == ownApp {
				continue
			}
			var latest GitHubCheckEvidence
			for _, check := range checks {
				if check.Name == name && check.App == app && app > 0 && check.Run > latest.Run {
					latest = check
				}
			}
			if latest.Run == 0 {
				return fmt.Sprintf("has no run from App %d", app)
			}
			if why := gitHubCheckRefusal(latest); why != "" {
				return why
			}
		}
		return ""
	}
	found := false
	for _, check := range checks {
		if check.Name != name {
			continue
		}
		found = true
		if ownApp > 0 && check.Run > 0 && check.App == ownApp {
			continue
		}
		if slices.ContainsFunc(checks, func(other GitHubCheckEvidence) bool { return supersedesGitHubCheck(other, check) }) {
			continue
		}
		if why := gitHubCheckRefusal(check); why != "" {
			return why
		}
	}
	if !found && ownApp == 0 {
		return "has no passing result"
	}
	return ""
}

func supersedesGitHubCheck(a, b GitHubCheckEvidence) bool {
	if a.Name != b.Name {
		return false
	}
	if b.Run == 0 {
		return a.Run == 0 && a.At.After(b.At)
	}
	return b.App > 0 && a.App == b.App && a.Run > b.Run
}

func gitHubCheckRefusal(check GitHubCheckEvidence) string {
	if check.Run == 0 {
		switch check.State {
		case "SUCCESS":
			return ""
		case "PENDING", "EXPECTED":
			return "is still running"
		default:
			return "has no passing result"
		}
	}
	if check.State != "COMPLETED" {
		return "is still running"
	}
	switch cievidence.Conclusion(strings.ToLower(check.Conclusion)).Class() {
	case cievidence.ClassPass, cievidence.ClassNoResult:
		return ""
	default:
		return "has no passing run"
	}
}
