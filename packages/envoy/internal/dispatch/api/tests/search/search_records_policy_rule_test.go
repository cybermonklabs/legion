//go:build testhooks

package search_test

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	apisearch "github.com/sjawhar/envoy/internal/dispatch/api/search"
	"github.com/sjawhar/envoy/internal/dispatch/api/search/searchkit"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestTheSearchRecordsPolicyDiffersFromTheServersRuleInNamedCasesAlone: alice, dave, rita (a restricted member of SEEN),
// their agents and agents without a project make searches, and each reader reads them once by the server's rule
// (searchRecordSeenWhereSQL) and once by the row policy on the request role, first while nothing is private and then with
// HIDDEN and SEEN9 private to alice. The policy gives more only in seven named cases: a personal token that names no session
// reads its person's searches without a project filter; a full member reads the search of an agent that has worked in a
// project the reader does not see, though not when it searched, for an agent with a project of its own and for one without;
// a reader of every project reads the search of an agent that was never recorded; while nothing is private, a reader that
// does not see every project reads a search whose list of projects was cut off; a restricted member reads their own key
// search; and the maker reads a key search whose key names a project that was made after it. It gives less only while a
// project is private: to a full member a search whose filter names a project that does not exist, and the search of an
// agent recorded only after it. Each case must happen here.
func TestTheSearchRecordsPolicyDiffersFromTheServersRuleInNamedCasesAlone(t *testing.T) {
	t.Parallel()
	handler, database, deps, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	ctx := context.Background()
	const dave, rita = "dave@example.com", "rita@example.com"
	const alicesAgent, davesAgent, ritasAgent, roaming, recordedLate = "alices-agent", "daves-agent", "ritas-agent", "roaming-agent", "recorded-late-agent"
	const neverRecorded = "never-recorded-agent"
	for _, project := range []string{"SEEN", "HIDDEN"} {
		apitest.CreateInteractionIssue(t, handler, project, "Lanternwick roster", "Notes on the roster.")
	}
	rosters := make([]string, 10)
	for index := range rosters {
		rosters[index] = fmt.Sprintf("ROSTER%d", index)
	}
	apitest.CreateTestProject(t, handler, rosters...)
	for _, person := range []string{"alice", dave} {
		testserver.SeedMember(t, database, deps, person, "full", "")
	}
	testserver.SeedMember(t, database, deps, rita, "restricted", "SEEN")
	for _, use := range []store.SessionUse{
		{Session: alicesAgent, Person: "alice", Project: "SEEN", Projects: []string{"SEEN"}, Broker: true},
		{Session: davesAgent, Person: dave, Project: "SEEN", Projects: []string{"SEEN"}, Broker: true},
		{Session: ritasAgent, Person: rita, Project: "SEEN", Projects: []string{"SEEN"}, Broker: true},
		{Session: roaming},
	} {
		if _, err := store.RecordSessionUse(ctx, database.Pool, use); err != nil {
			t.Fatalf("record the use of %s: %v", use.Session, err)
		}
	}
	apitest.SeedExec(t, database, "the key fill of search records has begun", `insert into key_fills (table_name, started_at) values ('search_records', now())
		on conflict (table_name) do update set started_at = excluded.started_at`)
	apitest.SeedExec(t, database, "the sessions' projects are filled", `insert into session_projects_filled default values on conflict do nothing`)

	const inSeen, inHidden, inNope = `{"projects":["SEEN"],"project_count":1}`, `{"projects":["HIDDEN"],"project_count":1}`, `{"projects":["NOPE"],"project_count":1}`
	cutList := `{"projects":["` + strings.Join(rosters, `","`) + `"],"project_count":11}`
	type search struct{ name, kind, caller, filters, acting, words string }
	searches := []search{
		{"alice's search", "user", "alice", `{}`, "", ""},
		{"alice's search in SEEN", "user", "alice", inSeen, "", ""},
		{"alice's search in HIDDEN", "user", "alice", inHidden, "", ""},
		{"alice's number in SEEN", "user", "alice", `{"number_project":"SEEN"}`, "", ""},
		{"alice's search in NOPE, which no project has", "user", "alice", inNope, "", ""},
		{"the search that alice's agent made for her", "user", "alice", `{}`, alicesAgent, ""},
		{"alice's token's search", "token", "alice", `{}`, "", ""},
		{"alice's agent's search", "session", alicesAgent, `{}`, "", ""},
		{"alice's agent's search in SEEN", "session", alicesAgent, inSeen, "", ""},
		{"dave's search", "user", dave, `{}`, "", ""},
		{"dave's agent's search in SEEN", "session", davesAgent, inSeen, "", ""},
		{"rita's search", "user", rita, `{}`, "", ""},
		{"rita's search in SEEN", "user", rita, inSeen, "", ""},
		{"rita's number in SEEN", "user", rita, `{"number_project":"SEEN"}`, "", ""},
		{"rita's agent's search in SEEN", "session", ritasAgent, inSeen, "", ""},
		{"the roaming agent's search in SEEN", "session", roaming, inSeen, "", ""},
		{"the search in SEEN of an agent recorded after it", "session", recordedLate, inSeen, "", ""},
		{"the search in SEEN of an agent never recorded", "session", neverRecorded, inSeen, "", ""},
		{"dave's search in ten ROSTER projects and HIDDEN, a list cut to ten", "user", dave, cutList, "", ""},
		{"rita's search for the key SEEN-1", "user", rita, `{"project_count":1}`, "", "SEEN-1"},
		{"dave's search for the key SEEN99, made before SEEN9", "user", dave, `{"project_count":2}`, "", "SEEN99"},
	}
	seeded := make([]apitest.SeededSearchRecord, len(searches))
	for index, search := range searches {
		seeded[index] = apitest.SeededSearchRecord{CallerKind: search.kind, CallerID: search.caller, Filters: search.filters, ActingSession: search.acting}
		if search.words != "" {
			seeded[index].Words, seeded[index].Shape = search.words, searchkit.SearchShapeIssueKey
		}
	}
	ids := apitest.SeedSearchRecords(t, database, seeded...)
	named := map[string]search{}
	for index, id := range ids {
		named[id] = searches[index]
	}
	workedIn := map[string][]string{roaming: {"HIDDEN"}, davesAgent: {"HIDDEN"}}
	for session, projects := range workedIn {
		for _, project := range projects {
			apitest.SeedExec(t, database, session+" works in "+project, `insert into session_projects (session_id, project_key) values ($1, $2) on conflict do nothing`, session, project)
		}
	}
	if _, err := store.RecordSessionUse(ctx, database.Pool, store.SessionUse{Session: recordedLate, Person: dave, Project: "SEEN", Projects: []string{"SEEN"}, Broker: true}); err != nil {
		t.Fatalf("record the use of %s after its search: %v", recordedLate, err)
	}
	apitest.CreateTestProject(t, handler, "SEEN9")

	resolve := func(login string) model.Viewer {
		t.Helper()
		viewer, err := access.Resolve(ctx, database.Pool, model.BrowserActor(login))
		if err != nil {
			t.Fatalf("resolve what %s sees: %v", login, err)
		}
		return viewer
	}
	withoutHidden := func(viewer model.Viewer) model.Viewer {
		viewer.Sees = slices.DeleteFunc(slices.Clone(viewer.Sees), func(key string) bool { return key == "HIDDEN" })
		return viewer
	}
	agentOf := func(viewer model.Viewer, session string) model.Viewer {
		viewer.Session, viewer.AtOwnSignIn = session, false
		return viewer
	}
	ours := func(read []string) []string {
		kept := []string{}
		for _, id := range read {
			if _, held := named[id]; held {
				kept = append(kept, id)
			}
		}
		slices.Sort(kept)
		return kept
	}
	byServer := func(viewer model.Viewer) []string {
		t.Helper()
		rows, err := database.Pool.Query(ctx, `select r.id::text from search_records r where `+apisearch.SearchRecordSeenSQLForTest("r", "$1"), access.VisibilityArgument(viewer))
		if err != nil {
			t.Fatal(err)
		}
		read, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatal(err)
		}
		return ours(read)
	}
	requests := storetest.Request(t, database)
	byPolicy := func(name string, viewer model.Viewer) []string {
		t.Helper()
		var roles storetest.RequestRoles
		what := name + " reads search_records"
		rows, err := requests.Pool.Query(roles.Watch(store.WithViewer(ctx, store.Viewer{
			Sees: viewer.Sees, Person: viewer.Person, Session: viewer.Session, Open: viewer.Open,
		}), what), `select id::text from public.search_records`)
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
	sees := func(viewer model.Viewer, keys ...string) bool {
		return !slices.ContainsFunc(keys, func(key string) bool { return !slices.Contains(viewer.Sees, key) })
	}
	type difference struct {
		name  string
		wider bool
		holds func(hiddenPrivate bool, viewer model.Viewer, made search) bool
		seen  int
	}
	elsewhere := func(agent string) func(bool, model.Viewer, search) bool {
		return func(_ bool, viewer model.Viewer, made search) bool {
			return viewer.Open && made.caller == agent && !sees(viewer, workedIn[agent]...)
		}
	}
	differences := []*difference{
		{name: "a personal token that names no session reads its person's searches without a project filter", wider: true,
			holds: func(_ bool, viewer model.Viewer, made search) bool {
				return viewer.Session == "" && !viewer.AtOwnSignIn && (made.kind == "user" || made.kind == "token") &&
					made.caller == viewer.Person && !slices.Contains([]string{inSeen, inHidden}, made.filters)
			}},
		{name: "a full member reads the search in SEEN of dave's agent, which worked in HIDDEN later", wider: true, holds: elsewhere(davesAgent)},
		{name: "a full member reads the search in SEEN of the roaming agent, which has no project and worked in HIDDEN", wider: true, holds: elsewhere(roaming)},
		{name: "a full member whom the policy takes for a reader of every project reads the search of an agent that was never recorded", wider: true,
			holds: func(_ bool, viewer model.Viewer, made search) bool {
				return viewer.Open && made.caller == neverRecorded
			}},
		{name: "while nothing is private, a reader that does not see HIDDEN reads a search whose list of projects was cut off", wider: true,
			holds: func(hiddenPrivate bool, viewer model.Viewer, made search) bool {
				return !hiddenPrivate && viewer.Open && made.filters == cutList && !sees(viewer, "HIDDEN")
			}},
		{name: "a restricted member reads their own key search", wider: true,
			holds: func(_ bool, viewer model.Viewer, made search) bool {
				return !viewer.Open && made.words != "" && made.caller == viewer.Person
			}},
		{name: "the maker reads a key search whose key names a project made after it", wider: true,
			holds: func(hiddenPrivate bool, viewer model.Viewer, made search) bool {
				return hiddenPrivate && made.words == "SEEN99" && made.caller == viewer.Person && !sees(viewer, "SEEN9")
			}},
		{name: "a full member does not read a search whose filter names a project that does not exist",
			holds: func(hiddenPrivate bool, viewer model.Viewer, made search) bool {
				return hiddenPrivate && viewer.Open && made.filters == inNope
			}},
		{name: "a full member does not read the search of an agent recorded after it",
			holds: func(hiddenPrivate bool, viewer model.Viewer, made search) bool {
				return hiddenPrivate && viewer.Open && made.caller == recordedLate
			}},
	}
	compare := func(state string, hiddenPrivate bool) {
		t.Helper()
		alice, daveAtSignIn, ritaAtSignIn := resolve("alice"), resolve(dave), resolve(rita)
		if !slices.Contains(alice.Sees, "HIDDEN") || slices.Contains(daveAtSignIn.Sees, "HIDDEN") != !hiddenPrivate || ritaAtSignIn.Open {
			t.Fatalf("%s, alice sees %v, dave %v and rita %v (open: %t), want HIDDEN for alice, for dave only while it is public, and rita restricted", state, alice.Sees, daveAtSignIn.Sees, ritaAtSignIn.Sees, ritaAtSignIn.Open)
		}
		token := withoutHidden(alice)
		token.AtOwnSignIn = false
		for _, reader := range []struct {
			name   string
			viewer model.Viewer
		}{
			{"alice at her sign-in", alice},
			{"alice's agent", agentOf(withoutHidden(alice), alicesAgent)},
			{"alice's personal token", token},
			{"dave", daveAtSignIn},
			{"rita", ritaAtSignIn},
			{"rita's agent", agentOf(ritaAtSignIn, ritasAgent)},
		} {
			server, policy := byServer(reader.viewer), byPolicy(reader.name, reader.viewer)
			for _, id := range slices.Concat(server, policy) {
				wider := slices.Contains(policy, id)
				if wider == slices.Contains(server, id) {
					continue
				}
				made := named[id]
				at := slices.IndexFunc(differences, func(known *difference) bool {
					return known.wider == wider && known.holds(hiddenPrivate, reader.viewer, made)
				})
				switch {
				case at >= 0:
					differences[at].seen++
				case wider:
					t.Errorf("%s, the row policy gives %s %q, which the server's rule does not list", state, reader.name, made.name)
				default:
					t.Errorf("%s, the row policy does not give %s %q, which the server's rule lists", state, reader.name, made.name)
				}
			}
		}
	}
	compare("while nothing is private", false)
	for _, project := range []string{"HIDDEN", "SEEN9"} {
		testserver.MakeProjectPrivate(t, database, deps, project)
	}
	compare("with HIDDEN and SEEN9 private", true)
	for _, known := range differences {
		if known.seen == 0 {
			t.Errorf("the named case %q did not happen, so the test shows nothing of it", known.name)
		}
	}
}
