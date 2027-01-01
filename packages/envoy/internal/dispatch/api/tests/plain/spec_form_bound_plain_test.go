//go:build !race && testhooks

package plain_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/documents"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func TestTheReadRouteAnswersAndStopsTheJudgmentOfADocumentOfOneMebibyte(t *testing.T) {
	t.Parallel()
	tree := testserver.NewSpecFormTree(t, testserver.TestServerOptions{})
	served := tree.Deps.SpecForm
	statements := (boundDocumentBytes - len("# Bound\n")) / len(apitest.BoundStatements(apitest.BoundBroken, 1))
	broken := testserver.UploadFormDocument(t, tree.Handler, tree.Root, "broken.md", apitest.BoundStatements(apitest.BoundBroken, statements))
	testserver.AwaitSettled(t, tree.Database, broken.ID)

	judge := func(ctx context.Context) (int, error) {
		named := []model.AskApprovalDocument{{ArtifactID: broken.ID, Name: broken.Name, Version: 1}}
		result, err := core.SpecFormSpecFormOfForTest(served, ctx, tree.Database.Pool, conversationkit.TermsUnheld(), named, core.ActReadForTest)
		if err != nil {
			return 0, err
		}
		return len(core.SpecFormDocumentFindingsForTest(&core.SpecFormResultDocumentsForTest(&result)[0])), nil
	}
	t.Run("the findings it answers", func(t *testing.T) {
		t.Parallel()
		findings, err := judge(context.Background())
		if err != nil {
			t.Fatalf("judge the broken document: %v", err)
		}
		if findings < statements {
			t.Fatalf("the judgment of %d broken statements gives %d findings, want one or more for each", statements, findings)
		}
		response := apitest.DispatchRequest(t, tree.Handler, http.MethodGet, "/api/v1/artifacts/"+broken.ID+"/spec-form", nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("read the broken document's form: status=%d body=%.300s", response.Code, response.Body.String())
		}
		var read documents.SpecFormReadForTest
		if err := json.Unmarshal(response.Body.Bytes(), &read); err != nil {
			t.Fatal(err)
		}
		t.Logf("the route answers %d of %d findings in %d bytes", len(read.Findings), read.FindingsTotal, response.Body.Len())
		if len(read.Findings) != core.SpecFormFindingsHeldForTest || read.FindingsTotal != findings || read.FindingsTotal <= core.SpecFormFindingsHeldForTest {
			t.Errorf("the route answers %d findings and findings_total %d, want %d and %d", len(read.Findings), read.FindingsTotal, core.SpecFormFindingsHeldForTest, findings)
		}
	})
	t.Run("a context that ends", func(t *testing.T) {
		t.Parallel()
		inner, cancel := context.WithCancel(context.Background())
		defer cancel()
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
