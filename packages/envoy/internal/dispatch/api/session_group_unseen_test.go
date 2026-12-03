package api

import (
	"net/http"
	"slices"
	"strings"
	"testing"
)

// TestAGroupWriteRefusesAGroupThatHoldsASessionItsWriterMayNotSee (INFRA-7328, the architect's
// decision dispatch://INFRA-7328/comment/44075918-4176-4e55-8b32-8082c1e87472): a session group
// belongs to no project, but its memberships are rows of its sessions, so a write of a group that
// holds a session its writer may not see would change or delete a row she may not see. rlsOwner
// does not see sendsHidden while rlsHush is private (newHiddenReadsWorld), so her delete and her
// edit of a group that holds it answer 409 SESSION_GROUP_HOLDS_UNSEEN on both versions, name no
// session, and leave the group and each membership as the owner reads them. Once the group holds
// only sessions she sees, her edit and her delete answer as they always have.
func TestAGroupWriteRefusesAGroupThatHoldsASessionItsWriterMayNotSee(t *testing.T) {
	t.Parallel()
	w := newHiddenReadsWorld(t)
	group := decodeBody[sessionGroupBody](t, w.asOK(t, rlsOwner, http.MethodPost, "/api/v1/delivery/session-groups",
		map[string]any{"name": "Held", "sessions": []string{sendsOutside}}, http.StatusCreated))
	w.exec(t, `insert into delivery_session_group_members (session_id, group_id) values ($1, $2::uuid)`, sendsHidden, group.ID)
	stored := func() (string, []string) {
		t.Helper()
		var name string
		var sessions []string
		if err := w.database.Pool.QueryRow(t.Context(), `
			select g.name, coalesce(array_agg(m.session_id order by m.session_id) filter (where m.session_id is not null), '{}')
			from delivery_session_groups g left join delivery_session_group_members m on m.group_id = g.id
			where g.id = $1::uuid group by g.id
		`, group.ID).Scan(&name, &sessions); err != nil {
			t.Fatalf("read group %s as the owner: %v", group.ID, err)
		}
		return name, sessions
	}
	held := []string{sendsHidden, sendsOutside}
	slices.Sort(held)
	v1, v2 := "/api/v1/delivery/session-groups/"+group.ID, "/api/v2/session-groups/"+group.ID
	for _, write := range []struct {
		method, target string
		body           any
	}{
		{http.MethodDelete, v1, nil},
		{http.MethodDelete, v2, nil},
		{http.MethodPatch, v1, map[string]any{"name": "Renamed"}},
		{http.MethodPatch, v2, map[string]any{"name": "Renamed"}},
		{http.MethodPatch, v1, map[string]any{"remove": []string{sendsOutside}}},
		{http.MethodPatch, v2, map[string]any{"add": []string{"ses_sends_new"}}},
	} {
		label := write.method + " " + write.target
		response := w.as(t, rlsOwner, write.method, write.target, write.body)
		expectRefusal(t, label, response, http.StatusConflict, "SESSION_GROUP_HOLDS_UNSEEN")
		if strings.Contains(response.Body.String(), sendsHidden) {
			t.Errorf("%s: the refusal names %s, a session %s does not see: %s", label, sendsHidden, rlsOwner, response.Body.String())
		}
		if name, sessions := stored(); name != "Held" || !slices.Equal(sessions, held) {
			t.Fatalf("after %s the owner reads the group %q holding %v, want %q holding %v", label, name, sessions, "Held", held)
		}
	}

	// The control: once the group holds only sessions she sees, her edit and her delete write.
	w.exec(t, `delete from delivery_session_group_members where group_id = $1::uuid and session_id = $2`, group.ID, sendsHidden)
	w.asOK(t, rlsOwner, http.MethodPatch, v2, map[string]any{"name": "Renamed"}, http.StatusOK)
	if name, _ := stored(); name != "Renamed" {
		t.Fatalf("her edit of a group she sees whole left it named %q, want Renamed", name)
	}
	w.asOK(t, rlsOwner, http.MethodDelete, v1, nil, http.StatusNoContent)
	var left int
	if err := w.database.Pool.QueryRow(t.Context(), `select count(*) from delivery_session_groups where id = $1::uuid`, group.ID).Scan(&left); err != nil || left != 0 {
		t.Fatalf("her delete of a group she sees whole left %d rows of it (%v), want none", left, err)
	}
}
