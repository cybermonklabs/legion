package api

import (
	"encoding/json"
	"net/http"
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
