package docs

import (
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

func countRenders(t *testing.T) func() []string {
	t.Helper()
	return recordRenders(t).rendered
}

func recordRenders(t *testing.T) *renderRecord {
	t.Helper()
	record := &renderRecord{}
	if !documentRenders.CompareAndSwap(nil, record) {
		t.Fatal("another test is recording the document's renders already")
	}
	testcleanup.Add(t, func() { documentRenders.Store(nil) })
	return record
}

func rendersOf(rendered []string, markdown string) int {
	count := 0
	for _, one := range rendered {
		if one == markdown {
			count++
		}
	}
	return count
}

func renderedList(rendered []string) string {
	quoted := make([]string, len(rendered))
	for index, one := range rendered {
		quoted[index] = "\t" + strconv.Quote(one)
	}
	return strings.Join(quoted, "\n")
}

const uploadRenders = 2

const uploadRendersOfTheUpload = 1

// An upload that changes an existing document, written through the entry point every upload takes
// (ReplaceText in a joined transaction), renders uploadRenders documents, of which
// uploadRendersOfTheUpload are of the document it wrote.
//
// If this test fails because it is brittle, delete it.
//
//nolint:paralleltest // it records every document render the process makes in the package variable documentRenders (countRenders), which refuses a second recorder and would count the renders of the tests beside it.
func TestUploadRenderOnceCountsTheRendersOfAnUpload(t *testing.T) {
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "The quick brown fox.\n")
	settleCurrentGeneration(t, service, artifactID)
	const beforeUpload = "The quick brown fox jumps.\n"
	if _, err := joinedReplaceText(service, artifactID, beforeUpload, model.Actor{Kind: "user", ID: "alice"}); err != nil {
		t.Fatalf("warm the room with a first upload: %v", err)
	}

	renders := countRenders(t)
	const uploadedText = "The quick brown dog.\n"
	uploaded, err := joinedReplaceText(service, artifactID, uploadedText, model.Actor{Kind: "user", ID: "alice"})
	rendered := renders()
	if err != nil {
		t.Fatalf("upload the replacement: %v", err)
	}
	t.Logf("an upload that changes the document rendered %d documents:\n%s", len(rendered), renderedList(rendered))
	if uploaded != uploadedText {
		t.Fatalf("the upload wrote %q, want the uploaded markdown", uploaded)
	}
	if ofUpload := rendersOf(rendered, uploadedText); ofUpload != uploadRendersOfTheUpload {
		t.Fatalf("the upload rendered the document it wrote %d times, want %d:\n%s",
			ofUpload, uploadRendersOfTheUpload, renderedList(rendered))
	}
	if before := rendersOf(rendered, beforeUpload); before != uploadRenders-uploadRendersOfTheUpload {
		t.Fatalf("the upload rendered the document as it stood before it %d times, want %d:\n%s",
			before, uploadRenders-uploadRendersOfTheUpload, renderedList(rendered))
	}
	if len(rendered) != uploadRenders {
		t.Fatalf("the upload rendered %d documents, want %d:\n%s", len(rendered), uploadRenders, renderedList(rendered))
	}
}
