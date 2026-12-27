package server

import (
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
)

// SendsMetric counts each send that the service took, once, by outcome and reason. The outcome is
// the send answer's own, or "error" for a send answered with an error status or with nothing. The
// reason is a word of sendReasons: a refusal's is the wire's, and an unavailable send's says more
// than the wire, which leaves it empty for causes that an operator must tell apart.
const SendsMetric = "envoy_role_service_sends_total"

// ReadyMetric is 1 while /readyz answers 200, and 0 while it does not.
const ReadyMetric = "envoy_role_service_ready"

const outcomeError = "error"

const (
	noReason = ""

	noConnection          = "no_connection"
	noListener            = "no_listener"
	noAnswer              = "no_answer"
	tooManySends          = "too_many_sends"
	storesUnavailable     = "stores_unavailable"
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
		listenerUnavailable, listenerMaybeStored, listenerFailed, listenerPublishDenied, storesUnavailable,
	},
	native.RoleSendOutcomeEnded: {rolelease.EndExpired, rolelease.EndRefused},
	outcomeError:                {invalidRequest, foreignReply, listenerRefused},
}

// Sends counts sends on SendsMetric. Whoever decides a send counts it: the endpoint what it turns
// away, and the Sender what it is given.
type Sends struct{ counter *metrics.Counter }

// NewSends registers the count, with every outcome and reason at 0.
func NewSends(registry *metrics.Registry) *Sends {
	s := &Sends{registry.NewCounter(SendsMetric, "Role sends that the role service took, by outcome and by the reason that the service decided it for.")}
	for outcome, reasons := range sendReasons {
		for _, reason := range reasons {
			s.counter.Declare(labels(outcome, reason)...)
		}
	}
	return s
}

func (s *Sends) count(outcome, reason string) { s.counter.Inc(labels(outcome, reason)...) }

func labels(outcome, reason string) [][2]string {
	return [][2]string{{"outcome", outcome}, {"reason", reason}}
}
