//go:build testhooks

package routes_test

import (
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// createProofOneIssue is what one create with a key and a spec stores, its near-copy row and its
// key's row included.
var createProofOneIssue = map[string]int{
	"issues": 1, "artifacts": 1, "artifact_versions": 1, "doc_updates": 1, "near_copy_checks": 1, "request_keys": 1,
}

// A create judges near copies under one block schema and seeds its spec under the same one. When an
// install moves the schema in between, the create rolls back and runs again, inside one request and
// under one key (issuekit.CreateIssueFrom). So the key must be marked by the run that stores, the
// near-copy row must be written once, and the key must keep one answer.
//
//nolint:paralleltest // It installs block schemas for the whole process (pmdoctest.UseBlockSchema).
func TestAKeyedCreateThatASchemaInstallOvertakesStoresOnceAndKeepsOneAnswer(t *testing.T) {
	first, moved := pmdoc.BuiltSchemaVersion()+1, 1
	pmdoctest.UseBlockSchema(t, pmdoctest.CalloutKindCreatableSince(t, first))
	for _, row := range []struct {
		name string
		// installs counts the schema checks of the create that find another schema than its gate read.
		installs int
		// reopens opens a done issue with the same text again before the gate's second run.
		reopens bool
		status  int
		stores  map[string]int
	}{
		{name: "one install", installs: 1, status: http.StatusCreated, stores: createProofOneIssue},
		{
			name: "one install and a near copy that opens", installs: 1, reopens: true, status: http.StatusConflict,
			stores: map[string]int{"near_copy_checks": 1, "request_keys": 1},
		},
		{name: "two installs", installs: 2, status: http.StatusServiceUnavailable},
	} {
		for _, target := range []string{"/api/v1/issues", "/api/v2/issues"} {
			t.Run(row.name+target, func(t *testing.T) {
				if err := pmdoc.Install(pmdoctest.CalloutKindCreatableSince(t, first)); err != nil {
					t.Fatal(err)
				}
				handler, database, deps, served := testserver.NewRegisteredTestServer(t, testserver.NearCopyVerdictOptions(t))
				apitest.CreateDuplicateTestProject(t, handler, "SCHEMA")
				input := map[string]any{
					"project": "SCHEMA", "title": "Astrolabe calibration drifts after a reseat",
					"spec": apitest.DuplicateSpecAstrolabe + "\n\n:::callout{#c1}\nRecord each offset.\n:::\n",
				}
				original := ""
				if row.reopens {
					original = testserver.RequireAnsweredCreate(t, apitest.CreateIssueRequest(t, handler, input)).Key
					if _, err := database.Pool.Exec(t.Context(), `update issues set status = 'done' where key = $1`, original); err != nil {
						t.Fatal(err)
					}
				}

				gates, checks := 0, 0
				served.Hooks.NearCopyGateRun = func() { gates++ }
				service := deps.Docs.(*docs.Service)
				service.OnWriteSchemaCheckForTest(func() {
					checks++
					if checks > row.installs {
						return
					}
					if row.reopens {
						if _, err := database.Pool.Exec(t.Context(), `update issues set status = 'triage' where key = $1`, original); err != nil {
							t.Errorf("open the near copy before the gate's second run: %v", err)
						}
					}
					next := moved
					if checks == 2 {
						next = first
					}
					if err := pmdoc.Install(pmdoctest.CalloutKindCreatableSince(t, next)); err != nil {
						t.Errorf("install during schema check %d: %v", checks, err)
					}
				})
				testcleanup.Add(t, func() { service.OnWriteSchemaCheckForTest(nil) })

				source := []createProofSource{createProofSourceOf(t, "", database.Pool, createProofOneIssue)}
				send := apitest.KeyedSend(t, handler, http.MethodPost, target, input)
				key := uuid.NewString()
				run := func(what string, status, wantGates int, stores map[string]int) (*httptest.ResponseRecorder, []createProofRow) {
					t.Helper()
					before := createProofRows(t, source)
					gates = 0
					answer := send(key)
					if answer.Code != status || apitest.Replayed(answer) {
						t.Fatalf("%s answered %d %s, replayed=%t; want a first %d", what, answer.Code, answer.Body.String(), apitest.Replayed(answer), status)
					}
					if gates != wantGates {
						t.Errorf("%s ran its near-copy gate %d times, want %d", what, gates, wantGates)
					}
					created, problems, _, _ := createProofStored(stores, before, createProofRows(t, source))
					for _, problem := range problems {
						t.Errorf("%s: %s", what, problem)
					}
					return answer, created
				}

				answer, created := run("the overtaken create", row.status, 2, row.stores)
				status := row.status
				switch status {
				case http.StatusConflict:
					if code, _ := testserver.RefusalOf(t, answer); code != apicode.PossibleDuplicate.Name() {
						t.Errorf("the second gate run refused with %s, want %s", answer.Body.String(), apicode.PossibleDuplicate.Name())
					}
				case http.StatusServiceUnavailable:
					if !strings.Contains(answer.Body.String(), docs.ErrSchemaChangedDuringWrite.Error()) {
						t.Errorf("two installs answered %s, want the retryable refusal", answer.Body.String())
					}
					// This refusal stores nothing and frees the key, so the caller's repeat is a first run.
					status = http.StatusCreated
					answer, created = run("the create sent again after two installs", status, 1, createProofOneIssue)
				}
				issue := ""
				if status == http.StatusCreated {
					issue = testserver.RequireAnsweredCreate(t, answer).Key
				}
				for _, stored := range created {
					switch stored.Table {
					case "near_copy_checks":
						if named, _ := stored.Body["issue_key"].(string); named != issue {
							t.Errorf("the near-copy row names issue %q, want %q: %v", named, issue, stored.Body)
						}
					case "request_keys":
						if marked := stored.Body["committed_at"] != nil; marked != (issue != "") || createProofText(stored.Body["status"]) != createProofText(float64(status)) {
							t.Errorf("the key keeps status %v, marked committed=%t; want %d, marked only by the run that stored an issue",
								stored.Body["status"], marked, status)
						}
					}
				}

				before, event := createProofRows(t, source), apitest.LastEventID(t, database)
				gates = 0
				again := send(key)
				if again.Code != answer.Code || !apitest.Replayed(again) || gates != 0 ||
					!apitest.JsonEqual(t, again.Body.Bytes(), answer.Body.String()) {
					t.Errorf("the repeat answered %d %s, replayed=%t, after %d gate runs; want the kept %d %s after none",
						again.Code, again.Body.String(), apitest.Replayed(again), gates, answer.Code, answer.Body.String())
				}
				if after := createProofRows(t, source); !reflect.DeepEqual(after, before) {
					t.Errorf("the repeat changed the stored rows: new=%v gone=%v", createProofNewRows(before, after), createProofNewRows(after, before))
				}
				if last := apitest.LastEventID(t, database); last != event {
					t.Errorf("the repeat stored events after %d, up to %d", event, last)
				}
			})
		}
	}
}
