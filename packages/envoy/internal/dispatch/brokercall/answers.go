package brokercall

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var FixedMessages = map[apicode.Code]string{
	apicode.AccountLacksPower:         "the secrets broker refused Dispatch's own ServiceAccount token: it lacks the power this call needs",
	apicode.AccountNotListed:          "the secrets broker refused Dispatch's own ServiceAccount token: its account is not one the broker lists",
	apicode.AccountTokenExpired:       "the secrets broker refused Dispatch's own ServiceAccount token: it has expired",
	apicode.AccountTokenInvalid:       "the secrets broker refused Dispatch's own ServiceAccount token: it is not valid",
	apicode.AccountTokenTooLongLived:  "the secrets broker refused Dispatch's own ServiceAccount token: it lives longer than the broker allows",
	apicode.AccountTokensOff:          "the secrets broker accepts no ServiceAccount token from Dispatch",
	apicode.IssuerUnavailable:         "the secrets broker could not check Dispatch's own ServiceAccount token, since it could not read the key set of the token's issuer; try again after the Retry-After",
	apicode.RateLimited:               "the secrets broker is limiting the calls Dispatch makes; try again in a minute",
	apicode.ApproverAccountInput:      "approver_issuer and approver_subject name one account, so both are given or neither is",
	apicode.ApproverIsGroup:           "the approver must be a person, not a group",
	apicode.ApproverReplaced:          "the account that approves this machine login no longer holds the approver's address: approve it again",
	apicode.ApproverRequired:          "an approver is required",
	apicode.BrowserSignInRequired:     "sign in to Dispatch in a browser to confirm or deny this box sign-in",
	apicode.CodeMismatch:              "the confirmation code does not match",
	apicode.CodeRequired:              "a confirmation code is required",
	apicode.CredentialIDInput:         "the credential id is not one the secrets broker accepts",
	apicode.DatabaseUnavailable:       "the secrets broker could not reach its database, so nothing was decided: ask again in a minute",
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
	apicode.PageTokenInvalid:          "page_token names no page of this list: follow next as the page before it answered it, or read the list again from its first page",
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
	apicode.ServiceEnded:              "the secrets broker refused Dispatch's own ServiceAccount token: an operator has ended this pod of Dispatch or its account",
	apicode.ServiceLogsInWithToken:    "a service logs in with its own ServiceAccount token, never through a code a person approves",
	apicode.SigninIDInput:             "the sign-in id is not one the secrets broker accepts",
	apicode.StateInput:                `the state is "pending" or "expired", repeated to list both`,
	apicode.CredentialGrantNotFound:   "the secrets broker holds no credential grant with this id",
	apicode.CredentialRequestNotFound: "the secrets broker holds no credential request with this id",
	apicode.MachineLoginNotFound:      "the secrets broker holds no machine login with this id",
	apicode.SigninNotFound:            "the secrets broker holds no sign-in with this id",
}

const (
	UnreadableMessage = "the secrets broker returned an unreadable error"

	recordMissingMessage = "the secrets broker holds no record with this id"
)

func FixedCode(status int, name string) (apicode.Code, string, bool) {
	for code, message := range FixedMessages {
		if code.Name() == name && code.Status() == status {
			return code, message, true
		}
	}
	var none apicode.Code
	return none, "", false
}

func MessageOnWire(status int, name string) (string, bool) {
	if name == apicode.AgentSecretsUnavailable.V1Name() {
		if status == http.StatusServiceUnavailable {
			return UnreachableMessage, true
		}
		return UnreadableMessage, true
	}
	if status == http.StatusNotFound && name == apicode.NotFound.Name() {
		return recordMissingMessage, true
	}
	for _, call := range Calls {
		if code, declared := call.Code(status, name); declared {
			return FixedMessages[code], true
		}
	}
	if _, message, fixed := FixedCode(status, name); fixed {
		return message, true
	}
	return "", false
}

const (
	UnreachableMessage = "the secrets broker is unreachable"
)

func UndeclaredMessage(status int, name string) string {
	if apicode.IsValidCodeShape(name) {
		return fmt.Sprintf("the secrets broker answered %d %s", status, name)
	}
	return fmt.Sprintf("the secrets broker answered %d naming no code", status)
}

type Kept struct {
	AnswerID   string `json:"answer_id"`
	ApproveURL string `json:"approve_url"`
}

func KeptMembers(body []byte) Kept {
	var kept Kept
	_ = json.Unmarshal(body, &kept)
	return kept
}

func (kept Kept) Refusal(name, message string) BrokerRefusalV2 {
	return BrokerRefusalV2{Code: name, Error: message, AnswerID: kept.AnswerID, ApproveURL: kept.ApproveURL}
}

func Refusals(own []apicode.Refusal, calls ...Call) []apicode.Refusal {
	refusals := append(own, UnconfiguredRefusal, unreachableRefusal, accountTokenUnreadableRefusal, refusalUndeclaredRefusal)
	for _, call := range calls {
		refusals = append(refusals, call.Refusals...)
		for _, account := range AccountRefusals {
			refusals = append(refusals, account.Refusal)
		}
		if !call.Missing.Code.IsZero() {
			refusals = append(refusals, call.Missing)
		}
	}
	return refusals
}

func RefusalAnswers(calls ...Call) []routing.StatusBody {
	statuses := []int{apicode.AgentSecretsRefusalUndeclared.Status()}
	for _, call := range calls {
		for _, refusal := range call.Refusals {
			if refusal.Code.Status() < http.StatusInternalServerError {
				statuses = append(statuses, refusal.Code.Status())
			}
		}
		for _, account := range AccountRefusals {
			statuses = append(statuses, account.Refusal.Code.Status())
		}
		if !call.Missing.Code.IsZero() {
			statuses = append(statuses, call.Missing.Code.Status())
		}
	}
	slices.Sort(statuses)
	answers := make([]routing.StatusBody, 0, len(statuses))
	for _, status := range slices.Compact(statuses) {
		answers = append(answers, routing.StatusBody{Status: status, Body: BrokerRefusalV2{}})
	}
	return answers
}

const RelayText = "404 FEATURE_OFF without a configured secrets broker, 503 AGENT_SECRETS_UNAVAILABLE when it " +
	"cannot be reached, 500 AGENT_SECRETS_ACCOUNT_TOKEN_UNREADABLE when Dispatch cannot read its own ServiceAccount " +
	"token for it, and every other refusal the broker answers under its own code, each listed in x-refusal-codes, " +
	"with Dispatch's own message for that code, never the broker's words, and, for a 4xx refusal of the broker's, " +
	"its answer_id, and its approve_url where the refusal carries one: at the broker's status, but its " +
	"refusals of Dispatch's own ServiceAccount token " +
	"at 502 and its RATE_LIMITED at 503 " +
	"with the broker's Retry-After, since the broker refused Dispatch rather than the caller; its 503 " +
	"ISSUER_UNAVAILABLE, while it cannot read the key set of the issuer of Dispatch's own ServiceAccount token, " +
	"carries the broker's Retry-After too; a refusal under a " +
	"code or at a status that is not listed is 502 AGENT_SECRETS_REFUSAL_UNDECLARED, naming the broker's status " +
	"and code and none of its words"

type BrokerRefusalV2 struct {
	Code       string `json:"code"`
	Error      string `json:"error"`
	AnswerID   string `json:"answer_id,omitempty"`
	ApproveURL string `json:"approve_url,omitempty"`
}
