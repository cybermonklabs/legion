package natsgrant

import (
	"slices"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
)

// The two lanes of notifications.> reserved for their source programs. listenerGrant's publish
// deny names both. A grant built on it takes off only the lane its own program publishes:
//   - Dispatch's lane: Dispatch's user (Dispatch). Its outbox publishes issue, document and
//     project events, which the Legion daemon trusts as Dispatch's.
//   - GitHub's lane: WebhookListener and WebhookListenerHost receive GitHub's webhook. Intake's
//     processor publishes the same envelopes under its separate, explicitly scoped grant.
//     The Legion daemon applies merges and deciding reviews from events on this lane.
//
// A listener without GitHub's webhook publishes neither, and Dispatch asks GitHub to send a
// missed delivery again rather than publish it itself. The deny refuses a direct publish on
// either lane by a session on a host. A caller of /v1/messages/publish uses the listener's user,
// including a listener beside Dispatch or one receiving webhooks. Those users hold a source
// lane, so the publish route refuses a topic under either lane by name on every listener.
// The deny is in PublishDeny, so a hub's static user (packages/envoy/infra/core renders it) and a
// connection the auth service admits (internal/cipher/natscallout encodes it) both carry it.
//
// The deny alone does not stop a session on a shared host user from posing as Dispatch or as
// GitHub. listenerGrant allows the stream's create and update ($JS.API.STREAM.CREATE and
// STREAM.UPDATE on ENVOY_NOTIFICATIONS), so every grant built on it but Edge holds both: Listener,
// ListenerHost, WebhookListener, WebhookListenerHost, Dispatch and Host. Edge takes both off its
// list. No session shares the user of the first five. Host is the grant of the user that a host's
// listener and every session on the host share. Such a session can update the stream to add a
// subject transform, or a Sources entry with transforms, and then publish on a subject the deny
// allows. The stream stores that message under Dispatch's lane or GitHub's, and the Legion daemon
// trusts it there. No other session can: SessionPattern and Session hold no stream call, so
// neither a session of a hub's shared session user nor a session the auth service admits can
// change the stream. The gap stays open until the sessions of a host connect through the auth
// service and hold Session in place of the shared host user (dispatch://INFRA-840).
const (
	dispatchLane = bus.DispatchTopicPrefix + ">"
	githubLane   = contracts.GithubTopicPrefix + ">"
)

// WebhookListener is the grant of the listener that receives GitHub's webhook (its ENVOY_WEBHOOKS
// names github), as machine machineID: Listener with GitHub's lane (githubLane) taken off its
// publish deny, and with publish on cievidence.RevisionsSubjects. That listener's webhook route and
// CI summary loop publish every GitHub event, and no other listener may; its revision loop
// publishes each head's CI evidence revisions, and only WebhookListenerHost besides it may. It
// gains no revisions read permission and still denies Dispatch's lane. The auth service answers a
// service of the kind webhook-listener with it (internal/cipher/natscallout).
func WebhookListener(machineID string) Permissions {
	grant := publishing(Listener(machineID), githubLane)
	grant.Publish = append(grant.Publish, cievidence.RevisionsSubjects)
	return grant
}

// WebhookListenerHost is the grant of the user of the listener that receives GitHub's webhook, as
// machine machineID, when that user is the listener's own static user, one no session shares:
// ListenerHost with GitHub's lane taken off its publish deny and publish on
// cievidence.RevisionsSubjects. It gains no revisions read permission and still denies Dispatch's
// lane. A gcp:NatsHub user with listenerMachineId and githubWebhook holds it
// (packages/envoy/infra/core, WebhookListenerHostPermissions).
func WebhookListenerHost(machineID string) Permissions {
	grant := publishing(ListenerHost(machineID), githubLane)
	grant.Publish = append(grant.Publish, cievidence.RevisionsSubjects)
	return grant
}

// publishing is grant with lane taken off its publish deny: the grant of lane's one publisher.
// listenerGrant builds the deny afresh at each call, so this changes no other grant.
func publishing(grant Permissions, lane string) Permissions {
	grant.PublishDeny = slices.DeleteFunc(grant.PublishDeny, func(entry string) bool { return entry == lane })
	return grant
}
