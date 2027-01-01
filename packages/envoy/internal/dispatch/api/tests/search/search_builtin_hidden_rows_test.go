//go:build testhooks

package search_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/access"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/search"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/search/searchkit"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

const (
	hiddenRowsQuery    = "harbor lantern"
	hiddenRowsReadable = 24
	hiddenRowsDeleted  = 11
	hiddenRowsDeparted = 14
	hiddenRowsProject  = "LEAVE"
	hiddenRowsSession  = "a-token-of-the-conversations-own-session"
)

type hiddenRowsWorld struct {
	*testserver.PrivateProjectRig
	open, private, departing, file string
}

func newHiddenRowsWorld(t *testing.T, without ...int) hiddenRowsWorld {
	t.Helper()
	w := hiddenRowsWorld{PrivateProjectRig: testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})}
	requireBuiltinRanker(t, w.Database)
	w.open = w.Issue(t, apitest.BrokerTestProject, "The open log", nil)
	w.private = w.Issue(t, apitest.PrivateTestProject, "The private log", nil)
	w.departing = apitest.CreateInteractionIssue(t, w.Handler, hiddenRowsProject, "The departing log", "").Key
	w.MakePrivate(t)
	testserver.SeedMember(t, w.Database, w.Deps, apitest.UnlistedPerson, "full", "")
	apitest.SeedConversationFileComment(t, w.Database)
	placeConversationAgentOutOfSight(t, w.Database)
	if err := w.Database.Pool.QueryRow(t.Context(), `select id::text from artifacts where session_id = $1`, apitest.ConversationSession).Scan(&w.file); err != nil {
		t.Fatalf("read the conversation's file: %v", err)
	}
	session := apitest.LiveNamedToken(w.Caller.Jkt)
	session.Person, session.Session = apitest.BrokerTestPerson, apitest.ConversationSession
	w.Broker.Says(hiddenRowsSession, session)
	apitest.SeedExec(t, w.Database, "the readable comments", `
		insert into comments (id, issue_key, author, body, created_at)
		select ('00000000-0000-4000-8000-' || lpad(n::text, 12, '0'))::uuid, case when n = $3 then $2 else $1 end, '{"kind":"user","id":"alice"}',
		       case when n % 2 = 1 then 'The harbor log.' else 'The lantern log.' end, timestamptz '2026-12-01T00:00:00Z' + n * interval '1 minute'
		  from generate_series(1, $4::int) n where n <> all($5::int[])`,
		w.open, w.departing, hiddenRowsDeparted, hiddenRowsReadable, append([]int{}, without...))
	return w
}

func placeConversationAgentOutOfSight(t *testing.T, database *store.Store) {
	t.Helper()
	apitest.SeedExec(t, database, "a private project of nobody here, where the conversation's agent works", `
		with project as (
			insert into projects (key, name, default_assignee, visibility) values ('ELSEWHERE', 'Elsewhere', 'nobody', 'private') returning key
		)
		insert into session_projects (session_id, project_key) select $1, key from project`, apitest.ConversationSession)
}

func (w hiddenRowsWorld) hide(t *testing.T, from, to int) {
	t.Helper()
	apitest.SeedExec(t, w.Database, fmt.Sprintf("the hidden comments %d to %d of each class", from, to), `
		insert into comments (issue_key, artifact_id, author, body)
		select case class when 'project' then $1 end, case class when 'conversation' then $2::uuid end, '{"kind":"user","id":"alice"}',
		       repeat(case when n % 5 = 0 then 'lantern ' else 'harbor ' end, 20) || n
		  from generate_series($3::int, $4::int) n cross join unnest(array['project', 'conversation']) class`,
		w.private, w.file, from, to)
}

func (w hiddenRowsWorld) changeHidden(t *testing.T, what, set string) {
	t.Helper()
	apitest.SeedExec(t, w.Database, what, `update comments set `+set+` where issue_key = $1 or artifact_id = $2::uuid`, w.private, w.file)
}

type hiddenRowsAnswer struct {
	rows, snippets   []string
	total, reachable int
	capped           bool
}

func (a hiddenRowsAnswer) equal(b hiddenRowsAnswer) bool {
	return slices.Equal(a.rows, b.rows) && slices.Equal(a.snippets, b.snippets) && a.total == b.total && a.reachable == b.reachable && a.capped == b.capped
}

func hiddenRowsAnswerOf(t *testing.T, reader string, response *httptest.ResponseRecorder) hiddenRowsAnswer {
	t.Helper()
	apitest.RequireTaken(t, "search as "+reader, response, http.StatusOK)
	body := apitest.DecodeBody[displaymodel.SearchResponse](t, response)
	answer := hiddenRowsAnswer{total: body.Total, reachable: body.Reachable, capped: body.TotalCapped}
	for _, hit := range body.Results {
		answer.rows, answer.snippets = append(answer.rows, hit.Kind+"/"+hit.ID), append(answer.snippets, hit.Snippet)
	}
	return answer
}

var hiddenRowsTarget = "/api/v1/search?" + url.Values{"q": {hiddenRowsQuery}, "keywords_only": {"true"}, "limit": {strconv.Itoa(search.SearchMaxLimitForTest)}}.Encode()

func (w hiddenRowsWorld) Reads(t *testing.T, target string) hiddenRowsAnswer {
	t.Helper()
	return hiddenRowsAnswerOf(t, apitest.UnlistedPerson, apitest.DispatchRequest(t, w.Handler, http.MethodGet, target, nil, apitest.UnlistedPerson))
}

func (w hiddenRowsWorld) owners(t *testing.T) map[string]hiddenRowsAnswer {
	t.Helper()
	return map[string]hiddenRowsAnswer{
		"the reader of every project": hiddenRowsAnswerOf(t, apitest.BrokerTestPerson, w.AsPerson(t, http.MethodGet, hiddenRowsTarget, nil)),
		"the conversation's session":  hiddenRowsAnswerOf(t, hiddenRowsSession, w.Send(t, hiddenRowsSession, http.MethodGet, hiddenRowsTarget, nil)),
	}
}

func TestHiddenRowsChangeNoBuiltinKeywordAnswer(t *testing.T) {
	t.Parallel()
	w := newHiddenRowsWorld(t)
	baseline := w.Reads(t, hiddenRowsTarget)
	if len(baseline.rows) != hiddenRowsReadable || baseline.total != hiddenRowsReadable || baseline.reachable != hiddenRowsReadable || baseline.capped {
		t.Fatalf("before any hidden row the reader reads %+v, want each of the %d readable comments, counted once", baseline, hiddenRowsReadable)
	}
	before := w.owners(t)
	const crowd = contracts.SearchKindDepth + 30
	for _, step := range []struct {
		name  string
		seen  bool
		write func()
	}{
		{"hidden rows are added", true, func() { w.hide(t, 1, crowd) }},
		{"each class of hidden rows grows past the count's cap", true, func() { w.hide(t, crowd+1, contracts.SearchTotalCap+crowd) }},
		{"the readable rows are written again unchanged", false, func() {
			apitest.SeedExec(t, w.Database, "the readable rows again", `update comments set body = body where issue_key = any($1)`, []string{w.open, w.departing})
		}},
		{"the hidden rows change", true, func() {
			w.changeHidden(t, "the change of the hidden rows", `body = repeat('harbor lantern ', 10) || body`)
		}},
		{"the hidden rows are deleted", true, func() {
			w.changeHidden(t, "the deletion of the hidden rows", `deleted_at = now(), deleted_by = '{"kind":"user","id":"alice"}'`)
		}},
	} {
		step.write()
		if got := w.Reads(t, hiddenRowsTarget); !got.equal(baseline) {
			t.Errorf("once %s the reader reads %+v, want the answer before any of them: %+v", step.name, got, baseline)
		}
		after := w.owners(t)
		for reader, answer := range after {
			if answer.equal(before[reader]) == step.seen {
				t.Errorf("once %s, %s reads a change: %t, want %t", step.name, reader, !step.seen, step.seen)
			}
		}
		before = after
	}

	apitest.SeedExec(t, w.Database, "the deletion of a readable comment", `update comments set deleted_at = now(), deleted_by = '{"kind":"user","id":"alice"}'
		where id = ('00000000-0000-4000-8000-' || lpad($1::text, 12, '0'))::uuid`, strconv.Itoa(hiddenRowsDeleted))
	if got, want := w.Reads(t, hiddenRowsTarget), newHiddenRowsWorld(t, hiddenRowsDeleted).Reads(t, hiddenRowsTarget); !got.equal(want) || len(got.rows) != hiddenRowsReadable-1 {
		t.Errorf("once a readable row is deleted the reader reads %+v, want the answer of a database that never held it: %+v", got, want)
	}
	apitest.AccessWrite(t, w.Database, "make "+hiddenRowsProject+" private", func(tx pgx.Tx) error {
		_, _, err := access.SetVisibility(t.Context(), tx, w.Deps.Events, hiddenRowsProject, model.ProjectPrivate, model.Actor{Kind: "user", ID: apitest.BrokerTestPerson})
		return err
	})
	if got, want := w.Reads(t, hiddenRowsTarget), newHiddenRowsWorld(t, hiddenRowsDeleted, hiddenRowsDeparted).Reads(t, hiddenRowsTarget); !got.equal(want) || len(got.rows) != hiddenRowsReadable-2 {
		t.Errorf("once a readable row leaves the reader's access the reader reads %+v, want the answer of a database that never held it: %+v", got, want)
	}
}

func TestHiddenRowsChangeNoPastBuiltinKeywordAnswer(t *testing.T) {
	t.Parallel()
	const pastReadable, pastHidden, pastConversation = 6, 10, contracts.SearchKindDepth + 30
	filled := storetest.Filled{Key: t.Name() + " same-readable-comments", Fill: func(_ context.Context, database *store.Store) error {
		database.TextVersionsReachMargin = apitest.AsOfReachMargin
		requireBuiltinRanker(t, database)
		handler, deps, served, stop := testserver.NewStoppableTestServer(t, testserver.TestServerOptions{Store: database})
		defer stop()
		open := apitest.CreateInteractionIssue(t, handler, "CUTPUB", "The open log", "No matching text.").Key
		apitest.CreateInteractionIssue(t, handler, "CUTPRV", "The private log", "Other text.")
		testserver.SeedMember(t, database, deps, apitest.UnlistedPerson, "full", "")
		apitest.SeedConversationFileComment(t, database)
		placeConversationAgentOutOfSight(t, database)
		apitest.AccessWrite(t, database, "make CUTPRV private", func(tx pgx.Tx) error {
			by := model.Actor{Kind: "user", ID: apitest.BrokerTestPerson}
			if _, _, err := access.SetOwner(t.Context(), tx, deps.Events, "CUTPRV", apitest.BrokerTestPerson, by); err != nil {
				return err
			}
			_, _, err := access.SetVisibility(t.Context(), tx, deps.Events, "CUTPRV", model.ProjectPrivate, by)
			return err
		})
		for n := range pastReadable {
			response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+open+"/comments",
				map[string]any{"body": fmt.Sprintf("Entry %d. %s", n, strings.Repeat("The past harbor log by the lantern. ", n+1))}, apitest.BrokerTestPerson)
			apitest.RequireTaken(t, "post a comment on "+open, response, http.StatusCreated)
		}
		testserver.AwaitBackgroundWrites(t, served)
		testserver.SafeHorizon(t, served)
		return nil
	}}
	withoutDB := storetest.OpenFilled(t, filled)
	withDB := storetest.OpenFilled(t, filled)
	withoutDB.TextVersionsReachMargin = apitest.AsOfReachMargin
	withDB.TextVersionsReachMargin = apitest.AsOfReachMargin
	withoutRig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{Store: withoutDB})
	withRig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{Store: withDB})
	withoutHandler, withoutServer := withoutRig.Handler, withoutRig.Served
	withHandler, withServer := withRig.Handler, withRig.Served
	caller := testserver.NewBrokerCaller(t)
	session := apitest.LiveNamedToken(caller.Jkt)
	session.Person, session.Session = apitest.BrokerTestPerson, apitest.ConversationSession
	session.Projects = []string{"CUTPUB"}
	for _, rig := range []*testserver.BrokerTokenRig{withoutRig, withRig} {
		rig.Broker.Says(hiddenRowsSession, session)
	}
	var projectRows []string
	for n := range pastHidden {
		response := apitest.DispatchRequest(t, withHandler, http.MethodPost, "/api/v1/issues/CUTPRV-1/comments",
			map[string]any{"body": strings.Repeat("harbor lantern ", 10) + strconv.Itoa(n)}, apitest.BrokerTestPerson)
		apitest.RequireTaken(t, "post a comment on CUTPRV-1", response, http.StatusCreated)
		projectRows = append(projectRows, "comment/"+apitest.DecodeBody[model.Comment](t, response).ID)
	}
	rows, err := withDB.Pool.Query(t.Context(), `
		with reserved as (
			update projects set last_seq = last_seq + $1::int where key = 'CUTPUB'
			returning last_seq - $1::int as before
		), written as (
			insert into comments (id, artifact_id, author, body)
			select ('00000000-0000-4000-9000-' || lpad(n::text, 12, '0'))::uuid,
			       a.id, '{"kind":"user","id":"alice"}', repeat('harbor lantern ', 20 + n)
			from artifacts a cross join generate_series(1, $1::int) n where a.session_id = $2
			returning *
		), written_events as (
			insert into events (project_key, seq, type, actor, payload, notify)
			select 'CUTPUB', s.before + (row_number() over (order by c.id))::int,
			       'comment.created', c.author, to_jsonb(c), false
			from written c cross join reserved s
			returning id
		)
		select 'comment/' || id from written order by id desc`, pastConversation, apitest.ConversationSession)
	if err != nil {
		t.Fatalf("seed the conversation's past comments and versions: %v", err)
	}
	conversationRows, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the conversation's past comment identities: %v", err)
	}
	if len(conversationRows) != pastConversation {
		t.Fatalf("seeded %d conversation comments, want %d", len(conversationRows), pastConversation)
	}
	testserver.AwaitBackgroundWrites(t, withoutServer)
	testserver.AwaitBackgroundWrites(t, withServer)
	testserver.SafeHorizon(t, withoutServer)
	testserver.SafeHorizon(t, withServer)
	cut := apitest.DatabaseCut(t, withDB)
	apitest.FillTextVersionsPast(t, withoutDB, cut)
	apitest.FillTextVersionsPast(t, withDB, cut)
	for _, target := range []string{
		testserver.WithAsOf(t, hiddenRowsTarget, cut),
		testserver.WithAsOf(t, hiddenRowsTarget+"&author="+url.QueryEscape(apitest.BrokerTestPerson), cut),
	} {
		for _, world := range []struct {
			rig    *testserver.BrokerTokenRig
			hidden int
		}{{withoutRig, 0}, {withRig, pastHidden}} {
			whole := hiddenRowsAnswerOf(t, apitest.BrokerTestPerson, world.rig.AsPerson(t, http.MethodGet, target, nil))
			if whole.total != pastReadable+world.hidden || whole.reachable != pastReadable+world.hidden ||
				len(whole.rows) != pastReadable+world.hidden || whole.capped {
				t.Errorf("at a past time the reader of every project reads %+v, want %d comments (%s)", whole, pastReadable+world.hidden, target)
			}
			owned := hiddenRowsAnswerOf(t, hiddenRowsSession, world.rig.Serve(caller.Presenting(t, http.MethodGet, target, hiddenRowsSession, nil)))
			ownedTotal := pastReadable
			if world.hidden != 0 {
				ownedTotal += pastConversation
			}
			if owned.total != ownedTotal || owned.reachable != min(ownedTotal, contracts.SearchKindDepth) ||
				len(owned.rows) != min(ownedTotal, search.SearchMaxLimitForTest) || owned.capped {
				t.Errorf("at a past time the conversation's session reads %+v, want %d comments and %d reachable (%s)", owned, ownedTotal, min(ownedTotal, contracts.SearchKindDepth), target)
			}
			if world.hidden != 0 && !slices.Equal(owned.rows, conversationRows[:search.SearchMaxLimitForTest]) {
				t.Errorf("at a past time the conversation's session reads %v, want its highest-ranked comments %v (%s)", owned.rows, conversationRows[:search.SearchMaxLimitForTest], target)
			}
			for _, row := range projectRows {
				if found := slices.Contains(whole.rows, row); found != (world.hidden != 0) {
					t.Errorf("at a past time the project reader finds %s: %t, want %t (%s)", row, found, world.hidden != 0, target)
				}
				if slices.Contains(owned.rows, row) {
					t.Errorf("at a past time the conversation's session reads the hidden project's %s (%s)", row, target)
				}
			}
			for at, row := range conversationRows {
				if found, want := slices.Contains(owned.rows, row), world.hidden != 0 && at < search.SearchMaxLimitForTest; found != want {
					t.Errorf("at a past time the conversation's session finds %s: %t, want %t (%s)", row, found, want, target)
				}
				if slices.Contains(whole.rows, row) {
					t.Errorf("at a past time the project reader reads the conversation's %s (%s)", row, target)
				}
			}
		}
		without := hiddenRowsAnswerOf(t, apitest.UnlistedPerson, apitest.DispatchRequest(t, withoutHandler, http.MethodGet, target, nil, apitest.UnlistedPerson))
		with := hiddenRowsAnswerOf(t, apitest.UnlistedPerson, apitest.DispatchRequest(t, withHandler, http.MethodGet, target, nil, apitest.UnlistedPerson))
		if len(without.rows) != pastReadable || without.total != pastReadable || without.reachable != pastReadable || without.capped {
			t.Errorf("at a past time before any hidden row the reader reads %+v, want each of the %d readable comments, counted once (%s)", without, pastReadable, target)
		}
		if !with.equal(without) || with.total != pastReadable {
			t.Errorf("at a past time after hidden rows were written the reader reads %+v, and where none was written %+v (%s)", with, without, target)
		}
	}
}

func TestHiddenTitlesTakeNoBuiltinTitlePlace(t *testing.T) {
	t.Parallel()
	w := newHiddenRowsWorld(t)
	const readable, crowd = 12, contracts.SearchKindDepth + 20
	seedIssues := func(project, title string, from, count int) {
		t.Helper()
		apitest.SeedExec(t, w.Database, "the issues of "+project, `
			insert into issues (key, project_key, number, title, created_by, rank)
			select $1 || '-' || n, $1, n, $2 || ' ' || n, '{"kind":"user","id":"alice"}', lpad(n::text, 8, '0')
			  from generate_series($3::int, $4::int) n`, project, title, from, from+count-1)
	}
	seedIssues(apitest.BrokerTestProject, "Harbor and lantern log", 100, readable)
	seedIssues(apitest.PrivateTestProject, "Harbor lantern harbor lantern harbor lantern", 100, crowd)
	titles := func(login string) []string {
		t.Helper()
		viewer, err := access.Resolve(t.Context(), w.Database.Pool, model.BrowserActor(login))
		if err != nil {
			t.Fatalf("resolve what %s reads: %v", login, err)
		}
		return idsListed(builtinReadAnswered(t, w.Database, *searchkit.NewSearchParametersForTest(searchkit.SearchParametersFieldsForTest{Text: hiddenRowsQuery, Limit: searchkit.SearchDefaultLimitForTest,
			Who: model.Actor{Kind: "user", ID: login}, Viewer: viewer})), searchkit.SearchListTitleForTest, "issue")
	}
	got := titles(apitest.UnlistedPerson)
	if len(got) != readable || slices.ContainsFunc(got, func(key string) bool { return !strings.HasPrefix(key, apitest.BrokerTestProject+"-") }) {
		t.Errorf("the title list of a reader of one project holds %v, want each of the %d readable issues and no other", got, readable)
	}
	if crowded := titles(apitest.BrokerTestPerson); len(crowded) != contracts.SearchKindDepth ||
		slices.ContainsFunc(crowded, func(key string) bool { return !strings.HasPrefix(key, apitest.PrivateTestProject+"-") }) {
		t.Errorf("the title list of a reader of every project holds %v, want %d of the crowd alone, which names both words more often", crowded, contracts.SearchKindDepth)
	}
}
