//go:build testhooks

package search_test

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	apisearch "github.com/sjawhar/envoy/internal/dispatch/api/search"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestTheRowPolicyReadsAKeySearchAsTheServersRuleDoes: SECRET and VAULT are private to alice, and gus, iris and frank,
// a restricted member, are on SECRET's access list. gus searches SECRET-1, SECRET999 (SECRET, SECRET9 and SECRET99,
// of which only SECRET is a project), NOPE-1 (no project, so no direct key read), SECRET-1 in OPEN, and SECRET-1 in
// ten ROSTER projects and OPEN, a record that keeps only ten of them; frank searches SECRET-1 too, and erin, who does not
// see SECRET, searches SECRET-1 without a direct key read. gus also searches SECRET-1 in every kind, which lists the
// issue and what references it. The records that the server's rule lists to each reader are the
// ones that the row policy gives that reader on the request role: gus reads his own, iris the search beside OPEN, erin
// her own, and alice, who sees every project, all.
// frank is the difference that this test reads, and the docs of search name the others: the server's rule lists no
// search without a project filter to a restricted member, and the policy gives him his own, which names only SECRET.
// gus opens a hit of his search for SECRET-1 on the request pool and lists that search with its hit there; once he is
// off SECRET's list, neither rule gives him a search of SECRET's key nor the hit, and a new hit of it is refused as one
// of a search that nobody made.
func TestTheRowPolicyReadsAKeySearchAsTheServersRuleDoes(t *testing.T) {
	t.Parallel()
	handler, database, deps, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	ctx := context.Background()
	const gus, iris, erin, frank = "gus@example.com", "iris@example.com", "erin@example.com", "frank@example.com"
	secret := apitest.CreateInteractionIssue(t, handler, "SECRET", "Lanternwick roster", "Notes on the roster.").Key
	for _, project := range []string{"OPEN", "VAULT"} {
		apitest.CreateInteractionIssue(t, handler, project, "Lanternwick roster", "Notes on the roster.")
	}
	rosters := make([]string, 10)
	for index := range rosters {
		rosters[index] = fmt.Sprintf("ROSTER%d", index)
	}
	apitest.CreateTestProject(t, handler, rosters...)
	for _, person := range []string{"alice", erin} {
		testserver.SeedMember(t, database, deps, person, "full", "")
	}
	for _, project := range []string{"SECRET", "VAULT"} {
		testserver.MakeProjectPrivate(t, database, deps, project)
	}
	for _, member := range []struct{ login, kind string }{{gus, "full"}, {iris, "full"}, {frank, "restricted"}} {
		testserver.SeedMember(t, database, deps, member.login, member.kind, "SECRET")
	}

	searches := []struct {
		name, login, words string
		projects           []string
		shape              string
		count              int
	}{
		{"gus's search for SECRET-1", gus, "SECRET-1", nil, model.SearchShapeIssueKey, 1},
		{"gus's search for SECRET999", gus, "SECRET999", nil, model.SearchShapeIssueKey, 3},
		{"gus's search for NOPE-1", gus, "NOPE-1", nil, "", 0},
		{"gus's search for SECRET-1 in OPEN", gus, "SECRET-1", []string{"OPEN"}, model.SearchShapeIssueKey, 2},
		{"gus's search for SECRET-1 in eleven projects", gus, "SECRET-1", append(slices.Clone(rosters), "OPEN"), model.SearchShapeIssueKey, 12},
		{"frank's search for SECRET-1", frank, "SECRET-1", nil, model.SearchShapeIssueKey, 1},
		{"erin's search for SECRET-1", erin, "SECRET-1", nil, "", 0},
		{"gus's search for SECRET-1 in every kind", gus, "SECRET-1", nil, model.SearchShapeReferences, 1},
	}
	ids := make([]string, len(searches))
	names := map[string]string{}
	var found []displaymodel.SearchResult
	for index, search := range searches {
		query := url.Values{"q": {search.words}, "project": search.projects}
		if search.shape != model.SearchShapeReferences {
			query.Set("kind", "issue")
		}
		response := apitest.ServeSearch(handler, apitest.SearchAs("/api/v2/search-results?"+query.Encode(), search.login, ""))
		ids[index] = apitest.SearchIDOf(t, search.name, response)
		names[ids[index]] = search.name
		if index == 0 {
			found = apitest.DecodeBody[apisearch.SearchResultsV2ForTest](t, response).Items
		}
	}
	if len(found) == 0 || found[0].ID != secret {
		t.Fatalf("gus's search for SECRET-1 found %+v, want %s first", found, secret)
	}
	api.ServerDetachedForTest(served).Wait()
	for index, search := range searches {
		record := oneSearchRecord(t, database, "id = $1::uuid", ids[index])
		ofKey := record.Shape == model.SearchShapeIssueKey || record.Shape == model.SearchShapeReferences
		if ofKey != (search.shape != "") || ofKey && record.Shape != search.shape || record.Filters.ProjectCount != search.count {
			t.Fatalf("%s is recorded with the shape %s and %d projects, want the shape of a read by its key %q and %d", search.name, record.Shape, record.Filters.ProjectCount, search.shape, search.count)
		}
	}

	now := time.Now().UTC()
	window := "/api/v2/search-records?" + url.Values{
		"from": {now.Add(-time.Hour).Format(time.RFC3339Nano)}, "to": {now.Add(time.Hour).Format(time.RFC3339Nano)}}.Encode()
	ours := func(read []string) []string {
		kept := []string{}
		for _, id := range read {
			if name, held := names[id]; held {
				kept = append(kept, name)
			}
		}
		slices.Sort(kept)
		return kept
	}
	byServer := func(login string) []string {
		t.Helper()
		listed := readSearchRecords(t, handler, window, login)
		internal := readSearchRecords(t, handler, strings.Replace(window, "/api/v2/search-records", internalSearchRecords, 1), login)
		read := ours(searchRecordIDs(listed))
		if got := ours(searchRecordIDs(internal)); !slices.Equal(got, read) || searchRecordsTotal(internal) != searchRecordsTotal(listed) {
			t.Errorf("%s lists %q of %s to %s, and /api/v2 %q of %s", internalSearchRecords, got, searchRecordsTotal(internal), login, read, searchRecordsTotal(listed))
		}
		return read
	}
	requests := storetest.Request(t, database)
	byPolicy := func(login, table, column string) []string {
		t.Helper()
		viewer, err := access.Resolve(ctx, database.Pool, model.BrowserActor(login))
		if err != nil {
			t.Fatalf("resolve what %s sees: %v", login, err)
		}
		var roles storetest.RequestRoles
		what := login + " reads " + table
		rows, err := requests.Pool.Query(roles.Watch(store.WithViewer(ctx, store.Viewer{
			Sees: viewer.Sees, Person: viewer.Person, Session: viewer.Session, Open: viewer.Open,
		}), what), `select `+column+`::text from public.`+table)
		if err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		read, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		roles.Require(t, what, store.RequestRole)
		return ours(read)
	}
	named := func(indexes ...int) []string {
		kept := []string{}
		for _, index := range indexes {
			kept = append(kept, searches[index].name)
		}
		slices.Sort(kept)
		return kept
	}
	for _, reader := range []struct {
		name, login    string
		server, policy []string
	}{
		{"alice, who sees every project", "alice", named(0, 1, 2, 3, 4, 5, 6, 7), named(0, 1, 2, 3, 4, 5, 6, 7)},
		{"gus, who searched", gus, named(0, 1, 2, 3, 7), named(0, 1, 2, 3, 7)},
		{"iris, a full member who sees SECRET", iris, named(3), named(3)},
		{"erin, a full member who does not see SECRET", erin, named(6), named(6)},
		{"frank, a restricted member who sees SECRET", frank, named(), named(5)},
	} {
		if got := byServer(reader.login); !slices.Equal(got, reader.server) {
			t.Errorf("the server's rule lists %q to %s, want %q", got, reader.name, reader.server)
		}
		if got := byPolicy(reader.login, "search_records", "id"); !slices.Equal(got, reader.policy) {
			t.Errorf("the row policy gives %s %q, want %q", reader.name, got, reader.policy)
		}
	}

	onRequests, roles := openedHitsOnRequests(t, database, served, "GET /api/v2/search-records")
	hit := openedHitOf(found[0], 1)
	apitest.RequireTaken(t, "gus opens a hit of his search for SECRET-1 on the request pool",
		openHit(t, onRequests, ids[0], gus, uuid.NewString(), hit), http.StatusCreated)
	requireRequestRole(t, roles, "gus opens a hit of his search for SECRET-1")
	if got, want := byPolicy(gus, "search_opened_hits", "search_id"), named(0); !slices.Equal(got, want) {
		t.Fatalf("the row policy gives gus the opened hits of %q, want %q", got, want)
	}
	listed := readSearchRecords(t, onRequests, window, gus)
	requireRequestRole(t, roles, "gus lists his search records")
	if at := slices.IndexFunc(listed.Items, func(item searchRecordAnswer) bool { return item.ID == ids[0] }); at < 0 || len(listed.Items[at].OpenedHits) != 1 {
		t.Errorf("on the request pool gus lists %v, want his search for SECRET-1 with its one opened hit", searchRecordIDs(listed))
	}

	apitest.AccessWrite(t, database, "take gus off SECRET's access list", func(tx pgx.Tx) error {
		_, _, err := access.RemovePrincipal(ctx, tx, deps.Events, "SECRET", access.PrincipalPerson, gus, model.Actor{Kind: "user", ID: "alice"})
		return err
	})
	if got, want := byServer(gus), named(2); !slices.Equal(got, want) {
		t.Errorf("off SECRET's list, the server's rule lists %q to gus, want %q", got, want)
	}
	if got, want := byPolicy(gus, "search_records", "id"), named(2); !slices.Equal(got, want) {
		t.Errorf("off SECRET's list, the row policy gives gus %q, want %q", got, want)
	}
	if got := byPolicy(gus, "search_opened_hits", "search_id"); len(got) != 0 {
		t.Errorf("off SECRET's list, the row policy gives gus the opened hits of %q, want none", got)
	}
	requireOpenedHitRefused(t, "off SECRET's list, gus opens another hit of his search for SECRET-1 on the request pool",
		openHit(t, onRequests, ids[0], gus, uuid.NewString(), hit), apicode.SearchRecordNotFound)
	requireRequestRole(t, roles, "off SECRET's list, gus opens another hit of his search for SECRET-1")
	requireOpenedHitRefused(t, "off SECRET's list, gus opens another hit of his search for SECRET-1 on the owner's pool",
		openHit(t, handler, ids[0], gus, uuid.NewString(), hit), apicode.SearchRecordNotFound)
	requireOpenedHits(t, database, "after gus's refused hits", ids[0], storedOpenedHit{Rank: 1, Kind: found[0].Kind, ItemID: found[0].ID})
}
