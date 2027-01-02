//go:build testhooks

package requests_test

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/graph"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/ownhistory"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/facts"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

var replacedPersonNodeProof = `t.to_kind = '` + graphstore.KindPerson + `' and t.to_id = $1
			  and t.kind = '` + graphstore.TupleAliasOf + `' and t.from_kind = '` + graphstore.KindSession + `'`

var replacedPersonNodeTies = `
	with recursive sessions(session, asserted) as (
		(select t.from_id, t.asserted from graph_tuples t
		where ` + replacedPersonNodeProof + `
		order by t.from_id, t.seq desc limit 1)
		union all
		select later.from_id, later.asserted from sessions cross join lateral (
			select t.from_id, t.asserted from graph_tuples t
			where ` + replacedPersonNodeProof + ` and t.from_id > sessions.session
			order by t.from_id, t.seq desc limit 1
		) later
	), ties as (
		select from_kind, from_id, '` + graphstore.TupleAuthoredBy + `'::text as relation from (
			` + graphstore.CurrentTupleRead(`t.from_kind, t.from_id`, `t.from_kind, t.from_id, t.asserted`,
	`t.to_kind = '`+graphstore.KindPerson+`' and t.to_id = $1 and t.kind = '`+graphstore.TupleAuthoredBy+`'`) + `
		) current where asserted
		union all
		select from_kind, from_id, '` + graphstore.TupleDeliveredTo + `' from (
			` + graphstore.CurrentTupleRead(`t.to_id, t.from_kind, t.from_id`, `t.from_kind, t.from_id, t.asserted`,
	`t.to_kind = '`+graphstore.KindSession+`' and t.kind = '`+graphstore.TupleDeliveredTo+`'
			  and t.to_id = any(array(select session from sessions where asserted))`) + `
		) current where asserted
	)`

const replacedPersonNodeNotGone = refs.StoredState + ` is distinct from '` + graphstore.StateGone + `'`

var replacedTieStoredJoin, _ = refs.StoredNodeJoin("tie.from_kind", "tie.from_id")

func replacedPersonPageShown(hides bool) string {
	sight := ""
	if hides {
		sight = `
		  and (case tie.from_kind
		    when '` + graphstore.KindComment + `'
		    then exists (select 1 from comments c where c.id = ` + store.CastableUUID("tie.from_id") + ` and ` + access.ItemClause("c", "$3") + `)
		    when '` + graphstore.KindMessage + `'
		    then exists (select 1 from messages m where m.id = ` + store.CastableUUID("tie.from_id") + ` and ` + access.MessageClause("m", "$3") + `)
		    else exists (select 1 from graph_nodes n where n.kind = tie.from_kind and n.id = tie.from_id
		      and ` + access.StoreNodeClause("n", "$3") + `
		      and (` + graphstore.AddressKindSQL("n.kind", "n.id") + ` not in (` + store.QuoteLiterals(refs.StandingKinds()) + `)
		        or ` + access.IssueProjectClause(refs.StandingIssueSQL("n.kind", "n.id", "$3"), "$3") + `)) end)`
	}
	return replacedPersonNodeTies + `
	select exists (
		select 1 from graph_nodes
		where kind = '` + graphstore.KindPerson + `' and id = $1 and state <> '` + graphstore.StateGone + `'
		  and ` + refs.VisibleRow("graph_nodes", "$2") + `
	) and exists (
		select 1 from ties tie
		` + replacedTieStoredJoin + `
		where ` + refs.VisibleNode("tie.from_kind", "tie.from_id", "$2") + `
		  and ` + replacedPersonNodeNotGone + sight + `
	)`
}

var replacedPersonNodeKindsBesideComments = append([]string{graphstore.KindInteraction}, refs.StandingKinds()...)

const replacedInAskedProjects = `(cardinality($5::text[]) = 0 or %s = any($5::text[]))`

func replacedPersonNodesShowing(hides bool) string {
	body, commentSight, nodeSight, issueSight := "c.body", "", "", ""
	if hides {
		body = refs.StatusCommentBodySQL("c.body", "c.author", "$6")
		commentSight = " and " + access.ItemClause("c", "$6")
		nodeSight = " and " + access.StoreNodeClause("n", "$6")
		issueSight = " and " + access.IssueProjectClause("stored.issue_key", "$6")
	}
	return replacedPersonNodeTies + `, unlike as (
		select unlike_node.id, ` + refs.StoredRowOf("unlike_node") + `, ` + refs.VisibleRow("unlike_node", "$2") + ` as seen
		from graph_nodes unlike_node
		where unlike_node.kind = '` + graphstore.KindComment + `'
		  and (unlike_node.state <> '` + graphstore.StateLive + `' or unlike_node.visibility <> '` + graphstore.VisibilityProject + `')
	), written as (
		select c.id::text as id, c.created_at, c.issue_key, c.artifact_id
		from comments c
		where c.id = any(array(
			select tie.id from (
				select ` + store.CastableUUID("from_id") + ` as id, from_id from ties where from_kind = '` + graphstore.KindComment + `' offset 0
			) tie where tie.id::text = tie.from_id))
		  and c.id::text not in (select id from unlike where stored_state = '` + graphstore.StateGone + `' or seen is false)` + commentSight + `
	), others as (
		select * from (
			select ` + graphstore.AddressKindSQL("n.kind", "n.id") + ` as kind, n.id, h.relations, n.made_at as created_at, n.kind as stored_kind,
			       ` + refs.StoredRowOf("n") + `,
			       case when n.kind <> '` + graphstore.KindInteraction + `' then ` + refs.StandingIssueSQL("n.kind", "n.id", "$6") + ` end as issue_key,
			       n.project_key
			from (
				select from_kind, from_id, array_agg(distinct relation order by relation) as relations
				from ties
				where ` + graphstore.AddressKindSQL("from_kind", "from_id") + ` in (` + store.QuoteLiterals(replacedPersonNodeKindsBesideComments) + `)
				group by from_kind, from_id
			) h
			join graph_nodes n on n.kind = h.from_kind and n.id = h.from_id
			where n.state <> '` + graphstore.StateGone + `'
			  and ` + refs.VisibleRow("n", "$2") + nodeSight + `
			offset 0
		) stored
		where (stored.kind = '` + graphstore.KindInteraction + `' or (stored.issue_key is not null` + issueSight + `))
		  and ` + fmt.Sprintf(replacedInAskedProjects, `stored.project_key`) + `
	), places as (
		select place.issue_key, place.artifact_id, place.comments,
		       (i.key is not null or a.id is not null) and ` + fmt.Sprintf(replacedInAskedProjects, `coalesce(i.project_key, a.project_key)`) + ` as listed
		from (select issue_key, artifact_id, count(*) as comments from written group by issue_key, artifact_id) place
		left join issues i on i.key = place.issue_key
		left join artifacts a on a.id = place.artifact_id
	), chosen as (
		select * from (
			(select '` + graphstore.KindComment + `'::text as kind, id, null::text[] as relations, created_at, '` + graphstore.KindComment + `'::text as stored_kind,
			        null::text as stored_state, null::text as stored_visibility, null::text as issue_key
			from written
			where (coalesce(issue_key, ''), coalesce(artifact_id::text, '')) not in (
				select coalesce(issue_key, ''), coalesce(artifact_id::text, '') from places where listed is not true)
			order by created_at desc, id desc
			limit $3::bigint + least($4::bigint, 9223372036854775807 - $3::bigint))
			union all
			select kind, id, relations, created_at, stored_kind, stored_state, stored_visibility, issue_key from others
		) listed
		order by created_at desc, kind, id desc
		limit $3 offset $4
	), related as materialized (
		select from_id, array_agg(distinct relation order by relation) as relations
		from ties
		where case when from_kind = '` + graphstore.KindComment + `' then from_id in (select id from chosen where kind = '` + graphstore.KindComment + `') end
		group by from_id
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
		select (select count(*) from others) + (select coalesce(sum(comments), 0)::bigint from places where listed) as total,
		       chosen.kind, chosen.id, coalesce(chosen.relations, related.relations) as relations, chosen.created_at, chosen.stored_kind,
		       coalesce(chosen.stored_state, unlike.stored_state) as stored_state,
		       coalesce(chosen.stored_visibility, unlike.stored_visibility) as stored_visibility, chosen.issue_key
		from chosen
		left join related on chosen.kind = '` + graphstore.KindComment + `' and related.from_id = chosen.id
		left join unlike on chosen.kind = '` + graphstore.KindComment + `' and unlike.id = chosen.id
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
	hides, asked := !access.SeesEveryRow(*reader.Viewer), []any{login, seen}
	if hides {
		asked = append(asked, viewer)
	}
	var shown bool
	if err := api.ServerDepsForTest(s).Store.Pool.QueryRow(ctx, replacedPersonPageShown(hides), asked...).Scan(&shown); err != nil {
		return graph.PersonNodesForTest{}, false, err
	}
	if !shown {
		return response, login == caller.ID, nil
	}
	query := replacedPersonNodesShowing(hides)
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
	answer := func(w http.ResponseWriter, r *http.Request, login string, projects []string, limit, offset int) {
		credential, _, ok := api.ServerAdmittedCallerForTest(served, w, r)
		if !ok {
			return
		}
		caller, ok := api.ServerActingPersonForTest(served, w, r)
		if !ok {
			return
		}
		read, shown, err := replacedReadPersonNodes(served, r.Context(), caller, credential, login, projects, limit, offset)
		if err != nil {
			api.ServerWriteHandlerErrorForTest(served, w, r, err)
			return
		}
		if !shown {
			core.WriteErrorForTest(w, r, apicode.NotFound, "not found")
			return
		}
		graph.PersonNodeTitleTreesForTest(read.Rows, texttrees.Wanted(r))
		core.WriteJSON(w, http.StatusOK, read)
	}
	handlers := map[string]http.HandlerFunc{
		"/api/v1/people/{login}/nodes": func(w http.ResponseWriter, r *http.Request) {
			limit, offset, err := ownhistory.Page(r)
			if err != nil {
				api.ServerWriteHandlerErrorForTest(served, w, r, err)
				return
			}
			answer(w, r, r.PathValue("login"), append([]string{}, r.URL.Query()["project"]...), limit, offset)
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
			select 'person', login, 'person', 'project', 'live', '{}', @base, @alice, 0, null from unnest(array['alice', 'bob', 'dave', 'erin', 'frank', 'grace']) login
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
				@base + n / 3 * interval '40 minutes',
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
				@base + n * interval '5 hours', ` + author + `, 0, case when n % 4 = 1 then '` + replacedHiddenProject + `' else '` + replacedOpenProject + `' end
			from generate_series(1, 8) n`},
		{"the lenses' kind", tuples + `
			select 'lens', ` + standing("lens") + `, 'has_kind', 'lens_kind', 'trade-off', @base, @bob, 0, true from generate_series(1, 8) n`},
		{"where the lenses stand", tuples + `
			select 'lens', ` + standing("lens") + `, 'part_of', case n % 4 when 2 then 'block' when 3 then 'result' else 'issue' end,
				case n % 4 when 0 then @open_issue when 1 then @hidden_issue
					when 2 then (select ref_key || '#b1' from artifacts where id = @open_spec::uuid) else md5('replaced-result')::uuid::text end, @base, @bob, 0, true
			from generate_series(1, 8) n`},
		{"the findings, risks and constraints", nodes + `
			select 'block', ` + finding + `, 'finding', ` + visibility + `, ` + state + `, '{}', @base + n * interval '5 hours', ` + author + `, 0, '` + replacedOpenProject + `'
			from generate_series(1, 8) n
			union all
			select 'risk', ` + standing("risk") + `, 'risk', ` + visibility + `, ` + state + `, jsonb_build_object('heading', 'Risk ' || n), @base + n * interval '6 hours', ` + author + `, 0, '` + replacedHiddenProject + `'
			from generate_series(1, 8) n
			union all
			select 'constraint', ` + standing("constraint") + `, 'constraint', ` + visibility + `, ` + state + `, jsonb_build_object('standard', 'Standard ' || n), @base + n * interval '6 hours', ` + author + `, 0, '` + replacedOpenProject + `'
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
				@base + n * interval '4 hours', ` + author + `, 0, case n % 3 when 0 then '` + replacedOpenProject + `' when 1 then '` + replacedHiddenProject + `' end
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
		{"an issue that dave wrote", tuples + `values ('issue', @open_issue, 'authored_by', 'person', 'dave', @base, @bob, 0, true)`},
		{"comments of one moment", `
			insert into comments (id, issue_key, author, body, created_at)
			select md5('replaced-equal-' || n)::uuid, @open_issue, @erin, 'Equal ' || n, @base from generate_series(1, 40) n`},
		{"the session they reached, and its person", tuples + `
			select 'comment', md5('replaced-equal-' || n)::uuid::text, 'delivered_to', 'session', 'replaced-equal', @base, @erin, 0, true from generate_series(1, 40) n
			union all
			select 'session', 'replaced-equal', 'alias_of', 'person', 'grace', @base, @erin, 0, true`},
		{"its owner", `insert into session_owners (session_id, login) values ('replaced-equal', 'grace')`},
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

type personNodeList struct {
	rows  []graph.PersonNodeForTest
	total int
	next  string
}

func personNodeListOf(t *testing.T, answer *httptest.ResponseRecorder) (list personNodeList) {
	t.Helper()
	if answer.Code == http.StatusNotFound {
		return list
	}
	if answer.Code != http.StatusOK {
		t.Fatalf("a list of a person's nodes answers %d %s", answer.Code, answer.Body.String())
	}
	read := apitest.DecodeBody[struct {
		graph.PersonNodesForTest
		Items []graph.PersonNodeForTest `json:"items"`
		Next  *string                   `json:"next"`
	}](t, answer)
	list.rows, list.total = slices.Concat(read.Rows, read.Items), read.Total
	for index := range list.rows {
		row := &list.rows[index]
		if row.Kind == graphstore.KindLensBlock {
			row.Kind = "finding"
		}
		row.Title, row.TitlePiece, row.NamedDocument = text.HeadRunes(row.Title, 100), false, model.NamedDocument{}
	}
	if read.Next != nil {
		list.next = *read.Next
	}
	return list
}

func (list personNodeList) inTheListsOrder() personNodeList {
	slices.SortStableFunc(list.rows, func(a, b graph.PersonNodeForTest) int {
		return cmp.Or(b.CreatedAt.Compare(a.CreatedAt), strings.Compare(a.Kind, b.Kind), strings.Compare(b.ID, a.ID))
	})
	return list
}

func (list personNodeList) lines(t *testing.T) []string {
	t.Helper()
	lines := make([]string, len(list.rows))
	for index, row := range list.rows {
		line, err := json.Marshal(row)
		if err != nil {
			t.Fatal(err)
		}
		lines[index] = string(line)
	}
	return lines
}

func walkedPersonNodes(t *testing.T, send func(target string) *httptest.ResponseRecorder, address string) personNodeList {
	t.Helper()
	walked := personNodeListOf(t, send(address))
	for next := walked.next; next != ""; {
		page := personNodeListOf(t, send(next))
		if len(page.rows) == 0 || page.total != walked.total {
			t.Fatalf("the page at %s holds %d nodes of %d, and the first page said %d", next, len(page.rows), page.total, walked.total)
		}
		walked.rows, next = append(walked.rows, page.rows...), page.next
	}
	return walked
}

func firstDifference(got, want []string) string {
	for at := range max(len(got), len(want)) {
		lineOf := func(lines []string) string {
			if at < len(lines) {
				return lines[at]
			}
			return "nothing"
		}
		if lineOf(got) != lineOf(want) {
			return fmt.Sprintf("at %d %s, where the replaced statement has %s", at, lineOf(got), lineOf(want))
		}
	}
	return "none"
}

func TestAPageLeavesOutAKeptCommentThatARepairByHandTookAway(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	issue := apitest.CreateInteractionIssue(t, handler, "OPEN", "An issue", "# Spec\n\nA passage.\n").Key
	var written []string
	for _, body := range []string{"The first", "Deleted by hand", "Moved by hand to a session's file", "The last"} {
		written = append(written, apitest.CreateThreadComment(t, handler, issue, map[string]any{"body": body}, "bob").ID)
	}
	apitest.SeedExec(t, database, "a session's file", `
		insert into artifacts (id, session_id, slug, name, kind, created_by)
		values ('7292c000-0000-4000-8000-0000000000d2', 'ses_files', 'notes-md', 'notes.md', 'doc', '{"kind":"session","id":"ses_files"}')`)
	for _, repair := range []struct{ trigger, sql, id string }{
		{"person_nodes_note_comment_deleted", `delete from comments where id = $1::uuid`, written[1]},
		{"person_nodes_note_comment_updated", `update comments set issue_key = null, artifact_id = '7292c000-0000-4000-8000-0000000000d2' where id = $1::uuid`, written[2]},
	} {
		apitest.SeedExec(t, database, "the trigger off", `alter table comments disable trigger `+repair.trigger)
		apitest.SeedExec(t, database, "the repair", repair.sql, repair.id)
		apitest.SeedExec(t, database, "the trigger on", `alter table comments enable trigger `+repair.trigger)
	}
	requireBobsList := func(when string, total int) {
		t.Helper()
		for _, address := range []string{"/api/v1/people/bob/nodes", "/api/v2/nodes?person=bob"} {
			answer := apitest.DispatchRequest(t, handler, http.MethodGet, address, nil, "carol")
			if answer.Code != http.StatusOK {
				t.Errorf("%s: %s answers %d %s, want 200", when, address, answer.Code, answer.Body.String())
				continue
			}
			listed := apitest.DecodeBody[struct {
				Total int
				Rows  []struct{ ID string }
				Items []struct{ ID string }
			}](t, answer)
			var ids []string
			for _, row := range append(listed.Rows, listed.Items...) {
				ids = append(ids, row.ID)
			}
			if want := []string{written[3], written[0]}; !slices.Equal(ids, want) || listed.Total != total {
				t.Errorf("%s: %s lists %v of %d, want %v of %d", when, address, ids, listed.Total, want, total)
			}
		}
	}
	requireBobsList("before the call by hand", 4)
	apitest.SeedExec(t, database, "the call by hand", `
		select person_nodes_bring(array_agg(login), array_agg(kind), array_agg(id), array_agg(null::text))
		from person_nodes where kind = 'comment' and id = any($1)`, written[1:3])
	requireBobsList("after the call by hand", 2)
}

// TestThePersonNodesAnswerAsTheStatementTheyReplaced compares the live writes and loses a kept row
// before it makes a project private, because person_nodes answers only until then. Afterwards the lost
// row would show in any page that still came from there.
func TestThePersonNodesAnswerAsTheStatementTheyReplaced(t *testing.T) {
	t.Parallel()
	rig := &testserver.IdentityRig{BrokerTokenRig: *testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{EnvoyURL: testserver.NewIdentityListener(t)})}
	issue := seedReplacedPersonNodes(t, rig.Handler, rig.Database)
	replaced := replacedPersonNodesHandler(t, rig.Served)
	send := func(to http.Handler, reader, target string, trees bool) *httptest.ResponseRecorder {
		request := apitest.NewDispatchRequest(t, http.MethodGet, target, nil, reader)
		if trees {
			request.Header.Set(texttrees.Header, "1")
		}
		response := httptest.NewRecorder()
		to.ServeHTTP(response, request)
		return response
	}
	same := func(reader, target string, trees bool) *httptest.ResponseRecorder {
		t.Helper()
		got, want := send(rig.Handler, reader, target, trees), send(replaced, reader, target, trees)
		if got.Code != want.Code || got.Body.String() != want.Body.String() {
			t.Errorf("GET %s as %s (trees %t): status=%d, want %d; %s", target, reader, trees, got.Code, want.Code,
				personNodesDifference(got.Body.String(), want.Body.String()))
		}
		return want
	}

	nodeListSame := func(reader, person, projects string) {
		t.Helper()
		replacedRows := send(replaced, reader, "/api/v1/people/"+person+"/nodes?limit=200"+projects, false)
		want := personNodeListOf(t, replacedRows).inTheListsOrder()
		address := "/api/v2/nodes?person=" + person + projects
		for _, form := range []struct {
			what, query string
		}{
			{"whole", "&limit=200"},
			{"at offset 0", "&limit=200&offset=0"},
			{"page by page", fmt.Sprintf("&limit=%d", max(7, want.total/8))},
		} {
			got := walkedPersonNodes(t, func(target string) *httptest.ResponseRecorder { return send(rig.Handler, reader, target, false) }, address+form.query)
			if strings.Contains(form.query, "offset=") {
				got = got.inTheListsOrder()
			}
			if got.total != want.total || !slices.Equal(got.lines(t), want.lines(t)) {
				t.Errorf("GET %s as %s, read %s, lists %d of %d; the replaced statement lists %d of %d; the first difference: %s",
					address+form.query, reader, form.what, len(got.rows), got.total, len(want.rows), want.total, firstDifference(got.lines(t), want.lines(t)))
			}
		}
	}

	seen := map[string]bool{}
	type list struct{ reader, address string }
	compare := func(readers, persons []string) map[list]int {
		t.Helper()
		totals := map[list]int{}
		for _, reader := range readers {
			for _, person := range persons {
				filters := []string{""}
				if person == "bob" {
					filters = append(filters, "&project="+replacedOpenProject, "&project="+replacedHiddenProject,
						"&project="+replacedOpenProject+"&project="+replacedHiddenProject, "&project=NONE")
				}
				for _, projects := range filters {
					nodeListSame(reader, person, projects)
				}
				address := "/api/v1/people/" + person + "/nodes?"
				whole := same(reader, address+"limit=200", false)
				if whole.Code != http.StatusOK {
					seen[fmt.Sprintf("%s reads %s: %d", reader, person, whole.Code)] = true
					continue
				}
				read := apitest.DecodeBody[graph.PersonNodesForTest](t, whole)
				if len(read.Rows) != read.Total {
					t.Fatalf("GET %slimit=200 as %s holds %d rows of %d, so the comparison leaves rows out", address, reader, len(read.Rows), read.Total)
				}
				totals[list{reader, address}] = read.Total
				for _, row := range read.Rows {
					seen["kind "+row.Kind], seen["state "+row.State], seen["visibility "+row.Visibility] = true, true, true
					seen["relations "+strings.Join(row.Relations, " ")] = true
					seen["on a document"] = seen["on a document"] || strings.HasPrefix(row.Href, "/projects/")
					seen["on an issue"] = seen["on an issue"] || strings.HasPrefix(row.Href, "/issues/") && row.Kind == graphstore.KindComment
					seen["edited"], seen["deleted"] = seen["edited"] || row.EditedAt != nil, seen["deleted"] || row.DeletedBy != nil
				}
			}
		}
		return totals
	}
	const bobs, daves, franks = "/api/v1/people/bob/nodes?", "/api/v1/people/dave/nodes?", "/api/v1/people/frank/nodes?"
	readers, everyone := []string{"alice", "carol", "bob"}, []string{"alice", "bob", "dave", "erin", "frank", "grace", "nobody-at-all"}
	comparePages := func(totals map[list]int) {
		t.Helper()
		addresses := map[string]bool{}
		for of := range totals {
			addresses[of.address] = true
		}
		for at, address := range slices.Sorted(maps.Keys(addresses)) {
			for turn, reader := range readers {
				total, shown := totals[list{reader, address}]
				if !shown || address != bobs && turn != at%len(readers) {
					continue
				}
				same(reader, address+"limit=200", true)
				page := max(7, total/8)
				for offset := 0; offset < total+page; offset += page {
					same(reader, fmt.Sprintf("%slimit=%d&offset=%d", address, page, offset), false)
				}
				const limit = 20
				for _, offset := range []int{total - 1, total, math.MaxInt - limit, math.MaxInt - limit + 1, math.MaxInt} {
					if last := same(reader, fmt.Sprintf("%slimit=%d&offset=%d", address, limit, max(offset, 0)), false); last.Code != http.StatusOK {
						t.Errorf("GET %s as %s at offset %d: status=%d, want a page", address, reader, offset, last.Code)
					}
				}
			}
		}
	}

	public := compare(readers, everyone)
	comparePages(public)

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

	before := compare(readers, []string{"bob"})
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
		after := compare(readers, []string{"bob"})
		for _, reader := range readers {
			if after[list{reader, bobs}] <= before[list{reader, bobs}] {
				t.Errorf("%s reads %d of bob's nodes after %s, as before it (%d), so the comparison does not cover that write",
					reader, after[list{reader, bobs}], write.what, before[list{reader, bobs}])
			}
		}
		before = after
	}

	kept := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, bobs+"limit=200", nil, "alice").Body.String()
	apitest.SeedExec(t, rig.Database, "a kept entry lost, with its count", `
		with lost as (
			delete from person_nodes where (kind, id, login) in (
				select kind, id, login from person_nodes where login = 'bob' and project_key is not null and wrote order by at desc limit 1)
			returning login, project_key, date_trunc('hour', at, 'UTC') as hour)
		update person_node_hours kept set entries = entries - 1 from lost
		where (kept.login, kept.project_key, kept.hour) = (lost.login, lost.project_key, lost.hour)`)
	if lost := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, bobs+"limit=200", nil, "alice").Body.String(); lost == kept {
		t.Error("bob's list is the same without one of the entries person_nodes held, so it does not come from there and the comparison proves nothing")
	}

	apitest.SeedExec(t, rig.Database, "a private project", `update projects set owner = 'alice', visibility = 'private' where key = $1`, replacedHiddenProject)
	private := compare(readers, everyone)
	comparePages(private)
	if public[list{"alice", bobs}] <= 20 || private[list{"alice", bobs}] != before[list{"alice", bobs}] || private[list{"carol", bobs}] >= before[list{"carol", bobs}] {
		t.Errorf("alice and carol read %d and %d of bob's nodes while no project is private, and %d and %d once carol may not see %s; want more than one page, and fewer afterwards for carol alone",
			before[list{"alice", bobs}], before[list{"carol", bobs}], private[list{"alice", bobs}], private[list{"carol", bobs}], replacedHiddenProject)
	}
	if private[list{"bob", bobs}] <= private[list{"carol", bobs}] {
		t.Errorf("bob reads %d of his own nodes and carol %d, want more for him: he alone sees the ones he keeps to himself", private[list{"bob", bobs}], private[list{"carol", bobs}])
	}
	for _, reader := range readers {
		if total, shown := private[list{reader, daves}]; !shown || total != 0 {
			t.Errorf("%s reads %d of dave's nodes (page shown: %t), want his page with no row: each of his nodes is of a kind the list never shows", reader, total, shown)
		}
		if private[list{reader, franks}] == 0 {
			t.Errorf("%s reads none of frank's nodes, want the ones that reached his session, though he wrote none", reader)
		}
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
