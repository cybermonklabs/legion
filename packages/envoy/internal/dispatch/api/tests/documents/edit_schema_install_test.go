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
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
)

type schemaInstallEdit struct {
	handler   http.Handler
	documents *docs.Service
	id        string
	versions  int
	updates   func() int
	appended  int
}

func newSchemaInstallEdit(t *testing.T, installs ...int) schemaInstallEdit {
	t.Helper()
	pmdoctest.UseBlockSchema(t, pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+1))
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: time.Hour})
	service := deps.Docs.(*docs.Service)
	issue := apitest.CreateInteractionIssue(t, handler, "SCHEMA", "An install during an edit", ":::callout{#c1}\nInside the callout.\n:::\n\nLast paragraph.\n")
	edit := schemaInstallEdit{handler: handler, documents: service, id: issue.PrimaryArtifactID}
	edit.updates = func() int {
		t.Helper()
		var count int
		if err := database.Pool.QueryRow(context.Background(), `select count(*) from doc_updates where artifact_id = $1`, edit.id).Scan(&count); err != nil {
			t.Fatalf("count the document's updates: %v", err)
		}
		return count
	}
	edit.versions, edit.appended = len(apitest.DocumentVersions(t, handler, edit.id)), edit.updates()
	checks := 0
	service.OnWriteSchemaCheckForTest(func() {
		if checks < len(installs) {
			if err := pmdoc.Install(pmdoctest.CalloutKindCreatableSince(t, installs[checks])); err != nil {
				t.Errorf("install the schema that makes callout's kind creatable from %d: %v", installs[checks], err)
			}
		}
		checks++
	})
	testcleanup.Add(t, func() { service.OnWriteSchemaCheckForTest(nil) })
	return edit
}

var schemaInstallEditOps = []map[string]any{{"op": "replace", "find": "Last paragraph.", "with": "Last paragraph, edited by an agent."}}

// An agent's edit that a block schema install overtakes after it rendered renders the document
// whole once under the installed schema and is taken: one version, in the installed schema's
// spelling.
//
//nolint:paralleltest // it swaps pmdoc's block schema for the whole process and sets an environment variable to claim it (pmdoctest.UseBlockSchema, t.Setenv).
func TestAnEditAnInstallOvertakesIsTakenUnderTheInstalledSchema(t *testing.T) {
	for _, room := range []struct {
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
	} {
		t.Run(room.name, func(t *testing.T) {
			edit := newSchemaInstallEdit(t, 1)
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

// An agent's edit that a second install overtakes while it renders whole under the first answers
// a 503 whose words say to send the same request again, stores no version, appends no update and
// leaves the document as it was; the same request sent again is taken.
//
//nolint:paralleltest // it swaps pmdoc's block schema for the whole process and sets an environment variable to claim it (pmdoctest.UseBlockSchema, t.Setenv).
func TestAnEditTwoInstallsOvertakeAnswersA503ToSendAgain(t *testing.T) {
	edit := newSchemaInstallEdit(t, 1, pmdoc.BuiltSchemaVersion()+1)
	status, code, refusal := testserver.PostEdits(t, edit.handler, edit.id, schemaInstallEditOps)
	if status != http.StatusServiceUnavailable || refusal != docs.ErrSchemaChangedDuringWrite.Error() {
		t.Fatalf("an edit two installs overtook answered %d %s %q, want 503 %q", status, code, refusal, docs.ErrSchemaChangedDuringWrite.Error())
	}
	if after := len(apitest.DocumentVersions(t, edit.handler, edit.id)); after != edit.versions {
		t.Errorf("the refused edit left %d versions, want the %d before it", after, edit.versions)
	}
	if after := edit.updates(); after != edit.appended {
		t.Errorf("the refused edit left %d updates, want the %d before it", after, edit.appended)
	}
	if markdown := testserver.DocumentMarkdown(t, edit.handler, edit.id); strings.Contains(markdown, "edited by an agent") {
		t.Errorf("the refused edit's text is in the document: %q", markdown)
	}
	if status, code, refusal := testserver.PostEdits(t, edit.handler, edit.id, schemaInstallEditOps); status != http.StatusOK {
		t.Fatalf("the same edit sent again answered %d %s %q, want 200", status, code, refusal)
	}
	if after := len(apitest.DocumentVersions(t, edit.handler, edit.id)); after != edit.versions+1 {
		t.Errorf("the edit sent again left %d versions, want %d", after, edit.versions+1)
	}
}
