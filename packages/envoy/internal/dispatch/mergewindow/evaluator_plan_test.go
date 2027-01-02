package mergewindow

import (
	"crypto/sha256"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/deliveryrank"
	"github.com/sjawhar/envoy/internal/logtest"
)

func ownRank(key, board string, made time.Time) DeliveryRank {
	project, _, _ := strings.Cut(key, "-")
	own := deliveryrank.Base{Issue: key, Project: project, Board: board, CreatedAt: made}
	return DeliveryRank{Known: true, HasIssue: true, IssueKey: key, Project: project, Ranked: deliveryrank.Ranked{Own: own, Effective: own}}
}

func plannedRank(project string, place int) DeliveryRank {
	return ownRank(fmt.Sprintf("%s-%d", project, place), fmt.Sprintf("%04d", place), time.Time{})
}

func TestEvaluatorPlansThePostOrder(t *testing.T) {
	t.Parallel()
	verdict := func(head, conclusion string, rank DeliveryRank) HeadVerdict {
		return HeadVerdict{Head: head, Conclusion: conclusion, Title: conclusion + " of " + head, Summary: "the lines of " + head, Rank: rank}
	}
	posted := func(v HeadVerdict, summary string) verdictRow {
		return verdictRow{id: 7, conclusion: v.Conclusion, title: v.Title, summary: summarySHA(summary), confirmed: true}
	}
	group := mergeGroupVerdict("b-group")
	verdicts := []HeadVerdict{
		verdict("a-40", "success", plannedRank("ACME", 40)),
		group,
		verdict("c-10", "success", plannedRank("ACME", 10)),
		verdict("d-held", "failure", plannedRank("ACME", 30)),
		verdict("e-unread", "action_required", DeliveryRank{Unread: "the Dispatch issue of #5"}),
		verdict("f-20-patch", "success", plannedRank("ACME", 20)),
		verdict("g-20", "success", plannedRank("OTHER", 20)),
		verdict("h-30", "success", plannedRank("ACME", 30)),
		verdict("i-unobserved", "success", plannedRank("ACME", 10)),
		verdict("j-stay", "success", plannedRank("ACME", 10)),
		verdict("k-stay-unposted", "success", plannedRank("ACME", 10)),
		verdict("l-posted", "success", plannedRank("ACME", 10)),
		verdict("m-failure-patch", "failure", plannedRank("ACME", 40)),
		verdict("n-revoked", "action_required", plannedRank("ACME", 50)),
	}
	at := func(head string) HeadVerdict {
		k := slices.IndexFunc(verdicts, func(v HeadVerdict) bool { return v.Head == head })
		if k < 0 {
			t.Fatalf("no verdict at %s", head)
		}
		return verdicts[k]
	}
	rows := map[string]verdictRow{
		"f-20-patch":      posted(at("f-20-patch"), "an older summary"),
		"j-stay":          posted(at("j-stay"), "an older summary"),
		"l-posted":        posted(at("l-posted"), at("l-posted").Summary),
		"m-failure-patch": posted(at("m-failure-patch"), "an older summary"),
		"n-revoked":       {id: 8, conclusion: "success", title: "success of n-revoked", summary: summarySHA("the lines of n-revoked"), confirmed: true},
	}
	unread := map[string]bool{"i-unobserved": true}
	stays := map[string][]int{"j-stay": {10}, "k-stay-unposted": {11}}

	creates, patches, kept, withheld, waiting := planPosts(verdicts, rows, unread, stays)
	var got []string
	for _, p := range installationOrder([]*publication{{member: &member{repo: "o/r"}, creates: creates}}) {
		got = append(got, "create "+p.create.verdict.Conclusion+" "+p.create.verdict.Head)
	}
	want := []string{
		"create action_required n-revoked",
		"create success b-group",
		"create success c-10",
		"create success g-20",
		"create success h-30",
		"create success a-40",
		"create failure d-held",
		"create action_required e-unread",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("the creates are\n  %s\nwant\n  %s", strings.Join(got, "\n  "), strings.Join(want, "\n  "))
	}
	var gotPatches []string
	for _, p := range patches {
		gotPatches = append(gotPatches, p.verdict.Conclusion+" "+p.verdict.Head)
	}
	if wantPatches := []string{"success f-20-patch", "success j-stay", "failure m-failure-patch"}; !slices.Equal(gotPatches, wantPatches) {
		t.Fatalf("the patches are %q, want %q", gotPatches, wantPatches)
	}
	if kept != 1 || withheld != 1 || waiting != 0 {
		t.Fatalf("the plan kept %d heads' runs, withheld %d and left %d waiting for facts, want one, one and none", kept, withheld, waiting)
	}
	stay := patches[slices.IndexFunc(patches, func(p change) bool { return p.verdict.Head == "j-stay" })]
	if stay.verdict.Title != "success of j-stay" ||
		stay.summary != fmt.Sprintf("%x", sha256.Sum256([]byte(stay.verdict.Summary))) ||
		!strings.Contains(stay.verdict.Summary, "#10 queued at this commit") ||
		!strings.Contains(stay.verdict.Summary, "the lines of j-stay") {
		t.Fatalf("the queue stay's patch = %+v, want the published title and a summary that identifies #10's queue place", stay)
	}
}

func TestEvaluatorPlansThePostOrderOfAnInstallation(t *testing.T) {
	t.Parallel()
	verdict := func(head, conclusion string, rank DeliveryRank) HeadVerdict {
		return HeadVerdict{Head: head, Conclusion: conclusion, Title: conclusion + " of " + head, Summary: "the lines of " + head, Rank: rank}
	}
	planOf := func(repo string, rows map[string]verdictRow, verdicts ...HeadVerdict) *publication {
		creates, _, _, _, _ := planPosts(verdicts, rows, nil, nil)
		return &publication{member: &member{repo: repo}, creates: creates}
	}
	patched := verdict("b-10-patch", "success", plannedRank("ACME", 10))
	first := planOf("o/r", map[string]verdictRow{
		patched.Head: {id: 7, conclusion: patched.Conclusion, title: patched.Title, summary: summarySHA("an older summary"), confirmed: true},
	},
		verdict("a-40", "success", plannedRank("ACME", 40)),
		patched,
		verdict("c-30", "success", plannedRank("ACME", 30)),
		mergeGroupVerdict("g-group"),
		mergeGroupVerdict("z-front-group"),
	)
	second := planOf("o/q", map[string]verdictRow{
		"q-revoked": {id: 8, conclusion: "success", title: "success of q-revoked", summary: summarySHA("the lines of q-revoked"), confirmed: true},
	},
		verdict("d-30", "success", plannedRank("ACME", 30)),
		verdict("e-20", "success", plannedRank("ACME", 20)),
		mergeGroupVerdict("g-group"),
		verdict("h-held", "failure", plannedRank("ACME", 40)),
		verdict("i-unread", "failure", DeliveryRank{Unread: "the Dispatch issue of #9"}),
		verdict("q-revoked", "failure", plannedRank("ACME", 50)),
	)
	third := planOf("o/s", map[string]verdictRow{
		"s-revoked": {id: 9, conclusion: "success", title: "success of s-revoked", summary: summarySHA("the lines of s-revoked"), confirmed: true},
	},
		verdict("s-revoked", "failure", plannedRank("ACME", 45)),
	)
	first.snapshot.Queue = []QueueEntry{{Group: "g-group", Position: 2}, {Group: "z-front-group", Position: 1}}
	second.snapshot.Queue = []QueueEntry{{Group: "g-group", Position: 2}}

	var got []string
	for _, p := range installationOrder([]*publication{first, second, third}) {
		got = append(got, "create "+p.create.verdict.Conclusion+" "+p.publication.repo+" "+p.create.verdict.Head)
	}
	want := []string{
		"create failure o/s s-revoked",
		"create failure o/q q-revoked",
		"create success o/r z-front-group",
		"create success o/q g-group",
		"create success o/r g-group",
		"create success o/q e-20",
		"create success o/q d-30",
		"create success o/r c-30",
		"create success o/r a-40",
		"create failure o/q h-held",
		"create failure o/q i-unread",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("the installation's order is\n  %s\nwant\n  %s", strings.Join(got, "\n  "), strings.Join(want, "\n  "))
	}

	type group struct {
		repo, head string
		positions  []int
	}
	for _, row := range []struct {
		name   string
		groups []group
		want   []string
	}{
		{
			name:   "queue_position_defeats_head_and_repository_order",
			groups: []group{{"o/a", "a-back", []int{2}}, {"o/z", "z-front", []int{1}}},
			want:   []string{"o/z z-front", "o/a a-back"},
		},
		{
			name:   "smallest_positive_position",
			groups: []group{{"o/r", "z-front", []int{9, 0, -1, 1}}, {"o/q", "a-back", []int{2}}},
			want:   []string{"o/r z-front", "o/q a-back"},
		},
		{
			name:   "placed_before_unplaced",
			groups: []group{{"o/a", "a-unplaced", []int{0, -1}}, {"o/z", "z-placed", []int{7}}},
			want:   []string{"o/z z-placed", "o/a a-unplaced"},
		},
		{
			name:   "equal_positions_use_repository_then_head",
			groups: []group{{"o/z", "a", []int{3}}, {"o/a", "z", []int{3}}, {"o/a", "a", []int{3}}},
			want:   []string{"o/a a", "o/a z", "o/z a"},
		},
		{
			name:   "unplaced_use_repository_then_head",
			groups: []group{{"o/z", "a", nil}, {"o/a", "z", []int{0}}, {"o/a", "a", nil}},
			want:   []string{"o/a a", "o/a z", "o/z a"},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			for _, input := range []string{"forward_input", "reversed_input"} {
				t.Run(input, func(t *testing.T) {
					var pubs []*publication
					for _, g := range row.groups {
						p := planOf(g.repo, nil, mergeGroupVerdict(g.head))
						p.snapshot.Queue = []QueueEntry{{Group: "another-group", Position: 1}}
						for _, position := range g.positions {
							p.snapshot.Queue = append(p.snapshot.Queue, QueueEntry{Group: g.head, Position: position})
						}
						if input == "reversed_input" {
							slices.Reverse(p.snapshot.Queue)
						}
						pubs = append(pubs, p)
					}
					if input == "reversed_input" {
						slices.Reverse(pubs)
					}
					var got []string
					for _, post := range installationOrder(pubs) {
						got = append(got, post.publication.repo+" "+post.create.verdict.Head)
					}
					if !slices.Equal(got, row.want) {
						t.Fatalf("the groups posted in order %q, want %q", got, row.want)
					}
				})
			}
		})
	}
}

// An installation's new runs post in four classes, whatever the delivery ranks across them: the
// holds that revoke a recorded pass; the merge groups' runs, by queue position; the first runs at
// heads with no recorded run; and last the runs that change the conclusion recorded at a head. In
// each class the successes post before the other verdicts, and among the last class's successes
// those that clear a recorded failure or action_required post first, by rank. Here o/r's and o/q's
// new successes at places 10 and 40 and o/r's new hold at place 5 post before every clearing
// success and before o/q's hold at place 1, which replaces a recorded action_required with a
// failure; o/r's clearing success has no Dispatch issue, so it ranks below the other clearing
// successes; a clearing success at a merge-group head keeps its queue position; and o/q's revoking
// hold at place 50 posts before every merge group's run and every first run.
// Negative controls: posting the clearing successes before the other successes, as before, puts
// o/q's place 30 ahead of o/r's new place 10; posting the holds that change a recorded conclusion
// by rank among the first runs' holds puts o/q's place 1 ahead of o/r's new place 5; posting a
// repository's revoking holds only before its first success puts o/q's after the merge groups.
// Each fails the test.
func TestEvaluatorPlansFirstRunsBeforeTheChangedRuns(t *testing.T) {
	t.Parallel()
	verdict := func(head, conclusion string, rank DeliveryRank) HeadVerdict {
		return HeadVerdict{Head: head, Conclusion: conclusion, Title: conclusion + " of " + head, Summary: "the lines of " + head, Rank: rank}
	}
	recorded := func(conclusion, head string) verdictRow {
		return verdictRow{id: 7, conclusion: conclusion, title: conclusion + " of " + head, summary: summarySHA("the lines of " + head), confirmed: true}
	}
	planOf := func(repo string, rows map[string]verdictRow, verdicts ...HeadVerdict) *publication {
		creates, _, _, _, _ := planPosts(verdicts, rows, nil, nil)
		return &publication{member: &member{repo: repo}, creates: creates}
	}
	first := planOf("o/r", map[string]verdictRow{
		"c-clear-no-issue": recorded("failure", "c-clear-no-issue"),
		"d-revoked":        recorded("success", "d-revoked"),
		"z-group-clear":    recorded("failure", "z-group-clear"),
	},
		mergeGroupVerdict("a-group"),
		verdict("b-10", "success", plannedRank("ACME", 10)),
		verdict("c-clear-no-issue", "success", DeliveryRank{Known: true}),
		verdict("d-revoked", "failure", plannedRank("ACME", 20)),
		verdict("e-held", "failure", plannedRank("ACME", 5)),
		mergeGroupVerdict("z-group-clear"),
	)
	first.snapshot.Queue = []QueueEntry{{Group: "z-group-clear", Position: 2}, {Group: "a-group", Position: 1}}
	second := planOf("o/q", map[string]verdictRow{
		"f-clear-30":  recorded("failure", "f-clear-30"),
		"h-revoked":   recorded("success", "h-revoked"),
		"i-refail-01": recorded("action_required", "i-refail-01"),
	},
		verdict("f-clear-30", "success", plannedRank("ACME", 30)),
		verdict("g-40", "success", plannedRank("ACME", 40)),
		verdict("h-revoked", "failure", plannedRank("ACME", 50)),
		verdict("i-refail-01", "failure", plannedRank("ACME", 1)),
	)
	third := planOf("o/s", map[string]verdictRow{"s-clear-60": recorded("failure", "s-clear-60")},
		verdict("s-clear-60", "success", plannedRank("ACME", 60)),
	)
	want := []string{
		"create failure o/r d-revoked",
		"create failure o/q h-revoked",
		"create success o/r a-group",
		"create success o/r z-group-clear",
		"create success o/r b-10",
		"create success o/q g-40",
		"create failure o/r e-held",
		"create success o/q f-clear-30",
		"create success o/s s-clear-60",
		"create success o/r c-clear-no-issue",
		"create failure o/q i-refail-01",
	}
	for _, input := range []string{"forward_input", "reversed_input"} {
		t.Run(input, func(t *testing.T) {
			pubs := []*publication{first, second, third}
			if input == "reversed_input" {
				slices.Reverse(pubs)
			}
			var got []string
			for _, p := range installationOrder(pubs) {
				got = append(got, "create "+p.create.verdict.Conclusion+" "+p.publication.repo+" "+p.create.verdict.Head)
			}
			if !slices.Equal(got, want) {
				t.Fatalf("the installation's order is\n  %s\nwant\n  %s", strings.Join(got, "\n  "), strings.Join(want, "\n  "))
			}
		})
	}
}

func TestEvaluatorPostOrderKeepsCompareRank(t *testing.T) {
	t.Parallel()
	noIssue := DeliveryRank{Known: true}
	unread := DeliveryRank{Unread: "the Dispatch issue of #1"}
	first, later := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC), time.Date(2026, 12, 1, 9, 5, 0, 0, time.UTC)
	carrying := func(r DeliveryRank, p int) DeliveryRank {
		r.Priority = &p
		return r
	}
	for _, row := range []struct {
		name  string
		a, b  DeliveryRank
		order int
	}{
		{"a board place before a lower one, whatever priority each carries", carrying(plannedRank("ACME", 10), 3), carrying(plannedRank("ACME", 20), 0), -1},
		{"two projects' issues by board rank", ownRank("OTHER-9", "B", later), ownRank("ACME-1", "C", first), -1},
		{"two projects' issues at one board rank by creation time", ownRank("OTHER-9", "M", first), ownRank("ACME-1", "M", later), -1},
		{"two projects' issues at one board rank and time by key", ownRank("ACME-9", "M", first), ownRank("OTHER-1", "M", first), -1},
		{"an issue before none", plannedRank("ACME", 90), noIssue, -1},
		{"a rank read before one not read", noIssue, unread, -1},
		{"two not read alike", unread, DeliveryRank{Unread: "the Dispatch issue of #2"}, 0},
		{"two pull requests of one issue tie", plannedRank("ACME", 20), plannedRank("ACME", 20), 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			if got, back := postOrder(row.a, row.b), postOrder(row.b, row.a); got != row.order || back != -row.order {
				t.Fatalf("postOrder = %d one way and %d the other, want %d and %d", got, back, row.order, -row.order)
			}
			if !row.a.Known || !row.b.Known {
				return
			}
			switch CompareRank(row.a, row.b) {
			case Above:
				if row.order != -1 {
					t.Fatal("postOrder puts after a rank CompareRank puts above")
				}
			case Below:
				if row.order != 1 {
					t.Fatal("postOrder puts before a rank CompareRank puts below")
				}
			}
		})
	}
}

func TestEvaluatorPlansNoPatchOfAGiveWaySummaryAlone(t *testing.T) {
	t.Parallel()
	const since = "GitHub not read since 2026-12-20T10:29:59Z"
	givesWay := func(head string) HeadVerdict {
		return HeadVerdict{Head: head, Conclusion: "action_required", Title: since, Summary: "the questions of " + head + " the window could not ask now",
			PullRequests: []PullRequestVerdict{{Number: 1, Kind: GivesWay}}}
	}
	held := HeadVerdict{Head: "held-summary", Conclusion: "failure", Title: "Held by #2", Summary: "the files #2 conflicts in now",
		PullRequests: []PullRequestVerdict{{Number: 3, Kind: Held, Holders: []Holder{{Number: 2, Layer: 3}}}}}
	verdicts := []HeadVerdict{givesWay("give-way-summary"), givesWay("give-way-title"), givesWay("give-way-unknown"), givesWay("give-way-same"), held}
	row := func(v HeadVerdict, title, summary string) verdictRow {
		return verdictRow{id: 7, conclusion: v.Conclusion, title: title, summary: summary, confirmed: true}
	}
	rows := map[string]verdictRow{
		"give-way-summary": row(verdicts[0], since, summarySHA("the questions it could not ask before")),
		"give-way-title":   row(verdicts[1], "GitHub not read since 2026-12-20T09:00:00Z", summarySHA("the questions it could not ask before")),
		"give-way-unknown": row(verdicts[2], since, ""),
		"give-way-same":    row(verdicts[3], since, summarySHA(verdicts[3].Summary)),
		"held-summary":     row(held, held.Title, summarySHA("the files #2 conflicted in before")),
	}

	creates, patches, _, _, _ := planPosts(verdicts, rows, nil, nil)
	if len(creates) != 0 {
		t.Fatalf("the plan creates %d runs, want none: every head has a confirmed run of its conclusion", len(creates))
	}
	var got []string
	for _, p := range patches {
		got = append(got, p.verdict.Head)
	}
	if want := []string{"give-way-title", "give-way-unknown", "held-summary"}; !slices.Equal(got, want) {
		t.Fatalf("the plan patches %q, want %q", got, want)
	}
}

func TestEvaluatorReplacesOnlyTheLegacyUnreadSuccessDuringRetention(t *testing.T) {
	t.Parallel()
	const oldTitle = "Could not judge, holds nothing: GitHub not read since 2026-12-20T10:29:59Z"
	for _, tc := range []struct {
		name, previousTitle, current, want, title string
		kind                                      VerdictKind
		stay, kept, waits                         bool
	}{
		{name: "queue_stay", previousTitle: oldTitle, current: "success", kind: Free, stay: true, want: "action_required", title: "Not judged: #2 waits for its place in the merge queue"},
		{name: "cap_keep", previousTitle: oldTitle, current: "success", kind: Free, kept: true, want: "action_required"},
		{name: "peer_wait", previousTitle: oldTitle, current: "action_required", kind: NotJudged, waits: true, want: "action_required"},
		{name: "same_head_confirmed_queued", previousTitle: oldTitle, current: "success", kind: Queued, stay: true, want: "success"},
		{name: "real_queue_stay", previousTitle: "In the merge queue: #1 lands", current: "action_required", kind: NotJudged, stay: true},
		{name: "real_peer_wait", previousTitle: "No ready pull request of higher delivery rank conflicts with #1", current: "action_required", kind: NotJudged, waits: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			v := HeadVerdict{Head: "head", Conclusion: tc.current, Title: "the current verdict", Kept: tc.kept,
				PullRequests: []PullRequestVerdict{{Number: 1, Kind: tc.kind}}}
			if tc.waits {
				v.waitsFor = []string{"the checks of #2"}
			}
			stays := map[string][]int{}
			if tc.stay {
				stays[v.Head] = []int{2}
			}
			rows := map[string]verdictRow{v.Head: {id: 17, conclusion: "success", title: tc.previousTitle, confirmed: true}}
			creates, patches, _, _, _ := planPosts([]HeadVerdict{v}, rows, nil, stays)
			if tc.want == "" {
				if len(creates) != 0 {
					t.Fatalf("created %+v while keeping %q", creates, tc.previousTitle)
				}
				return
			}
			got := creates
			if tc.want == "success" {
				got = patches
			}
			if len(got) != 1 || got[0].verdict.Conclusion != tc.want || tc.want == "action_required" && !got[0].revokes {
				t.Fatalf("creates=%+v patches=%+v, want %s to replace %q", creates, patches, tc.want, tc.previousTitle)
			}
			if got[0].stay {
				t.Errorf("the replacement of %q counts as a kept queue stay", tc.previousTitle)
			}
			if tc.title != "" && got[0].verdict.Title != tc.title {
				t.Errorf("title = %q, want %q", got[0].verdict.Title, tc.title)
			}
		})
	}
}

// A head that waits for facts keeps its posted run, unless that run is a confirmed give-way: the
// give-way's title names a read date that a later complete read made false. The give-way is
// action_required, as the wait is, so the plan patches its title and summary to the wait, and the
// head does not count as waiting. A give-way the journal holds unconfirmed may already be
// overwritten on GitHub, by a success whose answer was lost, so it waits as any other run.
//
// Fails where a waiting head keeps every posted run: the give-way plans no patch; and where an
// unconfirmed give-way is replaced: the plan creates a run.
func TestEvaluatorPatchesAGiveWayRunToItsHeadsWait(t *testing.T) {
	t.Parallel()
	const fact = "the merge bot's groups"
	gaveWay := gaveWayPrefix + "GitHub not read since 2026-12-07T23:36:13Z"
	for _, tc := range []struct {
		name, conclusion, title string
		unconfirmed, patched    bool
	}{
		{name: "give_way", conclusion: "action_required", title: gaveWay, patched: true},
		{name: "give_way_unconfirmed", conclusion: "action_required", title: gaveWay, unconfirmed: true},
		{name: "not_judged", conclusion: "action_required", title: notJudgedPrefix + "#1 waits for its required checks"},
		{name: "held", conclusion: "failure", title: heldPrefix + "#2"},
		{name: "free", conclusion: "success", title: "No ready pull request of higher delivery rank conflicts with #1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			v := HeadVerdict{Head: "head", Conclusion: "action_required", Title: notJudgedPrefix + "#1 waits for " + fact, Summary: "#1 waits for " + fact,
				PullRequests: []PullRequestVerdict{{Number: 1, Kind: NotJudged, Unread: []string{fact}}}, waitsFor: []string{fact}}
			rows := map[string]verdictRow{v.Head: {id: 17, conclusion: tc.conclusion, title: tc.title, summary: summarySHA("before"), confirmed: !tc.unconfirmed}}
			creates, patches, _, _, waiting := planPosts([]HeadVerdict{v}, rows, nil, nil)
			switch {
			case len(creates) != 0:
				t.Fatalf("the plan creates %+v, want no new run at a waiting head", creates)
			case !tc.patched && (len(patches) != 0 || waiting != 1):
				t.Fatalf("the plan patches %+v and counts %d waiting, want the run %q kept while the head waits", patches, waiting, tc.title)
			case tc.patched && (len(patches) != 1 || patches[0].verdict.Title != v.Title || patches[0].summary != summarySHA(v.Summary) || waiting != 0):
				t.Fatalf("the plan patches %+v and counts %d waiting, want the give-way patched to %q with the wait's summary", patches, waiting, v.Title)
			}
		})
	}
}

// A head that waits for facts beside a pull request that waits for the queue cap has a failing
// verdict, and the fact wait is there so that no pass writes a verdict before the facts it lacks are
// read. Where such a head replaces a confirmed give-way, the plan writes its verdict as
// action_required, a patch of the give-way's title and summary; the failure comes when the wait
// ends, and the control shows that it still comes then.
//
// Fails where a waiting head writes its failing verdict over the give-way: the plan creates a
// failure run before the fact is read.
func TestAWaitingHeadBesideACapWaitReplacesAGiveWayWithNoFailure(t *testing.T) {
	t.Parallel()
	const fact = "the merge bot's groups"
	gaveWay := gaveWayPrefix + "GitHub not read since 2026-12-07T23:36:13Z"
	for _, tc := range []struct {
		name  string
		waits bool
	}{
		{name: "while_the_fact_is_missing", waits: true},
		{name: "control_after_the_wait", waits: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			v := HeadVerdict{Head: "head", Conclusion: "failure", Title: notJudgedPrefix + "#1 waits for " + fact, Summary: "#1 waits for " + fact,
				PullRequests: []PullRequestVerdict{{Number: 1, Kind: NotJudged, Unread: []string{fact}}, {Number: 2, Kind: WaitsForCap}}}
			if tc.waits {
				v.waitsFor = []string{fact}
			}
			rows := map[string]verdictRow{v.Head: {id: 17, conclusion: unreadConclusion, title: gaveWay, summary: summarySHA("before"), confirmed: true}}
			creates, patches, _, _, waiting := planPosts([]HeadVerdict{v}, rows, nil, nil)
			if !tc.waits {
				if len(creates) != 1 || len(patches) != 0 || creates[0].verdict.Conclusion != "failure" {
					t.Fatalf("after the wait the plan creates %+v and patches %+v, want one failure run", creates, patches)
				}
				return
			}
			if len(creates) != 0 || len(patches) != 1 || waiting != 0 {
				t.Fatalf("while %q is missing the plan creates %+v, patches %+v and counts %d waiting, want one patch of the give-way", fact, creates, patches, waiting)
			}
			got := patches[0].verdict
			if got.Conclusion != unreadConclusion || got.Title != v.Title {
				t.Fatalf("while %q is missing the plan patches the give-way to %s %q, want %s %q", fact, got.Conclusion, got.Title, unreadConclusion, v.Title)
			}
			patched := map[string]verdictRow{v.Head: {id: 17, conclusion: got.Conclusion, title: got.Title, summary: patches[0].summary, confirmed: true}}
			v.waitsFor = nil
			creates, patches, _, _, _ = planPosts([]HeadVerdict{v}, patched, nil, nil)
			if len(creates) != 1 || len(patches) != 0 || creates[0].verdict.Conclusion != "failure" {
				t.Fatalf("once %q is read the plan creates %+v and patches %+v over the patched run, want one failure run", fact, creates, patches)
			}
		})
	}
}

// A queue stay keeps the run published at its head, except a confirmed give-way, whose read date
// a later complete read made false: as with a legacy unread success, the plan says instead that
// the head waits for its place in the merge queue. Both are action_required, so it patches.
//
// Fails where a queue stay keeps a give-way: the plan patches only the stay's summary and keeps the
// give-way's title.
func TestEvaluatorReplacesAGiveWayAtAQueueStay(t *testing.T) {
	t.Parallel()
	gaveWay := gaveWayPrefix + "GitHub not read since 2026-12-07T23:36:13Z"
	for _, tc := range []struct {
		name, title, want string
		stay              bool
	}{
		{name: "give_way", title: gaveWay, want: notJudgedPrefix + "#2 waits for its place in the merge queue"},
		{name: "not_judged", title: notJudgedPrefix + "#1 waits for its required checks", want: notJudgedPrefix + "#1 waits for its required checks", stay: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			v := HeadVerdict{Head: "head", Conclusion: "success", Title: "No ready pull request of higher delivery rank conflicts with #1",
				PullRequests: []PullRequestVerdict{{Number: 1, Kind: Free}}}
			rows := map[string]verdictRow{v.Head: {id: 17, conclusion: "action_required", title: tc.title, summary: summarySHA("before"), confirmed: true}}
			creates, patches, _, _, _ := planPosts([]HeadVerdict{v}, rows, nil, map[string][]int{v.Head: {2}})
			if len(creates) != 0 || len(patches) != 1 {
				t.Fatalf("creates=%+v patches=%+v, want one patch of the run at the head", creates, patches)
			}
			if got := patches[0]; got.stay != tc.stay || got.verdict.Conclusion != "action_required" || got.verdict.Title != tc.want {
				t.Fatalf("the plan patches %+v, want action_required titled %q (a queue stay: %t)", got, tc.want, tc.stay)
			}
		})
	}
}

// TestEvaluatorGivesAnUnreadQueueWaitTheFullWriteAllowance checks that a failure which told its
// pull request to wait for the queue or for a lower layer is replaced within the full write
// allowance once the window cannot judge it, and any other failure within half of it.
func TestEvaluatorGivesAnUnreadQueueWaitTheFullWriteAllowance(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		title string
		half  bool
	}{
		{title: "Not judged: the code owners of #1", half: true},
		{title: "Held by #2", half: true},
		{title: queueCapPrefix + "#1 waits for a place in a queue capped at 3"},
		{title: layerWaitPrefix + "2, a layer below it, to enter first"},
	} {
		v := HeadVerdict{Head: "head", Conclusion: "action_required", Title: "Not judged: #1 waits for its checks",
			PullRequests: []PullRequestVerdict{{Number: 1, Kind: NotJudged}}}
		rows := map[string]verdictRow{v.Head: {id: 17, conclusion: "failure", title: tc.title, confirmed: true}}
		creates, patches, _, _, _ := planPosts([]HeadVerdict{v}, rows, nil, nil)
		if len(creates) != 1 || len(patches) != 0 {
			t.Fatalf("%q: creates=%+v patches=%+v, want one new run", tc.title, creates, patches)
		}
		if got := creates[0].halfBound(false); got != tc.half {
			t.Errorf("%q: held to half of the write allowance = %t, want %t", tc.title, got, tc.half)
		}
	}
}

func TestEvaluatorLogsThePlannedLegacyReplacement(t *testing.T) {
	t.Parallel()
	verdicts := []HeadVerdict{{
		Head: "head", Conclusion: "success", Title: "the current verdict", Kept: true,
		PullRequests: []PullRequestVerdict{{Number: 1, Kind: Free}},
	}}
	rows := map[string]verdictRow{"head": {
		id: 17, conclusion: "success", title: "Could not judge, holds nothing: GitHub not read since yesterday", confirmed: true,
	}}
	creates, patches, _, _, _ := planPosts(verdicts, rows, nil, nil)
	logged := &logtest.Buffer{}
	p := publication{
		member:  &member{ctx: t.Context(), log: slog.New(slog.NewJSONHandler(logged, nil))},
		creates: creates, patches: patches,
	}
	p.logPlan(verdicts, rows)
	records := logtest.JSONLines(t, logged.String())
	if len(records) != 1 || records[0]["plan"] != "planned_create" || records[0]["recorded_conclusion"] != "success" ||
		records[0]["planned_conclusion"] != "action_required" || !strings.Contains(fmt.Sprint(records[0]["planned_title"]), "merge queue") {
		t.Fatalf("log records = %v, want a planned action_required that explains the unread queue and replaces the recorded success", records)
	}
}

func TestEvaluatorAddsTheHistoryNoticeOnlyWithAnotherChange(t *testing.T) {
	t.Parallel()
	const oldLine = "The check cleared the pull request."
	v := HeadVerdict{Head: "head", Title: "Cleared", Conclusion: "success",
		Summary: summary([]PullRequestVerdict{{Line: oldLine}})}
	rows := map[string]verdictRow{v.Head: {id: 17, title: "Cleared", conclusion: "success",
		summary: fmt.Sprintf("%x", sha256.Sum256([]byte(oldLine))), confirmed: true}}
	creates, patches, _, _, _ := planPosts([]HeadVerdict{v}, rows, nil, nil)
	if len(creates) != 0 || len(patches) != 0 {
		t.Fatalf("adding the history notice alone planned creates=%+v patches=%+v", creates, patches)
	}
	v.Summary = summary([]PullRequestVerdict{{Line: "The proven queue place changed."}})
	creates, patches, _, _, _ = planPosts([]HeadVerdict{v}, rows, nil, nil)
	if len(creates) != 0 || len(patches) != 1 || !strings.Contains(patches[0].verdict.Summary, "filter=all") {
		t.Fatalf("the changed summary planned creates=%+v patches=%+v, want one patch with the history notice", creates, patches)
	}
}

func TestQueueStaySummaryKeepsTheHistoryNoticeAtTheBound(t *testing.T) {
	t.Parallel()
	v := HeadVerdict{PullRequests: []PullRequestVerdict{{Line: strings.Repeat("界", 40_000)}}}
	v.Summary = summary(v.PullRequests)
	got := queueStaySummary(v, []int{1, 2})
	if len(got) > 60_000 || strings.Count(got, "filter=all") != 1 ||
		!strings.Contains(got, "check_name=merge-window") || !strings.Contains(got, "#1 and #2") {
		t.Fatalf("the queue stay's %d-byte summary must keep the queue explanation and one history notice", len(got))
	}
}
