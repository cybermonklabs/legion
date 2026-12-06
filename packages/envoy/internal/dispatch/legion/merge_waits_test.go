package legion

import (
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"
)

// forgedMergeWaits is a merge-wait answer no receipt of Dispatch holds: an issue current at a
// head no pull request has, waiting on an issue that does not exist.
var forgedMergeWaits = map[string]any{
	"issue": "INFRA-1", "state": "current", "repo": "forged/repo", "head_sha": "f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0",
	"check_run_id": 1, "waits": []any{map[string]any{"predecessor": "FORGED-9", "reason": "order_pending"}}, "inherited_rank": nil,
}

// echoMergeWaits is the state document body with merge waits echoed into it, at the top level and
// on each issue, under the API's name (merge_waits) and the daemon's (mergeWaits), beside the
// whole state's merge_waits_unread: what a daemon's whole state carries once it shows the window's
// waits (packages/daemon/internal/api/state_route.go), which Dispatch must take nothing from.
func echoMergeWaits(t *testing.T, body string) string {
	t.Helper()
	var state map[string]any
	if err := json.Unmarshal([]byte(body), &state); err != nil {
		t.Fatalf("decode the state document: %v", err)
	}
	listed := []any{forgedMergeWaits}
	state["merge_waits"], state["mergeWaits"], state["merge_waits_unread"] = listed, listed, "forged"
	for _, issue := range state["issues"].(map[string]any) {
		issue.(map[string]any)["merge_waits"] = forgedMergeWaits
		issue.(map[string]any)["mergeWaits"] = forgedMergeWaits
	}
	echoed, err := json.Marshal(state)
	if err != nil {
		t.Fatalf("encode the echoed state document: %v", err)
	}
	return string(echoed)
}

// issueAnswer is what ReadIssue answers of INFRA-1 that a reader shows, without the times the
// read's own clock stamps.
func issueAnswer(t *testing.T, current IssueCurrent) string {
	t.Helper()
	answer, err := json.Marshal(map[string]any{
		"recorded": current.Recorded, "phase": current.State.Phase, "slot": current.State.Slot,
		"waiting_on": current.State.WaitingOn, "roles": current.State.Roles(), "admission": current.Admission,
	})
	if err != nil {
		t.Fatalf("encode the answer: %v", err)
	}
	return string(answer)
}

// storedAfterAWholeRead is what Dispatch holds after one whole read of a daemon serving body:
// every observation of INFRA, INFRA-1 as ReadIssue answers it, and how many merge-window receipt
// and attention rows exist.
func storedAfterAWholeRead(t *testing.T, body string) (observed []string, answer string, receipts int) {
	t.Helper()
	daemon := newFakeDaemon(t, body)
	database, setting := configured(t, daemon.URL)
	readDaemon(t, database, setting)
	current, err := ReadIssue(t.Context(), database.Pool, "INFRA", "INFRA-1")
	if err != nil {
		t.Fatalf("read INFRA-1's Legion state: %v", err)
	}
	if err := database.Pool.QueryRow(t.Context(), `
		select (select count(*) from merge_window_issue_receipts) + (select count(*) from merge_order_attention)
	`).Scan(&receipts); err != nil {
		t.Fatalf("count the merge-window rows: %v", err)
	}
	return observations(t, database, "INFRA"), issueAnswer(t, current), receipts
}

// TestAnEchoedMergeWaitsChangesNothingDispatchStoresOrAnswers: a daemon's state that echoes merge
// waits, forged ones here, at the top level or on an issue, under either name, decodes as the same
// state without them, stores the same observations, answers the same issue state, and writes no
// receipt and no notice: the window's own post is the receipts' one writer, so an issue's
// merge_waits in its Legion view (api/legion_issue.go) never comes from a daemon. The control is a
// state that differs in a field Dispatch does observe, which stores other observations, so the
// comparison is one that can fail.
func TestAnEchoedMergeWaitsChangesNothingDispatchStoresOrAnswers(t *testing.T) {
	plain := stateOf("planning", "planner")
	echoed := echoMergeWaits(t, plain)
	if !strings.Contains(echoed, "mergeWaits") || !strings.Contains(echoed, "FORGED-9") {
		t.Fatalf("the echoed document %s carries no forged merge waits", echoed)
	}

	decodedPlain, _, err := New(stateServer(t, plain).URL).State(t.Context())
	if err != nil {
		t.Fatalf("read the plain state: %v", err)
	}
	decodedEchoed, _, err := New(stateServer(t, echoed).URL).State(t.Context())
	if err != nil {
		t.Fatalf("read the echoed state: %v", err)
	}
	if !reflect.DeepEqual(decodedEchoed, decodedPlain) || !reflect.DeepEqual(decodedEchoed.Observations(), decodedPlain.Observations()) {
		t.Fatalf("the echoed state decodes as %+v, want the plain state's %+v", decodedEchoed, decodedPlain)
	}

	wantObserved, wantAnswer, _ := storedAfterAWholeRead(t, plain)
	observed, answer, receipts := storedAfterAWholeRead(t, echoed)
	if !slices.Equal(observed, wantObserved) {
		t.Errorf("a whole read of the echoed state stored %v, want the plain state's %v", observed, wantObserved)
	}
	for _, row := range observed {
		if strings.Contains(row, "FORGED-9") || strings.Contains(row, "forged") {
			t.Errorf("a whole read stored %s, a value of the echoed merge waits", row)
		}
	}
	if answer != wantAnswer {
		t.Errorf("INFRA-1 reads %s after the echoed state, want the plain state's %s", answer, wantAnswer)
	}
	if receipts != 0 {
		t.Errorf("a whole read of the echoed state left %d merge-window receipt and notice rows, want none", receipts)
	}

	control, _, _ := storedAfterAWholeRead(t, stateOf("implementing", "planner"))
	if slices.Equal(control, wantObserved) {
		t.Fatalf("a state in another phase stored %v, the plain state's observations: the comparison above cannot fail", control)
	}
}
