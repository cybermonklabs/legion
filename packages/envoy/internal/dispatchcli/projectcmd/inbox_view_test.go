package projectcmd

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/dispatchclient"
	"github.com/sjawhar/envoy/internal/dispatchcli/cmdtest"
)

var readsInboxNow = time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)

const readsCut = "2026-12-31T00:00:00Z"

func readsInboxExec(t *testing.T, requests cmdtest.Reply) *cmdtest.Exec {
	return &cmdtest.Exec{Now: readsInboxNow, Replies: map[string][]cmdtest.Reply{
		"read-identity":           {{Body: readsFixture(t, "me.json")}},
		"list-credential-request": {requests},
		"read-inbox":              {{Body: readsFixture(t, "inbox.json")}},
	}}
}

func TestInboxViewPrintsTheTSTextWithCredentialRequests(t *testing.T) {
	x := readsInboxExec(t, cmdtest.Reply{Body: readsFixture(t, "credential_requests.json")})
	if err := readsRun(t, x, inboxView, "inbox"); err != nil {
		t.Fatal(err)
	}
	readsRequireCalls(t, x, "read-identity", "list-credential-request", "read-inbox")
	if !reflect.DeepEqual(x.Calls[1].In.Query, url.Values{"limit": {"200"}, "offset": {"0"}}) {
		t.Errorf("credential request query = %v, want limit 200 and offset 0", x.Calls[1].In.Query)
	}
	if !reflect.DeepEqual(x.Calls[2].In.Query, url.Values{"state": {"unread"}}) {
		t.Errorf("inbox query = %v, want state unread alone", x.Calls[2].In.Query)
	}
	printed := readsRequireText(t, x, readsTSText(t, "inbox")+"\n")
	if printed.Kind != clikit.Composite {
		t.Errorf("kind = %q, want composite", printed.Kind)
	}
	var body struct {
		Items              []json.RawMessage `json:"items"`
		CredentialRequests []json.RawMessage `json:"credential_requests"`
	}
	if err := json.Unmarshal(printed.Body, &body); err != nil {
		t.Fatal(err)
	}
	if len(body.Items) != 7 || len(body.CredentialRequests) != 4 {
		t.Errorf("body = %s, want the inbox with its 4 credential requests", printed.Body)
	}
	if len(x.Warnings) != 0 {
		t.Errorf("warnings = %q, want none", x.Warnings)
	}
}

func TestInboxViewFeatureOffIsAnEmptyList(t *testing.T) {
	x := readsInboxExec(t, readsRefused(404, "FEATURE_OFF", "credential requests are off"))
	if err := readsRun(t, x, inboxView, "inbox"); err != nil {
		t.Fatal(err)
	}
	readsRequireText(t, x, readsTSText(t, "inbox_feature_off")+"\n")
	if len(x.Warnings) != 0 {
		t.Errorf("warnings = %q, want none", x.Warnings)
	}
}

func TestInboxViewOtherCredentialFailureWarns(t *testing.T) {
	x := readsInboxExec(t, readsRefused(502, "BROKER_DOWN", "the broker is down"))
	if err := readsRun(t, x, inboxView, "inbox"); err != nil {
		t.Fatal(err)
	}
	readsRequireText(t, x, readsTSText(t, "inbox_feature_off")+"\n")
	want := []string{"dispatch: warning: credential requests could not be read: BROKER_DOWN the broker is down"}
	if !reflect.DeepEqual(x.Warnings, want) {
		t.Errorf("warnings = %q, want %q", x.Warnings, want)
	}
}

func TestInboxViewMissingScopeFails(t *testing.T) {
	x := readsInboxExec(t, readsRefused(403, "OAUTH_SCOPE_REQUIRED", "the credential lacks a scope"))
	err := readsRun(t, x, inboxView, "inbox")
	var remote *dispatchclient.Error
	if !errors.As(err, &remote) || remote.Problem.Code != "OAUTH_SCOPE_REQUIRED" || len(x.Printed) != 0 {
		t.Errorf("err = %v, printed %+v; want the OAUTH_SCOPE_REQUIRED refusal and no output", err, x.Printed)
	}
}

func TestInboxViewAtTheCredentialCut(t *testing.T) {
	x := &cmdtest.Exec{Now: readsInboxNow, Replies: map[string][]cmdtest.Reply{
		"read-identity": {{Body: readsFixture(t, "me_cut.json")}},
		"read-inbox":    {{Header: http.Header{"Dispatch-As-Of": {readsCut}}, Body: readsFixture(t, "inbox_cut.json")}},
	}}
	if err := readsRun(t, x, inboxView, "inbox"); err != nil {
		t.Fatal(err)
	}
	readsRequireCalls(t, x, "read-identity", "read-inbox")
	if !reflect.DeepEqual(x.Calls[1].In.Query, url.Values{"state": {"unread"}, "as_of": {readsCut}}) {
		t.Errorf("inbox query = %v, want state unread and the cut", x.Calls[1].In.Query)
	}
	want := strings.Join([]string{
		"Left out at " + readsCut + ": unread threads, credential requests, snoozes",
		"Needs you 3",
		"- INFRA-1 · P2 · question · Should we ship the Go dispatch now? · dispatch://INFRA-1/ask/a1",
		"- DSP-4 · P- · question · Later one · dispatch://DSP-4/ask/a3",
		"- a4 · P- · question · left out at " + readsCut + " · a4",
		"",
		"Waiting on agents 1",
		"- go-plan · P1 (from INFRA-7) · approval · Approve the rollout plan for every region, including the ones with the older bro… · dispatch://INFRA/artifact/go-plan/ask/a2",
		"",
		"Later left out at " + readsCut,
	}, "\n") + "\n"
	readsRequireText(t, x, want)
}

func TestInboxViewAsOfFlagWithJSONWarnsTheLeftOutLine(t *testing.T) {
	x := &cmdtest.Exec{Now: readsInboxNow, Replies: map[string][]cmdtest.Reply{
		"read-identity": {{Body: readsFixture(t, "me.json")}},
		"read-inbox":    {{Header: http.Header{"Dispatch-As-Of": {readsCut}}, Body: readsFixture(t, "inbox_cut.json")}},
	}}
	if err := readsRun(t, x, inboxView, "inbox", "--as-of", readsCut, "--json"); err != nil {
		t.Fatal(err)
	}
	readsRequireCalls(t, x, "read-identity", "read-inbox")
	if got := x.Calls[1].In.Query.Get("as_of"); got != readsCut {
		t.Errorf("as_of = %q, want %q", got, readsCut)
	}
	want := []string{"Left out at " + readsCut + ": unread threads, credential requests, snoozes"}
	if !reflect.DeepEqual(x.Warnings, want) {
		t.Errorf("warnings = %q, want %q", x.Warnings, want)
	}
	printed := readsOnlyPrint(t, x)
	if strings.HasPrefix(printed.Text, "Left out") {
		t.Errorf("text = %q, want no left-out line above it with --json", printed.Text)
	}
}

func TestInboxViewCutAnswerWithoutAsOfHeaderFails(t *testing.T) {
	x := &cmdtest.Exec{Now: readsInboxNow, Replies: map[string][]cmdtest.Reply{
		"read-identity": {{Body: readsFixture(t, "me_cut.json")}},
		"read-inbox":    {{Body: readsFixture(t, "inbox_cut.json")}},
	}}
	failure := readsRequireExit(t, x, readsRun(t, x, inboxView, "inbox"), clikit.Failed, "")
	if !strings.Contains(failure.Problem.Detail, "Dispatch-As-Of") {
		t.Errorf("detail = %q, want it to name the missing Dispatch-As-Of header", failure.Problem.Detail)
	}
}

func TestInboxViewDryRunSendsNothing(t *testing.T) {
	x := &cmdtest.Exec{Dry: true}
	if err := readsRun(t, x, inboxView, "inbox", "--as-of", readsCut); err != nil {
		t.Fatal(err)
	}
	readsRequireCalls(t, x)
	readsRequireText(t, x, "{\n  \"as_of\": \""+readsCut+"\"\n}\n")
}

func TestInboxViewLeftOutNamesTheAbsentFields(t *testing.T) {
	x := &cmdtest.Exec{Now: readsInboxNow, Replies: map[string][]cmdtest.Reply{
		"read-identity": {{Body: readsFixture(t, "me_cut.json")}},
		"read-inbox":    {{Header: http.Header{"Dispatch-As-Of": {readsCut}, "Dispatch-As-Of-Absent": {"/items/0/ask/snoozed_until, /items/2/thread,/total, /counts/needs_you , /items/1/ask/priority_rank, /unknown/7/pointer, /items/0/ask/snoozed_until, /items/3/ask/options/2/id"}}, Body: readsFixture(t, "inbox_cut.json")}},
	}}
	if err := readsRun(t, x, inboxView, "inbox", "--json"); err != nil {
		t.Fatal(err)
	}
	want := []string{readsTSText(t, "inbox_cut_left_out")}
	if !reflect.DeepEqual(x.Warnings, want) {
		t.Errorf("warnings = %q, want %q", x.Warnings, want)
	}
}
