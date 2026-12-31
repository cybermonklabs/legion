package mergebot_test

import (
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/checknames"
	"github.com/sjawhar/envoy/internal/dispatch/deliveryrank"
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

var botRequired = []string{mergebot.CIOKCheck, "pr-title", "legion-verdict", checknames.MergeBotCheck}

// botPassAt is the time of the window pass these tests judge.
var botPassAt = time.Date(2026, 12, 7, 18, 0, 0, 0, time.UTC)

// readyPull is #number at place on the board, ready at its head: approved there, mergeable, and
// each of its checks a success, a run of GitHub Actions (actionsApp), the App the rules after the
// cutover take ci-ok and pr-title from alone (cutOverRules).
func readyPull(number, place int) mergewindow.PullRequest {
	head := botHead(number)
	priority := 2
	own := deliveryrank.Base{Issue: fmt.Sprintf("INFRA-%d", number), Project: "INFRA",
		Board: fmt.Sprintf("r%03d-%03d", place, number), CreatedAt: botPassAt}
	return mergewindow.PullRequest{
		Number: number, Head: head, FactsHead: head, HeadRef: fmt.Sprintf("branch-%d", number), BaseRef: botBranch,
		ChecksHead:       head,
		Approvals:        []mergewindow.Approval{{Reviewer: "alice", Commit: head, At: botPassAt.Add(-time.Hour)}},
		PassedChecks:     []string{mergebot.CIOKCheck, "pr-title", "private-names", "legion-verdict"},
		SuccessfulChecks: []string{mergebot.CIOKCheck, "pr-title", "private-names", "legion-verdict"},
		Mergeable:        mergewindow.MergeableYes,
		CheckRuns: []mergewindow.CheckRun{{Name: mergebot.CIOKCheck, Conclusion: "success", App: actionsApp}, {Name: "pr-title", Conclusion: "success", App: actionsApp},
			{Name: "private-names", Conclusion: "success", App: actionsApp}, {Name: "legion-verdict", Conclusion: "success", App: actionsApp}},
		Rank: mergewindow.DeliveryRank{Known: true, HasIssue: true, IssueKey: own.Issue,
			Project: own.Project, Priority: &priority, BoardRank: own.Board,
			Ranked: deliveryrank.Ranked{Own: own, Effective: own}},
	}
}

func setBoardRank(p *mergewindow.PullRequest, project, board string) {
	own := p.Rank.Ranked.Own
	own.Issue, own.Project, own.Board = fmt.Sprintf("%s-%d", project, p.Number), project, board
	p.Rank.IssueKey, p.Rank.Project, p.Rank.BoardRank = own.Issue, project, board
	p.Rank.Ranked = deliveryrank.Ranked{Own: own, Effective: own}
}

// botHead is the head of #number in these tests.
func botHead(number int) string {
	return fmt.Sprintf("head%037d", number)
}

// freeAdmission is the window's admission of p at its head, which every rule of the window but
// the queue cap frees.
func freeAdmission(p mergewindow.PullRequest) mergewindow.Admission {
	rank := "no Dispatch issue"
	if p.Rank.HasIssue {
		rank = "board rank " + p.Rank.Ranked.Own.Board
	}
	return mergewindow.Admission{Number: p.Number, Head: p.Head, Kind: mergewindow.Free,
		Reason: botRepo + " has no queue cap", Rank: rank, Readiness: "approved at " + p.Head[:7]}
}

// botInput is one pass of the window as the bot reads it: prs with an admission each, every
// issue's results passing, and the configured maximum group size.
func botInput(prs []mergewindow.PullRequest, size int) mergebot.Input {
	in := mergebot.Input{
		Repo: botRepo, ID: uuid.MustParse("019404f0-0000-7000-8000-00000000007a"), Now: botPassAt, Mode: mergebot.ModePrint,
		Snapshot: mergewindow.Snapshot{Repo: botRepo, DefaultBranch: botBranch, BaseSHA: botBaseSHA,
			RequiredChecks: botRequired, PullRequests: prs},
		Evaluation: mergewindow.Evaluation{PassAt: botPassAt},
		Results:    map[int]mergebot.IssueResults{},
		Size:       size,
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
// and an empty record equal to none. Whether a row's names are known is not compared:
// TestAGroupSaysWhetherTheNamesOfEachLeftOutRowAreKnown covers it.
func leftOutEqual(got, want []mergebot.LeftOut) bool {
	return slices.EqualFunc(got, want, func(x, y mergebot.LeftOut) bool {
		x.NamesKnown = y.NamesKnown
		return reflect.DeepEqual(x, y)
	})
}

// leftOutText is each row of a record of pull requests left out, one to a line.
func leftOutText(rows []mergebot.LeftOut) string {
	var lines []string
	for _, r := range rows {
		priority := "none"
		if r.Rank.Priority != nil {
			priority = fmt.Sprint(*r.Rank.Priority)
		}
		lines = append(lines, fmt.Sprintf("  #%d %s own_readiness=%q check=%q behind=%d fact=%q rank={known=%t issue=%s P%s board=%s ranked=%+v}",
			r.Number, r.Reason, r.OwnReadiness, r.Check, r.Behind, r.Fact, r.Rank.Known, r.Rank.IssueKey, priority, r.Rank.BoardRank, r.Rank.Ranked))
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

func TestMergeBotBuildSetsTheLowerLayerFromTheStackRun(t *testing.T) {
	t.Parallel()
	got := mergebot.Build(botInput(githubStack(1, 3), 4))
	if len(got.Members) != 3 {
		t.Fatalf("stack members = %+v; want all three", got)
	}
	for i, want := range []int{0, 1, 2} {
		if got.Members[i].Lower != want {
			t.Errorf("member #%d Lower = %d; want %d from the stack's run without WaitsForLayer verdicts", got.Members[i].Number, got.Members[i].Lower, want)
		}
	}
}

func TestMergeBotBuildRecordsAChangedLowerLayer(t *testing.T) {
	t.Parallel()
	in := botInput(plainPulls(1, 2), 4)
	before := mergebot.Build(in)
	in.Snapshot.PullRequests = githubStack(1, 2)
	after := mergebot.Build(in)
	if len(after.Members) != 2 || after.Members[1].Lower != 1 || mergebot.SameGroup(before, after) {
		t.Fatalf("a changed lower layer was deduplicated, losing the staging builder's new parent: %+v", after)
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

func TestAGroupSaysWhetherTheNamesOfEachLeftOutRowAreKnown(t *testing.T) {
	t.Parallel()
	running := readyPull(3, 3)
	running.SuccessfulChecks = []string{"pr-title", "legion-verdict"}
	bottom := stackBottom(readyPull(30, 5))
	bottom.Draft = true
	in := botInput([]mergewindow.PullRequest{readyPull(1, 1), readyPull(2, 2), running, readyPull(4, 4), bottom, stackedOn(readyPull(31, 6), bottom)}, 1)
	in.Results[4] = mergebot.IssueResults{Read: true, CI: &mergebot.OwnCI{State: mergebot.OwnCINotPassed}}
	in.Evaluation.Admissions = append(in.Evaluation.Admissions, freeAdmission(readyPull(5, 7)))
	type row struct {
		reason mergebot.LeftOutReason
		known  bool
	}
	got := map[int]row{}
	for _, l := range mergebot.Build(in).LeftOut {
		got[l.Number] = row{l.Reason, l.NamesKnown}
	}
	want := map[int]row{
		2: {mergebot.LeftOutBeyondSize, true}, 3: {mergebot.LeftOutCIOKNotPassed, false}, 4: {mergebot.LeftOutCheckNotPassed, true},
		5: {mergebot.LeftOutNotJudged, true}, 30: {mergebot.LeftOutDraft, true}, 31: {mergebot.LeftOutWaitsForLayer, true},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("the group leaves out %+v, want %+v", got, want)
	}
}

func githubStack(first, n int) []mergewindow.PullRequest {
	prs := make([]mergewindow.PullRequest, n)
	for i := range prs {
		p := readyPull(first+i, 1)
		p.Stack, p.StackKnown = &mergewindow.StackPlace{Number: first, Trunk: botBranch}, true
		if i > 0 {
			p.BaseRef = prs[i-1].HeadRef
		}
		prs[i] = p
	}
	return prs
}

func plainPulls(first, n int) []mergewindow.PullRequest {
	prs := make([]mergewindow.PullRequest, n)
	for i := range prs {
		prs[i] = readyPull(first+i, 1)
		prs[i].StackKnown = true
	}
	return prs
}
