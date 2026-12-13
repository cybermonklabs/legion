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
