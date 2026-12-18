package mergebot_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

// chainFollower starts, at depth 2, group A of #1 and follower B of treeMembers() on A's staging
// commit, both built and both passed in land mode; B's tested tree is tree-b. It answers A and B.
func chainFollower(t *testing.T, h *treeHarness) (a, b mergebot.Staging) {
	t.Helper()
	a = mergebot.Staging{Repo: treeRepo, ID: uuid.Must(uuid.NewV7()), Group: uuid.Must(uuid.NewV7()), BaseSHA: "main-before-a", Members: []mergebot.Member{{Number: 1, Head: "one"}}}
	if ok, err := h.st.StartStaging(t.Context(), a, 2); !ok || err != nil {
		t.Fatalf("start A = %t, %v", ok, err)
	}
	if ok, err := h.st.RecordStagingBuild(t.Context(), treeRepo, a.ID, "staged-a", "tree-a", []string{"staged-a"}); !ok || err != nil {
		t.Fatalf("build A = %t, %v", ok, err)
	}
	b = mergebot.Staging{Repo: treeRepo, ID: uuid.Must(uuid.NewV7()), Group: uuid.Must(uuid.NewV7()), Ahead: a.ID, BaseSHA: "staged-a", Members: treeMembers()}
	if ok, err := h.st.StartStaging(t.Context(), b, 2); !ok || err != nil {
		t.Fatalf("start follower B at depth 2 = %t, %v", ok, err)
	}
	if ok, err := h.st.RecordStagingBuild(t.Context(), treeRepo, b.ID, groupCommit, "tree-b", []string{groupCommit}); !ok || err != nil {
		t.Fatalf("build B = %t, %v", ok, err)
	}
	for _, s := range []mergebot.Staging{a, b} {
		if ok, err := h.st.EndStaging(t.Context(), treeRepo, s.ID, 0, 0, mergebot.StagingPassed, nil, nil, mergebot.ModeLand); !ok || err != nil {
			t.Fatalf("pass %s = %t, %v", s.ID, ok, err)
		}
	}
	h.gh.heads[1], h.gh.heads[8338] = "one", memberHead
	return a, b
}

// A follower's tested tree is built on its group ahead's staging commit. Once the group ahead
// merged, GitHub builds the follower's last merge group on main: merge-bot passes it at once when
// its tree is the follower's tested tree, and a tree that differs in one file runs its own CI on
// the follower's next staging ref.
func TestMergeBotGroupCheckPassesAFollowersLastGroupAtItsTestedTree(t *testing.T) {
	for _, tree := range []string{"tree-b", "tree-b-one-file-changed"} {
		t.Run(tree, func(t *testing.T) {
			h := newTreeHarness(t)
			a, b := chainFollower(t, h)
			h.exec(`update merge_bot_stagings set ended_at=clock_timestamp() where repo=$1 and id=$2`, treeRepo, a.ID)
			h.gh.tree = tree
			h.group(treeQueue())
			h.step()
			c := h.row()
			if tree == "tree-b" {
				if c.Verdict != mergebot.TreeTestedTree || c.Staging != b.ID || len(h.w.pushes) != 0 {
					t.Fatalf("the follower's last merge group at its tested tree = %+v, pushes %v; want tested_tree of %s and no CI", c, h.w.pushes, b.ID)
				}
				return
			}
			if c.Verdict != mergebot.TreeRunsCI || c.Staging != b.ID || len(h.w.pushes) != 1 || !strings.HasPrefix(h.w.pushes[0], "automation/merge-bot/"+b.ID.String()+"/") {
				t.Fatalf("a differing last merge group of the follower = %+v, pushes %v; want its own CI on %s's next staging ref", c, h.w.pushes, b.ID)
			}
		})
	}
}

// A follower discarded with its group ahead keeps no authority: its passing run supplies no tested
// tree to the merge group that holds its members, and it posted no head check, since a follower's
// head checks wait for its group ahead to land. The control, a group ahead that landed, keeps the
// follower's tested tree and posts its head checks.
func TestMergeBotGroupCheckADiscardedFollowerSuppliesNoTestedTree(t *testing.T) {
	for _, red := range []bool{false, true} {
		t.Run(map[bool]string{false: "control_group_ahead_landed", true: "group_ahead_red"}[red], func(t *testing.T) {
			h := newTreeHarness(t)
			a, b := chainFollower(t, h)
			h.step() // The follower's head checks wait while its group ahead lands.
			if red {
				h.exec(`update merge_bot_stagings set verdict='leaves',ended_at=clock_timestamp() where repo=$1 and id=$2`, treeRepo, a.ID)
			} else {
				h.exec(`update merge_bot_stagings set ended_at=clock_timestamp() where repo=$1 and id=$2`, treeRepo, a.ID)
			}
			discarded, err := h.st.DiscardFollowers(t.Context(), treeRepo)
			if err != nil || discarded != map[bool]int{false: 0, true: 1}[red] {
				t.Fatalf("discarded %d followers, %v", discarded, err)
			}
			h.gh.tree = "tree-b"
			h.group(treeQueue())
			h.step()
			c := h.row()
			var posted, revoked int
			if err := h.pool.QueryRow(t.Context(), `select count(*),count(*) filter (where revoked_at is not null) from merge_bot_tree_checks where repo=$1 and staging=$2 and kind='head'`, treeRepo, b.ID).Scan(&posted, &revoked); err != nil {
				t.Fatal(err)
			}
			if !red {
				if c.Verdict != mergebot.TreeTestedTree || c.Staging != b.ID || posted == 0 || revoked != 0 {
					t.Fatalf("control: verdict %s of %s, %d head checks (%d revoked); want tested_tree of %s and its head checks posted once A landed", c.Verdict, c.Staging, posted, revoked, b.ID)
				}
				return
			}
			if c.Verdict == mergebot.TreeTestedTree || posted != 0 {
				t.Fatalf("a discarded follower's tree passed a merge group (%s of %s) or it posted head checks (%d)", c.Verdict, c.Staging, posted)
			}
			for _, post := range h.groupPosts() {
				if post.Conclusion == "success" {
					t.Fatalf("a discarded follower's tree passed its merge group: %+v", post)
				}
			}
		})
	}
}

// Only the first unmerged group stands in GitHub's queue: a passed follower enters nothing while
// its group ahead lands, nor until the window reads main after that group merged. Main at the
// group ahead's tested tree lets the follower enter its tested heads in order; main at another
// tree discards the follower, which enters nothing and is rebuilt on the actual main.
func TestMergeBotGroupCheckAFollowerEntersOnlyOnceItsGroupAheadMergedItsTestedTree(t *testing.T) {
	for _, mainTree := range []string{"tree", "another-tree"} {
		t.Run(mainTree, func(t *testing.T) {
			r := newStagingRig(t)
			r.b.Modes[stagingRepo] = mergebot.ModeLand
			r.b.ChainDepths = mergebot.ChainDepths{stagingRepo: 2}
			read, writes := wireLandingRig(r)
			tree := r.b.TreeGitHub.(*treeGitHub)
			holdChainRuns(r)
			all := r.group.Members
			r.group.Members = all[:2]
			r.recordGroup(t)
			r.step(t)
			r.group.Members = all[2:]
			r.recordGroup(t)
			r.step(t)
			a, b := chainPair(t, r)
			r.g.jobs[runOf(t, r, a, 1)], r.g.jobs[runOf(t, r, b, 1)] = greenStagingJobs(), greenStagingJobs()
			for range 3 {
				r.step(t)
				r.b.TreeStepForTest(t.Context(), stagingRepo)
			}
			if a, b := chainPair(t, r); a.Verdict != mergebot.StagingPassed || b.Verdict != mergebot.StagingPassed {
				t.Fatalf("A %s and B %s; want both passed", a.Verdict, b.Verdict)
			}
			if got := queuedNumbers(read); !slices.Equal(got, []int{1, 2}) {
				t.Fatalf("queue = %v while the group ahead lands; want only its members [1 2]", got)
			}
			for _, m := range all[:2] {
				handRemove(t, read, m.Number, "github-merge-queue", "MERGED")
				p := read.pull[m.Number]
				p.Merged, p.Closed = true, true
				read.pull[m.Number] = p
			}
			for range 4 {
				r.step(t)
				r.b.TreeStepForTest(t.Context(), stagingRepo)
			}
			if ahead := stagingOf(t, r, a.ID); ahead.EndedAt.IsZero() || len(read.queue) != 0 || writes.sends[3] != 0 {
				t.Fatalf("the follower entered before the window read main after the group ahead merged: A=%+v queue=%v", ahead, read.queue)
			}
			r.group.BaseSHA = "main-after-a"
			r.recordGroup(t)
			tree.tree = mainTree
			for range 4 {
				r.step(t)
				r.b.TreeStepForTest(t.Context(), stagingRepo)
			}
			follower := stagingOf(t, r, b.ID)
			if mainTree == "tree" {
				if got := queuedNumbers(read); !slices.Equal(got, []int{3, 4}) || !follower.DiscardedAt.IsZero() {
					t.Fatalf("queue = %v, follower %+v; want the follower's tested heads [3 4] queued", got, follower)
				}
				return
			}
			if follower.DiscardedAt.IsZero() || follower.EndedAt.IsZero() || len(read.queue) != 0 || writes.sends[3] != 0 || writes.sends[4] != 0 {
				t.Fatalf("a follower whose group ahead merged another tree entered or stayed: %+v queue=%v sends=%v", follower, read.queue, writes.sends)
			}
			var revoked int
			if err := r.p.QueryRow(t.Context(), `select count(*) from merge_bot_tree_checks where repo=$1 and staging=$2 and kind='head' and revoked_at is not null`, stagingRepo, b.ID).Scan(&revoked); err != nil {
				t.Fatal(err)
			}
			if revoked != 2 {
				t.Fatalf("the discarded follower kept head checks: %d of its 2 revoked", revoked)
			}
			rebuilt, _, found, err := r.s.InFlightStaging(t.Context(), stagingRepo)
			if err != nil || !found || rebuilt.Ahead != uuid.Nil || rebuilt.BaseSHA != "main-after-a" || !slices.EqualFunc(rebuilt.Members, all[2:], sameMember) {
				t.Fatalf("the discarded follower's members were not rebuilt on the actual main: %+v, %t, %v", rebuilt, found, err)
			}
		})
	}
}

// A follower still running when its group ahead lands goes on only once main has the group ahead's
// tested tree. Main at another tree discards it before its run is judged, so its failed test blames
// no member; main at the tested tree lets the follower's own failed test remove #2.
func TestMergeBotGroupCheckARunningFollowerWhoseGroupAheadMergedAnotherTreeIsDiscarded(t *testing.T) {
	for _, mainTree := range []string{"tree", "another-tree"} {
		t.Run(mainTree, func(t *testing.T) {
			r := newStagingRig(t)
			r.b.Modes[stagingRepo] = mergebot.ModeLand
			r.b.ChainDepths = mergebot.ChainDepths{stagingRepo: 2}
			read, _ := wireLandingRig(r)
			tree := r.b.TreeGitHub.(*treeGitHub)
			holdChainRuns(r)
			all := r.group.Members
			r.group.Members = all[:1] // A: #1
			r.recordGroup(t)
			r.step(t)
			r.group.Members = all[1:3] // B: #2 and #3; the fixture's failed test reaches #2 alone
			r.recordGroup(t)
			r.step(t)
			a, b := chainPair(t, r)
			r.g.jobs[runOf(t, r, a, 1)] = greenStagingJobs()
			for range 3 {
				r.step(t)
				r.b.TreeStepForTest(t.Context(), stagingRepo)
			}
			if got := queuedNumbers(read); !slices.Equal(got, []int{1}) {
				t.Fatalf("queue = %v; want group A's [1]; %s", got, r.logs.String())
			}
			handRemove(t, read, 1, "github-merge-queue", "MERGED")
			p := read.pull[1]
			p.Merged, p.Closed = true, true
			read.pull[1] = p
			for range 3 {
				r.step(t)
			}
			if ahead := stagingOf(t, r, a.ID); ahead.EndedAt.IsZero() {
				t.Fatalf("A did not land: %+v", ahead)
			}
			r.group.BaseSHA = "main-after-a"
			r.recordGroup(t)
			tree.tree = mainTree
			run := runOf(t, r, b, 1)
			r.g.jobs[run] = pushRedJobs()
			r.g.failures[run] = mergebot.RunFailures{Jobs: failureEntries(stagingFile(t, "staging-failed-targets.json"))}
			for range 3 {
				r.step(t)
			}
			follower, left := stagingOf(t, r, b.ID), departuresOf(t, r, b.ID)
			if mainTree == "tree" {
				if follower.Verdict != mergebot.StagingLeaves || len(left) != 1 || left[0].Number != 2 || left[0].Reason != mergebot.LeftOwnFailure {
					t.Fatalf("control: follower %+v, departures %+v; want #2 to leave on its own failed test", follower, left)
				}
				return
			}
			if follower.DiscardedAt.IsZero() || follower.Verdict != mergebot.StagingDiscarded || !onlyDiscardNotices(left) || len(left) != 2 {
				t.Fatalf("a running follower whose group ahead merged another tree was judged: %+v, departures %+v", follower, left)
			}
		})
	}
}

func queuedNumbers(read *landingGitHub) []int {
	var numbers []int
	for _, entry := range read.queue {
		numbers = append(numbers, entry.Number)
	}
	return numbers
}
