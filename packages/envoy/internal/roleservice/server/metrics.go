package server

import (
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
)

// SendsMetric counts each send that the service took, once, by the caller's kind, outcome and reason.
// The kind is that of the caller that a listener speaks for, once the send proves it and where a
// listener may send for that kind, else that of the subject, or "unknown" where the subject names no
// caller. The outcome is the send answer's own, or "error" for a send answered with an error status or
// with nothing. The reason is a word of sendReasons: a refusal's is the wire's, and an unavailable
// send's says more than the wire, which leaves it empty for causes that an operator must tell apart.
const SendsMetric = "envoy_role_service_sends_total"

// ReadyMetric is 1 while /readyz answers 200, and 0 while it does not.
const ReadyMetric = "envoy_role_service_ready"

// ServersMetric is 1 for each set of NATS servers to which the replica has its connections and where it has opened the
// stores. /readyz does not say it of the native servers: a replica without them is ready, unless the rule of the NATS
// versions refuses their build. On one set both values are those of that set.
const ServersMetric = "envoy_role_service_servers_connected"

const (
	logServers    = "log"
	nativeServers = "native"
)

const outcomeError = "error"

const unknownCaller = "unknown"

var callerKinds = []string{
	native.RoleCallerSession, native.RoleCallerListener, native.RoleCallerDispatch, native.RoleCallerDaemon, native.RoleCallerOperator,
	native.RoleCallerUnnamed,
}

const (
	noReason = ""

	noConnection          = "no_connection"
	noListener            = "no_listener"
	noAnswer              = "no_answer"
	tooManySends          = "too_many_sends"
	storesUnavailable     = "stores_unavailable"
	storesMaybeStored     = "stores_maybe_stored"
	listenerServes        = "listener_serves"
	unreadableAnswer      = "unreadable_answer"
	listenerUnavailable   = "listener_unavailable"
	listenerMaybeStored   = "listener_maybe_stored"
	listenerFailed        = "listener_failed"
	listenerPublishDenied = "listener_publish_denied"

	invalidRequest  = "invalid_request"
	foreignReply    = "foreign_reply"
	listenerRefused = "listener_refused"
)

var sendReasons = map[string][]string{
	native.RoleSendOutcomeDelivered: {noReason},
	native.RoleSendOutcomeStored:    {noReason},
	native.RoleSendOutcomeRefused: {
		native.RoleSendRefusalSessionStopped, native.RoleSendRefusalUnclaimed, native.RoleSendRefusalHolderLapsed,
		native.RoleSendRefusalSenderMismatch, native.RoleSendRefusalForbiddenCaller, native.RoleSendRefusalTopicNotInProject,
		native.RoleSendRefusalForbiddenMode, native.RoleSendRefusalNoSourceSession, native.RoleSendRefusalTooLarge,
		native.RoleSendRefusalKeyTaken,
	},
	native.RoleSendOutcomeUnavailable: {
		noConnection, noListener, noAnswer, tooManySends, unreadableAnswer, native.RoleUnavailableSenderRateLimited,
		listenerUnavailable, listenerMaybeStored, listenerFailed, listenerPublishDenied, storesUnavailable, storesMaybeStored, listenerServes,
	},
	native.RoleSendOutcomeEnded: {rolelease.EndExpired, rolelease.EndRefused},
	outcomeError:                {invalidRequest, foreignReply, listenerRefused},
}

// Sends counts sends on SendsMetric. Whoever decides a send counts it: the endpoint what it turns
// away, and the Sender what it is given.
type Sends struct{ counter *metrics.Counter }

// NewSends registers the count, with every kind of caller, outcome and reason at 0.
func NewSends(registry *metrics.Registry) *Sends {
	s := &Sends{registry.NewCounter(SendsMetric, "Role sends that the role service took, by the kind of the caller, by outcome and by the reason that the service decided it for.")}
	for outcome, reasons := range sendReasons {
		for _, reason := range reasons {
			for _, kind := range callerKinds {
				s.counter.Declare(labels(kind, outcome, reason)...)
			}
		}
	}
	s.counter.Declare(labels(unknownCaller, outcomeError, foreignReply)...)
	return s
}

func (s *Sends) count(kind, outcome, reason string) {
	s.counter.Inc(labels(kind, outcome, reason)...)
}

func labels(kind, outcome, reason string) [][2]string {
	return [][2]string{{"caller_kind", kind}, {"outcome", outcome}, {"reason", reason}}
}
