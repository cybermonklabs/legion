package api

import (
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func addSpecWriter(t *testing.T, r settleRig, build string, capable bool) {
	t.Helper()
	seedExec(t, r.database, "register a live writer", `with live as (
		insert into server_processes (instance,commit,signing_keys,heartbeat_at,owner_lock_protocol)
		values (gen_random_uuid(),$1,'{fingerprint}',now(),$2) returning instance
	) insert into server_process_spec_query_heads (instance) select instance from live where $3`, build, store.OwnerLockProtocol, capable)
}

func markAs(t *testing.T, r settleRig, as sender, status int, code string) {
	t.Helper()
	response := as(http.MethodPost, "/api/v2/issues/"+r.issue.Key+"/requirements-as-nodes", map[string]any{})
	if response.Code != status || !strings.Contains(response.Body.String(), code) {
		t.Fatalf("mark: got %d %s, want %d %q", response.Code, response.Body, status, code)
	}
}

func TestTheMarkWaitsForEveryBuildToHoldTheHeadLock(t *testing.T) {
	t.Parallel()
	r := newSettleRig(t)
	markAs(t, r, r.asAlice, http.StatusServiceUnavailable, "BUILDS_ROLLING")
	addSpecWriter(t, r, "new", true)
	addSpecWriter(t, r, "old", false)
	markAs(t, r, r.asAlice, http.StatusServiceUnavailable, "BUILDS_ROLLING")
	seedExec(t, r.database, "let the old writer lapse", `update server_processes set heartbeat_at=now()-interval '1 day' where commit='old'`)
	markAs(t, r, r.asAlice, http.StatusOK, `"requirements_as_nodes":true`)
	markAs(t, r, r.asAlice, http.StatusOK, `"requirements_as_nodes":true`)
	for _, version := range []string{"v1", "v2"} {
		response := r.asAlice(http.MethodGet, "/api/"+version+"/issues/"+r.issue.Key, nil)
		if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `"requirements_as_nodes":true`) {
			t.Fatalf("%s issue lost the mark: %d %s", version, response.Code, response.Body)
		}
	}
	var count int
	if err := r.database.Pool.QueryRow(t.Context(), `select count(*) from graph_tuples where from_kind='issue' and from_id=$1
		and kind='requirements_as_nodes' and to_kind='value' and to_id='true' and asserted`, r.issue.Key).Scan(&count); err != nil || count != 1 {
		t.Fatalf("mark persisted %d times: %v", count, err)
	}
}

func TestOnlyAPersonMarksAnIssueWithNoBlocks(t *testing.T) {
	t.Parallel()
	r := newSettleRig(t)
	addSpecWriter(t, r, "new", true)
	markAs(t, r, r.asFirst, http.StatusForbidden, "")
	path := "/api/v1/issues/" + r.issue.Key
	uploadDocument(t, r.handler, path, "spec.md", twoRequirements)
	markAs(t, r, r.asAlice, http.StatusConflict, "ISSUE_HOLDS_REQUIREMENT_BLOCKS")
	uploadDocument(t, r.handler, path, "spec.md", "The alternatives stay in this memo.\n")
	markAs(t, r, r.asAlice, http.StatusOK, `"requirements_as_nodes":true`)
}

func TestANewRequirementOrCheckBlockIsRefusedOnAMarkedIssue(t *testing.T) {
	t.Parallel()
	r := newSettleRig(t)
	addSpecWriter(t, r, "new", true)
	markAs(t, r, r.asAlice, http.StatusOK, `"requirements_as_nodes":true`)
	req := createConversationNode(t, r, r.asAlice, requirementFrom(conversationSource(t, r, true))).Nodes[0]
	path := "/api/v1/issues/" + r.issue.Key + "/artifacts"
	for kind, content := range map[string]string{
		"requirement": twoRequirements,
		"check":       ":::check{#c1 serves=\"" + req.Address + "\" negative_control=\"Remove a row.\"}\nCount the rows.\n:::\n",
	} {
		res := r.asAlice(http.MethodPost, path, map[string]string{"name": "notes.md", "content": content})
		if res.Code != http.StatusBadRequest || !strings.Contains(res.Body.String(), "REQUIREMENT_IS_A_NODE") ||
			!strings.Contains(res.Body.String(), "dispatch "+kind) {
			t.Fatalf("introduce %s block: %d %s", kind, res.Code, res.Body)
		}
	}
	memo := r.asAlice(http.MethodPost, path, map[string]string{"name": "notes.md", "content": "Ordinary prose.\n"})
	requireTaken(t, "a marked issue keeps its memos", memo, http.StatusCreated)
}
