//go:build testhooks

package issues_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestASaveThatPostgresEndsAsADeadlockOverAnAddressRunsAgain: a save of this release and one of the release before name the same
// two addresses, and each holds the one that the other waits for. PostgreSQL ends the save of this release. Its second run
// meets whatever the other save left.
func TestASaveThatPostgresEndsAsADeadlockOverAnAddressRunsAgain(t *testing.T) {
	t.Parallel()
	const first, gated, last = "https://tracker.example/1", "https://tracker.example/2", "https://tracker.example/3"
	for name, other := range map[string]struct {
		end    func(pgx.Tx, context.Context) error
		status int
		links  []string
	}{
		"the other save stands":         {pgx.Tx.Commit, http.StatusConflict, nil},
		"the other save stores nothing": {pgx.Tx.Rollback, http.StatusOK, []string{first, gated, last}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			apitest.ExpectConflict(t)
			ctx := testwait.Context(t)
			handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{})
			keys := apitest.CreateListedIssues(t, handler, "DEAD", 2)
			config := deps.Store.Pool.Config()
			if config.ConnConfig.RuntimeParams == nil {
				config.ConnConfig.RuntimeParams = map[string]string{}
			}
			config.ConnConfig.RuntimeParams["deadlock_timeout"] = "100ms"
			_, save, savePID := testserver.OneConnectionServerOn(t, deps, config)

			begin := func() (pgx.Tx, uint32) {
				t.Helper()
				tx, err := database.Pool.Begin(ctx)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
				var pid uint32
				if err := tx.QueryRow(ctx, `select pg_backend_pid() from (select set_config('deadlock_timeout', '1h', true)) patient`).Scan(&pid); err != nil {
					t.Fatal(err)
				}
				return tx, pid
			}
			link := func(tx pgx.Tx, address string) error {
				_, err := tx.Exec(ctx, `insert into issue_external_links (issue_key, url, kind) values ($1, $2, 'url')`, keys[0], address)
				return err
			}
			older, olderPID := begin()
			gate, _ := begin()
			for tx, address := range map[pgx.Tx]string{older: last, gate: gated} {
				if err := link(tx, address); err != nil {
					t.Fatal(err)
				}
			}

			answered := make(chan *httptest.ResponseRecorder, 1)
			go func() {
				answered <- apitest.DispatchRequest(t, save, http.MethodPatch, "/api/v1/issues/"+keys[1], map[string]any{
					"external_links": []map[string]string{{"url": first}, {"url": gated}, {"url": last}},
				}, "alice")
			}()
			if early, done := storetest.WaitForQueuedBehind(t, gate, savePID, answered); done {
				t.Fatalf("the save answered before it waited for an address: %d %s", early.Code, early.Body.String())
			}
			linked := make(chan error, 1)
			go func() { linked <- link(older, first) }()
			if early, done := storetest.WaitForQueuedBehindBackend(t, database, savePID, olderPID, linked); done {
				t.Fatalf("the save of the release before did not wait for the address that this save holds: %v", early)
			}
			if err := gate.Rollback(ctx); err != nil {
				t.Fatal(err)
			}
			if err := <-linked; err != nil {
				t.Fatalf("PostgreSQL did not end the save of this release, which held the address: %v", err)
			}
			if err := other.end(older, ctx); err != nil {
				t.Fatal(err)
			}

			answer := apitest.AwaitResponse(t, answered)
			if answer.Code != other.status {
				t.Fatalf("the save answered %d %s, want %d", answer.Code, answer.Body.String(), other.status)
			}
			if other.status == http.StatusConflict {
				if code, _ := testserver.RefusalOf(t, answer); code != "EXTERNAL_LINK_TAKEN" {
					t.Errorf("the save is refused with %s, want EXTERNAL_LINK_TAKEN", code)
				}
			}
			var links []string
			for _, stored := range apitest.ReadIssue(t, handler, keys[1], "alice").ExternalLinks {
				links = append(links, stored.URL)
			}
			if !slices.Equal(links, other.links) {
				t.Errorf("%s has the addresses %v, want %v", keys[1], links, other.links)
			}
		})
	}
}

// TestAnIssueHasOneLinkOfTheGraphForEachAddressThatItGotOrLost: a save adds only what it changes, with the person and the event
// of the save.
func TestAnIssueHasOneLinkOfTheGraphForEachAddressThatItGotOrLost(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	key := apitest.CreateListedIssues(t, handler, "LINK", 1)[0]
	const kept, lost, got = "https://tracker.example/kept", "https://tracker.example/lost", "https://tracker.example/got"
	save := func(by string, addresses ...string) int64 {
		t.Helper()
		links := make([]model.ExternalLink, len(addresses))
		for index, address := range addresses {
			links[index].URL = address
		}
		answer := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+key, map[string]any{"external_links": links}, by)
		if answer.Code != http.StatusOK {
			t.Fatalf("save %v: %d %s", addresses, answer.Code, answer.Body.String())
		}
		var event int64
		if err := database.Pool.QueryRow(t.Context(), `select max(id) from events where issue_key = $1`, key).Scan(&event); err != nil {
			t.Fatal(err)
		}
		return event
	}
	type change struct {
		Address string
		Added   bool
		By      string
		Event   int64
	}
	began := save("alice", kept, lost)
	save("bob", lost, kept)
	moved := save("carol", kept, got)
	rows, err := database.Pool.Query(t.Context(), `
		select link.to_id, link.asserted, coalesce(link.who, dispatch_event_actor(link.source_event)) ->> 'id', link.source_event
		from graph_tuples link where link.from_kind = 'issue' and link.from_id = $1 and link.kind = 'has_address'
		order by link.source_event, link.asserted desc, link.to_id`, key)
	if err != nil {
		t.Fatal(err)
	}
	stored, err := pgx.CollectRows(rows, pgx.RowToStructByPos[change])
	if err != nil {
		t.Fatal(err)
	}
	if want := []change{{kept, true, "alice", began}, {lost, true, "alice", began}, {got, true, "carol", moved}, {lost, false, "carol", moved}}; !slices.Equal(stored, want) {
		t.Errorf("the graph has the changes\n%+v\nwant\n%+v", stored, want)
	}
}
