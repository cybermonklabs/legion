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
// web/src/features/refs/routes.ts), which is the form the page asks the names read for. Where the
// two differ, the read answers a member under a reference the page did not ask for, and the page
// asks again, so both are held to one table: web/src/features/refs/dashboard-reference.test.ts
// walks the same file. A row with a null reference is a page that names nothing in text, which
// neither side writes a reference for.
func TestDashboardReferenceMatchesTheSharedTable(t *testing.T) {
	const server = "https://dispatch.test"

	raw, err := os.ReadFile("testdata/dashboard-references.json")
	if err != nil {
		t.Fatalf("read table: %v", err)
	}
	var rows []struct {
		Href      string  `json:"href"`
		Reference *string `json:"reference"`
	}
	if err := json.Unmarshal(raw, &rows); err != nil {
		t.Fatalf("parse table: %v", err)
	}
	if len(rows) == 0 {
		t.Fatal("the shared dashboard reference table is empty")
	}

	for _, row := range rows {
		t.Run(row.Href, func(t *testing.T) {
			located := ExtractAt(server+row.Href, NewOrigins(server))
			if row.Reference == nil {
				for _, one := range located {
					if got, ok := DashboardReference(one.Ref, server+row.Href); ok {
						t.Errorf("%s writes %q, want no reference", row.Href, got)
					}
				}
				return
			}
			if len(located) != 1 {
				t.Fatalf("%s extracted as %#v, want one reference", row.Href, located)
			}
			got, ok := DashboardReference(located[0].Ref, server+row.Href)
			if !ok || got != *row.Reference {
				t.Errorf("%s writes %q (%t), want %q", row.Href, got, ok, *row.Reference)
			}
		})
	}
}

// A reference written as dispatch:// is asked for as the text writes it, so DashboardReference
// leaves it to the caller.
func TestDashboardReferenceLeavesADispatchReferenceAsWritten(t *testing.T) {
	if got, ok := DashboardReference(Ref{Kind: "issue", IssueKey: "CORE-1", ID: "CORE-1"}, "dispatch://CORE-1/plan"); ok {
		t.Errorf("a dispatch:// reference writes %q, want it left as written", got)
	}
}
