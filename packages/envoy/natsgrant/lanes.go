package natsgrant

import (
	"slices"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
)

// The three lanes of notifications.> that one user alone publishes. listenerGrant's publish deny
// names all three. The grant of a lane's own publisher takes that lane off its deny (publishing),
// and Dispatch's takes the CI lane off too, whose readers trust no message without the webhook
// listener's signature (Dispatch's comment says why):
//   - Dispatch's lane: Dispatch's user (Dispatch). envoy-dispatch's outbox publishes every issue,
//     document and project event there. The Legion daemon trusts an event there as Dispatch's.
//   - GitHub's lane: the user of the listener that receives GitHub's webhook (WebhookListener,
//     WebhookListenerHost). That listener's webhook route and its CI summary loop publish every
//     GitHub event. The Legion daemon applies a merge and a deciding review from an event there.
//   - The CI lane (contracts.CITopicPrefix): the same user. That listener's webhook route publishes
//     each GitHub workflow_job delivery there, raw and signed with the listener's key, and the
//     event store reads it as GitHub's once the signature verifies (contracts.VerifyCIMessage).
//
// No other program publishes any of the three. A listener without GitHub's webhook publishes
// neither GitHub's lane nor the CI lane, and Dispatch asks GitHub to send a missed delivery again
// rather than publish it itself. So the deny refuses a direct publish on each lane by a session on
// a host. A caller of a listener's /v1/messages/publish publishes with the listener's user, so the
// deny covers that caller too, except on the listener whose user publishes that lane: the one
// beside envoy-dispatch, which shares Dispatch's user, and the webhook listener. No grant can
// refuse that caller there, so the publish route refuses a topic under each lane by name on every
// listener, and publishes nothing (cmd/listener/api.go, publisherLanes).
// The deny is in PublishDeny, so a hub's static user (packages/envoy/infra/core renders it) and a
// connection the auth service admits (internal/cipher/natscallout encodes it) both carry it.
//
// The deny alone does not stop a session on a shared host user from posing as Dispatch, as GitHub
// or as the CI lane's publisher. listenerGrant allows the notification stream's create and update
// ($JS.API.STREAM.CREATE and STREAM.UPDATE on ENVOY_NOTIFICATIONS), so every grant built on it but
// Edge holds both: Listener, ListenerHost, WebhookListener, WebhookListenerHost, Dispatch and Host.
// Edge takes both off its list. No session shares the user of the first five. Host is the grant of
// the user that a host's listener and every session on the host share. Such a session can update
// the stream to add a subject transform, or a Sources entry with transforms, and then publish on a
// subject the deny allows: the stream stores that message under Dispatch's lane or GitHub's, and
// the Legion daemon trusts it there. It can instead add a republish whose destination is under
// notifications.ci.: the CI events stream, ENVOY_CI_EVENTS, captures the republished message and
// stores it, though no grant here may create or update that stream itself. And any grant that
// holds a JetStream API request, Host among them, can have the server store a JetStream answer on
// a reply subject of its choosing, under any of the three lanes (operatorReleased's comment says
// which grants can choose the stored bytes). No other session can change the stream: SessionPattern
// and Session hold no stream call and no JetStream API request, so neither a session of a hub's
// shared session user nor a session the auth service admits can. On Dispatch's lane and GitHub's
// the gap stays open until each session of a host connects through the auth service with its own
// broker token, holding Session in place of the host user it shares with the listener. On the CI
// lane every reader refuses such a message, which carries no signature of the webhook listener's
// key, and none stands in for the listener's copy of a delivery (bus.Client.PublishCI reads the
// record a duplicate names); such messages still take the stream's room, and a stream they
// fill refuses the listener's own publishes, each answered 503. The same update reads the CI lane:
// a Sources entry naming ENVOY_CI_EVENTS copies its stored messages, raw workflow_job bodies
// included, into the notification stream, which these grants may read.
const (
	dispatchLane = bus.DispatchTopicPrefix + ">"
	githubLane   = contracts.GithubTopicPrefix + ">"
	ciLane       = contracts.CITopicPrefix + ">"
)

// WebhookListener is the grant of the listener that receives GitHub's webhook (its ENVOY_WEBHOOKS
// names github), as machine machineID: Listener as webhookListener changes it. That listener's
// webhook route and CI summary loop publish every GitHub event, and no other listener may. The set
// still denies Dispatch's lane. The auth service answers a service of the kind webhook-listener
// with it (internal/cipher/natscallout).
func WebhookListener(machineID string) Permissions {
	return webhookListener(Listener(machineID))
}

// WebhookListenerHost is the grant of the user of the listener that receives GitHub's webhook, as
// machine machineID, when that user is the listener's own static user, one no session shares:
// ListenerHost as webhookListener changes it. The set still denies Dispatch's lane. A gcp:NatsHub
// user with listenerMachineId and githubWebhook holds it (packages/envoy/infra/core,
// WebhookListenerHostPermissions).
func WebhookListenerHost(machineID string) Permissions {
	return webhookListener(ListenerHost(machineID))
}

// webhookListener is grant, a listener's, as the listener that receives GitHub's webhook holds it:
// GitHub's lane and the CI lane (githubLane, ciLane) taken off its publish deny, and the CI events
// stream's info and stored-message read ($JS.API.STREAM.INFO.ENVOY_CI_EVENTS,
// $JS.API.STREAM.MSG.GET.ENVOY_CI_EVENTS) added last to its publish. A CI publish that draws "no
// responders" reads that info (bus.Client.sendStored): a stream there whose subjects capture the
// publish's, as during its leader change, has it sent again, and a stream that is gone has it fail
// after that one send. Refused the read, the publish fails after that one send as well, with the
// refusal logged as one ERROR line, and a leader change of the stream then fails each delivery 503
// rather than sending it again. A CI publish the stream answers as a duplicate reads the record it
// names (bus.Client.PublishCI), so a record another client stored under the delivery's message id
// is not taken for the listener's copy; refused that read, each such delivery fails 503. Both
// reads answer, create or change nothing else.
func webhookListener(grant Permissions) Permissions {
	grant = publishing(grant, githubLane, ciLane)
	grant.Publish = append(grant.Publish, jsAPI+"STREAM.INFO."+bus.CIEventsStream, jsAPI+"STREAM.MSG.GET."+bus.CIEventsStream)
	return grant
}

// publishing is grant with lanes taken off its publish deny: the grant of those lanes' one
// publisher. listenerGrant builds the deny afresh at each call, so this changes no other grant.
func publishing(grant Permissions, lanes ...string) Permissions {
	grant.PublishDeny = slices.DeleteFunc(grant.PublishDeny, func(entry string) bool { return slices.Contains(lanes, entry) })
	return grant
}
