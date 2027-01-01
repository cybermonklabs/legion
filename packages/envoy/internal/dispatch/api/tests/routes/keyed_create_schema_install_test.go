//go:build testhooks

package routes_test

import (
	"net/http"
	"reflect"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc/pmdoctest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
)

func storedRows(t *testing.T, database *store.Store, tables ...string) map[string][]string {
	t.Helper()
	stored := make(map[string][]string, len(tables))
	for _, table := range tables {
		rows, err := database.Pool.Query(t.Context(), "select to_jsonb(r)::text from "+table+" r order by 1")
		if err != nil {
			t.Fatalf("read the rows of %s: %v", table, err)
		}
		if stored[table], err = pgx.CollectRows(rows, pgx.RowTo[string]); err != nil {
			t.Fatalf("read the rows of %s: %v", table, err)
		}
	}
	return stored
}

func requireStored(t *testing.T, what string, before, after map[string][]string, want map[string]int) {
	t.Helper()
	for table := range before {
		if got := len(after[table]) - len(before[table]); got != want[table] {
			t.Errorf("%s stored %d rows in %s, want %d", what, got, table, want[table])
		}
	}
}

// A create judges near copies under one block schema and seeds its spec under the same one. When an
// install moves the schema in between, the create rolls back and runs again, inside one request and
// under one key (issuekit.CreateIssueFrom). So the key must be marked by the run that stores, the
// near-copy row must be written once, and the key must keep one answer.
//
//nolint:paralleltest // It installs block schemas for the whole process (pmdoctest.UseBlockSchema).
func TestAKeyedCreateThatASchemaInstallOvertakesStoresOnceAndKeepsOneAnswer(t *testing.T) {
	first, moved := pmdoc.BuiltSchemaVersion()+1, 1
	tables := []string{"issues", "artifacts", "artifact_versions", "doc_updates", "near_copy_checks", "request_keys"}
	oneIssue := map[string]int{"issues": 1, "artifacts": 1, "artifact_versions": 1, "doc_updates": 1, "near_copy_checks": 1, "request_keys": 1}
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
		{name: "one install", installs: 1, status: http.StatusCreated, stores: oneIssue},
		{
			name: "one install and a near copy that opens", installs: 1, reopens: true, status: http.StatusConflict,
			stores: map[string]int{"near_copy_checks": 1, "request_keys": 1},
		},
		{name: "two installs", installs: 2, status: http.StatusCreated, stores: oneIssue},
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

				send := apitest.KeyedSend(t, handler, http.MethodPost, target, input)
				key := uuid.NewString()
				before := storedRows(t, database, tables...)
				answer := send(key)
				if answer.Code != row.status || apitest.Replayed(answer) {
					t.Fatalf("the overtaken create answered %d %s, replayed=%t; want a first %d", answer.Code, answer.Body.String(), apitest.Replayed(answer), row.status)
				}
				if want := row.installs + 1; gates != want {
					t.Errorf("the overtaken create ran its near-copy gate %d times, want %d", gates, want)
				}
				after := storedRows(t, database, tables...)
				requireStored(t, "the overtaken create", before, after, row.stores)
				if row.status == http.StatusConflict {
					if code, _ := testserver.RefusalOf(t, answer); code != apicode.PossibleDuplicate.Name() {
						t.Errorf("the second gate run refused with %s, want %s", answer.Body.String(), apicode.PossibleDuplicate.Name())
					}
				}
				issue := ""
				if row.status == http.StatusCreated {
					issue = testserver.RequireAnsweredCreate(t, answer).Key
				}
				if named := apitest.CountRows(t, database, `select count(*) from near_copy_checks where issue_key is not distinct from nullif($1, '')`, issue); named != 1 {
					t.Errorf("%d near-copy rows name issue %q, want 1", named, issue)
				}
				if kept := apitest.CountRows(t, database, `select count(*) from request_keys where idempotency_key = $1 and status = $2 and (committed_at is not null) = $3`,
					key, row.status, issue != ""); kept != 1 {
					t.Errorf("%d rows keep the key with status %d, marked only by the run that stored an issue; want 1", kept, row.status)
				}

				event := apitest.LastEventID(t, database)
				gates = 0
				again := send(key)
				if again.Code != answer.Code || !apitest.Replayed(again) || gates != 0 ||
					!apitest.JsonEqual(t, again.Body.Bytes(), answer.Body.String()) {
					t.Errorf("the repeat answered %d %s, replayed=%t, after %d gate runs; want the kept %d %s after none",
						again.Code, again.Body.String(), apitest.Replayed(again), gates, answer.Code, answer.Body.String())
				}
				if repeated := storedRows(t, database, tables...); !reflect.DeepEqual(repeated, after) {
					t.Errorf("the repeat changed the stored rows:\n%v\nwant\n%v", repeated, after)
				}
				if last := apitest.LastEventID(t, database); last != event {
					t.Errorf("the repeat stored events after %d, up to %d", event, last)
				}
			})
		}
	}
}
