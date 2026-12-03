package main

import (
	"context"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
)

// TestASecondLoopPlanOntoASeededProjectReadsBackItsOwnIssue: two loop plans written into one
// project are two seeds, so the issue one plan's create makes for a proposal never shares its
// title with the other plan's issue for that proposal. A landed issue create of the second plan
// (409 KEY_COMMITTED) is then read back from the project's own issue list, which holds the first
// plan's issues too, as the second plan's own issue, and every object of that proposal hangs off
// it; a resume of the second plan finds that issue under the same title and writes nothing again.
// Both plans share one stand-in, so its issue list holds both plans' issues, as Dispatch's does.
func TestASecondLoopPlanOntoASeededProjectReadsBackItsOwnIssue(t *testing.T) {
	t.Parallel()
	rows := loopTestRows()[:1]
	planA := loopTestPlanOf(t, 1, rows, map[int]int{0: 1})
	planB := loopTestPlanOf(t, 2, rows, map[int]int{0: 1})
	planBIssue := loopKey(loopPlanID(planB), loopIssuePath(0))

	stub := newLoopStub(t)
	// onIssue is the issue each write was sent to, by its idempotency key, read off the request's
	// path (/api/v1/issues/<key>/...).
	var mu sync.Mutex
	onIssue := map[string]string{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if rest, ok := strings.CutPrefix(r.URL.Path, "/api/v1/issues/"); ok && r.Method == http.MethodPost {
			if issue, _, found := strings.Cut(rest, "/"); found {
				mu.Lock()
				onIssue[r.Header.Get(contracts.IdempotencyKeyHeader)] = issue
				mu.Unlock()
			}
		}
		if r.Method == http.MethodGet {
			stub.list(w, r)
			return
		}
		if r.Header.Get(contracts.IdempotencyKeyHeader) != planBIssue {
			stub.serve(w, r)
			return
		}
		// Plan B's issue create lands, and the answer the run is given holds nothing of it.
		stub.serve(httptest.NewRecorder(), r)
		w.WriteHeader(http.StatusConflict)
		_ = json.NewEncoder(w).Encode(map[string]any{"error": "landed", "code": contracts.IdempotencyKeyCommitted})
	}))
	t.Cleanup(srv.Close)
	writer := func(p *loopPlan, ids loopIDMap) *loopWriter {
		return newLoopWriter(p, newAPI(srv.URL, "token", 4), ids, "LOOP", log.New(io.Discard, "", 0))
	}

	idsA := newLoopMemIDs()
	if err := writer(planA, idsA).run(context.Background(), 1); err != nil {
		t.Fatalf("plan A: %v", err)
	}
	issueA, ok := idsA.get(loopIssuePath(0))
	if !ok {
		t.Fatal("plan A recorded no issue for proposal 0")
	}

	idsB := newLoopMemIDs()
	wB := writer(planB, idsB)
	if err := wB.run(context.Background(), 1); err != nil {
		t.Fatalf("plan B: %v", err)
	}
	if refusals := wB.meta().Refusals; len(refusals) != 0 {
		t.Fatalf("plan B, written into the project plan A seeded, refused %+v, want none", refusals)
	}
	issueB, ok := idsB.get(loopIssuePath(0))
	if !ok {
		t.Fatal("plan B recorded no issue for proposal 0")
	}
	if issueB == issueA {
		t.Fatalf("plan B recorded plan A's issue %s as its own", issueA)
	}
	made, ok := stub.made[issueB]
	if !ok || made.key != planBIssue {
		t.Fatalf("plan B recorded issue %s, which plan B's issue create did not make", issueB)
	}
	if titleA, titleB := stub.made[issueA].body["title"], made.body["title"]; titleA == titleB {
		t.Errorf("plans A and B created proposal 0's issue under one title, %q", titleA)
	}
	// Every object plan B wrote onto an issue was written onto plan B's own issue.
	planBID := loopPlanID(planB)
	mu.Lock()
	for key, issue := range onIssue {
		if strings.HasPrefix(key, planBID+".") && issue != issueB {
			t.Errorf("plan B's write %s went to issue %s, not its own issue %s", key, issue, issueB)
		}
	}
	mu.Unlock()

	// A resume of plan B reads back the same issue under the same title and writes nothing again.
	before := len(stub.made)
	idsB.reload()
	wResume := writer(planB, idsB)
	if err := wResume.run(context.Background(), 1); err != nil {
		t.Fatalf("plan B's resume: %v", err)
	}
	if refusals := wResume.meta().Refusals; len(refusals) != 0 {
		t.Errorf("plan B's resume refused %+v, want none", refusals)
	}
	if after := len(stub.made); after != before {
		t.Errorf("plan B's resume made %d objects, want none", after-before)
	}
	if again, _ := idsB.get(loopIssuePath(0)); again != issueB {
		t.Errorf("plan B's resume holds issue %s for proposal 0, want %s", again, issueB)
	}
}
