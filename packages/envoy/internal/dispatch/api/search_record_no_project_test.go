package api

import (
	"context"
	"net/url"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// A search record that names no project is a search over every project its maker saw, so while a
// project is private only its maker and a reader who sees every project of the deployment see it
// (dispatch://INFRA-7328/comment/69297690-93bf-43c6-9102-2151cfdde232), through the read route
// (searchRecordSeenSQL, read as the owner) and through search_records' policy as dispatch_app
// (dispatch_search_record_visible) alike. In the RLS world, where HUSH and VEIL are private, alice
// sees every project, bob, a full member, sees neither, and liam is a limited member. Alice, bob
// and the shared token each made a search of no project. Through the route, alice reads all three,
// bob his own alone and liam none; through the policy, which gives a person's record to its maker
// alone, alice reads hers and the shared token's, bob his own alone. Once both projects are public,
// bob sees every project, and the route gives him all three and the policy every row, as before a
// project could be private.
func TestASearchOfNoProjectIsSeenByItsMakerAndAReaderOfEveryProject(t *testing.T) {
	t.Parallel()
	w := newRLSWorld(t)
	ctx := context.Background()
	ids := seedSearchRecords(t, w.database,
		seededSearchRecord{callerID: rlsOwner, words: "alice of every project"},
		seededSearchRecord{callerID: rlsMember, words: "bob of every project"},
		seededSearchRecord{callerKind: "shared-token", words: "the shared token of every project"},
	)
	alice, bob, shared := ids[0], ids[1], ids[2]
	now := time.Now().UTC()
	window := "/api/v2/search-records?" + url.Values{
		"from": {now.Add(-time.Hour).Format(time.RFC3339Nano)}, "to": {now.Add(time.Hour).Format(time.RFC3339Nano)}}.Encode()
	names := map[string]string{alice: "alice's", bob: "bob's", shared: "the shared token's"}
	named := func(read []string) []string {
		out := make([]string, 0, len(read))
		for _, id := range read {
			if name, ok := names[id]; ok {
				out = append(out, name)
			}
		}
		slices.Sort(out)
		return out
	}
	routeReads := func(login string) []string {
		t.Helper()
		return named(searchRecordIDs(readSearchRecords(t, w.handler, window, login)))
	}
	policyReads := func(login string) []string {
		t.Helper()
		rows, err := w.deps.Store.Pool.Query(store.WithViewer(ctx, personViewer(t, w.database, login)),
			`select id::text from search_records where id = any($1::uuid[])`, ids)
		if err != nil {
			t.Fatalf("read the records as %s under dispatch_app: %v", login, err)
		}
		read, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatalf("collect the records %s reads under dispatch_app: %v", login, err)
		}
		return named(read)
	}
	sorted := func(names ...string) []string {
		names = slices.Clone(names)
		slices.Sort(names)
		return names
	}
	for _, row := range []struct {
		login         string
		route, policy []string
	}{
		{rlsOwner, sorted("alice's", "bob's", "the shared token's"), sorted("alice's", "the shared token's")},
		{rlsMember, sorted("bob's"), sorted("bob's")},
		{rlsListed, []string{}, []string{}},
	} {
		if got := routeReads(row.login); !slices.Equal(got, row.route) {
			t.Errorf("while HUSH and VEIL are private, %s reads %v of the three searches of no project through the route, want %v", row.login, got, row.route)
		}
		if got := policyReads(row.login); !slices.Equal(got, row.policy) {
			t.Errorf("while HUSH and VEIL are private, %s reads %v of the three searches of no project under search_records' policy, want %v", row.login, got, row.policy)
		}
	}

	tx, err := w.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the visibility writes: %v", err)
	}
	defer tx.Rollback(ctx)
	by := model.Actor{Kind: "user", ID: rlsOwner}
	for _, project := range []string{rlsHush, rlsVeil} {
		if _, _, err := access.SetVisibility(ctx, tx, w.deps.Events, project, model.ProjectPublic, by); err != nil {
			t.Fatalf("make %s public: %v", project, err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the visibility writes: %v", err)
	}
	every := sorted("alice's", "bob's", "the shared token's")
	if got := routeReads(rlsMember); !slices.Equal(got, every) {
		t.Errorf("with no project private, bob reads %v of the three searches of no project through the route, want %v", got, every)
	}
	if got := policyReads(rlsMember); !slices.Equal(got, every) {
		t.Errorf("with no project private, bob reads %v of the three searches of no project under search_records' policy, want %v", got, every)
	}
}
