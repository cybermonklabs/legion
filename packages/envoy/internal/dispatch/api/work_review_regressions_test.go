package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/engineevent"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
)

func TestEngineRoutesRejectInvalidContractBeforeWriting(t *testing.T) {
	t.Parallel()
	rig, caller, key, revision := newWorkLedgerRig(t)
	rig.broker.Says("daemon", liveDaemonTokenOf(caller.jkt, "WORK"))
	path := "/api/v2/issues/" + key
	for _, row := range []struct {
		name, method, path, holder string
		body                       map[string]any
		want                       int
	}{
		{"invented delivery kind", "PUT", "/work-record/delivery-set", "architect", deliverySetWire(revision, "Implementation"), 400},
		{"wrong cause for a running fact", "POST", "/session-facts", "daemon", sessionFactWire(revision, "first_turn"), 400},
		{"valid running fact", "POST", "/session-facts", "daemon", sessionFactWire(revision, "running"), 200},
	} {
		t.Run(row.name, func(t *testing.T) {
			response := rig.serve(caller.presenting(t, row.method, path+row.path, row.holder, row.body))
			if response.Code != row.want {
				t.Fatalf("HTTP %d: %s; want %d", response.Code, response.Body, row.want)
			}
			if row.want != 200 {
				var stored bool
				if err := rig.database.Pool.QueryRow(t.Context(), `select exists(select 1 from engine_requests where request_id=$1)`, row.body["request_id"]).Scan(&stored); err != nil || stored {
					t.Fatalf("invalid body reached the ledger: %t (%v)", stored, err)
				}
			}
		})
	}
}

func deliverySetWire(revision int64, delivers string) map[string]any {
	return map[string]any{"request_id": uuid.NewString(), "run_epoch": 1, "mode_epoch": 1, "expected_revision": revision,
		"authority_epoch": 1, "expected_record_revision": 0, "verification_version": 1, "delivers": delivers, "pull_requests": []any{}}
}

func sessionFactWire(revision int64, cause string) map[string]any {
	return map[string]any{"request_id": uuid.NewString(), "run_epoch": 1, "mode_epoch": 1, "expected_revision": revision,
		"authority_epoch": nil, "session_attempt": uuid.NewString(), "request_id_of_session": nil, "role": "architect", "state": "running",
		"cause": cause, "session_id": "architect", "agent_key": "work-architect", "obligation": nil}
}

func TestProtectedMergeDeliversWhetherBindingArrivesBeforeOrAfterIt(t *testing.T) {
	t.Parallel()
	for _, bindFirst := range []bool{true, false} {
		t.Run(map[bool]string{true: "bind-then-merge", false: "merge-then-bind"}[bindFirst], func(t *testing.T) {
			t.Parallel()
			rig, caller, key, revision := newWorkLedgerRig(t)
			ctx := t.Context()
			verification := uploadDocument(t, rig.handler, "/api/v1/issues/"+key, "verification.md", "The delivery is the protected merge.\n")
			approveVersion(t, rig.handler, verification.Artifact.ID, "alice", verification.Version.Number)
			if _, err := rig.database.Pool.Exec(ctx, `update projects set default_repo='acme/widgets' where key='WORK'; insert into repository_protected_bases(repo,base_ref,source) values ('acme/widgets','main','explicit')`); err != nil {
				t.Fatal(err)
			}
			bind := func() {
				t.Helper()
				set := deliverySetWire(revision, "repository")
				set["verification_version"] = verification.Version.Number
				set["pull_requests"] = []engineevent.EngineDeliveryPullRequest{{Repo: "acme/widgets", Number: 31, TaskID: "ship", CarrierIssue: key}}
				response := rig.serve(caller.presenting(t, http.MethodPut, "/api/v2/issues/"+key+"/work-record/delivery-set", "architect", set))
				requireTaken(t, "bind the merged PR", response, http.StatusOK)
			}
			if bindFirst {
				bind()
			}
			if err := delivery.UpsertPullRequestHead(ctx, rig.database.Pool, rig.deps.Events, delivery.PullRequestHead{
				Repo: "acme/widgets", Number: 31, HeadSHA: strings.Repeat("a", 40), BaseRef: "main", State: "merged", IssueKey: &key,
				AttributionSource: "branch", AttributionComplete: true, MergeCommitSHA: strings.Repeat("b", 40),
			}); err != nil {
				t.Fatal(err)
			}
			if !bindFirst {
				bind()
			}
			var holds bool
			var published bool
			if err := rig.database.Pool.QueryRow(ctx, `select holds, exists (select from events
			    where issue_key=$1 and type='issue.close_basis' and engine_payload->'payload'->>'holds'='true')
			    from issue_close_basis where issue_key=$1`, key).Scan(&holds, &published); err != nil || !holds || !published {
				t.Fatalf("committed delivery did not publish a holding basis before close: holds=%t published=%t (%v)", holds, published, err)
			}
			body := workLedgerBody(revision)
			body["expected_record_revision"] = 1
			body["actions"] = []engineevent.EngineCloseAction{{ActionID: uuid.NewString(), Kind: "close", Result: "verified", TargetIssue: key}}
			response := rig.serve(caller.presenting(t, http.MethodPost, "/api/v2/issues/"+key+"/work-record/decisions", "architect", body))
			var answer engineevent.EngineHTTPAnswer
			if err := json.Unmarshal(response.Body.Bytes(), &answer); err != nil || answer.Answer != "committed" {
				t.Fatalf("verified close after binding and protected merge: HTTP %d %s", response.Code, response.Body)
			}
		})
	}
}

func TestDeliverySetRetainsItsRevisionAndInvalidatesOnlyForARequestedMember(t *testing.T) {
	t.Parallel()
	rig, caller, key, revision := newWorkLedgerRig(t)
	if _, err := rig.database.Pool.Exec(t.Context(), `update projects set default_repo='acme/widgets' where key='WORK'`); err != nil {
		t.Fatal(err)
	}
	path := "/api/v2/issues/" + key + "/work-record"
	set := deliverySetWire(revision, "repository")
	set["pull_requests"] = []engineevent.EngineDeliveryPullRequest{{Repo: "acme/widgets", Number: 31, TaskID: "ship", CarrierIssue: key}}
	requireTaken(t, "bind delivery set", rig.serve(caller.presenting(t, http.MethodPut, path+"/delivery-set", "architect", set)), http.StatusOK)
	decide := func(current int, task, role string) {
		t.Helper()
		body := workLedgerBody(revision)
		body["expected_record_revision"] = current
		body["actions"] = []any{map[string]any{
			"action_id": uuid.NewString(), "kind": "session_request", "task_id": task,
			"role": role, "model": nil, "work_label": "Continue work", "agent_key": nil,
			"brief": "Review the deliverable.", "inputs": []string{},
			"checkout": map[string]any{"repo": "acme/widgets", "ref": "main", "commit": nil, "base": nil, "copy_key": nil, "pod_key": nil},
		}}
		requireTaken(t, "request another session", rig.serve(caller.presenting(t, http.MethodPost, path+"/decisions", "architect", body)), http.StatusOK)
	}
	assertSet := func(want *int64) {
		t.Helper()
		var original int64
		var invalidated *int64
		err := rig.database.Pool.QueryRow(t.Context(), `select record_revision,invalidated_at_revision
			from work_delivery_sets where issue_key=$1`, key).Scan(&original, &invalidated)
		if err != nil || original != 1 || (invalidated == nil) != (want == nil) || (want != nil && *invalidated != *want) {
			t.Fatalf("delivery set original=%d invalidated=%v, want original=1 invalidated=%v (%v)", original, invalidated, want, err)
		}
	}
	decide(1, "elsewhere", "merger")
	assertSet(nil)
	decide(2, "ship", "retro")
	assertSet(new(int64(3)))
}

func TestDeliverySetMovesAndDropsBindingsButCannotTakeAnotherIssuesPullRequest(t *testing.T) {
	t.Parallel()
	rig, caller, key, revision := newWorkLedgerRig(t)
	ctx := t.Context()
	if _, err := rig.database.Pool.Exec(ctx, `update projects set default_repo='acme/widgets' where key='WORK'`); err != nil {
		t.Fatal(err)
	}
	foreign := createTestIssue(t, rig.handler, "OTHER", "Another project's work")
	if err := delivery.UpsertPullRequestHead(ctx, rig.database.Pool, rig.deps.Events, delivery.PullRequestHead{
		Repo: "acme/widgets", Number: 27, HeadSHA: strings.Repeat("a", 40), BaseRef: "main", State: "open",
		IssueKey: &foreign, AttributionSource: "branch", AttributionComplete: true,
	}); err != nil {
		t.Fatal(err)
	}
	put := func(recordRevision int, members ...engineevent.EngineDeliveryPullRequest) *httptest.ResponseRecorder {
		t.Helper()
		body := deliverySetWire(revision, "repository")
		body["expected_record_revision"], body["pull_requests"] = recordRevision, members
		path := "/api/v2/issues/" + key + "/work-record/delivery-set"
		return rig.serve(caller.presenting(t, http.MethodPut, path, "architect", body))
	}
	pull := func(n int64, task string) engineevent.EngineDeliveryPullRequest {
		return engineevent.EngineDeliveryPullRequest{Repo: "acme/widgets", Number: n, TaskID: task, CarrierIssue: key}
	}
	requireTaken(t, "bind a pull request", put(0, pull(31, "original"), pull(32, "dropped")), http.StatusOK)
	requireTaken(t, "replace its task and drop the other PR", put(1, pull(31, "corrected")), http.StatusOK)
	rows, err := rig.database.Pool.Query(ctx, `select number,task_id from work_pr_bindings where issue_key=$1 order by number`, key)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var number int64
	var task string
	if !rows.Next() || rows.Scan(&number, &task) != nil || number != 31 || task != "corrected" || rows.Next() {
		t.Fatalf("wanted only corrected binding for pull request 31, got %d/%q", number, task)
	}
	rows.Close()
	requireTaken(t, "refuse a pull request attributed to another project", put(2, pull(27, "foreign")), http.StatusConflict)
}

func TestOnlyA2TakesAnArchitectSessionRequest(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"a1", "a2"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			rig, caller, key, revision := newWorkLedgerRig(t)
			if _, err := rig.database.Pool.Exec(t.Context(), `update issues set mode=$2 where key=$1`, key, mode); err != nil {
				t.Fatal(err)
			}
			body := workLedgerBody(revision)
			body["actions"] = []any{map[string]any{
				"action_id": uuid.NewString(), "kind": "session_request", "task_id": "ship",
				"role": "implementer", "model": nil, "work_label": "Build", "agent_key": nil,
				"brief": "Compile the delivered source.", "inputs": []string{},
				"checkout": map[string]any{"repo": "acme/widgets", "ref": "main", "commit": nil, "base": nil, "copy_key": nil, "pod_key": nil},
			}}
			response := rig.serve(caller.presenting(t, http.MethodPost,
				"/api/v2/issues/"+key+"/work-record/decisions", "architect", body))
			got := decodeBody[engineevent.EngineHTTPAnswer](t, response)
			if mode == "a1" {
				if response.Code != http.StatusForbidden || got.Reason == nil || *got.Reason != "writer_not_permitted" {
					t.Fatalf("A1 accepted an architect session request: HTTP %d %s", response.Code, response.Body)
				}
				return
			}
			if response.Code != http.StatusOK || got.Answer != "committed" {
				t.Fatalf("A2 refused an authorized session request: HTTP %d %s", response.Code, response.Body)
			}
		})
	}
}
