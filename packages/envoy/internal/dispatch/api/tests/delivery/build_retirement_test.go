//go:build testhooks

package delivery_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestOnlyAnIssueComposerWriteCanPassFromARetiredPage(t *testing.T) {
	t.Parallel()
	const session = "s-intake-retirement"
	const oldEntry, liveEntry = "/assets/index-old.js", "/assets/index-new.js"
	listener := apitest.NewReadAsBeforeListener(t, map[string]apitest.ReadAsBeforeSession{
		session: {Capabilities: []string{"aside"}},
	}, nil)
	rig := testserver.NewIntentRig(t, "TEST", listener, nil, testserver.TestServerOptions{
		DashboardEntry: liveEntry,
		IssuesTestOptions: apitest.IssuesTestOptions{
			NewIssueSession:   session,
			ControllerHolders: func(context.Context) (map[string]struct{}, error) { return nil, nil },
		},
	})
	testserver.RunRelayBeside(t, rig.Served)
	awaitSearchIntakeReader(t, rig)
	apitest.OneSettledBuild(t, rig.Database)
	const key = "retired-page-message"
	write := func(build, path, key string, input any, source ...string) *httptest.ResponseRecorder {
		request := apitest.NewDispatchRequest(t, http.MethodPost, path, input, "alice")
		request.Header.Set(contracts.DispatchWebBuildHeader, build)
		request.Header.Set("Origin", "https://example.com")
		request.Header.Set(contracts.IdempotencyKeyHeader, `"`+key+`"`)
		for _, value := range source {
			request.Header.Add(contracts.DispatchMessageSourceHeader, value)
		}
		response := httptest.NewRecorder()
		rig.Handler.ServeHTTP(response, request)
		return response
	}
	message := "/api/v1/issues/" + rig.Issue + "/messages"
	intake := "/api/v2/issues/" + rig.Issue + "/search-intake"
	messageBody := map[string]string{"body": "Please review the result."}
	intakeBody := map[string]string{"body": "Please review the result.", "session": session}
	const composer = contracts.DispatchIssueComposerMessageSource
	if response := write("", intake, "untagged-search-intake", intakeBody); response.Code != http.StatusCreated {
		t.Fatalf("untagged request on the separate Search intake route: got %d %s, want 201", response.Code, response.Body.String())
	}
	if response := write(liveEntry, intake, "live-search-intake", intakeBody, composer); response.Code != http.StatusCreated {
		t.Fatalf("the same Search intake from the live build: got %d %s, want 201", response.Code, response.Body.String())
	}
	if response := write("", message, "untagged-repeated-source", messageBody, composer, composer); response.Code != http.StatusCreated {
		t.Fatalf("untagged message with repeated sources: got %d %s, want 201", response.Code, response.Body.String())
	}
	if response := write("", message, "untagged-addressed", map[string]string{
		"body": "Please review the result.", "delivery": "aside", "target": "session:" + session,
	}); response.Code != http.StatusCreated {
		t.Fatalf("untagged addressed message: got %d %s, want 201", response.Code, response.Body.String())
	}
	for _, row := range []struct {
		name     string
		response *httptest.ResponseRecorder
	}{
		{"unmarked", write(oldEntry, message, key, messageBody)},
		{"conflicting sources", write(oldEntry, message, key, messageBody, "issue-composer", "live-view")},
		{"search intake with composer source", write(oldEntry, intake, key, intakeBody, composer)},
	} {
		if row.response.Code != http.StatusGone || apitest.RefusalCode(row.response.Body.Bytes()) != "BUILD_RETIRED" {
			t.Fatalf("%s: got %d %s, want 410 BUILD_RETIRED", row.name, row.response.Code, row.response.Body.String())
		}
	}
	if rows := apitest.CountRows(t, rig.Database, `select count(*) from request_keys where idempotency_key = $1`, key); rows != 0 {
		t.Fatalf("retired requests claimed %d keys, want 0", rows)
	}
	first := write(oldEntry, message, key, messageBody, composer)
	if first.Code != http.StatusCreated {
		t.Fatalf("marked issue message on the same retired page: got %d %s, want 201", first.Code, first.Body.String())
	}
	repeat := write(oldEntry, message, key, messageBody, composer)
	if repeat.Code != http.StatusCreated || !apitest.Replayed(repeat) {
		t.Fatalf("marked issue message repeated under its original key: got %d %s, want a replayed 201", repeat.Code, repeat.Body.String())
	}
	created := apitest.DecodeBody[model.Message](t, first)
	recovered := apitest.DecodeBody[model.Message](t, repeat)
	if created.ID == "" || recovered.ID != created.ID || recovered.Body != created.Body {
		t.Fatalf("replayed message = %q %q, want %q %q", recovered.ID, recovered.Body, created.ID, created.Body)
	}
}

func TestDeliberateSearchAndInboxComposePassFromARetiredPage(t *testing.T) {
	t.Parallel()
	const session, secondSession = "s-deliberate-retirement", "s-compose-retirement"
	const oldEntry, liveEntry = "/assets/index-old.js", "/assets/index-new.js"
	listener := apitest.NewReadAsBeforeListener(t, map[string]apitest.ReadAsBeforeSession{
		session:       {Capabilities: []string{"aside"}},
		secondSession: {Capabilities: []string{"aside"}},
	}, nil)
	rig := testserver.NewIntentRig(t, "TEST", listener, nil, testserver.TestServerOptions{DashboardEntry: liveEntry})
	testserver.RunRelayBeside(t, rig.Served)
	apitest.OneSettledBuild(t, rig.Database)

	for _, send := range []struct {
		name string
		path string
		body map[string]any
	}{
		{"search", "/api/v1/agents/" + session + "/messages",
			map[string]any{"body": "  exact Search words  ", "delivery": "aside"}},
		{"inbox-compose", "/api/v1/broadcasts",
			map[string]any{"body": "  exact Compose words  ", "delivery": "aside", "session_ids": []string{session, secondSession}}},
	} {
		t.Run(send.name, func(t *testing.T) {
			key := "deliberate-retired-page-" + send.name
			post := func() *httptest.ResponseRecorder {
				request := apitest.NewDispatchRequest(t, http.MethodPost, send.path, send.body, "alice")
				request.Header.Set(contracts.DispatchWebBuildHeader, oldEntry)
				request.Header.Set(contracts.IdempotencyKeyHeader, `"`+key+`"`)
				response := httptest.NewRecorder()
				rig.Handler.ServeHTTP(response, request)
				return response
			}
			if response := post(); response.Code != http.StatusCreated || apitest.Replayed(response) {
				t.Fatalf("deliberate Send from the retired browser: got %d %s, want a fresh 201", response.Code, response.Body.String())
			}
			if response := post(); response.Code != http.StatusCreated || !apitest.Replayed(response) {
				t.Fatalf("repeat of the deliberate Send: got %d %s, want a replayed 201", response.Code, response.Body.String())
			}
		})
	}
}
