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

var botRequired = []string{mergebot.CIOKCheck, "pr-title", "legion-verdict", mergewindow.BotCheckRunName}

// botPassAt is the time of the window pass these tests judge.
var botPassAt = time.Date(2026, 12, 7, 18, 0, 0, 0, time.UTC)

// botQueueSettings is the merge_queue rule of the repository these tests judge, unless a test sets
// its own: 50 entries to build and 50 to merge.
var botQueueSettings = mergebot.QueueSettings{Build: 50, Merge: 50}

// readyPull is #number at head-<number>, ready by every required fact: read at its head, approved
// there, a success there for
// ci-ok and for every required check but the bot's own, GitHub's MERGEABLE answer, no draft, and
// an issue at the given priority whose board rank orders it among its project's pull requests.
func readyPull(number, priority int) mergewindow.PullRequest {
	head := botHead(number)
	return mergewindow.PullRequest{
		Number: number, Head: head, FactsHead: head, HeadRef: fmt.Sprintf("branch-%d", number), BaseRef: botBranch,
		ChecksHead:       head,
		Approvals:        []mergewindow.Approval{{Reviewer: "alice", Commit: head, At: botPassAt.Add(-time.Hour), Proof: mergewindow.Readiness{Ready: true}}},
		PassedChecks:     []string{mergebot.CIOKCheck, "pr-title", "private-names", "legion-verdict"},
		SuccessfulChecks: []string{mergebot.CIOKCheck, "pr-title", "private-names", "legion-verdict"},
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
	rank := "none"
	if p.Rank.Priority != nil {
		rank = "P" + fmt.Sprint(*p.Rank.Priority)
	}
	return mergewindow.Admission{Number: p.Number, Head: p.Head, Kind: mergewindow.Free,
		Reason: botRepo + " has no queue cap", Rank: rank, Readiness: "approved at " + p.Head[:7]}
}

// botInput is one pass of the window as the bot reads it: prs with an admission each, every
// issue's results passing, the configured maximum group size, and a ruleset whose merge_queue rule
// allows 50 entries to build and 50 to merge (botQueueSettings), more than any group here holds.
func botInput(prs []mergewindow.PullRequest, size int) mergebot.Input {
	in := mergebot.Input{
		Repo: botRepo, ID: uuid.MustParse("019404f0-0000-7000-8000-00000000007a"), Now: botPassAt, Mode: mergebot.ModePrint,
		Snapshot: mergewindow.Snapshot{Repo: botRepo, DefaultBranch: botBranch, BaseSHA: botBaseSHA,
			RequiredChecks: botRequired, PullRequests: prs},
		Evaluation:    mergewindow.Evaluation{PassAt: botPassAt},
		Results:       map[int]mergebot.IssueResults{},
		Size:          size,
		QueueSettings: botQueueSettings,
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

func TestMergeBotBuildLeavesOutAnExcludedHead(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{mergebot.ModeStage, mergebot.ModeLand} {
		t.Run(mode, func(t *testing.T) {
			prs := []mergewindow.PullRequest{readyPull(1, 1), readyPull(2, 1)}
			in := botInput(prs, 1)
			in.Mode, in.Excluded = mode, map[int][]string{1: {"old-head", prs[0].Head}, 2: {"other-head"}}
			got := mergebot.Build(in)
			if !reflect.DeepEqual(botMembers(got), []int{2}) || len(got.LeftOut) != 1 ||
				got.LeftOut[0].Number != 1 || got.LeftOut[0].Reason != mergebot.LeftOutLeftStaging {
				t.Fatalf("excluded head consumed a slot: %+v", got)
			}
			in.Snapshot.PullRequests[0] = readyPull(1, 1)
			in.Snapshot.PullRequests[0].Head = "new-head"
			in.Snapshot.PullRequests[0].FactsHead = "new-head"
			in.Snapshot.PullRequests[0].ChecksHead = "new-head"
			in.Snapshot.PullRequests[0].Approvals[0].Commit = "new-head"
			in.Evaluation.Admissions[0].Head = "new-head"
			if got := mergebot.Build(in); !reflect.DeepEqual(botMembers(got), []int{1}) {
				t.Fatalf("new head stayed excluded: %+v", got)
			}
		})
	}
}

func TestMergeBotBuildSetsTheLowerLayerFromHeadRefs(t *testing.T) {
	t.Parallel()
	prs := []mergewindow.PullRequest{readyPull(1, 1), readyPull(2, 1), readyPull(3, 1)}
	prs[1].BaseRef, prs[2].BaseRef = prs[0].HeadRef, prs[1].HeadRef
	got := mergebot.Build(botInput(prs, 4))
	if len(got.Members) != 3 {
		t.Fatalf("stack members = %+v; want all three", got)
	}
	for i, want := range []int{0, 1, 2} {
		if got.Members[i].Lower != want {
			t.Errorf("member #%d Lower = %d; want %d from head refs without WaitsForLayer verdicts", got.Members[i].Number, got.Members[i].Lower, want)
		}
	}
}

func TestMergeBotBuildRecordsAChangedLowerLayer(t *testing.T) {
	t.Parallel()
	in := botInput([]mergewindow.PullRequest{readyPull(1, 1), readyPull(2, 1)}, 4)
	before := mergebot.Build(in)
	in.Snapshot.PullRequests[1].BaseRef = in.Snapshot.PullRequests[0].HeadRef
	after := mergebot.Build(in)
	if mergebot.SameGroup(before, after) {
		t.Fatal("a changed lower layer was deduplicated, losing the staging builder's new parent")
	}
}

func TestBuildRecordsTheJudgedHeadOnEachLeftOutRow(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*mergebot.Input)
	}{
		{"check", func(in *mergebot.Input) { in.Snapshot.PullRequests[0].SuccessfulChecks = []string{"ci-ok", "pr-title"} }},
		{"excluded", func(in *mergebot.Input) { in.Excluded = map[int][]string{7: {botHead(7)}} }},
		{"waiting", func(in *mergebot.Input) { in.Evaluation.Admissions[0].Kind = mergewindow.WaitsForLayer }},
		{"fact", func(in *mergebot.Input) { in.Snapshot.DefaultBranch = "" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pull := readyPull(7, 1)
			pull.SuccessfulChecks = append(pull.SuccessfulChecks, "private-names")
			in := botInput([]mergewindow.PullRequest{pull}, 1)
			tc.change(&in)
			got := mergebot.Build(in)
			if len(got.LeftOut) != 1 || got.LeftOut[0].Head != pull.Head {
				t.Fatalf("left out = %+v, want judged head %s", got.LeftOut, pull.Head)
			}
		})
	}
	t.Run("beyond size", func(t *testing.T) {
		pulls := []mergewindow.PullRequest{readyPull(1, 1), readyPull(7, 1)}
		got := mergebot.Build(botInput(pulls, 1))
		if len(got.LeftOut) != 1 || got.LeftOut[0].Reason != mergebot.LeftOutBeyondSize || got.LeftOut[0].Head != pulls[1].Head {
			t.Fatalf("beyond size = %+v", got.LeftOut)
		}
	})
	t.Run("not judged", func(t *testing.T) {
		pull := readyPull(7, 1)
		in := botInput([]mergewindow.PullRequest{pull}, 1)
		in.Snapshot.PullRequests = nil
		got := mergebot.Build(in)
		if len(got.LeftOut) != 1 || got.LeftOut[0].Reason != mergebot.LeftOutNotJudged || got.LeftOut[0].Head != "" {
			t.Fatalf("unheld pull request = %+v", got.LeftOut)
		}
	})
}
