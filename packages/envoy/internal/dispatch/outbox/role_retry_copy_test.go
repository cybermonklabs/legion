package outbox

import (
	"fmt"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/rolesend"
	"github.com/sjawhar/envoy/roleresolution"
)

func TestARetryThatAloneReachedTheRoleKeysItsCopyByTheStoredAttempt(t *testing.T) {
	t.Parallel()
	rig := newRoleRig(t)
	seedIssue(t, rig.database, "T-1", nil)
	const comment = "00000000-0000-0000-0009-000000000003"
	const role, holder = "r-retried", "s-retried"
	const target = "role:" + role
	const retryKey = comment + ":role:r-retried:steer:stored-retry"
	seedDelivery(t, rig.database, comment, target, "", "failed")
	seedDelivery(t, rig.database, comment, target, "", "failed")
	event := model.Event{ID: 9103, IssueKey: new("T-1"), Project: "T", Seq: 1, Type: "comment.created",
		Actor: model.Actor{Kind: "user", ID: "alice"}, Notify: true, CreatedAt: fixtureTime}
	seedIntents(t, rig.database, event, comment)
	if _, err := rig.database.Pool.Exec(t.Context(), `
		update delivery_intents set dedupe_id = $2 where post_id = $1 and attempt = 2
	`, comment, retryKey); err != nil {
		t.Fatalf("retain the Retry's stored key: %v", err)
	}
	var forwarded []contracts.Envelope
	deps := rig.guardedDeps(t, nil)
	deps.RoleSender = sendsRoles(func(request rolesend.Request) rolesend.Answer {
		item := request.Envelope
		item.DedupeKey = contracts.RoleForwardDedupeKey(item, holder)
		forwarded = append(forwarded, item)
		stored := rig.client.WindowUntil(nil).PublishStoredAsync(contracts.LegacyAgentSubject(holder), item, item.DedupeKey, nil)
		if err := awaitAnswer(t.Context(), stored); err != nil {
			t.Errorf("store the role's forward: %v", err)
			return rolesend.Answer{Outcome: rolesend.Unavailable}
		}
		return rolesend.Answer{Outcome: rolesend.Delivered, Holder: holder, EventID: item.EventID}
	})
	retry := contracts.Envelope{EventID: "the-retry", Source: "dispatch", ControllerDelivery: contracts.ControllerDeliveryDeliberate, DedupeKey: "publish." + retryKey}
	deps.RoleSender.Send(t.Context(), rolesend.Request{Role: role, Envelope: retry, PublicationID: retry.DedupeKey})
	item := contracts.Envelope{EventID: "the-event-copy", Source: "dispatch", SourceEventID: fmt.Sprint(event.ID), DedupeKey: "the-event-copy"}
	copied := &batchEvent{pendingEvent: pendingEvent{event: event}, item: item}
	send := &chainSend{event: copied, dest: destination{
		subject: contracts.RoleTopicPrefix + role, role: role, postIntentComment: comment, postIntentTargets: []string{target},
		forward: eventRoleForward(deps, copied, role, roleResolution{
			resolution: roleresolution.Resolution{State: roleresolution.Live, Holder: holder}, at: time.Now(),
		}),
	}}
	if state, err := decideIntentCopy(t.Context(), deps, send); err != nil || state != unsent {
		t.Fatalf("decide the copy after the Retry reached the holder but its answer was lost: %v (%v), want a send carrying its key", state, err)
	}
	if err := awaitAnswer(t.Context(), send.dest.forward.send(t.Context(), deps, rig.client.WindowUntil(nil), classifyOutboxRoleCopy(item, event, role), newKeptHandovers())); err != nil {
		t.Fatalf("send the event's copy through the role service: %v", err)
	}
	want := "envoy.role.forward.publish." + retryKey
	if len(forwarded) != 2 || forwarded[0].DedupeKey != want || forwarded[1].DedupeKey != want || forwarded[1].MentionDedupeKeys[holder] != want {
		t.Errorf("the Retry and its event copy were forwarded as %+v, want both under the Retry's stored key %q", forwarded, want)
	}
	if visible := storedOn(t, rig.client, contracts.LegacyAgentSubject(holder)); len(visible) != 1 {
		t.Errorf("the holder's stream contains %d visible comments, want only the Retry", len(visible))
	}
}
