//go:build testhooks

package checks_test

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest"
)

//nolint:paralleltest // it installs a process-wide block schema.
func TestANodeStateJudgmentCannotCommitAfterItsBlockBecomesWaiting(t *testing.T) {
	waiting := pmdoctest.BothWaitingSchema("poll")
	pmdoctest.UseBlockSchema(t, pmdoctest.WaitingCopySchema("poll"))
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: time.Hour})
	issue := apitest.CreateInteractionIssue(t, handler, "SCHEMA", "A block becomes waiting", ":::ask{#q-state urgency=\"med\" multiple=\"false\"}\nShould it stay live?\n:::\n")
	address := "dispatch://" + issue.Key + "/spec#b-q-state"
	before := testserver.StoredStateOf(t, database, address)
	ties := apitest.StateTupleCount(t, database)
	events := apitest.LastEventID(t, database)
	checks := apitest.InstallAtDirectCommit(t, waiting)
	response := apitest.WriteStateAs(t, handler, issue.Key, address, graphstore.StateProposed, "alice")
	if code, _ := testserver.RefusalOf(t, response); response.Code != http.StatusConflict || code != "ASK_HOLDS_STATE" {
		t.Fatalf("state response=%d %s, want 409 ASK_HOLDS_STATE", response.Code, response.Body.String())
	}
	if got := checks.Load(); got != 1 || !pmdoc.TypeWaitsOnPerson("ask") {
		t.Fatalf("commit checks=%d waiting ask=%t, want the installed schema's second judgment", got, pmdoc.TypeWaitsOnPerson("ask"))
	}
	if after := testserver.StoredStateOf(t, database, address); after != before {
		t.Fatalf("the refused state changed the node from %+v to %+v", before, after)
	}
	if after := apitest.StateTupleCount(t, database); after != ties {
		t.Fatalf("the refused state appended %d state tuples", after-ties)
	}
	if after := apitest.LastEventID(t, database); after != events {
		t.Fatalf("the refused state appended an event after %d: %d", events, after)
	}
}

// Each kind of Keep that two installs overtake stores what the same Keep made after both
// installs stores.
//
//nolint:paralleltest // it installs a process-wide block schema.
func TestDecisionKeepKindsTwoInstallsOvertakeStoreOneKeep(t *testing.T) {
	type kept struct{ status, keeps, ties, events int }
	keep := func(t *testing.T, route, kind string, installs ...pmdoc.BlockSchema) (kept, int32) {
		t.Helper()
		handler, database, deps, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Settle: time.Hour})
		issue := apitest.CreateInteractionIssue(t, handler, "SCHEMA", "Keep under one schema", "Plain spec.")
		var document, block, digest string
		if kind == "node" {
			upload := apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "choices.md", apitest.KeptDocument)
			document, block = upload.Artifact.ID, "d1"
			artifact, err := api.ServerLoadArtifactForTest(served, context.Background(), database.Pool, document)
			if err != nil {
				t.Fatal(err)
			}
			decision, found, err := api.ServerReadDecisionNodeForTest(served, context.Background(), database.Pool, model.Actor{Kind: "user", ID: "alice"}, artifact, block)
			if err != nil || !found {
				t.Fatalf("read decision: found=%t error=%v", found, err)
			}
			digest = decision.TextSHA256
		} else {
			document = apitest.SeedDecisionsDocument(t, database, deps.Docs.(*docs.Service), issue.Key, "# Decisions\n\n## A stable choice\n\nKeep this choice.\n")
			block = testserver.BlockIDsByText(t, handler, document)["## A stable choice"]
			heading, found, err := deps.Docs.DecisionHeading(context.Background(), database.Pool, document, block)
			if err != nil || !found {
				t.Fatalf("read heading: found=%t error=%v", found, err)
			}
			digest = heading.TextSHA256
		}
		checks := apitest.InstallAtDirectCommit(t, installs...)
		method, path, _ := strings.Cut(strings.NewReplacer("{id}", document, "{key}", issue.Key, "{block_id}", block).Replace(route), " ")
		response := apitest.DispatchRequest(t, handler, method, path, map[string]any{"state": "kept", "text_sha256": digest}, "alice")
		stored := kept{status: response.Code}
		if err := database.Pool.QueryRow(context.Background(), `select
			(select count(*) from decision_keeps where artifact_id = $1),
			(select count(*) from graph_tuples where kind = 'kept_by'),
			(select count(*) from events where type = 'decision.kept')`, document).Scan(&stored.keeps, &stored.ties, &stored.events); err != nil {
			t.Fatal(err)
		}
		return stored, checks.Load()
	}
	for _, row := range []struct{ route, kind string }{
		{"POST /api/v1/artifacts/{id}/blocks/{block_id}/keep", "node"},
		{"POST /api/v1/artifacts/{id}/blocks/{block_id}/keep", "heading"},
		{"PUT /api/v2/artifacts/{id}/decisions/{block_id}/state", "node"},
		{"PUT /api/v2/artifacts/{id}/decisions/{block_id}/state", "heading"},
		{"PUT /api/v2/issues/{key}/decisions/{block_id}/state", "node"},
		{"PUT /api/v2/issues/{key}/decisions/{block_id}/state", "heading"},
	} {
		kind := row.kind
		t.Run(row.route+"/"+kind, func(t *testing.T) {
			pmdoctest.UseBlockSchema(t, pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+1))
			overtaken, checks := keep(t, row.route, kind, pmdoctest.CalloutKindCreatableSince(t, 1), pmdoctest.CalloutKindCreatableSince(t, 2))
			if checks < 3 {
				t.Fatalf("%s Keep reached %d commit checks, want a third attempt after its second install", kind, checks)
			}
			undisturbed, _ := keep(t, row.route, kind)
			if undisturbed.status != http.StatusOK || undisturbed.keeps != 1 || undisturbed.events != 1 {
				t.Fatalf("%s Keep after the installs stored %+v, want 200 with one Keep and one event", kind, undisturbed)
			}
			if overtaken != undisturbed {
				t.Fatalf("%s Keep two installs overtook stored %+v, want what the Keep after them stores, %+v", kind, overtaken, undisturbed)
			}
		})
	}
}

//nolint:paralleltest // it installs a process-wide block schema.
func TestAResultTwoInstallsOvertakeIsStoredOnce(t *testing.T) {
	pmdoctest.UseBlockSchema(t, pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+1))
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: time.Hour})
	issue := apitest.CreateInteractionIssue(t, handler, "SCHEMA", "Result under one schema", "Plain spec.")
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", siblingChecks)
	checks := apitest.InstallAtDirectCommit(t, pmdoctest.CalloutKindCreatableSince(t, 1), pmdoctest.CalloutKindCreatableSince(t, 2))
	body := apitest.ResultBody("dispatch://"+issue.Key+"/artifact/verification-md#b-k1", "pass", apitest.HeadCommit, nil)
	body["role"] = ""
	response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/results", body, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("result=%d %s, want 201", response.Code, response.Body.String())
	}
	if got := checks.Load(); got < 3 {
		t.Fatalf("the result reached %d commit checks, want a third attempt after its second install", got)
	}
	var results, events int
	if err := database.Pool.QueryRow(context.Background(), `select
		(select count(*) from check_results where issue_key = $1),
		(select count(*) from events where issue_key = $1 and type = 'result.recorded')`, issue.Key).Scan(&results, &events); err != nil {
		t.Fatal(err)
	}
	if results != 1 || events != 1 {
		t.Fatalf("the result stored %d rows and %d events, want one of each", results, events)
	}
	read := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue.Key+"/results", nil, "alice")
	if read.Code != http.StatusOK {
		t.Fatalf("results read=%d %s", read.Code, read.Body.String())
	}
	shown := 0
	for _, check := range apitest.DecodeBody[struct {
		Checks []displaymodel.CheckBlock `json:"checks"`
	}](t, read).Checks {
		shown += len(check.Results)
	}
	if shown != 1 {
		t.Fatalf("the public results show %d results, want the one recorded", shown)
	}
}

//nolint:paralleltest // it installs a process-wide block schema.
func TestDirectNodeStateRoutesTwoInstallsOvertakeStateTheNodeOnce(t *testing.T) {
	for _, route := range []string{"state", "settle"} {
		t.Run(route, func(t *testing.T) {
			pmdoctest.UseBlockSchema(t, pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+1))
			rig := testserver.NewReasoningRigOn(t, testserver.TestServerOptions{Settle: time.Hour})
			if route == "settle" {
				rig.WriteState(rig.Requirement, graphstore.StateProposed)
			}
			before := testserver.StoredStateOf(t, rig.Database, rig.Requirement)
			var input any
			wantState := graphstore.StateSettled
			if route == "state" {
				input = map[string]any{"state": graphstore.StateProposed}
				wantState = graphstore.StateProposed
			}
			checks := apitest.InstallAtDirectCommit(t, pmdoctest.CalloutKindCreatableSince(t, 1), pmdoctest.CalloutKindCreatableSince(t, 2))
			response := apitest.DispatchRequest(t, rig.Handler, http.MethodPost, apitest.StatePath(rig.Issue, rig.Requirement, route), input, "alice")
			if response.Code != http.StatusOK {
				t.Fatalf("%s response=%d %s, want 200", route, response.Code, response.Body.String())
			}
			if got := checks.Load(); got != 3 {
				t.Fatalf("%s reached %d commit checks, want one for each of three attempts", route, got)
			}
			if after := testserver.StoredStateOf(t, rig.Database, rig.Requirement); after.State != wantState || after.Tuples != before.Tuples+1 {
				t.Fatalf("%s stored %+v, want %s with one new tuple after %+v", route, after, wantState, before)
			}
		})
	}
}
