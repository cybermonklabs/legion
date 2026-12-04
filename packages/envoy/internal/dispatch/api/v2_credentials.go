package api

// v2_credentials.go is the credential pages' routes of /api/v2 (R1 of dispatch://INFRA-4071/spec):
// the credential requests waiting on the caller and the state route their approve, deny and
// dismiss become, the machine-login lookup, the grants and the machine logins the caller
// may revoke, and the caller's own sign-ins, each a relay to the secrets broker.
// A broker list, which the broker does
// not page, is sliced by Dispatch into the envelope. A revoke is a DELETE (the route map's J5),
// answering 204, or 200 tokens_ended for a sign-in. A refusal the broker answers is named
// under the code the route declares for it, with Dispatch's fixed message for that code and the
// members the broker's refusal carries beside its message (brokerRefusalV2, brokerFixedMessages),
// where /api/v1 relays the broker's own code at the broker's own status under the same message:
// the broker's words are never repeated. /api/v2 answers its refusals of Dispatch's own
// ServiceAccount token at 502, and its RATE_LIMITED, which spends the bucket of the
// address Dispatch calls from before any token is verified, at 503,
// and a code the route does not declare as 502 AGENT_SECRETS_REFUSAL_UNDECLARED
// (relayBrokerRefusalV2, R7). An id the broker holds no record of answers the broker's own 404
// under one code of its object (R7). A decision whose code reads its record already in the state
// sent, from a caller the broker would let decide it, is the no-op of R8: 200 with that record,
// and nothing relayed. A deny of a service's machine login that the code's lookup read already
// denied is relayed, and the broker's 409 RECORD_TERMINAL is answered as that no-op, 200 with the
// login as the lookup read it (putCredentialRequestStateV2). Any other decision that names a code
// is answered with the record its code reads once the broker decided, not the broker's decision
// answer. A decision relays the code, where /api/v1 relays a Dispatch sign-in's scopes on an
// approval too (decisionFor), so the broker refuses a sign-in's approval here 400 SCOPES_REQUIRED.
// And the requests waiting on the caller are 404 FEATURE_OFF on a Dispatch with no broker, where
// /api/v1 answers null (listCredentialRequestsV2).

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strconv"

	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/wire"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/cipher"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// The refusals of the broker's ids a credential route's path names (R7), and of a
// credential route's relay to the secrets broker (brokerRefusals).
var (
	credentialRequestMissingRefusal = apicode.Refusal{Condition: apicode.CredentialRequestMissing, Code: apicode.CredentialRequestNotFound}
	credentialGrantMissingRefusal   = apicode.Refusal{Condition: apicode.CredentialGrantMissing, Code: apicode.CredentialGrantNotFound}
	machineLoginMissingRefusal      = apicode.Refusal{Condition: apicode.MachineLoginMissing, Code: apicode.MachineLoginNotFound}
	signinMissingRefusal            = apicode.Refusal{Condition: apicode.SigninMissing, Code: apicode.SigninNotFound}
	brokerUnconfiguredRefusal       = apicode.Refusal{Condition: apicode.BrokerUnconfigured, Code: apicode.FeatureOff}
	brokerUnreachableRefusal        = apicode.Refusal{Condition: apicode.BrokerUnreachable, Code: apicode.AgentSecretsUnavailable}
	accountTokenUnreadableRefusal   = apicode.Refusal{Condition: apicode.ServiceAccountTokenUnreadable, Code: apicode.AgentSecretsAccountTokenUnreadable}
	brokerRefusalUndeclaredRefusal  = apicode.Refusal{Condition: apicode.BrokerRefusalUndeclared, Code: apicode.AgentSecretsRefusalUndeclared}
)

// The refusals the secrets broker answers on the routes the credential handlers call, each the
// broker's code relayed from it, answered under that code at the broker's own status.
var (
	brokerApproverAccountInputRefusal     = apicode.Refusal{Condition: apicode.BrokerApproverAccountInput, Code: apicode.ApproverAccountInput}
	brokerApproverIsGroupRefusal          = apicode.Refusal{Condition: apicode.BrokerApproverIsGroup, Code: apicode.ApproverIsGroup}
	brokerApproverReplacedRefusal         = apicode.Refusal{Condition: apicode.BrokerApproverReplaced, Code: apicode.ApproverReplaced}
	brokerApproverRequiredRefusal         = apicode.Refusal{Condition: apicode.BrokerApproverRequired, Code: apicode.ApproverRequired}
	brokerBrowserSignInRequiredRefusal    = apicode.Refusal{Condition: apicode.BrokerBrowserSignInRequired, Code: apicode.BrowserSignInRequired}
	brokerCodeMismatchRefusal             = apicode.Refusal{Condition: apicode.BrokerCodeMismatch, Code: apicode.CodeMismatch}
	brokerCodeRequiredRefusal             = apicode.Refusal{Condition: apicode.BrokerCodeRequired, Code: apicode.CodeRequired}
	brokerCredentialIDInputRefusal        = apicode.Refusal{Condition: apicode.BrokerCredentialIDInput, Code: apicode.CredentialIDInput}
	brokerDecideOnBrokerPageRefusal       = apicode.Refusal{Condition: apicode.BrokerDecideOnBrokerPage, Code: apicode.DecideOnBrokerPage}
	brokerDispatchSigninOffRefusal        = apicode.Refusal{Condition: apicode.BrokerDispatchSigninOff, Code: apicode.DispatchSigninOff}
	brokerGrantIDInputRefusal             = apicode.Refusal{Condition: apicode.BrokerGrantIDInput, Code: apicode.GrantIDInput}
	brokerGrantMovingRefusal              = apicode.Refusal{Condition: apicode.BrokerGrantMoving, Code: apicode.GrantMoving}
	brokerInternalRefusal                 = apicode.Refusal{Condition: apicode.BrokerInternal, Code: apicode.InternalError}
	brokerInvalidDecisionRefusal          = apicode.Refusal{Condition: apicode.BrokerInvalidDecision, Code: apicode.InvalidDecision}
	brokerInvalidDismissalRefusal         = apicode.Refusal{Condition: apicode.BrokerInvalidDismissal, Code: apicode.InvalidDismissal}
	brokerInvalidLookupRefusal            = apicode.Refusal{Condition: apicode.BrokerInvalidLookup, Code: apicode.InvalidLookup}
	brokerInvalidRevokeRefusal            = apicode.Refusal{Condition: apicode.BrokerInvalidRevoke, Code: apicode.InvalidRevoke}
	brokerJudgeDecidesRefusal             = apicode.Refusal{Condition: apicode.BrokerJudgeDecides, Code: apicode.JudgeDecides}
	brokerKeyBindsReadTokenRefusal        = apicode.Refusal{Condition: apicode.BrokerKeyBindsReadToken, Code: apicode.KeyBindsReadToken}
	brokerKeyHoldsLiveCredentialRefusal   = apicode.Refusal{Condition: apicode.BrokerKeyHoldsLiveCredential, Code: apicode.KeyHoldsLiveCredential}
	brokerMemberKindUncheckableRefusal    = apicode.Refusal{Condition: apicode.BrokerMemberKindUncheckable, Code: apicode.MemberKindUncheckable}
	brokerNoSuchCodeRefusal               = apicode.Refusal{Condition: apicode.BrokerNoSuchCode, Code: apicode.NoSuchCode}
	brokerNotApproverRefusal              = apicode.Refusal{Condition: apicode.BrokerNotApprover, Code: apicode.NotApprover}
	brokerPersonRequiredRefusal           = apicode.Refusal{Condition: apicode.BrokerPersonRequired, Code: apicode.PersonRequired}
	brokerProjectAccessUnavailableRefusal = apicode.Refusal{Condition: apicode.BrokerProjectAccessUnavailable, Code: apicode.ProjectAccessUnavailable}
	brokerRecordIDInputRefusal            = apicode.Refusal{Condition: apicode.BrokerRecordIDInput, Code: apicode.RecordIDInput}
	brokerRecordPendingRefusal            = apicode.Refusal{Condition: apicode.BrokerRecordPending, Code: apicode.RecordPending}
	brokerRecordTerminalRefusal           = apicode.Refusal{Condition: apicode.BrokerRecordTerminal, Code: apicode.RecordTerminal}
	brokerRequestEndedRefusal             = apicode.Refusal{Condition: apicode.BrokerRequestEnded, Code: apicode.RequestEnded}
	brokerRequestTooLargeRefusal          = apicode.Refusal{Condition: apicode.BrokerRequestTooLarge, Code: apicode.RequestTooLarge}
	brokerScopeNotAskedRefusal            = apicode.Refusal{Condition: apicode.BrokerScopeNotAsked, Code: apicode.ScopeNotAsked}
	brokerScopeNotConsentableRefusal      = apicode.Refusal{Condition: apicode.BrokerScopeNotConsentable, Code: apicode.ScopeNotConsentable}
	brokerScopesOnDenialRefusal           = apicode.Refusal{Condition: apicode.BrokerScopesOnDenial, Code: apicode.ScopesOnDenial}
	brokerScopesRequiredRefusal           = apicode.Refusal{Condition: apicode.BrokerScopesRequired, Code: apicode.ScopesRequired}
	brokerServiceLogsInWithTokenRefusal   = apicode.Refusal{Condition: apicode.BrokerServiceLogsInWithToken, Code: apicode.ServiceLogsInWithToken}
	brokerSigninIDInputRefusal            = apicode.Refusal{Condition: apicode.BrokerSigninIDInput, Code: apicode.SigninIDInput}
	brokerStateInputRefusal               = apicode.Refusal{Condition: apicode.BrokerStateInput, Code: apicode.StateInput}
)

// brokerAccountRefusal is a refusal the broker answers Dispatch's own call with before the route
// runs (brokerAccountRefusals): the status the broker answers it at, and the refusal /api/v2
// answers it as, under the broker's code at a status of its own (apicode.AccountLacksPower and
// apicode.RateLimited say why).
type brokerAccountRefusal struct {
	BrokerStatus int
	Refusal      apicode.Refusal
}

// brokerAccountRefusals are the refusals the broker answers Dispatch's own call with before the
// route runs, on every broker route a credential handler calls,
// so every call declares them: RATE_LIMITED, which spends the bucket
// of the address Dispatch calls from before any token is verified, and the refusals of Dispatch's
// own ServiceAccount token.
var brokerAccountRefusals = []brokerAccountRefusal{
	{http.StatusForbidden, apicode.Refusal{Condition: apicode.BrokerAccountLacksPower, Code: apicode.AccountLacksPower}},
	{http.StatusForbidden, apicode.Refusal{Condition: apicode.BrokerAccountNotListed, Code: apicode.AccountNotListed}},
	{http.StatusUnauthorized, apicode.Refusal{Condition: apicode.BrokerAccountTokenExpired, Code: apicode.AccountTokenExpired}},
	{http.StatusUnauthorized, apicode.Refusal{Condition: apicode.BrokerAccountTokenInvalid, Code: apicode.AccountTokenInvalid}},
	{http.StatusUnauthorized, apicode.Refusal{Condition: apicode.BrokerAccountTokenTooLongLived, Code: apicode.AccountTokenTooLongLived}},
	{http.StatusUnauthorized, apicode.Refusal{Condition: apicode.BrokerAccountTokensOff, Code: apicode.AccountTokensOff}},
	{http.StatusTooManyRequests, apicode.Refusal{Condition: apicode.BrokerRateLimited, Code: apicode.RateLimited}},
}

// brokerCall is one call a credential handler makes of the secrets broker: the broker's routes it
// calls, "<method> <pattern>" as the broker's route table writes them, and every refusal the
// broker answers on them, each as the refusal /api/v2 answers it with (relayBrokerRefusalV2).
// Refusals are the refusals of the routes' handler, under the broker's own code at the broker's
// own status, and brokerAccountRefusals are every call's. Missing, where the route's path names
// one of the broker's records, is the refusal of the broker's 404 NOT_FOUND: the not-found code of
// that object (R7). TestTheBrokerCallsDeclareEveryRefusalTheBrokerAnswers holds each call to the
// refusals the broker's source answers on its routes.
type brokerCall struct {
	Routes   []string
	Refusals []apicode.Refusal
	Missing  apicode.Refusal
}

// code is the code /api/v2 answers a refusal of call with that the broker answered at status
// under name, and whether call declares one. The broker answers, at 404, an id it holds no record
// of under the name of apicode.NotFound.
func (call brokerCall) code(status int, name string) (code apicode.Code, declared bool) {
	if status == http.StatusNotFound && name == apicode.NotFound.Name() && !call.Missing.Code.IsZero() {
		return call.Missing.Code, true
	}
	for _, refusal := range call.Refusals {
		if refusal.Code.Name() == name && refusal.Code.Status() == status {
			return refusal.Code, true
		}
	}
	for _, account := range brokerAccountRefusals {
		if account.Refusal.Code.Name() == name && account.BrokerStatus == status {
			return account.Refusal.Code, true
		}
	}
	return code, false
}

// without is call with the refusal of code left out, for a route that answers that refusal of the
// broker otherwise: PUT /api/v2/credential-requests/{id}/state reads the lookup's NO_SUCH_CODE as a
// code that selects no record (lookupMachineRecord) and relays the decision for the broker to
// answer, so its row declares the lookup's refusals without it.
func (call brokerCall) without(code apicode.Code) brokerCall {
	call.Refusals = slices.DeleteFunc(slices.Clone(call.Refusals), func(refusal apicode.Refusal) bool { return refusal.Code == code })
	return call
}

// The calls the credential handlers make of the secrets broker.
var (
	// brokerGrantsCall is Client.Grants.
	brokerGrantsCall = brokerCall{
		Routes:   []string{"GET /v1/grants"},
		Refusals: []apicode.Refusal{brokerApproverIsGroupRefusal, brokerApproverRequiredRefusal, brokerInternalRefusal},
	}
	// brokerRevokeGrantCall is Client.RevokeByApprover.
	brokerRevokeGrantCall = brokerCall{
		Routes: []string{"POST /v1/grants/{id}/revoke-by-approver"},
		Refusals: []apicode.Refusal{
			brokerApproverIsGroupRefusal, brokerApproverRequiredRefusal, brokerGrantIDInputRefusal, brokerGrantMovingRefusal,
			brokerInternalRefusal, brokerInvalidRevokeRefusal, brokerMemberKindUncheckableRefusal, brokerNotApproverRefusal,
			brokerProjectAccessUnavailableRefusal, brokerRequestEndedRefusal, brokerRequestTooLargeRefusal,
		},
		Missing: credentialGrantMissingRefusal,
	}
	// brokerPendingCall is Client.Pending.
	brokerPendingCall = brokerCall{
		Routes: []string{"GET /v1/pending"},
		Refusals: []apicode.Refusal{
			brokerApproverIsGroupRefusal, brokerApproverRequiredRefusal, brokerInternalRefusal, brokerRequestEndedRefusal,
			brokerStateInputRefusal,
		},
	}
	// brokerDecisionCall is Client.Approve and Client.Deny, whose routes answer alike.
	brokerDecisionCall = brokerCall{
		Routes: []string{"POST /v1/credential-requests/{record}/approve", "POST /v1/credential-requests/{record}/deny"},
		Refusals: []apicode.Refusal{
			brokerApproverAccountInputRefusal, brokerApproverIsGroupRefusal, brokerApproverReplacedRefusal, brokerApproverRequiredRefusal,
			brokerBrowserSignInRequiredRefusal,
			brokerCodeMismatchRefusal, brokerCodeRequiredRefusal,
			brokerDecideOnBrokerPageRefusal, brokerDispatchSigninOffRefusal, brokerInternalRefusal, brokerInvalidDecisionRefusal,
			brokerJudgeDecidesRefusal, brokerKeyBindsReadTokenRefusal, brokerKeyHoldsLiveCredentialRefusal,
			brokerMemberKindUncheckableRefusal, brokerNotApproverRefusal, brokerProjectAccessUnavailableRefusal,
			brokerRecordIDInputRefusal, brokerRecordTerminalRefusal, brokerRequestTooLargeRefusal, brokerScopeNotAskedRefusal,
			brokerScopeNotConsentableRefusal, brokerScopesOnDenialRefusal, brokerScopesRequiredRefusal,
			brokerServiceLogsInWithTokenRefusal,
		},
		Missing: credentialRequestMissingRefusal,
	}
	// brokerDismissalCall is Client.Dismiss.
	brokerDismissalCall = brokerCall{
		Routes: []string{"POST /v1/credential-requests/{record}/dismiss"},
		Refusals: []apicode.Refusal{
			brokerApproverIsGroupRefusal, brokerApproverRequiredRefusal, brokerInternalRefusal, brokerInvalidDismissalRefusal,
			brokerMemberKindUncheckableRefusal, brokerNotApproverRefusal, brokerProjectAccessUnavailableRefusal,
			brokerRecordIDInputRefusal, brokerRecordPendingRefusal, brokerRecordTerminalRefusal, brokerRequestTooLargeRefusal,
		},
		Missing: credentialRequestMissingRefusal,
	}
	// brokerLookupCall is Client.MachineLookup.
	brokerLookupCall = brokerCall{
		Routes: []string{"POST /v1/machine-logins/lookup"},
		Refusals: []apicode.Refusal{
			brokerBrowserSignInRequiredRefusal,
			brokerCodeRequiredRefusal, brokerInternalRefusal, brokerInvalidLookupRefusal, brokerNoSuchCodeRefusal,
			brokerRequestTooLargeRefusal,
		},
	}
	// brokerMachineLoginsCall is Client.MachineLogins.
	brokerMachineLoginsCall = brokerCall{
		Routes:   []string{"GET /v1/launcher-credentials"},
		Refusals: []apicode.Refusal{brokerApproverIsGroupRefusal, brokerApproverRequiredRefusal, brokerInternalRefusal},
	}
	// brokerRevokeMachineLoginCall is Client.RevokeMachineLogin.
	brokerRevokeMachineLoginCall = brokerCall{
		Routes: []string{"POST /v1/launcher-credentials/{id}/revoke-by-approver"},
		Refusals: []apicode.Refusal{
			brokerApproverIsGroupRefusal, brokerApproverRequiredRefusal, brokerCredentialIDInputRefusal, brokerInternalRefusal,
			brokerInvalidRevokeRefusal, brokerNotApproverRefusal, brokerRequestTooLargeRefusal,
		},
		Missing: machineLoginMissingRefusal,
	}
	// brokerSignInsCall is Client.SignIns.
	brokerSignInsCall = brokerCall{
		Routes:   []string{"GET /v1/person-signins"},
		Refusals: []apicode.Refusal{brokerInternalRefusal, brokerPersonRequiredRefusal},
	}
	// brokerRevokeSignInCall is Client.RevokeSignIn.
	brokerRevokeSignInCall = brokerCall{
		Routes: []string{"POST /v1/person-signins/{id}/revoke"},
		Refusals: []apicode.Refusal{
			brokerInternalRefusal, brokerInvalidRevokeRefusal, brokerPersonRequiredRefusal, brokerRequestTooLargeRefusal,
			brokerSigninIDInputRefusal,
		},
		Missing: signinMissingRefusal,
	}
)

// brokerCalls is every call a credential handler makes of the secrets broker, which
// brokerMessageOnWire reads where the call is not known: /api/v1 relays a refusal with no call to
// name it (relayBrokerResponse), and a kept refusal is replayed from its stored code and status
// alone (replayedBrokerRefusal). TestEveryDeclaredBrokerCodeHasAFixedMessage holds it to the calls
// the /api/v2 routes make.
var brokerCalls = []brokerCall{
	brokerGrantsCall, brokerRevokeGrantCall, brokerPendingCall, brokerDecisionCall, brokerDismissalCall,
	brokerLookupCall, brokerMachineLoginsCall, brokerRevokeMachineLoginCall, brokerSignInsCall, brokerRevokeSignInCall,
}

// brokerFixedMessages is the message of each refusal a brokerCall declares, by the code /api/v2
// answers it under: Dispatch's own words for what the broker refused, never the broker's, whose
// message may name anything its own system holds (R2 of dispatch://INFRA-7638). Every code of a
// call's Refusals, of brokerAccountRefusals and of a call's Missing has one
// (TestEveryDeclaredBrokerCodeHasAFixedMessage). /api/v1 answers the broker's own code at the
// broker's status under the same message (brokerMessageOnWire).
var brokerFixedMessages = map[apicode.Code]string{
	apicode.AccountLacksPower:         "the secrets broker refused Dispatch's own ServiceAccount token: it lacks the power this call needs",
	apicode.AccountNotListed:          "the secrets broker refused Dispatch's own ServiceAccount token: its account is not one the broker lists",
	apicode.AccountTokenExpired:       "the secrets broker refused Dispatch's own ServiceAccount token: it has expired",
	apicode.AccountTokenInvalid:       "the secrets broker refused Dispatch's own ServiceAccount token: it is not valid",
	apicode.AccountTokenTooLongLived:  "the secrets broker refused Dispatch's own ServiceAccount token: it lives longer than the broker allows",
	apicode.AccountTokensOff:          "the secrets broker accepts no ServiceAccount token from Dispatch",
	apicode.RateLimited:               "the secrets broker is limiting the calls Dispatch makes; try again in a minute",
	apicode.ApproverAccountInput:      "approver_issuer and approver_subject name one account, so both are given or neither is",
	apicode.ApproverIsGroup:           "the approver must be a person, not a group",
	apicode.ApproverReplaced:          "the account that approves this machine login no longer holds the approver's address: approve it again",
	apicode.ApproverRequired:          "an approver is required",
	apicode.BrowserSignInRequired:     "sign in to Dispatch in a browser to confirm or deny this box sign-in",
	apicode.CodeMismatch:              "the confirmation code does not match",
	apicode.CodeRequired:              "a confirmation code is required",
	apicode.CredentialIDInput:         "the credential id is not one the secrets broker accepts",
	apicode.DecideOnBrokerPage:        "a secret request is decided only on the secrets broker's own page, not through Dispatch",
	apicode.DispatchSigninOff:         "Dispatch sign-in is off on the secrets broker, so this decision cannot be made here",
	apicode.GrantIDInput:              "the grant id is not one the secrets broker accepts",
	apicode.GrantMoving:               "the grant moved to another box each time the revoke read it, so nothing was revoked: run the same revoke again",
	apicode.InternalError:             "the secrets broker failed while it answered this call",
	apicode.InvalidDecision:           "the decision is not one the secrets broker accepts",
	apicode.InvalidDismissal:          "the dismissal is not one the secrets broker accepts",
	apicode.InvalidLookup:             "the machine login lookup is not one the secrets broker accepts",
	apicode.InvalidRevoke:             "the revoke is not one the secrets broker accepts",
	apicode.JudgeDecides:              "the model judge is deciding this secret request: no person approves or denies it unless the judge cannot decide it",
	apicode.KeyBindsReadToken:         "a live read token is bound to this machine login's key: make a new key and log in with it",
	apicode.KeyHoldsLiveCredential:    "this machine login's key already holds a live launcher credential",
	apicode.MemberKindUncheckable:     "the secrets broker could not check what kind of member the person is, so nothing was decided: ask again in a minute",
	apicode.NoSuchCode:                "no pending machine login has this code",
	apicode.NotApprover:               "you may not decide or manage this credential record",
	apicode.PersonRequired:            "a person is required",
	apicode.ProjectAccessUnavailable:  "the secrets broker could not ask Dispatch about the project of a requested secret, so nothing was decided or released: ask again once Dispatch answers",
	apicode.RecordIDInput:             "the credential request id is not one the secrets broker accepts",
	apicode.RecordPending:             "this credential request is still pending, so it cannot be dismissed",
	apicode.RecordTerminal:            "this credential request has already ended, so it cannot be decided or dismissed again",
	apicode.RequestEnded:              "the request ended before the secrets broker finished the read: send it again",
	apicode.RequestTooLarge:           "the request body is larger than the secrets broker accepts",
	apicode.ScopeNotAsked:             "the decision names a scope the sign-in did not ask for",
	apicode.ScopeNotConsentable:       "the decision names a scope that cannot be consented to",
	apicode.ScopesOnDenial:            "a denial grants no scope, so it names none",
	apicode.ScopesRequired:            "a Dispatch sign-in approval requires scopes",
	apicode.ServiceLogsInWithToken:    "a service logs in with its own ServiceAccount token, never through a code a person approves",
	apicode.SigninIDInput:             "the sign-in id is not one the secrets broker accepts",
	apicode.StateInput:                `the state is "pending" or "expired", repeated to list both`,
	apicode.CredentialGrantNotFound:   "the secrets broker holds no credential grant with this id",
	apicode.CredentialRequestNotFound: "the secrets broker holds no credential request with this id",
	apicode.MachineLoginNotFound:      "the secrets broker holds no machine login with this id",
	apicode.SigninNotFound:            "the secrets broker holds no sign-in with this id",
}

// The messages of an answer of the secrets broker that no brokerFixedMessages entry words.
const (
	// brokerUnreadableMessage is the message of an answer that names no code (a gateway's page, a
	// body that is no JSON object, a code of no code's shape): AGENT_SECRETS_UNAVAILABLE at the
	// status the answer carried.
	brokerUnreadableMessage = "the secrets broker returned an unreadable error"
	// brokerUnreachableMessage is the message of a call the broker never answered.
	brokerUnreachableMessage = "the secrets broker is unreachable"
	// brokerRecordMissingMessage is the message of the broker's 404 NOT_FOUND on /api/v1, where no
	// call names the object the path holds.
	brokerRecordMissingMessage = "the secrets broker holds no record with this id"
)

// brokerFixedMessage is the fixed message of code, a code a brokerCall declares, and "" for any
// other.
func brokerFixedMessage(code apicode.Code) string {
	return brokerFixedMessages[code]
}

// brokerUndeclaredMessage is the message of an answer of the broker under a code that no call
// declares at its status: the status, and the code where it has a code's shape
// (apicode.IsValidCodeShape). It holds none of the broker's words.
func brokerUndeclaredMessage(status int, name string) string {
	if apicode.IsValidCodeShape(name) {
		return fmt.Sprintf("the secrets broker answered %d %s", status, name)
	}
	return fmt.Sprintf("the secrets broker answered %d naming no code", status)
}

// brokerMessageOnWire is the fixed message of the refusal the broker answers at status under name,
// where no call names the route it answered, and false where no call declares it: the message
// /api/v2 answers the code with, found in each call (brokerCalls, brokerAccountRefusals), by the
// broker's status for an account refusal and by /api/v2's own for any other, which are one. The
// broker's 404 NOT_FOUND is an object each call names for itself, so /api/v1, which names none,
// answers it with one message of its own. A call the broker never answered
// (AGENT_SECRETS_UNAVAILABLE) keeps its own.
func brokerMessageOnWire(status int, name string) (string, bool) {
	if name == apicode.AgentSecretsUnavailable.V1Name() {
		if status == http.StatusServiceUnavailable {
			return brokerUnreachableMessage, true
		}
		return brokerUnreadableMessage, true
	}
	if status == http.StatusNotFound && name == apicode.NotFound.Name() {
		return brokerRecordMissingMessage, true
	}
	for _, call := range brokerCalls {
		if code, declared := call.code(status, name); declared {
			return brokerFixedMessage(code), true
		}
	}
	for code, message := range brokerFixedMessages {
		if code.Name() == name && code.Status() == status {
			return message, true
		}
	}
	return "", false
}

// brokerKeptMembers are the two members of a refusal of the broker that Dispatch answers beside
// its own code and message: answer_id, the broker's id of its answer, and approve_url, the page on
// the broker where a person decides a secret request (brokerRefusalV2). Every other member of the
// broker's body is the broker's own words and is dropped.
type brokerKeptMembers struct {
	AnswerID   string `json:"answer_id"`
	ApproveURL string `json:"approve_url"`
}

// keptBrokerMembers reads the two members body, a broker's refusal, carries that Dispatch keeps.
// A body that is no JSON object leaves both empty.
func keptBrokerMembers(body []byte) brokerKeptMembers {
	var kept brokerKeptMembers
	_ = json.Unmarshal(body, &kept)
	return kept
}

// refusal is the body of a refusal that answers under code name with message and the members it
// keeps.
func (kept brokerKeptMembers) refusal(name, message string) brokerRefusalV2 {
	return brokerRefusalV2{Code: name, Error: message, AnswerID: kept.AnswerID, ApproveURL: kept.ApproveURL}
}

// brokerRelayRoutes is every route whose handler relays a refusal of the secrets broker
// (relayBrokerResponse, relayBrokerRefusalV2), "<method> <pattern>" as the route is mounted
// (routeName): the /api/v1 routes of the credential pages and the /api/v2 routes that succeed
// them (TestEveryBrokerRelayRouteIsListed holds the list to the routes). A kept refusal of the
// broker's on one of them is replayed under the broker's rule, not byte for byte
// (replayedBrokerRefusal): whatever code it holds, an earlier build may have kept the broker's own
// words under it. A kept refusal the route wrote itself is no broker's, and keeps its bytes.
var brokerRelayRoutes = map[string]bool{
	"GET /api/v1/credential-grants":                   true,
	"POST /api/v1/credential-grants/{id}/revoke":      true,
	"GET /api/v1/credential-requests":                 true,
	"POST /api/v1/credential-requests/machine-lookup": true,
	"POST /api/v1/credential-requests/{id}/approve":   true,
	"POST /api/v1/credential-requests/{id}/deny":      true,
	"POST /api/v1/credential-requests/{id}/dismiss":   true,
	"GET /api/v1/machine-logins":                      true,
	"POST /api/v1/machine-logins/{id}/revoke":         true,
	"GET /api/v1/signins":                             true,
	"POST /api/v1/signins/{id}/revoke":                true,
	"GET /api/v2/credential-grants":                   true,
	"DELETE /api/v2/credential-grants/{id}":           true,
	"GET /api/v2/credential-requests":                 true,
	"PUT /api/v2/credential-requests/{id}/state":      true,
	"POST /api/v2/machine-login-lookups":              true,
	"GET /api/v2/machine-logins":                      true,
	"DELETE /api/v2/machine-logins/{id}":              true,
	"GET /api/v2/me/signins":                          true,
	"DELETE /api/v2/me/signins/{id}":                  true,
}

// isBrokerRelayRoute reports whether route, a route's full name as routeName gives it, is one of
// brokerRelayRoutes.
func isBrokerRelayRoute(route string) bool {
	return brokerRelayRoutes[route]
}

// brokerUndeclaredAnswer reads the status and the code a stored AGENT_SECRETS_REFUSAL_UNDECLARED
// message names (brokerUndeclaredMessage) before any text that follows them.
var brokerUndeclaredAnswer = regexp.MustCompile(`^the secrets broker answered ([0-9]{3}) ([A-Z][A-Z0-9_]*)`)

// brokerUndeclaredAnswerNoCode is the same message of an answer that named no code.
var brokerUndeclaredAnswerNoCode = regexp.MustCompile(`^the secrets broker answered ([0-9]{3}) naming no code`)

// replayedUndeclaredMessage is the message of a kept AGENT_SECRETS_REFUSAL_UNDECLARED whose stored
// message is text: the status and the code it names, said again as brokerUndeclaredMessage says
// them without the broker's words that an earlier build appended, and a message of no words of the
// broker's where text names none.
func replayedUndeclaredMessage(text string) string {
	if found := brokerUndeclaredAnswer.FindStringSubmatch(text); found != nil && apicode.IsValidCodeShape(found[2]) {
		status, _ := strconv.Atoi(found[1])
		return brokerUndeclaredMessage(status, found[2])
	}
	if found := brokerUndeclaredAnswerNoCode.FindStringSubmatch(text); found != nil {
		status, _ := strconv.Atoi(found[1])
		return brokerUndeclaredMessage(status, "")
	}
	return "the secrets broker answered a refusal that no call of Dispatch declares"
}

// replayedBrokerRefusal is stored, a refusal kept at status on a route that relays the secrets
// broker (isBrokerRelayRoute) and answered again to a repeat of its key, as version's route answers
// such a refusal now, where the broker wrote it: its stored status and, where it names a code of a
// code's shape, its stored code, with the fixed message of that code (brokerFixedMessages) or the
// status and code alone (brokerUndeclaredMessage), answer_id and approve_url where the stored body
// holds them, and no other member. A body that is no JSON object, or whose code is no string of a
// code's shape, is AGENT_SECRETS_UNAVAILABLE at the stored status, as relayBrokerResponse answers
// a page the broker did not write. /api/v2 answers a code its routes declare under that code, and
// a refusal the first answer made of an undeclared code (AGENT_SECRETS_REFUSAL_UNDECLARED) with
// the status and code its message named, without the broker's words. The refusal is written by the
// writers of a live answer into a held answer, and none of its bytes is the stored body's.
//
// fromBroker is false for a refusal the broker did not write, which is no body to answer: a
// refusal the route wrote itself, such as 404 FEATURE_OFF for a Dispatch with no broker, would
// otherwise be answered as "the secrets broker answered 404 FEATURE_OFF". On /api/v2 that is any
// code that is neither a code a call declares nor AGENT_SECRETS_REFUSAL_UNDECLARED; on /api/v1,
// where the broker may answer any code, it is a code Dispatch answers itself at the stored status
// that the broker does not answer there too (brokerMessageOnWire).
func replayedBrokerRefusal(version apiVersion, status int, stored []byte) (body []byte, fromBroker bool) {
	var parsed struct {
		Code  string `json:"code"`
		Error string `json:"error"`
	}
	// A body that is no JSON object, or one whose code is no string, leaves the code empty.
	_ = json.Unmarshal(stored, &parsed)
	answer := &errorAnswer{header: http.Header{}}
	if version == apiV2 {
		code, message, declared := replayedDeclaredBrokerRefusal(status, parsed.Code, parsed.Error)
		if !declared {
			return nil, false
		}
		kept := keptBrokerMembers(stored)
		apirefusal.WriteBody(answer, nil, apirefusal.V2, code, 0, func(name string) any {
			return kept.refusal(name, message)
		})
		return answer.body.Bytes(), true
	}
	if _, brokers := brokerMessageOnWire(status, parsed.Code); !brokers && answersItself(version, status, parsed.Code) {
		return nil, false
	}
	relayBrokerResponse(answer, nil, nil, &cipher.Error{Status: status, Code: parsed.Code, Body: stored})
	return answer.body.Bytes(), true
}

// answersItself reports whether Dispatch itself answers status under name in version, a code of
// its own (apicode.All) at the status it gives it there.
func answersItself(version apiVersion, status int, name string) bool {
	for _, code := range apicode.All() {
		if codeName, codeStatus, answers := codePair(version, code); answers && codeName == name && codeStatus == status {
			return true
		}
	}
	return false
}

// replayedDeclaredBrokerRefusal is the code and the message /api/v2 answers a kept refusal at
// status under name with, where it is one a call declares (brokerFixedMessages) or the 502 of an
// undeclared refusal, whose stored message is text.
func replayedDeclaredBrokerRefusal(status int, name, text string) (apicode.Code, string, bool) {
	// The zero code, which names none, is declared rather than written as a literal: only
	// apicode writes a code's value (the errorbody rule).
	var none apicode.Code
	for code, message := range brokerFixedMessages {
		if code.Name() == name && code.Status() == status {
			return code, message, true
		}
	}
	if undeclared := apicode.AgentSecretsRefusalUndeclared; name == undeclared.Name() && status == undeclared.Status() {
		return undeclared, replayedUndeclaredMessage(text), true
	}
	return none, "", false
}

// brokerRefusals are the refusals of a credential route, which relays to the secrets broker
// through calls (requireAgentSecrets, relayBrokerRefusalV2), after the route's own: a Dispatch with
// none, a broker that cannot be reached, a ServiceAccount token Dispatch cannot read, a refusal
// the broker answers under a code its call does not declare, and every refusal each call declares.
func brokerRefusals(own []apicode.Refusal, calls ...brokerCall) []apicode.Refusal {
	refusals := append(own, brokerUnconfiguredRefusal, brokerUnreachableRefusal, accountTokenUnreadableRefusal, brokerRefusalUndeclaredRefusal)
	for _, call := range calls {
		refusals = append(refusals, call.Refusals...)
		for _, account := range brokerAccountRefusals {
			refusals = append(refusals, account.Refusal)
		}
		if !call.Missing.Code.IsZero() {
			refusals = append(refusals, call.Missing)
		}
	}
	return refusals
}

// brokerRefusalAnswers are the refusal bodies of a credential route that calls the secrets broker
// through calls (routeShape.Refusals): brokerRefusalV2 at each status a 4xx refusal of the
// broker's lands on, which carries the broker's answer_id, and at the 502 of a refusal no call
// declares, which carries it where the broker's answer did.
func brokerRefusalAnswers(calls ...brokerCall) []routeAnswer {
	statuses := []int{apicode.AgentSecretsRefusalUndeclared.Status()}
	for _, call := range calls {
		for _, refusal := range call.Refusals {
			if refusal.Code.Status() < http.StatusInternalServerError {
				statuses = append(statuses, refusal.Code.Status())
			}
		}
		for _, account := range brokerAccountRefusals {
			statuses = append(statuses, account.Refusal.Code.Status())
		}
		if !call.Missing.Code.IsZero() {
			statuses = append(statuses, call.Missing.Code.Status())
		}
	}
	slices.Sort(statuses)
	answers := make([]routeAnswer, 0, len(statuses))
	for _, status := range slices.Compact(statuses) {
		answers = append(answers, routeAnswer{Status: status, Body: brokerRefusalV2{}})
	}
	return answers
}

// brokerRelayText is what a credential route says of the broker's answers.
const brokerRelayText = "404 FEATURE_OFF without a configured secrets broker, 503 AGENT_SECRETS_UNAVAILABLE when it " +
	"cannot be reached, 500 AGENT_SECRETS_ACCOUNT_TOKEN_UNREADABLE when Dispatch cannot read its own ServiceAccount " +
	"token for it, and every other refusal the broker answers under its own code, each listed in x-refusal-codes, " +
	"with Dispatch's own message for that code, never the broker's words, and, for a 4xx refusal of the broker's, " +
	"its answer_id, and its approve_url where the refusal carries one: at the broker's status, but its " +
	"refusals of Dispatch's own ServiceAccount token " +
	"at 502 and its RATE_LIMITED at 503 " +
	"with the broker's Retry-After, since the broker refused Dispatch rather than the caller; a refusal under a " +
	"code or at a status that is not listed is 502 AGENT_SECRETS_REFUSAL_UNDECLARED, naming the broker's status " +
	"and code and none of its words"

// brokerPageText is what a credential list says of its page: the broker does not page, so
// Dispatch slices what it answers.
const brokerPageText = "limit 1 to 200 (default 50) and offset over what the broker answers, which Dispatch slices"

// brokerListV2Query is the query of a credential list: one page of what the broker answers.
type brokerListV2Query struct {
	pageQuery
}

// credentialRequestStateV2Input is PUT /api/v2/credential-requests/{id}/state's body of a decision,
// either arm: the state the caller decides the request into and the machine login's typed code.
// decisionFor under /api/v1 relays it and,
// on an approval, a Dispatch sign-in's scopes, which this route does not take, so the broker
// refuses a sign-in's approval here 400 SCOPES_REQUIRED.
type credentialRequestStateV2Input struct {
	State string  `json:"state" enum:"approved,denied"`
	Code  *string `json:"code"`
}

// credentialRequestDismissV2Input is the same route's body of a dismissal: the state, as
// POST /api/v1/credential-requests/{id}/dismiss reads nothing of its body. The approver is the
// caller.
type credentialRequestDismissV2Input struct {
	State string `json:"state" enum:"dismissed"`
}

// signInRevokedV2 is DELETE /api/v2/me/signins/{id}'s answer: how many access tokens ended with the
// sign-in. It is a type of its own, so no /api/v1 shape's tags change (dispatch://INFRA-4071/spec
// R3).
type signInRevokedV2 struct {
	TokensEnded int `json:"tokens_ended"`
}

// brokerRefusalV2 is the body /api/v2 answers a refusal of the secrets broker with
// (relayBrokerRefusalV2): the code /api/v2 answers it under and Dispatch's fixed message for that
// code (brokerFixedMessages), as errorBody carries them, and each of the two members answer_id and
// approve_url that the broker's refusal carries, where it carries one
// (TestTheBrokerCallsDeclareEveryRefusalTheBrokerAnswers holds the broker's to these).
type brokerRefusalV2 struct {
	Code  string `json:"code"`
	Error string `json:"error"`
	// AnswerID is the broker's id of its answer, which its log line of the refusal names: the
	// broker adds it to every 4xx refusal it answers (internal/cipher/answer), so a person tracing
	// a refused call has a thing to quote. A refusal at 5xx carries none.
	AnswerID string `json:"answer_id,omitempty"`
	// ApproveURL is the record's page on the broker, where a person signed in to the broker
	// decides the secret request: DECIDE_ON_BROKER_PAGE carries it, but on a broker that serves no
	// page.
	ApproveURL string `json:"approve_url,omitempty"`
}

// relayBrokerRefusalV2 answers a call of the secrets broker that failed, call the call it made
// (dispatch://INFRA-4071/spec R7). A refusal the broker answered is answered brokerRefusalV2,
// under the code call declares for its status and code (brokerCall.code), named as writeError
// names it (apirefusal.WriteBody), with Dispatch's fixed message for that code
// (brokerFixedMessages) and the two members the broker's refusal carries beside its message,
// answer_id and approve_url (brokerKeptMembers): its 404 NOT_FOUND of the id the path names, a
// sign-in of anyone else's among them, as that object's code, and every other under the broker's
// own code. None of the broker's words is repeated: its message and every other member of its
// body are the broker's, and a person who needs them reads the broker's log by answer_id. A
// refusal call does not declare is 502 AGENT_SECRETS_REFUSAL_UNDECLARED, its message naming the
// broker's status and code (brokerUndeclaredMessage) and none of its message.
// A refusal answered at 503 carries the broker's Retry-After where the broker sent one, as its
// RATE_LIMITED does. A call the broker never answered is answered as /api/v1 answers it
// (writeBrokerUnanswered); /api/v1 relays a refusal under the same messages (relayBrokerResponse).
func relayBrokerRefusalV2(w http.ResponseWriter, r *http.Request, err error, call brokerCall) {
	var brokerErr *cipher.Error
	if !errors.As(err, &brokerErr) {
		writeBrokerUnanswered(w, r, err)
		return
	}
	kept := keptBrokerMembers(brokerErr.Body)
	code, declared := call.code(brokerErr.Status, brokerErr.Code)
	message := brokerFixedMessage(code)
	if !declared {
		code = apicode.AgentSecretsRefusalUndeclared
		message = brokerUndeclaredMessage(brokerErr.Status, brokerErr.Code)
	}
	if code.Status() == http.StatusServiceUnavailable && brokerErr.RetryAfter != "" {
		w.Header().Set("Retry-After", brokerErr.RetryAfter)
	}
	apirefusal.WriteBody(w, r, apiRefusalVersion(requestAPIVersion(r)), code, 0, func(name string) any {
		return kept.refusal(name, message)
	})
}

// writeBrokerPage answers one page of a broker list: the items of the broker's answer, body, that
// items reads, sliced as query asks (pageOf), or the failure of call (relayBrokerRefusalV2).
func writeBrokerPage[Answer, Item any](s *server, w http.ResponseWriter, r *http.Request, body json.RawMessage, err error, call brokerCall, items func(Answer) []Item) {
	if err != nil {
		relayBrokerRefusalV2(w, r, err, call)
		return
	}
	var answer Answer
	if err := json.Unmarshal(body, &answer); err != nil {
		s.writeHandlerError(w, r, fmt.Errorf("read the secrets broker's list: %w", err))
		return
	}
	WriteJSON(w, http.StatusOK, pageOf(items(answer), v2Query[brokerListV2Query](r).pageQuery))
}

// listCredentialGrantsV2 answers GET /api/v2/credential-grants: one page of the grants GET
// /api/v1/credential-grants?approver=me relays, the caller the approver.
func (s *server) listCredentialGrantsV2(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.actingPerson(w, r)
	if !ok {
		return
	}
	client, ok := s.requireAgentSecrets(w, r)
	if !ok {
		return
	}
	body, err := client.Grants(r.Context(), model.CanonicalLogin(actor.ID))
	writeBrokerPage(s, w, r, body, err, brokerGrantsCall, func(answer wire.ApproverGrantsResponse) []wire.ApproverGrantResp { return answer.Grants })
}

// revokeCredentialGrantV2 answers DELETE /api/v2/credential-grants/{id}: the revoke POST
// /api/v1/credential-grants/{id}/revoke relays (Client.RevokeByApprover), the caller the approver.
// The broker answers a grant of a private project the caller may not see 404 NOT_FOUND, as an id
// it holds no grant of, so that too is CREDENTIAL_GRANT_NOT_FOUND; 503 PROJECT_ACCESS_UNAVAILABLE,
// 503 MEMBER_KIND_UNCHECKABLE (#4848), 403 NOT_APPROVER and 409 GRANT_MOVING are answered under
// the broker's own codes, as every refusal of brokerRevokeGrantCall is.
func (s *server) revokeCredentialGrantV2(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.actingPerson(w, r)
	if !ok {
		return
	}
	noteActingAgent(r, actor)
	client, ok := s.requireAgentSecrets(w, r)
	if !ok {
		return
	}
	if _, err := client.RevokeByApprover(r.Context(), r.PathValue("id"), model.CanonicalLogin(actor.ID)); err != nil {
		relayBrokerRefusalV2(w, r, err, brokerRevokeGrantCall)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// listCredentialRequestsV2 answers GET /api/v2/credential-requests: one page of the requests GET
// /api/v1/credential-requests?approver=me relays. A Dispatch with no broker is 404 FEATURE_OFF,
// where /api/v1 answers null:
// an empty page would read as nothing waiting, and a client stops asking only on the refusal.
func (s *server) listCredentialRequestsV2(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.actingPerson(w, r)
	if !ok {
		return
	}
	client, ok := s.requireAgentSecrets(w, r)
	if !ok {
		return
	}
	body, err := client.Pending(r.Context(), model.CanonicalLogin(actor.ID))
	writeBrokerPage(s, w, r, body, err, brokerPendingCall, func(answer wire.PendingResponse) []wire.PendingEntry { return answer.Pending })
}

// putCredentialRequestStateV2 answers PUT /api/v2/credential-requests/{id}/state: the approve or the
// deny POST /api/v1/credential-requests/{id}/approve and .../deny relay (Client.Approve,
// Client.Deny), the caller the approver, answered with the request as the broker then records it;
// and the dismissal POST /api/v1/credential-requests/{id}/dismiss relays (dismissCredentialRequestV2).
//
// The no-op rule of dispatch://INFRA-4071/spec R8 is the broker's request already in that state,
// sent by a caller the broker would let decide it: a machine login's typed code
// selects its record, so the record the code reads (Client.MachineLookup) is held to the
// path's id, the state sent and the caller as one who may decide it (recordSetter) before anything
// is relayed, and a PUT that would change nothing answers that record and relays no decision. A
// deny of a service's login is a decision whose caller Dispatch cannot judge: the broker
// refuses it to a person Dispatch calls a restricted member, a member kind it asks for, and checks
// that before it checks the record's state (machine.Service.ApplyDecision). So such a deny is
// relayed, and where the code read the login already denied, the broker's 409 RECORD_TERMINAL,
// which it answers only a caller it admitted, is that same no-op, answered with the login as the
// code read it. A decision that names no code reads no record: the broker refuses it, and its
// refusal is answered as every refusal of brokerDecisionCall is (relayBrokerRefusalV2).
func (s *server) putCredentialRequestStateV2(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.actingPerson(w, r)
	if !ok {
		return
	}
	noteActingAgent(r, actor)
	client, ok := s.requireAgentSecrets(w, r)
	if !ok {
		return
	}
	if _, dismissal := v2BodyArm(r).(credentialRequestDismissV2Input); dismissal {
		dismissCredentialRequestV2(w, r, client, model.CanonicalLogin(actor.ID))
		return
	}
	input, id, login := v2Body[credentialRequestStateV2Input](r), r.PathValue("id"), model.CanonicalLogin(actor.ID)
	browser := brokerApproverAtBrowser(r)
	// standing is a service's login the code read already denied, which a deny sent again leaves
	// as it stands once the broker admits its caller.
	var standing json.RawMessage
	if input.Code != nil {
		record, raw, err := lookupMachineRecord(r.Context(), client, *input.Code, browser)
		if err != nil {
			s.writeBrokerLookupError(w, r, err)
			return
		}
		current := credentialRequestStateV2Input{State: record.State, Code: input.Code}
		switch {
		case raw == nil || record.RecordID != id:
			// The code read no record, or another record than the path's: the broker decides.
		case input.State == "denied" && record.Service != nil && *record.Service != "":
			if record.State == input.State {
				standing = raw
			}
		case putChangesNothing(input, current, recordSetter(record, login), login):
			relayBrokerResponse(w, r, raw, nil)
			return
		}
	}
	decide := client.Deny
	if input.State == "approved" {
		decide = client.Approve
	}
	decided, err := decide(r.Context(), id, cipher.Decision{Approver: login, Code: input.Code}, browser)
	if err != nil {
		var brokerErr *cipher.Error
		if standing != nil && errors.As(err, &brokerErr) &&
			brokerErr.Status == apicode.RecordTerminal.Status() && brokerErr.Code == apicode.RecordTerminal.Name() {
			relayBrokerResponse(w, r, standing, nil)
			return
		}
		relayBrokerRefusalV2(w, r, err, brokerDecisionCall)
		return
	}
	if input.Code == nil {
		relayBrokerResponse(w, r, decided, nil)
		return
	}
	record, raw, err := lookupMachineRecord(r.Context(), client, *input.Code, browser)
	switch {
	case err != nil:
		s.writeBrokerLookupError(w, r, err)
	case raw == nil:
		s.writeHandlerError(w, r, fmt.Errorf("the secrets broker decided credential request %s and then read no record by its code", id))
	case record.RecordID != id:
		// The broker reads a code's newest record (machine.LookupByCode), and a code another
		// login took since can name another record: that one is no answer for this request.
		s.writeHandlerError(w, r, fmt.Errorf("the secrets broker decided credential request %s, and its code now reads record %s", id, record.RecordID))
	default:
		relayBrokerResponse(w, r, raw, nil)
	}
}

// dismissCredentialRequestV2 answers the dismissed arm of PUT
// /api/v2/credential-requests/{id}/state: the dismissal POST /api/v1/credential-requests/{id}/dismiss
// relays (Client.Dismiss), login the approver, answered with the dismissal as the broker records
// it. The no-op rule of dispatch://INFRA-4071/spec R8 is the broker's own: it records a request's
// dismissal once and answers every later one with that dismissal's values, writing nothing, so a
// request already dismissed is answered 200 as it stands. The broker's 404 of an id it holds no
// request of, or of a private project's request the caller may not see, is the route's
// CREDENTIAL_REQUEST_NOT_FOUND, and every other refusal brokerDismissalCall declares (403
// NOT_APPROVER, 503 PROJECT_ACCESS_UNAVAILABLE, 503 MEMBER_KIND_UNCHECKABLE (#4848), 409
// RECORD_PENDING and 409 RECORD_TERMINAL among them) is answered under the broker's own code, as
// relayBrokerRefusalV2 answers every refusal a call declares.
func dismissCredentialRequestV2(w http.ResponseWriter, r *http.Request, client *cipher.Client, login string) {
	dismissed, err := client.Dismiss(r.Context(), r.PathValue("id"), login)
	if err != nil {
		relayBrokerRefusalV2(w, r, err, brokerDismissalCall)
		return
	}
	relayBrokerResponse(w, r, dismissed, nil)
}

// brokerLookupError is a machine-login lookup's call of the broker that failed, which
// relayBrokerRefusalV2 answers; every other failure of lookupMachineRecord is Dispatch's own.
type brokerLookupError struct{ err error }

func (e *brokerLookupError) Error() string { return e.err.Error() }
func (e *brokerLookupError) Unwrap() error { return e.err }

// writeBrokerLookupError answers a lookupMachineRecord that failed: the broker's own failure as
// every failure of brokerLookupCall is answered (relayBrokerRefusalV2), and Dispatch's own - a
// body it could not encode, an answer it could not read - as a logged 500 (writeHandlerError),
// which no broker answer is.
func (s *server) writeBrokerLookupError(w http.ResponseWriter, r *http.Request, err error) {
	var call *brokerLookupError
	if errors.As(err, &call) {
		relayBrokerRefusalV2(w, r, call.err, brokerLookupCall)
		return
	}
	s.writeHandlerError(w, r, err)
}

// lookupMachineRecord reads the machine login the typed code selects (Client.MachineLookup): the
// record and its bytes as the broker answered them, or neither where the broker holds no login of
// that code (404 NO_SUCH_CODE). A failed call of the broker is a brokerLookupError, and any other
// error Dispatch's own.
func lookupMachineRecord(ctx context.Context, client *cipher.Client, code string, browser bool) (wire.RecordResponse, json.RawMessage, error) {
	request, err := json.Marshal(wire.MachineLookupRequest{Code: code})
	if err != nil {
		return wire.RecordResponse{}, nil, fmt.Errorf("encode a machine-login lookup: %w", err)
	}
	raw, err := client.MachineLookup(ctx, request, browser)
	var brokerErr *cipher.Error
	if errors.As(err, &brokerErr) && brokerErr.Status == apicode.NoSuchCode.Status() && brokerErr.Code == apicode.NoSuchCode.Name() {
		return wire.RecordResponse{}, nil, nil
	}
	if err != nil {
		return wire.RecordResponse{}, nil, &brokerLookupError{err: err}
	}
	var record wire.RecordResponse
	if err := json.Unmarshal(raw, &record); err != nil {
		return wire.RecordResponse{}, nil, fmt.Errorf("read the secrets broker's machine login: %w", err)
	}
	return record, raw, nil
}

// recordSetter is who set a credential request's state as the no-op rule of
// dispatch://INFRA-4071/spec R8 compares the caller with, login its canonical login: the caller
// where the broker would let it decide stored, and otherwise a setter nobody matches. The broker's
// rule over the record's kind, approver and service decides it (record.MayDecide), so for a
// machine login, the one record this route reads, the no-op admits the callers the
// decision it stands in for admits, a deny of a service's login aside, which
// putCredentialRequestStateV2 leaves to the broker: anyone signed in for a service's machine
// login, whatever approver it stored; otherwise the one person the approver names, so a person's
// machine login whose approver is `anyone`, which an older broker opened, admits nobody, and
// its decision is relayed for the broker to refuse. MayDecide also admits anyone for a request
// for a shared human-tier secret (the approver `anyone`), where since #4848 the broker refuses a
// person Dispatch calls a restricted member; no such record reaches this rule, since the code's
// lookup reads machine logins alone. Dispatch holds no group's membership, so it hands the rule
// no groups: a group approver (group:<address>) admits nobody here, and its decision is relayed
// for the broker, which looks the group up, to decide. That costs nothing for a machine login,
// since the rule admits no group there at all.
func recordSetter(stored wire.RecordResponse, login string) putSetter {
	service := ""
	if stored.Service != nil {
		service = *stored.Service
	}
	if record.MayDecide(stored.Kind, stored.Approver, service, login, nil) {
		return setBy(login)
	}
	return setBy("")
}

// lookupMachineLoginV2 answers POST /api/v2/machine-login-lookups: the lookup POST
// /api/v1/credential-requests/machine-lookup relays (Client.MachineLookup), its body the code the
// decoder read, written again.
func (s *server) lookupMachineLoginV2(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.actingPerson(w, r)
	if !ok {
		return
	}
	noteActingAgent(r, actor)
	client, ok := s.requireAgentSecrets(w, r)
	if !ok {
		return
	}
	request, err := json.Marshal(v2Body[wire.MachineLookupRequest](r))
	if err != nil {
		s.writeHandlerError(w, r, fmt.Errorf("encode a machine-login lookup: %w", err))
		return
	}
	body, err := client.MachineLookup(r.Context(), request, brokerApproverAtBrowser(r))
	if err != nil {
		relayBrokerRefusalV2(w, r, err, brokerLookupCall)
		return
	}
	relayBrokerResponse(w, r, body, nil)
}

// listMachineLoginsV2 answers GET /api/v2/machine-logins: one page of the machine logins GET
// /api/v1/machine-logins relays (Client.MachineLogins).
func (s *server) listMachineLoginsV2(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.actingPerson(w, r)
	if !ok {
		return
	}
	client, ok := s.requireAgentSecrets(w, r)
	if !ok {
		return
	}
	body, err := client.MachineLogins(r.Context(), model.CanonicalLogin(actor.ID))
	writeBrokerPage(s, w, r, body, err, brokerMachineLoginsCall, func(answer wire.LauncherCredentialsResponse) []wire.LauncherCredentialResp {
		return answer.Credentials
	})
}

// revokeMachineLoginV2 answers DELETE /api/v2/machine-logins/{id}: the revoke POST
// /api/v1/machine-logins/{id}/revoke relays (Client.RevokeMachineLogin), the caller the approver.
func (s *server) revokeMachineLoginV2(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.actingPerson(w, r)
	if !ok {
		return
	}
	noteActingAgent(r, actor)
	client, ok := s.requireAgentSecrets(w, r)
	if !ok {
		return
	}
	if _, err := client.RevokeMachineLogin(r.Context(), r.PathValue("id"), model.CanonicalLogin(actor.ID)); err != nil {
		relayBrokerRefusalV2(w, r, err, brokerRevokeMachineLoginCall)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// listSignInsV2 answers GET /api/v2/me/signins: one page of the sign-ins GET /api/v1/signins relays
// (Client.SignIns), the caller the person.
func (s *server) listSignInsV2(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.actingPerson(w, r)
	if !ok {
		return
	}
	client, ok := s.requireAgentSecrets(w, r)
	if !ok {
		return
	}
	body, err := client.SignIns(r.Context(), model.CanonicalLogin(actor.ID))
	writeBrokerPage(s, w, r, body, err, brokerSignInsCall, func(answer wire.PersonSignInsResponse) []wire.PersonSignInResp { return answer.SignIns })
}

// revokeSignInV2 answers DELETE /api/v2/me/signins/{id}: the revoke POST /api/v1/signins/{id}/revoke
// relays (Client.RevokeSignIn), the caller the person, answered with how many tokens it ended.
func (s *server) revokeSignInV2(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.actingPerson(w, r)
	if !ok {
		return
	}
	noteActingAgent(r, actor)
	client, ok := s.requireAgentSecrets(w, r)
	if !ok {
		return
	}
	body, err := client.RevokeSignIn(r.Context(), r.PathValue("id"), model.CanonicalLogin(actor.ID))
	if err != nil {
		relayBrokerRefusalV2(w, r, err, brokerRevokeSignInCall)
		return
	}
	var revoked wire.PersonSignInRevokedResponse
	if err := json.Unmarshal(body, &revoked); err != nil {
		s.writeHandlerError(w, r, fmt.Errorf("read the secrets broker's sign-in revoke: %w", err))
		return
	}
	WriteJSON(w, http.StatusOK, signInRevokedV2{TokensEnded: revoked.TokensEnded})
}
