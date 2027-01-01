//go:build testhooks

package documents_test

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc/heavybodies"
)

type heavyWrite struct {
	name, body string
	stored     bool
}

var heavyShapesTheParserTestHolds = []string{
	"markers-49-then-blank-lines",
	"nested-49-items-then-blank-lines",
	"nested-100-items-then-blank-lines",
	"bracket-run",
}

func heavyWrites() []heavyWrite {
	shapes, nested := heavybodies.Shapes(), heavybodies.NestedDirectives()
	writes := make([]heavyWrite, 0, len(shapes)+len(nested))
	for _, shape := range shapes {
		if slices.Contains(heavyShapesTheParserTestHolds, shape.ID) {
			continue
		}
		writes = append(writes, heavyWrite{name: shape.Name, body: shape.Grow(), stored: shape.Refusal == ""})
	}
	for _, directive := range nested {
		writes = append(writes, heavyWrite{name: directive.Name, body: directive.Markdown})
	}
	return writes
}

func TestHeavyDocumentWriteVerdicts(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateArtifactIssue(t, handler)
	write := func(t *testing.T, name, body string, stored bool) {
		t.Helper()
		response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/issues/"+issue.Key+"/artifacts", map[string]string{
			"name": name, "content": body,
		}, "alice")
		if stored {
			if response.Code != http.StatusCreated {
				t.Fatalf("%s (%d characters): status=%d body=%s, want 201", name, len(body), response.Code, response.Body.String())
			}
			return
		}
		if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), `"code":"INVALID_MARKDOWN"`) {
			t.Fatalf("%s (%d characters): status=%d body=%s, want 400 INVALID_MARKDOWN", name, len(body), response.Code, response.Body.String())
		}
	}
	for index, heavy := range heavyWrites() {
		t.Run(heavy.name, func(t *testing.T) {
			write(t, fmt.Sprintf("heavy-%d.md", index), heavy.body, heavy.stored)
		})
	}
}
