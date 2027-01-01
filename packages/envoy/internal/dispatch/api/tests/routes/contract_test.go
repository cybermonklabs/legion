//go:build testhooks

package routes_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/oauthwire"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/record"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/wire"
	"github.com/cybermonklabs/legion/packages/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

// TestContractDispatchDecidesNoSecretRequest: Dispatch's approve and deny of a pending secret
// request, by its approver or anyone else and whatever the browser's body names, each relay the
// broker's 403 DECIDE_ON_BROKER_PAGE carrying the record's page on the broker, and decide nothing:
// the record stays pending in its approver's inbox. Approved on that page by its approver, signed
// in to the broker, the request releases its value, and Dispatch's approve still decides nothing.
func TestContractDispatchDecidesNoSecretRequest(t *testing.T) {
	t.Parallel()
	rig := testserver.NewContractRig(t)
	pending := rig.CreatePendingAgentSecretRecord(t, "need it for the demo", "DEEL_API_KEY")
	page := rig.BrokerURL + "/approve/" + pending.RecordID
	refused := func(login string, body map[string]string) {
		t.Helper()
		resp := apitest.DispatchRequest(t, rig.Dispatch, http.MethodPut, apitest.CredentialRequestStatePath(pending.RecordID), body, login)
		if refusal := apitest.DecodeBody[apitest.ContractError](t, resp); resp.Code != http.StatusForbidden || refusal.Code != "DECIDE_ON_BROKER_PAGE" || refusal.ApproveURL != page {
			t.Fatalf("%s as %s = %d %s, want 403 DECIDE_ON_BROKER_PAGE naming %s", body["state"], login, resp.Code, resp.Body.String(), page)
		}
	}
	for _, state := range []string{"approved", "denied"} {
		for _, login := range []string{apitest.ContractApprover, apitest.ContractOther} {
			refused(login, map[string]string{"state": state, "approver": apitest.ContractApprover, "code": "ABCD-1234"})
		}
	}
	if n := rig.DecisionEvents(t, pending.RecordID); n != 0 {
		t.Fatalf("the record has %d decisions after Dispatch's approves and denies, want none", n)
	}
	if rows := rig.PendingFor(t, apitest.ContractApprover); len(rows) != 1 || rows[0].RecordID != pending.RecordID {
		t.Fatalf("%s's inbox = %+v, want the record %s still pending", apitest.ContractApprover, rows, pending.RecordID)
	}

	rig.ApproveOnBrokerPage(t, apitest.ContractApprover, pending.RecordID)
	var decidedBy string
	if err := rig.BrokerStore.Pool.QueryRow(context.Background(),
		`select login from credential_request_events where record_id=$1 and event='approved'`, pending.RecordID).Scan(&decidedBy); err != nil || decidedBy != apitest.ContractApprover {
		t.Fatalf("approved event login = %q (%v), want %s", decidedBy, err, apitest.ContractApprover)
	}
	if status, released := rig.Values(t, pending, rig.GrantOf(t, pending, pending.RequestID)); status != http.StatusOK || released["DEEL_API_KEY"] != "deel-v1" {
		t.Fatalf("values = %d %v, want DEEL_API_KEY=deel-v1", status, released)
	}
	refused(apitest.ContractApprover, map[string]string{"state": "approved"})
}

// TestContractMachineLoginDeniedThroughDispatch: a person denies their machine's login through
// Dispatch with its code, as they approve one: another code is refused CODE_MISMATCH and leaves it
// pending, its own code denies it, and a later approve is the broker's 409 RECORD_TERMINAL.
func TestContractMachineLoginDeniedThroughDispatch(t *testing.T) {
	t.Parallel()
	rig := testserver.NewContractRig(t)
	machineKey := apitest.ContractSigningKey(t)
	compact, err := record.Sign(machineKey, rig.BrokerURL,
		[]record.AuthorizationDetail{{Type: "launcher_credential", Identifier: "contract-test-host"}}, "", apitest.ContractApprover, nil, time.Now())
	if err != nil {
		t.Fatalf("record.Sign: %v", err)
	}
	code, recordID := rig.StartMachineLogin(t, machineKey, compact, apitest.ContractApprover)
	statePath := apitest.CredentialRequestStatePath(recordID)
	wrong := apitest.DispatchRequest(t, rig.Dispatch, http.MethodPut, statePath, map[string]any{"state": "denied", "code": "WRONG-CODE"}, apitest.ContractApprover)
	if wrong.Code != http.StatusForbidden || apitest.DecodeBody[apitest.ContractError](t, wrong).Code != "CODE_MISMATCH" {
		t.Fatalf("deny with another code = %d %s, want 403 CODE_MISMATCH", wrong.Code, wrong.Body.String())
	}
	if looked := rig.LookupMachineLogin(t, code, apitest.ContractApprover); looked.State != "pending" {
		t.Fatalf("the login after the refused deny = %+v, want pending", looked)
	}
	denied := apitest.DispatchRequest(t, rig.Dispatch, http.MethodPut, statePath, map[string]any{"state": "denied", "code": code}, apitest.ContractApprover)
	if denied.Code != http.StatusOK || apitest.DecodeBody[apitest.ContractRecord](t, denied).State != "denied" {
		t.Fatalf("deny with its code = %d %s, want 200 denied", denied.Code, denied.Body.String())
	}
	again := apitest.DispatchRequest(t, rig.Dispatch, http.MethodPut, statePath, map[string]any{"state": "approved", "code": code}, apitest.ContractApprover)
	if again.Code != http.StatusConflict || apitest.DecodeBody[apitest.ContractError](t, again).Code != "RECORD_TERMINAL" {
		t.Fatalf("approve after the denial = %d %s, want 409 RECORD_TERMINAL", again.Code, again.Body.String())
	}
}

// TestContractGrantsListAndRevokeByApproverThroughDispatch approves a request on the broker's page
// to mint a grant, lists it through Dispatch's own grants route, then revokes it as the signed-in
// approver — refused for another login — the human path that ends a grant, distinct from a session
// ending its own.
func TestContractGrantsListAndRevokeByApproverThroughDispatch(t *testing.T) {
	t.Parallel()
	rig := testserver.NewContractRig(t)
	pending := rig.CreatePendingAgentSecretRecord(t, "checking a grant lists and its approver revokes it", "DEEL_API_KEY")
	rig.ApproveOnBrokerPage(t, apitest.ContractApprover, pending.RecordID)
	grantID := rig.GrantOf(t, pending, pending.RequestID)

	listed := rig.GrantsOf(t, apitest.ContractApprover)
	if len(listed) != 1 || listed[0].GrantID != grantID || listed[0].Granted != "approval" || listed[0].Approver == nil || *listed[0].Approver != apitest.ContractApprover {
		t.Fatalf("grants list = %s, want the grant %s approved by %s", apitest.AsJSON(t, listed), grantID, apitest.ContractApprover)
	}

	grantPath := "/api/v2/credential-grants/" + grantID
	otherResp := apitest.DispatchRequest(t, rig.Dispatch, http.MethodDelete, grantPath, nil, apitest.ContractOther)
	if otherResp.Code != http.StatusForbidden || apitest.DecodeBody[apitest.ContractError](t, otherResp).Code != "NOT_APPROVER" {
		t.Fatalf("revoke as %s = %d %s, want 403 NOT_APPROVER", apitest.ContractOther, otherResp.Code, otherResp.Body.String())
	}
	revokeResp := apitest.DispatchRequest(t, rig.Dispatch, http.MethodDelete, grantPath, nil, apitest.ContractApprover)
	if revokeResp.Code != http.StatusNoContent {
		t.Fatalf("revoke = %d: %s", revokeResp.Code, revokeResp.Body.String())
	}

	if listed := rig.GrantsOf(t, apitest.ContractApprover); len(listed) != 0 {
		t.Fatalf("grants after the revoke = %s, want none", apitest.AsJSON(t, listed))
	}
}

// TestContractASharedSecretsRequestIsInItsOperatorsInboxAndAnyoneApprovesIt drives a request
// whose approver is anyone (a shared human-tier secret): through Dispatch it is in the credential
// inbox of its session's operator, the person responsible for the agent that asked, and not in the
// second signed-in person's; that second person, who neither owns nor operates anything, still
// approves it on the broker's page, the broker records that person's email as the deciding login,
// the session gets the value, and the request leaves the inbox.
func TestContractASharedSecretsRequestIsInItsOperatorsInboxAndAnyoneApprovesIt(t *testing.T) {
	t.Parallel()
	rig := testserver.NewContractRig(t)
	pending := rig.CreatePendingAgentSecretRecord(t, "deploy the preview", "SHARED_KEY")

	rows := rig.PendingFor(t, apitest.ContractApprover)
	if len(rows) != 1 || rows[0].RecordID != pending.RecordID || rows[0].Kind != "agent_secret" || len(rows[0].Identifiers) != 1 || rows[0].Identifiers[0] != "SHARED_KEY" {
		t.Fatalf("%s's inbox = %+v, want the SHARED_KEY request %s", apitest.ContractApprover, rows, pending.RecordID)
	}
	if rows := rig.PendingFor(t, apitest.ContractOther); len(rows) != 0 {
		t.Fatalf("%s's inbox = %+v, want empty: the request is its session's operator's to be asked", apitest.ContractOther, rows)
	}

	rig.ApproveOnBrokerPage(t, apitest.ContractOther, pending.RecordID)
	var decidedBy string
	if err := rig.BrokerStore.Pool.QueryRow(context.Background(),
		`select login from credential_request_events where record_id=$1 and event='approved'`, pending.RecordID).Scan(&decidedBy); err != nil || decidedBy != apitest.ContractOther {
		t.Fatalf("approved event login = %q (%v), want %s", decidedBy, err, apitest.ContractOther)
	}
	if status, released := rig.Values(t, pending, rig.GrantOf(t, pending, pending.RequestID)); status != http.StatusOK || released["SHARED_KEY"] != "shared-v1" {
		t.Fatalf("values = %d %v, want SHARED_KEY=shared-v1", status, released)
	}
	for _, login := range []string{apitest.ContractApprover, apitest.ContractOther} {
		if rows := rig.PendingFor(t, login); len(rows) != 0 {
			t.Fatalf("%s's inbox after the approval = %+v, want empty", login, rows)
		}
	}
}

// TestContractAnAutomaticGrantIsListedRevokedAndThenAsksItsOwner drives an automatic grant through
// Dispatch's Live grants: the person whose session holds it sees it listed as automatic, with no
// approver and no record, and nobody else does; another person cannot revoke it and its operator
// can, through the same route as an approved grant; after that, the same session's next request for
// the secret is an approval request to its owner, while another of the person's sessions still
// gets it at once.
func TestContractAnAutomaticGrantIsListedRevokedAndThenAsksItsOwner(t *testing.T) {
	t.Parallel()
	rig := testserver.NewContractRig(t)
	session := rig.NewSession(t, apitest.ContractApprover)
	auto := rig.Request(t, session, "", "AUTO_TOKEN")
	if auto.State != "granted" || auto.GrantID == nil || auto.RecordID != nil {
		t.Fatalf("request = %s, want an automatic grant", apitest.AsJSON(t, auto))
	}
	grantID := *auto.GrantID

	listed := rig.GrantsOf(t, apitest.ContractApprover)
	if len(listed) != 1 || listed[0].GrantID != grantID || listed[0].Granted != "automatic" || listed[0].Approver != nil || listed[0].RecordID != nil ||
		len(listed[0].Names) != 1 || listed[0].Names[0] != "AUTO_TOKEN" {
		t.Fatalf("%s's grants = %s, want the AUTO_TOKEN grant %s listed as automatic", apitest.ContractApprover, apitest.AsJSON(t, listed), grantID)
	}
	if others := rig.GrantsOf(t, apitest.ContractOther); len(others) != 0 {
		t.Fatalf("%s's grants = %s, want none", apitest.ContractOther, apitest.AsJSON(t, others))
	}

	grantPath := "/api/v2/credential-grants/" + grantID
	otherRevoke := apitest.DispatchRequest(t, rig.Dispatch, http.MethodDelete, grantPath, nil, apitest.ContractOther)
	if otherRevoke.Code != http.StatusForbidden || apitest.DecodeBody[apitest.ContractError](t, otherRevoke).Code != "NOT_APPROVER" {
		t.Fatalf("revoke as %s = %d %s, want 403 NOT_APPROVER", apitest.ContractOther, otherRevoke.Code, otherRevoke.Body.String())
	}
	if resp := apitest.DispatchRequest(t, rig.Dispatch, http.MethodDelete, grantPath, nil, apitest.ContractApprover); resp.Code != http.StatusNoContent {
		t.Fatalf("revoke = %d: %s", resp.Code, resp.Body.String())
	}
	if status, _ := rig.Values(t, session, grantID); status != http.StatusForbidden {
		t.Fatalf("values after the revoke = %d, want 403", status)
	}
	if listed := rig.GrantsOf(t, apitest.ContractApprover); len(listed) != 0 {
		t.Fatalf("grants after the revoke = %s, want none", apitest.AsJSON(t, listed))
	}

	again := rig.Request(t, session, "need it again", "AUTO_TOKEN")
	if again.State != "pending" || again.RecordID == nil || again.GrantID != nil {
		t.Fatalf("the same session's next request = %s, want an approval request", apitest.AsJSON(t, again))
	}
	if rows := rig.PendingFor(t, apitest.ContractApprover); len(rows) != 1 || rows[0].RecordID != *again.RecordID {
		t.Fatalf("the owner's inbox = %+v, want the request %s", rows, *again.RecordID)
	}
	if rows := rig.PendingFor(t, apitest.ContractOther); len(rows) != 0 {
		t.Fatalf("%s's inbox = %+v, want none: the request waits on its owner alone", apitest.ContractOther, rows)
	}

	elsewhere := rig.Request(t, rig.NewSession(t, apitest.ContractApprover), "", "AUTO_TOKEN")
	if elsewhere.State != "granted" || elsewhere.GrantID == nil {
		t.Fatalf("another session's request = %s, want an automatic grant", apitest.AsJSON(t, elsewhere))
	}
}

// TestContractAPersonRevokesTheirMachineLoginThroughDispatch drives the machine-login page's
// routes against the real broker: the person who approved their machine's login sees it listed,
// and nobody else does; another person's revoke is refused whatever their browser's body names;
// the person's own revoke ends it, and with it the session the machine enrolled, whose grant then
// releases nothing and whose machine enrolls no one more.
func TestContractAPersonRevokesTheirMachineLoginThroughDispatch(t *testing.T) {
	t.Parallel()
	rig := testserver.NewContractRig(t)
	credentialID, machineKey := rig.ApproveMachineLogin(t, apitest.ContractApprover, "contract-test-host")
	status, body, session := rig.EnrollWithLauncher(t, machineKey, credentialID, "box-"+t.Name())
	if status != http.StatusCreated {
		t.Fatalf("enroll under the machine login = %d: %s", status, body)
	}
	auto := rig.Request(t, session, "", "AUTO_TOKEN")
	if auto.State != "granted" || auto.GrantID == nil {
		t.Fatalf("request = %+v, want an automatic grant", auto)
	}

	if logins := rig.MachineLoginsOf(t, apitest.ContractApprover); len(logins) != 1 || logins[0].CredentialID != credentialID || logins[0].Host != "contract-test-host" || logins[0].Service != nil {
		t.Fatalf("%s's machine logins = %+v, want the one approved for contract-test-host, no service", apitest.ContractApprover, logins)
	}
	if logins := rig.MachineLoginsOf(t, apitest.ContractOther); len(logins) != 0 {
		t.Fatalf("%s's machine logins = %+v, want none", apitest.ContractOther, logins)
	}

	loginPath := "/api/v2/machine-logins/" + credentialID
	resp := apitest.DispatchRequest(t, rig.Dispatch, http.MethodDelete, loginPath, map[string]any{"approver": apitest.ContractApprover}, apitest.ContractOther)
	if resp.Code != http.StatusForbidden || apitest.DecodeBody[apitest.ContractError](t, resp).Code != "NOT_APPROVER" {
		t.Fatalf("revoke as %s = %d %s, want 403 NOT_APPROVER", apitest.ContractOther, resp.Code, resp.Body.String())
	}
	if status, released := rig.Values(t, session, *auto.GrantID); status != http.StatusOK || released["AUTO_TOKEN"] != "auto-v1" {
		t.Fatalf("values after the refused revoke = %d %v, want AUTO_TOKEN released", status, released)
	}

	resp = apitest.DispatchRequest(t, rig.Dispatch, http.MethodDelete, loginPath, nil, apitest.ContractApprover)
	if resp.Code != http.StatusNoContent {
		t.Fatalf("revoke as %s = %d %s, want 204", apitest.ContractApprover, resp.Code, resp.Body.String())
	}
	if status, _ := rig.Values(t, session, *auto.GrantID); status != http.StatusUnauthorized {
		t.Fatalf("values after the revoke = %d, want 401: the session ended", status)
	}
	if status, body, _ := rig.EnrollWithLauncher(t, machineKey, credentialID, "box-after-"+t.Name()); status != http.StatusUnauthorized || !strings.Contains(string(body), "LAUNCHER_INVALID") {
		t.Fatalf("enroll after the revoke = %d %s, want 401 LAUNCHER_INVALID", status, body)
	}
	if logins := rig.MachineLoginsOf(t, apitest.ContractApprover); len(logins) != 0 {
		t.Fatalf("%s's machine logins after the revoke = %+v, want none", apitest.ContractApprover, logins)
	}
}

// TestContractAServicesTokenLoginIsListedAndRevokedByAnyoneThroughDispatch: the Legion daemon's
// token login, which no person approves and which has no operator, is listed through Dispatch for
// every signed-in person, naming its service and its ServiceAccount and no approver, and its
// launcher authenticates; another person's revoke, whoever their browser's body names, ends it,
// after which its launcher proofs authenticate nothing; and a device-code login naming the
// service, which an older daemon would open, is refused SERVICE_LOGS_IN_WITH_TOKEN with nothing
// for Dispatch to show.
func TestContractAServicesTokenLoginIsListedAndRevokedByAnyoneThroughDispatch(t *testing.T) {
	t.Parallel()
	rig := testserver.NewContractRig(t)
	credentialID, machineKey := rig.TokenLogin(t)

	for _, person := range []string{apitest.ContractOther, apitest.ContractApprover} {
		logins := rig.MachineLoginsOf(t, person)
		if len(logins) != 1 || logins[0].CredentialID != credentialID || logins[0].Host != "legion-system/legion-daemon-contract" ||
			logins[0].Service == nil || *logins[0].Service != "legion-daemon" || logins[0].ApprovedBy != "" ||
			logins[0].Subject == nil || *logins[0].Subject != apitest.ContractDaemonAccount {
			t.Fatalf("%s's machine logins = %s, want legion-daemon's token login for %s, approved by no one", person, apitest.AsJSON(t, logins), apitest.ContractDaemonAccount)
		}
	}
	if status, body, _ := rig.EnrollWithLauncher(t, machineKey, credentialID, "box-"+t.Name()); status != http.StatusForbidden || !strings.Contains(string(body), "OPERATOR_MISMATCH") {
		t.Fatalf("enroll under the token login = %d %s, want 403 OPERATOR_MISMATCH from a launcher that authenticates", status, body)
	}

	loginPath := "/api/v2/machine-logins/" + credentialID
	resp := apitest.DispatchRequest(t, rig.Dispatch, http.MethodDelete, loginPath, map[string]any{"approver": apitest.ContractOther}, apitest.ContractApprover)
	if resp.Code != http.StatusNoContent {
		t.Fatalf("revoke as %s = %d %s, want 204", apitest.ContractApprover, resp.Code, resp.Body.String())
	}
	if status, body, _ := rig.EnrollWithLauncher(t, machineKey, credentialID, "box-after-"+t.Name()); status != http.StatusUnauthorized || !strings.Contains(string(body), "LAUNCHER_INVALID") {
		t.Fatalf("enroll after the revoke = %d %s, want 401 LAUNCHER_INVALID", status, body)
	}
	for _, person := range []string{apitest.ContractOther, apitest.ContractApprover} {
		if logins := rig.MachineLoginsOf(t, person); len(logins) != 0 {
			t.Fatalf("%s's machine logins after the revoke = %s, want none", person, apitest.AsJSON(t, logins))
		}
	}

	daemonKey := apitest.ContractSigningKey(t)
	compact, err := record.Sign(daemonKey, rig.BrokerURL,
		[]record.AuthorizationDetail{{Type: "launcher_credential", Identifier: "cluster.example", Service: "legion-daemon"}}, "", "", nil, time.Now())
	if err != nil {
		t.Fatalf("record.Sign: %v", err)
	}
	status, body := rig.DeviceAuthorize(t, daemonKey, compact)
	if status != http.StatusBadRequest || !strings.Contains(string(body), "SERVICE_LOGS_IN_WITH_TOKEN") {
		t.Fatalf("a service's device-code login = %d %s, want 400 SERVICE_LOGS_IN_WITH_TOKEN", status, body)
	}
}

// TestContractAPersonsMachineLoginIsTheirsAloneToApproveThroughDispatch: a person's own machine
// login is refused NOT_APPROVER to every other signed-in person, and stays pending for the person
// it names.
func TestContractAPersonsMachineLoginIsTheirsAloneToApproveThroughDispatch(t *testing.T) {
	t.Parallel()
	rig := testserver.NewContractRig(t)
	machineKey := apitest.ContractSigningKey(t)
	compact, err := record.Sign(machineKey, rig.BrokerURL,
		[]record.AuthorizationDetail{{Type: "launcher_credential", Identifier: "contract-test-host"}}, "", apitest.ContractApprover, nil, time.Now())
	if err != nil {
		t.Fatalf("record.Sign: %v", err)
	}
	code, recordID := rig.StartMachineLogin(t, machineKey, compact, apitest.ContractOther)
	resp := apitest.DispatchRequest(t, rig.Dispatch, http.MethodPut, apitest.CredentialRequestStatePath(recordID), map[string]any{"state": "approved", "code": code}, apitest.ContractOther)
	if resp.Code != http.StatusForbidden || apitest.DecodeBody[apitest.ContractError](t, resp).Code != "NOT_APPROVER" {
		t.Fatalf("approve %s's machine login as %s = %d %s, want 403 NOT_APPROVER", apitest.ContractApprover, apitest.ContractOther, resp.Code, resp.Body.String())
	}
	if looked := rig.LookupMachineLogin(t, code, apitest.ContractApprover); looked.State != "pending" {
		t.Fatalf("the login after the refused approval = %+v, want pending", looked)
	}
}

// TestContractAnyoneApprovalCannotReleaseAPersonsWithheldSecret drives a request that was pending
// when its session's operator withheld one of its names: the session's {AUTO_TOKEN, SHARED_KEY}
// request waits on anyone and is in its operator's Inbox through Dispatch, the operator revokes
// the session's automatic AUTO_TOKEN grant from Live grants through Dispatch, and a second
// person, who owns nothing, approving it on the broker's page decides nothing; the operator,
// AUTO_TOKEN's owner, approves it there and the session reads AUTO_TOKEN on that approval.
func TestContractAnyoneApprovalCannotReleaseAPersonsWithheldSecret(t *testing.T) {
	t.Parallel()
	rig := testserver.NewContractRig(t)
	session := rig.NewSession(t, apitest.ContractApprover)
	auto := rig.Request(t, session, "", "AUTO_TOKEN")
	if auto.State != "granted" || auto.GrantID == nil {
		t.Fatalf("request = %s, want an automatic grant", apitest.AsJSON(t, auto))
	}
	mixed := rig.Request(t, session, "deploy", "AUTO_TOKEN", "SHARED_KEY")
	if mixed.State != "pending" || mixed.RecordID == nil {
		t.Fatalf("mixed request = %s, want pending", apitest.AsJSON(t, mixed))
	}
	if rows := rig.PendingFor(t, apitest.ContractApprover); len(rows) != 1 || rows[0].RecordID != *mixed.RecordID {
		t.Fatalf("%s's inbox = %+v, want the mixed request", apitest.ContractApprover, rows)
	}
	if resp := apitest.DispatchRequest(t, rig.Dispatch, http.MethodDelete, "/api/v2/credential-grants/"+*auto.GrantID, nil, apitest.ContractApprover); resp.Code != http.StatusNoContent {
		t.Fatalf("revoke = %d: %s", resp.Code, resp.Body.String())
	}
	rig.ApproveOnBrokerPageRefused(t, apitest.ContractOther, *mixed.RecordID, "policy")
	if n := rig.DecisionEvents(t, *mixed.RecordID); n != 0 {
		t.Fatalf("the request has %d decisions after %s approved it once %s withheld AUTO_TOKEN, want none", n, apitest.ContractOther, apitest.ContractApprover)
	}
	rig.ApproveOnBrokerPage(t, apitest.ContractApprover, *mixed.RecordID)
	if status, released := rig.Values(t, session, rig.GrantOf(t, session, mixed.RequestID)); status != http.StatusOK || released["AUTO_TOKEN"] == "" {
		t.Fatalf("values of the owner's approval = %d %v, want AUTO_TOKEN released", status, released)
	}
}

// TestContractExpiredSecretRequestStaysInTheInboxUntilDismissed is check
// c-expired-request-listed's sequence for a secret request, through Dispatch's own routes and the
// real broker. Two requests wait on one approver, both sessions live, and one is moved past its
// deadline with no sweep run: the approver's inbox holds both, the live one pending and first with
// the deadline the broker's clock stamped, the overdue one expired with its deadline. Dispatch's
// approve and deny of the overdue one are still the broker's 403 DECIDE_ON_BROKER_PAGE. After the
// broker's sweep ends the overdue request the inbox still holds both, as they were, and a sweep
// just before the live request's deadline ends nothing. Another person's dismissal is refused
// whatever their browser's body names; the approver's dismissal answers 200, and the inbox then
// holds the live request alone.
func TestContractExpiredSecretRequestStaysInTheInboxUntilDismissed(t *testing.T) {
	t.Parallel()
	rig := testserver.NewContractRig(t)
	late := rig.CreatePendingAgentSecretRecord(t, "needed before its deadline", "DEEL_API_KEY")
	live := rig.CreatePendingAgentSecretRecord(t, "needed now", "DEEL_API_KEY")
	deadline := rig.Overdue(t, late.RequestID)
	both := []string{live.RecordID + "=pending", late.RecordID + "=expired"}

	rows := rig.InboxFor(t, apitest.ContractApprover, both...)
	due := rig.Clock.Now().Add(rig.RequestMachine.PendingTTL)
	if !rows[0].ExpiresAt.Equal(due) || rows[0].ApproveURL != rig.BrokerURL+"/approve/"+live.RecordID {
		t.Fatalf("the live row = %+v, want its deadline %s, the broker's clock plus its %s TTL, and its page on the broker",
			rows[0], due, rig.RequestMachine.PendingTTL)
	}
	if !rows[1].ExpiresAt.Equal(deadline) || rows[1].Kind != "agent_secret" || !slices.Equal(rows[1].Identifiers, []string{"DEEL_API_KEY"}) {
		t.Fatalf("the overdue row = %+v, want the DEEL_API_KEY request with its deadline %s", rows[1], deadline)
	}
	page := rig.BrokerURL + "/approve/" + late.RecordID
	lateState := apitest.CredentialRequestStatePath(late.RecordID)
	for _, state := range []string{"approved", "denied"} {
		resp := apitest.DispatchRequest(t, rig.Dispatch, http.MethodPut, lateState, map[string]any{"state": state}, apitest.ContractApprover)
		if refusal := apitest.DecodeBody[apitest.ContractError](t, resp); resp.Code != http.StatusForbidden || refusal.Code != "DECIDE_ON_BROKER_PAGE" || refusal.ApproveURL != page {
			t.Fatalf("%s for the overdue request = %d %s, want 403 DECIDE_ON_BROKER_PAGE naming %s", state, resp.Code, resp.Body.String(), page)
		}
	}
	if n := rig.DecisionEvents(t, late.RecordID); n != 0 {
		t.Fatalf("the overdue request has %d decisions after Dispatch's approve and deny, want none", n)
	}

	if n, err := rig.RequestMachine.ExpirePending(context.Background(), deadline.Add(time.Microsecond)); err != nil || n != 1 {
		t.Fatalf("the broker's sweep a microsecond past %s = %d, %v; want the overdue request alone expired", deadline, n, err)
	}
	rig.InboxFor(t, apitest.ContractApprover, both...)
	if n, err := rig.RequestMachine.ExpirePending(context.Background(), due.Add(-time.Microsecond)); err != nil || n != 0 {
		t.Fatalf("the broker's sweep a microsecond before the live request's deadline %s = %d, %v; want nothing expired", due, n, err)
	}

	refused := apitest.DispatchRequest(t, rig.Dispatch, http.MethodPut, lateState, map[string]any{"state": "dismissed", "approver": apitest.ContractApprover}, apitest.ContractOther)
	if refused.Code != http.StatusForbidden || apitest.DecodeBody[apitest.ContractError](t, refused).Code != "NOT_APPROVER" {
		t.Fatalf("dismiss as %s = %d %s, want 403 NOT_APPROVER", apitest.ContractOther, refused.Code, refused.Body.String())
	}
	rig.InboxFor(t, apitest.ContractApprover, both...)

	rig.DismissThroughDispatch(t, late.RecordID, apitest.ContractApprover, map[string]any{"state": "dismissed"})
	rig.InboxFor(t, apitest.ContractApprover, live.RecordID+"=pending")
}

// TestContractExpiredMachineLoginStaysInTheInboxUntilDismissed is the same sequence for a machine
// login: one written with a deadline already passed beside a live one the machine opened through
// the broker's device authorization. The approver's inbox holds both, the live one pending and
// first with the deadline the broker's clock stamped, the overdue one expired with its machine and
// its deadline and no page. Dispatch's approve and deny of the overdue one, with its own code, are
// the broker's 409 RECORD_TERMINAL and write nothing. After the broker's machine-login sweep
// records it expired, the inbox still holds both, and still does after a sweep just before the
// live login's deadline; the approver's dismissal answers 200, and the inbox then holds the live
// login alone.
func TestContractExpiredMachineLoginStaysInTheInboxUntilDismissed(t *testing.T) {
	t.Parallel()
	rig := testserver.NewContractRig(t)
	const expiredCode = "BCDF-GHJK"
	expired, deadline := rig.ExpiredMachineLogin(t, "contract-expired-host", expiredCode)
	machineKey := apitest.ContractSigningKey(t)
	compact, err := record.Sign(machineKey, rig.BrokerURL,
		[]record.AuthorizationDetail{{Type: record.KindLauncherCredential, Identifier: "contract-live-host"}}, "", apitest.ContractApprover, nil, time.Now())
	if err != nil {
		t.Fatalf("record.Sign: %v", err)
	}
	_, live := rig.StartMachineLogin(t, machineKey, compact, apitest.ContractApprover)
	both := []string{live + "=pending", expired + "=expired"}

	rows := rig.InboxFor(t, apitest.ContractApprover, both...)
	due := rig.Clock.Now().Add(rig.MachineLogins.PendingTTL)
	if !rows[0].ExpiresAt.Equal(due) {
		t.Fatalf("the live row = %+v, want its deadline %s, the broker's clock plus its %s TTL", rows[0], due, rig.MachineLogins.PendingTTL)
	}
	if !rows[1].ExpiresAt.Equal(deadline) || rows[1].Kind != record.KindLauncherCredential ||
		!slices.Equal(rows[1].Identifiers, []string{"contract-expired-host"}) || rows[1].ApproveURL != "" {
		t.Fatalf("the overdue row = %+v, want the machine contract-expired-host with its deadline %s and no page", rows[1], deadline)
	}
	for _, state := range []string{"approved", "denied"} {
		resp := apitest.DispatchRequest(t, rig.Dispatch, http.MethodPut, apitest.CredentialRequestStatePath(expired), map[string]any{"state": state, "code": expiredCode}, apitest.ContractApprover)
		if resp.Code != http.StatusConflict || apitest.DecodeBody[apitest.ContractError](t, resp).Code != "RECORD_TERMINAL" {
			t.Fatalf("%s for the overdue machine login = %d %s, want 409 RECORD_TERMINAL", state, resp.Code, resp.Body.String())
		}
	}
	if n := rig.DecisionEvents(t, expired); n != 0 {
		t.Fatalf("the overdue machine login has %d decisions after Dispatch's approve and deny, want none", n)
	}

	if err := rig.MachineLogins.ExpirePending(context.Background(), deadline.Add(time.Microsecond)); err != nil {
		t.Fatalf("the broker's machine-login sweep a microsecond past %s: %v", deadline, err)
	}
	var swept int
	if err := rig.BrokerStore.Pool.QueryRow(context.Background(),
		`select count(*) from credential_request_events where record_id=$1 and event='expired'`, expired).Scan(&swept); err != nil || swept != 1 {
		t.Fatalf("the sweep wrote %d expired events for the overdue login (%v), want one", swept, err)
	}
	rig.InboxFor(t, apitest.ContractApprover, both...)
	if err := rig.MachineLogins.ExpirePending(context.Background(), due.Add(-time.Microsecond)); err != nil {
		t.Fatalf("the broker's machine-login sweep a microsecond before the live login's deadline %s: %v", due, err)
	}
	rig.InboxFor(t, apitest.ContractApprover, both...)

	rig.DismissThroughDispatch(t, expired, apitest.ContractApprover, map[string]any{"state": "dismissed", "approver": apitest.ContractOther})
	rig.InboxFor(t, apitest.ContractApprover, live+"=pending")
}

func TestContractABoxApproveRequestIsDecidedOnlyAtTheBrowser(t *testing.T) {
	t.Parallel()
	introspection := ciphertokentest.NewStubBroker(t)
	rig := testserver.NewContractRig(t, introspection)
	caller := testserver.NewBrokerCaller(t)
	const proxyToken, boxToken = "proxy-approve", "confirmed-box"
	proxy, box := apitest.ApproveOnlyAnswer(caller.Jkt), apitest.SignInApproveAnswer(caller.Jkt)
	proxy.Person, box.Person = apitest.ContractApprover, apitest.ContractApprover
	introspection.Says(proxyToken, proxy)
	introspection.Says(boxToken, box)
	personal := testserver.PersonalTokenOwnedBy(t, rig.DispatchStore, apitest.ContractApprover, model.ScopePerson, model.ScopeApprove)
	const machine = "box@machines.example"
	first, firstKey := rig.OpenBoxApprove(t, machine)
	second, secondKey := rig.OpenBoxApprove(t, machine)
	third, thirdKey := rig.OpenBoxApprove(t, machine)
	fourth, fourthKey := rig.OpenBoxApprove(t, machine)
	const browserRequired = "BROWSER_SIGN_IN_REQUIRED"

	browser := func(t *testing.T, method, path string, body any) *httptest.ResponseRecorder {
		t.Helper()
		return apitest.DispatchRequest(t, rig.Dispatch, method, path, body, apitest.ContractApprover)
	}
	send := func(r *http.Request) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		rig.Dispatch.ServeHTTP(w, r)
		return w
	}
	assertStored := func(t *testing.T, thumbprint string, want bool) {
		t.Helper()
		var got bool
		err := rig.BrokerStore.Pool.QueryRow(t.Context(), `select approve from person_signins where person=$1 and thumbprint=$2`,
			apitest.ContractApprover, thumbprint).Scan(&got)
		if err != nil || got != want {
			t.Fatalf("stored approve = %t (%v), want %t for %s", got, err, want, thumbprint)
		}
	}
	assertRefusal := func(t *testing.T, response *httptest.ResponseRecorder, status int, code string) {
		t.Helper()
		if response.Code != status || apitest.DecodeBody[apitest.RefusalAnswer](t, response).Code != code {
			t.Fatalf("Dispatch = %d %s, want %d %s", response.Code, response.Body.String(), status, code)
		}
	}
	t.Run("browser looks up and confirms", func(t *testing.T) {
		for _, path := range []string{"/api/v1/credential-requests/machine-lookup", "/api/v2/machine-login-lookups"} {
			t.Run(path, func(t *testing.T) {
				response := browser(t, http.MethodPost, path, map[string]string{"code": first.Code})
				got := apitest.DecodeBody[wire.RecordResponse](t, response)
				if response.Code != http.StatusOK || got.Kind != wire.KindPersonSignInApprove || got.RecordID != first.ID ||
					got.State != "pending" || got.MachineAccount == nil || *got.MachineAccount != machine ||
					got.Thumbprint == nil || *got.Thumbprint != firstKey {
					t.Fatalf("box-approve lookup = %d %s, want the pending request, machine account and box key", response.Code, response.Body.String())
				}
			})
		}
		response := browser(t, http.MethodPost, "/api/v1/credential-requests/"+first.ID+"/approve",
			map[string]any{"code": first.Code, "scopes": []string{"approve"}})
		if response.Code != http.StatusOK || apitest.DecodeBody[wire.RecordResponse](t, response).State != "approved" {
			t.Fatalf("approve = %d %s, want 200 approved", response.Code, response.Body.String())
		}
		assertStored(t, firstKey, true)
		assertStored(t, secondKey, false)
	})
	t.Run("browser on v2 approves with scopes", func(t *testing.T) {
		path := apitest.CredentialRequestStatePath(fourth.ID)
		response := browser(t, http.MethodPut, path,
			map[string]any{"state": "approved", "code": fourth.Code, "scopes": []string{"approve"}})
		if response.Code != http.StatusOK || apitest.DecodeBody[wire.RecordResponse](t, response).State != "approved" {
			t.Fatalf("approve = %d %s, want 200 approved after reading the decision", response.Code, response.Body.String())
		}
		assertStored(t, fourthKey, true)
	})
	t.Run("browser on v2 approves nothing without scopes, and denies", func(t *testing.T) {
		path := apitest.CredentialRequestStatePath(second.ID)
		assertRefusal(t, browser(t, http.MethodPut, path, map[string]string{"state": "approved", "code": second.Code}),
			http.StatusBadRequest, apicode.ScopesRequired.Name())
		assertStored(t, secondKey, false)
		response := browser(t, http.MethodPut, path, map[string]string{"state": "denied", "code": second.Code})
		if response.Code != http.StatusOK || apitest.DecodeBody[wire.RecordResponse](t, response).State != "denied" {
			t.Fatalf("deny = %d %s, want 200 denied after reading the decision", response.Code, response.Body.String())
		}
		assertStored(t, secondKey, false)
	})
	t.Run("token decisions and lookups", func(t *testing.T) {
		for _, action := range []string{"approve", "deny"} {
			for _, row := range apitest.MachineCredentialRelays(third.ID, third.Code, action) {
				t.Run(row.Method+" "+strings.ReplaceAll(row.Path, third.ID, "{id}")+", in the "+action+" pass", func(t *testing.T) {
					proxy := caller.Presenting(t, row.Method, row.Path, proxyToken, row.Body)
					person := apitest.BrokerRequest(t, row.Method, row.Path, row.Body, "Bearer "+personal, "")
					for _, r := range []*http.Request{proxy, person} {
						r.Header.Set(wire.HeaderApproverBrowser, "true")
						assertRefusal(t, send(r), http.StatusForbidden, browserRequired)
						assertStored(t, thirdKey, false)
					}
				})
			}
		}
		path := apitest.CredentialRequestStatePath(third.ID)
		assertRefusal(t, send(caller.Presenting(t, http.MethodPut, path, proxyToken, map[string]string{"state": "approved"})),
			http.StatusForbidden, browserRequired)
		assertStored(t, thirdKey, false)
	})
	t.Run("direct broker decision without the browser header", func(t *testing.T) {
		status, body := rig.BrokerReq(t, http.MethodPost, "/v1/credential-requests/"+third.ID+"/approve",
			map[string]string{"Authorization": "Bearer " + rig.DispatchToken},
			map[string]any{"approver": apitest.ContractApprover, "code": third.Code, "scopes": []string{"approve"}})
		var refusal apitest.RefusalAnswer
		if err := json.Unmarshal(body, &refusal); err != nil || status != http.StatusForbidden || refusal.Code != browserRequired {
			t.Fatalf("broker without header = %d %s, want 403 %s", status, body, browserRequired)
		}
		assertStored(t, thirdKey, false)
	})
	t.Run("box token can still dismiss", func(t *testing.T) {
		id, _ := rig.ExpiredMachineLogin(t, "expired-box", "BCDF-2345")
		path := apitest.CredentialRequestStatePath(id)
		response := send(caller.Presenting(t, http.MethodPut, path, boxToken, map[string]string{"state": "dismissed"}))
		if response.Code != http.StatusOK {
			t.Fatalf("box token dismissal = %d %s, want 200", response.Code, response.Body.String())
		}
	})
	for _, dispatchSignIn := range []bool{false, true} {
		name := "machine login"
		if dispatchSignIn {
			name = "Dispatch sign-in"
		}
		t.Run("approve-only token still decides a "+name, func(t *testing.T) {
			key := apitest.ContractSigningKey(t)
			detail := record.AuthorizationDetail{Type: "launcher_credential", Identifier: "legacy-box"}
			scope := oauthwire.Scope
			if dispatchSignIn {
				detail.Actions = []string{oauthwire.ScopePerson}
				scope = oauthwire.ScopeDispatch
			}
			compact, err := record.Sign(key, rig.BrokerURL, []record.AuthorizationDetail{detail}, "A contract sign-in", apitest.ContractApprover, nil, time.Now())
			if err != nil {
				t.Fatal(err)
			}
			status, body := rig.DeviceAuthorize(t, key, compact, scope)
			var created struct {
				Code string `json:"user_code"`
			}
			if err := json.Unmarshal(body, &created); err != nil || status != http.StatusOK || created.Code == "" {
				t.Fatalf("device authorization = %d %s, want a code for the %s", status, body, name)
			}
			input := map[string]any{"code": created.Code}
			response := send(caller.Presenting(t, http.MethodPost, "/api/v1/credential-requests/machine-lookup", proxyToken, input))
			got := apitest.DecodeBody[wire.RecordResponse](t, response)
			if response.Code != http.StatusOK || got.Kind != "launcher_credential" || got.State != "pending" || (got.DispatchScopes != nil) != dispatchSignIn {
				t.Fatalf("approve-only lookup = %d %s, want the pending %s", response.Code, response.Body.String(), name)
			}
			if dispatchSignIn {
				input["scopes"] = detail.Actions
			}
			path := "/api/v1/credential-requests/" + got.RecordID + "/approve"
			response = send(caller.Presenting(t, http.MethodPost, path, proxyToken, input))
			if response.Code != http.StatusOK || apitest.DecodeBody[wire.RecordResponse](t, response).State != "approved" {
				t.Fatalf("approve-only decision = %d %s, want 200 approved", response.Code, response.Body.String())
			}
		})
	}
}
