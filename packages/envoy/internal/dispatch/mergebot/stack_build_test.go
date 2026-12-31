package mergebot_test

import (
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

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

func numbers(first, last int) []int {
	var out []int
	for n := first; n <= last; n++ {
		out = append(out, n)
	}
	return out
}

func windowRead(prs []mergewindow.PullRequest, conflicting ...[2]int) mergebot.Input {
	s := mergewindow.Snapshot{Repo: botRepo, DefaultBranch: botBranch, BaseSHA: botBaseSHA, RequiredChecks: botRequired, PullRequests: prs}
	answers := mergewindow.Answers{}
	for _, q := range mergewindow.Needed(s) {
		verdict, files := conflicts.VerdictClean, []string(nil)
		for _, pair := range conflicting {
			a, b := botHead(pair[0]), botHead(pair[1])
			if q.Head == a && q.Protected == b || q.Head == b && q.Protected == a {
				verdict, files = conflicts.VerdictConflict, []string{"s.txt"}
			}
		}
		answers[mergewindow.ConflictKey{Base: s.BaseSHA, Below: q.Below, Head: q.Head, Protected: q.Protected}] = conflicts.Answer{
			Question: q, Verdict: verdict, Files: files, Method: conflicts.MethodVersion}
	}
	in := mergebot.Input{Repo: botRepo, Now: botPassAt, Mode: mergebot.ModeStage, Snapshot: s, Evaluation: mergewindow.Evaluate(s, answers),
		Results: map[int]mergebot.IssueResults{}, Size: 8}
	for _, p := range prs {
		in.Results[p.Number] = mergebot.IssueResults{Read: true}
	}
	return in
}

func windowPass(t *testing.T, prs []mergewindow.PullRequest) mergebot.Input {
	t.Helper()
	in := windowRead(prs)
	for _, p := range prs {
		if !slices.ContainsFunc(in.Evaluation.Admissions, func(a mergewindow.Admission) bool { return a.Number == p.Number && a.Kind == mergewindow.Free }) {
			t.Fatalf("the window does not free #%d: %+v", p.Number, in.Evaluation.Admissions)
		}
	}
	return in
}

func requireGroup(t *testing.T, g mergebot.Group, members []int, want []mergebot.LeftOut) {
	t.Helper()
	if !slices.Equal(botMembers(g), members) || !leftOutEqual(g.LeftOut, want) {
		t.Fatalf("the group applies %v and leaves out\n%v\nwant %v and\n%v", botMembers(g), leftOutText(g.LeftOut), members, leftOutText(want))
	}
}

func rows(prs []mergewindow.PullRequest, reason mergebot.LeftOutReason, numbers ...int) []mergebot.LeftOut {
	var out []mergebot.LeftOut
	for _, n := range numbers {
		i := slices.IndexFunc(prs, func(p mergewindow.PullRequest) bool { return p.Number == n })
		out = append(out, mergebot.LeftOut{Number: n, Head: prs[i].Head, Rank: prs[i].Rank, Reason: reason})
	}
	return out
}

type stackCase struct {
	name    string
	prs     []mergewindow.PullRequest
	members []int
	beyond  []int
}

func runStackCases(t *testing.T, cases []stackCase) {
	t.Helper()
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			g := mergebot.Build(windowPass(t, c.prs))
			requireGroup(t, g, c.members, rows(c.prs, mergebot.LeftOutBeyondSize, c.beyond...))
		})
	}
}

func TestMergeBotStackKeepsEachUnitWholeAtN(t *testing.T) {
	t.Parallel()
	runStackCases(t, []stackCase{
		{name: "a unit of 5 after 6 plain pull requests", prs: append(plainPulls(1, 6), githubStack(7, 5)...), members: numbers(1, 11)},
		{name: "a unit of 2 after 8 plain pull requests", prs: append(plainPulls(1, 8), githubStack(9, 2)...), members: numbers(1, 10)},
		{name: "a unit of 9 alone", prs: githubStack(1, 9), members: numbers(1, 9)},
		{name: "a unit of 14 as a group of its own", prs: append(githubStack(1, 14), plainPulls(15, 1)...), members: numbers(1, 14), beyond: []int{15}},
	})
}

func TestMergeBotStackTakesAPlainPullRequestOnlyWithinN(t *testing.T) {
	t.Parallel()
	runStackCases(t, []stackCase{
		{name: "plain pull requests after a unit of 2", prs: append(githubStack(1, 2), plainPulls(3, 10)...), members: numbers(1, 8), beyond: numbers(9, 12)},
		{name: "a plain pull request after a unit past N", prs: slices.Concat(plainPulls(1, 7), githubStack(8, 2), plainPulls(10, 1)), members: numbers(1, 9), beyond: []int{10}},
	})
}

func TestMergeBotStackHoldsMoreThanTwelveOnlyAsOneUnit(t *testing.T) {
	t.Parallel()
	runStackCases(t, []stackCase{
		{name: "a unit of 9 after a unit of 5", prs: append(githubStack(1, 5), githubStack(6, 9)...), members: numbers(1, 5), beyond: numbers(6, 14)},
		{name: "a unit of 14 after a plain pull request", prs: append(plainPulls(1, 1), githubStack(2, 14)...), members: []int{1}, beyond: numbers(2, 15)},
		{name: "a unit of 5 after 8 plain pull requests", prs: append(plainPulls(1, 8), githubStack(9, 5)...), members: numbers(1, 8), beyond: numbers(9, 13)},
		{name: "a unit of 5 after 7 plain pull requests", prs: append(plainPulls(1, 7), githubStack(8, 5)...), members: numbers(1, 12)},
		{name: "a unit of 9 after 2 plain pull requests", prs: append(plainPulls(1, 2), githubStack(3, 9)...), members: numbers(1, 11)},
		{name: "a unit of 9 after 4 plain pull requests", prs: append(plainPulls(1, 4), githubStack(5, 9)...), members: numbers(1, 4), beyond: numbers(5, 13)},
	})
}

func TestMergeBotStackLeavesNoRoomForALowerRankedUnit(t *testing.T) {
	t.Parallel()
	runStackCases(t, []stackCase{
		{name: "after a unit of 9 that does not go in", prs: slices.Concat(plainPulls(1, 7), githubStack(8, 9), plainPulls(17, 1), githubStack(18, 2)),
			members: numbers(1, 7), beyond: numbers(8, 19)},
	})
}

func TestMergeBotStackTakesNoLayerAboveALayerThatIsNotReady(t *testing.T) {
	t.Parallel()
	prs := append(githubStack(1, 5), plainPulls(6, 1)...)
	prs[2].SuccessfulChecks = slices.DeleteFunc(slices.Clone(prs[2].SuccessfulChecks), func(c string) bool { return c == mergebot.CIOKCheck })
	in := windowPass(t, prs)
	want := slices.Concat(rows(prs, mergebot.LeftOutCIOKNotPassed, 3), rows(prs, mergebot.LeftOutWaitsForLayer, 4, 5))
	want[1].Behind, want[2].Behind = 3, 4
	requireGroup(t, mergebot.Build(in), []int{1, 2, 6}, want)
}

func TestMergeBotStackALayerThatLeavesTakesEveryLayerAboveIt(t *testing.T) {
	t.Parallel()
	for _, path := range []struct {
		name   string
		leave  func(*mergebot.Input)
		reason mergebot.LeftOutReason
	}{
		{"its own failure, a conflict or a stale stack", func(in *mergebot.Input) { in.Excluded = map[int][]string{3: {botHead(3)}} }, mergebot.LeftOutLeftStaging},
		{"not ready", func(in *mergebot.Input) {
			in.Snapshot.PullRequests[2].SuccessfulChecks = []string{"pr-title", "legion-verdict"}
		}, mergebot.LeftOutCIOKNotPassed},
		{"held", func(in *mergebot.Input) { setKind(in, 3, mergewindow.Held) }, mergebot.LeftOutHeld},
		{"a draft", func(in *mergebot.Input) { in.Snapshot.PullRequests[2].Draft = true }, mergebot.LeftOutDraft},
	} {
		t.Run(path.name, func(t *testing.T) {
			t.Parallel()
			prs := append(githubStack(1, 5), plainPulls(6, 1)...)
			in := windowPass(t, prs)
			path.leave(&in)
			want := slices.Concat(rows(prs, path.reason, 3), rows(prs, mergebot.LeftOutWaitsForLayer, 4, 5))
			want[1].Behind, want[2].Behind = 3, 4
			requireGroup(t, mergebot.Build(in), []int{1, 2, 6}, want)
		})
	}
	t.Run("the staging that runs once more", func(t *testing.T) {
		t.Parallel()
		prs := append(githubStack(1, 5), plainPulls(6, 1)...)
		last := mergebot.Build(windowPass(t, prs))
		requireGroup(t, last, numbers(1, 6), nil)
		selected := mergebot.SelectStagingCandidates(last.Members, last, map[int][]string{3: {botHead(3)}}, nil)
		var got []int
		for _, m := range selected.Members {
			got = append(got, m.Number)
		}
		if !slices.Equal(got, []int{1, 2, 6}) {
			t.Fatalf("the staging that runs once more holds %v, want [1 2 6]: the layers below #3 stay and the layers above it leave", got)
		}
	})
	for _, real := range []struct {
		name    string
		read    func() mergebot.Input
		members []int
		waits   bool
	}{
		{"held by a higher-ranked conflicting pull request, in the window", func() mergebot.Input {
			higher := readyPull(9, 0)
			higher.StackKnown = true
			return windowRead(slices.Concat(githubStack(1, 5), plainPulls(6, 1), []mergewindow.PullRequest{higher}), [2]int{3, 9})
		}, []int{9, 1, 2, 6}, false},
		{"a draft, in the window", func() mergebot.Input {
			prs := append(githubStack(1, 5), plainPulls(6, 1)...)
			prs[2].Draft = true
			return windowRead(prs)
		}, []int{1, 2, 6}, true},
	} {
		t.Run(real.name, func(t *testing.T) {
			t.Parallel()
			in := real.read()
			var want []mergebot.LeftOut
			if real.waits {
				want = rows(in.Snapshot.PullRequests, mergebot.LeftOutWaitsForLayer, 4, 5)
				want[0].Behind, want[1].Behind = 3, 4
			}
			requireGroup(t, mergebot.Build(in), real.members, want)
		})
	}
}

// A pull request that waits out its retry deadline takes no place: under size 8, #2 waits and #9
// goes in. In a stack, the layer that waits is left out as cooling_down and every layer above it
// as waits_for_layer behind the layer below it, as above a layer that is not ready, so the
// recorded group's event names each in its waits; the layers below it go in. With no wait, all go
// in. The bot reads each wait at the head the window judged
// (TestStagingANewHeadEndsTheWaitOfItsPullRequest).
func TestMergeBotAPullRequestThatWaitsTakesNoPlace(t *testing.T) {
	t.Parallel()
	prs := plainPulls(1, 10)
	in := windowPass(t, prs)
	in.CoolingDown = map[int]bool{2: true}
	requireGroup(t, mergebot.Build(in), []int{1, 3, 4, 5, 6, 7, 8, 9},
		slices.Concat(rows(prs, mergebot.LeftOutCoolingDown, 2), rows(prs, mergebot.LeftOutBeyondSize, 10)))

	prs = append(githubStack(1, 5), plainPulls(6, 1)...)
	in = windowPass(t, prs)
	in.CoolingDown = map[int]bool{3: true}
	stacked := mergebot.Build(in)
	if got, want := recordedGroupWaits(t, stacked), []model.GroupRecordedWait{{Number: 4, Behind: 3}, {Number: 5, Behind: 4}}; !slices.Equal(got, want) {
		t.Errorf("the recorded group's event waits %+v, want %+v: #4 behind the waiting #3, and #5 behind #4", got, want)
	}
	want := slices.Concat(rows(prs, mergebot.LeftOutCoolingDown, 3), rows(prs, mergebot.LeftOutWaitsForLayer, 4, 5))
	want[1].Behind, want[2].Behind = 3, 4
	requireGroup(t, stacked, []int{1, 2, 6}, want)

	in.CoolingDown = nil
	requireGroup(t, mergebot.Build(in), numbers(1, 6), nil)
}

func recordedGroupWaits(t *testing.T, g mergebot.Group) []model.GroupRecordedWait {
	t.Helper()
	pool := storetest.Open(t).Pool
	if _, err := pool.Exec(t.Context(), `insert into projects (key, name, default_assignee, default_repo) values ('INFRA', 'Infra', 'alice', $1)`, g.Repo); err != nil {
		t.Fatal(err)
	}
	var now time.Time
	if err := pool.QueryRow(t.Context(), `select now()`).Scan(&now); err != nil {
		t.Fatal(err)
	}
	g.ID, g.PassAt, g.Judgement = uuid.Must(uuid.NewV7()), now, storetest.Judgement(t, pool, now)
	if recorded, err := mergebotstore.New(pool).RecordGroup(t.Context(), g); err != nil || !recorded {
		t.Fatalf("record the group = %t, %v", recorded, err)
	}
	var raw string
	if err := pool.QueryRow(t.Context(), `select payload::text from events where type = $1 order by id desc limit 1`, model.GroupRecordedEventType).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	var payload model.GroupRecordedPayload
	if err := json.Unmarshal([]byte(raw), &payload); err != nil {
		t.Fatal(err)
	}
	return payload.Waits
}

func setKind(in *mergebot.Input, number int, kind mergewindow.VerdictKind) {
	for i := range in.Evaluation.Admissions {
		if in.Evaluation.Admissions[i].Number == number {
			in.Evaluation.Admissions[i].Kind = kind
		}
	}
}

func TestMergeBotStackTakesNoPullRequestWhoseTrunkIsAnotherBranch(t *testing.T) {
	t.Parallel()
	t.Run("based on another pull request's branch, in no stack", func(t *testing.T) {
		t.Parallel()
		prs := plainPulls(1, 2)
		prs[1].BaseRef = prs[0].HeadRef
		in := windowPass(t, prs[:1])
		in.Snapshot.PullRequests = prs
		in.Evaluation.Admissions = append(in.Evaluation.Admissions, freeAdmission(prs[1]))
		in.Results[2] = mergebot.IssueResults{Read: true}
		requireGroup(t, mergebot.Build(in), []int{1}, nil)
	})
	t.Run("based on another pull request's branch, in no stack, in the window", func(t *testing.T) {
		t.Parallel()
		prs := plainPulls(1, 2)
		prs[1].BaseRef = prs[0].HeadRef
		requireGroup(t, mergebot.Build(windowRead(prs)), []int{1}, nil)
	})
	t.Run("a layer whose lower layer is read now in another stack", func(t *testing.T) {
		t.Parallel()
		prs := githubStack(1, 2)
		prs[0].Stack = &mergewindow.StackPlace{Number: 9, Trunk: botBranch}
		in := windowPass(t, prs)
		want := rows(prs, mergebot.LeftOutFactNotRead, 2)
		want[0].Fact = mergebot.LeftOutFactStack
		requireGroup(t, mergebot.Build(in), []int{1}, want)
	})
}
