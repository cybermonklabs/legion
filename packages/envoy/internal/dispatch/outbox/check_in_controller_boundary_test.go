package outbox

import (
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// TestACheckInChangeIsARoutineNoticeTheControllerBoundaryDrops holds check_in.changed to the
// controller boundary. Its payload names a check-in, its thread, its sessions, its state and the kind
// of change, and carries nobody's words, so its copy to a session is a routine notice like the
// route's and the claimant's: a session that holds a project's controller role gets no copy, and
// another session gets a routine one. The first pass over the batch asks for the controller holders,
// or the second pass could not see that a session holds the role.
func TestACheckInChangeIsARoutineNoticeTheControllerBoundaryDrops(t *testing.T) {
	t.Parallel()
	const controller, former = "ses_check_in_controller", "ses_check_in_former"
	event := model.Event{
		IssueKey: new("TT-1"), Project: "TT", Type: model.CheckInChanged, Actor: model.Actor{Kind: "user", ID: "alice"},
		Payload: model.CheckInChangedPayload{
			CheckInID: "6b1f0c7e-2a4d-4c55-9a1e-0f3b8d2c7a10", ThreadID: "2d7c4f1a-8b3e-4e6d-a0c9-5f1e7b3d9c22",
			SessionID: controller, PreviousSessionID: former, State: "active", Change: model.CheckInChangeAgent,
		},
	}
	want := newWanted()
	addCheckInSessions(event, &destinations{seen: map[string]struct{}{}, want: want})
	if !want.copyPolicy {
		t.Error("the first pass over a check-in change asks for no controller holders, so the second pass cannot tell a controller")
	}
	for _, form := range sessionCopyForms {
		for _, holds := range []bool{true, false} {
			holders := map[string]struct{}{}
			if holds {
				holders[controller] = struct{}{}
			}
			d := &destinations{project: "TT", copyForm: form, seen: map[string]struct{}{}, controllerRecipients: controllerRecipients{holders: holders}}
			addCheckInSessions(event, d)
			wantSubjects := []string{placedCopy(t, form, "TT", former)}
			if !holds {
				wantSubjects = []string{placedCopy(t, form, "TT", controller), placedCopy(t, form, "TT", former)}
			}
			var subjects []string
			for _, dest := range d.list {
				subjects = append(subjects, dest.subject)
				if dest.controllerDelivery != contracts.ControllerDeliveryRoutine || dest.routineSession == "" {
					t.Errorf("with the form %t and the controller role held %t, the copy on %s has the class %q for the routine session %q, want a routine copy",
						form, holds, dest.subject, dest.controllerDelivery, dest.routineSession)
				}
			}
			if !slices.Equal(subjects, wantSubjects) {
				t.Errorf("with the form %t and the controller role held %t, the check-in change goes to %v, want %v", form, holds, subjects, wantSubjects)
			}
		}
	}
}
