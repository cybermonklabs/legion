//go:build testhooks

package issuestate_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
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

func publishGates(t *testing.T, rig *testserver.LegionStatusRig, credential string, body map[string]any) string {
	t.Helper()
	key := rig.Issue(t, nil, "", "")
	response := rig.Credential(t, credential).Send(t, http.MethodPut, "/api/v1/issues/"+key+"/design-gates", body)
	if response.Code != http.StatusOK {
		t.Fatalf("publish as %s: %d %s", credential, response.Code, response.Body.String())
	}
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
	return key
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
		t.Run(tc.credential+" "+strconv.FormatBool(tc.open), func(t *testing.T) {
			key := publishGates(t, rig, tc.credential, map[string]any{"gates": []any{}, "open": tc.open})
			if open, present := storedVerdict(t, rig.Database, key); open != tc.wantOpen || present != tc.wantPresent {
				t.Fatalf("stored open=%s open_present=%t, want open=%s open_present=%t", open, present, tc.wantOpen, tc.wantPresent)
			}
			if kind, id := storedPublisher(t, rig.Database, key); tc.wantID != "" && (kind != tc.wantKind || id != tc.wantID) {
				t.Fatalf("published_by %s %q, want %s %q", kind, id, tc.wantKind, tc.wantID)
			}
		})
	}
}

func TestDesignGatePublicationStoresNoOpenFromAnotherProjectsDaemon(t *testing.T) {
	t.Parallel()
	rig := testserver.NewLegionStatusRig(t)
	if created := rig.AsPerson(t, http.MethodPost, "/api/v1/projects", map[string]any{"key": apitest.LegionOtherProject, "name": "Other"}); created.Code != http.StatusCreated {
		t.Fatalf("create project %s: status=%d body=%s", apitest.LegionOtherProject, created.Code, created.Body.String())
	}
	created := rig.AsPerson(t, http.MethodPost, "/api/v1/issues", map[string]any{"project": apitest.LegionOtherProject, "title": rig.Title(), "force": true})
	if created.Code != http.StatusCreated {
		t.Fatalf("make an issue of %s: status=%d body=%s", apitest.LegionOtherProject, created.Code, created.Body.String())
	}
	key := apitest.DecodeBody[model.Issue](t, created).Key
	for _, open := range []bool{true, false} {
		response := rig.Credential(t, apitest.LegionDaemonToken).Send(t, http.MethodPut, "/api/v1/issues/"+key+"/design-gates", map[string]any{"gates": []any{}, "open": open})
		if response.Code != http.StatusOK {
			t.Fatalf("another project's daemon publishes the gates of %s: status=%d body=%s", key, response.Code, response.Body.String())
		}
		if stored, present := storedVerdict(t, rig.Database, key); stored != "null" || present {
			t.Fatalf("another project's daemon publishing open=%t stored open=%s open_present=%t, want no open", open, stored, present)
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
		t.Run(tc.name, func(t *testing.T) {
			key := publishGates(t, rig, apitest.LegionDaemonToken, tc.body)
			if _, present := storedVerdict(t, rig.Database, key); present != tc.want {
				t.Fatalf("publication open_present=%t, want %t", present, tc.want)
			}
		})
	}
}

func TestOnlyTheDaemonChangesAStoredGateVerdict(t *testing.T) {
	t.Parallel()
	rig := testserver.NewLegionStatusRig(t)
	daemon := core.LegionDaemonSessionPrefixForTest + apitest.BrokerTestProject
	put := func(credential string, body map[string]any) func(*testing.T, string) *httptest.ResponseRecorder {
		return func(t *testing.T, key string) *httptest.ResponseRecorder {
			return rig.Credential(t, credential).Send(t, http.MethodPut, "/api/v1/issues/"+key+"/design-gates", body)
		}
	}
	for _, tc := range []struct {
		name  string
		write func(*testing.T, string) *httptest.ResponseRecorder
	}{
		{"shared token, no open", put(apitest.LegionSharedToken, map[string]any{"gates": []any{}})},
		{"shared token, open false", put(apitest.LegionSharedToken, map[string]any{"gates": []any{}, "open": false})},
		{"shared token, open true", put(apitest.LegionSharedToken, map[string]any{"gates": []any{}, "open": true})},
		{"browser sign-in", put(apitest.LegionBrowserSignIn, map[string]any{"gates": []any{}})},
		{"browser sign-in, v2 patch", func(t *testing.T, key string) *httptest.ResponseRecorder {
			return rig.Credential(t, apitest.LegionBrowserSignIn).Send(t, http.MethodPatch, "/api/v2/issues/"+key, map[string]any{"design_gates": []any{}})
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			key := publishGates(t, rig, apitest.LegionDaemonToken, map[string]any{"gates": []any{}, "open": false})
			if response := tc.write(t, key); response.Code != http.StatusOK {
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
