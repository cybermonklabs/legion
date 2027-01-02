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
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/routedrives"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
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
	{"new_issue", "/api/v2/settings/new-issue"},
	{"text_model", "/api/v2/settings/text-model"},
	{"credential_broker", "/api/v2/settings/credential-broker"},
	{"push", "/api/v2/me/push"},
}

func TestTheSettingsAnswerEachPartAsItsOldRouteDid(t *testing.T) {
	t.Parallel()
	broker := apitest.NewFakeBrokerRig(t)
	broker.BodyByRoute[brokerMetadataGet] = `{"grant_types_supported":["urn:ietf:params:oauth:grant-type:device_code"],"scopes_supported":["dispatch"]}`
	f := routedrives.SightFixtureOn(t, testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{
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
	apitest.RequireTaken(t, "store the new-issue settings", apitest.DispatchRequest(t, f.Rig.Handler, http.MethodPut, "/api/v2/settings/new-issue",
		map[string]any{"label": "intake", "session": apitest.SightHiddenSession}, apitest.SightControl), http.StatusOK)
	t.Run("everything stored", compare)
	f.HiddenNoLonger(t)
	t.Run("every project public", compare)
}

func TestTheSettingsHoldOneSnapshotForTheAccessAndTheRows(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	commits := storetest.NewCommitBetweenReads(access.Marker + "VisibleProjectsSQL")
	reader, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Store: storetest.TracedStore(t, database, commits), NewIssueSession: "ses-turning"})
	writer, _, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Store: database})
	apitest.CreateTestProject(t, writer, "TURNS")
	apitest.SeedExec(t, database, "place the session in it", `insert into session_projects (session_id, project_key) values ('ses-turning', 'TURNS')`)
	apitest.SeedExec(t, database, "mark the session pairs filled", `insert into session_projects_filled default values`)
	newIssue := func(what string) string {
		t.Helper()
		parts, _ := settingsOf(t, what, apitest.DispatchRequest(t, reader, http.MethodGet, settingsPath, nil, "bob"))
		return string(parts["new_issue"])
	}
	if got := newIssue("read while the project is public"); got != `{"label":"","session":"ses-turning"}` {
		t.Fatalf("a person is answered %s while the project is public", got)
	}
	commits.Arm(func() { testserver.MakeProjectPrivate(t, database, deps, "TURNS") })
	got := newIssue("read while the project turns private")
	if !commits.Fired() {
		t.Fatal("nothing was committed between two reads of the request")
	}
	if got != `{"label":"","session":""}` {
		t.Errorf("a person is answered %s after the project turned private", got)
	}
}

func TestTheSettingsHideASessionWhoseProjectTurnsPrivateDuringTheWaitForTheBroker(t *testing.T) {
	t.Parallel()
	for range 5 {
		newIssue, waited := newIssueReadWhileItsProjectTurnsPrivate(t)
		if !waited {
			continue
		}
		if newIssue != `{"label":"","session":""}` {
			t.Errorf("a person is answered %s after the project turned private", newIssue)
		}
		return
	}
	t.Fatal("UNKNOWN: in each of five tries the request stopped waiting for the broker before the project was private")
}

func newIssueReadWhileItsProjectTurnsPrivate(t *testing.T) (newIssue string, waited bool) {
	t.Helper()
	asked, release := make(chan struct{}, 1), make(chan struct{})
	broker := http.NewServeMux()
	broker.HandleFunc(brokerMetadataGet, func(w http.ResponseWriter, _ *http.Request) {
		asked <- struct{}{}
		<-release
		_, _ = w.Write([]byte(`{}`))
	})
	held := httptest.NewServer(broker)
	testcleanup.Add(t, held.Close)
	letGo := sync.OnceFunc(func() { close(release) })
	testcleanup.Add(t, letGo)
	database := storetest.Open(t)
	handler, _, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Store: database, NewIssueSession: "ses-turning", AgentSecretsURL: held.URL})
	apitest.CreateTestProject(t, handler, "TURNS")
	apitest.SeedExec(t, database, "place the session in it", `insert into session_projects (session_id, project_key) values ('ses-turning', 'TURNS')`)
	apitest.SeedExec(t, database, "mark the session pairs filled", `insert into session_projects_filled default values`)
	before := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/settings/new-issue", nil, "bob")
	if !strings.Contains(before.Body.String(), `"session":"ses-turning"`) {
		t.Fatalf("a person is answered %d %s while the project is public", before.Code, before.Body)
	}
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() { answered <- apitest.DispatchRequest(t, handler, http.MethodGet, settingsPath, nil, "bob") }()
	select {
	case <-asked:
	case early := <-answered:
		t.Fatalf("the settings answered %d %s and asked no broker", early.Code, early.Body)
	}
	testserver.MakeProjectPrivate(t, database, deps, "TURNS")
	letGo()
	parts, _ := settingsOf(t, "read while the project turns private", <-answered)
	return string(parts["new_issue"]), string(parts["credential_broker"]) != "null"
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

func settingsChanges() []settingsChange {
	newIssue := func(name string, body map[string]any) settingsChange {
		return settingsChange{name, http.MethodPut, "/api/v2/settings/new-issue", body, map[string]any{"new_issue": body}}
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
	}
}

func storedSettings(t *testing.T, database *store.Store) string {
	t.Helper()
	var stored string
	if err := database.Pool.QueryRow(context.Background(), `
		select coalesce((select (to_jsonb(s) - 'updated_at')::text from new_issue_settings s), 'none')
	`).Scan(&stored); err != nil {
		t.Fatalf("read the stored settings: %v", err)
	}
	return stored
}

func clearSettings(t *testing.T, database *store.Store) {
	t.Helper()
	apitest.SeedExec(t, database, "clear the new-issue settings", `delete from new_issue_settings`)
}

func newSettingsWriteRig(t *testing.T) *routedrives.SightFixture {
	t.Helper()
	return routedrives.SightFixtureOn(t, testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{
		PushPublicKey: settingsPushKey, NewIssueLabel: "environment",
	}), nil)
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
			wantCode, isCode := settingsRefusal(t, was), settingsRefusal(t, is)
			if was.Code == http.StatusBadRequest {
				wantCode = "INVALID_INPUT"
			}
			status := was.Code
			if status == http.StatusNoContent {
				status = http.StatusOK
			}
			if is.Code != status || isCode != wantCode || is.Header().Get("WWW-Authenticate") != was.Header().Get("WWW-Authenticate") {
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
	for _, name := range []string{"new-issue defaults", "new-issue defaults' removal"} {
		if written[name] < 3 {
			t.Errorf("%d callers wrote %s, want a person, another person and a settings token at least", written[name], name)
		}
	}
}

func TestANullInAPatchOfTheSettingsGivesNewIssueItsDefault(t *testing.T) {
	t.Parallel()
	f := newSettingsWriteRig(t)
	for _, step := range []struct {
		name  string
		value any
		want  string
	}{
		{"set new_issue", map[string]any{"label": "intake", "session": ""}, `{"label":"intake","session":""}`},
		{"set new_issue to null", nil, `{"label":"environment","session":""}`},
		{"set new_issue to null again", nil, `{"label":"environment","session":""}`},
	} {
		parts, _ := settingsOf(t, step.name, apitest.DispatchRequest(t, f.Rig.Handler, http.MethodPatch, settingsPath,
			map[string]any{"new_issue": step.value}, apitest.SightControl))
		if got := string(parts["new_issue"]); got != step.want {
			t.Errorf("%s: new_issue is %s, want %s", step.name, got, step.want)
		}
	}
}

// TestAPatchOfTheSettingsChangesNewIssueWhereItsBodyNamesIt sends members that the PATCH does not know, a part that it only
// reads among them. It passes over them, and a body of such members alone names nothing to change.
func TestAPatchOfTheSettingsChangesNewIssueWhereItsBodyNamesIt(t *testing.T) {
	t.Parallel()
	f := newSettingsWriteRig(t)
	newIssue := map[string]any{"label": "intake", "session": ""}
	for _, sent := range []struct {
		name    string
		body    map[string]any
		refused bool
	}{
		{"no part", map[string]any{}, true},
		{"its writer alone", map[string]any{"actor": nil}, true},
		{"new_issue whose label is null", map[string]any{"new_issue": map[string]any{"label": nil, "session": ""}}, true},
		{"new_issue whose members are null", map[string]any{"new_issue": map[string]any{"label": nil, "session": nil}}, true},
		{"parts that it only reads", map[string]any{"text_model": map[string]any{"model_configured": true}, "push": nil}, true},
		{"a part's name in capitals", map[string]any{"NEW_ISSUE": newIssue}, true},
		{"new_issue beside a part that it only reads", map[string]any{"new_issue": newIssue, "push": map[string]any{"public_key": "another"}}, false},
		{"new_issue with its writer", map[string]any{"new_issue": map[string]any{"label": "intake", "session": "", "updated_by": "alice"}}, false},
	} {
		clearSettings(t, f.Rig.Database)
		answer := apitest.DispatchRequest(t, f.Rig.Handler, http.MethodPatch, settingsPath, sent.body, apitest.SightControl)
		stored := storedSettings(t, f.Rig.Database)
		if sent.refused {
			if answer.Code != http.StatusBadRequest || settingsRefusal(t, answer) != "INVALID_INPUT" || stored != "none" {
				t.Errorf("%s: the PATCH answers %d %s and stores %s, want 400 INVALID_INPUT and nothing stored", sent.name, answer.Code, answer.Body, stored)
			}
			continue
		}
		parts, _ := settingsOf(t, sent.name, answer)
		if got := string(parts["new_issue"]); got != `{"label":"intake","session":""}` || stored == "none" {
			t.Errorf("%s: new_issue is %s and the PATCH stored %s", sent.name, got, stored)
		}
		if got := string(parts["push"]); got != `{"public_key":"`+settingsPushKey+`"}` {
			t.Errorf("%s: push is %s, which a PATCH does not change", sent.name, got)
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

// TestARepeatedPatchOfTheSettingsWritesOnceAndAnswersWhatItsCallerReads repeats a person's PATCH with their own token, which
// shares their keys and may read fewer parts.
func TestARepeatedPatchOfTheSettingsWritesOnceAndAnswersWhatItsCallerReads(t *testing.T) {
	t.Parallel()
	f := newSettingsWriteRig(t)
	database := f.Rig.Database
	person := f.Rig.PersonCaller("a person", apitest.SightControl)
	token := f.Rig.PersonalTokenCaller(t, "the person's settings token", apitest.SightControl, model.ScopeSettings)
	for _, change := range []struct {
		name string
		body map[string]any
	}{
		{"a change", map[string]any{"new_issue": map[string]any{"label": "intake", "session": ""}}},
		{"a PATCH that changes nothing", map[string]any{"new_issue": nil}},
	} {
		t.Run(change.name, func(t *testing.T) {
			clearSettings(t, database)
			key := strings.ReplaceAll(change.name, " ", "-")
			first := person.Send(t, http.MethodPatch, settingsPath, change.body, key)
			_, leftOut := settingsOf(t, "the first PATCH", first)
			if len(leftOut) > 0 || first.Header().Get(contracts.IdempotencyReplayedHeader) != "" {
				t.Fatalf("the first PATCH leaves out %q and is marked as a replay by %q", leftOut, first.Header().Get(contracts.IdempotencyReplayedHeader))
			}
			apitest.SeedExec(t, database, "change the settings since", `
				insert into new_issue_settings (singleton, label, session, updated_by) values (true, 'later', '', '{"kind":"user","id":"alice"}')
				on conflict (singleton) do update set label = excluded.label`)
			for _, again := range []struct {
				caller  testserver.AddressCaller
				leftOut []string
			}{{person, []string{}}, {token, []string{"credential_broker", "push"}}} {
				answer := again.caller.Send(t, http.MethodPatch, settingsPath, change.body, key)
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
				for _, part := range again.leftOut {
					if kept, given := parts[part]; given {
						t.Errorf("%s: the repeat holds %s=%s, which its caller may not read", again.caller.Name, part, kept)
					}
				}
			}
			other := person.Send(t, http.MethodPatch, settingsPath, map[string]any{"new_issue": map[string]any{"label": "other", "session": ""}}, key)
			if other.Code < http.StatusBadRequest {
				t.Errorf("another body under the same key is answered %d %s", other.Code, other.Body)
			}
		})
	}
}
