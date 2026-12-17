package mergebot_test

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotgithub"
	"github.com/sjawhar/envoy/internal/githubtest"
)

// actorRunsGitHub is the tree harness's GitHub with its push-run listing read through the real
// mergebotgithub reads, so the tree check reads runs through their App-actor filter.
type actorRunsGitHub struct {
	*treeGitHub
	reads interface {
		EventRuns(ctx context.Context, repo, sha, event string) ([]mergebot.StagingRun, error)
	}
}

func (g actorRunsGitHub) EventRuns(ctx context.Context, repo, sha, event string) ([]mergebot.StagingRun, error) {
	return g.reads.EventRuns(ctx, repo, sha, event)
}

// merge-bot follows only the push run the bot's App started on the group's CI ref: another
// account's push of the same commit to the same branch, listed first with a lower id, is none of
// the bot's (spec, "The life of a group" step 2).
func TestMergeBotGroupCheckFollowsOnlyTheAppsPushRun(t *testing.T) {
	t.Parallel()
	h := newTreeHarness(t)
	base := githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, req *http.Request) {
		permissions := map[string]string{"actions": "read", "checks": "read", "contents": "read", "metadata": "read", "pull_requests": "read"}
		switch req.URL.Path {
		case "/repos/" + treeRepo + "/installation", "/app/installations/1":
			_ = json.NewEncoder(w).Encode(map[string]any{"id": 1, "permissions": permissions})
		case "/app/installations/1/access_tokens":
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{"token": "ghs_tree", "expires_at": time.Now().Add(time.Hour).Format(time.RFC3339), "permissions": permissions})
		case "/app":
			_ = json.NewEncoder(w).Encode(map[string]any{"id": 42, "slug": "merge-bot-tests"})
		case "/repos/" + treeRepo + "/actions/workflows/ci.yaml/runs":
			h.gh.mu.Lock()
			ref := h.gh.lastRef
			h.gh.mu.Unlock()
			run := func(id int64, actor string) map[string]any {
				return map[string]any{"id": id, "run_attempt": 1, "head_sha": groupCommit, "head_branch": ref, "event": "push", "status": "completed",
					"conclusion": "success", "path": ".github/workflows/ci.yaml", "actor": map[string]any{"login": actor}}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"total_count": 2, "workflow_runs": []any{run(650, "octocat"), run(700, "merge-bot-tests[bot]")}})
		default:
			t.Errorf("unexpected read %s", req.URL)
			http.NotFound(w, req)
		}
	}})
	_, pem := githubtest.Key(t)
	client, err := githubapp.New(&auth.AppConfig{ClientID: "Iv1.tree-actor", PEM: pem}, base)
	if err != nil {
		t.Fatal(err)
	}
	h.bot.TreeGitHub = actorRunsGitHub{treeGitHub: h.gh, reads: mergebotgithub.New(client)}
	h.w.visible = false
	h.group(treeQueue())
	h.step()
	if c := h.row(); c.Verdict != mergebot.TreeRunsCI || c.CIRun != 700 {
		t.Fatalf("merge-bot followed run %d (row %+v); want 700, the App's push run", c.CIRun, c)
	}
}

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
	groupPosts := h.groupPosts()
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
