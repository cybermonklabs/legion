//go:build testhooks

package routes_test

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/access"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/graph"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/ownhistory"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest/facts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/texttrees"
)

var replacedPersonNodeTies = `
	with authored as (
		select current.from_kind, current.from_id, '` + graphstore.TupleAuthoredBy + `'::text as relation
		from (
			` + graphstore.CurrentTupleRead(`t.from_kind, t.from_id`, `t.from_kind, t.from_id, t.asserted`,
	`t.to_kind = '`+graphstore.KindPerson+`' and t.to_id = $1
			  and t.kind = '`+graphstore.TupleAuthoredBy+`'`) + `
		) current
		where current.asserted
	), aliases as (
		select current.session
		from (
			` + graphstore.CurrentTupleRead(`t.from_id`, `t.from_id as session, t.asserted`,
	`t.to_kind = '`+graphstore.KindPerson+`' and t.to_id = $1
			  and t.kind = '`+graphstore.TupleAliasOf+`' and t.from_kind = '`+graphstore.KindSession+`'`) + `
		) current
		where current.asserted
	), received as (
		select current.from_kind, current.from_id, '` + graphstore.TupleDeliveredTo + `'::text as relation
		from (
			` + graphstore.CurrentTupleRead(`t.from_kind, t.from_id, t.to_id`, `t.from_kind, t.from_id, t.asserted`,
	`t.to_kind = '`+graphstore.KindSession+`' and t.to_id in (select session from aliases)
			  and t.kind = '`+graphstore.TupleDeliveredTo+`'`) + `
		) current
		where current.asserted
	)`

const replacedPersonNodeNotGone = refs.StoredState + ` is distinct from '` + graphstore.StateGone + `'`

var replacedTieStoredJoin, _ = refs.StoredNodeJoin("tie.from_kind", "tie.from_id")

var replacedPersonPageShownQuery = replacedPersonNodeTies + `
	select exists (
		select 1 from graph_nodes
		where kind = '` + graphstore.KindPerson + `' and id = $1 and state <> '` + graphstore.StateGone + `'
		  and ` + refs.VisibleRow("graph_nodes", "$2") + `
	) and exists (
		select 1 from (select from_kind, from_id from authored union all select from_kind, from_id from received) tie
		` + replacedTieStoredJoin + `
		where ` + refs.VisibleNode("tie.from_kind", "tie.from_id", "$2") + `
		  and ` + replacedPersonNodeNotGone + `
	)`

var replacedPersonNodeKinds = append([]string{graphstore.KindComment, graphstore.KindInteraction}, refs.StandingKinds()...)

var replacedCommentsStored, replacedCommentStoredColumns, replacedCommentSeen = refs.StoredCommentsForTest("h.from_id",
	`array(select from_id from related where from_kind = '`+graphstore.KindComment+`')`, "$2")

func replacedPersonNodesShowing(hides bool) string {
	body, commentSight, nodeSight, issueSight := "c.body", "", "", ""
	if hides {
		body = refs.StatusCommentBodySQL("c.body", "c.author", "$6")
		commentSight = " and " + access.ItemClause("c", "$6")
		nodeSight = " and " + access.StoreNodeClause("n", "$6")
		issueSight = " and " + access.IssueProjectClause("stored.issue_key", "$6")
	}
	return replacedPersonNodeTies + `, related as (
		select from_kind, from_id, array_agg(distinct relation order by relation) as relations
		from (select * from authored union all select * from received) ties
		where ` + graphstore.AddressKindSQL("from_kind", "from_id") + ` in (` + store.QuoteLiterals(replacedPersonNodeKinds) + `)
		group by from_kind, from_id
	), ` + replacedCommentsStored + `, items as (
		select * from (
			select h.from_kind, h.from_id, h.relations, c.created_at, h.from_kind, ` + replacedCommentStoredColumns + `, null::text,
			       coalesce(i.project_key, a.project_key)
			from related h
			join comments c on h.from_kind = '` + graphstore.KindComment + `' and h.from_id = c.id::text
			left join issues i on i.key = c.issue_key
			left join artifacts a on a.id = c.artifact_id
			where (i.key is not null or a.id is not null)
			  and ` + replacedCommentSeen + commentSight + `
		) comment (kind, id, relations, created_at, stored_kind, stored_state, stored_visibility, issue_key, project)
		where comment.stored_state is distinct from '` + graphstore.StateGone + `'
		union all
		select * from (
			select ` + graphstore.AddressKindSQL("n.kind", "n.id") + ` as kind, n.id, h.relations, n.made_at, n.kind as stored_kind,
			       ` + refs.StoredRowOf("n") + `,
			       case when n.kind <> '` + graphstore.KindInteraction + `' then ` + refs.StandingIssueSQL("n.kind", "n.id", "$6") + ` end as issue_key,
			       n.project_key
			from related h
			join graph_nodes n on n.kind = h.from_kind and n.id = h.from_id
			where h.from_kind <> '` + graphstore.KindComment + `' and n.state <> '` + graphstore.StateGone + `'
			  and ` + refs.VisibleRow("n", "$2") + nodeSight + `
			offset 0
		) stored
		where stored.kind = '` + graphstore.KindInteraction + `' or (stored.issue_key is not null` + issueSight + `)
	)
	select page.total, page.kind, page.id, page.relations,
	       coalesce(case page.kind
	         when '` + graphstore.KindComment + `' then comment.body
	         when '` + graphstore.KindInteraction + `' then stored.attributes->>'` + graphstore.AttributeWords + `'
	         else ` + refs.StandingTextSQL("stored", "$2") + `
	       end, ''),
	       page.created_at,
	       case
	         when page.kind <> '` + graphstore.KindComment + `' then coalesce('/issues/' || page.issue_key, '')
	         when comment.issue_key is not null then '/issues/' || comment.issue_key || '/comments/' || page.id
	         else '/projects/' || comment.project_key || '/documents/' || comment.slug || '?comment=' || page.id
	       end,
	       page.stored_state, page.stored_visibility, comment.edited_at, comment.deleted_at, comment.deleted_by,
	       ` + refs.ScopeColumnByKind("page.kind", store.CastableUUID("page.id"), "$2") + `
	from (
		select count(*) over () as total, items.*
		from items
		where cardinality($5::text[]) = 0 or project = any($5::text[])
		order by created_at desc, kind, id desc
		limit $3 offset $4
	) page
	left join lateral (
		select ` + body + ` as body, c.issue_key, c.edited_at, c.deleted_at, c.deleted_by, owner.project_key, owner.slug
		from comments c
		left join artifacts owner on owner.id = c.artifact_id
		where page.kind = '` + graphstore.KindComment + `' and c.id::text = page.id
		limit 1
	) comment on true
	left join lateral (
		select n.kind, n.id, n.attributes from graph_nodes n
		where page.kind <> '` + graphstore.KindComment + `' and n.kind = page.stored_kind and n.id = page.id
		limit 1
	) stored on true
	order by page.created_at desc, page.kind, page.id desc`
}

func replacedReadPersonNodes(s *api.ServerForTest, ctx context.Context, caller, credential model.Actor, rawLogin string, projects []string, limit, offset int) (graph.PersonNodesForTest, bool, error) {
	login := model.CanonicalLogin(rawLogin)
	reader, err := api.ServerGraphReaderForTest(s, ctx, credential)
	if err != nil {
		return graph.PersonNodesForTest{}, false, err
	}
	viewer, err := refs.ViewerArg(reader)
	if err != nil {
		return graph.PersonNodesForTest{}, false, err
	}
	seen := refs.VisibilityArg(credential)
	response := graph.PersonNodesForTest{Person: login, Rows: []graph.PersonNodeForTest{}, Limit: limit, Offset: offset}
	var shown bool
	if err := api.ServerDepsForTest(s).Store.Pool.QueryRow(ctx, replacedPersonPageShownQuery, login, seen).Scan(&shown); err != nil {
		return graph.PersonNodesForTest{}, false, err
	}
	if !shown {
		return response, login == caller.ID, nil
	}
	query := replacedPersonNodesShowing(!access.SeesEveryRow(*reader.Viewer))
	rows, err := api.ServerDepsForTest(s).Store.Pool.Query(ctx, query, login, seen, limit, offset, projects, viewer)
	if err != nil {
		return graph.PersonNodesForTest{}, false, err
	}
	response.Rows, err = pgx.CollectRows(rows, func(scanned pgx.CollectableRow) (graph.PersonNodeForTest, error) {
		var row graph.PersonNodeForTest
		var body string
		var stored refs.StoredNode
		var deletedAt *time.Time
		var deletedBy []byte
		var scope *string
		if err := scanned.Scan(&response.Total, &row.Kind, &row.ID, &row.Relations, &body, &row.CreatedAt, &row.Href,
			&stored.State, &stored.Visibility, &row.EditedAt, &deletedAt, &deletedBy, &scope); err != nil {
			return graph.PersonNodeForTest{}, err
		}
		row.State, row.Visibility = refs.StoredStateAndVisibility(stored)
		row.Title, row.TitlePiece = refs.FirstLineWithin(body, api.ServerDepsForTest(s).Origins, graph.PersonNodeTitleRunesForTest)
		row.CreatedAt = row.CreatedAt.UTC()
		if row.EditedAt != nil {
			row.EditedAt = new(row.EditedAt.UTC())
		}
		if row.Kind == graphstore.KindComment {
			row.NamedDocument = model.NamedDocumentOf(model.ScopeNamed(scope))
		}
		var err error
		if row.DeletedAt, row.DeletedBy, err = model.DeletedPostMark(deletedAt, deletedBy); row.DeletedBy != nil {
			row.DeletedBy = new(core.VisibleActor(ctx, "", *row.DeletedBy))
		}
		return row, err
	})
	return response, true, err
}

func replacedPersonNodesHandler(t *testing.T, served *api.ServerForTest) http.Handler {
	t.Helper()
	answer := func(w http.ResponseWriter, r *http.Request, login string, projects []string, page core.PageQueryForTest, enveloped bool) {
		credential, _, ok := api.ServerAdmittedCallerForTest(served, w, r)
		if !ok {
			return
		}
		caller, ok := api.ServerActingPersonForTest(served, w, r)
		if !ok {
			return
		}
		read, shown, err := replacedReadPersonNodes(served, r.Context(), caller, credential, login, projects, page.Limit, page.Offset)
		if err != nil {
			api.ServerWriteHandlerErrorForTest(served, w, r, err)
			return
		}
		if !shown && !enveloped {
			core.WriteErrorForTest(w, r, apicode.NotFound, "not found")
			return
		}
		graph.PersonNodeTitleTreesForTest(read.Rows, texttrees.Wanted(r))
		if enveloped {
			core.WriteJSON(w, http.StatusOK, core.NewPageForTest(read.Rows, read.Total, page))
			return
		}
		core.WriteJSON(w, http.StatusOK, read)
	}
	handlers := map[string]http.HandlerFunc{
		"/api/v1/people/{login}/nodes": func(w http.ResponseWriter, r *http.Request) {
			limit, offset, err := ownhistory.Page(r)
			if err != nil {
				api.ServerWriteHandlerErrorForTest(served, w, r, err)
				return
			}
			answer(w, r, r.PathValue("login"), []string{}, core.PageQueryForTest{Limit: limit, Offset: offset}, false)
		},
		"/api/v2/nodes": func(w http.ResponseWriter, r *http.Request) {
			query := core.V2QueryForTest[graph.PersonNodesV2QueryForTest](r)
			answer(w, r, *query.Person, append([]string{}, query.Project...), graph.PersonNodesV2QueryPageQueryForTest(&query), true)
		},
	}
	mux := http.NewServeMux()
	for _, route := range api.ServerRoutesForTest(served) {
		if handler, replaced := handlers[route.Pattern]; replaced && route.Method == http.MethodGet {
			route.Handler = handler
			mux.Handle(route.Method+" "+route.Pattern, api.ServerRouteHandlerForTest(served, route))
			delete(handlers, route.Pattern)
		}
	}
	if len(handlers) != 0 {
		t.Fatalf("the server mounts none of %v", handlers)
	}
	return mux
}

const (
	replacedOpenProject   = "OPEN"
	replacedHiddenProject = "HIDE"
	replacedComments      = 200
	replacedAuthored      = 150
)

func seedReplacedPersonNodes(t *testing.T, handler http.Handler, database *store.Store) string {
	t.Helper()
	open := apitest.CreateInteractionIssue(t, handler, replacedOpenProject, "The issue every reader sees", "# Spec\n\nA passage.\n")
	hidden := apitest.CreateInteractionIssue(t, handler, replacedHiddenProject, "The issue of a private project", "# Spec\n\nA passage.\n")
	openDocument := testserver.CreateProjectDocument(t, handler, replacedOpenProject, "Charter", "# Charter\n\nA passage.\n")
	hiddenDocument := testserver.CreateProjectDocument(t, handler, replacedHiddenProject, "Charter", "# Charter\n\nA passage.\n")
	names := strings.NewReplacer(
		"@open_issue", "'"+open.Key+"'", "@hidden_issue", "'"+hidden.Key+"'",
		"@open_spec", "'"+open.PrimaryArtifactID+"'",
		"@open_document", "'"+openDocument.ID+"'", "@hidden_document", "'"+hiddenDocument.ID+"'",
		"@alice", `'{"kind":"user","id":"alice"}'::jsonb`, "@bob", `'{"kind":"user","id":"bob"}'::jsonb`,
		"@erin", `'{"kind":"user","id":"erin"}'::jsonb`,
		"@base", `'2026-11-01T00:00:00Z'::timestamptz`,
		"@comments", fmt.Sprintf("generate_series(1, %d) n", replacedComments), "@authored", fmt.Sprint(replacedAuthored),
	)
	tuples := `insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted) `
	nodes := `insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event, project_key) `
	comment := `md5('replaced-comment-' || n)::uuid`
	standing := func(kind string) string { return `md5('replaced-` + kind + `-' || n)::uuid::text` }
	finding := `'lens/' || ` + standing("lens") + ` || '#f' || n`
	visibility := `case when n in (7, 8) then 'author' else 'project' end`
	state := `case n when 4 then 'gone' when 5 then 'proposed' else 'live' end`
	author := `case n when 8 then @alice else @bob end`
	facts.LetRowsDiffer(t, database.Pool)
	for _, step := range []struct{ what, statement string }{
		{"the readers", `insert into people (email, member_kind) values ('alice', 'full'), ('bob', 'full'), ('carol', 'full')
			on conflict (email) do update set member_kind = excluded.member_kind`},
		{"the persons", nodes + `
			select 'person', login, 'person', 'project', 'live', '{}', @base, @alice, 0, null from unnest(array['bob', 'dave', 'erin', 'frank']) login
			on conflict (kind, id) do nothing`},
		{"the comments", `
			insert into comments (id, issue_key, artifact_id, author, body, created_at, edited_at, deleted_at, deleted_by)
			select ` + comment + `, case n % 4 when 0 then @open_issue when 1 then @hidden_issue end,
				case n % 4 when 2 then @open_document::uuid when 3 then @hidden_document::uuid end,
				case when n <= @authored then @bob else @alice end,
				case when n % 11 = 0 then ''
				     when n % 5 = 0 then repeat('A long first line of remark ' || n || ', ', 20)
				     when n % 5 = 1 then chr(65279) || 'Remark ' || n || ' behind a byte order mark'
				     when n % 5 = 2 then E'\n\nRemark ' || n || ' on ' || @open_issue || E' and #1\nA second line.'
				     else 'Remark ' || n end,
				@base + n / 3 * interval '1 minute',
				case when n % 7 = 0 then @base + n * interval '1 hour' end,
				case when n % 11 = 0 then @base + n * interval '1 day' end,
				case when n % 11 = 0 then @bob end
			from @comments`},
		{"the comments' nodes, some of them in no row", nodes + `
			select 'comment', (` + comment + `)::text, 'comment', case when n % 9 = 0 or n % 19 = 0 then 'author' else 'project' end,
				case when n % 13 = 0 then 'gone' when n % 17 = 0 then 'proposed' else 'live' end, '{}', @base,
				case when n % 19 = 0 then @alice else @bob end, 0, null
			from @comments where n % 23 <> 0`},
		{"who wrote the comments", tuples + `
			select 'comment', (` + comment + `)::text, 'authored_by', 'person', case when n <= @authored then 'bob' else 'alice' end, @base, @bob, 0, true
			from @comments`},
		{"some taken back", tuples + `
			select 'comment', (` + comment + `)::text, 'authored_by', 'person', 'bob', @base, @bob, 0, false from @comments where n <= @authored and n % 29 = 0`},
		{"some stated again", tuples + `
			select 'comment', (` + comment + `)::text, 'authored_by', 'person', 'bob', @base, @bob, 0, true from @comments where n <= @authored and n % 58 = 0`},
		{"comments the store names and no row holds", tuples + `
			select 'comment', id, 'authored_by', 'person', 'bob', @base, @bob, 0, true
			from unnest(array['00000000-0000-4000-8000-000000000001', 'no-uuid']) id`},
		{"the sessions", tuples + `
			select 'session', session, 'alias_of', 'person', login, @base, @bob, 0, true
			from (values ('replaced-one', 'bob'), ('replaced-two', 'bob'), ('replaced-former', 'bob'), ('replaced-back', 'bob'), ('replaced-moved', 'bob'),
				('replaced-other', 'alice'), ('replaced-franks', 'frank')) held (session, login)`},
		{"the owners of the sessions", `insert into session_owners (session_id, login)
			select distinct from_id, to_id from graph_tuples where kind = 'alias_of' and from_id like 'replaced-%'`},
		{"the same tie, stated by each write of a session", tuples + `
			select 'session', session, 'alias_of', 'person', 'bob', @base, @bob, 0, true
			from unnest(array['replaced-one', 'replaced-former']) session, generate_series(1, 40)`},
		{"the sessions that are the person's no more", tuples + `
			select 'session', session, 'alias_of', 'person', 'bob', @base, @bob, 0, false from unnest(array['replaced-former', 'replaced-back']) session`},
		{"one that is the person's again", tuples + `values ('session', 'replaced-back', 'alias_of', 'person', 'bob', @base, @bob, 0, true)`},
		{"one that proved another person since", tuples + `values ('session', 'replaced-moved', 'alias_of', 'person', 'alice', @base, @alice, 0, true)`},
		{"the owner row of a session that states no tie", `insert into session_owners (session_id, login) values ('replaced-silent', 'bob')`},
		{"the deliveries", tuples + `
			select 'comment', (` + comment + `)::text, 'delivered_to', 'session', session, @base, @bob, 0, true
			from @comments cross join (values ('replaced-one', 3, 0), ('replaced-two', 6, 0), ('replaced-former', 3, 1), ('replaced-back', 27, 1),
				('replaced-silent', 27, 2), ('replaced-moved', 27, 4), ('replaced-other', 3, 2), ('replaced-franks', 40, 2)) reached (session, every, rest)
			where n % every = rest`},
		{"a delivery taken back", tuples + `
			select 'comment', (` + comment + `)::text, 'delivered_to', 'session', 'replaced-one', @base, @bob, 0, false from @comments where n % 31 = 0`},
		{"a check's result that the private project recorded", `
			insert into check_results (id, issue_key, check_issue_key, check_artifact_id, check_block_id, check_version, check_sha256, role, commit_sha, verdict, actor)
			values (md5('replaced-result')::uuid, @hidden_issue, @open_issue, @open_spec, 'check', 1, 'sha', 'tester', repeat('a', 40), 'pass', @alice)`},
		{"the lenses", nodes + `
			select 'lens', ` + standing("lens") + `, 'lens', ` + visibility + `, ` + state + `, jsonb_strip_nulls(jsonb_build_object(
					'verdict', case when n % 2 = 1 then 'Verdict ' || n end,
					'artifact_id', case n when 2 then @open_spec when 6 then @hidden_document end)),
				@base + n * interval '5 minutes', ` + author + `, 0, case when n % 4 = 1 then '` + replacedHiddenProject + `' else '` + replacedOpenProject + `' end
			from generate_series(1, 8) n`},
		{"the lenses' kind", tuples + `
			select 'lens', ` + standing("lens") + `, 'has_kind', 'lens_kind', 'trade-off', @base, @bob, 0, true from generate_series(1, 8) n`},
		{"where the lenses stand", tuples + `
			select 'lens', ` + standing("lens") + `, 'part_of', case n % 4 when 2 then 'block' when 3 then 'result' else 'issue' end,
				case n % 4 when 0 then @open_issue when 1 then @hidden_issue
					when 2 then (select ref_key || '#b1' from artifacts where id = @open_spec::uuid) else md5('replaced-result')::uuid::text end, @base, @bob, 0, true
			from generate_series(1, 8) n`},
		{"the findings, risks and constraints", nodes + `
			select 'block', ` + finding + `, 'finding', ` + visibility + `, ` + state + `, '{}', @base + n * interval '5 minutes', ` + author + `, 0, '` + replacedOpenProject + `'
			from generate_series(1, 8) n
			union all
			select 'risk', ` + standing("risk") + `, 'risk', ` + visibility + `, ` + state + `, jsonb_build_object('heading', 'Risk ' || n), @base + n * interval '6 minutes', ` + author + `, 0, '` + replacedHiddenProject + `'
			from generate_series(1, 8) n
			union all
			select 'constraint', ` + standing("constraint") + `, 'constraint', ` + visibility + `, ` + state + `, jsonb_build_object('standard', 'Standard ' || n), @base + n * interval '6 minutes', ` + author + `, 0, '` + replacedOpenProject + `'
			from generate_series(1, 8) n`},
		{"where they stand", tuples + `
			select 'block', ` + finding + `, 'part_of', 'lens', ` + standing("lens") + `, @base, @bob, 0, true from generate_series(1, 8) n
			union all
			select 'risk', ` + standing("risk") + `, 'part_of', 'lens', ` + standing("lens") + `, @base, @bob, 0, true from generate_series(1, 8) n
			union all
			select 'constraint', ` + standing("constraint") + `, 'part_of', 'issue', @open_issue, @base, @bob, 0, true from generate_series(1, 7) n`},
		{"the findings' text", tuples + `
			select 'block', ` + finding + `, 'text', 'value', 'Finding ' || n, @base, @bob, 0, true from generate_series(1, 8) n`},
		{"the interactions", nodes + `
			select 'interaction', ` + standing("interaction") + `, 'interaction', ` + visibility + `, ` + state + `,
				case when n < 10 then jsonb_build_object('words', 'Question ' || n || E'\nA second line.') when n = 10 then jsonb_build_object('source', 'going_runs', 'words', 'A run') else '{}' end,
				@base + n * interval '4 minutes', ` + author + `, 0, case n % 3 when 0 then '` + replacedOpenProject + `' when 1 then '` + replacedHiddenProject + `' end
			from generate_series(1, 12) n`},
		{"who wrote what stands and what was asked", tuples + `
			select held.kind, held.id, 'authored_by', 'person', 'bob', @base, @bob, 0, true
			from graph_nodes held
			where held.kind in ('lens', 'risk', 'constraint', 'interaction') and held.id in (
				select md5('replaced-' || kind || '-' || n)::uuid::text from unnest(array['lens', 'risk', 'constraint', 'interaction']) kind, generate_series(1, 12) n)
			union all
			select 'block', ` + finding + `, 'authored_by', 'person', 'bob', @base, @bob, 0, true from generate_series(1, 8) n`},
		{"the risks that reached the person", tuples + `
			select 'risk', ` + standing("risk") + `, 'delivered_to', 'session', 'replaced-two', @base, @bob, 0, true from generate_series(1, 8, 2) n`},
		{"nodes of the kinds the list never shows", nodes + `
			select kind, 'replaced-' || kind || '-' || n, kind, 'project', ` + state + `, '{}', @base, @bob, 0, '` + replacedOpenProject + `'
			from unnest(array['ask', 'message', 'issue', 'artifact', 'block', 'session']) kind, generate_series(1, 6) n`},
		{"who wrote and received them", tuples + `
			select kind, 'replaced-' || kind || '-' || n, relation, to_kind, to_id, @base, @bob, 0, true
			from unnest(array['ask', 'message', 'issue', 'artifact', 'block', 'session']) kind, generate_series(1, 6) n,
				(values ('authored_by', 'person', 'bob'), ('authored_by', 'person', 'dave'), ('delivered_to', 'session', 'replaced-one')) tie (relation, to_kind, to_id)`},
		{"a comment that its author keeps", `
			insert into comments (id, issue_key, author, body, created_at) values (md5('replaced-kept')::uuid, @open_issue, @erin, 'A remark erin keeps.', @base)`},
		{"its node", nodes + `values ('comment', md5('replaced-kept')::uuid::text, 'comment', 'author', 'live', '{}', @base, @erin, 0, null)`},
		{"who wrote it", tuples + `values ('comment', md5('replaced-kept')::uuid::text, 'authored_by', 'person', 'erin', @base, @erin, 0, true)`},
	} {
		apitest.SeedExec(t, database, step.what, names.Replace(step.statement))
	}
	return open.Key
}

func personNodesDifference(got, want string) string {
	at := 0
	for at < min(len(got), len(want)) && got[at] == want[at] {
		at++
	}
	around := func(body string) string { return body[max(0, min(at, len(body))-80):min(len(body), at+240)] }
	return fmt.Sprintf("at byte %d answers\n…%s…\nwhere the replaced statement answers\n…%s…", at, around(got), around(want))
}

func TestThePersonNodesAnswerAsTheStatementTheyReplaced(t *testing.T) {
	t.Parallel()
	rig := &testserver.IdentityRig{BrokerTokenRig: *testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{EnvoyURL: testserver.NewIdentityListener(t)})}
	issue := seedReplacedPersonNodes(t, rig.Handler, rig.Database)
	replaced := replacedPersonNodesHandler(t, rig.Served)
	same := func(reader, target string, trees bool) *httptest.ResponseRecorder {
		t.Helper()
		send := func(to http.Handler) *httptest.ResponseRecorder {
			request := apitest.NewDispatchRequest(t, http.MethodGet, target, nil, reader)
			if trees {
				request.Header.Set(texttrees.Header, "1")
			}
			response := httptest.NewRecorder()
			to.ServeHTTP(response, request)
			return response
		}
		got, want := send(rig.Handler), send(replaced)
		if got.Code != want.Code || got.Body.String() != want.Body.String() {
			t.Errorf("GET %s as %s (trees %t): status=%d, want %d; %s", target, reader, trees, got.Code, want.Code,
				personNodesDifference(got.Body.String(), want.Body.String()))
		}
		return want
	}

	seen := map[string]bool{}
	compare := func(readers, persons []string, pages bool) map[string]int {
		t.Helper()
		totals := map[string]int{}
		for _, reader := range readers {
			for _, person := range persons {
				lists := []string{"/api/v1/people/" + person + "/nodes?", "/api/v2/nodes?person=" + person + "&"}
				if person == "bob" && pages {
					for _, projects := range []string{"project=" + replacedOpenProject, "project=" + replacedHiddenProject,
						"project=" + replacedOpenProject + "&project=" + replacedHiddenProject, "project=NONE"} {
						lists = append(lists, lists[1]+projects+"&")
					}
				}
				for _, list := range lists {
					whole := same(reader, list+"limit=200", false)
					if whole.Code != http.StatusOK {
						seen[fmt.Sprintf("%s reads %s: %d", reader, person, whole.Code)] = true
						continue
					}
					read := apitest.DecodeBody[struct {
						graph.PersonNodesForTest
						Items []graph.PersonNodeForTest `json:"items"`
					}](t, whole)
					rows := slices.Concat(read.Rows, read.Items)
					if len(rows) != read.Total {
						t.Fatalf("GET %slimit=200 as %s holds %d rows of %d, so the comparison leaves rows out", list, reader, len(rows), read.Total)
					}
					totals[reader+" "+list] = read.Total
					for _, row := range rows {
						seen["kind "+row.Kind], seen["state "+row.State], seen["visibility "+row.Visibility] = true, true, true
						seen["relations "+strings.Join(row.Relations, " ")] = true
						seen["on a document"] = seen["on a document"] || strings.HasPrefix(row.Href, "/projects/")
						seen["on an issue"] = seen["on an issue"] || strings.HasPrefix(row.Href, "/issues/") && row.Kind == graphstore.KindComment
						seen["edited"], seen["deleted"] = seen["edited"] || row.EditedAt != nil, seen["deleted"] || row.DeletedBy != nil
					}
					if !pages {
						continue
					}
					same(reader, list+"limit=200", true)
					for _, offset := range slices.Compact([]int{0, max(read.Total-1, 0), read.Total, read.Total + 1}) {
						same(reader, fmt.Sprintf("%slimit=20&offset=%d", list, offset), false)
					}
				}
			}
		}
		if pages {
			for _, list := range []string{"/api/v1/people/bob/nodes?", "/api/v2/nodes?person=bob&"} {
				if last := same("carol", fmt.Sprintf("%slimit=20&offset=%d", list, math.MaxInt), false); last.Code != http.StatusOK {
					t.Errorf("GET %s at the largest offset: status=%d, want an empty page", list, last.Code)
				}
			}
		}
		return totals
	}
	const bobs, daves, franks = " /api/v1/people/bob/nodes?", " /api/v1/people/dave/nodes?", " /api/v1/people/frank/nodes?"
	readers, everyone := []string{"alice", "carol", "bob"}, []string{"bob", "dave", "erin", "frank", "nobody-at-all"}

	public := compare(readers, everyone, true)
	apitest.SeedExec(t, rig.Database, "a private project", `update projects set owner = 'alice', visibility = 'private' where key = $1`, replacedHiddenProject)
	private := compare(readers, everyone, true)
	if public["alice"+bobs] <= 20 || private["alice"+bobs] != public["alice"+bobs] || private["carol"+bobs] >= public["carol"+bobs] {
		t.Errorf("alice and carol read %d and %d of bob's nodes while no project is private, and %d and %d once carol may not see %s; want more than one page, and fewer afterwards for carol alone",
			public["alice"+bobs], public["carol"+bobs], private["alice"+bobs], private["carol"+bobs], replacedHiddenProject)
	}
	if private["bob"+bobs] <= private["carol"+bobs] {
		t.Errorf("bob reads %d of his own nodes and carol %d, want more for him: he alone sees the ones he keeps to himself", private["bob"+bobs], private["carol"+bobs])
	}
	for _, reader := range readers {
		if total, shown := private[reader+daves]; !shown || total != 0 {
			t.Errorf("%s reads %d of dave's nodes (page shown: %t), want his page with no row: each of his nodes is of a kind the list never shows", reader, total, shown)
		}
		if private[reader+franks] == 0 {
			t.Errorf("%s reads none of frank's nodes, want the ones that reached his session, though he wrote none", reader)
		}
	}

	comments := "/api/v1/issues/" + issue + "/comments"
	deliver := func(what string) {
		t.Helper()
		sent := apitest.DecodeMentionedComment(t, apitest.DispatchRequest(t, rig.Handler, http.MethodPost, comments,
			map[string]any{"body": what, "mentions": []map[string]any{{"target": "session:" + apitest.BrokerTestSession}}}, "alice"))
		testserver.RelaySeededIntents(t, testserver.DirectServer(rig.Deps), rig.Database, sent.ID)
		testserver.SettledCommentDeliveries(t, rig.Database, sent.ID)
		rig.Publish(t, issue)
		if reached := rig.CurrentOut(t, graphstore.KindComment, sent.ID, graphstore.TupleDeliveredTo); len(reached) != 1 || reached[0].ToID != apitest.BrokerTestSession {
			t.Fatalf("%s: the store records the deliveries %+v, want one to the session", what, reached)
		}
	}
	deliver("Delivered to a session that has proved no person")
	caller := testserver.NewBrokerCaller(t)
	const token = "a-token-proving-bobs-session"
	proof := apitest.LiveNamedToken(caller.Jkt)
	proof.Person, proof.Projects = "bob", []string{replacedOpenProject}
	rig.Broker.Says(token, proof)

	before := compare(readers, []string{"bob"}, false)
	for _, write := range []struct {
		what string
		make func()
	}{
		{"the first write of a session that holds a delivery", func() {
			rig.Created(t, "the session's comment", rig.Serve(caller.Presenting(t, http.MethodPost, comments, token, map[string]any{"body": "Written by bob's session"})))
		}},
		{"a delivery to a session of the person", func() { deliver("Delivered to bob's session") }},
		{"a node that the person writes", func() {
			rig.Created(t, "bob's comment", apitest.DispatchRequest(t, rig.Handler, http.MethodPost, comments, map[string]any{"body": "Written by bob"}, "bob"))
		}},
	} {
		write.make()
		after := compare(readers, []string{"bob"}, false)
		for _, reader := range readers {
			if after[reader+bobs] <= before[reader+bobs] {
				t.Errorf("%s reads %d of bob's nodes after %s, as before it (%d), so the comparison does not cover that write",
					reader, after[reader+bobs], write.what, before[reader+bobs])
			}
		}
		before = after
	}

	for _, want := range []string{
		"kind " + graphstore.KindComment, "kind " + graphstore.KindInteraction, "kind " + graphstore.KindLens, "kind " + graphstore.KindLensBlock,
		"kind " + graphstore.KindRisk, "kind " + graphstore.KindConstraint, "state " + graphstore.StateLive, "state " + graphstore.StateProposed,
		"visibility " + graphstore.VisibilityProject, "visibility " + graphstore.VisibilityAuthor,
		"relations authored_by", "relations delivered_to", "relations authored_by delivered_to",
		"on a document", "on an issue", "edited", "deleted",
		"alice reads erin: 404", "alice reads nobody-at-all: 404",
	} {
		if !seen[want] {
			t.Errorf("the generated database shows no case %q, so the comparison does not cover it: %v", want, seen)
		}
	}
}
