//go:build testhooks

package documents_test

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc/pmdoctest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
)

type schemaInstallEdit struct {
	handler   http.Handler
	database  *store.Store
	documents *docs.Service
	id        string
	versions  int
	checks    *int
}

func newSchemaInstallEdit(t *testing.T, installs ...pmdoc.BlockSchema) schemaInstallEdit {
	t.Helper()
	pmdoctest.UseBlockSchema(t, pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+1))
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: time.Hour})
	service := deps.Docs.(*docs.Service)
	issue := apitest.CreateInteractionIssue(t, handler, "SCHEMA", "An install during an edit", ":::callout{#c1}\nInside the callout.\n:::\n\nLast paragraph.\n")
	checks := 0
	edit := schemaInstallEdit{
		handler: handler, database: database, documents: service, id: issue.PrimaryArtifactID,
		versions: len(apitest.DocumentVersions(t, handler, issue.PrimaryArtifactID)), checks: &checks,
	}
	service.OnWriteSchemaCheckForTest(func() {
		if checks < len(installs) {
			if err := pmdoc.Install(installs[checks]); err != nil {
				t.Errorf("install schema %d during the edit: %v", checks+1, err)
			}
		}
		checks++
	})
	testcleanup.Add(t, func() { service.OnWriteSchemaCheckForTest(nil) })
	return edit
}

var schemaInstallEditOps = []map[string]any{{"op": "replace", "find": "Last paragraph.", "with": "Last paragraph, edited by an agent."}}

var schemaInstallRooms = []struct {
	name string
	set  func(edit schemaInstallEdit) error
}{
	{"of an open document", func(edit schemaInstallEdit) error {
		release, err := edit.documents.HoldRoomReadForTest(context.Background(), edit.id)
		if err == nil {
			release()
		}
		return err
	}},
	{"of a closed document", func(edit schemaInstallEdit) error {
		return edit.documents.Evict(context.Background(), edit.id)
	}},
}

// An agent's edit that a block schema install overtakes after it rendered renders the document
// whole once under the installed schema and is taken: one version, in the installed schema's
// spelling.
//
//nolint:paralleltest // it swaps pmdoc's block schema for the whole process and sets an environment variable to claim it (pmdoctest.UseBlockSchema, t.Setenv).
func TestAnEditAnInstallOvertakesIsTakenUnderTheInstalledSchema(t *testing.T) {
	for _, room := range schemaInstallRooms {
		t.Run(room.name, func(t *testing.T) {
			edit := newSchemaInstallEdit(t, pmdoctest.CalloutKindCreatableSince(t, 1))
			if err := room.set(edit); err != nil {
				t.Fatal(err)
			}
			if status, code, refusal := testserver.PostEdits(t, edit.handler, edit.id, schemaInstallEditOps); status != http.StatusOK {
				t.Fatalf("an edit an install overtook answered %d %s %q, want 200", status, code, refusal)
			}
			if markdown := testserver.DocumentMarkdown(t, edit.handler, edit.id); strings.Count(markdown, "edited by an agent") != 1 || !strings.Contains(markdown, `kind="note"`) {
				t.Errorf("after the edit the document is %q, want the edit once, in the installed schema's spelling", markdown)
			}
			if after := len(apitest.DocumentVersions(t, edit.handler, edit.id)); after != edit.versions+1 {
				t.Errorf("the edit left %d versions, want %d", after, edit.versions+1)
			}
		})
	}
}

// An agent's edit that two installs overtake runs a third time and is taken: one version, with
// the edit once, in the spelling of the schema the second install serves.
//
//nolint:paralleltest // it swaps pmdoc's block schema for the whole process and sets an environment variable to claim it (pmdoctest.UseBlockSchema, t.Setenv).
func TestAnEditTwoInstallsOvertakeIsTakenUnderTheSecondInstalledSchema(t *testing.T) {
	for _, room := range schemaInstallRooms {
		t.Run(room.name, func(t *testing.T) {
			edit := newSchemaInstallEdit(t, pmdoctest.CalloutKindDefault(t, 1, "note"), pmdoctest.CalloutKindDefault(t, 1, "warning"))
			if err := room.set(edit); err != nil {
				t.Fatal(err)
			}
			if status, code, refusal := testserver.PostEdits(t, edit.handler, edit.id, schemaInstallEditOps); status != http.StatusOK {
				t.Fatalf("an edit two installs overtook answered %d %s %q, want 200", status, code, refusal)
			}
			if *edit.checks < 3 {
				t.Fatalf("the edit ran %d schema checks, want a third run after its second install", *edit.checks)
			}
			if after := len(apitest.DocumentVersions(t, edit.handler, edit.id)); after != edit.versions+1 {
				t.Errorf("the edit left %d versions, want %d", after, edit.versions+1)
			}
			read := testserver.DocumentMarkdown(t, edit.handler, edit.id)
			stored := apitest.LatestVersionText(t, edit.database, edit.id)
			if stored != read || strings.Count(stored, "edited by an agent") != 1 || !strings.Contains(stored, `kind="warning"`) {
				t.Errorf("after the edit the newest version is %q and a read answers %q, want both to hold the edit once in the second installed schema's spelling", stored, read)
			}
		})
	}
}
