package mergebot_test

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

type offsetTreeCheckStore struct {
	mergebot.TreeCheckStore
	offset time.Duration
}

func (s *offsetTreeCheckStore) UnfinishedTreeChecks(ctx context.Context, repo string, limit int) ([]mergebot.TreeCheck, time.Time, error) {
	checks, now, err := s.TreeCheckStore.UnfinishedTreeChecks(ctx, repo, limit)
	return checks, now.Add(s.offset), err
}

func (s *offsetTreeCheckStore) TreeChecksToReconcile(ctx context.Context, repo string, limit int) ([]mergebot.TreeCheck, time.Time, error) {
	checks, now, err := s.TreeCheckStore.TreeChecksToReconcile(ctx, repo, limit)
	return checks, now.Add(s.offset), err
}

func TestMergeBotGroupCheckWaitsForEarlierIntentRunToAppear(t *testing.T) {
	h := newTreeHarness(t)
	newTreeDispatch(h, "success")
	h.group(treeQueue())
	id := uuid.Must(uuid.NewV7())
	branch := strings.TrimPrefix(groupRef, "refs/heads/")
	h.bot.TreeGitHub = &identifiedTreeReads{treeGitHub: h.gh, titles: map[int64]string{700: "merge-bot check " + id.String(), 701: "merge-bot check " + id.String()}}
	h.gh.runs = []mergebot.StagingRun{{GroupRun: mergebot.GroupRun{ID: 701, Attempt: 1}, Branch: branch}}
	h.gh.jobsByRun[700] = []mergebot.RunJob{{Name: "ci-ok (dispatch)", HeadSHA: groupCommit, Status: "completed", Conclusion: "success"}}
	if ok, err := h.st.StartTreeCheck(t.Context(), mergebot.TreeCheck{Repo: treeRepo, ID: id, Kind: mergebot.TreeKindMergeGroup,
		HeadSHA: groupCommit, HeadRef: groupRef, BaseSHA: "base", Verdict: mergebot.TreeRunsCI, State: mergebot.TreeCISending, CheckRun: 501, CISends: 1}); err != nil || !ok {
		t.Fatalf("insert: %t %v", ok, err)
	}
	h.exec(`update merge_bot_tree_checks set sending_at=clock_timestamp() where id=$1`, id)
	clock := &offsetTreeCheckStore{TreeCheckStore: h.st}
	h.bot.TreeChecks = clock
	h.step()
	if got := h.row(); got.CIRun != 0 || len(h.w.cancels) != 0 {
		t.Fatalf("later visible run bound before settling: row=%+v cancels=%v", got, h.w.cancels)
	}
	h.gh.mu.Lock()
	h.gh.runs = append(h.gh.runs, mergebot.StagingRun{GroupRun: mergebot.GroupRun{ID: 700, Attempt: 1, Completed: true}, Branch: branch})
	h.gh.mu.Unlock()
	clock.offset = 119 * time.Second
	h.step()
	if got := h.row(); got.CIRun != 0 || len(h.w.cancels) != 0 {
		t.Fatalf("run bound before the full settle delay: row=%+v cancels=%v", got, h.w.cancels)
	}
	clock.offset = 121 * time.Second
	h.step()
	h.step()
	if got := h.row(); got.CIRun != 700 || got.Conclusion != "success" || !slices.Equal(h.w.cancels, []int64{701}) {
		t.Fatalf("earlier run did not win or later copy was not cancelled: row=%+v cancels=%v", got, h.w.cancels)
	}
}
