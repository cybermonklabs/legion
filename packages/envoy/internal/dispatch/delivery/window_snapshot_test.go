package delivery_test

//ci:reads packages/envoy/internal/dispatch/mergewindow/testdata/origin.sh TestWindowSnapshotConsumesSelectedLayer's mergewindowtest.NewHarness runs bash on ../mergewindow/testdata/origin.sh to build the fixture commit graph

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestWindowSnapshotConsumesSelectedLayer(t *testing.T) {
	h := mergewindowtest.NewHarness(t, storetest.Open(t))
	h.Issue("ACME-1", "ACME", 3, "A")
	h.Issue("ACME-2", "ACME", 1, "B")
	base := h.Origin.SHA("main")
	localHead := h.Commit(base, "local layer", map[string]string{"s.txt": "local\n"})
	h.OpenFrom(1, "ACME-1", base, "shared", "main", "")
	h.OpenFrom(2, "ACME-2", localHead, "shared", "main", mergewindowtest.Repo)
	h.Approve(1, base)
	h.Settle(1, base)
	h.Approve(2, localHead)
	h.Settle(2, localHead)
	snapshot, err := delivery.LoadWindowSnapshot(t.Context(), h.Store.Pool, mergewindowtest.Repo, h.Clock.Now())
	if err != nil {
		t.Fatal(err)
	}
	if len(snapshot.PullRequests) != 2 {
		t.Fatalf("snapshot = %+v", snapshot)
	}
	unknown, local := snapshot.PullRequests[0], snapshot.PullRequests[1]
	if unknown.HeadRef != "" || local.HeadRef != "shared" {
		t.Fatalf("adapter independently selected a different branch: %+v", snapshot.PullRequests)
	}
	if !local.Rank.Known || local.Rank.IssueKey != "ACME-2" || local.Rank.Priority == nil || *local.Rank.Priority != 1 {
		t.Fatalf("selected layer's issue basis = %+v", local.Rank)
	}
}
