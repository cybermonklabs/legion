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

// TestTheSearchRecordsPolicyDiffersFromTheServersRuleInNamedCasesAlone: alice, dave, rita and tess (restricted members of
// SEEN), their agents, agents without a project, broker tokens, a service-account token, the shared token and an anonymous
// caller make searches, and each reader reads them by the server's rules (searchRecordSeenWhereSQL) and by the row policy
// on the request role, first while nothing is private and then with HIDDEN and SEEN9 private to alice. The readers include
// a service-account token and the shared token. The rule of the list is compared with every search, and the rule of an
// opened hit (searchRecordOfItsMakerSeenSQL) with the reader's own searches, the only ones whose hit the route records. The
// policy gives more only in eight named cases: a personal token that names no session reads its person's searches without
// a project filter; a full member reads the search of an agent that has worked in a project the reader does not see,
// though not when it searched, for an agent with a project of its own and for one without; a reader of every project reads
// the search of an agent that was never recorded; while nothing is private, a reader that does not see every project reads
// a search whose list of projects was cut off; a restricted member reads their own key search; the maker reads a key search
// whose key names a project that was made after it; and a restricted member, and their agent, read their own search without
// a project filter, which only the rule of an opened hit gives them, while tess and rita's agent do not read rita's. It
// gives less only while a project is private: to a full member a search whose filter names a project that does not exist,
// the search of an agent recorded only after it, and to a service-account token, for a hit it opened, its own search
// without a project filter. Each case must happen here.
func TestTheSearchRecordsPolicyDiffersFromTheServersRuleInNamedCasesAlone(t *testing.T) {
	t.Parallel()
	handler, database, deps, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	ctx := context.Background()
	const dave, rita, tess = "dave@example.com", "rita@example.com", "tess@example.com"
	const alicesAgent, davesAgent, ritasAgent, roaming, recordedLate = "alices-agent", "daves-agent", "ritas-agent", "roaming-agent", "recorded-late-agent"
	const neverRecorded, service = "never-recorded-agent", "ci/lantern-indexer"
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
	for _, person := range []string{rita, tess} {
		testserver.SeedMember(t, database, deps, person, "restricted", "SEEN")
	}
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
		{"rita's agent's search", "session", ritasAgent, `{}`, "", ""},
		{"rita's agent's search in SEEN", "session", ritasAgent, inSeen, "", ""},
		{"the roaming agent's search in SEEN", "session", roaming, inSeen, "", ""},
		{"the search in SEEN of an agent recorded after it", "session", recordedLate, inSeen, "", ""},
		{"the search in SEEN of an agent never recorded", "session", neverRecorded, inSeen, "", ""},
		{"dave's search in ten ROSTER projects and HIDDEN, a list cut to ten", "user", dave, cutList, "", ""},
		{"rita's search for the key SEEN-1", "user", rita, `{"project_count":1}`, "", "SEEN-1"},
		{"dave's search for the key SEEN99, made before SEEN9", "user", dave, `{"project_count":2}`, "", "SEEN99"},
		{"alice's broker token's search", "broker-token", "alice", `{}`, alicesAgent, ""},
		{"the search of a service's broker token", "broker-token", "service:lantern", `{}`, "", ""},
		{"the search of a results token", "broker-token", "ci-results:run-7", `{}`, "", ""},
		{"the service-account token's search", "service", service, `{}`, "", ""},
		{"the service-account token's search in SEEN", "service", service, inSeen, "", ""},
		{"the shared token's search", "shared-token", "", `{}`, "", ""},
		{"an anonymous search", "anonymous", "", `{}`, "", ""},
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

	resolve := func(actor model.Actor) model.Viewer {
		t.Helper()
		viewer, err := access.Resolve(ctx, database.Pool, actor)
		if err != nil {
			t.Fatalf("resolve what %+v sees: %v", actor, err)
		}
		return viewer
	}
	serviceName := "lantern-indexer"
	serviceToken := model.Actor{Service: &serviceName, Credential: &model.Credential{ServiceAccount: true}}
	sharedToken := model.Actor{Credential: &model.Credential{}}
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
	type caller struct{ kind, id string }
	byServer := func(viewer model.Viewer, opener *caller) []string {
		t.Helper()
		rule, args := apisearch.SearchRecordSeenSQLForTest("r", "$1"), []any{access.VisibilityArgument(viewer)}
		if opener != nil {
			rule, args = apisearch.SearchRecordOfItsMakerSeenSQLForTest("r", "$1", "$2", "$3"), append(args, opener.kind, opener.id)
		}
		rows, err := database.Pool.Query(ctx, `select r.id::text from search_records r where `+rule, args...)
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
		name      string
		wider     bool
		openedHit bool
		holds     func(hiddenPrivate bool, viewer model.Viewer, made search) bool
		seen      int
	}
	elsewhere := func(agent string) func(bool, model.Viewer, search) bool {
		return func(_ bool, viewer model.Viewer, made search) bool {
			return viewer.Open && made.caller == agent && !sees(viewer, workedIn[agent]...)
		}
	}
	differences := []*difference{
		{name: "a personal token that names no session reads its person's searches without a project filter", wider: true,
			holds: func(_ bool, viewer model.Viewer, made search) bool {
				return viewer.Session == "" && !viewer.AtOwnSignIn && slices.Contains([]string{"user", "token", "broker-token"}, made.kind) &&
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
		{name: "a restricted member, and their agent, read their own search without a project filter, which the rule of an opened hit gives them too", wider: true,
			holds: func(_ bool, viewer model.Viewer, made search) bool {
				return !viewer.Open && made.filters == `{}` && (made.kind == "session" && made.caller == viewer.Session ||
					viewer.Session == "" && slices.Contains([]string{"user", "token", "broker-token"}, made.kind) && made.caller == viewer.Person)
			}},
		{name: "a full member does not read a search whose filter names a project that does not exist",
			holds: func(hiddenPrivate bool, viewer model.Viewer, made search) bool {
				return hiddenPrivate && viewer.Open && made.filters == inNope
			}},
		{name: "a full member does not read the search of an agent recorded after it",
			holds: func(hiddenPrivate bool, viewer model.Viewer, made search) bool {
				return hiddenPrivate && viewer.Open && made.caller == recordedLate
			}},
		{name: "a service-account token does not read, for a hit it opened, its own search without a project filter", openedHit: true,
			holds: func(hiddenPrivate bool, _ model.Viewer, made search) bool {
				return hiddenPrivate && made.kind == "service" && made.filters == `{}`
			}},
	}
	compare := func(state string, hiddenPrivate bool) {
		t.Helper()
		alice, daveAtSignIn, ritaAtSignIn, tessAtSignIn := resolve(model.BrowserActor("alice")), resolve(model.BrowserActor(dave)), resolve(model.BrowserActor(rita)), resolve(model.BrowserActor(tess))
		if !slices.Contains(alice.Sees, "HIDDEN") || slices.Contains(daveAtSignIn.Sees, "HIDDEN") != !hiddenPrivate || ritaAtSignIn.Open || tessAtSignIn.Open {
			t.Fatalf("%s, alice sees %v, dave %v, rita %v (open: %t) and tess %v (open: %t), want HIDDEN for alice, for dave only while it is public, and rita and tess restricted", state, alice.Sees, daveAtSignIn.Sees, ritaAtSignIn.Sees, ritaAtSignIn.Open, tessAtSignIn.Sees, tessAtSignIn.Open)
		}
		token := withoutHidden(alice)
		token.AtOwnSignIn = false
		for _, reader := range []struct {
			name   string
			viewer model.Viewer
			opener caller
		}{
			{"alice at her sign-in", alice, caller{"user", "alice"}},
			{"alice's agent", agentOf(withoutHidden(alice), alicesAgent), caller{"session", alicesAgent}},
			{"alice's personal token", token, caller{"token", "alice"}},
			{"dave", daveAtSignIn, caller{"user", dave}},
			{"rita", ritaAtSignIn, caller{"user", rita}},
			{"rita's agent", agentOf(ritaAtSignIn, ritasAgent), caller{"session", ritasAgent}},
			{"tess", tessAtSignIn, caller{"user", tess}},
			{"the service-account token", resolve(serviceToken), caller{"service", service}},
			{"the shared token", resolve(sharedToken), caller{"shared-token", ""}},
		} {
			policy := byPolicy(reader.name, reader.viewer)
			opened := func(read []string) []string {
				return slices.DeleteFunc(slices.Clone(read), func(id string) bool {
					return named[id].kind != reader.opener.kind || named[id].caller != reader.opener.id
				})
			}
			for _, rule := range []struct {
				name           string
				openedHit      bool
				server, policy []string
			}{
				{"the server's rule of the list", false, byServer(reader.viewer, nil), policy},
				{"the server's rule of an opened hit", true, opened(byServer(reader.viewer, &reader.opener)), opened(policy)},
			} {
				for _, id := range slices.Concat(rule.server, rule.policy) {
					wider := slices.Contains(rule.policy, id)
					if wider == slices.Contains(rule.server, id) {
						continue
					}
					made := named[id]
					at := slices.IndexFunc(differences, func(known *difference) bool {
						return known.wider == wider && (rule.openedHit || !known.openedHit) && known.holds(hiddenPrivate, reader.viewer, made)
					})
					switch {
					case at >= 0:
						differences[at].seen++
					case wider:
						t.Errorf("%s, the row policy gives %s %q, which %s does not list", state, reader.name, made.name, rule.name)
					default:
						t.Errorf("%s, the row policy does not give %s %q, which %s lists", state, reader.name, made.name, rule.name)
					}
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
