//go:build testhooks

package issuestate_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

func storedVerdict(t *testing.T, database *store.Store, issueKey string) (string, bool) {
	t.Helper()
	var open *bool
	var present bool
	if err := database.Pool.QueryRow(t.Context(), `select open, open_present from design_gate_publications where issue = $1`, issueKey).Scan(&open, &present); err != nil {
		t.Fatalf("read the design-gate publication of %s: %v", issueKey, err)
	}
	return verdictOf(open), present
}

func storedPublisher(t *testing.T, database *store.Store, issueKey string) (string, string) {
	t.Helper()
	var kind, id string
	if err := database.Pool.QueryRow(t.Context(), `select published_by->>'kind', published_by->>'id' from design_gate_publications where issue = $1`, issueKey).Scan(&kind, &id); err != nil {
		t.Fatalf("read who published the design gates of %s: %v", issueKey, err)
	}
	return kind, id
}

func verdictOf(open *bool) string {
	if open == nil {
		return "null"
	}
	return strconv.FormatBool(*open)
}

type gateWrite struct {
	name string
	send func(*testing.T, *testserver.LegionStatusRig, string, string, map[string]any) *httptest.ResponseRecorder
}

var putGates = gateWrite{"PUT /api/v1/issues/{key}/design-gates", func(t *testing.T, rig *testserver.LegionStatusRig, credential, key string, body map[string]any) *httptest.ResponseRecorder {
	return rig.Credential(t, credential).Send(t, http.MethodPut, "/api/v1/issues/"+key+"/design-gates", body)
}}

var patchGates = gateWrite{"PATCH /api/v2/issues/{key}", func(t *testing.T, rig *testserver.LegionStatusRig, credential, key string, body map[string]any) *httptest.ResponseRecorder {
	patch := map[string]any{"design_gates": body["gates"]}
	if open, sent := body["open"]; sent {
		patch["design_gates_open"] = open
	}
	return rig.Credential(t, credential).Send(t, http.MethodPatch, "/api/v2/issues/"+key, patch)
}}

var gateWrites = []gateWrite{putGates, patchGates}

func publishGates(t *testing.T, rig *testserver.LegionStatusRig, write gateWrite, credential string, body map[string]any) string {
	t.Helper()
	key := rig.Issue(t, nil, "", "")
	if response := write.send(t, rig, credential, key, body); response.Code != http.StatusOK {
		t.Fatalf("publish as %s: %d %s", credential, response.Code, response.Body.String())
	}
	return key
}

func TestAPutOfTheDesignGatesAnswersTheStoredVerdict(t *testing.T) {
	t.Parallel()
	rig := testserver.NewLegionStatusRig(t)
	key := rig.Issue(t, nil, "", "")
	response := putGates.send(t, rig, apitest.LegionDaemonToken, key, map[string]any{"gates": []any{}, "open": true})
	var answer struct {
		Open        *bool      `json:"open"`
		PublishedAt *time.Time `json:"published_at"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &answer); err != nil {
		t.Fatal(err)
	}
	if stored, _ := storedVerdict(t, rig.Database, key); verdictOf(answer.Open) != stored || answer.PublishedAt == nil || answer.PublishedAt.IsZero() {
		t.Fatalf("answered %s, want the stored open %s and a published_at", response.Body.String(), stored)
	}
}

func TestDesignGatePublicationStoresOpenOnlyFromTheDaemonsOwnToken(t *testing.T) {
	t.Parallel()
	rig := testserver.NewLegionStatusRig(t)
	daemon := core.LegionDaemonSessionPrefixForTest + apitest.BrokerTestProject
	for _, tc := range []struct {
		credential       string
		open             bool
		wantOpen         string
		wantPresent      bool
		wantKind, wantID string
	}{
		{apitest.LegionDaemonToken, true, "true", true, "session", daemon},
		{apitest.LegionDaemonToken, false, "false", true, "session", daemon},
		{"the shared token naming the daemon's session", true, "null", false, "session", daemon},
		{apitest.LegionSharedToken, true, "null", false, "session", apitest.SessionActor()["id"].(string)},
		{apitest.LegionPersonScopedToken, true, "null", false, "", ""},
		{apitest.LegionBrowserSignIn, true, "null", false, "user", apitest.BrokerTestPerson},
	} {
		for _, write := range gateWrites {
			t.Run(write.name+" "+tc.credential+" "+strconv.FormatBool(tc.open), func(t *testing.T) {
				key := publishGates(t, rig, write, tc.credential, map[string]any{"gates": []any{}, "open": tc.open})
				if open, present := storedVerdict(t, rig.Database, key); open != tc.wantOpen || present != tc.wantPresent {
					t.Fatalf("stored open=%s open_present=%t, want open=%s open_present=%t", open, present, tc.wantOpen, tc.wantPresent)
				}
				if kind, id := storedPublisher(t, rig.Database, key); tc.wantID != "" && (kind != tc.wantKind || id != tc.wantID) {
					t.Fatalf("published_by %s %q, want %s %q", kind, id, tc.wantKind, tc.wantID)
				}
			})
		}
	}
}

func TestDesignGatePublicationStoresNoOpenFromAnotherProjectsDaemon(t *testing.T) {
	t.Parallel()
	rig := testserver.NewLegionStatusRig(t)
	if created := rig.AsPerson(t, http.MethodPost, "/api/v2/projects", map[string]any{"key": apitest.LegionOtherProject, "name": "Other"}); created.Code != http.StatusCreated {
		t.Fatalf("create project %s: status=%d body=%s", apitest.LegionOtherProject, created.Code, created.Body.String())
	}
	created := rig.AsPerson(t, http.MethodPost, "/api/v1/issues", map[string]any{"project": apitest.LegionOtherProject, "title": rig.Title(), "force": true})
	if created.Code != http.StatusCreated {
		t.Fatalf("make an issue of %s: status=%d body=%s", apitest.LegionOtherProject, created.Code, created.Body.String())
	}
	key := apitest.DecodeBody[model.Issue](t, created).Key
	for _, write := range gateWrites {
		for _, open := range []bool{true, false} {
			response := write.send(t, rig, apitest.LegionDaemonToken, key, map[string]any{"gates": []any{}, "open": open})
			if response.Code != http.StatusOK {
				t.Fatalf("%s: another project's daemon publishes the gates of %s: status=%d body=%s", write.name, key, response.Code, response.Body.String())
			}
			if stored, present := storedVerdict(t, rig.Database, key); stored != "null" || present {
				t.Fatalf("%s: another project's daemon publishing open=%t stored open=%s open_present=%t, want no open", write.name, open, stored, present)
			}
		}
	}
	if kind, id := storedPublisher(t, rig.Database, key); kind != "session" || id != core.LegionDaemonSessionPrefixForTest+apitest.BrokerTestProject {
		t.Fatalf("published_by %s %q, want the publishing daemon's session", kind, id)
	}
}

func TestDesignGatePublicationDistinguishesMissingAndNullOpen(t *testing.T) {
	t.Parallel()
	rig := testserver.NewLegionStatusRig(t)
	for _, tc := range []struct {
		name string
		body map[string]any
		want bool
	}{
		{"legacy", map[string]any{"gates": []any{}}, false},
		{"unknown", map[string]any{"gates": []any{}, "open": nil}, true},
	} {
		for _, write := range gateWrites {
			t.Run(write.name+" "+tc.name, func(t *testing.T) {
				key := publishGates(t, rig, write, apitest.LegionDaemonToken, tc.body)
				if _, present := storedVerdict(t, rig.Database, key); present != tc.want {
					t.Fatalf("publication open_present=%t, want %t", present, tc.want)
				}
			})
		}
	}
}

func TestAPatchWithoutTheVerdictKeepsTheOneTheDaemonPublished(t *testing.T) {
	t.Parallel()
	rig := testserver.NewLegionStatusRig(t)
	key := publishGates(t, rig, patchGates, apitest.LegionDaemonToken, map[string]any{"gates": []any{}, "open": true})
	if response := patchGates.send(t, rig, apitest.LegionDaemonToken, key, map[string]any{"gates": []any{}}); response.Code != http.StatusOK {
		t.Fatalf("write the gates alone: %d %s", response.Code, response.Body.String())
	}
	if open, present := storedVerdict(t, rig.Database, key); open != "true" || !present {
		t.Fatalf("after design_gates alone the stored verdict is open=%s open_present=%t, want the published true true", open, present)
	}
}

func TestTheDaemonPublishesTheVerdictOfAClosedIssue(t *testing.T) {
	t.Parallel()
	rig := testserver.NewLegionStatusRig(t)
	for _, write := range gateWrites {
		t.Run(write.name, func(t *testing.T) {
			key := rig.Issue(t, nil, "", "")
			if closed := rig.AsPerson(t, http.MethodPatch, "/api/v2/issues/"+key, map[string]any{"status": "done"}); closed.Code != http.StatusOK {
				t.Fatalf("close %s: %d %s", key, closed.Code, closed.Body.String())
			}
			if response := write.send(t, rig, apitest.LegionDaemonToken, key, map[string]any{"gates": []any{}, "open": true}); response.Code != http.StatusOK {
				t.Fatalf("publish: %d %s", response.Code, response.Body.String())
			}
			if open, present := storedVerdict(t, rig.Database, key); open != "true" || !present {
				t.Fatalf("stored open=%s open_present=%t, want true true", open, present)
			}
		})
	}
}

func TestAPatchRefusesAVerdictItCannotStore(t *testing.T) {
	t.Parallel()
	rig := testserver.NewLegionStatusRig(t)
	for _, tc := range []struct {
		name  string
		patch map[string]any
		code  string
	}{
		{"no design_gates beside it", map[string]any{"design_gates_open": true}, "INVALID_ISSUE"},
		{"null design_gates beside it", map[string]any{"design_gates": nil, "design_gates_open": true}, "INVALID_ISSUE"},
		{"a word", map[string]any{"design_gates": []any{}, "design_gates_open": "yes"}, "INVALID_ISSUE"},
		{"a status change with options", map[string]any{"status": "done", "include_children": true, "design_gates_open": true}, "STATUS_CHANGE_INPUT"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			key := publishGates(t, rig, patchGates, apitest.LegionDaemonToken, map[string]any{"gates": []any{}, "open": false})
			response := rig.Credential(t, apitest.LegionDaemonToken).Send(t, http.MethodPatch, "/api/v2/issues/"+key, tc.patch)
			if code, _ := testserver.RefusalOf(t, response); response.Code != http.StatusBadRequest || code != tc.code {
				t.Fatalf("answered %d %s, want 400 %s", response.Code, response.Body.String(), tc.code)
			}
			if open, present := storedVerdict(t, rig.Database, key); open != "false" || !present {
				t.Fatalf("after the refusal the stored verdict is open=%s open_present=%t, want the published false true", open, present)
			}
		})
	}
}

func TestAPutRefusesAVerdictThatIsNoBooleanBeforeItReadsTheWriter(t *testing.T) {
	t.Parallel()
	rig := testserver.NewLegionStatusRig(t)
	key := publishGates(t, rig, putGates, apitest.LegionDaemonToken, map[string]any{"gates": []any{}, "open": true})
	another := map[string]any{"kind": "session", "id": "another-session"}
	for _, tc := range []struct {
		name   string
		body   map[string]any
		status int
		code   string
	}{
		{"a word from the daemon", map[string]any{"gates": []any{}, "open": "yes"}, http.StatusBadRequest, "INVALID_JSON"},
		{"a verdict in the name of another session", map[string]any{"gates": []any{}, "open": false, "actor": another}, http.StatusForbidden, "ACTOR_SESSION_MISMATCH"},
		{"a word in the name of another session", map[string]any{"gates": []any{}, "open": "yes", "actor": another}, http.StatusBadRequest, "INVALID_JSON"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			apitest.RequireRefused(t, putGates.send(t, rig, apitest.LegionDaemonToken, key, tc.body), tc.status, tc.code)
			if open, present := storedVerdict(t, rig.Database, key); open != "true" || !present {
				t.Errorf("after the refusal the stored verdict is open=%s open_present=%t, want the published true true", open, present)
			}
		})
	}
}

func TestOnlyTheDaemonChangesAStoredGateVerdict(t *testing.T) {
	t.Parallel()
	rig := testserver.NewLegionStatusRig(t)
	daemon := core.LegionDaemonSessionPrefixForTest + apitest.BrokerTestProject
	for _, tc := range []struct {
		name, credential string
		body             map[string]any
	}{
		{"shared token, no open", apitest.LegionSharedToken, map[string]any{"gates": []any{}}},
		{"shared token, open false", apitest.LegionSharedToken, map[string]any{"gates": []any{}, "open": false}},
		{"shared token, open true", apitest.LegionSharedToken, map[string]any{"gates": []any{}, "open": true}},
		{"browser sign-in, no open", apitest.LegionBrowserSignIn, map[string]any{"gates": []any{}}},
		{"browser sign-in, open true", apitest.LegionBrowserSignIn, map[string]any{"gates": []any{}, "open": true}},
	} {
		for _, write := range gateWrites {
			t.Run(write.name+" "+tc.name, func(t *testing.T) {
				key := publishGates(t, rig, write, apitest.LegionDaemonToken, map[string]any{"gates": []any{}, "open": false})
				if response := write.send(t, rig, tc.credential, key, tc.body); response.Code != http.StatusOK {
					t.Fatalf("write: %d %s", response.Code, response.Body.String())
				}
				if open, present := storedVerdict(t, rig.Database, key); open != "false" || !present {
					t.Fatalf("after the write the stored verdict is open=%s open_present=%t, want the daemon's false true", open, present)
				}
				if kind, id := storedPublisher(t, rig.Database, key); kind != "session" || id != daemon {
					t.Fatalf("published_by %s %q, want the daemon's session %q", kind, id, daemon)
				}
			})
		}
	}
}
