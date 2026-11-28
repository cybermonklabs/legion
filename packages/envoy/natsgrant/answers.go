package natsgrant

import (
	"slices"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
)

// The answers in this file are the grants the auth service (internal/cipher/natscallout) answers a
// connection with and no hub renders for a static user. Each is a set a hub renders (Listener,
// WebhookListener, Dispatch, Measure, JSRead, Operator) with what a hub that stores the private
// projects' messages needs: the private forms (contracts.PrivateSubject) for the users that see
// every project, and the private projects bucket (bus.PrivateProjectsBucket) for Dispatch and the
// listeners alone. The rendered sets stay as they are, since a hub of static users carries no
// private project. The daemon's answers, WithinProjects and DaemonAnswer, are in daemon.go.

// ListenerAnswer is the auth service's answer to a listener entry of machine machineID: Listener
// with every project's private form added (withPrivateForms) and the read and the watch of the
// private projects bucket (KVRead), in which each private project's key names who sees it. The
// listener holds no write to that bucket: Dispatch alone writes it. It keeps Listener's deny of
// Dispatch's lane and GitHub's lane and adds the private form of each.
func ListenerAnswer(machineID string) Permissions {
	return withPrivateForms(Listener(machineID), machineID, KVRead(bus.PrivateProjectsBucket))
}

// WebhookListenerAnswer is the auth service's answer to a webhook-listener entry of machine
// machineID: ListenerAnswer's additions over WebhookListener, so the listener that receives
// GitHub's webhook publishes GitHub's lane in both forms and denies Dispatch's lane in both.
func WebhookListenerAnswer(machineID string) Permissions {
	return withPrivateForms(WebhookListener(machineID), machineID, KVRead(bus.PrivateProjectsBucket))
}

// DispatchAnswer is the auth service's answer to Dispatch's entry, whose user envoy-dispatch and
// the envoy-listener beside it of machine machineID share: Dispatch with every project's private
// form added (withPrivateForms), the private role lanes in both queue groups among them for that
// listener, and every call nats.go's KV makes on the private projects bucket (KVWrite): its
// create, its update, the read, write and delete of its keys, and the watch that lists them.
// Dispatch makes the bucket (bus.EnsureKeyValue) and writes each private project's key. It keeps
// Dispatch's deny of GitHub's lane and of the listener's resume lane and adds the private form of
// each.
func DispatchAnswer(machineID string) Permissions {
	return withPrivateForms(Dispatch(machineID), machineID, KVWrite(bus.PrivateProjectsBucket))
}

// withPrivateForms is grant, the set of a listener of machine machineID or of Dispatch's user, with
// the private form of every project added beside what it holds in the public form: the publish of
// every project's private notifications (private.*.notifications.>), then bucketCalls, the calls
// the holder makes on the private projects bucket, and the subscribe of the private role lanes
// (private.*.notifications.role.>) in the machine's queue group (bus.ListenerQueue) and in the one
// every listener shares (bus.RoleLaneQueue), as grant subscribes the public role lanes. Its publish
// deny gains the private form of each entry it holds, after them, so a lane grant may not publish
// in the public form it may not publish in the private form either (R2 of dispatch://INFRA-6180).
func withPrivateForms(grant Permissions, machineID string, bucketCalls []string) Permissions {
	roleLanes := everyPrivateProject(contracts.RoleTopicPrefix + ">")
	deny := slices.Clone(grant.PublishDeny)
	for _, entry := range grant.PublishDeny {
		deny = append(deny, everyPrivateProject(entry))
	}
	return Permissions{
		Publish:       slices.Concat(grant.Publish, []string{everyPrivateProject(bus.NotificationTopicPrefix + ">")}, bucketCalls),
		Subscribe:     slices.Concat(grant.Subscribe, []string{roleLanes + " " + bus.ListenerQueue(machineID), roleLanes + " " + bus.RoleLaneQueue}),
		PublishDeny:   deny,
		SubscribeDeny: grant.SubscribeDeny,
	}
}

// everyPrivateProject is subject in the private form of every project, private.*.<subject>: an
// entry of an answer whose holder sees every project (Dispatch, the listeners) or is held to no
// project (the * daemon, DaemonAnswer).
func everyPrivateProject(subject string) string {
	return contracts.PrivateSubject("*", subject)
}

// MeasureAnswer is the auth service's answer to the measurement job: Measure with every JetStream
// API call on the private projects bucket's stream denied (withPrivateProjectsStreamDenied), which
// its STREAM.INFO.* and CONSUMER.INFO.*.* would otherwise reach.
func MeasureAnswer() Permissions {
	return withPrivateProjectsStreamDenied(Measure())
}

// JSReadAnswer is the auth service's answer to the JetStream reader: JSRead with every JetStream
// API call on the private projects bucket's stream denied (withPrivateProjectsStreamDenied), which
// its STREAM.INFO.* and CONSUMER.INFO.*.* would otherwise reach.
func JSReadAnswer() Permissions {
	return withPrivateProjectsStreamDenied(JSRead())
}

// OperatorAnswer is the auth service's answer to the operator in phase: Operator(phase) with every
// JetStream API call on the private projects bucket's stream denied
// (withPrivateProjectsStreamDenied), which each phase's wildcards over every stream reach (the
// stream deletes and consumer deletes of the held phase among them). Operator itself does not
// change.
func OperatorAnswer(phase OperatorPhase) Permissions {
	return withPrivateProjectsStreamDenied(Operator(phase))
}

// withPrivateProjectsStreamDenied is grant with a publish deny of every JetStream API call on the
// private projects bucket's stream (KV_ and bus.PrivateProjectsBucket) after its own. A call names
// its stream as the third token after $JS.API. (STREAM.INFO.<stream>,
// CONSUMER.INFO.<stream>.<consumer>) or, when its verb is three tokens, the fourth
// (STREAM.MSG.GET.<stream>, CONSUMER.DURABLE.CREATE.<stream>.<consumer>), with or without tokens
// after it, so four entries deny every call.
func withPrivateProjectsStreamDenied(grant Permissions) Permissions {
	stream := kvStream + bus.PrivateProjectsBucket
	grant.PublishDeny = append(grant.PublishDeny,
		jsAPI+"*.*."+stream,
		jsAPI+"*.*."+stream+".>",
		jsAPI+"*.*.*."+stream,
		jsAPI+"*.*.*."+stream+".>",
	)
	return grant
}
