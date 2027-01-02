//go:build testhooks

package requests_test

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/ciphercontrol"
	"github.com/sjawhar/envoy/cipherfake"
	"github.com/sjawhar/envoy/cipheroauth"
	"github.com/sjawhar/envoy/cipherwire"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// TestContractDispatchDecidesNoSecretRequest: Dispatch's approve and deny of a pending secret
// request, by its approver or anyone else and whatever the browser's body names, each relay the
// broker's 403 DECIDE_ON_BROKER_PAGE carrying the record's page on the broker, and decide nothing:
// the record stays pending in its approver's inbox. Once it is approved on that page, Dispatch's
// approve still decides nothing.
func TestContractDispatchDecidesNoSecretRequest(t *testing.T) {
	t.Parallel()
	rig := testserver.NewContractRig(t)
	pending := rig.SecretRequest(apitest.ContractApprover, "DEEL_API_KEY", time.Now().Add(time.Hour))
	rig.Broker.SetPending(pending)
	refused := func(login string, body map[string]string) {
		t.Helper()
		resp := apitest.DispatchRequest(t, rig.Dispatch, http.MethodPut, apitest.CredentialRequestStatePath(pending.RecordID), body, login)
		if refusal := apitest.DecodeBody[apitest.ContractError](t, resp); resp.Code != http.StatusForbidden || refusal.Code != "DECIDE_ON_BROKER_PAGE" || refusal.ApproveURL != pending.ApproveURL {
			t.Fatalf("%s as %s = %d %s, want 403 DECIDE_ON_BROKER_PAGE naming %s", body["state"], login, resp.Code, resp.Body.String(), pending.ApproveURL)
		}
	}
	for _, state := range []string{"approved", "denied"} {
		for _, login := range []string{apitest.ContractApprover, apitest.ContractOther} {
			refused(login, map[string]string{"state": state, "approver": apitest.ContractApprover, "code": "ABCD-1234"})
		}
	}
	if rows := rig.PendingFor(t, apitest.ContractApprover); len(rows) != 1 || rows[0].RecordID != pending.RecordID {
		t.Fatalf("%s's inbox = %+v, want the record %s still pending", apitest.ContractApprover, rows, pending.RecordID)
	}

	pending.State = "approved"
	rig.Broker.SetPending(pending)
	refused(apitest.ContractApprover, map[string]string{"state": "approved"})
}

func TestContractAnApprovalWithAMisspeltMemberDecidesNothing(t *testing.T) {
	t.Parallel()
	rig := testserver.NewContractRig(t)
	expires := time.Now().Add(apitest.PastTheRun)
	machineLogin := apitest.ContractMachineLogin("box-1", expires)
	signIn := apitest.ContractMachineLogin("box-2", expires, cipheroauth.ScopePerson)
	boxSignIn, box := apitest.ContractBox("dev@box-3")
	rig.Broker.SetSignIns(boxSignIn)
	rig.PutLogins(machineLogin, signIn, box)
	for _, tc := range []struct {
		name    string
		login   cipherfake.MachineLogin
		scopes  []string
		refusal string
	}{
		{"a machine login, which takes no scopes", machineLogin, []string{}, "SCOPE_NOT_ASKED"},
		{"a Dispatch sign-in", signIn, []string{cipheroauth.ScopePerson}, ""},
		{"a box sign-in", box, []string{cipheroauth.ScopeApprove}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			approve := func(member string) *httptest.ResponseRecorder {
				body := map[string]any{"state": "approved", "code": tc.login.Code}
				if member != "" {
					body[member] = tc.scopes
				}
				return apitest.DispatchRequest(t, rig.Dispatch, http.MethodPatch,
					"/api/v2/me/credential-requests/"+tc.login.Record.RecordID, body, apitest.ContractApprover)
			}
			pending := func(after string) {
				t.Helper()
				if held := rig.LookupMachineLogin(t, tc.login.Code, apitest.ContractApprover); held.State != "pending" {
					t.Fatalf("after an approval with %s the request is %s, want it pending", after, held.State)
				}
			}
			for _, member := range []string{"scope", "Scopes"} {
				apitest.RequireRefused(t, approve(member), http.StatusBadRequest, apicode.InvalidInput.Name(), "body."+member)
				pending(member)
			}
			rightly := "scopes"
			if tc.refusal != "" {
				apitest.RequireRefused(t, approve(rightly), http.StatusBadRequest, tc.refusal)
				pending(rightly)
				rightly = ""
			}
			if response := approve(rightly); response.Code != http.StatusOK {
				t.Fatalf("the approval in its right form = %d %s, want 200", response.Code, response.Body.String())
			}
		})
	}
}

// TestContractMachineLoginDeniedThroughDispatch: a person denies their machine's login through
// Dispatch with its code, as they approve one: another code is refused CODE_MISMATCH and leaves it
// pending, its own code denies it, and a later approve is the broker's 409 RECORD_TERMINAL.
func TestContractMachineLoginDeniedThroughDispatch(t *testing.T) {
	t.Parallel()
	rig := testserver.NewContractRig(t)
	login := apitest.ContractMachineLogin("contract-test-host", time.Now().Add(time.Hour))
	rig.PutLogins(login)
	code := login.Code
	recordID := rig.PendingMachineLogin(t, code, apitest.ContractApprover)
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

// TestContractGrantsListAndRevokeByApproverThroughDispatch lists an approved request's grant through
// Dispatch's own grants route, then revokes it as the signed-in approver — refused for another
// login — the human path that ends a grant, distinct from a session ending its own.
func TestContractGrantsListAndRevokeByApproverThroughDispatch(t *testing.T) {
	t.Parallel()
	rig := testserver.NewContractRig(t)
	grantID := uuid.NewString()
	rig.Broker.SetGrants(cipherfake.GrantRow{ListedFor: apitest.ContractApprover, ApproverGrantResp: cipherwire.ApproverGrantResp{
		GrantID: grantID, Granted: "approval", Approver: new(apitest.ContractApprover), Names: []string{"DEEL_API_KEY"}, CreatedAt: time.Now(),
	}})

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
// second signed-in person's; once it is approved on the broker's page, it leaves the inbox.
func TestContractASharedSecretsRequestIsInItsOperatorsInboxAndAnyoneApprovesIt(t *testing.T) {
	t.Parallel()
	rig := testserver.NewContractRig(t)
	pending := rig.SecretRequest(cipherfake.Anyone, "SHARED_KEY", time.Now().Add(time.Hour))
	pending.Operator = apitest.ContractApprover
	rig.Broker.SetPending(pending)

	rows := rig.PendingFor(t, apitest.ContractApprover)
	if len(rows) != 1 || rows[0].RecordID != pending.RecordID || rows[0].Kind != "agent_secret" || len(rows[0].Identifiers) != 1 || rows[0].Identifiers[0] != "SHARED_KEY" {
		t.Fatalf("%s's inbox = %+v, want the SHARED_KEY request %s", apitest.ContractApprover, rows, pending.RecordID)
	}
	if rows := rig.PendingFor(t, apitest.ContractOther); len(rows) != 0 {
		t.Fatalf("%s's inbox = %+v, want empty: the request is its session's operator's to be asked", apitest.ContractOther, rows)
	}

	pending.State = "approved"
	rig.Broker.SetPending(pending)
	for _, login := range []string{apitest.ContractApprover, apitest.ContractOther} {
		if rows := rig.PendingFor(t, login); len(rows) != 0 {
			t.Fatalf("%s's inbox after the approval = %+v, want empty", login, rows)
		}
	}
}

// TestContractAnAutomaticGrantIsListedRevokedAndThenAsksItsOwner drives an automatic grant through
// Dispatch's Live grants: the person whose session holds it sees it listed as automatic, with no
// approver and no record, and nobody else does; another person cannot revoke it and its operator
// can, through the same route as an approved grant; the request that the session then makes for the
// secret is in its owner's inbox and nobody else's.
func TestContractAnAutomaticGrantIsListedRevokedAndThenAsksItsOwner(t *testing.T) {
	t.Parallel()
	rig := testserver.NewContractRig(t)
	grantID := uuid.NewString()
	rig.Broker.SetGrants(cipherfake.GrantRow{ListedFor: apitest.ContractApprover, ApproverGrantResp: cipherwire.ApproverGrantResp{
		GrantID: grantID, Granted: "automatic", Names: []string{"AUTO_TOKEN"}, CreatedAt: time.Now(),
	}})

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
	if listed := rig.GrantsOf(t, apitest.ContractApprover); len(listed) != 0 {
		t.Fatalf("grants after the revoke = %s, want none", apitest.AsJSON(t, listed))
	}

	again := rig.SecretRequest(apitest.ContractApprover, "AUTO_TOKEN", time.Now().Add(time.Hour))
	rig.Broker.SetPending(again)
	if rows := rig.PendingFor(t, apitest.ContractApprover); len(rows) != 1 || rows[0].RecordID != again.RecordID {
		t.Fatalf("the owner's inbox = %+v, want the request %s", rows, again.RecordID)
	}
	if rows := rig.PendingFor(t, apitest.ContractOther); len(rows) != 0 {
		t.Fatalf("%s's inbox = %+v, want none: the request waits on its owner alone", apitest.ContractOther, rows)
	}
}

// TestContractAPersonRevokesTheirMachineLoginThroughDispatch drives the machine-login page's
// routes: the person who approved their machine's login sees it listed, and nobody else does;
// another person's revoke is refused whatever their browser's body names and leaves it listed; the
// person's own revoke ends it.
func TestContractAPersonRevokesTheirMachineLoginThroughDispatch(t *testing.T) {
	t.Parallel()
	rig := testserver.NewContractRig(t)
	login := apitest.ContractMachineLogin("contract-test-host", time.Now().Add(time.Hour))
	rig.PutLogins(login)
	credentialID := rig.ApproveMachineLogin(t, login)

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
	if logins := rig.MachineLoginsOf(t, apitest.ContractApprover); len(logins) != 1 || logins[0].CredentialID != credentialID {
		t.Fatalf("%s's machine logins after the refused revoke = %+v, want the one approved for contract-test-host", apitest.ContractApprover, logins)
	}

	resp = apitest.DispatchRequest(t, rig.Dispatch, http.MethodDelete, loginPath, nil, apitest.ContractApprover)
	if resp.Code != http.StatusNoContent {
		t.Fatalf("revoke as %s = %d %s, want 204", apitest.ContractApprover, resp.Code, resp.Body.String())
	}
	if logins := rig.MachineLoginsOf(t, apitest.ContractApprover); len(logins) != 0 {
		t.Fatalf("%s's machine logins after the revoke = %+v, want none", apitest.ContractApprover, logins)
	}
}

// TestContractAServicesTokenLoginIsListedAndRevokedByAnyoneThroughDispatch: the Legion daemon's
// token login, which no person approves and which has no operator, is listed through Dispatch for
// every signed-in person, naming its service and its ServiceAccount and no approver; any person's
// revoke, whoever their browser's body names, ends it.
func TestContractAServicesTokenLoginIsListedAndRevokedByAnyoneThroughDispatch(t *testing.T) {
	t.Parallel()
	rig := testserver.NewContractRig(t)
	credentialID := uuid.NewString()
	rig.Broker.SetLauncherCredentials(cipherfake.LauncherCredentialRow{ListedFor: cipherfake.Anyone, LauncherCredentialResp: cipherwire.LauncherCredentialResp{
		CredentialID: credentialID, Host: "legion-system/legion-daemon-contract", Service: new("legion-daemon"), Subject: new(apitest.ContractDaemonAccount),
		IssuedAt: time.Now(), ExpiresAt: time.Now().Add(time.Hour),
	}})

	for _, person := range []string{apitest.ContractOther, apitest.ContractApprover} {
		logins := rig.MachineLoginsOf(t, person)
		if len(logins) != 1 || logins[0].CredentialID != credentialID || logins[0].Host != "legion-system/legion-daemon-contract" ||
			logins[0].Service == nil || *logins[0].Service != "legion-daemon" || logins[0].ApprovedBy != "" ||
			logins[0].Subject == nil || *logins[0].Subject != apitest.ContractDaemonAccount {
			t.Fatalf("%s's machine logins = %s, want legion-daemon's token login for %s, approved by no one", person, apitest.AsJSON(t, logins), apitest.ContractDaemonAccount)
		}
	}

	loginPath := "/api/v2/machine-logins/" + credentialID
	resp := apitest.DispatchRequest(t, rig.Dispatch, http.MethodDelete, loginPath, map[string]any{"approver": apitest.ContractOther}, apitest.ContractApprover)
	if resp.Code != http.StatusNoContent {
		t.Fatalf("revoke as %s = %d %s, want 204", apitest.ContractApprover, resp.Code, resp.Body.String())
	}
	for _, person := range []string{apitest.ContractOther, apitest.ContractApprover} {
		if logins := rig.MachineLoginsOf(t, person); len(logins) != 0 {
			t.Fatalf("%s's machine logins after the revoke = %s, want none", person, apitest.AsJSON(t, logins))
		}
	}
}

// TestContractAPersonsMachineLoginIsTheirsAloneToApproveThroughDispatch: a person's own machine
// login is refused NOT_APPROVER to every other signed-in person, and stays pending for the person
// it names.
func TestContractAPersonsMachineLoginIsTheirsAloneToApproveThroughDispatch(t *testing.T) {
	t.Parallel()
	rig := testserver.NewContractRig(t)
	login := apitest.ContractMachineLogin("contract-test-host", time.Now().Add(time.Hour))
	rig.PutLogins(login)
	code := login.Code
	recordID := rig.PendingMachineLogin(t, code, apitest.ContractOther)
	resp := apitest.DispatchRequest(t, rig.Dispatch, http.MethodPut, apitest.CredentialRequestStatePath(recordID), map[string]any{"state": "approved", "code": code}, apitest.ContractOther)
	if resp.Code != http.StatusForbidden || apitest.DecodeBody[apitest.ContractError](t, resp).Code != "NOT_APPROVER" {
		t.Fatalf("approve %s's machine login as %s = %d %s, want 403 NOT_APPROVER", apitest.ContractApprover, apitest.ContractOther, resp.Code, resp.Body.String())
	}
	if looked := rig.LookupMachineLogin(t, code, apitest.ContractApprover); looked.State != "pending" {
		t.Fatalf("the login after the refused approval = %+v, want pending", looked)
	}
}

// TestContractExpiredSecretRequestStaysInTheInboxUntilDismissed: two requests wait on one approver,
// and one is past its deadline. The approver's inbox holds both, the live one pending and first, the
// overdue one expired, each with its deadline. Dispatch's approve and deny of the overdue one are
// still the broker's 403 DECIDE_ON_BROKER_PAGE. Another person's dismissal is refused whatever their
// browser's body names; the approver's dismissal answers 200, and the inbox then holds the live
// request alone.
func TestContractExpiredSecretRequestStaysInTheInboxUntilDismissed(t *testing.T) {
	t.Parallel()
	rig := testserver.NewContractRig(t)
	late := rig.SecretRequest(apitest.ContractApprover, "DEEL_API_KEY", time.Now().Add(-time.Hour))
	live := rig.SecretRequest(apitest.ContractApprover, "DEEL_API_KEY", time.Now().Add(time.Hour))
	rig.Broker.SetPending(late, live)
	both := []string{live.RecordID + "=pending", late.RecordID + "=expired"}

	rows := rig.InboxFor(t, apitest.ContractApprover, both...)
	if !rows[0].ExpiresAt.Equal(live.ExpiresAt) || rows[0].ApproveURL != live.ApproveURL {
		t.Fatalf("the live row = %+v, want its deadline %s and its page on the broker", rows[0], live.ExpiresAt)
	}
	if !rows[1].ExpiresAt.Equal(late.ExpiresAt) || rows[1].Kind != "agent_secret" || !slices.Equal(rows[1].Identifiers, []string{"DEEL_API_KEY"}) {
		t.Fatalf("the overdue row = %+v, want the DEEL_API_KEY request with its deadline %s", rows[1], late.ExpiresAt)
	}
	lateState := apitest.CredentialRequestStatePath(late.RecordID)
	for _, state := range []string{"approved", "denied"} {
		resp := apitest.DispatchRequest(t, rig.Dispatch, http.MethodPut, lateState, map[string]any{"state": state}, apitest.ContractApprover)
		if refusal := apitest.DecodeBody[apitest.ContractError](t, resp); resp.Code != http.StatusForbidden || refusal.Code != "DECIDE_ON_BROKER_PAGE" || refusal.ApproveURL != late.ApproveURL {
			t.Fatalf("%s for the overdue request = %d %s, want 403 DECIDE_ON_BROKER_PAGE naming %s", state, resp.Code, resp.Body.String(), late.ApproveURL)
		}
	}
	rig.InboxFor(t, apitest.ContractApprover, both...)

	refused := apitest.DispatchRequest(t, rig.Dispatch, http.MethodPut, lateState, map[string]any{"state": "dismissed", "approver": apitest.ContractApprover}, apitest.ContractOther)
	if refused.Code != http.StatusForbidden || apitest.DecodeBody[apitest.ContractError](t, refused).Code != "NOT_APPROVER" {
		t.Fatalf("dismiss as %s = %d %s, want 403 NOT_APPROVER", apitest.ContractOther, refused.Code, refused.Body.String())
	}
	rig.InboxFor(t, apitest.ContractApprover, both...)

	rig.DismissThroughDispatch(t, late.RecordID, apitest.ContractApprover, map[string]any{"state": "dismissed"})
	rig.InboxFor(t, apitest.ContractApprover, live.RecordID+"=pending")
}

// TestContractExpiredMachineLoginStaysInTheInboxUntilDismissed is the same sequence for a machine
// login: the approver's inbox holds the live one pending and first, and the overdue one expired with
// its machine and no page, each with its deadline. Dispatch's approve and deny of the overdue one,
// with its own code, are the broker's 409 RECORD_TERMINAL and leave both as they were; the
// approver's dismissal answers 200, and the inbox then holds the live login alone.
func TestContractExpiredMachineLoginStaysInTheInboxUntilDismissed(t *testing.T) {
	t.Parallel()
	rig := testserver.NewContractRig(t)
	expired := apitest.ContractMachineLogin("contract-expired-host", time.Now().Add(-time.Hour))
	live := apitest.ContractMachineLogin("contract-live-host", time.Now().Add(time.Hour))
	rig.PutLogins(expired, live)
	both := []string{live.Record.RecordID + "=pending", expired.Record.RecordID + "=expired"}

	rows := rig.InboxFor(t, apitest.ContractApprover, both...)
	if !rows[0].ExpiresAt.Equal(live.Record.ExpiresAt) {
		t.Fatalf("the live row = %+v, want its deadline %s", rows[0], live.Record.ExpiresAt)
	}
	if !rows[1].ExpiresAt.Equal(expired.Record.ExpiresAt) || rows[1].Kind != "launcher_credential" ||
		!slices.Equal(rows[1].Identifiers, []string{"contract-expired-host"}) || rows[1].ApproveURL != "" {
		t.Fatalf("the overdue row = %+v, want the machine contract-expired-host with its deadline %s and no page", rows[1], expired.Record.ExpiresAt)
	}
	expiredState := apitest.CredentialRequestStatePath(expired.Record.RecordID)
	for _, state := range []string{"approved", "denied"} {
		resp := apitest.DispatchRequest(t, rig.Dispatch, http.MethodPut, expiredState, map[string]any{"state": state, "code": expired.Code}, apitest.ContractApprover)
		if resp.Code != http.StatusConflict || apitest.DecodeBody[apitest.ContractError](t, resp).Code != "RECORD_TERMINAL" {
			t.Fatalf("%s for the overdue machine login = %d %s, want 409 RECORD_TERMINAL", state, resp.Code, resp.Body.String())
		}
	}
	rig.InboxFor(t, apitest.ContractApprover, both...)

	rig.DismissThroughDispatch(t, expired.Record.RecordID, apitest.ContractApprover, map[string]any{"state": "dismissed", "approver": apitest.ContractOther})
	rig.InboxFor(t, apitest.ContractApprover, live.Record.RecordID+"=pending")
}

func TestContractABoxApproveRequestIsDecidedOnlyAtTheBrowser(t *testing.T) {
	t.Parallel()
	rig := testserver.NewContractRig(t)
	caller := testserver.NewBrokerCaller(t)
	proxy, box := apitest.ApproveOnlyAnswer(caller.Jkt), apitest.SignInApproveAnswer(caller.Jkt)
	proxy.Person, box.Person = apitest.ContractApprover, apitest.ContractApprover
	proxyToken, boxToken := rig.Broker.MintToken(proxy), rig.Broker.MintToken(box)
	personal := testserver.PersonalTokenOwnedBy(t, rig.DispatchStore, apitest.ContractApprover, model.ScopePerson, model.ScopeApprove)
	const machine = "box@machines.example"
	firstBox, first := apitest.ContractBox(machine)
	secondBox, second := apitest.ContractBox(machine)
	thirdBox, third := apitest.ContractBox(machine)
	fourthBox, fourth := apitest.ContractBox(machine)
	expired := apitest.ContractMachineLogin("expired-box", time.Now().Add(-time.Hour))
	machineLogin := apitest.ContractMachineLogin("legacy-box", time.Now().Add(time.Hour))
	signIn := apitest.ContractMachineLogin("legacy-box", time.Now().Add(time.Hour), cipheroauth.ScopePerson)
	rig.Broker.SetSignIns(firstBox, secondBox, thirdBox, fourthBox)
	rig.PutLogins(first, second, third, fourth, expired, machineLogin, signIn)
	broker := ciphercontrol.NewApprover(rig.BrokerURL, func() (string, error) { return apitest.CredentialTestAccountToken, nil }, http.DefaultClient)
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
	assertApproves := func(t *testing.T, box cipherfake.SignInRow, want bool) {
		t.Helper()
		answer, err := broker.SignIns(t.Context(), apitest.ContractApprover)
		if err != nil {
			t.Fatalf("read the sign-ins that the broker holds: %v", err)
		}
		held, err := answer.Read()
		if err != nil {
			t.Fatal(err)
		}
		at := slices.IndexFunc(held.SignIns, func(row cipherwire.PersonSignInResp) bool { return row.SignInID == box.SignInID })
		if at < 0 || held.SignIns[at].Approve != want {
			t.Fatalf("the broker holds the sign-ins %+v, want approve %t for %s", held.SignIns, want, box.SignInID)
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
				got := apitest.DecodeBody[cipherwire.RecordResponse](t, response)
				if response.Code != http.StatusOK || got.Kind != cipherwire.KindPersonSignInApprove || got.RecordID != first.Record.RecordID ||
					got.State != "pending" || got.MachineAccount == nil || *got.MachineAccount != machine ||
					got.Thumbprint == nil || *got.Thumbprint != firstBox.Thumbprint {
					t.Fatalf("box-approve lookup = %d %s, want the pending request, machine account and box key", response.Code, response.Body.String())
				}
			})
		}
		response := browser(t, http.MethodPost, "/api/v1/credential-requests/"+first.Record.RecordID+"/approve",
			map[string]any{"code": first.Code, "scopes": []string{"approve"}})
		if response.Code != http.StatusOK || apitest.DecodeBody[cipherwire.RecordResponse](t, response).State != "approved" {
			t.Fatalf("approve = %d %s, want 200 approved", response.Code, response.Body.String())
		}
		assertApproves(t, firstBox, true)
		assertApproves(t, secondBox, false)
	})
	t.Run("browser on v2 approves with scopes", func(t *testing.T) {
		path := apitest.CredentialRequestStatePath(fourth.Record.RecordID)
		response := browser(t, http.MethodPut, path,
			map[string]any{"state": "approved", "code": fourth.Code, "scopes": []string{"approve"}})
		if response.Code != http.StatusOK || apitest.DecodeBody[cipherwire.RecordResponse](t, response).State != "approved" {
			t.Fatalf("approve = %d %s, want 200 approved after reading the decision", response.Code, response.Body.String())
		}
		assertApproves(t, fourthBox, true)
	})
	t.Run("browser on v2 approves nothing without scopes, and denies", func(t *testing.T) {
		path := apitest.CredentialRequestStatePath(second.Record.RecordID)
		assertRefusal(t, browser(t, http.MethodPut, path, map[string]string{"state": "approved", "code": second.Code}),
			http.StatusBadRequest, apicode.ScopesRequired.Name())
		assertApproves(t, secondBox, false)
		response := browser(t, http.MethodPut, path, map[string]string{"state": "denied", "code": second.Code})
		if response.Code != http.StatusOK || apitest.DecodeBody[cipherwire.RecordResponse](t, response).State != "denied" {
			t.Fatalf("deny = %d %s, want 200 denied after reading the decision", response.Code, response.Body.String())
		}
		assertApproves(t, secondBox, false)
	})
	t.Run("token decisions and lookups", func(t *testing.T) {
		for _, action := range []string{"approve", "deny"} {
			for _, row := range apitest.MachineCredentialRelays(third.Record.RecordID, third.Code, action) {
				t.Run(row.Method+" "+strings.ReplaceAll(row.Path, third.Record.RecordID, "{id}")+", in the "+action+" pass", func(t *testing.T) {
					proxy := caller.Presenting(t, row.Method, row.Path, proxyToken, row.Body)
					person := apitest.BrokerRequest(t, row.Method, row.Path, row.Body, "Bearer "+personal, "")
					for _, r := range []*http.Request{proxy, person} {
						r.Header.Set(cipherwire.HeaderApproverBrowser, "true")
						assertRefusal(t, send(r), http.StatusForbidden, browserRequired)
						assertApproves(t, thirdBox, false)
					}
				})
			}
		}
		path := apitest.CredentialRequestStatePath(third.Record.RecordID)
		assertRefusal(t, send(caller.Presenting(t, http.MethodPut, path, proxyToken, map[string]string{"state": "approved"})),
			http.StatusForbidden, browserRequired)
		assertApproves(t, thirdBox, false)
	})
	t.Run("box token can still dismiss", func(t *testing.T) {
		path := apitest.CredentialRequestStatePath(expired.Record.RecordID)
		response := send(caller.Presenting(t, http.MethodPut, path, boxToken, map[string]string{"state": "dismissed"}))
		if response.Code != http.StatusOK {
			t.Fatalf("box token dismissal = %d %s, want 200", response.Code, response.Body.String())
		}
	})
	for name, login := range map[string]cipherfake.MachineLogin{"machine login": machineLogin, "Dispatch sign-in": signIn} {
		t.Run("approve-only token still decides a "+name, func(t *testing.T) {
			scopes := login.Record.DispatchScopes
			input := map[string]any{"code": login.Code}
			response := send(caller.Presenting(t, http.MethodPost, "/api/v1/credential-requests/machine-lookup", proxyToken, input))
			got := apitest.DecodeBody[cipherwire.RecordResponse](t, response)
			if response.Code != http.StatusOK || got.Kind != "launcher_credential" || got.State != "pending" || (got.DispatchScopes != nil) != (scopes != nil) {
				t.Fatalf("approve-only lookup = %d %s, want the pending %s", response.Code, response.Body.String(), name)
			}
			if scopes != nil {
				input["scopes"] = *scopes
			}
			path := "/api/v1/credential-requests/" + got.RecordID + "/approve"
			response = send(caller.Presenting(t, http.MethodPost, path, proxyToken, input))
			if response.Code != http.StatusOK || apitest.DecodeBody[cipherwire.RecordResponse](t, response).State != "approved" {
				t.Fatalf("approve-only decision = %d %s, want 200 approved", response.Code, response.Body.String())
			}
		})
	}
}
