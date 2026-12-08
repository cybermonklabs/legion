package mergebot_test

import (
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

// The repository the bot runs for, its default branch and the head of that branch the groups of
// these tests are built on.
const (
	botRepo    = "cybermonklabs/legion"
	botBranch  = "main"
	botBaseSHA = "base00000000000000000000000000000000000a"
)

// botRequired are the repository's required checks as the cutover leaves them, with the bot's
// own check among them: no readiness read before a group counts that one.
var botRequired = []string{"pr-title", "legion-verdict", mergewindow.BotCheckRunName}

// botPassAt is the time of the window pass these tests judge.
var botPassAt = time.Date(2026, 12, 7, 18, 0, 0, 0, time.UTC)

// readyPull is #number at head-<number>, ready by every fact of R1: read at its head, approved
// there, a success there for
// ci-ok and for every required check but the bot's own, GitHub's MERGEABLE answer, no draft, and
// an issue at the given priority whose board rank orders it among its project's pull requests.
func readyPull(number, priority int) mergewindow.PullRequest {
	head := botHead(number)
	return mergewindow.PullRequest{
		Number: number, Head: head, FactsHead: head, HeadRef: fmt.Sprintf("branch-%d", number), BaseRef: botBranch,
		ChecksHead:       head,
		Approvals:        []mergewindow.Approval{{Reviewer: "alice", Commit: head, At: botPassAt.Add(-time.Hour), Proof: mergewindow.Readiness{Ready: true}}},
		PassedChecks:     []string{mergebot.CIOKCheck, "pr-title", "legion-verdict"},
		SuccessfulChecks: []string{mergebot.CIOKCheck, "pr-title", "legion-verdict"},
		Mergeable:        mergewindow.MergeableYes,
		Rank: mergewindow.DeliveryRank{Known: true, HasIssue: true, IssueKey: fmt.Sprintf("INFRA-%d", number),
			Project: "INFRA", Priority: &priority, BoardRank: fmt.Sprintf("r%03d", number)},
	}
}

// botHead is the head of #number in these tests.
func botHead(number int) string {
	return fmt.Sprintf("head%037d", number)
}

// freeAdmission is the window's admission of p at its head, which every rule of the window but
// the queue cap frees.
func freeAdmission(p mergewindow.PullRequest) mergewindow.Admission {
	return mergewindow.Admission{Number: p.Number, Head: p.Head, Kind: mergewindow.Free,
		Reason: botRepo + " has no queue cap", Rank: "P" + fmt.Sprint(*p.Rank.Priority), Readiness: "approved at " + p.Head[:7]}
}

// botInput is one pass of the window as the bot reads it: prs with an admission each, every
// issue's results passing, and the outcomes the group size is read from.
func botInput(prs []mergewindow.PullRequest, outcomes []mergebot.Outcome) mergebot.Input {
	in := mergebot.Input{
		Repo: botRepo, ID: uuid.MustParse("019404f0-0000-7000-8000-00000000007a"), Now: botPassAt, Mode: mergebot.ModePrint,
		Snapshot: mergewindow.Snapshot{Repo: botRepo, DefaultBranch: botBranch, BaseSHA: botBaseSHA,
			RequiredChecks: botRequired, PullRequests: prs},
		Results:  map[int]mergebot.IssueResults{},
		Outcomes: outcomes,
	}
	for _, p := range prs {
		in.Evaluation.Admissions = append(in.Evaluation.Admissions, freeAdmission(p))
		in.Results[p.Number] = mergebot.IssueResults{Read: true}
	}
	return in
}

// botMembers is the numbers of g's members, in the order the group applies them.
func botMembers(g mergebot.Group) []int {
	numbers := make([]int, len(g.Members))
	for i, m := range g.Members {
		numbers[i] = m.Number
	}
	return numbers
}

// allLeftOutReasons is every code a group's record can give for a pull request it leaves out
// (mergebot.LeftOutReason), each once.
var allLeftOutReasons = []mergebot.LeftOutReason{
	mergebot.LeftOutNotApproved, mergebot.LeftOutCIOKNotPassed, mergebot.LeftOutCheckNotPassed,
	mergebot.LeftOutNotMergeable, mergebot.LeftOutHeld, mergebot.LeftOutDraft,
	mergebot.LeftOutIssueResultsNotPassed, mergebot.LeftOutBeyondSize, mergebot.LeftOutWaitsForLayer,
	mergebot.LeftOutWaitsForCap, mergebot.LeftOutNotJudged, mergebot.LeftOutFactNotRead,
}

// requireLeftOut fails t unless g holds no member and leaves out exactly want.
func requireLeftOut(t *testing.T, g mergebot.Group, want ...mergebot.LeftOut) {
	t.Helper()
	if len(g.Members) != 0 || !leftOutEqual(g.LeftOut, want) {
		t.Fatalf("the group holds %v and leaves out\n%v\nwant no member and\n%v", botMembers(g), leftOutText(g.LeftOut), leftOutText(want))
	}
}

// leftOutEqual is whether two records of pull requests left out are the same rows in the same
// order, each rank compared by what it says (reflect.DeepEqual follows its priority's pointer),
// and an empty record equal to none.
func leftOutEqual(got, want []mergebot.LeftOut) bool {
	return len(got) == 0 && len(want) == 0 || reflect.DeepEqual(got, want)
}

// leftOutText is each row of a record of pull requests left out, one to a line.
func leftOutText(rows []mergebot.LeftOut) string {
	var lines []string
	for _, r := range rows {
		priority := "none"
		if r.Rank.Priority != nil {
			priority = fmt.Sprint(*r.Rank.Priority)
		}
		lines = append(lines, fmt.Sprintf("  #%d %s check=%q behind=%d fact=%q rank={known=%t issue=%s P%s board=%s}",
			r.Number, r.Reason, r.Check, r.Behind, r.Fact, r.Rank.Known, r.Rank.IssueKey, priority, r.Rank.BoardRank))
	}
	return strings.Join(lines, "\n")
}

// landedOutcomes is n pull-request heads that merged, newest first, numbered from 1000 so no
// head of a group of these tests is among them.
func landedOutcomes(n int) []mergebot.Outcome {
	outcomes := make([]mergebot.Outcome, n)
	for i := range outcomes {
		number := 1000 + i
		outcomes[i] = mergebot.Outcome{Repo: botRepo, Number: number, Head: botHead(number), Kind: mergebot.OutcomeLanded,
			At: botPassAt.Add(-time.Duration(i+1) * time.Minute)}
	}
	return outcomes
}

// ownFailureOutcome is one pull-request head that a red group removed for a failure of its own,
// recorded times times, as a head held in that many cumulative merge groups could be recorded.
func ownFailureOutcome(number, times int) []mergebot.Outcome {
	outcomes := make([]mergebot.Outcome, times)
	for i := range outcomes {
		outcomes[i] = mergebot.Outcome{Repo: botRepo, Number: number, Head: botHead(number), Kind: mergebot.OutcomeLeftOwnFailure,
			At: botPassAt.Add(-time.Duration(i+1) * time.Second), Test: "e2e/rich-list-tab.e2e.ts:30"}
	}
	return outcomes
}
