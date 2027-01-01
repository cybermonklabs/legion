//go:build testhooks

package rest_test

import (
	"context"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

// A person's Rewrite of a decision block whose document a newer build wrote an element into fails
// with the document's own refusal (409 DOC_NEWER_CONTENT), in the words the edit route answers it
// with, and the block keeps its question: the person is told to try again rather than that
// Dispatch could not write the rewrite.
func TestARewriteOfADocumentANewerBuildWroteFailsWithTheDocumentsWords(t *testing.T) {
	t.Parallel()
	rig := testserver.NewRewriteRig(t, []string{"steer"})
	id := rig.UploadBlock(apitest.RewriteDocument("Wait."))
	original := rig.Question(id)
	var document string
	if err := rig.Database.Pool.QueryRow(context.Background(), `
		select block_artifact_id::text from asks where id = $1::uuid`, id).Scan(&document); err != nil {
		t.Fatalf("read the decision block's document: %v", err)
	}
	if err := testserver.RoutedDocuments(t, rig.Served).InjectUnknownElementForTest(context.Background(), document); err != nil {
		t.Fatalf("write an element this build does not know: %v", err)
	}
	rig.Rewrite(id)
	reason := rig.WaitRewrite(id, model.RewriteFailed)
	if !strings.Contains(reason, docs.UnknownElementForTest) {
		t.Fatalf("the failed rewrite's reason is %q, want it to name the element the document's newer build wrote", reason)
	}
	if got := rig.Question(id); got != original {
		t.Fatalf("the block asks %q after a rewrite that was not applied", got)
	}
}
