//go:build testhooks

package asks_test

import (
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
)

func TestTheEditRouteCountsNoQuoteMatchThatSpansBlocks(t *testing.T) {
	t.Parallel()
	const lists = "- The first check passes (the gate on v46).\n- The errors are read last.\n"
	const version50 = "Release plan for the gate.\n\n" +
		"The release waits on its check (the gate on v46). The workflows run after it.\n\n" +
		lists + "\nNothing ships before (the gate on v46).\n"
	const version51 = "Release plan for the gate.\n\n" +
		"The release waits on its check (the gate on v46). After it, the workflows run.\n\n" +
		lists + "\nNothing ships before (the gate on v46).\n"
	handler := testserver.NewTestHandler(t)
	at50 := apitest.CreateInteractionIssue(t, handler, "PLANA", "Version 50", version50)
	at51 := apitest.CreateInteractionIssue(t, handler, "PLANB", "Version 51", version51)
	replace := func(find string) []map[string]any {
		return []map[string]any{{"op": "replace", "find": find, "with": find}}
	}
	for _, test := range []struct {
		name, artifact string
		ops            []map[string]any
		status         int
		code           string
	}{
		{"the control at version 50", at50.PrimaryArtifactID, replace("(the gate on v46)."), http.StatusConflict, "TARGET_AMBIGUOUS"},
		{"the control at version 51", at51.PrimaryArtifactID, replace("(the gate on v46)."), http.StatusConflict, "TARGET_AMBIGUOUS"},
		{"a quote whose one match spans the list at version 51", at51.PrimaryArtifactID, replace("v46). The"), http.StatusBadRequest, "TARGET_SPANS_BLOCKS"},
		{"a longer quote that spans the list at version 51", at51.PrimaryArtifactID, replace("v46). The errors"), http.StatusBadRequest, "TARGET_SPANS_BLOCKS"},
	} {
		t.Run(test.name, func(t *testing.T) {
			status, code, refusal := testserver.PostEdits(t, handler, test.artifact, test.ops)
			if status != test.status || code != test.code {
				t.Fatalf("status=%d code=%q error=%q, want %d %s", status, code, refusal, test.status, test.code)
			}
		})
	}
	if status, code, refusal := testserver.PostEdits(t, handler, at50.PrimaryArtifactID, []map[string]any{
		{"op": "replace", "find": "v46). The", "with": "v46). Then the"},
	}); status != http.StatusOK {
		t.Fatalf("replace of v46). The at version 50: status=%d code=%q error=%q, want 200", status, code, refusal)
	}
	want := "Release plan for the gate.\n\n" +
		"The release waits on its check (the gate on v46). Then the workflows run after it.\n\n" +
		lists + "\nNothing ships before (the gate on v46).\n"
	if after := testserver.DocumentMarkdown(t, handler, at50.PrimaryArtifactID); after != want {
		t.Fatalf("version 50 after the replace = %q, want %q", after, want)
	}
	if after := testserver.DocumentMarkdown(t, handler, at51.PrimaryArtifactID); after != version51 {
		t.Fatalf("version 51 after its refused edits = %q, want it unchanged", after)
	}
}
