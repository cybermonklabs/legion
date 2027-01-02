//go:build testhooks

package issues_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

func TestMilestoneStatusChangesStoreTheReasonWithoutPuttingItInEvents(t *testing.T) {
	t.Parallel()
	rig := testserver.NewTaskWorkflowRig(t)
	set := func(fields map[string]any) readMilestone {
		return milestoneChange(t, rig.Call(t, http.MethodPatch, "", milestonePerson, milestonePatch(firstMilestone, fields)), firstMilestone)
	}
	read := func() readMilestone {
		return milestoneInIssue(t, rig.Call(t, http.MethodGet, milestoneInclude, milestonePerson, nil), firstMilestone)
	}
	assertStatus := func(row readMilestone, status, note *string) {
		t.Helper()
		if !reflect.DeepEqual(row.Status, status) || !reflect.DeepEqual(row.StatusNote, note) {
			t.Fatalf("milestone status or note differs: %+v, want %v and %v", row, status, note)
		}
		if status == nil {
			if row.StatusSetAt != nil || row.StatusSetBy != nil {
				t.Fatalf("cleared status retained its writer information: %+v", row)
			}
		} else if row.StatusSetAt == nil || !row.StatusSetAt.Equal(row.UpdatedAt) ||
			row.StatusSetBy == nil || row.StatusSetBy.Kind != "user" || row.StatusSetBy.ID != "alice" {
			t.Fatalf("explicit status lost its recording time or actor: %+v", row)
		}
	}

	assertStatus(set(map[string]any{"name": "Publish the guide"}), nil, nil)
	assertStatus(set(map[string]any{"status": "not_started"}), new("not_started"), nil)
	assertStatus(set(map[string]any{"status": "under_way"}), new("under_way"), nil)
	const firstNote, changedNote = "Waiting for review", "Waiting for the final sign-off"
	blocked := set(map[string]any{"status": "blocked", "status_note": firstNote})
	assertStatus(blocked, new("blocked"), new(firstNote))
	changed := set(map[string]any{"status": "blocked", "status_note": changedNote})
	assertStatus(changed, new("blocked"), new(changedNote))
	if !changed.StatusSetAt.After(*blocked.StatusSetAt) {
		t.Fatalf("a reason change did not record a new time: %+v", changed)
	}
	repeated := set(map[string]any{"status": "blocked", "status_note": changedNote})
	if !repeated.UpdatedAt.Equal(changed.UpdatedAt) {
		t.Fatalf("repeating an unchanged status rewrote it: %+v", repeated)
	}
	assertStatus(read(), new("blocked"), new(changedNote))

	done := set(map[string]any{"done": true})
	assertStatus(done, nil, nil)
	if done.DoneAt == nil {
		t.Fatal("marking done did not record completion")
	}
	reopened := set(map[string]any{"done": false})
	assertStatus(reopened, nil, nil)
	if reopened.DoneAt != nil {
		t.Fatal("reopening did not clear completion")
	}
	assertStatus(set(map[string]any{"status": "under_way"}), new("under_way"), nil)
	cleared := set(map[string]any{"status": nil})
	assertStatus(cleared, nil, nil)
	if cleared.DoneAt != nil {
		t.Fatal("clearing the explicit status marked the milestone done")
	}

	var raw []byte
	if err := rig.Database.Pool.QueryRow(t.Context(), `select jsonb_agg(payload order by id)
		from events where type = 'milestone.recorded' and payload->>'issue' = $1 and payload->>'id' = $2`,
		rig.Issue.Key, firstMilestone).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), firstNote) || strings.Contains(string(raw), changedNote) || strings.Contains(string(raw), `"status_note"`) {
		t.Fatalf("a milestone event carried a reason: %s", raw)
	}
	var payloads []map[string]any
	if err := json.Unmarshal(raw, &payloads); err != nil {
		t.Fatal(err)
	}
	var changes []any
	for _, payload := range payloads {
		if change, exists := payload["status_change"]; exists {
			changes = append(changes, change)
		}
	}
	want := []any{
		map[string]any{"before": nil, "after": "not_started", "note_changed": false},
		map[string]any{"before": "not_started", "after": "under_way", "note_changed": false},
		map[string]any{"before": "under_way", "after": "blocked", "note_changed": true},
		map[string]any{"before": "blocked", "after": "blocked", "note_changed": true},
		map[string]any{"before": "blocked", "after": nil, "note_changed": true},
		map[string]any{"before": nil, "after": "under_way", "note_changed": false},
		map[string]any{"before": "under_way", "after": nil, "note_changed": false},
	}
	if !reflect.DeepEqual(changes, want) {
		t.Fatalf("status event changes = %+v, want %+v", changes, want)
	}
}

func TestMilestoneStatusRejectsInvalidStatusNotes(t *testing.T) {
	t.Parallel()
	rig := testserver.NewTaskWorkflowRig(t)
	patch := func(fields map[string]any) *httptest.ResponseRecorder {
		return rig.Call(t, http.MethodPatch, "", milestonePerson, milestonePatch(firstMilestone, fields))
	}
	limit := strings.Repeat("é", 200)
	first := milestoneChange(t, patch(map[string]any{"name": "Publish the guide", "status": "blocked", "status_note": limit}), firstMilestone)
	if first.StatusNote == nil || *first.StatusNote != limit {
		t.Fatalf("200 characters did not survive the write: %+v", first)
	}
	for _, sample := range []struct {
		name   string
		fields map[string]any
	}{
		{"blocked without note", map[string]any{"status": "blocked"}},
		{"blocked with null note", map[string]any{"status": "blocked", "status_note": nil}},
		{"blank note", map[string]any{"status": "blocked", "status_note": "\t "}},
		{"long note", map[string]any{"status": "blocked", "status_note": limit + "é"}},
		{"status other than blocked", map[string]any{"status": "under_way", "status_note": "Waiting"}},
		{"note with null status", map[string]any{"status": nil, "status_note": "Waiting"}},
		{"note without status", map[string]any{"status_note": "New note"}},
		{"done in status field", map[string]any{"status": "done"}},
	} {
		t.Run(sample.name, func(t *testing.T) {
			apitest.RequireRefused(t, patch(sample.fields), http.StatusBadRequest, "MILESTONE_INPUT")
		})
	}
	current := milestoneInIssue(t, rig.Call(t, http.MethodGet, milestoneInclude, milestonePerson, nil), firstMilestone)
	if current.StatusNote == nil || *current.StatusNote != limit || !current.UpdatedAt.Equal(first.UpdatedAt) {
		t.Fatalf("a refused status write changed the milestone: %+v", current)
	}
}

func TestMilestoneStatusRequiresAnOpenMilestone(t *testing.T) {
	t.Parallel()
	rig := testserver.NewTaskWorkflowRig(t)
	patch := func(t *testing.T, fields map[string]any) *httptest.ResponseRecorder {
		t.Helper()
		return rig.Call(t, http.MethodPatch, "", milestonePerson, milestonePatch(firstMilestone, fields))
	}
	milestoneChange(t, patch(t, map[string]any{"name": "Publish the guide"}), firstMilestone)

	for _, state := range []string{"marking done", "already done"} {
		if state == "already done" {
			milestoneChange(t, patch(t, map[string]any{"done": true, "status": nil}), firstMilestone)
		}
		for _, attempt := range []struct{ name, status, note string }{
			{"not started", "not_started", ""},
			{"under way", "under_way", ""},
			{"blocked without a reason", "blocked", ""},
			{"blocked with a reason", "blocked", "Waiting for review"},
		} {
			t.Run(state+"/"+attempt.name, func(t *testing.T) {
				fields := map[string]any{"status": attempt.status}
				if state == "marking done" {
					fields["done"] = true
				}
				if attempt.note != "" {
					fields["status_note"] = attempt.note
				}
				response := patch(t, fields)
				apitest.RequireRefused(t, response, http.StatusBadRequest, "MILESTONE_INPUT")
				if !strings.Contains(response.Body.String(), "cannot set status on a done milestone") {
					t.Fatalf("the refusal did not explain that the milestone must be open: %s", response.Body)
				}
			})
		}
	}

	cleared := milestoneChange(t, patch(t, map[string]any{"status": nil}), firstMilestone)
	if cleared.DoneAt == nil || cleared.Status != nil || cleared.StatusNote != nil ||
		cleared.StatusSetAt != nil || cleared.StatusSetBy != nil {
		t.Fatalf("clearing status did not keep the completed milestone clear: %+v", cleared)
	}
	const reason = "Waiting for review"
	reopened := milestoneChange(t, patch(t, map[string]any{
		"done": false, "status": "blocked", "status_note": reason,
	}), firstMilestone)
	if reopened.DoneAt != nil || !reflect.DeepEqual(reopened.Status, new("blocked")) ||
		!reflect.DeepEqual(reopened.StatusNote, new(reason)) || reopened.StatusSetAt == nil ||
		reopened.StatusSetBy == nil {
		t.Fatalf("reopening with a status did not store it: %+v", reopened)
	}
}

func TestMilestoneStatusFieldsAreNullWhenReplayingAnOlderWrite(t *testing.T) {
	t.Parallel()
	tour := testserver.NewRouteTour(t)
	path := "/api/v2/issues/" + tour.Issue(t).Key
	body := milestonePatch(firstMilestone, map[string]any{"name": "Publish the guide"})
	const key = "milestone-before-status"
	send := func() *httptest.ResponseRecorder {
		return apitest.KeyedRequest(t, tour.Handler, http.MethodPatch, path, body, "bob", key)
	}
	original := apitest.WantStatus(t, "save a milestone answer", send(), http.StatusOK)
	kept := original.Body.String()
	for _, name := range []string{"status", "status_note", "status_set_at", "status_set_by"} {
		field := `,"` + name + `":null`
		if count := strings.Count(kept, field); count != 2 {
			t.Fatalf("expected %s in the list and change row, found it %d times", name, count)
		}
		kept = strings.ReplaceAll(kept, field, "")
	}
	apitest.SeedExec(t, tour.Database, "keep the reply as the earlier build wrote it", `
		update request_keys set response = $2, request_digest = split_part(request_digest, ':', 2)
		where idempotency_key = $1`, key, []byte(kept))

	repeated := apitest.WantStatus(t, "replay the earlier answer", send(), http.StatusOK)
	if !apitest.Replayed(repeated) {
		t.Fatalf("the key did not replay its saved response: %s", repeated.Body)
	}
	want := apitest.DecodeBody[map[string]any](t, original)
	if got := apitest.DecodeBody[map[string]any](t, repeated); !reflect.DeepEqual(got, want) {
		t.Fatalf("the replay did not restore the nullable status fields: %s", repeated.Body)
	}
}
