//go:build !race

// This file holds the read route's bound on the judgment of a document of 1 MB, which the race
// build must not compile: the detector's shadow memory and instrumentation change the heap
// allocation and the CPU time of the judging thread, whose ratio the bound reads, and the judgment
// runs on the caller's goroutine alone, so the detector has nothing in it to find.
// //packages/envoy/internal/dispatch/api:api_norace_test runs it at full size.

package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// The read route judges any document, at any setting of the roots, for any signed-in caller, so
// its judgment of the largest document holds a bound. A document of about 1 MB (the markdown of a
// document holds at most 1 MiB) whose every statement is boundBroken stands on an issue, with no
// root named. The route answers at most specFormFindingsHeld findings, and counts them all in
// findings_total. A context that ends stops the judgment: it answers the context's error at the
// next text, and judges no text after it.
func TestTheReadRouteJudgesADocumentOfOneMebibyteInBoundedWork(t *testing.T) {
	t.Parallel()
	tree := newSpecFormTree(t, testServerOptions{})
	served := tree.deps.SpecForm
	statements := (boundDocumentBytes - len("# Bound\n")) / len(boundStatements(boundBroken, 1))
	broken := uploadFormDocument(t, tree.handler, tree.root, "broken.md", boundStatements(boundBroken, statements))
	awaitSettled(t, tree.database, broken.ID)

	// judge judges the broken document and gives the count of its findings.
	judge := func(ctx context.Context) (int, error) {
		named := []model.AskApprovalDocument{{ArtifactID: broken.ID, Name: broken.Name, Version: 1}}
		result, err := served.specFormOf(ctx, tree.database.Pool, named, actRead)
		if err != nil {
			return 0, err
		}
		return len(result.documents[0].findings), nil
	}
	t.Run("the findings it answers", func(t *testing.T) {
		findings, err := judge(context.Background())
		if err != nil {
			t.Fatalf("judge the broken document: %v", err)
		}
		if findings < statements {
			t.Fatalf("the judgment of %d broken statements gives %d findings, want one or more for each", statements, findings)
		}
		response := dispatchRequest(t, tree.handler, http.MethodGet, "/api/v1/artifacts/"+broken.ID+"/spec-form", nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("read the broken document's form: status=%d body=%.300s", response.Code, response.Body.String())
		}
		var read specFormRead
		if err := json.Unmarshal(response.Body.Bytes(), &read); err != nil {
			t.Fatal(err)
		}
		t.Logf("the route answers %d of %d findings in %d bytes", len(read.Findings), read.FindingsTotal, response.Body.Len())
		if len(read.Findings) != specFormFindingsHeld || read.FindingsTotal != findings || read.FindingsTotal <= specFormFindingsHeld {
			t.Errorf("the route answers %d findings and findings_total %d, want %d and %d", len(read.Findings), read.FindingsTotal, specFormFindingsHeld, findings)
		}
	})
	t.Run("a context that ends", func(t *testing.T) {
		inner, cancel := context.WithCancel(context.Background())
		defer cancel()
		// The context ends at the poll of the text half way through the statements: the reads
		// before the judgment poll it a few times at most, and the judgment once for each
		// statement's text.
		ctx := &cancelAtPoll{Context: inner, cancel: cancel, poll: int64(statements / 2)}
		_, err := judge(ctx)
		polls := ctx.polls.Load()
		t.Logf("the judgment polled its context %d times, and ended at poll %d with the error %v", polls, ctx.poll, err)
		if !errors.Is(err, context.Canceled) || polls != ctx.poll {
			t.Errorf("the judgment polled its context %d times and ended with the error %v, want context.Canceled at poll %d, the poll that saw the context end",
				polls, err, ctx.poll)
		}
	})
}
