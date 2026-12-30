package main

import (
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// copyConversation is one session's conversation, which no issue and no project holds: a message to
// the session, a file of the conversation, and an ask and a comment on the file, all by one person.
// Each word stands in its own text alone. The ask and the comment have fixed ids, since the test
// stores them itself.
type copyConversation struct {
	session, project, author, message, name, content, ask, comment, askID, commentID string
}

func (c copyConversation) prose() []string {
	return []string{c.message, c.name, c.content, c.ask, c.comment}
}

// TestTheScrubReplacesAConversationThatProductionHides strengthens INFRA-9502's control of commit
// bb9959f64e9bfab74c19b89cf32c229bc89cd6e8 with literal private and public row sets, complete public
// row snapshots, reference comparisons, and a scan of every dumped table and column.
//
// The reader it proves is direct sight: access.PartyClause, and MessageClause, DocumentClause and
// ItemOwnerClause, which read through it, for a full member who is no party to either conversation.
// InboxAskVisible, sessionanswers and event feeds use other rules; this test claims nothing about
// their access decisions. Its conservative copy policy also scrubs stored representations of the
// hidden conversation, including its message-created event, without changing their references.
//
// The server writes an issue-less message and session-owned file on each side. The ask and comment
// are SQL-created stored shapes with artifact_id set and issue_key null, satisfying the native
// owner checks. Current-route creation and historical occurrence of those posts are not proved.
// No issue-less user_threads rows are manufactured. Removing the hidden author's public person
// node is an explicit identity-isolation condition, not production evidence.
func TestTheScrubReplacesAConversationThatProductionHides(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := t.Context()
	hidden := copyConversation{
		session: "ses-tidewrack", project: "SHUT", author: "wrenfold", askID: "66000000-0000-4000-8000-000000000001",
		message: "brindlemoor", name: "cawdreyfen", content: "dunsterhithe", ask: "elvermarsh", comment: "farrowgill", commentID: "67000000-0000-4000-8000-000000000001",
	}
	shown := copyConversation{
		session: "ses-larchwood", project: "OPEN", author: "quillon", askID: "66000000-0000-4000-8000-000000000002",
		message: "gorsebeck", name: "hollinfirth", content: "inglethwaite", ask: "jarrowmere", comment: "kelderscar", commentID: "67000000-0000-4000-8000-000000000002",
	}
	both := []copyConversation{hidden, shown}
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := database.Pool.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	texts := func(sql string, args ...any) []string {
		t.Helper()
		rows, err := database.Pool.Query(ctx, sql, args...)
		if err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
		values, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
		slices.Sort(values)
		return values
	}
	one := func(sql string, args ...any) string {
		t.Helper()
		values := texts(sql, args...)
		if len(values) != 1 {
			t.Fatalf("%s: read %q, want one row", sql, values)
		}
		return values[0]
	}
	writeSmallCopySource(t, database, "OPEN", 1)
	writeSmallCopySource(t, database, "SHUT", 1)
	files, messages, created := map[string]string{}, map[string]string{}, map[string]string{}
	t.Run("write the conversations", func(t *testing.T) {
		handler := newCopyTestServer(t, database)
		for _, c := range both {
			post := func(path, contentType string, body io.Reader) []byte {
				t.Helper()
				request := httptest.NewRequest(http.MethodPost, path, body)
				request.Header.Set("Content-Type", contentType)
				request.Header.Set("X-Dispatch-User", c.author+"@example.com")
				answer := httptest.NewRecorder()
				handler.ServeHTTP(answer, request)
				if answer.Code != http.StatusCreated {
					t.Fatalf("POST %s -> %d: %s", path, answer.Code, answer.Body)
				}
				return answer.Body.Bytes()
			}
			post("/api/v1/agents/"+c.session+"/messages", "application/json", strings.NewReader(`{"body":"Look at the `+c.message+` first.","delivery":"steer"}`))
			form, formType, err := apitest.MultipartUpload(map[string]string{"name": c.name + ".txt"}, c.name+".txt", "text/plain", []byte("The "+c.content+" stands.\n"))
			if err != nil {
				t.Fatal(err)
			}
			var uploaded struct {
				Artifact model.Artifact `json:"artifact"`
			}
			if err := json.Unmarshal(post("/api/v1/agents/"+c.session+"/artifacts", formType, form), &uploaded); err != nil {
				t.Fatal(err)
			}
			files[c.session] = uploaded.Artifact.ID
		}
	})
	if t.Failed() {
		t.FailNow()
	}
	for _, c := range both {
		login := c.author + "@example.com"
		messages[c.session] = one(`select id::text from messages where target = $1`, "session:"+c.session)
		created[c.session] = one(`select id::text from events where type = 'message.created' and payload->>'id' = $1`, messages[c.session])
		exec(`insert into session_projects (session_id, project_key) values ($1, $2) on conflict do nothing`, c.session, c.project)
		exec(`insert into session_owners (session_id, login) values ($1, $2) on conflict do nothing`, c.session, login)
		author, parties := model.Actor{Kind: "user", ID: login}, []string{graphstore.PartySession(c.session)}
		exec(`insert into asks (id, artifact_id, author, question) values ($1, $2, $3, $4)`, c.askID, files[c.session], author, "Is the "+c.ask+" right?")
		exec(`insert into comments (id, artifact_id, author, body) values ($1, $2, $3, $4)`, c.commentID, files[c.session], author, "The "+c.comment+" is not.")
		commentNode, _ := graphstore.CommentFacts(nil, c.commentID, author, time.Now(), graphstore.NoEvent, "", "", "", parties)
		for _, node := range []graphstore.Node{graphstore.AskNode(c.askID, "", parties, author, time.Now()), commentNode} {
			exec(`insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event, parties) values ($1, $2, $3, $4, $5, $6, $7, $8, $9)`,
				node.Kind, node.ID, node.Supertag, node.Visibility, node.State, node.MadeAt, node.MadeBy, node.SourceEvent, node.Parties)
		}
	}
	exec(`insert into session_projects_filled default values on conflict do nothing`)
	exec(`update projects set visibility = 'private' where key = 'SHUT'`)
	exec(`insert into people (email, member_kind) values ('reader@example.com', 'full')`)
	exec(`delete from graph_tuples where from_kind = 'person' and from_id = $1`, hidden.author+"@example.com")
	exec(`delete from graph_nodes where kind = 'person' and id = $1`, hidden.author+"@example.com")

	reader, err := access.Resolve(ctx, database.Pool, model.Actor{Kind: "user", ID: "reader@example.com", Credential: &model.Credential{Scopes: model.Scopes}})
	if err != nil {
		t.Fatal(err)
	}
	if !reader.Open || !reader.AnyPrivate {
		t.Fatalf("reader=%+v, want an open viewer of a deployment with a private project", reader)
	}
	for _, c := range []struct {
		copyConversation
		seen bool
	}{{hidden, false}, {shown, true}} {
		rows, err := database.Pool.Query(ctx, `
			select 'node of the ' || n.kind, `+access.PartyClause("n.parties", "$1")+` from graph_nodes n where 'session:' || $2::text = any(n.parties)
			union all
			select 'message', `+access.MessageClause("m", "$1")+` from messages m where m.target = 'session:' || $2::text
			union all
			select 'file', `+access.DocumentClause("a", "$1")+` from artifacts a where a.session_id = $2::text
			union all
			select 'ask', `+access.ItemOwnerClause("k.issue_key", "k.artifact_id", "$1")+` from asks k join artifacts a on a.id = k.artifact_id where a.session_id = $2::text
			union all
			select 'comment', `+access.ItemOwnerClause("k.issue_key", "k.artifact_id", "$1")+` from comments k join artifacts a on a.id = k.artifact_id where a.session_id = $2::text`,
			access.VisibilityArgument(reader), c.session)
		if err != nil {
			t.Fatal(err)
		}
		var read []string
		var what string
		var seen bool
		if _, err := pgx.ForEachRow(rows, []any{&what, &seen}, func() error {
			read = append(read, what)
			if seen != c.seen {
				t.Errorf("direct sight of %s in %s=%t, want %t", what, c.session, seen, c.seen)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		for _, want := range []string{"node of the message", "node of the artifact", "node of the ask", "node of the comment", "message", "file", "ask", "comment"} {
			if !slices.Contains(read, want) {
				t.Errorf("%s has no %s: got %v", c.session, want, read)
			}
		}
	}
	if t.Failed() {
		t.FailNow()
	}

	// Capture source UUIDs independently of the predicates. The expected keys are
	// literal natural keys or SQL fixture UUIDs, never the changed rule's output.
	type rowSet struct {
		table, identity, key string
		ids, private, public []string
	}
	messageIDs := []string{messages[hidden.session], messages[shown.session]}
	fileIDs := []string{files[hidden.session], files[shown.session]}
	askIDs := []string{hidden.askID, shown.askID}
	commentIDs := []string{hidden.commentID, shown.commentID}
	createdIDs := []string{created[hidden.session], created[shown.session]}
	var nodeIDs, shownNodes []string
	for _, c := range both {
		ref := one(`select ref_key from artifacts where id = $1::uuid`, files[c.session])
		nodes := []string{"message:" + messages[c.session], "artifact:" + ref, "ask:" + c.askID, "comment:" + c.commentID}
		nodeIDs = append(nodeIDs, nodes...)
		if c.session == shown.session {
			shownNodes = nodes
		}
	}
	targetOfMessage := "(select m.target from messages m where m.id = t.message_id)"
	sessionOfFile := "(select a.session_id from artifacts a where a.id = t.artifact_id)"
	sessionOfNode := "t.kind || ':' || (select p from unnest(t.parties) p where p like 'session:%' order by p limit 1)"
	targetOfEvent := "(select m.target from messages m where m.id::text = t.payload->>'id')"
	sets := []rowSet{
		{"messages", "t.id::text", "t.target", messageIDs, []string{"session:ses-tidewrack"}, []string{"session:ses-larchwood"}},
		{"message_blocks", "t.message_id::text", targetOfMessage, messageIDs, []string{"session:ses-tidewrack"}, []string{"session:ses-larchwood"}},
		{"message_deliveries", "t.message_id::text", targetOfMessage, messageIDs, []string{"session:ses-tidewrack"}, []string{"session:ses-larchwood"}},
		{"artifacts", "t.id::text", "t.session_id", fileIDs, []string{"ses-tidewrack"}, []string{"ses-larchwood"}},
		{"artifact_versions", "t.artifact_id::text", sessionOfFile, fileIDs, []string{"ses-tidewrack"}, []string{"ses-larchwood"}},
		{"asks", "t.id::text", "t.id::text", askIDs, []string{"66000000-0000-4000-8000-000000000001"}, []string{"66000000-0000-4000-8000-000000000002"}},
		{"comments", "t.id::text", "t.id::text", commentIDs, []string{"67000000-0000-4000-8000-000000000001"}, []string{"67000000-0000-4000-8000-000000000002"}},
		{"graph_nodes", "t.kind || ':' || t.id", sessionOfNode, nodeIDs, []string{"artifact:session:ses-tidewrack", "ask:session:ses-tidewrack", "comment:session:ses-tidewrack", "message:session:ses-tidewrack"}, []string{"artifact:session:ses-larchwood", "ask:session:ses-larchwood", "comment:session:ses-larchwood", "message:session:ses-larchwood"}},
		{"events", "t.id::text", targetOfEvent, createdIDs, []string{"session:ses-tidewrack"}, []string{"session:ses-larchwood"}},
	}
	for _, set := range sets {
		held := texts("select "+set.key+" from "+quoteIdent(set.table)+" t where "+set.identity+" = any($1::text[])", set.ids)
		if want := slices.Sorted(slices.Values(slices.Concat(set.private, set.public))); !slices.Equal(held, want) {
			t.Fatalf("fixture keys/%s=%q, want literal multiset %q", set.table, held, want)
		}
	}

	// Snapshot complete public rows under their literal keys, not just sentinel
	// occurrences. The graph tuples also have stable seq keys inside to_jsonb.
	type publicRows struct {
		text string
		keys []string
		rows []string
	}
	var public []publicRows
	for _, set := range sets {
		text := "select jsonb_build_array(" + set.key + ", to_jsonb(t))::text from " + quoteIdent(set.table) + " t where " + set.key + " = any($1::text[])"
		rows := texts(text, set.public)
		if len(rows) != len(set.public) {
			t.Fatalf("%s holds %d public rows, want one under each literal key %q", set.table, len(rows), set.public)
		}
		public = append(public, publicRows{text, set.public, rows})
	}
	for _, more := range []publicRows{
		{text: `select to_jsonb(t)::text from graph_tuples t where t.from_kind || ':' || t.from_id = any($1::text[])`, keys: shownNodes},
		{text: `select to_jsonb(t)::text from session_owners t where t.session_id = any($1::text[])`, keys: []string{"ses-larchwood"}},
		{text: `select to_jsonb(t)::text from session_projects t where t.session_id = any($1::text[])`, keys: []string{"ses-larchwood"}},
	} {
		more.rows = texts(more.text, more.keys)
		if len(more.rows) == 0 {
			t.Fatalf("%s reads no row under the public keys %q", more.text, more.keys)
		}
		public = append(public, more)
	}

	// Evaluate the actual generic-ID and direct-prose entry points against the
	// same independently specified private/public sets. Continue after a failed
	// selection so the dump, public row and reference outcomes are still read.
	schema, err := readCopyIDSchema(ctx, database.Pool)
	if err != nil {
		t.Fatal(err)
	}
	for _, set := range sets {
		text, err := scrubWhereClause(copyRules[set.table])
		if err != nil {
			t.Fatalf("%s: %v", set.table, err)
		}
		for _, rule := range []struct{ name, where string }{
			{"generic ID", schema.private(set.table, "t", 0, nil)},
			{"direct prose", text},
		} {
			from := " from " + quoteIdent(set.table) + " t where " + set.identity + " = any($2::text[]) and ($1::text[] is null or true) and "
			selected := texts("select "+set.key+from+"coalesce(("+rule.where+"), false)", []string{"SHUT"}, set.ids)
			if !slices.Equal(selected, set.private) {
				t.Errorf("%s private keys/%s=%q, want literal keys %q", rule.name, set.table, selected, set.private)
			}
			left := texts("select "+set.key+from+"not coalesce(("+rule.where+"), false)", []string{"SHUT"}, set.ids)
			if !slices.Equal(left, set.public) {
				t.Errorf("%s unselected keys/%s=%q, want literal public keys %q", rule.name, set.table, left, set.public)
			}
		}
	}

	// Preserve child-to-parent incidence by stable UUID, including nullable reply
	// references. This also catches a child moved to the other valid parent.
	const referencePairs = `
		select jsonb_build_array('version', v.id, v.artifact_id, v.renamed_by_delete, v.accepted_from)::text
		from artifact_versions v where v.artifact_id::text = any($1::text[])
		union all select jsonb_build_array('ask', k.id, k.artifact_id, k.block_artifact_id, k.handed_back_reply_id)::text
		from asks k where k.id::text = any($2::text[])
		union all select jsonb_build_array('comment', c.id, c.artifact_id, c.reply_to, c.ask_id, c.answers)::text
		from comments c where c.id::text = any($3::text[])
		union all select jsonb_build_array('block', b.message_id, b.block_id, b.node_id)::text
		from message_blocks b where b.message_id::text = any($4::text[])
		union all select jsonb_build_array('attempt', d.message_id, d.attempt, d.reply_id)::text
		from message_deliveries d where d.message_id::text = any($4::text[])
		union all select jsonb_build_array('message', m.id, m.in_reply_to, m.broadcast_id)::text
		from messages m where m.id::text = any($4::text[])`
	pairs := texts(referencePairs, fileIDs, askIDs, commentIDs, messageIDs)
	if len(pairs) != 12 {
		t.Fatalf("fixture reference pairs=%q, want six rows per conversation", pairs)
	}

	// These references have no enforcing FK. Compare their actual equalities
	// before and after consistent private renaming. Values/prose are not edges.
	const referenceFacts = `
		select f.fact || '=' || coalesce(f.value, 'null')
		from messages m
		join artifacts a on a.id = $2::uuid
		join asks k on k.id = $3::uuid
		join comments c on c.id = $4::uuid
		cross join lateral (
			select array_agg(o.kind || ':' || o.id) as nodes
			from (values ('message', m.id::text), ('artifact', a.ref_key), ('ask', k.id::text), ('comment', c.id::text)) as o(kind, id)
		) own
		cross join lateral (values
			('the file is of the session the message is to', (a.session_id = substring(m.target from 9))::text),
			('the ask is on the file and on no issue', (k.artifact_id = a.id and k.issue_key is null)::text),
			('the comment is on the file and on no issue', (c.artifact_id = a.id and c.issue_key is null)::text),
			('no issue or project holds the message or the file', (m.issue_key is null and a.issue_key is null and a.project_key is null)::text),
			('versions of the file', (select count(*) from artifact_versions v where v.artifact_id = a.id)::text),
			('blocks of the message', (select count(*) from message_blocks b where b.message_id = m.id)::text),
			('blocks whose node is of the message', (select count(*) from message_blocks b where b.message_id = m.id and b.node_id = 'message/' || m.id::text || '#' || b.block_id)::text),
			('attempts of the message', (select count(*) from message_deliveries d where d.message_id = m.id)::text),
			('nodes of the four rows', (select count(*) from graph_nodes n where n.kind || ':' || n.id = any(own.nodes))::text),
			('nodes that hold the session as a party', (select count(*) from graph_nodes n where n.kind || ':' || n.id = any(own.nodes) and m.target = any(n.parties))::text),
			('owners of the session', (select count(*) from session_owners o where o.session_id = a.session_id)::text),
			('projects of the session', (select count(*) from session_projects p where p.session_id = a.session_id)::text),
			('the file is by the author of the message', (a.created_by->>'id' = m.author->>'id')::text),
			('the ask is by the author of the message', (k.author->>'id' = m.author->>'id')::text),
			('the comment is by the author of the message', (c.author->>'id' = m.author->>'id')::text),
			('the author of the message owns the session', (exists (select 1 from session_owners o where o.session_id = a.session_id and o.login = m.author->>'id'))::text),
			('the author of the message is a person', (exists (select 1 from people p where p.email = m.author->>'id'))::text),
			('versions by the author of the message', (select count(*) from artifact_versions v where v.artifact_id = a.id and v.authors @> jsonb_build_array(jsonb_build_object('id', m.author->>'id')))::text),
			('attempts asked for by the author of the message', (select count(*) from message_deliveries d where d.message_id = m.id and d.requested_by->>'id' = m.author->>'id')::text),
			('nodes made by the author of the message', (select count(*) from graph_nodes n where n.kind || ':' || n.id = any(own.nodes) and n.made_by->>'id' = m.author->>'id')::text),
			('created events that name the message', (select count(*) from events e where e.id::text = $5 and e.type = 'message.created' and e.payload->>'id' = m.id::text)::text),
			('created events that name the target', (select count(*) from events e where e.id::text = $5 and e.payload->>'target' = m.target)::text),
			('created events by the message author', (select count(*) from events e where e.id::text = $5 and e.actor->>'id' = m.author->>'id' and e.payload->'author'->>'id' = m.author->>'id')::text)
		) as f(fact, value)
		where m.id = $1::uuid`
	const graphReferences = `
		with scope as (
			select m.id as message_id, m.author->>'id' as login, a.ref_key, a.session_id
			from messages m join artifacts a on a.id = $2::uuid where m.id = $1::uuid
		), roots as (
			select 'message'::text as kind, message_id::text as id, 'message'::text as label from scope
			union all select 'artifact', ref_key, 'artifact' from scope
			union all select 'ask', k.id::text, 'ask' from asks k where k.id = $3::uuid
			union all select 'comment', c.id::text, 'comment' from comments c where c.id = $4::uuid
		)
		select jsonb_build_array('node', r.label, n.source_event, n.kind)::text
		from roots r join graph_nodes n on n.kind = r.kind and n.id = r.id
		union all
		select jsonb_build_array('tuple', e.seq, r.label, e.kind, e.to_kind, e.source_event, e.legacy_source_seq,
			case when e.to_kind = 'value' and e.kind = 'parties' then 'parties:' || coalesce((
				select jsonb_agg(case
					when p.value = 'person:' || s.login then 'author'
					when p.value = 'session:' || s.session_id then 'session'
					else 'external:' || p.value
				end order by p.ordinal)::text
				from unnest(string_to_array(e.to_id, ' ')) with ordinality as p(value, ordinal)
			), '[]')
			when e.to_kind = 'value' then 'value'
			else coalesce(
				(select dst.label from roots dst where dst.kind = e.to_kind and dst.id = e.to_id),
				(case when e.to_kind = 'person' and e.to_id = s.login then 'author'
					when e.to_kind = 'session' and e.to_id = s.session_id then 'session'
					when e.to_kind = 'project' and exists (select 1 from session_projects p where p.session_id = s.session_id and p.project_key = e.to_id) then 'session project'
				end),
				'external:' || e.to_id)
			end,
			case when e.who->>'kind' = 'user' and e.who->>'id' = s.login then jsonb_build_array('author', e.who - 'id')
				when e.who->>'kind' = 'session' and e.who->>'id' = s.session_id then jsonb_build_array('session', e.who - 'id')
				else jsonb_build_array('external', e.who)
			end)::text
		from roots r join graph_tuples e on e.from_kind = r.kind and e.from_id = r.id
		cross join scope s`
	references := func(c copyConversation) []string {
		t.Helper()
		return texts(referenceFacts, messages[c.session], files[c.session], c.askID, c.commentID, created[c.session])
	}
	graph := func(c copyConversation) []string {
		t.Helper()
		return texts(graphReferences, messages[c.session], files[c.session], c.askID, c.commentID)
	}
	facts, graphBefore := map[string][]string{}, map[string][]string{}
	for _, c := range both {
		facts[c.session], graphBefore[c.session] = references(c), graph(c)
		want := []string{
			"the file is of the session the message is to=true",
			"the ask is on the file and on no issue=true",
			"the comment is on the file and on no issue=true",
			"no issue or project holds the message or the file=true",
			"versions of the file=1",
			"blocks of the message=1",
			"blocks whose node is of the message=1",
			"attempts of the message=1",
			"nodes of the four rows=4",
			"nodes that hold the session as a party=4",
			"owners of the session=1",
			"projects of the session=1",
			"the file is by the author of the message=true",
			"the ask is by the author of the message=true",
			"the comment is by the author of the message=true",
			"the author of the message owns the session=true",
			"the author of the message is a person=true",
			"versions by the author of the message=1",
			"attempts asked for by the author of the message=1",
			"nodes made by the author of the message=4",
			"created events that name the message=1",
			"created events that name the target=1",
			"created events by the message author=1",
		}
		slices.Sort(want)
		if !slices.Equal(facts[c.session], want) {
			t.Fatalf("fixture references/%s=%q, want literal facts %q", c.session, facts[c.session], want)
		}
		if len(graphBefore[c.session]) < 4 {
			t.Fatalf("fixture graph references/%s=%q, want at least four root nodes", c.session, graphBefore[c.session])
		}
	}

	const fixturePartyTuples = `
		with roots(kind, id) as (values
			('message'::text, $1::text),
			('artifact', (select a.ref_key from artifacts a where a.id = $2::uuid))
		)
		select jsonb_build_array(r.kind, count(e.seq) > 0,
			coalesce(jsonb_agg(jsonb_build_array(e.kind, e.to_kind,
				(select jsonb_agg(case
					when p.value = 'person:' || $3::text then 'author'
					when p.value = 'session:' || $4::text then 'session'
					else 'external:' || p.value
				end order by p.ordinal)
				from unnest(string_to_array(e.to_id, ' ')) with ordinality as p(value, ordinal)),
				case when e.who->>'kind' = 'user' and e.who->>'id' = $3::text then jsonb_build_array('author', e.who - 'id')
					when e.who->>'kind' = 'session' and e.who->>'id' = $4::text then jsonb_build_array('session', e.who - 'id')
					else jsonb_build_array('external', e.who)
				end) order by e.seq) filter (where e.kind = 'parties'), '[]'::jsonb)
		)::text
		from roots r left join graph_tuples e on e.from_kind = r.kind and e.from_id = r.id
		group by r.kind`
	for _, c := range both {
		got := texts(fixturePartyTuples, messages[c.session], files[c.session], c.author+"@example.com", c.session)
		want := []string{
			`["artifact", true, [["parties", "value", ["session"], ["author", {"kind": "user", "proven": true}]]]]`,
			`["message", true, [["parties", "value", ["author", "session"], ["author", {"kind": "user", "proven": true}]]]]`,
		}
		if !slices.Equal(got, want) {
			t.Fatalf("fixture party tuples/%s=%q, want literal nonempty root tuples %q before scrub", c.session, got, want)
		}
	}

	if _, _, err := scrubPrivateData(ctx, database, nil, 11, nil); err != nil {
		t.Fatalf("scrubPrivateData: %v", err)
	}
	if after := texts(referencePairs, fileIDs, askIDs, commentIDs, messageIDs); !slices.Equal(after, pairs) {
		t.Errorf("parent-child references changed: before=%q after=%q", pairs, after)
	}
	for _, c := range both {
		if after := references(c); !slices.Equal(after, facts[c.session]) {
			t.Errorf("session/author/node/event references changed for original session %s: before=%q after=%q", c.session, facts[c.session], after)
		}
		if after := graph(c); !slices.Equal(after, graphBefore[c.session]) {
			t.Errorf("graph tuple references changed for original session %s: before=%q after=%q", c.session, graphBefore[c.session], after)
		}
	}
	for _, rows := range public {
		if after := texts(rows.text, rows.keys); !slices.Equal(after, rows.rows) {
			t.Errorf("public rows under %q changed (%s): before=%q after=%q", rows.keys, rows.text, rows.rows, after)
		}
	}

	// Every table and column, including file bytes in COPY's hex representation.
	markers := append(hidden.prose(), hidden.author, "dunsterhith", "farrowgil")
	held := map[string][]string{}
	table := ""
	for line := range strings.SplitSeq(strings.ToLower(dumpDataAsCopy(t, ctx, database)), "\n") {
		if name, ok := strings.CutPrefix(line, "copy "); ok && strings.HasSuffix(name, " from stdin;") {
			table = strings.TrimSuffix(name, " from stdin;")
			continue
		}
		for _, word := range markers {
			if (strings.Contains(line, word) || strings.Contains(line, hex.EncodeToString([]byte(word)))) && !slices.Contains(held[word], table) {
				held[word] = append(held[word], table)
			}
		}
	}
	for _, word := range hidden.prose() {
		if len(held[word]) > 0 {
			t.Errorf("copy retains private direct-sight prose marker %q in %v", word, held[word])
		}
	}
	for _, stem := range []string{"dunsterhith", "farrowgil"} {
		if len(held[stem]) > 0 {
			t.Errorf("copy retains private search stem %q in %v", stem, held[stem])
		}
	}
	if len(held[hidden.author]) > 0 {
		t.Errorf("copy retains hidden author's login marker %q in %v", hidden.author, held[hidden.author])
	}
}
