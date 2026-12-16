package mergebot_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

// A final merge group whose tree is a passed staging's tree passes merge-bot from that staging:
// no CI runs for it, so the bot pushes nothing.
func TestMergeBotGroupCheckPassesATestedTreeWithoutCI(t *testing.T) {
	t.Parallel()
	h := newTreeHarness(t)
	h.staging(treeMembers(), "tree", "lands")
	h.group(treeQueue())
	h.step()
	h.assertVerdict(mergebot.TreeTestedTree, 0)
	// The staging also earns its member's head check; the group's own check is the one at its commit.
	groupPosts := slices.DeleteFunc(slices.Clone(h.w.posts), func(p githubapp.CheckRunPost) bool { return p.HeadSHA != groupCommit })
	if c := h.row(); c.State != mergebot.TreeDone || len(groupPosts) != 1 || groupPosts[0].Conclusion != "success" || len(h.w.pushes) != 0 || c.CISends != 0 {
		t.Fatalf("a tested tree did not pass without CI: row=%+v posts=%+v pushes=%v", c, groupPosts, h.w.pushes)
	}
}

// A final merge group whose tree differs from the tree its tested group's staging tested (main
// moved under it) gets CI by a push of its head to that group's next staging ref: the staging
// pushed automation/merge-bot/<staging>/1, so the group's head goes to /2 (spec v46, "The merge-bot
// check"). merge-bot follows the push run there: its ci-ok at the group's head decides, and the
// branch is deleted once it has.
func TestMergeBotGroupCheckPushesAnUntestedTreeAndFollowsItsPushRun(t *testing.T) {
	t.Parallel()
	h := newTreeHarness(t)
	staging := h.staging(treeMembers(), "other", "lands")
	h.exec(`insert into merge_bot_staging_pushes(repo,staging,n,ref,reason,sent_at,run) values($1,$2,1,$3,'first',now(),600)`,
		treeRepo, staging, "automation/merge-bot/"+staging.String()+"/1")
	h.group(treeQueue())
	h.step()
	c := h.row()
	ref := "automation/merge-bot/" + staging.String() + "/2"
	if c.Verdict != mergebot.TreeRunsCI || !slices.Equal(h.w.pushes, []string{ref}) || c.CIRun != 700 || c.State != mergebot.TreeDone || c.Conclusion != "success" {
		t.Fatalf("the untested tree's push run was not followed on its group's next staging ref %s: row=%+v pushes=%v", ref, c, h.w.pushes)
	}
	if len(h.w.completions) != 1 || h.w.completions[0] != "success" || !slices.Equal(h.w.deleted, []string{ref}) {
		t.Fatalf("completions=%v deleted=%v", h.w.completions, h.w.deleted)
	}
}

// A push GitHub started no run for is pushed again on the group's staging ref after it, as an
// outside cancel's restart pushes a staging's commit to its next n.
func TestMergeBotGroupCheckPushesAgainOnTheGroupsNextStagingRef(t *testing.T) {
	t.Parallel()
	h := newTreeHarness(t)
	h.w.visible = false
	staging := h.staging(treeMembers(), "other", "lands")
	h.exec(`insert into merge_bot_staging_pushes(repo,staging,n,ref,reason,sent_at,run) values($1,$2,1,$3,'first',now(),600)`,
		treeRepo, staging, "automation/merge-bot/"+staging.String()+"/1")
	h.group(treeQueue())
	h.step()
	h.settle()
	h.step()
	want := []string{"automation/merge-bot/" + staging.String() + "/2", "automation/merge-bot/" + staging.String() + "/3"}
	if !slices.Equal(h.w.pushes, want) {
		t.Fatalf("pushes=%v, want %v", h.w.pushes, want)
	}
}

// The run merge-bot follows is the push run on its own branch: the merge group's own run, which
// GitHub's queue started on the group's branch, and a push run of another branch, are not it.
func TestMergeBotGroupCheckFollowsOnlyThePushRunOnItsBranch(t *testing.T) {
	t.Parallel()
	h := newTreeHarness(t)
	h.w.visible = false
	h.staging(treeMembers(), "other", "lands")
	h.group(treeQueue())
	h.gh.runs = []mergebot.StagingRun{
		{GroupRun: mergebot.GroupRun{ID: 800, Attempt: 1, Completed: true, Conclusion: "success"}, Branch: strings.TrimPrefix(groupRef, "refs/heads/")},
		{GroupRun: mergebot.GroupRun{ID: 801, Attempt: 1, Completed: true, Conclusion: "success"}, Branch: "automation/merge-bot/019404f0-0000-7000-8000-000000000001/1"},
	}
	h.step()
	h.step()
	if c := h.row(); c.State != mergebot.TreeCISending || c.CIRun != 0 || len(h.w.completions) != 0 {
		t.Fatalf("a run of another branch was followed: row=%+v completions=%v", c, h.w.completions)
	}
	// The control: the same run on the check's own branch is followed.
	h.gh.runs = append(h.gh.runs, mergebot.StagingRun{GroupRun: mergebot.GroupRun{ID: 802, Attempt: 1, Completed: true}, Branch: h.w.pushes[0]})
	h.step()
	if c := h.row(); c.CIRun != 802 || c.State != mergebot.TreeDone {
		t.Fatalf("the push run on the check's branch was not followed: row=%+v", c)
	}
}
