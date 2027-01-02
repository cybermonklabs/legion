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
// the App that reads the pull request, and with App zero no source of Check is exempt. DispatchApp
// is Dispatch's own GitHub App, which the setting DISPATCH_APP_ID names: a required `Dispatch
// verification` counts only from it, beside each App the rules take it from, and with DispatchApp
// zero it never passes. Readiness counts no `merge-window` run from DispatchApp, the App the window
// posts that check with.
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

// UnreadMergeability identifies a readiness answer whose facts GitHub answered at the head and
// base, but with no conflict result: GitHub drops that answer at each push to the base.
const UnreadMergeability = "mergeable"

func (p AdmissionProducer) ownsName(name string) bool {
	return p.App > 0 && p.Check != "" && name == p.Check
}

func (p AdmissionProducer) ownApp(name string) int64 {
	switch {
	case p.ownsName(name):
		return p.App
	case name == checknames.MergeWindowCheck && p.DispatchApp > 0:
		return p.DispatchApp
	}
	return 0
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
		base == "" || (o.Base != base || o.BaseBehindRead) && !pr.ReadinessBeforePush || StateUnread(*pr) {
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

// GitHubAdmission evaluates only the observed GitHub facts. It cannot authorize an enqueue,
// a merge, or a post. The window adds queue and hold decisions; the bot adds Dispatch's gates.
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
	if o.Conflict == MergeableConflicting {
		return Readiness{Reason: fmt.Sprintf("GitHub answers that #%d conflicts with %s", pr.Number, pr.BaseRef), Copied: true}
	}
	switch o.Review {
	case "REVIEW_REQUIRED":
		return Readiness{Reason: "GitHub requires a review"}
	case "CHANGES_REQUESTED":
		return Readiness{Reason: "GitHub reports changes requested"}
	}
	if o.Conflict != MergeableYes {
		return pr.unreadAs(UnreadMergeability, fmt.Sprintf("GitHub's conflict result for #%d", pr.Number))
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

func admissionChecks(pr PullRequest, o *GitHubReadiness, producer AdmissionProducer, policy AdmissionPolicy) Readiness {
	rules := o.Rules
	for _, name := range rules.Required {
		pins := rules.Checks.CheckApps[name]
		verification := name == checknames.DispatchVerificationCheck
		if verification && producer.DispatchApp > 0 && !slices.Contains(pins, producer.DispatchApp) {
			pins = append(slices.Clone(pins), producer.DispatchApp)
		}
		if app := producer.ownApp(name); app > 0 && len(pins) == 1 && pins[0] == app {
			continue
		}
		if o.HeadChecks == nil || o.HeadChecks.Commit != pr.Head || o.MergeChecks == nil || o.MergeChecks.Commit == "" {
			return pr.unreadAs(UnreadChecks, fmt.Sprintf("the required checks of #%d", pr.Number))
		}
		if verification && producer.DispatchApp <= 0 {
			return Readiness{Failed: name, Reason: "the required check " + name + " counts only from Dispatch's App, which no setting names", Copied: true}
		}
		headCIOK := policy == RequireHeadCIOK && name == contracts.CIOKJob
		if headCIOK && len(pins) == 0 {
			return Readiness{Failed: name, Reason: "the required check " + name + " has no App pin", Copied: true}
		}
		checks := o.HeadChecks.Contexts
		if holdsGitHubEvidence(o.MergeChecks.Contexts, name) {
			if headCIOK {
				if why := requiredGitHubCheck(name, pins, 0, checks); why != "" {
					return Readiness{Failed: name, Reason: "the required check " + name + " on the pull request head " + why, Copied: true}
				}
			}
			checks = o.MergeChecks.Contexts
		}
		app := producer.ownApp(name)
		if why := requiredGitHubCheck(name, pins, app, checks); why != "" {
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
		if check.Name != name || !gitHubEvidence(check) {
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

// gitHubEvidence reports whether check can stand for its name: a commit status (Run 0) named for a
// check that Dispatch's or Legion's own processes post (checknames.DispatchWritten) cannot, since
// only that check's run counts (spec R32, R11e). Any other check run or commit status can.
func gitHubEvidence(check GitHubCheckEvidence) bool {
	return check.Run > 0 || !checknames.DispatchWritten(check.Name)
}

// holdsGitHubEvidence reports whether checks hold a context of name that can stand for it
// (gitHubEvidence): where the test merge holds one, the admission reads the test merge's checks in
// place of the head's.
func holdsGitHubEvidence(checks []GitHubCheckEvidence, name string) bool {
	return slices.ContainsFunc(checks, func(c GitHubCheckEvidence) bool { return c.Name == name && gitHubEvidence(c) })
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
