//go:build testhooks

package rest_test

import (
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

const capabilityMissingID = "c0ffee00-0000-4000-8000-0000000000ff"

func requirePairedWithCall(t *testing.T, what string, step apitest.CapabilityStepForTest, call apitest.CallResult) {
	t.Helper()
	switch step.Verdict {
	case "allowed":
		if call.Status < http.StatusOK || call.Status >= http.StatusMultipleChoices {
			t.Errorf("%s: the step is allowed, and its call answered %d %s", what, call.Status, call.Body)
		}
	case "denied":
		if call.Status < http.StatusBadRequest || call.Status >= http.StatusInternalServerError || call.Code != step.Code {
			t.Errorf("%s: the step is denied %s, and its call answered %d %s", what, step.Code, call.Status, call.Body)
		}
	default:
		t.Errorf("%s: the step is %s (%s %s), want a verdict its call decides: %+v", what, step.Verdict, step.Reason, step.Code, step)
	}
}

func titleUpdate(issue, title string) (map[string]string, map[string]any) {
	return map[string]string{"issue": issue}, map[string]any{"title": title}
}

func callArguments(targets map[string]string, policy map[string]any) map[string]any {
	arguments := map[string]any{}
	for name, value := range targets {
		arguments[name] = value
	}
	for name, value := range policy {
		arguments[name] = value
	}
	return arguments
}

func prepareCapabilityCloseTrace(t *testing.T, rig capabilityMatrixRig, row unsettledCloseRow) {
	t.Helper()
	var sequences []int
	for _, twin := range []*testserver.BrokerTokenRig{rig.Check, rig.Call} {
		read := twin.Serve(rig.class.Request(t, http.MethodGet, "/api/v1/issues/"+row.issue, nil))
		apitest.RequireTaken(t, "read the close trace's issue", read, http.StatusOK)
		issue := apitest.DecodeBody[model.Issue](t, read)
		if issue.ClosedAt != nil || issue.Status == "done" {
			t.Fatalf("%s: %s is already closed", row.name, row.issue)
		}
		if asks := apitest.CountRows(t, twin.Database, `select count(*) from asks where issue_key = $1`, row.issue); asks != 0 {
			t.Fatalf("%s: %s already holds %d asks, want none before settlement", row.name, row.issue, asks)
		}
		if parent, named := row.body["parent"].(string); named {
			response := twin.Serve(rig.class.Request(t, http.MethodGet, "/api/v1/issues/"+parent, nil))
			apitest.RequireTaken(t, "read the close trace's proposed parent", response, http.StatusOK)
			proposed := apitest.DecodeBody[model.Issue](t, response)
			switch row.refusal {
			case "PARENT_TOO_DEEP":
				var depth int
				if err := twin.Database.Pool.QueryRow(t.Context(), `
					with recursive above as (
						select key, parent_key, 0 as depth from issues where key = $1
						union all
						select i.key, i.parent_key, a.depth + 1 from issues i join above a on i.key = a.parent_key
					)
					select max(depth) from above
				`, parent).Scan(&depth); err != nil || depth != core.ParentDepthCapForTest {
					t.Fatalf("%s: the proposed parent is at depth %d (%v), want %d", row.name, depth, err, core.ParentDepthCapForTest)
				}
			case "ISSUE_CYCLE":
				if proposed.Parent == nil || *proposed.Parent != row.issue {
					t.Fatalf("%s: %s is not a child of %s", row.name, parent, row.issue)
				}
			}
		}
		if row.edit != "" {
			apitest.WriteBrowserDocument(t, twin.Deps.Docs.(*docs.Service), issue.PrimaryArtifactID, row.edit)
			testwait.Until(t, "the close trace's pending settlement", func() (bool, bool) {
				var pending bool
				if err := twin.Database.Pool.QueryRow(t.Context(), `
					select exists (select from doc_settlements_pending p join artifacts a on a.id = p.artifact_id where a.issue_key = $1)
				`, row.issue).Scan(&pending); err != nil {
					t.Fatalf("%s: read the pending settlement: %v", row.name, err)
				}
				return pending, pending
			})
		}
		owed, err := docs.IssueOwesSettlement(t.Context(), twin.Database.Pool, row.issue)
		if err != nil || owed != (row.edit != "") {
			t.Fatalf("%s: %s owes settlement %t (%v), want %t", row.name, row.issue, owed, err, row.edit != "")
		}
		read = twin.Serve(rig.class.Request(t, http.MethodGet, "/api/v1/issues/"+row.issue, nil))
		apitest.RequireTaken(t, "read the close trace's sequence", read, http.StatusOK)
		sequences = append(sequences, apitest.DecodeBody[model.Issue](t, read).LastSeq)
	}
	if sequences[0] != sequences[1] {
		t.Fatalf("%s: the check's issue is at sequence %d and the call's at %d, want one", row.name, sequences[0], sequences[1])
	}
	if row.ahead != nil {
		row.body["expected_sequence"] = sequences[0] + *row.ahead
	}
}
