// Package brokercall holds the calls that Dispatch makes to the secrets broker: the refusals that the
// broker answers each of them with, and what Dispatch tells its own caller then. It links no server, so
// the declaration of an operation that makes such a call can name them.
package brokercall

import (
	"net/http"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

type Call struct {
	Routes   []string
	Refusals []apicode.Refusal
	Missing  apicode.Refusal
}

// CodeName is the name that Dispatch gives the broker's code name on both API versions: the
// name itself, but for two. service_ended has no shape of a code of Dispatch
// (apicode.IsValidCodeShape). And the broker refuses a page's limit, sort and place under one
// name, of which a caller of Dispatch can send it only a wrong place.
func CodeName(name string) string {
	switch name {
	case "service_ended":
		return apicode.ServiceEnded.Name()
	case "PAGE_INVALID":
		return apicode.PageTokenInvalid.Name()
	}
	return name
}

func (call Call) Code(status int, name string) (code apicode.Code, declared bool) {
	name = CodeName(name)
	if status == http.StatusNotFound && name == apicode.NotFound.Name() && !call.Missing.Code.IsZero() {
		return call.Missing.Code, true
	}
	for _, refusal := range call.Refusals {
		if refusal.Code.Name() == name && refusal.Code.Status() == status {
			return refusal.Code, true
		}
	}
	for _, account := range AccountRefusals {
		if account.Refusal.Code.Name() == name && account.BrokerStatus == status {
			return account.Refusal.Code, true
		}
	}
	return code, false
}

func (call Call) Without(code apicode.Code) Call {
	call.Refusals = slices.DeleteFunc(slices.Clone(call.Refusals), func(refusal apicode.Refusal) bool { return refusal.Code == code })
	return call
}

var (
	Grants = Call{
		Routes:   []string{"GET /v1/grants"},
		Refusals: []apicode.Refusal{approverIsGroupRefusal, approverRequiredRefusal, internalRefusal},
	}
	RevokeGrant = Call{
		Routes: []string{"POST /v1/grants/{id}/revoke-by-approver"},
		Refusals: []apicode.Refusal{
			approverIsGroupRefusal, approverRequiredRefusal, grantIDInputRefusal, grantMovingRefusal,
			internalRefusal, invalidRevokeRefusal, memberKindUncheckableRefusal, notApproverRefusal,
			projectAccessUnavailableRefusal, requestEndedRefusal, requestTooLargeRefusal,
		},
		Missing: credentialGrantMissingRefusal,
	}
	// PendingPage reads a page of the list, and Pending the whole list, of which the broker has no page to
	// refuse.
	PendingPage = Call{
		Routes: []string{"GET /v1/pending"},
		Refusals: []apicode.Refusal{
			approverIsGroupRefusal, approverRequiredRefusal, internalRefusal, pageTokenInvalidRefusal,
			requestEndedRefusal, stateInputRefusal,
		},
	}
	Pending      = PendingPage.Without(apicode.PageTokenInvalid)
	PendingCount = Call{
		Routes: []string{"GET /v1/pending/count"},
		Refusals: []apicode.Refusal{
			approverIsGroupRefusal, approverRequiredRefusal, internalRefusal, requestEndedRefusal,
			stateInputRefusal,
		},
	}
	Decision = Call{
		Routes: []string{"POST /v1/credential-requests/{record}/approve", "POST /v1/credential-requests/{record}/deny"},
		Refusals: []apicode.Refusal{
			approverAccountInputRefusal, approverIsGroupRefusal, approverReplacedRefusal, approverRequiredRefusal,
			browserSignInRequiredRefusal,
			codeMismatchRefusal, codeRequiredRefusal,
			decideOnBrokerPageRefusal, dispatchSigninOffRefusal, internalRefusal, invalidDecisionRefusal,
			judgeDecidesRefusal, keyBindsReadTokenRefusal, keyHoldsLiveCredentialRefusal,
			memberKindUncheckableRefusal, notApproverRefusal, projectAccessUnavailableRefusal,
			recordIDInputRefusal, recordTerminalRefusal, requestTooLargeRefusal, scopeNotAskedRefusal,
			scopeNotConsentableRefusal, scopesOnDenialRefusal, scopesRequiredRefusal,
			serviceLogsInWithTokenRefusal,
		},
		Missing: credentialRequestMissingRefusal,
	}
	Dismissal = Call{
		Routes: []string{"POST /v1/credential-requests/{record}/dismiss"},
		Refusals: []apicode.Refusal{
			approverIsGroupRefusal, approverRequiredRefusal, internalRefusal, invalidDismissalRefusal,
			memberKindUncheckableRefusal, notApproverRefusal, projectAccessUnavailableRefusal,
			recordIDInputRefusal, recordPendingRefusal, recordTerminalRefusal, requestTooLargeRefusal,
		},
		Missing: credentialRequestMissingRefusal,
	}

	MachineLogins = Call{
		Routes:   []string{"GET /v1/launcher-credentials"},
		Refusals: []apicode.Refusal{approverIsGroupRefusal, approverRequiredRefusal, internalRefusal},
	}
	RevokeMachineLogin = Call{
		Routes: []string{"POST /v1/launcher-credentials/{id}/revoke-by-approver"},
		Refusals: []apicode.Refusal{
			approverIsGroupRefusal, approverRequiredRefusal, credentialIDInputRefusal, internalRefusal,
			invalidRevokeRefusal, notApproverRefusal, requestTooLargeRefusal,
		},
		Missing: machineLoginMissingRefusal,
	}
	SignIns = Call{
		Routes:   []string{"GET /v1/person-signins"},
		Refusals: []apicode.Refusal{internalRefusal, personRequiredRefusal},
	}
	RevokeSignIn = Call{
		Routes: []string{"POST /v1/person-signins/{id}/revoke"},
		Refusals: []apicode.Refusal{
			internalRefusal, invalidRevokeRefusal, personRequiredRefusal, requestTooLargeRefusal,
			signinIDInputRefusal,
		},
		Missing: signinMissingRefusal,
	}
)

var Calls = []Call{
	Grants, RevokeGrant, PendingPage, PendingCount, Decision, Dismissal,
	MachineLookup, MachineLogins, RevokeMachineLogin, SignIns, RevokeSignIn,
}

var MachineLookup = Call{
	Routes: []string{"POST /v1/machine-logins/lookup"},
	Refusals: []apicode.Refusal{
		browserSignInRequiredRefusal,
		codeRequiredRefusal, internalRefusal, invalidLookupRefusal, noSuchCodeRefusal,
		requestTooLargeRefusal,
	},
}

var (
	credentialRequestMissingRefusal = apicode.Refusal{Condition: apicode.CredentialRequestMissing, Code: apicode.CredentialRequestNotFound}
	credentialGrantMissingRefusal   = apicode.Refusal{Condition: apicode.CredentialGrantMissing, Code: apicode.CredentialGrantNotFound}
	machineLoginMissingRefusal      = apicode.Refusal{Condition: apicode.MachineLoginMissing, Code: apicode.MachineLoginNotFound}
	signinMissingRefusal            = apicode.Refusal{Condition: apicode.SigninMissing, Code: apicode.SigninNotFound}
)

var (
	approverAccountInputRefusal = apicode.Refusal{Condition: apicode.BrokerApproverAccountInput, Code: apicode.ApproverAccountInput}
	approverIsGroupRefusal      = apicode.Refusal{Condition: apicode.BrokerApproverIsGroup, Code: apicode.ApproverIsGroup}
	approverReplacedRefusal     = apicode.Refusal{Condition: apicode.BrokerApproverReplaced, Code: apicode.ApproverReplaced}
	approverRequiredRefusal     = apicode.Refusal{Condition: apicode.BrokerApproverRequired, Code: apicode.ApproverRequired}

	codeMismatchRefusal = apicode.Refusal{Condition: apicode.BrokerCodeMismatch, Code: apicode.CodeMismatch}

	credentialIDInputRefusal  = apicode.Refusal{Condition: apicode.BrokerCredentialIDInput, Code: apicode.CredentialIDInput}
	decideOnBrokerPageRefusal = apicode.Refusal{Condition: apicode.BrokerDecideOnBrokerPage, Code: apicode.DecideOnBrokerPage}
	dispatchSigninOffRefusal  = apicode.Refusal{Condition: apicode.BrokerDispatchSigninOff, Code: apicode.DispatchSigninOff}
	grantIDInputRefusal       = apicode.Refusal{Condition: apicode.BrokerGrantIDInput, Code: apicode.GrantIDInput}
	grantMovingRefusal        = apicode.Refusal{Condition: apicode.BrokerGrantMoving, Code: apicode.GrantMoving}

	invalidDecisionRefusal  = apicode.Refusal{Condition: apicode.BrokerInvalidDecision, Code: apicode.InvalidDecision}
	invalidDismissalRefusal = apicode.Refusal{Condition: apicode.BrokerInvalidDismissal, Code: apicode.InvalidDismissal}

	judgeDecidesRefusal           = apicode.Refusal{Condition: apicode.BrokerJudgeDecides, Code: apicode.JudgeDecides}
	keyBindsReadTokenRefusal      = apicode.Refusal{Condition: apicode.BrokerKeyBindsReadToken, Code: apicode.KeyBindsReadToken}
	keyHoldsLiveCredentialRefusal = apicode.Refusal{Condition: apicode.BrokerKeyHoldsLiveCredential, Code: apicode.KeyHoldsLiveCredential}
	memberKindUncheckableRefusal  = apicode.Refusal{Condition: apicode.BrokerMemberKindUncheckable, Code: apicode.MemberKindUncheckable}

	notApproverRefusal              = apicode.Refusal{Condition: apicode.BrokerNotApprover, Code: apicode.NotApprover}
	pageTokenInvalidRefusal         = apicode.Refusal{Condition: apicode.PageTokenUnreadable, Code: apicode.PageTokenInvalid}
	personRequiredRefusal           = apicode.Refusal{Condition: apicode.BrokerPersonRequired, Code: apicode.PersonRequired}
	projectAccessUnavailableRefusal = apicode.Refusal{Condition: apicode.BrokerProjectAccessUnavailable, Code: apicode.ProjectAccessUnavailable}
	recordIDInputRefusal            = apicode.Refusal{Condition: apicode.BrokerRecordIDInput, Code: apicode.RecordIDInput}
	recordPendingRefusal            = apicode.Refusal{Condition: apicode.BrokerRecordPending, Code: apicode.RecordPending}
	recordTerminalRefusal           = apicode.Refusal{Condition: apicode.BrokerRecordTerminal, Code: apicode.RecordTerminal}
	requestEndedRefusal             = apicode.Refusal{Condition: apicode.BrokerRequestEnded, Code: apicode.RequestEnded}

	scopeNotAskedRefusal          = apicode.Refusal{Condition: apicode.BrokerScopeNotAsked, Code: apicode.ScopeNotAsked}
	scopeNotConsentableRefusal    = apicode.Refusal{Condition: apicode.BrokerScopeNotConsentable, Code: apicode.ScopeNotConsentable}
	scopesOnDenialRefusal         = apicode.Refusal{Condition: apicode.BrokerScopesOnDenial, Code: apicode.ScopesOnDenial}
	scopesRequiredRefusal         = apicode.Refusal{Condition: apicode.BrokerScopesRequired, Code: apicode.ScopesRequired}
	serviceLogsInWithTokenRefusal = apicode.Refusal{Condition: apicode.BrokerServiceLogsInWithToken, Code: apicode.ServiceLogsInWithToken}
	signinIDInputRefusal          = apicode.Refusal{Condition: apicode.BrokerSigninIDInput, Code: apicode.SigninIDInput}
	stateInputRefusal             = apicode.Refusal{Condition: apicode.BrokerStateInput, Code: apicode.StateInput}
)

var (
	UnconfiguredRefusal           = apicode.Refusal{Condition: apicode.BrokerUnconfigured, Code: apicode.FeatureOff}
	unreachableRefusal            = apicode.Refusal{Condition: apicode.BrokerUnreachable, Code: apicode.AgentSecretsUnavailable}
	accountTokenUnreadableRefusal = apicode.Refusal{Condition: apicode.ServiceAccountTokenUnreadable, Code: apicode.AgentSecretsAccountTokenUnreadable}
	refusalUndeclaredRefusal      = apicode.Refusal{Condition: apicode.BrokerRefusalUndeclared, Code: apicode.AgentSecretsRefusalUndeclared}
)

var (
	browserSignInRequiredRefusal = apicode.Refusal{Condition: apicode.BrokerBrowserSignInRequired, Code: apicode.BrowserSignInRequired}

	codeRequiredRefusal = apicode.Refusal{Condition: apicode.BrokerCodeRequired, Code: apicode.CodeRequired}

	internalRefusal = apicode.Refusal{Condition: apicode.BrokerInternal, Code: apicode.InternalError}

	invalidLookupRefusal = apicode.Refusal{Condition: apicode.BrokerInvalidLookup, Code: apicode.InvalidLookup}
	invalidRevokeRefusal = apicode.Refusal{Condition: apicode.BrokerInvalidRevoke, Code: apicode.InvalidRevoke}

	noSuchCodeRefusal = apicode.Refusal{Condition: apicode.BrokerNoSuchCode, Code: apicode.NoSuchCode}

	requestTooLargeRefusal = apicode.Refusal{Condition: apicode.BodyTooLarge, Code: apicode.RequestTooLarge}
)

type AccountRefusal struct {
	BrokerStatus int
	Refusal      apicode.Refusal
}

var AccountRefusals = []AccountRefusal{
	{http.StatusForbidden, apicode.Refusal{Condition: apicode.BrokerAccountLacksPower, Code: apicode.AccountLacksPower}},
	{http.StatusForbidden, apicode.Refusal{Condition: apicode.BrokerAccountNotListed, Code: apicode.AccountNotListed}},
	{http.StatusUnauthorized, apicode.Refusal{Condition: apicode.BrokerAccountTokenExpired, Code: apicode.AccountTokenExpired}},
	{http.StatusUnauthorized, apicode.Refusal{Condition: apicode.BrokerAccountTokenInvalid, Code: apicode.AccountTokenInvalid}},
	{http.StatusUnauthorized, apicode.Refusal{Condition: apicode.BrokerAccountTokenTooLongLived, Code: apicode.AccountTokenTooLongLived}},
	{http.StatusUnauthorized, apicode.Refusal{Condition: apicode.BrokerAccountTokensOff, Code: apicode.AccountTokensOff}},
	{http.StatusForbidden, apicode.Refusal{Condition: apicode.BrokerServiceEnded, Code: apicode.ServiceEnded}},
	{http.StatusServiceUnavailable, apicode.Refusal{Condition: apicode.BrokerDatabaseUnavailable, Code: apicode.DatabaseUnavailable}},
	{http.StatusServiceUnavailable, apicode.Refusal{Condition: apicode.BrokerIssuerUnavailable, Code: apicode.IssuerUnavailable}},
	{http.StatusTooManyRequests, apicode.Refusal{Condition: apicode.BrokerRateLimited, Code: apicode.RateLimited}},
}
