package api

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// indexBegins is the document service the routes write through, with one reading added: the
// value of pmdoc.ScanWork, which every markdown parse adds its source's length to, at the moment
// IndexDocumentReferences begins. A whole-text write (docs.WriteDocumentText) writes the text,
// queues its version, records its task count and then indexes its references, so the work read
// there, less the work read before the request, is every parse the write made up to and through
// its count. Every other call is the real service's.
type indexBegins struct {
	docs.API
	at uint64
}

func (w *indexBegins) IndexDocumentReferences(ctx context.Context, artifactID string, version int, markdown string) (model.ReferenceChanges, graphstore.Uncaused, error) {
	w.at = pmdoc.ScanWork()
	return w.API.IndexDocumentReferences(ctx, artifactID, version, markdown)
}

// taskCountPadding makes the parse of a spec far larger than anything else a write reads, so one
// parse more of the stored markdown shows as its whole length.
var taskCountPadding = strings.Repeat("Padding words that count no task and stand in no list. ", 2000) + "\n"

// taskCountSpec is a spec of two task items, one of them checked, after the padding. With owned,
// the checked item stands in an ask block whose answered state and answerer the write takes off,
// since the server owns those attributes, so what the write stores is not what its parse read and
// no read-back of the stored markdown exists; without it the block carries none of them, and the
// stored markdown is the one the parse read back. The two differ only in those attributes.
func taskCountSpec(owned bool) string {
	attributes := `#plan urgency="med" multiple="false"`
	if owned {
		attributes += ` state="answered" answered_by="alice"`
	}
	return taskCountPadding + "\n:::ask{" + attributes + "}\n" +
		"Which of the two ships first?\n" +
		"\n" +
		"- [x] The release note, which ships\n" +
		":::\n" +
		"\n" +
		"- [ ] The migration, which waits\n"
}

// TestATaskCountThroughItsRouteParsesTheStoredMarkdownNoMore holds that a whole-text write counts
// its task items from the tree it stored from, through the two routes that write whole text: issue
// creation (POST /api/v1/issues) and an upload of the spec (POST /api/v1/issues/{key}/artifacts).
// Each route writes the spec twice, once with an ask block whose server-owned attributes the write
// takes off and once without them, and the work its parses did up to the reference index is read
// for both (indexBegins). A count that parsed the stored markdown again where no read-back of it
// exists would do the padded spec's length of work more for the first than for the second; the
// two differ only by the attributes' own bytes. Each issue then reads 1 of 2 tasks.
func TestATaskCountThroughItsRouteParsesTheStoredMarkdownNoMore(t *testing.T) {
	// Not parallel: pmdoc.ScanWork counts the whole process, and a top-level test that is not
	// parallel runs while every parallel test of the package waits.
	handler, _, _, served := newRegisteredTestServer(t, testServerOptions{})
	// Swapped in before the first request, so both routes write through it.
	writes := &indexBegins{API: served.deps.Docs}
	served.deps.Docs = writes

	measure := func(t *testing.T, write func() string) (uint64, string) {
		t.Helper()
		writes.at = 0
		before := pmdoc.ScanWork()
		key := write()
		if writes.at == 0 {
			t.Fatalf("the write never indexed the spec's references, so the reading closed nowhere")
		}
		return writes.at - before, key
	}
	projects := 0
	project := func() string {
		projects++
		return "TASK" + string(rune('A'+projects))
	}
	for _, route := range []struct {
		name  string
		write func(t *testing.T, owned bool) string
	}{
		{"issue creation", func(t *testing.T, owned bool) string {
			return createInteractionIssue(t, handler, project(), "Counted at creation", taskCountSpec(owned)).Key
		}},
		{"an upload of the spec", func(t *testing.T, owned bool) string {
			// The upload's issue is created first, through the same service, with a spec of a
			// line; both variants do that much work alike.
			issue := createInteractionIssue(t, handler, project(), "Counted at upload", "A spec with no tasks.\n")
			uploaded := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]any{
				"name": "spec.md", "content": taskCountSpec(owned),
				"precondition": uploadBase(t, handler, issue.PrimaryArtifactID),
			}, "alice")
			if uploaded.Code != http.StatusCreated && uploaded.Code != http.StatusOK {
				t.Fatalf("upload the spec: status=%d body=%s", uploaded.Code, uploaded.Body.String())
			}
			return issue.Key
		}},
	} {
		t.Run(route.name, func(t *testing.T) {
			plainWork, _ := measure(t, func() string { return route.write(t, false) })
			ownedWork, ownedKey := measure(t, func() string { return route.write(t, true) })
			t.Logf("%s: work up to the index %d with the attributes the write takes off, %d without them", route.name, ownedWork, plainWork)
			if extra := int64(ownedWork) - int64(plainWork); extra > int64(len(taskCountPadding))/2 {
				t.Errorf("%s parsed %d more than the same write of a spec it stores as written: one more parse of the stored markdown (%d bytes) between the write and its index",
					route.name, extra, len(taskCountSpec(true)))
			}
			wantCount(t, "tasks", progressOf(t, handler, ownedKey).Tasks, 1, 2)
		})
	}
}
