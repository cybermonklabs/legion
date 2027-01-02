//go:build testhooks

package legion_test

import (
	"bytes"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func designGateChangeCount(t *testing.T, database *store.Store, issue string) int64 {
	t.Helper()
	return apitest.CountRows(t, database, `select count(*) from design_gate_changes where issue = $1`, issue)
}

func designGateEntry(step, document string, holds *bool) map[string]any {
	entry := map[string]any{"step": step, "artifact_id": document}
	if holds != nil {
		entry["holds"] = *holds
	}
	return entry
}

func TestDesignGateWriteRecordsOneChange(t *testing.T) {
	t.Parallel()
	rig := testserver.NewLegionStatusRig(t)
	held := true
	specA, specAHeld, specB := designGateEntry("spec", "doc-a", nil), designGateEntry("spec", "doc-a", &held), designGateEntry("spec", "doc-b", nil)
	criteriaC := designGateEntry("criteria", "doc-c", nil)
	type write func(t *testing.T, key string) *httptest.ResponseRecorder
	type seed func(t *testing.T, key string)
	put := func(credential string, body map[string]any) write {
		return func(t *testing.T, key string) *httptest.ResponseRecorder {
			return rig.Credential(t, credential).Send(t, http.MethodPut, "/api/v1/issues/"+key+"/design-gates", maps.Clone(body))
		}
	}
	patch := func(gates ...any) write {
		return func(t *testing.T, key string) *httptest.ResponseRecorder {
			return rig.Credential(t, apitest.LegionDaemonToken).Send(t, http.MethodPatch, "/api/v2/issues/"+key, map[string]any{"design_gates": gates})
		}
	}
	published := func(credential string, body map[string]any) seed {
		return func(t *testing.T, key string) {
			if answer := put(credential, body)(t, key); answer.Code != http.StatusOK {
				t.Fatalf("seed a publication as %s: %d %s", credential, answer.Code, answer.Body.String())
			}
		}
	}
	decisionsRow := func(t *testing.T, key string) {
		apitest.SeedExec(t, rig.Database, "a row of the decisions step", `insert into design_gates (issue, step, artifact_id) values ($1, 'decisions', 'doc-d')`, key)
	}
	specASeed := published(apitest.LegionDaemonToken, map[string]any{"gates": []any{specA}})
	for _, tc := range []struct {
		name    string
		seed    []seed
		write   write
		status  int
		changes int64
	}{
		{"a first PUT of a gate records one", nil,
			put(apitest.LegionDaemonToken, map[string]any{"gates": []any{specA}}), http.StatusOK, 1},
		{"a first PUT of no gate records none", nil,
			put(apitest.LegionDaemonToken, map[string]any{"gates": []any{}}), http.StatusOK, 0},
		{"a PUT that adds a step records one", []seed{specASeed},
			put(apitest.LegionDaemonToken, map[string]any{"gates": []any{specA, criteriaC}}), http.StatusOK, 1},
		{"a PUT that names another document records one", []seed{specASeed},
			put(apitest.LegionDaemonToken, map[string]any{"gates": []any{specB}}), http.StatusOK, 1},
		{"a PUT that changes only holds records one", []seed{specASeed},
			put(apitest.LegionDaemonToken, map[string]any{"gates": []any{specAHeld}}), http.StatusOK, 1},
		{"a PUT that clears the set records one", []seed{specASeed},
			put(apitest.LegionDaemonToken, map[string]any{"gates": []any{}}), http.StatusOK, 1},
		{"a PUT of the same set in another order records none",
			[]seed{published(apitest.LegionDaemonToken, map[string]any{"gates": []any{specAHeld, criteriaC}})},
			put(apitest.LegionDaemonToken, map[string]any{"gates": []any{criteriaC, specAHeld}}), http.StatusOK, 0},
		{"a PUT that leaves out only a stored decisions row records none", []seed{specASeed, decisionsRow},
			put(apitest.LegionDaemonToken, map[string]any{"gates": []any{specA}}), http.StatusOK, 0},
		{"a PUT that changes only open records one",
			[]seed{published(apitest.LegionDaemonToken, map[string]any{"gates": []any{specA}, "open": false})},
			put(apitest.LegionDaemonToken, map[string]any{"gates": []any{specA}, "open": true}), http.StatusOK, 1},
		{"a daemon PUT whose open is first present, as null, records one", []seed{specASeed},
			put(apitest.LegionDaemonToken, map[string]any{"gates": []any{specA}, "open": nil}), http.StatusOK, 1},
		{"a daemon PUT of the same set and open records none",
			[]seed{published(apitest.LegionDaemonToken, map[string]any{"gates": []any{specA}, "open": true})},
			put(apitest.LegionDaemonToken, map[string]any{"gates": []any{specA}, "open": true}), http.StatusOK, 0},
		{"a PUT that another credential is refused records none", []seed{specASeed},
			put(apitest.LegionSharedToken, map[string]any{"gates": []any{specB}}), http.StatusForbidden, 0},
		{"a PATCH that changes the set records one", []seed{specASeed}, patch(specA, criteriaC), http.StatusOK, 1},
		{"a PATCH of the same set records none", []seed{specASeed}, patch(specA), http.StatusOK, 0},
		{"a refused PUT records none", []seed{specASeed},
			put(apitest.LegionDaemonToken, map[string]any{"gates": []any{designGateEntry("review", "doc-r", nil)}}), http.StatusBadRequest, 0},
		{"a refused PATCH records none", []seed{specASeed}, patch(criteriaC, criteriaC), http.StatusBadRequest, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			key := rig.Issue(t, nil, "", "")
			for _, seed := range tc.seed {
				seed(t, key)
			}
			changes := designGateChangeCount(t, rig.Database, key)
			events := apitest.CountRows(t, rig.Database, `select count(*) from events`)
			answer := tc.write(t, key)
			if answer.Code != tc.status {
				t.Fatalf("the write answered %d %s, want %d", answer.Code, answer.Body.String(), tc.status)
			}
			if recorded := designGateChangeCount(t, rig.Database, key) - changes; recorded != tc.changes {
				t.Errorf("the write recorded %d design-gate changes of %s, want %d", recorded, key, tc.changes)
			}
			if appended := apitest.CountRows(t, rig.Database, `select count(*) from events`) - events; appended != 0 {
				t.Errorf("the write appended %d events, want none", appended)
			}
		})
	}
}

type designGateChangeRead struct {
	ID        int64     `json:"id"`
	Issue     string    `json:"issue"`
	ChangedAt time.Time `json:"changed_at"`
}

func TestDesignGateChangesAnswersADaysChangesOldestFirstToEachCallerAsItMaySee(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Register: apptest.RegisterModules})
	apitest.SeedPeople(t, database, "alice", "bob")
	apitest.CreateTestProject(t, handler, "PUB", "PRIV")
	apitest.SeedExec(t, database, "PRIV made private", `update projects set owner = 'alice', visibility = 'private' where key = 'PRIV'`)
	apitest.SeedExec(t, database, "the issues", `insert into issues (key, project_key, number, title, status, created_by, rank) values
		('PUB-1', 'PUB', 1, 'One', 'todo', '{"kind":"user","id":"alice"}', 'U1'),
		('PUB-2', 'PUB', 2, 'Two', 'todo', '{"kind":"user","id":"alice"}', 'U2'),
		('PRIV-1', 'PRIV', 1, 'Hidden', 'todo', '{"kind":"user","id":"alice"}', 'U3')`)
	change := func(issue, at string) designGateChangeRead {
		t.Helper()
		stamp, err := time.Parse(time.RFC3339Nano, at)
		if err != nil {
			t.Fatal(err)
		}
		var id int64
		if err := database.Pool.QueryRow(t.Context(), `insert into design_gate_changes (issue, changed_at) values ($1, $2) returning id`, issue, stamp).Scan(&id); err != nil {
			t.Fatalf("store a change of %s at %s: %v", issue, at, err)
		}
		return designGateChangeRead{ID: id, Issue: issue, ChangedAt: stamp}
	}
	afternoon := change("PUB-2", "2026-12-07T15:00:00Z")
	change("PUB-1", "2026-12-06T23:59:59.999999Z")
	hidden := change("PRIV-1", "2026-12-07T09:00:00Z")
	midnight := change("PUB-1", "2026-12-07T00:00:00Z")
	sameInstant := change("PUB-1", "2026-12-07T15:00:00Z")
	last := change("PUB-2", "2026-12-07T23:59:59.999999Z")
	change("PUB-1", "2026-12-08T00:00:00Z")

	read := func(login, query string) ([]designGateChangeRead, []byte) {
		t.Helper()
		response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/design-gate-changes?"+query, nil, login)
		if response.Code != http.StatusOK {
			t.Fatalf("%s's read of %s = %d %s", login, query, response.Code, response.Body.String())
		}
		var raw map[string][]map[string]json.RawMessage
		if err := json.Unmarshal(response.Body.Bytes(), &raw); err != nil {
			t.Fatalf("decode %s: %v", response.Body.String(), err)
		}
		if keys := slices.Sorted(maps.Keys(raw)); !slices.Equal(keys, []string{"changes"}) {
			t.Fatalf("the answer's members are %v, want changes alone: %s", keys, response.Body.String())
		}
		for _, member := range raw["changes"] {
			if keys := slices.Sorted(maps.Keys(member)); !slices.Equal(keys, []string{"changed_at", "id", "issue"}) {
				t.Fatalf("a change's members are %v, want changed_at, id and issue: %s", keys, response.Body.String())
			}
			var id int64
			if err := json.Unmarshal(member["id"], &id); err != nil {
				t.Fatalf("a change's id %s is no JSON integer: %v", member["id"], err)
			}
		}
		var body struct {
			Changes []designGateChangeRead `json:"changes"`
		}
		if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
			t.Fatalf("decode %s: %v", response.Body.String(), err)
		}
		return body.Changes, response.Body.Bytes()
	}
	same := func(got, want []designGateChangeRead) bool {
		return slices.EqualFunc(got, want, func(a, b designGateChangeRead) bool {
			return a.ID == b.ID && a.Issue == b.Issue && a.ChangedAt.Equal(b.ChangedAt)
		})
	}

	if got, _ := read("alice", "day=2026-12-07"); !same(got, []designGateChangeRead{midnight, hidden, afternoon, sameInstant, last}) {
		t.Fatalf("alice's changes of 2026-12-07 = %+v, want %+v: the day's five in time order, then id order",
			got, []designGateChangeRead{midnight, hidden, afternoon, sameInstant, last})
	}
	if got, _ := read("bob", "day=2026-12-07"); !same(got, []designGateChangeRead{midnight, afternoon, sameInstant, last}) {
		t.Fatalf("bob's changes of 2026-12-07 = %+v, want %+v: none of PRIV's, whose project he does not see",
			got, []designGateChangeRead{midnight, afternoon, sameInstant, last})
	}
	const list = "/api/internal/design-gate-changes"
	for _, login := range []string{"alice", "bob"} {
		apitest.RequireListPagesTheWhole(t, handler, list+"?day=2026-12-07", "/api/v2/design-gate-changes?day=2026-12-07", "changes", func(target string) *http.Request {
			return apitest.NewDispatchRequest(t, http.MethodGet, target, nil, login)
		})
	}
	if _, body := read("alice", "day=2026-12-09"); !bytes.Equal(bytes.TrimSpace(body), []byte(`{"changes":[]}`)) {
		t.Fatalf("a day with no change answered %s, want {\"changes\":[]}", body)
	}
	for _, query := range []string{"day=2026-12-07", "day=bad"} {
		apitest.RequireRefused(t, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/design-gate-changes?"+query, nil, ""), http.StatusUnauthorized, "NO_IDENTITY")
	}
	for _, tc := range []struct{ query, code string }{
		{"", "INVALID_QUERY"},
		{"day=", "INVALID_QUERY"},
		{"day=bad", "INVALID_QUERY"},
		{"day=2026-12-32", "INVALID_QUERY"},
		{"day=2026-12-07T00:00:00Z", "INVALID_QUERY"},
		{"day=2026-12-07&issue=PUB-1", "QUERY_KEY_UNKNOWN"},
	} {
		apitest.RequireRefused(t, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/design-gate-changes?"+tc.query, nil, "alice"), http.StatusBadRequest, tc.code)
	}
	apitest.RequireRefused(t, apitest.DispatchRequest(t, handler, http.MethodGet, list+"?day=2026-12-07", nil, ""), http.StatusUnauthorized, "NO_IDENTITY")
	for _, tc := range []struct{ query, code string }{
		{"", "INVALID_INPUT"}, {"?day=", "INVALID_INPUT"}, {"?day=bad", "INVALID_QUERY"}, {"?day=2026-12-07&limit=201", "INVALID_INPUT"}, {"?day=2026-12-07&issue=PUB-1", "QUERY_KEY_UNKNOWN"},
	} {
		apitest.RequireRefused(t, apitest.DispatchRequest(t, handler, http.MethodGet, list+tc.query, nil, "alice"), http.StatusBadRequest, tc.code)
	}
}

func TestTheListOfDesignGateChangesReadsItsCallerAndRowsTogether(t *testing.T) {
	t.Parallel()
	bob, alice := testserver.RequireListReadsItsCallerAndRowsTogether(t, testserver.TestServerOptions{Register: apptest.RegisterModules}, "/api/internal/design-gate-changes?day=2026-12-07",
		func(writer http.Handler) {
			testserver.CreateTestIssue(t, writer, "VAULT", "An issue with a design gate")
		},
		func(_ http.Handler, database *store.Store) {
			apitest.SeedExec(t, database, "a change of the issue's design gate", `insert into design_gate_changes (issue, changed_at) values ('VAULT-1', '2026-12-07T09:00:00Z')`)
		})
	if bob.Total != 0 || alice.Total != 1 {
		t.Errorf("afterwards bob reads %d changes and alice %d, want none and one", bob.Total, alice.Total)
	}
}
