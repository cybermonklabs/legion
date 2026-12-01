package text

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
)

// The Go reader's half of the shared golden table: every dashboard href Dispatch emits has to
// name the same reference here as its dispatch:// form does, so a pasted search link for an
// anchored comment backlinks the comment and not the document it lives beside. The table is
// generated from `DISPATCH_HREF_REFERENCES` in `@legion/contracts`, which
// `packages/contracts/src/dispatch-href.test.ts` holds this file to; the SPA and the agent
// client walk the same rows.
func TestExtractMatchesTheSharedHrefTable(t *testing.T) {
	const server = "https://dispatch.test"

	raw, err := os.ReadFile("testdata/dispatch-href-references.json")
	if err != nil {
		t.Fatalf("read table: %v", err)
	}
	var rows []struct {
		Href string `json:"href"`
		Ref  string `json:"ref"`
	}
	if err := json.Unmarshal(raw, &rows); err != nil {
		t.Fatalf("parse table: %v", err)
	}
	if len(rows) == 0 {
		t.Fatal("the shared href table is empty")
	}

	for _, row := range rows {
		t.Run(row.Href, func(t *testing.T) {
			fromHref := Extract(server+row.Href, NewOrigins(server))
			fromRef := Extract(row.Ref, NewOrigins(server))
			if len(fromRef) != 1 {
				t.Fatalf("%s is not a reference: %#v", row.Ref, fromRef)
			}
			if len(fromHref) != 1 {
				t.Fatalf("%s is not a reference: %#v", row.Href, fromHref)
			}
			if fromRef[0].Kind == "block" && !strings.HasSuffix(row.Ref, blockFragment(fromRef[0])) {
				t.Fatalf("%s parsed as %#v, whose fragment is %s", row.Ref, fromRef[0], blockFragment(fromRef[0]))
			}
			if fromHref[0] != fromRef[0] {
				t.Errorf("%s extracted as %#v, %s as %#v", row.Href, fromHref[0], row.Ref, fromRef[0])
			}
		})
	}
}

func TestExtractRefusesAnIssueDocumentHrefNamingTwoItems(t *testing.T) {
	const server = "https://dispatch.test"
	refs := Extract(server+"/issues/CORE-1/spec?comment=c1&ask=a1", NewOrigins(server))
	if len(refs) != 1 || refs[0].Kind != "url" {
		t.Fatalf("expected a plain URL reference, got %#v", refs)
	}
}

// DashboardReference writes a dashboard URL of the server in the dispatch:// form the dashboard
// builds for the page it opens (buildDispatchReference over referenceRouteFromHref,
// web/src/features/refs/routes.ts), which is the form the page asks the names read for.
func TestDashboardReferenceWritesTheDashboardsForm(t *testing.T) {
	const server = "https://dispatch.test"
	for _, row := range []struct{ href, want string }{
		{"/issues/CORE-1", "dispatch://CORE-1"},
		{"/issues/CORE-1/verification", "dispatch://CORE-1"},
		{"/issues/CORE-1/spec", "dispatch://CORE-1/spec"},
		{"/issues/CORE-1/spec?v=3", "dispatch://CORE-1/artifact/spec@v3"},
		{"/issues/CORE-1/spec#b-ship-it", "dispatch://CORE-1/spec#b-ship-it"},
		{"/issues/CORE-1/artifacts/notes-md", "dispatch://CORE-1/artifact/notes-md"},
		{"/issues/CORE-1/artifact/notes-md?v=2", "dispatch://CORE-1/artifact/notes-md@v2"},
		{"/issues/CORE-1/decisions?v=2", "dispatch://CORE-1/artifact/decisions-md"},
		{"/issues/CORE-1/spec?comment=c1", "dispatch://CORE-1/comment/c1"},
		{"/issues/CORE-1/comments/c1#b-b2", "dispatch://CORE-1/comment/c1#b-b2"},
		{"/projects/CORE/documents/rollout-md", "dispatch://CORE/artifact/rollout-md"},
		{"/projects/CORE/documents/rollout-md?version=4", "dispatch://CORE/artifact/rollout-md@v4"},
		{"/projects/CORE/documents/rollout-md?version=4&ask=a1", "dispatch://CORE/artifact/rollout-md@v4/ask/a1"},
	} {
		located := ExtractAt(server+row.href, NewOrigins(server))
		if len(located) != 1 {
			t.Fatalf("%s extracted as %#v, want one reference", row.href, located)
		}
		got, ok := DashboardReference(located[0].Ref, server+row.href)
		if !ok || got != row.want {
			t.Errorf("%s writes %q (%t), want %q", row.href, got, ok, row.want)
		}
	}
	if got, ok := DashboardReference(Ref{Kind: "issue", IssueKey: "CORE-1", ID: "CORE-1"}, "dispatch://CORE-1/plan"); ok {
		t.Errorf("a dispatch:// reference writes %q, want it left as written", got)
	}
}
