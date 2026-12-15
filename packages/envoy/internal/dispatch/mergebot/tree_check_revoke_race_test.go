package mergebot_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

type stagingDiscarder interface {
	DiscardStaging(context.Context, string, uuid.UUID, string) (bool, error)
}

type pausedHeadPost struct {
	mergebot.LandWrites
	started, release chan struct{}
}

func (w *pausedHeadPost) PostCheck(ctx context.Context, repo string, p githubapp.CheckRunPost) (int64, error) {
	close(w.started)
	<-w.release
	return w.LandWrites.PostCheck(ctx, repo, p)
}

type stoppedReconciliation struct{ mergebot.TreeCheckStore }

func (s stoppedReconciliation) TreeChecksToReconcile(context.Context, string, int) ([]mergebot.TreeCheck, time.Time, error) {
	return nil, time.Time{}, errors.New("reconciliation unavailable")
}

func TestMergeBotGroupCheckDiscardDuringPostRevokesThePostedSuccess(t *testing.T) {
	h := newTreeHarness(t)
	staging := h.authority(treeMembers())
	id := uuid.Must(uuid.NewV7())
	c := mergebot.TreeCheck{Repo: treeRepo, ID: id, Kind: mergebot.TreeKindHead, Number: 8338, HeadSHA: memberHead, Staging: staging, State: mergebot.TreePostIntended, Verdict: mergebot.TreeHeadTested}
	if ok, err := h.st.StartTreeCheck(t.Context(), c); !ok || err != nil {
		t.Fatal(ok, err)
	}
	discard, ok := any(h.st).(stagingDiscarder)
	if !ok {
		t.Fatal("store does not durably discard a staging")
	}
	paused := &pausedHeadPost{LandWrites: h.w, started: make(chan struct{}), release: make(chan struct{})}
	h.bot.Writes = paused
	h.bot.TreeChecks = stoppedReconciliation{h.st}
	done := make(chan struct{})
	go func() { defer close(done); h.step() }()
	awaitTreeBarrier(t, paused.started, paused.release, "head check post")
	if changed, err := discard.DiscardStaging(t.Context(), treeRepo, staging, "not_ready"); !changed || err != nil {
		close(paused.release)
		t.Fatal(changed, err)
	}
	close(paused.release)
	awaitTreeDone(t, done, "head check post")
	for _, run := range h.gh.checkRuns {
		if run.HeadSHA == memberHead && run.Conclusion == "success" {
			t.Fatalf("discarded staging left success: %+v", run)
		}
	}
}

func TestMergeBotGroupCheckCannotBindAfterDiscard(t *testing.T) {
	h := newTreeHarness(t)
	staging := h.authority(treeMembers())
	id := uuid.Must(uuid.NewV7())
	c := mergebot.TreeCheck{Repo: treeRepo, ID: id, Kind: mergebot.TreeKindMergeGroup, HeadSHA: groupCommit, State: mergebot.TreeBinding}
	if ok, err := h.st.StartTreeCheck(t.Context(), c); !ok || err != nil {
		t.Fatal(ok, err)
	}
	discard, ok := any(h.st).(stagingDiscarder)
	if !ok {
		t.Fatal("store does not durably discard a staging")
	}
	if changed, err := discard.DiscardStaging(t.Context(), treeRepo, staging, "not_ready"); !changed || err != nil {
		t.Fatal(changed, err)
	}
	c.State, c.Verdict, c.Staging = mergebot.TreePostIntended, mergebot.TreeTestedTree, staging
	if changed, err := h.st.AdvanceTreeCheck(t.Context(), treeRepo, id, mergebot.TreeBinding, c); changed || err != nil {
		t.Fatalf("discarded staging bound: %t %v", changed, err)
	}
}

func TestMergeBotGroupCheckRevokedRowRejectsSuccess(t *testing.T) {
	h := newTreeHarness(t)
	staging := h.authority(treeMembers())
	id := uuid.Must(uuid.NewV7())
	c := mergebot.TreeCheck{Repo: treeRepo, ID: id, Kind: mergebot.TreeKindHead, Number: 8338, HeadSHA: memberHead, Staging: staging, State: mergebot.TreePostIntended, Verdict: mergebot.TreeHeadTested}
	if ok, err := h.st.StartTreeCheck(t.Context(), c); !ok || err != nil {
		t.Fatal(ok, err)
	}
	discard := any(h.st).(stagingDiscarder)
	if ok, err := discard.DiscardStaging(t.Context(), treeRepo, staging, "not_ready"); !ok || err != nil {
		t.Fatal(ok, err)
	}
	c.State, c.Conclusion = mergebot.TreePostSending, "success"
	if changed, err := h.st.AdvanceTreeCheck(t.Context(), treeRepo, id, mergebot.TreePostIntended, c); changed || err != nil {
		t.Fatalf("revoked check accepted success: %t %v", changed, err)
	}
}

func TestLandingFailureRevokesBeforeRollback(t *testing.T) {
	h := newTreeHarness(t)
	staging := h.authority(treeMembers())
	h.exec(`update merge_bot_stagings set tested_at=ended_at,ended_at=null where repo=$1 and id=$2`, treeRepo, staging)
	action, err := h.st.IntendQueueAction(t.Context(), treeRepo, staging, 8338, memberHead, "enqueue")
	if err != nil {
		t.Fatal(err)
	}
	if err := h.st.ConfirmQueueAction(t.Context(), action, `{"position":1}`); err != nil {
		t.Fatal(err)
	}
	id := uuid.Must(uuid.NewV7())
	check := mergebot.TreeCheck{Repo: treeRepo, ID: id, Kind: mergebot.TreeKindHead, Number: 8338, HeadSHA: memberHead, Staging: staging, State: mergebot.TreePostIntended, Verdict: mergebot.TreeHeadTested}
	if ok, err := h.st.StartTreeCheck(t.Context(), check); !ok || err != nil {
		t.Fatal(ok, err)
	}
	paused := &pausedHeadPost{LandWrites: h.w, started: make(chan struct{}), release: make(chan struct{})}
	h.bot.Writes, h.bot.TreeChecks = paused, stoppedReconciliation{h.st}
	done := make(chan struct{})
	go func() { defer close(done); h.step() }()
	awaitTreeBarrier(t, paused.started, paused.release, "head check before rollback")
	if err := h.st.FailLanding(t.Context(), treeRepo, staging, "unexpected position"); err != nil {
		close(paused.release)
		t.Fatal(err)
	}
	close(paused.release)
	awaitTreeDone(t, done, "head check after rollback began")
	for _, run := range h.gh.checkRuns {
		if run.HeadSHA == memberHead && run.Conclusion == "success" {
			t.Fatalf("rollback left live success: %+v", run)
		}
	}
	var inFlight, revoked bool
	if err := h.pool.QueryRow(t.Context(), `select ended_at is null,discarded_at is not null from merge_bot_stagings where repo=$1 and id=$2`, treeRepo, staging).Scan(&inFlight, &revoked); err != nil || !inFlight || !revoked {
		t.Fatalf("rollback did not retain a revoked in-flight staging: inFlight=%t revoked=%t err=%v", inFlight, revoked, err)
	}
	if _, err := h.st.IntendQueueAction(t.Context(), treeRepo, staging, 8338, memberHead, "enqueue"); err == nil {
		t.Fatal("failed landing accepted a new enqueue")
	}
	if _, err := h.st.IntendQueueAction(t.Context(), treeRepo, staging, 8338, memberHead, "dequeue"); err != nil {
		t.Fatalf("rollback could not journal its dequeue: %v", err)
	}
}

func TestMergeBotGroupCheckARevokedHeadCheckLeavesReconciliationOnlyWhenItNeverClaimedAPost(t *testing.T) {
	for _, claimed := range []bool{false, true} {
		t.Run(map[bool]string{false: "never_claimed", true: "claimed_post_listed_late"}[claimed], func(t *testing.T) {
			h := newTreeHarness(t)
			staging := h.authority(treeMembers())
			id := uuid.Must(uuid.NewV7())
			c := mergebot.TreeCheck{Repo: treeRepo, ID: id, Kind: mergebot.TreeKindHead, Number: 8338, HeadSHA: memberHead, Staging: staging, State: mergebot.TreePostIntended, Verdict: mergebot.TreeHeadTested}
			if claimed {
				c.State, c.Claimant = mergebot.TreePostSending, uuid.Must(uuid.NewV7())
				h.gh.checkRuns[501] = githubapp.CheckRun{ID: 501, Name: "merge-bot", HeadSHA: memberHead, ExternalID: treeExternalID(id), Status: "completed", Conclusion: "success"}
				h.gh.hidden[501] = true
			}
			if ok, err := h.st.StartTreeCheck(t.Context(), c); !ok || err != nil {
				t.Fatal(ok, err)
			}
			if ok, err := h.st.DiscardStaging(t.Context(), treeRepo, staging, "not_ready"); !ok || err != nil {
				t.Fatal(ok, err)
			}
			h.step()
			delete(h.gh.hidden, 501)
			h.step()
			h.step()
			want := 0
			if claimed {
				want = 1
				if run := h.gh.checkRuns[501]; run.Conclusion != "failure" {
					t.Fatalf("the run GitHub listed after the revocation kept %q", run.Conclusion)
				}
			}
			if len(h.w.posts) != 0 || len(h.w.completions) != want {
				t.Fatalf("posts=%d completions=%v, want no post and %d failure completion", len(h.w.posts), h.w.completions, want)
			}
			reconciled, _, err := h.st.TreeChecksToReconcile(t.Context(), treeRepo, 10)
			if err != nil || len(reconciled) != want {
				t.Fatalf("reconciliation picks %+v %v, want %d: a check that claimed a post stays visited", reconciled, err, want)
			}
			if unfinished, _, err := h.st.UnfinishedTreeChecks(t.Context(), treeRepo, 10); err != nil || len(unfinished) != 0 {
				t.Fatalf("the revoked check is still unfinished: %+v %v", unfinished, err)
			}
		})
	}
}
