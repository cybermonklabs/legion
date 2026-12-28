package api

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

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const (
	hiddenRowsQuery    = "harbor lantern"
	hiddenRowsReadable = 24
	hiddenRowsDeleted  = 11
	hiddenRowsDeparted = 14
	hiddenRowsProject  = "LEAVE"
)

type hiddenRowsWorld struct {
	*privateProjectRig
	open, private, departing string
}

func newHiddenRowsWorld(t *testing.T, without ...int) hiddenRowsWorld {
	t.Helper()
	w := hiddenRowsWorld{privateProjectRig: newPrivateProjectRig(t, testServerOptions{})}
	requireBuiltinRanker(t, w.database)
	w.open = w.issue(t, brokerTestProject, "The open log", nil)
	w.private = w.issue(t, privateTestProject, "The private log", nil)
	w.departing = createInteractionIssue(t, w.handler, hiddenRowsProject, "The departing log", "").Key
	w.makePrivate(t)
	seedMember(t, w.database, w.deps, unlistedPerson, "full", "")
	seedExec(t, w.database, "the readable comments", `
		insert into comments (id, issue_key, author, body, created_at)
		select ('00000000-0000-4000-8000-' || lpad(n::text, 12, '0'))::uuid, case when n = $3 then $2 else $1 end, '{"kind":"user","id":"alice"}',
		       case when n % 2 = 1 then 'The harbor log.' else 'The lantern log.' end, timestamptz '2026-12-01T00:00:00Z' + n * interval '1 minute'
		  from generate_series(1, $4::int) n where n <> all($5::int[])`,
		w.open, w.departing, hiddenRowsDeparted, hiddenRowsReadable, append([]int{}, without...))
	return w
}

func (w hiddenRowsWorld) hide(t *testing.T, from, to int) {
	t.Helper()
	seedExec(t, w.database, fmt.Sprintf("the hidden comments %d to %d", from, to), `
		insert into comments (issue_key, author, body)
		select $1, '{"kind":"user","id":"alice"}', repeat(case when n % 5 = 0 then 'lantern ' else 'harbor ' end, 20) || n
		  from generate_series($2::int, $3::int) n`, w.private, from, to)
}

func (w hiddenRowsWorld) changeHidden(t *testing.T, what, set string) {
	t.Helper()
	seedExec(t, w.database, what, `update comments set `+set+` where issue_key = $1`, w.private)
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
	requireTaken(t, "search as "+reader, response, http.StatusOK)
	body := decodeBody[displaymodel.SearchResponse](t, response)
	answer := hiddenRowsAnswer{total: body.Total, reachable: body.Reachable, capped: body.TotalCapped}
	for _, hit := range body.Results {
		answer.rows, answer.snippets = append(answer.rows, hit.Kind+"/"+hit.ID), append(answer.snippets, hit.Snippet)
	}
	return answer
}

var hiddenRowsTarget = "/api/v1/search?" + url.Values{"q": {hiddenRowsQuery}, "keywords_only": {"true"}, "limit": {strconv.Itoa(searchMaxLimit)}}.Encode()

func (w hiddenRowsWorld) reads(t *testing.T, target string) hiddenRowsAnswer {
	t.Helper()
	return hiddenRowsAnswerOf(t, unlistedPerson, dispatchRequest(t, w.handler, http.MethodGet, target, nil, unlistedPerson))
}

func (w hiddenRowsWorld) whole(t *testing.T) hiddenRowsAnswer {
	t.Helper()
	return hiddenRowsAnswerOf(t, brokerTestPerson, w.asPerson(t, http.MethodGet, hiddenRowsTarget, nil))
}

func TestHiddenRowsChangeNoBuiltinKeywordAnswer(t *testing.T) {
	t.Parallel()
	w := newHiddenRowsWorld(t)
	baseline := w.reads(t, hiddenRowsTarget)
	if len(baseline.rows) != hiddenRowsReadable || baseline.total != hiddenRowsReadable || baseline.reachable != hiddenRowsReadable || baseline.capped {
		t.Fatalf("before any hidden row the reader reads %+v, want each of the %d readable comments, counted once", baseline, hiddenRowsReadable)
	}
	before := w.whole(t)
	const crowd = contracts.SearchKindDepth + 30
	for _, step := range []struct {
		name  string
		seen  bool
		write func()
	}{
		{"hidden rows are added", true, func() { w.hide(t, 1, crowd) }},
		{"the hidden rows grow past the count's cap", true, func() { w.hide(t, crowd+1, contracts.SearchTotalCap+crowd) }},
		{"the readable rows are written again unchanged", false, func() {
			seedExec(t, w.database, "the readable rows again", `update comments set body = body where issue_key = any($1)`, []string{w.open, w.departing})
		}},
		{"the hidden rows change", true, func() {
			w.changeHidden(t, "the change of the hidden rows", `body = repeat('harbor lantern ', 10) || body`)
		}},
		{"the hidden rows are deleted", true, func() {
			w.changeHidden(t, "the deletion of the hidden rows", `deleted_at = now(), deleted_by = '{"kind":"user","id":"alice"}'`)
		}},
	} {
		step.write()
		if got := w.reads(t, hiddenRowsTarget); !got.equal(baseline) {
			t.Errorf("once %s the reader reads %+v, want the answer before any of them: %+v", step.name, got, baseline)
		}
		after := w.whole(t)
		if after.equal(before) == step.seen {
			t.Errorf("once %s, the reader of every project reads a change: %t, want %t", step.name, !step.seen, step.seen)
		}
		before = after
	}

	seedExec(t, w.database, "the deletion of a readable comment", `update comments set deleted_at = now(), deleted_by = '{"kind":"user","id":"alice"}'
		where id = ('00000000-0000-4000-8000-' || lpad($1::text, 12, '0'))::uuid`, strconv.Itoa(hiddenRowsDeleted))
	if got, want := w.reads(t, hiddenRowsTarget), newHiddenRowsWorld(t, hiddenRowsDeleted).reads(t, hiddenRowsTarget); !got.equal(want) || len(got.rows) != hiddenRowsReadable-1 {
		t.Errorf("once a readable row is deleted the reader reads %+v, want the answer of a database that never held it: %+v", got, want)
	}
	accessWrite(t, w.database, "make "+hiddenRowsProject+" private", func(tx pgx.Tx) error {
		_, _, err := access.SetVisibility(t.Context(), tx, w.deps.Events, hiddenRowsProject, model.ProjectPrivate, model.Actor{Kind: "user", ID: brokerTestPerson}, noWaitRestriction)
		return err
	})
	if got, want := w.reads(t, hiddenRowsTarget), newHiddenRowsWorld(t, hiddenRowsDeleted, hiddenRowsDeparted).reads(t, hiddenRowsTarget); !got.equal(want) || len(got.rows) != hiddenRowsReadable-2 {
		t.Errorf("once a readable row leaves the reader's access the reader reads %+v, want the answer of a database that never held it: %+v", got, want)
	}

	const pastReadable, pastHidden = 6, contracts.SearchKindDepth + 30
	filled := storetest.Filled{Key: t.Name() + " same-readable-comments", Fill: func(_ context.Context, database *store.Store) error {
		database.TextVersionsReachMargin = asOfReachMargin
		requireBuiltinRanker(t, database)
		handler, deps, served, stop := newStoppableTestServer(t, testServerOptions{store: database})
		defer stop()
		open := createInteractionIssue(t, handler, "CUTPUB", "The open log", "No matching text.").Key
		createInteractionIssue(t, handler, "CUTPRV", "The private log", "Other text.")
		seedMember(t, database, deps, unlistedPerson, "full", "")
		accessWrite(t, database, "make CUTPRV private", func(tx pgx.Tx) error {
			by := model.Actor{Kind: "user", ID: brokerTestPerson}
			if _, _, err := access.SetOwner(t.Context(), tx, deps.Events, "CUTPRV", brokerTestPerson, by); err != nil {
				return err
			}
			_, _, err := access.SetVisibility(t.Context(), tx, deps.Events, "CUTPRV", model.ProjectPrivate, by, noWaitRestriction)
			return err
		})
		for n := range pastReadable {
			response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+open+"/comments",
				map[string]any{"body": fmt.Sprintf("Entry %d. %s", n, strings.Repeat("The past harbor log by the lantern. ", n+1))}, brokerTestPerson)
			requireTaken(t, "post a comment on "+open, response, http.StatusCreated)
		}
		awaitBackgroundWrites(t, served)
		safeHorizon(t, served)
		return nil
	}}
	withoutDB := storetest.OpenFilled(t, filled)
	withDB := storetest.OpenFilled(t, filled)
	withoutDB.TextVersionsReachMargin = asOfReachMargin
	withDB.TextVersionsReachMargin = asOfReachMargin
	withoutHandler, _, _, withoutServer := newRegisteredTestServer(t, testServerOptions{store: withoutDB})
	withHandler, _, _, withServer := newRegisteredTestServer(t, testServerOptions{store: withDB})
	seedExec(t, withDB, "the sequence of the hidden comments' events", `update issues set last_seq = last_seq + $1::int where key = 'CUTPRV-1'`, pastHidden)
	rows, err := withDB.Pool.Query(t.Context(), `
		with written as (
			insert into comments (id, issue_key, author, body)
			select ('00000000-0000-4000-9000-' || lpad(n::text, 12, '0'))::uuid,
			       'CUTPRV-1', '{"kind":"user","id":"alice"}', repeat('harbor lantern ', 20 + n)
			from generate_series(1, $1::int) n
			returning *
		), written_events as (
			insert into events (issue_key, seq, type, actor, payload, notify)
			select i.key, i.last_seq - $1::int + (row_number() over (order by c.id))::int,
			       'comment.created', c.author, to_jsonb(c), false
			from written c join issues i on i.key = c.issue_key
			returning id
		)
		select 'comment/' || id from written order by id desc`, pastHidden)
	if err != nil {
		t.Fatalf("seed the hidden project's past comments: %v", err)
	}
	hidden, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the hidden project's past comment identities: %v", err)
	}
	if len(hidden) != pastHidden {
		t.Fatalf("seeded %d hidden comments, want %d", len(hidden), pastHidden)
	}
	awaitBackgroundWrites(t, withoutServer)
	awaitBackgroundWrites(t, withServer)
	safeHorizon(t, withoutServer)
	safeHorizon(t, withServer)
	cut := databaseCut(t, withDB)
	fillTextVersionsPast(t, withoutDB, cut)
	fillTextVersionsPast(t, withDB, cut)
	for _, target := range []string{
		withAsOf(t, hiddenRowsTarget, cut),
		withAsOf(t, hiddenRowsTarget+"&author="+url.QueryEscape(brokerTestPerson), cut),
	} {
		for _, world := range []struct {
			handler http.Handler
			hidden  int
		}{{withoutHandler, 0}, {withHandler, pastHidden}} {
			whole := hiddenRowsAnswerOf(t, brokerTestPerson, dispatchRequest(t, world.handler, http.MethodGet, target, nil, brokerTestPerson))
			total := pastReadable + world.hidden
			if whole.total != total || whole.reachable != min(total, contracts.SearchKindDepth) ||
				len(whole.rows) != min(total, searchMaxLimit) || whole.capped {
				t.Errorf("at a past time the reader of every project reads %+v, want %d comments and %d reachable (%s)", whole, total, min(total, contracts.SearchKindDepth), target)
			}
			if world.hidden != 0 && !slices.Equal(whole.rows, hidden[:searchMaxLimit]) {
				t.Errorf("at a past time the reader of every project reads %v, want the highest-ranked comments %v (%s)", whole.rows, hidden[:searchMaxLimit], target)
			}
		}
		without := hiddenRowsAnswerOf(t, unlistedPerson, dispatchRequest(t, withoutHandler, http.MethodGet, target, nil, unlistedPerson))
		with := hiddenRowsAnswerOf(t, unlistedPerson, dispatchRequest(t, withHandler, http.MethodGet, target, nil, unlistedPerson))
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
		seedExec(t, w.database, "the issues of "+project, `
			insert into issues (key, project_key, number, title, created_by, rank)
			select $1 || '-' || n, $1, n, $2 || ' ' || n, '{"kind":"user","id":"alice"}', lpad(n::text, 8, '0')
			  from generate_series($3::int, $4::int) n`, project, title, from, from+count-1)
	}
	seedIssues(brokerTestProject, "Harbor and lantern log", 100, readable)
	seedIssues(privateTestProject, "Harbor lantern harbor lantern harbor lantern", 100, crowd)
	titles := func(login string) []string {
		t.Helper()
		viewer, err := access.Resolve(t.Context(), w.database.Pool, model.BrowserActor(login))
		if err != nil {
			t.Fatalf("resolve what %s reads: %v", login, err)
		}
		return idsListed(builtinReadAnswered(t, w.database, searchParameters{text: hiddenRowsQuery, limit: searchDefaultLimit,
			who: model.Actor{Kind: "user", ID: login}, viewer: viewer}), searchListTitle, "issue")
	}
	got := titles(unlistedPerson)
	if len(got) != readable || slices.ContainsFunc(got, func(key string) bool { return !strings.HasPrefix(key, brokerTestProject+"-") }) {
		t.Errorf("the title list of a reader of one project holds %v, want each of the %d readable issues and no other", got, readable)
	}
	if crowded := titles(brokerTestPerson); len(crowded) != contracts.SearchKindDepth ||
		slices.ContainsFunc(crowded, func(key string) bool { return !strings.HasPrefix(key, privateTestProject+"-") }) {
		t.Errorf("the title list of a reader of every project holds %v, want %d of the crowd alone, which names both words more often", crowded, contracts.SearchKindDepth)
	}
}
