//go:build testhooks

package checks_test

import (
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
)

// If this test fails because it is brittle, delete it.
func TestTheReadRouteWritesEachFindingInTheLineOfTheRefusal(t *testing.T) {
	t.Parallel()
	tree := testserver.NewSpecFormTree(t, testserver.TestServerOptions{SpecRoots: "ACME-1", DocumentClock: clocktest.New(time.Now())})
	spec := "# Spec\n\n" +
		apitest.FormRequirement("store-comment", "Dispatch stores each comment. Dispatch indexes each comment. Dispatch shows each comment.") +
		apitest.FormRequirement("keep-record", "Dispatch keeps each record. Dispatch reads each record. Dispatch shows each record.")
	covered := apitest.CreateFormIssue(t, tree.Handler, tree.Root, "Two broken statements", spec)
	outside := apitest.CreateFormIssue(t, tree.Handler, "", "Two broken statements outside the root", spec)

	refused := apitest.RequestFormApproval(t, tree.Handler, covered.PrimaryArtifactID, nil)
	if refused.Code != http.StatusConflict {
		t.Fatalf("the request of the covered spec: status=%d body=%s, want 409", refused.Code, refused.Body.String())
	}
	words, _ := apitest.DecodeBody[map[string]any](t, refused)["refusal"].(string)
	findingLines := strings.Split(words, "\n")[1:]
	if len(findingLines) != 2 {
		t.Fatalf("the refusal %q writes %d finding lines, want 2", words, len(findingLines))
	}

	for _, row := range []struct {
		name, artifactID string
		want             []string
	}{
		{name: "a covered document", artifactID: covered.PrimaryArtifactID, want: append([]string{
			"Dispatch refuses an approval request of spec.md version 1, because 2 texts break the form of The Spec.",
		}, findingLines...)},
		{name: "a document out of scope", artifactID: outside.PrimaryArtifactID, want: findingLines},
	} {
		read := apitest.DispatchRequest(t, tree.Handler, http.MethodGet, "/api/v1/artifacts/"+row.artifactID+"/spec-form", nil, "alice")
		if read.Code != http.StatusOK {
			t.Fatalf("%s: the read route answered %d: %s", row.name, read.Code, read.Body.String())
		}
		var lines []string
		listed, _ := apitest.DecodeBody[map[string]any](t, read)["finding_lines"].([]any)
		for _, line := range listed {
			text, _ := line.(string)
			lines = append(lines, text)
		}
		if !slices.Equal(lines, row.want) {
			t.Errorf("%s: finding_lines = %q, want %q", row.name, lines, row.want)
		}
	}
}
