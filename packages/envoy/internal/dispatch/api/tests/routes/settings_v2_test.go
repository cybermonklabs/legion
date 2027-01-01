//go:build testhooks

package routes_test

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testport"
)

const (
	settingsPath      = "/api/v2/settings"
	settingsPushKey   = "a-public-key"
	brokerMetadataGet = "GET /.well-known/oauth-authorization-server"
)

func settingsBody(caller testserver.AddressCaller, fields map[string]any) map[string]any {
	sent := maps.Clone(fields)
	if caller.Bearer {
		sent["actor"] = settingsActor()
	}
	return sent
}

func settingsCallers(t *testing.T, rig *testserver.BrokerTokenRig) []testserver.AddressCaller {
	t.Helper()
	return append(rig.AddressCallers(t, apitest.SightControl, apitest.SightRestricted, apitest.SightSeen),
		rig.PersonCaller("a person off the private project", apitest.SightOutsider))
}

func seedDeliverySettings(t *testing.T, database *store.Store) {
	t.Helper()
	if _, err := delivery.PutSettings(t.Context(), database.Pool, delivery.DeliverySettings{
		DeployRepo: "legion/arch", DeployWorkflowPath: ".github/workflows/deploy.yaml", ProductionJobNames: []string{"deploy"},
		PRChecksWorkflowPath: ".github/workflows/ci.yaml", PopulationAuthors: []string{"octocat"},
	}, model.Actor{Kind: "system", ID: "test"}); err != nil {
		t.Fatalf("store the delivery settings: %v", err)
	}
	apitest.SeedExec(t, database, "record a reconcile's error", `update delivery_settings set last_event_at = now(), last_error = 'HIDDEN-1 failed' where singleton`)
}

func settingsRefusal(t *testing.T, response *httptest.ResponseRecorder) string {
	t.Helper()
	if response.Code < http.StatusBadRequest {
		return ""
	}
	return apitest.DecodeBody[struct {
		Code string `json:"code"`
	}](t, response).Code
}

func settingsOf(t *testing.T, what string, response *httptest.ResponseRecorder) (map[string]json.RawMessage, []string) {
	t.Helper()
	apitest.RequireTaken(t, what, response, http.StatusOK)
	parts := apitest.DecodeBody[map[string]json.RawMessage](t, response)
	var leftOut []string
	if err := json.Unmarshal(parts["left_out"], &leftOut); err != nil || leftOut == nil {
		t.Fatalf("%s: left_out is %s, want a list: %v", what, parts["left_out"], err)
	}
	delete(parts, "left_out")
	return parts, leftOut
}

type oldSettingsRead struct{ part, path string }

var oldSettingsReads = []oldSettingsRead{
	{"delivery", "/api/v2/settings/delivery"},
	{"new_issue", "/api/v2/settings/new-issue"},
	{"text_model", "/api/v2/settings/text-model"},
	{"credential_broker", "/api/v2/settings/credential-broker"},
	{"push", "/api/v2/me/push"},
}

func TestTheSettingsAnswerEachPartAsItsOldRouteDid(t *testing.T) {
	t.Parallel()
	broker := apitest.NewFakeBrokerRig(t)
	broker.BodyByRoute[brokerMetadataGet] = `{"grant_types_supported":["urn:ietf:params:oauth:grant-type:device_code"],"scopes_supported":["dispatch"]}`
	f := testserver.SightFixtureOn(t, testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{
		AgentSecretsURL: broker.Server.URL, PushPublicKey: settingsPushKey,
		NewIssueLabel: "environment", NewIssueSession: apitest.SightHiddenSession,
	}), nil)
	callers := settingsCallers(t, f.Rig)
	compare := func(t *testing.T) {
		t.Helper()
		answered := map[string]int{}
		for _, caller := range callers {
			answer := caller.Send(t, http.MethodGet, settingsPath, nil, "")
			refused := 0
			for _, old := range oldSettingsReads {
				if was := caller.Send(t, http.MethodGet, old.path, nil, ""); was.Code == answer.Code && settingsRefusal(t, was) != "" &&
					settingsRefusal(t, was) == settingsRefusal(t, answer) {
					refused++
				}
			}
			if refused == len(oldSettingsReads) {
				continue
			}
			parts, leftOut := settingsOf(t, caller.Name+" reads the settings", answer)
			for _, old := range oldSettingsReads {
				was := caller.Send(t, http.MethodGet, old.path, nil, "")
				part, given := parts[old.part]
				delete(parts, old.part)
				switch {
				case was.Code == http.StatusForbidden && !given && slices.Contains(leftOut, old.part):
				case was.Code == http.StatusOK && given && !slices.Contains(leftOut, old.part) && string(part) == strings.TrimSpace(was.Body.String()):
					answered[old.part]++
				default:
					t.Errorf("%s: %s answers %d %s, and the settings hold %s=%s with left_out %q", caller.Name, old.path,
						was.Code, was.Body.String(), old.part, part, leftOut)
				}
			}
			if len(parts) > 0 || slices.ContainsFunc(leftOut, func(part string) bool {
				return !slices.ContainsFunc(oldSettingsReads, func(old oldSettingsRead) bool { return old.part == part })
			}) {
				t.Errorf("%s: the settings hold or leave out parts that no old route answers: %v, %q", caller.Name, parts, leftOut)
			}
		}
		for _, old := range oldSettingsReads {
			if answered[old.part] == 0 {
				t.Errorf("no caller reads %s, so nothing was compared", old.part)
			}
		}
	}
	t.Run("nothing stored", compare)
	seedDeliverySettings(t, f.Rig.Database)
	apitest.RequireTaken(t, "store the new-issue settings", apitest.DispatchRequest(t, f.Rig.Handler, http.MethodPut, "/api/v2/settings/new-issue",
		map[string]any{"label": "intake", "session": apitest.SightHiddenSession}, apitest.SightControl), http.StatusOK)
	t.Run("everything stored", compare)
	f.HiddenNoLonger(t)
	t.Run("every project public", compare)
}

func TestTheSettingsGiveNullForABrokerThatDoesNotAnswer(t *testing.T) {
	t.Parallel()
	brokerPart := func(t *testing.T, handler http.Handler) string {
		t.Helper()
		parts, leftOut := settingsOf(t, "read the settings", apitest.DispatchRequest(t, handler, http.MethodGet, settingsPath, nil, "alice"))
		if len(leftOut) > 0 {
			t.Errorf("left_out is %q, want none", leftOut)
		}
		return string(parts["credential_broker"])
	}
	t.Run("no broker", func(t *testing.T) {
		if got := brokerPart(t, testserver.NewCredentialTestHandler(t, "")); got != `{"machine_code_page":false,"dispatch_sign_in":false}` {
			t.Errorf("credential_broker = %s, want neither: this Dispatch has no broker", got)
		}
	})
	t.Run("a broker that refuses connections", func(t *testing.T) {
		if got := brokerPart(t, testserver.NewCredentialTestHandler(t, "http://"+testport.Refused(t))); got != "null" {
			t.Errorf("credential_broker = %s, want null", got)
		}
	})
	t.Run("a broker that hangs", func(t *testing.T) {
		release := make(chan struct{})
		hanging := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { <-release }))
		testcleanup.Add(t, hanging.Close)
		testcleanup.Add(t, func() { close(release) })
		handler := testserver.NewCredentialTestHandler(t, hanging.URL)
		began := time.Now()
		if got := brokerPart(t, handler); got != "null" {
			t.Errorf("credential_broker = %s, want null", got)
		}
		if took := time.Since(began); took > 4*time.Second {
			t.Errorf("the settings waited %s for a broker that hangs", took)
		}
	})
}

type settingsChange struct {
	name, method, path string
	old, patch         map[string]any
}

func deliveryBody(changes map[string]any) map[string]any {
	body := map[string]any{
		"deploy_repo": "legion/arch", "deploy_workflow_path": ".github/workflows/deploy.yaml",
		"production_job_names": []string{" deploy "}, "pr_checks_workflow_path": ".github/workflows/ci.yaml",
		"population_authors": []string{"octocat"}, "staging_e2e_job_name": " e2e ",
	}
	for name, value := range changes {
		if value == nil {
			delete(body, name)
			continue
		}
		body[name] = value
	}
	return body
}

func settingsChanges() []settingsChange {
	newIssue := func(name string, body map[string]any) settingsChange {
		return settingsChange{name, http.MethodPut, "/api/v2/settings/new-issue", body, map[string]any{"new_issue": body}}
	}
	ofDelivery := func(name string, changes map[string]any) settingsChange {
		body := deliveryBody(changes)
		return settingsChange{name, http.MethodPut, "/api/v2/settings/delivery", body, map[string]any{"delivery": body}}
	}
	return []settingsChange{
		newIssue("new-issue defaults", map[string]any{"label": " intake ", "session": "planner"}),
		newIssue("new-issue defaults with no label", map[string]any{"session": "planner"}),
		newIssue("new-issue defaults with no session", map[string]any{"label": "intake"}),
		newIssue("new-issue defaults with a null label", map[string]any{"label": nil, "session": ""}),
		newIssue("new-issue defaults with a name in capitals", map[string]any{"LABEL": "intake", "session": ""}),
		newIssue("new-issue defaults with a long label", map[string]any{"label": strings.Repeat("x", contracts.IssueLabelMax+1), "session": ""}),
		newIssue("new-issue defaults with a session that is none", map[string]any{"label": "", "session": "no session"}),
		newIssue("new-issue defaults with a number for a label", map[string]any{"label": 1, "session": ""}),
		{"new-issue defaults' removal", http.MethodDelete, "/api/v2/settings/new-issue", map[string]any{}, map[string]any{"new_issue": nil}},
		ofDelivery("delivery", nil),
		ofDelivery("delivery with no authors", map[string]any{"population_authors": []string{}}),
		ofDelivery("delivery with no authors' member", map[string]any{"population_authors": nil}),
		ofDelivery("delivery with no jobs", map[string]any{"production_job_names": []string{}}),
		ofDelivery("delivery with a job named twice", map[string]any{"production_job_names": []string{"deploy", " deploy"}}),
		ofDelivery("delivery with a blank workflow", map[string]any{"deploy_workflow_path": " "}),
		ofDelivery("delivery with no repository", map[string]any{"deploy_repo": "arch"}),
		ofDelivery("delivery with a repository that Dispatch cannot read", map[string]any{"deploy_repo": "legion/unknown"}),
		ofDelivery("delivery with a workflow that does not exist", map[string]any{"pr_checks_workflow_path": "missing.yaml"}),
		ofDelivery("delivery with text for its jobs", map[string]any{"production_job_names": "deploy"}),
	}
}

func storedSettings(t *testing.T, database *store.Store) string {
	t.Helper()
	var stored string
	if err := database.Pool.QueryRow(context.Background(), `
		select coalesce((select (to_jsonb(s) - 'updated_at')::text from new_issue_settings s), 'none') || ' ' ||
			coalesce((select (to_jsonb(s) - 'updated_at')::text from delivery_settings s), 'none')
	`).Scan(&stored); err != nil {
		t.Fatalf("read the stored settings: %v", err)
	}
	return stored
}

func clearSettings(t *testing.T, database *store.Store) {
	t.Helper()
	apitest.SeedExec(t, database, "clear the new-issue settings", `delete from new_issue_settings`)
	apitest.SeedExec(t, database, "clear the delivery settings", `delete from delivery_settings`)
}

func newSettingsWriteRig(t *testing.T) *testserver.SightFixture {
	t.Helper()
	fake := apitest.TwoSourceFake()
	fake.Workflows = map[string]string{
		".github/workflows/deploy.yaml": ".github/workflows/deploy.yaml",
		".github/workflows/ci.yaml":     ".github/workflows/ci.yaml",
	}
	options := testserver.ArchitectureAppOptions(t, fake)
	options.PushPublicKey, options.NewIssueLabel = settingsPushKey, "environment"
	return testserver.SightFixtureOn(t, testserver.NewBrokerTokenRigOn(t, options), nil)
}

func TestAPatchOfTheSettingsWritesAndRefusesAsTheOldWritesDid(t *testing.T) {
	t.Parallel()
	f := newSettingsWriteRig(t)
	database := f.Rig.Database
	written := map[string]int{}
	for _, caller := range settingsCallers(t, f.Rig) {
		for _, change := range settingsChanges() {
			clearSettings(t, database)
			was := caller.Send(t, change.method, change.path, settingsBody(caller, change.old), "")
			wasStored := storedSettings(t, database)
			clearSettings(t, database)
			is := caller.Send(t, http.MethodPatch, settingsPath, settingsBody(caller, change.patch), "")
			isStored := storedSettings(t, database)
			wasCode, isCode := settingsRefusal(t, was), settingsRefusal(t, is)
			status := was.Code
			if status == http.StatusNoContent {
				status = http.StatusOK
			}
			if is.Code != status || isCode != wasCode || is.Header().Get("WWW-Authenticate") != was.Header().Get("WWW-Authenticate") {
				t.Errorf("%s, %s: the old route answers %d %s and the PATCH %d %s", caller.Name, change.name, was.Code, was.Body, is.Code, is.Body)
			}
			if isStored != wasStored {
				t.Errorf("%s, %s: the old route stores %s and the PATCH %s", caller.Name, change.name, wasStored, isStored)
			}
			if is.Code != http.StatusOK {
				continue
			}
			written[change.name]++
			read := caller.Send(t, http.MethodGet, settingsPath, nil, "")
			answer := apitest.DecodeBody[map[string]any](t, is)
			delete(answer, "write_recipients")
			if !reflect.DeepEqual(answer, apitest.DecodeBody[map[string]any](t, read)) {
				t.Errorf("%s, %s: the PATCH answers %s and the read after it %s", caller.Name, change.name, is.Body, read.Body)
			}
		}
	}
	for _, name := range []string{"new-issue defaults", "new-issue defaults' removal", "delivery"} {
		if written[name] < 3 {
			t.Errorf("%d callers wrote %s, want a person, another person and a settings token at least", written[name], name)
		}
	}
}

func TestANullInAPatchOfTheSettingsGivesThePartItsDefault(t *testing.T) {
	t.Parallel()
	f := newSettingsWriteRig(t)
	database := f.Rig.Database
	patch := func(body map[string]any) *httptest.ResponseRecorder {
		return apitest.DispatchRequest(t, f.Rig.Handler, http.MethodPatch, settingsPath, body, apitest.SightControl)
	}
	both := map[string]any{"new_issue": map[string]any{"label": "intake", "session": ""}, "delivery": deliveryBody(nil)}
	parts, _ := settingsOf(t, "set both parts", patch(both))
	if string(parts["new_issue"]) != `{"label":"intake","session":""}` || string(parts["delivery"]) == "null" {
		t.Fatalf("after a write of both parts the settings are %s", parts)
	}
	apitest.SeedExec(t, database, "record the reconcile's progress", `insert into delivery_reconcile_progress (step, scope, through) values ('runs', 'legion/arch', now())`)
	parts, _ = settingsOf(t, "set new_issue to null", patch(map[string]any{"new_issue": nil}))
	if string(parts["new_issue"]) != `{"label":"environment","session":""}` || string(parts["delivery"]) == "null" {
		t.Errorf("after new_issue null the settings are %s, want the environment's label beside the stored delivery", parts)
	}
	parts, _ = settingsOf(t, "set delivery to null", patch(map[string]any{"delivery": nil}))
	if string(parts["delivery"]) != "null" {
		t.Errorf("after delivery null the settings hold %s", parts["delivery"])
	}
	if left := apitest.CountRows(t, database, `select count(*) from delivery_reconcile_progress`); left != 0 {
		t.Errorf("%d rows of the reconcile's progress are left of settings that are gone", left)
	}
	settingsOf(t, "set delivery to null again", patch(map[string]any{"delivery": nil}))
}

func TestAPatchOfTheSettingsWritesEveryPartOrNone(t *testing.T) {
	t.Parallel()
	f := newSettingsWriteRig(t)
	good := map[string]any{"new_issue": map[string]any{"label": "intake", "session": ""}, "delivery": deliveryBody(nil)}
	with := func(name string, value any) map[string]any {
		body := maps.Clone(good)
		body[name] = value
		return body
	}
	for _, refused := range []struct {
		name string
		body map[string]any
		code string
	}{
		{"a label that no issue carries", map[string]any{"new_issue": map[string]any{"label": strings.Repeat("x", contracts.IssueLabelMax+1), "session": ""}, "delivery": good["delivery"]}, "INVALID_BODY"},
		{"a workflow that does not exist", map[string]any{"new_issue": good["new_issue"], "delivery": deliveryBody(map[string]any{"deploy_workflow_path": "missing.yaml"})}, "DELIVERY_SETTINGS_INPUT"},
		{"no part", map[string]any{}, "INVALID_BODY"},
		{"both parts beside text_model", with("text_model", map[string]any{"model_configured": true}), "INVALID_BODY"},
		{"both parts beside credential_broker", with("credential_broker", nil), "INVALID_BODY"},
		{"both parts beside push", with("push", map[string]any{"public_key": "another"}), "INVALID_BODY"},
		{"both parts beside left_out", with("left_out", []string{}), "INVALID_BODY"},
		{"both parts beside new_issue in capitals", with("NEW_ISSUE", nil), "INVALID_BODY"},
		{"new_issue beside delivery with its last error", with("delivery", deliveryBody(map[string]any{"last_error": "none"})), "INVALID_BODY"},
		{"delivery beside new_issue with its writer", with("new_issue", map[string]any{"label": "intake", "session": "", "updated_by": "alice"}), "INVALID_BODY"},
		{"a name that is no part", map[string]any{"text_model": map[string]any{"model_configured": true}}, "INVALID_BODY"},
		{"a part's name in capitals", map[string]any{"NEW_ISSUE": nil}, "INVALID_BODY"},
	} {
		answer := apitest.DispatchRequest(t, f.Rig.Handler, http.MethodPatch, settingsPath, refused.body, apitest.SightControl)
		if answer.Code != http.StatusBadRequest || settingsRefusal(t, answer) != refused.code {
			t.Errorf("%s: %d %s, want 400 %s", refused.name, answer.Code, answer.Body, refused.code)
		}
		if stored := storedSettings(t, f.Rig.Database); stored != "none none" {
			t.Errorf("%s: a refused PATCH stored %s", refused.name, stored)
		}
	}
}

func TestAPatchOfTheSettingsKeepsASessionItsWriterCannotSee(t *testing.T) {
	t.Parallel()
	f := newSettingsWriteRig(t)
	save := func(login, label, session string) string {
		t.Helper()
		parts, _ := settingsOf(t, login+" saves "+label, apitest.DispatchRequest(t, f.Rig.Handler, http.MethodPatch, settingsPath,
			map[string]any{"new_issue": map[string]any{"label": label, "session": session}}, login))
		return string(parts["new_issue"])
	}
	save(apitest.SightControl, "first", apitest.SightHiddenSession)
	if got := save(apitest.SightOutsider, "second", ""); got != `{"label":"second","session":""}` {
		t.Errorf("a person who doesn't see the session is answered %s", got)
	}
	parts, _ := settingsOf(t, "read the settings", apitest.DispatchRequest(t, f.Rig.Handler, http.MethodGet, settingsPath, nil, apitest.SightControl))
	if got := string(parts["new_issue"]); got != `{"label":"second","session":"`+apitest.SightHiddenSession+`"}` {
		t.Errorf("the settings hold %s, want the session that the last writer could not see", got)
	}
}

func TestARepeatedPatchOfTheSettingsWritesOnceAndAnswersWhatItsCallerReads(t *testing.T) {
	t.Parallel()
	f := newSettingsWriteRig(t)
	database := f.Rig.Database
	person := f.Rig.PersonCaller("a person", apitest.SightControl)
	token := f.Rig.PersonalTokenCaller(t, "the person's settings token", apitest.SightControl, model.ScopeSettings)
	body := map[string]any{"new_issue": map[string]any{"label": "intake", "session": ""}}
	const key = "one-change-of-the-settings"
	first := person.Send(t, http.MethodPatch, settingsPath, body, key)
	_, leftOut := settingsOf(t, "the first PATCH", first)
	if len(leftOut) > 0 || first.Header().Get(contracts.IdempotencyReplayedHeader) != "" {
		t.Fatalf("the first PATCH leaves out %q and is marked as a replay by %q", leftOut, first.Header().Get(contracts.IdempotencyReplayedHeader))
	}
	apitest.SeedExec(t, database, "change the settings since", `update new_issue_settings set label = 'later'`)
	for _, again := range []struct {
		caller  testserver.AddressCaller
		leftOut []string
	}{{person, []string{}}, {token, []string{"credential_broker", "push"}}} {
		answer := again.caller.Send(t, http.MethodPatch, settingsPath, body, key)
		parts, leftOut := settingsOf(t, again.caller.Name+" repeats the PATCH", answer)
		if answer.Header().Get(contracts.IdempotencyReplayedHeader) != "?1" {
			t.Errorf("%s: the repeat is not marked as a replay", again.caller.Name)
		}
		if got := string(parts["new_issue"]); got != `{"label":"later","session":""}` {
			t.Errorf("%s: the repeat answers %s, want the settings as they are, written once", again.caller.Name, got)
		}
		if len(parts["write_recipients"]) == 0 {
			t.Errorf("%s: the repeat names no write_recipients: %s", again.caller.Name, answer.Body)
		}
		if !slices.Equal(leftOut, again.leftOut) {
			t.Errorf("%s: the repeat leaves out %q, want %q", again.caller.Name, leftOut, again.leftOut)
		}
	}
	other := person.Send(t, http.MethodPatch, settingsPath, map[string]any{"new_issue": nil}, key)
	if other.Code < http.StatusBadRequest {
		t.Errorf("another body under the same key is answered %d %s", other.Code, other.Body)
	}
}
