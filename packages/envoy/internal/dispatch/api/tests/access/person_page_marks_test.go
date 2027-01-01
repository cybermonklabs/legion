//go:build testhooks

package access_test

import (
	"net/http"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

type personNodesMarksRead struct {
	Items []struct {
		ID        string       `json:"id"`
		Title     string       `json:"title"`
		EditedAt  *time.Time   `json:"edited_at"`
		DeletedAt *time.Time   `json:"deleted_at"`
		DeletedBy *model.Actor `json:"deleted_by"`
	} `json:"items"`
	Total int `json:"total"`
}

func TestAPersonPageMarksAnEditedCommentAndADeletedOne(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "PAGE", "A person's corrected comments", "# Spec\n\nA passage.\n")
	const person, reader = "alice", "bob"
	edited := apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{"body": "Ship it on Friday.\nReview is done."}, person)
	deleted := apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{"body": "Hold the deploy until Monday."}, person)
	editedAt := apitest.EditThreadComment(t, handler, edited.ID, "Ship it on Thursday.\nReview is done.", person)
	apitest.DeleteThreadComment(t, handler, deleted.ID, person)

	response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/nodes?person="+person, nil, reader)
	if response.Code != http.StatusOK {
		t.Fatalf("%s reads %s's page: status=%d body=%s", reader, person, response.Code, response.Body.String())
	}
	page := apitest.DecodeBody[personNodesMarksRead](t, response)
	if page.Total != 2 || len(page.Items) != 2 {
		t.Fatalf("%s's page = %s, want her two comments, the deleted one in its place", person, response.Body.String())
	}
	rows := map[string]int{}
	for index, row := range page.Items {
		rows[row.ID] = index
	}
	editedIndex, editedListed := rows[edited.ID]
	deletedIndex, deletedListed := rows[deleted.ID]
	if !editedListed || !deletedListed {
		t.Fatalf("%s's page = %s, want the edited comment %s and the deleted comment %s", person, response.Body.String(), edited.ID, deleted.ID)
	}

	editedRow := page.Items[editedIndex]
	if editedRow.EditedAt == nil || !editedRow.EditedAt.Equal(editedAt) {
		t.Errorf("the edited comment's row edited_at = %v, want the edit's time %s", editedRow.EditedAt, editedAt)
	}
	if editedRow.Title != "Ship it on Thursday." || editedRow.DeletedAt != nil || editedRow.DeletedBy != nil {
		t.Errorf("the edited comment's row = %+v, want its new first line standing, with no delete mark", editedRow)
	}

	deletedRow := page.Items[deletedIndex]
	if deletedRow.DeletedAt == nil {
		t.Errorf("the deleted comment's row deleted_at is absent, want the time of the delete: %s", response.Body.String())
	}
	if deletedRow.DeletedBy == nil || deletedRow.DeletedBy.Kind != "user" || deletedRow.DeletedBy.ID != person {
		t.Errorf("the deleted comment's row deleted_by = %+v, want the user %s, who deleted it", deletedRow.DeletedBy, person)
	}
	if deletedRow.Title != "" {
		t.Errorf("the deleted comment's row title = %q, want no part of the body the delete cleared", deletedRow.Title)
	}
	if deletedRow.EditedAt != nil {
		t.Errorf("the deleted comment's row edited_at = %v on a comment nobody edited", deletedRow.EditedAt)
	}
}
