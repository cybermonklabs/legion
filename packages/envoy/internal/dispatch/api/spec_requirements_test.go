package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"path"
	"reflect"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/specanswer"
)

func (r nodeOperationsRig) requirementsRead(query string) []byte {
	r.t.Helper()
	response := dispatchRequest(r.t, r.handler, http.MethodGet, "/api/v2/issues/"+r.issue+"/requirements"+query, nil, "alice")
	if response.Code != http.StatusOK {
		r.t.Fatalf("read the requirements%s: status=%d body=%s", query, response.Code, response.Body.String())
	}
	return response.Body.Bytes()
}

func requireSameJSON(t *testing.T, step string, got, want []byte) {
	t.Helper()
	var gotValue, wantValue any
	if err := json.Unmarshal(got, &gotValue); err != nil {
		t.Fatalf("%s: decode %s: %v", step, got, err)
	}
	if err := json.Unmarshal(want, &wantValue); err != nil {
		t.Fatalf("%s: decode %s: %v", step, want, err)
	}
	if !reflect.DeepEqual(gotValue, wantValue) {
		t.Fatalf("%s: answered\n%s\nwant\n%s", step, got, want)
	}
}

func TestAStoredRevisionOfTheRequirementsAnswersEveryFieldAfterLaterWrites(t *testing.T) {
	t.Parallel()
	rig := newNodeOperationsRig(t)
	comment := rig.comment("alice", map[string]any{"body": "Writes keep their order."})
	requirement := rig.requirement("alice", comment)
	check := rig.check("alice", requirement.Address)

	before := rig.requirementsRead("")
	var answer specanswer.Answer
	if err := json.Unmarshal(before, &answer); err != nil {
		t.Fatalf("decode the requirements: %v", err)
	}
	if len(answer.Requirements) != 1 || answer.Requirements[0].Address != requirement.Address ||
		path.Base(answer.Requirements[0].Parent.Address) != path.Base(comment) || answer.Requirements[0].Parent.Words != "Writes keep their order." ||
		len(answer.Requirements[0].Checks) != 1 || answer.Requirements[0].Checks[0].Address != check.Address {
		t.Fatalf("the requirements read answered %s, want the requirement under the comment's words with its check", before)
	}

	ctx := context.Background()
	var snapshot specanswer.Snapshot
	if err := pgx.BeginFunc(ctx, rig.database.Pool, func(tx pgx.Tx) error {
		var err error
		snapshot, _, err = specanswer.TakeSnapshot(ctx, tx, rig.issue)
		return err
	}); err != nil {
		t.Fatalf("take the snapshot: %v", err)
	}
	if snapshot.Revision != answer.Revision || snapshot.Digest != answer.Digest {
		t.Fatalf("the snapshot is revision %d digest %s, want the read's revision %d digest %s",
			snapshot.Revision, snapshot.Digest, answer.Revision, answer.Digest)
	}
	stored := fmt.Sprintf("?revision=%d", snapshot.Revision)
	requireSameJSON(t, "the stored revision before any later write", rig.requirementsRead(stored), before)

	edited := dispatchRequest(t, rig.handler, http.MethodPatch, "/api/v2/comments/"+path.Base(comment), map[string]any{"body": "Writes keep their order, always."}, "alice")
	if edited.Code != http.StatusOK {
		t.Fatalf("edit the comment: status=%d body=%s", edited.Code, edited.Body.String())
	}
	rig.requirement(nodeOperationsAgent, comment)
	var current specanswer.Answer
	if err := json.Unmarshal(rig.requirementsRead(""), &current); err != nil {
		t.Fatalf("decode the current requirements: %v", err)
	}
	if current.Revision <= snapshot.Revision || len(current.Requirements) != 2 ||
		current.Requirements[0].Parent.Words != "Writes keep their order, always." {
		t.Fatalf("the current read answered %+v, want a later revision with the proposal and the edited words", current)
	}
	requireSameJSON(t, "the stored revision after a parent edit and a proposal", rig.requirementsRead(stored), before)

	rig.refused("a revision nobody stored",
		dispatchRequest(t, rig.handler, http.MethodGet, fmt.Sprintf("/api/v2/issues/%s/requirements?revision=%d", rig.issue, current.Revision), nil, "alice"),
		http.StatusNotFound, "SNAPSHOT_NOT_STORED")
	rig.refused("an issue that does not exist",
		dispatchRequest(t, rig.handler, http.MethodGet, "/api/v2/issues/TREE-999/requirements", nil, "alice"),
		http.StatusNotFound, "ISSUE_NOT_FOUND")
}
