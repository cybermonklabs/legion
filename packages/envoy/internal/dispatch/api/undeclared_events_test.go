package api

import (
	"fmt"
	"net/http"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// TestAnUndeclaredEventIsReadWhileNothingIsHidden: Dispatch, a person and an agent each write an event of a type that no
// code declares, which stands without an issue, a document or a project and quotes a hidden issue. Every full member reads
// it while every project is public, also beside a limited member, who does not. With a private project only a member who
// sees every project does.
func TestAnUndeclaredEventIsReadWhileNothingIsHidden(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{})
	hidden := rig.issue(t, privateTestProject, "Secret plans", nil)
	seedMember(t, rig.database, rig.deps, "bob", "full", "")
	after := eventHead(t, rig.database)
	var ids []int64
	for _, actor := range []string{`{"kind":"system","id":"dispatch"}`, `{"kind":"user","id":"bob"}`, `{"kind":"session","id":"undeclared-writer"}`} {
		var id int64
		if err := rig.database.Pool.QueryRow(t.Context(), `insert into events (type, actor, payload, notify, seq)
			values ('nobody.declared', $1, jsonb_build_object('issue', $2::text, 'title', 'Secret plans'), false, 0) returning id`, actor, hidden).Scan(&id); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}

	require := func(state string, sees []string, readers map[string]bool) {
		t.Helper()
		settleServed(t, rig.served)
		for login, reads := range readers {
			viewer := store.Viewer{Person: login, Sees: sees, Open: login != "carol"}
			if login == brokerTestPerson {
				viewer.Sees = []string{brokerTestProject, privateTestProject}
			}
			got := map[string][]int64{}
			if err := pgx.BeginFunc(t.Context(), rig.database.Pool, func(tx pgx.Tx) error {
				if _, err := tx.Exec(t.Context(), `set local role dispatch_app`); err != nil {
					return err
				}
				if err := store.SetViewer(t.Context(), tx, viewer); err != nil {
					return err
				}
				rows, err := tx.Query(t.Context(), `select id from events where id > $1`, after)
				if err != nil {
					return err
				}
				got["SQL"], err = pgx.CollectRows(rows, pgx.RowTo[int64])
				return err
			}); err != nil {
				t.Fatal(err)
			}
			for _, base := range []string{"/api/v1/events/log", "/api/v2/events"} {
				response := dispatchRequest(t, rig.handler, http.MethodGet, fmt.Sprintf("%s?after=%d&limit=1000", base, after), nil, login)
				requireTaken(t, login+" reads "+base, response, http.StatusOK)
				var rows []eventLogRow
				if base == "/api/v2/events" {
					rows = decodeBody[logPage[eventLogRow]](t, response).Items
				} else {
					rows = decodeBody[[]eventLogRow](t, response)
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
	both := []string{brokerTestProject, privateTestProject}
	require("with everything public", both, map[string]bool{"bob": true, brokerTestPerson: true})
	seedMember(t, rig.database, rig.deps, "carol", "restricted", brokerTestProject)
	require("with everything public and one person limited", both, map[string]bool{"bob": true, brokerTestPerson: true})
	require("with everything public, for the limited person", []string{brokerTestProject}, map[string]bool{"carol": false})
	rig.makePrivate(t)
	require("with a private project", []string{brokerTestProject}, map[string]bool{"bob": false, "carol": false, brokerTestPerson: true})
}
