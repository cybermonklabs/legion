//go:build testhooks

package checks_test

import (
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

// checkProvedElsewhere holds the check c1 of a document that everybody reads. The check's one result stands on an issue
// of the project that MakePrivate hides from bob.
type checkProvedElsewhere struct {
	*testserver.PrivateProjectRig
	issue, document, result string
}

func proveACheckElsewhere(t *testing.T, options testserver.TestServerOptions) checkProvedElsewhere {
	t.Helper()
	rig := testserver.NewPrivateProjectRig(t, options)
	issue := rig.Issue(t, apitest.BrokerTestProject, "The issue of the check", nil)
	document := apitest.UploadDocument(t, rig.Handler, "/api/v1/issues/"+issue, "verification.md", apitest.CiCheckBlock("c1", apitest.CiCheckOrdinary)).Artifact.ID
	elsewhere := rig.Issue(t, apitest.PrivateTestProject, "The issue of the result", map[string]any{"parent": issue})
	recorded := rig.AsPerson(t, http.MethodPost, "/api/v1/issues/"+elsewhere+"/results", map[string]any{
		"check": "c1", "verdict": "pass", "commit": apitest.HeadCommit, "negative_control": "Broke what the check proves and the run failed.",
	})
	apitest.RequireTaken(t, "record the result on "+elsewhere, recorded, http.StatusCreated)
	apitest.CloseIssue(t, rig.Handler, elsewhere)
	return checkProvedElsewhere{PrivateProjectRig: rig, issue: issue, document: document,
		result: apitest.DecodeBody[apitest.RecordedResult](t, recorded).Result.ID}
}

func (c checkProvedElsewhere) hideTheResult(t *testing.T) {
	t.Helper()
	c.MakePrivate(t)
	var role string
	var sees bool
	if err := c.Served.Deps.Store.Pool.QueryRow(store.WithViewer(t.Context(), store.Viewer{Person: "bob", Open: true, Sees: []string{apitest.BrokerTestProject}}),
		`select current_user::text, exists (select from check_results where id = $1)`, c.result).Scan(&role, &sees); err != nil {
		t.Fatalf("read whether bob sees the result: %v", err)
	}
	if role != store.RequestRole || sees {
		t.Fatalf("bob as %s sees the result: %t, want %s and false", role, sees, store.RequestRole)
	}
}

// TestACICheckOnACheckHoldingAHiddenResultIsRefused: docs asks as store.OwnerJudgesChecks whether the check holds a
// result, so a writer who does not see the result is refused in the words of one who does.
func TestACICheckOnACheckHoldingAHiddenResultIsRefused(t *testing.T) {
	t.Parallel()
	proved := proveACheckElsewhere(t, testserver.TestServerOptions{})
	refuse := func(stage string) {
		t.Helper()
		before := testserver.DocumentMarkdown(t, proved.Handler, proved.document)
		versions := len(apitest.DocumentVersions(t, proved.Handler, proved.document))
		response := apitest.DispatchRequest(t, proved.Handler, http.MethodPost, "/api/v1/artifacts/"+proved.document+"/edits", map[string]any{
			"ops": []map[string]any{{"op": "retype", "block": "c1", "type": "check",
				"attributes": map[string]any{"negative_control": apitest.CiCheckNegativeControl, "ci_check": apitest.CiCheckRun}}},
		}, "bob")
		if text := response.Body.String(); strings.Contains(text, proved.result) || strings.Contains(text, apitest.PrivateTestProject) {
			t.Errorf("%s: the refusal names the result or its project: %s", stage, text)
		}
		apitest.ExpectRefusal(t, stage, response, http.StatusBadRequest, "INVALID_CI_CHECK", ciCheckRefusal("c1", ciCheckRecordedRule))
		if after := testserver.DocumentMarkdown(t, proved.Handler, proved.document); after != before {
			t.Errorf("%s: the document after the refusal = %q, want %q", stage, after, before)
		}
		if after := len(apitest.DocumentVersions(t, proved.Handler, proved.document)); after != versions {
			t.Errorf("%s: the document has %d versions after the refusal, want %d", stage, after, versions)
		}
	}
	refuse("a ci_check while nothing is private")
	proved.hideTheResult(t)
	refuse("a ci_check once the result is hidden")
}

// TestACloseTakesTheCICheckOffACheckHoldingAHiddenResult: a browser wrote the ci_check, and somebody who does not see
// the result closes the issue before the document settles. The close judges the check as store.OwnerJudgesChecks, so it
// stores the text without the ci_check, as it does while nothing is private.
func TestACloseTakesTheCICheckOffACheckHoldingAHiddenResult(t *testing.T) {
	t.Parallel()
	for _, private := range []bool{false, true} {
		t.Run(fmt.Sprintf("private=%t", private), func(t *testing.T) {
			t.Parallel()
			proved := proveACheckElsewhere(t, testserver.TestServerOptions{Settle: time.Hour, BrowserPeers: true})
			documents := proved.Deps.Docs.(*docs.Service)
			apitest.SettleIssue(t, documents, proved.issue)
			if private {
				proved.hideTheResult(t)
			}
			versions := apitest.DocumentVersions(t, proved.Handler, proved.document)
			apitest.WriteBrowserDocument(t, documents, proved.document, apitest.CiCheckBlock("c1", apitest.CiCheckKept)+"\nLater.\n")
			testwait.Until(t, "the browser's edit to owe a settlement", func() (bool, bool) {
				owed := apitest.DocumentOwesSettlement(t, proved.Database, proved.document)
				return owed, owed
			})
			closed := apitest.DispatchRequest(t, proved.Handler, http.MethodPut, apitest.IssueStatePath(proved.issue),
				map[string]any{"state": "done", "reason": "The work is finished."}, "bob")
			apitest.RequireTaken(t, "close the issue", closed, http.StatusOK)

			var number int
			var saved string
			if err := proved.Database.Pool.QueryRow(t.Context(), `
				select number, markdown from artifact_versions where artifact_id = $1 order by number desc limit 1
			`, proved.document).Scan(&number, &saved); err != nil {
				t.Fatalf("read the document's latest version: %v", err)
			}
			if number != len(versions)+1 || strings.Contains(saved, "ci_check=") || !strings.Contains(saved, ":::check{#c1 ") || !strings.Contains(saved, "Later.") {
				t.Errorf("the close stored version %d holding %q, want version %d with c1 and without its ci_check", number, saved, len(versions)+1)
			}
			want := []ciCheckRefusalEvent{{BlockID: "c1", Reason: ciCheckRecordedRule, BlockType: "check"}}
			if got := ciCheckRefusalEvents(t, proved.Handler, proved.issue); !reflect.DeepEqual(got, want) {
				t.Errorf("block.invalid events = %+v, want %+v", got, want)
			}
		})
	}
}
