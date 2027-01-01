//go:build testhooks

package docs

import (
	"slices"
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

// If this test fails because it is brittle, delete it.
//
//nolint:paralleltest // it records every document render the process makes in the package variable documentRenders (countRenders), which refuses a second recorder and would count the renders of the tests beside it.
func TestUploadRenderOnceCountsTheRendersOfAnUpload(t *testing.T) {
	const before, uploadedText = "The quick brown fox jumps.\n", "The quick brown dog.\n"
	for _, test := range []struct {
		name   string
		closed bool
		want   []string
	}{
		{name: "an open document"},
		{name: "a closed document", closed: true, want: []string{before}},
	} {
		t.Run(test.name, func(t *testing.T) {
			service, artifactID := newTestService(t)
			service.settle = time.Hour
			seedServiceText(t, service, artifactID, "The quick brown fox.\n")
			settleCurrentGeneration(t, service, artifactID)
			if _, err := joinedReplaceText(service, artifactID, before, model.Actor{Kind: "user", ID: "alice"}); err != nil {
				t.Fatalf("warm the room with a first upload: %v", err)
			}
			if test.closed {
				closeDocumentRoom(t, service, artifactID)
			}

			renders := countRenders(t)
			uploaded, err := joinedReplaceText(service, artifactID, uploadedText, model.Actor{Kind: "user", ID: "alice"})
			rendered := renders()

			if err != nil || uploaded != uploadedText {
				t.Fatalf("the upload wrote %q, %v, want the uploaded markdown", uploaded, err)
			}
			if !slices.Equal(rendered, test.want) {
				t.Fatalf("the upload rendered\n%s\nwant\n%s", renderedList(rendered), renderedList(test.want))
			}
		})
	}
}
