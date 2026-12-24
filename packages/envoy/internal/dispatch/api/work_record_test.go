package api

import (
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/engineevent"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestWorkRecordReadKeepsPersonalTokenScopeAndProjectVisibility(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{})
	visible := rig.issue(t, brokerTestProject, "A visible work record", nil)
	private := rig.issue(t, privateTestProject, "A private work record", nil)
	rig.makePrivate(t)
	visiblePath := "/api/v2/issues/" + visible + "/work-record"
	privatePath := "/api/v2/issues/" + private + "/work-record"

	withoutPerson := mintPersonalToken(t, rig.handler, brokerTestPerson, "read without person", []string{model.ScopeRead})
	refused := agentRequest(t, rig.handler, http.MethodGet, visiblePath, nil, withoutPerson.Token)
	if code, _ := refusalOf(t, refused); refused.Code != http.StatusForbidden || code != apicode.StatusWriteNotPermitted.Name() {
		t.Fatalf("read-only personal token without person: status=%d body=%s, want 403 %s", refused.Code, refused.Body, apicode.StatusWriteNotPermitted.Name())
	}
	person := personScopedTokenAnswer(rig.caller.jkt)
	rig.broker.Says("work-record-person", person)
	person.PersonPod = true
	rig.broker.Says("work-record-person-pod", person)
	requireTaken(t, "person-scoped broker token", rig.serve(rig.caller.presenting(t, http.MethodGet, visiblePath, "work-record-person", nil)), http.StatusOK)
	podRead := rig.serve(rig.caller.presenting(t, http.MethodGet, visiblePath, "work-record-person-pod", nil))
	if podRead.Code != http.StatusForbidden {
		t.Fatalf("person-pod token: status=%d, want 403", podRead.Code)
	}
	if code, _ := refusalOf(t, podRead); code != apicode.StatusWriteNotPermitted.Name() {
		t.Fatalf("person-pod token refusal: %s", code)
	}

	browser := rig.asPerson(t, http.MethodGet, privatePath, nil)
	requireTaken(t, "project owner at a browser", browser, http.StatusOK)
	if record := decodeBody[engineevent.EngineWorkRecord](t, browser); record.IssueKey != private {
		t.Fatalf("owner's work record names %q, want %q", record.IssueKey, private)
	}

	for _, row := range []struct {
		name   string
		scopes []string
	}{
		{"person", []string{model.ScopePerson}},
		{"read and person", []string{model.ScopeRead, model.ScopePerson}},
	} {
		t.Run(row.name, func(t *testing.T) {
			token := mintPersonalToken(t, rig.handler, brokerTestPerson, row.name, row.scopes)
			read := agentRequest(t, rig.handler, http.MethodGet, visiblePath, nil, token.Token)
			requireTaken(t, "personal token reading a visible issue", read, http.StatusOK)
			if record := decodeBody[engineevent.EngineWorkRecord](t, read); record.IssueKey != visible {
				t.Fatalf("work record names %q, want %q", record.IssueKey, visible)
			}
			hidden := agentRequest(t, rig.handler, http.MethodGet, privatePath, nil, token.Token)
			if code, _ := refusalOf(t, hidden); hidden.Code != http.StatusNotFound || code != apicode.IssueNotFound.Name() {
				t.Fatalf("personal token reading a private issue: status=%d body=%s, want 404 %s", hidden.Code, hidden.Body, apicode.IssueNotFound.Name())
			}
		})
	}
}

func TestFinalizedDeliveryMembershipFollowsObsolescenceNotDecisionRevision(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, decidedTask string
		member            bool
	}{
		{"current", "another-task", true},
		{"obsolete", "ship", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig, caller, key, revision := newWorkLedgerRig(t)
			ctx := t.Context()
			if _, err := rig.database.Pool.Exec(ctx, `update projects set default_repo='acme/widgets' where key='WORK'`); err != nil {
				t.Fatal(err)
			}
			path := "/api/v2/issues/" + key + "/work-record"
			set := deliverySetWire(revision, "repository")
			set["pull_requests"] = []engineevent.EngineDeliveryPullRequest{
				{Repo: "acme/widgets", Number: 32, TaskID: "ship", CarrierIssue: key},
			}
			requireTaken(t, "bind", rig.serve(caller.presenting(t, http.MethodPut, path+"/delivery-set", "architect", set)), http.StatusOK)
			decision := workLedgerBody(revision)
			decision["expected_record_revision"] = 1
			decision["actions"] = []any{map[string]any{
				"action_id": uuid.NewString(), "kind": "session_request", "task_id": tc.decidedTask,
				"role": "merger", "model": nil, "work_label": "Continue work", "agent_key": nil,
				"brief": "Merge the deliverable.", "inputs": []string{},
				"checkout": map[string]any{"repo": "acme/widgets", "ref": "main", "commit": nil, "base": nil, "copy_key": nil, "pod_key": nil},
			}}
			requireTaken(t, "decide", rig.serve(caller.presenting(t, http.MethodPost, path+"/decisions", "architect", decision)), http.StatusOK)
			if err := delivery.UpsertPullRequestHead(ctx, rig.database.Pool, rig.deps.Events, delivery.PullRequestHead{
				Repo: "acme/widgets", Number: 32, HeadSHA: strings.Repeat("a", 40), BaseRef: "main", State: "merged",
				IssueKey: &key, AttributionSource: "branch", AttributionComplete: true, MergeCommitSHA: strings.Repeat("b", 40),
			}); err != nil {
				t.Fatal(err)
			}
			var eventMember bool
			if err := rig.database.Pool.QueryRow(ctx, `select (payload->'payload'->>'in_delivery_set')::boolean
				from events where issue_key=$1 and type='pull_request.finalized'`, key).Scan(&eventMember); err != nil {
				t.Fatal(err)
			}
			if eventMember != tc.member {
				t.Errorf("finalization event in_delivery_set=%t; want %t", eventMember, tc.member)
			}
			response := rig.asPerson(t, http.MethodGet, path, nil)
			requireTaken(t, "read work record", response, http.StatusOK)
			record := decodeBody[struct {
				RecordRevision int64 `json:"record_revision"`
				DeliverySet    *struct {
					RecordRevision int64 `json:"record_revision"`
					Obsolete       *bool `json:"obsolete"`
				} `json:"delivery_set"`
				Finalized []engineevent.EngineWorkFinalized `json:"finalized"`
			}](t, response)
			if record.RecordRevision != 2 || record.DeliverySet == nil || record.DeliverySet.RecordRevision != 1 {
				t.Fatalf("want delivery set from revision 1 at record revision 2: %s", response.Body)
			}
			if record.DeliverySet.Obsolete == nil || *record.DeliverySet.Obsolete == tc.member {
				t.Errorf("want delivery_set.obsolete=%t: %s", !tc.member, response.Body)
			}
			if len(record.Finalized) != 1 || record.Finalized[0].Number != 32 || record.Finalized[0].InDeliverySet != tc.member {
				t.Errorf("want one finalized pull request #32 with in_delivery_set=%t: %s", tc.member, response.Body)
			}
		})
	}
}
