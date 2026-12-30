//go:build testhooks

package access_test

import (
	"net/http"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// TestAnUndeclaredEventIsReadWhileNothingIsHidden: Dispatch, a person and an agent each write an event of a type that no
// code declares, which stands without an issue, a document or a project and quotes a hidden issue. Every full member reads
// it while every project is public, also beside a limited member, who does not. With a private project only a member who
// sees every project does.
func TestAnUndeclaredEventIsReadWhileNothingIsHidden(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	hidden := rig.Issue(t, apitest.PrivateTestProject, "Secret plans", nil)
	testserver.SeedMember(t, rig.Database, rig.Deps, "bob", "full", "")
	var ids []int64
	for _, actor := range []string{`{"kind":"system","id":"dispatch"}`, `{"kind":"user","id":"bob"}`, `{"kind":"session","id":"undeclared-writer"}`} {
		var id int64
		if err := rig.Database.Pool.QueryRow(t.Context(), `insert into events (type, actor, payload, notify, seq)
			values ('nobody.declared', $1, jsonb_build_object('issue', $2::text, 'title', 'Secret plans'), false, 0) returning id`, actor, hidden).Scan(&id); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}

	require := func(state string, sees []string, readers map[string]bool) {
		t.Helper()
		testserver.SettleServed(t, rig.Served)
		for login, reads := range readers {
			viewer := store.Viewer{Person: login, Sees: sees, Open: login != "carol"}
			if login == apitest.BrokerTestPerson {
				viewer.Sees = []string{apitest.BrokerTestProject, apitest.PrivateTestProject}
			}
			got := map[string][]int64{}
			if err := pgx.BeginFunc(t.Context(), rig.Database.Pool, func(tx pgx.Tx) error {
				if _, err := tx.Exec(t.Context(), `set local role dispatch_app`); err != nil {
					return err
				}
				if err := store.SetViewer(t.Context(), tx, viewer); err != nil {
					return err
				}
				rows, err := tx.Query(t.Context(), `select id from events`)
				if err != nil {
					return err
				}
				got["SQL"], err = pgx.CollectRows(rows, pgx.RowTo[int64])
				return err
			}); err != nil {
				t.Fatal(err)
			}
			for _, base := range []string{"/api/v1/events/log", "/api/v2/events"} {
				response := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, base+"?after=0&limit=1000", nil, login)
				apitest.RequireTaken(t, login+" reads "+base, response, http.StatusOK)
				var rows []apitest.EventLogRow
				if base == "/api/v2/events" {
					rows = apitest.DecodeBody[core.LogPageForTest[apitest.EventLogRow]](t, response).Items
				} else {
					rows = apitest.DecodeBody[[]apitest.EventLogRow](t, response)
				}
				got[base] = nil
				for _, row := range rows {
					got[base] = append(got[base], row.ID)
				}
			}
			for where, read := range got {
				read = slices.DeleteFunc(read, func(id int64) bool { return !slices.Contains(ids, id) })
				slices.Sort(read)
				if want := ids; reads && !slices.Equal(read, want) || !reads && len(read) != 0 {
					t.Errorf("%s: %s reads %v of the events %v by %s, want all = %t", state, login, read, ids, where, reads)
				}
			}
		}
	}
	both := []string{apitest.BrokerTestProject, apitest.PrivateTestProject}
	require("with everything public", both, map[string]bool{"bob": true, apitest.BrokerTestPerson: true})
	testserver.SeedMember(t, rig.Database, rig.Deps, "carol", "restricted", apitest.BrokerTestProject)
	require("with everything public and one person limited", both, map[string]bool{"bob": true, apitest.BrokerTestPerson: true})
	require("with everything public, for the limited person", []string{apitest.BrokerTestProject}, map[string]bool{"carol": false})
	rig.MakePrivate(t)
	require("with a private project", []string{apitest.BrokerTestProject}, map[string]bool{"bob": false, "carol": false, apitest.BrokerTestPerson: true})
}
