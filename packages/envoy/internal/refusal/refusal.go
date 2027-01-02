// Package refusal holds every cause under which the listener counts a refused registration
// (POST /v1/interests/subscribe) in envoy_registrations_refused_total. A cause is made only by its
// declaration here, which also lists it in Causes. docs/architecture.md, "Registration refusals",
// says how each arises.
package refusal

import (
	"fmt"
	"slices"

	"github.com/sjawhar/envoy/internal/metrics"
)

// Cause is one cause of a refused registration. The zero Cause is not in Causes and counts under
// metrics.Other.
type Cause struct {
	name      string
	faultOnly bool
}

var causes []Cause

func newCause(name string, faultOnly bool) Cause {
	if name == metrics.Other {
		panic(fmt.Sprintf("refusal: a cause is named %q, the label that counts what has no cause", name))
	}
	cause := Cause{name: name, faultOnly: faultOnly}
	causes = append(causes, cause)
	return cause
}

var (
	NotReady                  = newCause("not_ready", false)
	HostNotAllowed            = newCause("host_not_allowed", false)
	ContentTypeNotJSON        = newCause("content_type_not_json", false)
	CallerAddressMissing      = newCause("caller_address_missing", false)
	ProxiedWithoutBrokerToken = newCause("proxied_without_broker_token", false)
	TokensOpening             = newCause("tokens_opening", true)
	BrokerUnreachable         = newCause("broker_unreachable", false)
	RateLimited               = newCause("rate_limited", false)
	TokenCheckFailed          = newCause("token_check_failed", false)
	TokenNotActive            = newCause("token_not_active", false)
	TokenRefused              = newCause("token_refused", false)
	MembershipHeld            = newCause("membership_held", false)
	MembershipLapsed          = newCause("membership_lapsed", false)
	DelegationOnly            = newCause("delegation_only", false)
	TokenNotAdmitted          = newCause("token_not_admitted", false)
	EdgeCredential            = newCause("edge_credential_refused", false)
	IdentityIssuerUnavailable = newCause("identity_issuer_unavailable", false)
	IdentityToken             = newCause("identity_token_refused", false)
	ServiceEnded              = newCause("service_ended", false)
	ServiceEndUnknown         = newCause("service_end_unknown", false)
	BrokerTokenRequired       = newCause("broker_token_required", false)
	Unauthorized              = newCause("unauthorized", false)
	Method                    = newCause("method", false)
	BodyTooLarge              = newCause("body_too_large", false)
	InvalidJSON               = newCause("invalid_json", false)
	SessionIDMissing          = newCause("session_id_missing", false)
	SessionIDReserved         = newCause("session_id_reserved", false)
	SessionNotBound           = newCause("session_not_bound", false)
	Port                      = newCause("port", false)
	TopicNotInProject         = newCause("topic_not_in_project", false)
	RepositoryNotInProject    = newCause("repository_not_in_project", false)
	RepositoriesUnknown       = newCause("repositories_unknown", false)
	PrivateProjectsUnknown    = newCause("private_projects_unknown", true)
	RegistrationNotProven     = newCause("registration_not_proven", false)
	RegistrationMoveRefused   = newCause("registration_move_refused", false)
	KnownRecordUnreadable     = newCause("known_record_unreadable", false)
	EdgeBusUnavailable        = newCause("edge_bus_unavailable", true)
	EdgeReleaseFailed         = newCause("edge_release_failed", false)
	RegistrationRepairFailed  = newCause("registration_repair_failed", true)
	NotRequested              = newCause("not_requested", false)
	InvalidSessionID          = newCause("invalid_session_id", false)
	ConsumerError             = newCause("consumer_error", true)
	NoGrant                   = newCause("no_grant", false)
	TooLarge                  = newCause("too_large", false)
	ConsumerLimit             = newCause("consumer_limit", true)
	PathTooOld                = newCause("path_too_old", false)
	PathElsewhere             = newCause("path_elsewhere", false)
	PathUnknown               = newCause("path_unknown", false)
	RegistryUnavailable       = newCause("registry_unavailable", true)
	StoreUnavailable          = newCause("store_unavailable", true)
	InterestPlanConflict      = newCause("interest_plan_conflict", true)
	AnswerUnrecorded          = newCause("answer_unrecorded", true)
	AnswerStoreError          = newCause("answer_store_error", true)
)

// Causes returns every cause, in declaration order.
func Causes() []Cause { return slices.Clone(causes) }

// String returns the cause's name: its label in the counter, and its reason in an answer that
// carries one.
func (c Cause) String() string { return c.name }

// FaultOnly reports whether no listener process makes the cause without a fault.
func (c Cause) FaultOnly() bool { return c.faultOnly }
