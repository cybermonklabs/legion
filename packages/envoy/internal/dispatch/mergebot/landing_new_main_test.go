package mergebot_test

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
)

type landingGit struct {
	mergebot.StagingBuilder
	g *landingGitHub
}

func (b landingGit) Stage(ctx context.Context, req conflicts.StageRequest) (conflicts.StageAnswer, error) {
	if !req.Push {
		numbers := make([]string, len(req.Members))
		for i, m := range req.Members {
			numbers[i] = fmt.Sprintf("#%d", m.Number)
		}
		b.g.mu.Lock()
		b.g.record("git check %s on %s", strings.Join(numbers, ","), req.Base)
		b.g.mu.Unlock()
	}
	return b.StagingBuilder.Stage(ctx, req)
}

func withLandingGit(r *stagingRig, g *landingGitHub) {
	r.b.Builder = landingGit{StagingBuilder: r.builder, g: g}
}

func callIndex(calls []string, call string, from int) int {
	if i := slices.Index(calls[from:], call); i >= 0 {
		return from + i
	}
	return -1
}

func requireLanded(t *testing.T, r *stagingRig, g *landingGitHub, want ...string) {
	t.Helper()
	if got := g.merges(); !slices.Equal(got, want) || !landed(t, r) || landingFailure(t, r) != "" {
		t.Fatalf("merges = %v, want %v; staging = %+v failure = %q calls = %v logs = %s",
			got, want, r.first(t), landingFailure(t, r), g.calls, r.logs.String())
	}
}

func requireDeparture(t *testing.T, r *stagingRig, number int, reason, test string) {
	t.Helper()
	d, ok := departures(t, r, r.first(t).ID)[number]
	if !ok || d.reason != reason || d.test != test {
		t.Fatalf("#%d departure = %+v (%t); want %s naming %q", number, d, ok, reason, test)
	}
}

func sentPushes(r *stagingRig) int {
	r.builder.mu.Lock()
	defer r.builder.mu.Unlock()
	return len(r.builder.sent)
}

func requireOneStaging(t *testing.T, r *stagingRig, pushes int) {
	t.Helper()
	if stagings, sent := r.all(t), sentPushes(r); len(stagings) != 1 || sent != pushes {
		t.Fatalf("stagings = %d, pushes %d -> %d; want no new test because main moved", len(stagings), pushes, sent)
	}
}

func landUntilLanded(t *testing.T, r *stagingRig, g *landingGitHub, steps int) {
	t.Helper()
	for range steps {
		if landed(t, r) {
			return
		}
		r.landSteps(t, g, 1)
	}
}

// outsidePush moves main to a commit of no landing. The caller holds g.mu.
func outsidePush(g *landingGitHub) string {
	g.commitN++
	sha := fmt.Sprintf("outside-%d", g.commitN)
	g.commits[sha] = mergebot.Commit{Tree: "outside", Parents: []string{g.main}}
	g.main = sha
	return sha
}

// movesMain has GitHub's stand-in move main after the test, and again after the first merge. It
// answers where main moved to after that merge, once it did.
func movesMain(g *landingGitHub) *string {
	g.pushMain()
	moved := new(string)
	g.onMerge = func() {
		if *moved == "" {
			*moved = outsidePush(g)
		}
	}
	return moved
}

// landAfter moves the bot's clock on by d and takes one step, once the merge window judged the main
// that the step finds.
func (w *waitingLanding) landAfter(t *testing.T, d time.Duration) {
	t.Helper()
	w.now = w.now.Add(d)
	w.landSteps(t, w.g, 1)
}

// squashOnAMovedMain is GitHub moving main just before it makes the squash of #number: the squash is
// on another commit than the main that the bot read before its merge call.
type squashOnAMovedMain struct {
	*landingGitHub
	number int
	moved  string
}

func (s *squashOnAMovedMain) SquashMerge(ctx context.Context, repo string, number int, head, message string, workflows bool) (string, error) {
	if number == s.number && s.moved == "" {
		s.mu.Lock()
		s.moved = outsidePush(s.landingGitHub)
		s.mu.Unlock()
	}
	return s.landingGitHub.SquashMerge(ctx, repo, number, head, message, workflows)
}

// untestedTreeAlarm is the message of the bot's ERROR line for a tree difference. The alarm that pages
// for it matches this message at severity ERROR (infra/aws/rendering/metricfilters.go).
const untestedTreeAlarm = "dispatch: merge bot: a merge gave an untested tree"

// treeErrors answers the lines of logs that the tree difference alarm matches, and that hold each of
// parts.
func treeErrors(logs string, parts ...string) []string {
	return logLines(logs, append([]string{"level=ERROR", `msg="` + untestedTreeAlarm + `"`}, parts...)...)
}

// changedLanding is a landing of four members on a main that moves after the test and after the first
// merge. GitHub's squash of #2 gives partial-2, where git's merge of #2's tested head on the same parent
// gives tested-change-2. Each other merge gives its tested change.
func changedLanding(t *testing.T) (*stagingRig, *landingGitHub) {
	t.Helper()
	r, g := newLandingRig(t)
	movesMain(g)
	r.builder.changeOn = func(base string) string {
		if tree := g.treeOn(base); tree != "partial-2" {
			return tree
		}
		return "tested-change-2"
	}
	return r, g
}

// landAndCompare lands r with the merge calls want, and takes the steps that compare the last merge
// and tell the owners.
func landAndCompare(t *testing.T, r *stagingRig, g *landingGitHub, want ...string) {
	t.Helper()
	landUntilLanded(t, r, g, 8)
	requireLanded(t, r, g, want...)
	r.step(t)
	r.step(t)
}

// confirmedLayers answers the layers of each merge that the journal of r's staging confirmed, by number.
func confirmedLayers(t *testing.T, r *stagingRig) map[int]mergebot.MergeLayer {
	t.Helper()
	rows, err := r.s.Merges(t.Context(), stagingRepo, r.first(t).ID)
	if err != nil {
		t.Fatal(err)
	}
	layers := map[int]mergebot.MergeLayer{}
	for _, a := range rows {
		if !a.ConfirmedAt.IsZero() {
			for _, layer := range a.Layers {
				layers[layer.Number] = layer
			}
		}
	}
	return layers
}

// TestMergeBotLandsOnTheNewMain holds the cases of check c-tree (dispatch://INFRA-7964/spec#b-r-land).
// A GitHub stand-in moves main after the test and between merges. A change of main stops nothing
// (spec R6): the bot waits until the merge window judged the main it finds, has git merge each unit's
// tested head into that main just before the unit's merge, and lands on it with no new test.
func TestMergeBotLandsOnTheNewMain(t *testing.T) {
	t.Parallel()
	all := []string{"merge #1 head-1", "merge #2 head-2", "merge #3 head-3", "merge #4 head-4"}
	t.Run("main_moved_before_first_merge", func(t *testing.T) {
		t.Parallel()
		r, g := newLandingRig(t)
		withLandingGit(r, g)
		pushes := sentPushes(r)
		g.pushMain()
		moved := g.main
		r.step(t)
		if got := g.merges(); len(got) != 0 || landingFailure(t, r) != "" {
			t.Fatalf("before the window judged the moved main: merges = %v, failure = %q; want a wait", got, landingFailure(t, r))
		}
		for _, m := range r.group.Members {
			if g.check(m.Head) == "success" {
				t.Fatalf("head %s holds merge-bot success before the window judged the moved main", m.Head)
			}
		}
		landUntilLanded(t, r, g, 6)
		requireLanded(t, r, g, all...)
		if first := g.commits["squash-2-of-1"]; len(first.Parents) != 1 || first.Parents[0] != moved {
			t.Fatalf("#1's squash = %+v; want it on the moved main %s", first, moved)
		}
		if i := callIndex(g.calls, "git check #1 on "+moved, 0); i < 0 || i > callIndex(g.calls, "merge #1 head-1", 0) {
			t.Fatalf("calls = %v; want git to check #1 on the moved main before its merge", g.calls)
		}
		requireOneStaging(t, r, pushes)
	})
	t.Run("main_moved_between_merges", func(t *testing.T) {
		t.Parallel()
		r, g := newLandingRig(t)
		withLandingGit(r, g)
		pushes := sentPushes(r)
		var moved string
		g.onMerge = func() {
			if moved == "" {
				moved = outsidePush(g)
			}
		}
		landUntilLanded(t, r, g, 6)
		requireLanded(t, r, g, all...)
		at := callIndex(g.calls, "merge #1 head-1", 0)
		if check := callIndex(g.calls, "git check #2 on "+moved, at); check < 0 || check > callIndex(g.calls, "merge #2 head-2", at) {
			t.Fatalf("calls = %v; want git to check #2 on the moved main %s before its merge", g.calls, moved)
		}
		if second := g.commits["squash-3-of-2"]; len(second.Parents) != 1 || second.Parents[0] != moved {
			t.Fatalf("#2's squash = %+v; want it on the moved main %s", second, moved)
		}
		requireOneStaging(t, r, pushes)
	})
	t.Run("member_conflict_leaves_with_layers_above", func(t *testing.T) {
		t.Parallel()
		r, g := newLandingRig(t, 2, 3)
		withLandingGit(r, g)
		pushes := sentPushes(r)
		g.pushMain()
		var moved string
		g.onMerge = func() {
			if moved == "" {
				moved = outsidePush(g)
				r.builder.mu.Lock()
				r.builder.landConflict = &conflicts.StageConflict{Number: 2, Files: []string{"pkg/x.go"}, FileCount: 1}
				r.builder.mu.Unlock()
			}
		}
		landUntilLanded(t, r, g, 6)
		requireLanded(t, r, g, "merge #1 head-1", "merge #4 head-4")
		requireDeparture(t, r, 2, mergebot.LeftConflict, "pkg/x.go")
		requireDeparture(t, r, 3, mergebot.LeftLayerBelow, "#2")
		if d := departures(t, r, r.first(t).ID); len(d) != 2 {
			t.Fatalf("departures = %+v; want #2 and the layer above it alone", d)
		}
		if callIndex(g.calls, "git check #2,#3 on "+moved, 0) < 0 {
			t.Fatalf("calls = %v; want git to check the stack of #2 on the moved main %s", g.calls, moved)
		}
		if lines := logLines(r.logs.String(), "dispatch: merge bot", "#2 conflicts with main"); len(lines) == 0 {
			t.Fatalf("no merge bot line says that #2 conflicts with main:\n%s", r.logs.String())
		}
		requireOneStaging(t, r, pushes)
	})
	// GitHub refuses the stack of #2 and #3 for its own reason, once and again a minute later. Git
	// checks the stack on the moved main before each call. #2 leaves in GitHub's words, with #3 above it.
	t.Run("refused_member_leaves_with_layers_above", func(t *testing.T) {
		t.Parallel()
		const call = "merge-async #3 head-3"
		w := newWaitingLanding(t, 4, 2, 3)
		withLandingGit(w.stagingRig, w.g)
		pushes := sentPushes(w.stagingRig)
		moved := movesMain(w.g)
		w.b.Writes = refusedStackAnswer{w.g}
		w.landSteps(t, w.g, 2)
		w.requireMerges(t, "at the first refusal", "merge #1 head-1", call)
		w.requireOpen(t, "after one refusal")
		w.landAfter(t, mergebot.MergeCallWait)
		w.requireMerges(t, "a minute after the refusal", "merge #1 head-1", call, call)
		landUntilLanded(t, w.stagingRig, w.g, 3)
		requireLanded(t, w.stagingRig, w.g, "merge #1 head-1", call, call, "merge #4 head-4")
		requireDeparture(t, w.stagingRig, 2, mergebot.LeftNotReady, "GitHub refused the merge of #3: stack is no longer mergeable")
		requireDeparture(t, w.stagingRig, 3, mergebot.LeftLayerBelow, "#2")
		if d := departures(t, w.stagingRig, w.staging); len(d) != 2 {
			t.Fatalf("departures = %+v; want #2 and the layer above it alone", d)
		}
		check, first := "git check #2,#3 on "+*moved, callIndex(w.g.calls, call, 0)
		second := callIndex(w.g.calls, call, first+1)
		if c := callIndex(w.g.calls, check, 0); c < 0 || c > first {
			t.Fatalf("calls = %v; want git to check the stack on the moved main %s before the first call", w.g.calls, *moved)
		}
		if c := callIndex(w.g.calls, check, first+1); c < 0 || c > second {
			t.Fatalf("calls = %v; want git to check the stack on the moved main %s again before the second call", w.g.calls, *moved)
		}
		requireOneStaging(t, w.stagingRig, pushes)
	})
	// GitHub faults at #2's merge call twice. After each fault the bot reads whether #2 merged, and it
	// calls again after 1 minute, then after 2.
	t.Run("github_fault_read_then_retried", func(t *testing.T) {
		t.Parallel()
		w := newWaitingLanding(t, 4)
		moved := movesMain(w.g)
		w.g.onPullRead = func(number int) { w.g.record("read #%d", number) }
		w.g.fail[2] = true
		w.landSteps(t, w.g, 2)
		calls := []string{all[0], all[1]}
		w.requireMerges(t, "at the first fault", calls...)
		for i, wait := range []time.Duration{mergebot.MergeCallWait, 2 * mergebot.MergeCallWait} {
			faulted := -1
			for at, c := range w.g.calls {
				if c == all[1] {
					faulted = at
				}
			}
			if callIndex(w.g.calls, "read #2", faulted) < 0 {
				t.Fatalf("calls = %v; want the bot to read whether #2 merged after fault %d", w.g.calls, i+1)
			}
			rows, err := w.s.Merges(t.Context(), stagingRepo, w.staging)
			if err != nil || len(rows) == 0 || rows[len(rows)-1].Layers[0].Number != 2 {
				t.Fatalf("setup: journal = %+v (%v); want #2's call last", rows, err)
			}
			sent := rows[len(rows)-1].IntendedAt
			w.g.fail[2] = i == 0
			w.now = sent.Add(wait - time.Second)
			w.landSteps(t, w.g, 1)
			w.requireMerges(t, fmt.Sprintf("less than %s after fault %d", wait, i+1), calls...)
			w.now = sent.Add(wait)
			w.landSteps(t, w.g, 1)
			calls = append(calls, all[1])
			w.requireMerges(t, fmt.Sprintf("%s after fault %d", wait, i+1), calls...)
		}
		landUntilLanded(t, w.stagingRig, w.g, 4)
		requireLanded(t, w.stagingRig, w.g, append(calls, all[2], all[3])...)
		if squash := w.g.commits[w.g.pulls[2].mergeCommit]; len(squash.Parents) != 1 || squash.Parents[0] != *moved {
			t.Fatalf("#2's squash = %+v; want it on the moved main %s", squash, *moved)
		}
	})
	// GitHub merges #2 and loses the answer, then does not answer the read of #2 for two limits. The bot
	// starts no merge of #3 until a read shows #2 merged.
	t.Run("unknown_answer_settled_before_next_merge", func(t *testing.T) {
		t.Parallel()
		w := newWaitingLanding(t, 4)
		movesMain(w.g)
		w.g.onPullRead = func(number int) { w.g.record("read #%d", number) }
		w.g.lose[2] = true
		unread := &unreadAfterRefusal{landingGitHub: w.g, kept: map[int]*landingPull{}}
		w.b.Writes = unread
		w.landSteps(t, w.g, 2)
		w.requireMerges(t, "at the call whose answer is lost", all[:2]...)
		for range 2 {
			w.landAfter(t, mergebot.LandingWaitLimit)
		}
		w.requireMerges(t, "while GitHub does not say whether #2 merged", all[:2]...)
		w.requireOpen(t, "while GitHub does not say whether #2 merged")
		unread.answer()
		from := len(w.g.calls)
		landUntilLanded(t, w.stagingRig, w.g, 4)
		requireLanded(t, w.stagingRig, w.g, all...)
		if read, next := callIndex(w.g.calls, "read #2", from), callIndex(w.g.calls, all[2], 0); read < 0 || read > next {
			t.Fatalf("calls = %v; want the read that shows #2 merged before #3's merge", w.g.calls)
		}
	})
	// GitHub moves main just before it makes #2's squash, and loses the answer. The bot finds #2 merged
	// at its tested head, on the moved main, and counts that merge as its own.
	t.Run("found_merged_at_tested_head", func(t *testing.T) {
		t.Parallel()
		r, g := newLandingRig(t)
		withLandingGit(r, g)
		g.pushMain()
		squash := &squashOnAMovedMain{landingGitHub: g, number: 2}
		r.b.Writes = squash
		g.lose[2] = true
		landUntilLanded(t, r, g, 8)
		requireLanded(t, r, g, all...)
		actions, err := r.s.Merges(t.Context(), stagingRepo, r.first(t).ID)
		if err != nil || len(actions) != 4 || actions[1].ConfirmedAt.IsZero() {
			t.Fatalf("journal = %+v, %v; want #2's merge confirmed as the bot's", actions, err)
		}
		layer, before := actions[1].Layers[0], actions[1].Main
		if layer.Number != 2 || layer.Commit != g.pulls[2].mergeCommit || squash.moved == "" || layer.Parent != squash.moved ||
			before != g.pulls[1].mergeCommit || layer.Parent == before {
			t.Fatalf("#2's merge = %+v on main_before %s; want its squash %s at the tested head on %s, where main moved after the bot read %s",
				layer, before, g.pulls[2].mergeCommit, squash.moved, g.pulls[1].mergeCommit)
		}
	})
	// GitHub merges #2 at a head that the group did not test, after a push to main. That merge is not
	// the bot's.
	t.Run("found_merged_at_other_head", func(t *testing.T) {
		t.Parallel()
		r, g := newLandingRig(t)
		g.pushMain()
		g.onMerge = func() {
			g.onMerge = nil
			outsidePush(g)
			g.pulls[2].head = "pushed-before-the-merge"
			g.apply(2)
		}
		for range 4 {
			if landed(t, r) || landingFailure(t, r) != "" {
				break
			}
			r.landSteps(t, g, 1)
		}
		if slices.Contains(g.merges(), all[1]) {
			t.Fatalf("merges = %v; want no call for #2, which GitHub merged at another head", g.merges())
		}
		requireDeparture(t, r, 2, mergebot.LeftNotReady, "#2 merged outside the landing, or at another head than head-2")
		actions, err := r.s.Merges(t.Context(), stagingRepo, r.first(t).ID)
		if err != nil || slices.ContainsFunc(actions, func(a mergebot.MergeAction) bool { return a.Layers[0].Number == 2 && !a.ConfirmedAt.IsZero() }) {
			t.Fatalf("journal = %+v, %v; want no merge of #2 counted as the bot's", actions, err)
		}
	})
	// GitHub's last squash gives another tree than git's merge of #4's tested head on the same parent.
	// The bot records both trees in the journal, logs the difference, and the landing ends as landed.
	t.Run("tree_difference_recorded", func(t *testing.T) {
		t.Parallel()
		r, g := newLandingRig(t)
		movesMain(g)
		g.wrongTree = true
		r.builder.changeOn = func(base string) string {
			if tree := g.treeOn(base); tree != "another-tree" {
				return tree
			}
			return "tree"
		}
		landAndCompare(t, r, g, all...)
		if last := confirmedLayers(t, r)[4]; last.Tree != "another-tree" || last.TestedTree != "tree" {
			t.Fatalf("#4's merge = %+v; want tree another-tree and tested tree tree recorded", last)
		}
		if got := treeErrors(r.logs.String(), "member=4", "tree=another-tree", "tested=tree"); len(got) != 1 || len(treeErrors(r.logs.String())) != 1 {
			t.Fatalf("want one error of #4's difference and no other:\n%s", r.logs.String())
		}
		requireActualMainIntent(t, r, g, g.main)
	})
	t.Run("tree_difference_logged_paged_and_owner_told", func(t *testing.T) {
		t.Parallel()
		r, g := changedLanding(t)
		landAndCompare(t, r, g, all...)
		if got := treeErrors(r.logs.String()); len(got) != 1 || !strings.Contains(got[0], "member=2") {
			t.Fatalf("want one line that the paging alarm matches, of #2:\n%s", r.logs.String())
		}
		if len(r.told) != 1 || r.told[0].Number != 2 || r.told[0].Head != "head-2" || r.told[0].Commit != g.pulls[2].mergeCommit ||
			r.told[0].Tree != "partial-2" || r.told[0].TestedTree != "tested-change-2" {
			t.Fatalf("told = %+v; want one notice to #2's owner, with its commit and both trees", r.told)
		}
	})
	// Where main moved outside the bot, the staging commits never reach main, so the bot compares each
	// merge's change with git's merge of the member's tested head on the same parent. Each merge made
	// its tested change here, though no squash gives the tree of its staging commit: nothing differs.
	t.Run("change_compared_after_main_moved", func(t *testing.T) {
		t.Parallel()
		w := newTreeLanding(t, "tested-1", "tested-2", "tested-3", "tested-4")
		movesMain(w.g)
		landAndCompare(t, w.stagingRig, w.g, all...)
		if got := logLines(w.logs.String(), untestedTreeAlarm); len(got) != 0 || len(w.told) != 0 {
			t.Fatalf("told = %+v; want no difference where each merge made its tested change:\n%s", w.told, w.logs.String())
		}
		layers := confirmedLayers(t, w.stagingRig)
		for number := 1; number <= 4; number++ {
			layer := layers[number]
			if squash := w.g.commits[w.g.pulls[number].mergeCommit]; layer.Parent != squash.Parents[0] || layer.TestedTree != squash.Tree {
				t.Fatalf("#%d's merge = %+v; want it compared with git's merge of its tested head on %s, tree %s", number, layer, squash.Parents[0], squash.Tree)
			}
		}
	})
	// After #2 leaves, #3 merges on #1's squash, with no move of main before it, and is compared by its
	// change. Main moves after #3's merge, and #4 is compared by its change too.
	t.Run("change_compared_after_departure", func(t *testing.T) {
		t.Parallel()
		w := newTreeLanding(t, "partial-1", "tested-2", "tested-3", "tested-4")
		w.g.refuse[2] = notMergeable
		var moved string
		w.g.onMerge = func() {
			if moved == "" && w.g.applied[len(w.g.applied)-1] == 3 {
				moved = outsidePush(w.g)
			}
		}
		w.landSteps(t, w.g, 2)
		w.landAfter(t, mergebot.MergeCallWait)
		calls := []string{all[0], all[1], all[1], all[2], all[3]}
		landAndCompare(t, w.stagingRig, w.g, calls...)
		if left := departures(t, w.stagingRig, w.staging); len(left) != 1 || left[2].reason != mergebot.LeftNotReady {
			t.Fatalf("left %+v; want #2 alone", left)
		}
		if got := logLines(w.logs.String(), untestedTreeAlarm); len(got) != 0 || len(w.told) != 0 {
			t.Fatalf("told = %+v; want no difference where each merge made its tested change:\n%s", w.told, w.logs.String())
		}
		layers := confirmedLayers(t, w.stagingRig)
		if first := layers[1]; first.TestedTree != "partial-1" {
			t.Fatalf("#1's merge = %+v; want it compared with its staging commit", first)
		}
		if third := layers[3]; third.Parent != w.g.pulls[1].mergeCommit || third.TestedTree != "partial-2" {
			t.Fatalf("#3's merge = %+v; want it on #1's squash %s, compared with its change partial-2 and not its staging commit's tested-3", third, w.g.pulls[1].mergeCommit)
		}
		if fourth := layers[4]; moved == "" || fourth.Parent != moved || fourth.TestedTree != fourth.Tree {
			t.Fatalf("#4's merge = %+v; want it on the moved main %q, compared with its change", fourth, moved)
		}
	})
	t.Run("difference_line_names_member_and_trees", func(t *testing.T) {
		t.Parallel()
		r, g := changedLanding(t)
		landAndCompare(t, r, g, all...)
		named := treeErrors(r.logs.String(), "staging="+r.first(t).ID.String(), "member=2", "commit="+g.pulls[2].mergeCommit, "tree=partial-2", "tested=tested-change-2")
		if len(named) != 1 || len(treeErrors(r.logs.String())) != 1 {
			t.Fatalf("want one error line that names the staging, #2, its commit and both trees:\n%s", r.logs.String())
		}
	})
	// The bot finds #2's difference while #4 is still to merge. The landing goes on from its staging.
	t.Run("difference_stops_nothing", func(t *testing.T) {
		t.Parallel()
		r, g := changedLanding(t)
		pushes := sentPushes(r)
		for range 8 {
			if len(treeErrors(r.logs.String(), "member=2")) != 0 || landed(t, r) {
				break
			}
			r.landSteps(t, g, 1)
		}
		if len(treeErrors(r.logs.String(), "member=2")) != 1 || landed(t, r) || landingFailure(t, r) != "" || slices.Contains(g.merges(), all[3]) {
			t.Fatalf("merges = %v, failure = %q; want #2's difference found while #4 is still to merge:\n%s", g.merges(), landingFailure(t, r), r.logs.String())
		}
		landUntilLanded(t, r, g, 6)
		requireLanded(t, r, g, all...)
		if d := departures(t, r, r.first(t).ID); len(d) != 0 {
			t.Fatalf("departures = %+v; want none for a difference", d)
		}
		requireOneStaging(t, r, pushes)
	})
}

// TestMergeBotStagesNothingFromAGroupJudgedBeforeALandingMerge: a group that the merge window judged
// while a landing was in flight can hold a member that the landing merged after that judgment, on
// the main under that merge. Once the landing ends, the bot stages nothing from such a group (spec
// R6: no group is tested again because main moved), and it stages a group judged on the main it
// finds.
func TestMergeBotStagesNothingFromAGroupJudgedBeforeALandingMerge(t *testing.T) {
	t.Parallel()
	r, g := newLandingRig(t)
	pushes := sentPushes(r)
	landUntilLanded(t, r, g, 8)
	requireLanded(t, r, g, "merge #1 head-1", "merge #2 head-2", "merge #3 head-3", "merge #4 head-4")
	actions, err := r.s.Merges(t.Context(), stagingRepo, r.first(t).ID)
	if err != nil || len(actions) != 4 || actions[3].Main == "" || actions[3].Main == g.main {
		t.Fatalf("journal = %+v, %v; want #4's merge on the main its last judgment saw", actions, err)
	}
	judged := actions[3].Main
	r.group.Members, r.group.BaseSHA = []mergebot.Member{{Number: 4, Head: "head-4"}}, judged
	r.recordGroup(t)
	r.step(t)
	r.step(t)
	if all := r.all(t); len(all) != 1 || sentPushes(r) != pushes {
		t.Fatalf("from a group judged on %s, under #4's merge, the bot started %d stagings and pushes %d -> %d; want none",
			judged, len(all)-1, pushes, sentPushes(r))
	}
	r.group.Members, r.group.BaseSHA = []mergebot.Member{{Number: 5, Head: "head-5"}}, g.main
	r.recordGroup(t)
	r.step(t)
	all := r.all(t)
	if len(all) != 2 || !slices.ContainsFunc(all, func(s mergebot.Staging) bool { return s.BaseSHA == g.main }) {
		t.Fatalf("control: from a group judged on %s, the main it finds, the bot started %d stagings, want 1: %+v", g.main, len(all)-1, all)
	}
}
