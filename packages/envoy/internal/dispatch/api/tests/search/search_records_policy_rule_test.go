//go:build testhooks

package search_test

import (
	"context"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	apisearch "github.com/sjawhar/envoy/internal/dispatch/api/search"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestTheSearchRecordsPolicyDiffersFromTheServersRuleInFourNamedCasesAlone: alice, dave, rita (a restricted member of
// SEEN), their agents and agents without a project make searches, and each reader reads them once by the server's rule
// (searchRecordSeenWhereSQL) and once by the row policy on the request role, first while nothing is private and then with
// HIDDEN private to alice. The policy gives more only to a personal token that names no session, the person's own searches
// without a project filter, and to a full member the search of an agent that has worked in a project the reader does not
// see, though not when it searched. It gives less only while a project is private: to a full member a search whose filter
// names a project that does not exist, and the search of an agent recorded only after it, which keeps the mark of every
// project. Each of the four happens here, the third for an agent with a project of its own and for one without.
func TestTheSearchRecordsPolicyDiffersFromTheServersRuleInFourNamedCasesAlone(t *testing.T) {
	t.Parallel()
	handler, database, deps, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	ctx := context.Background()
	const dave, rita = "dave@example.com", "rita@example.com"
	const alicesAgent, davesAgent, ritasAgent, roaming, recordedLate = "alices-agent", "daves-agent", "ritas-agent", "roaming-agent", "recorded-late-agent"
	for _, project := range []string{"SEEN", "HIDDEN"} {
		apitest.CreateInteractionIssue(t, handler, project, "Lanternwick roster", "Notes on the roster.")
	}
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
	type search struct{ name, kind, caller, filters, acting string }
	searches := []search{
		{"alice's search", "user", "alice", `{}`, ""},
		{"alice's search in SEEN", "user", "alice", inSeen, ""},
		{"alice's search in HIDDEN", "user", "alice", inHidden, ""},
		{"alice's number in SEEN", "user", "alice", `{"number_project":"SEEN"}`, ""},
		{"alice's search in NOPE, which no project has", "user", "alice", inNope, ""},
		{"the search that alice's agent made for her", "user", "alice", `{}`, alicesAgent},
		{"alice's token's search", "token", "alice", `{}`, ""},
		{"alice's agent's search", "session", alicesAgent, `{}`, ""},
		{"alice's agent's search in SEEN", "session", alicesAgent, inSeen, ""},
		{"dave's search", "user", dave, `{}`, ""},
		{"dave's agent's search in SEEN", "session", davesAgent, inSeen, ""},
		{"rita's search", "user", rita, `{}`, ""},
		{"rita's search in SEEN", "user", rita, inSeen, ""},
		{"rita's number in SEEN", "user", rita, `{"number_project":"SEEN"}`, ""},
		{"rita's agent's search in SEEN", "session", ritasAgent, inSeen, ""},
		{"the roaming agent's search in SEEN", "session", roaming, inSeen, ""},
		{"the search in SEEN of an agent recorded after it", "session", recordedLate, inSeen, ""},
	}
	seeded := make([]apitest.SeededSearchRecord, len(searches))
	for index, search := range searches {
		seeded[index] = apitest.SeededSearchRecord{CallerKind: search.kind, CallerID: search.caller, Filters: search.filters, ActingSession: search.acting}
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
	personalToken := func(viewer model.Viewer, made search) bool {
		return viewer.Session == "" && !viewer.AtOwnSignIn && (made.kind == "user" || made.kind == "token") &&
			made.caller == viewer.Person && !slices.Contains([]string{inSeen, inHidden}, made.filters)
	}
	agentElsewhere := func(viewer model.Viewer, made search) bool {
		return viewer.Open && made.kind == "session" && slices.ContainsFunc(workedIn[made.caller], func(key string) bool { return !slices.Contains(viewer.Sees, key) })
	}
	var tokenCases, missingCases, lateCases int
	elsewhereCases := map[string]int{}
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
			for _, id := range server {
				if slices.Contains(policy, id) {
					continue
				}
				switch made := named[id]; {
				case hiddenPrivate && reader.viewer.Open && made.filters == inNope:
					missingCases++
				case hiddenPrivate && reader.viewer.Open && made.caller == recordedLate:
					lateCases++
				default:
					t.Errorf("%s, the row policy does not give %s %q, which the server's rule lists", state, reader.name, made.name)
				}
			}
			for _, id := range policy {
				if slices.Contains(server, id) {
					continue
				}
				switch made := named[id]; {
				case personalToken(reader.viewer, made):
					tokenCases++
				case agentElsewhere(reader.viewer, made):
					elsewhereCases[made.caller]++
				default:
					t.Errorf("%s, the row policy gives %s %q, which the server's rule does not list", state, reader.name, made.name)
				}
			}
		}
	}
	compare("while nothing is private", false)
	testserver.MakeProjectPrivate(t, database, deps, "HIDDEN")
	compare("with HIDDEN private", true)
	if tokenCases == 0 || elsewhereCases[davesAgent] == 0 || elsewhereCases[roaming] == 0 {
		t.Errorf("the policy gave more than the rule %d times to a personal token and %v times of an agent that worked in HIDDEN, want each case to happen for dave's agent and for the roaming agent, or the test shows nothing of them", tokenCases, elsewhereCases)
	}
	if missingCases == 0 || lateCases == 0 {
		t.Errorf("the policy gave less than the rule %d times of a filter that names no project and %d times of an agent recorded after its search, want both cases to happen, or the test shows nothing of them", missingCases, lateCases)
	}
}
