//go:build testhooks

package search_test

import (
	"context"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/search"
	"github.com/sjawhar/envoy/internal/dispatch/api/search/searchkit"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// TestPastTimeSearchAppliesTheConversationFilesOwnerRule holds a search at a past time to the owner
// rule of a conversation's file: its comment and ask are read by their words by the server and the
// owning session alone. The file has no project, so its ask has no copy in meaning_vectors, and no
// reader finds it by its meaning; the control is the project's issue, whose vector has a copy and
// whose text stood at the cut, which the server finds by its meaning.
func TestPastTimeSearchAppliesTheConversationFilesOwnerRule(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	handler, database, deps, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	home := apitest.CreateInteractionIssue(t, handler, "HOME", "Home notes", "Notes on the home.").Key
	const carol = "carol@example.com"
	testserver.SeedMember(t, database, deps, carol, "restricted", "HOME")
	testserver.SeedMember(t, database, deps, "bob", "full", "")
	comment := apitest.SeedConversationFileComment(t, database)
	var ask string
	if err := database.Pool.QueryRow(ctx, `
		insert into asks (artifact_id, author, question)
		select a.id, '{"kind":"user","id":"alice"}', 'Where is the spare key kept?'
		from artifacts a where a.session_id = $1 returning id::text`, apitest.ConversationSession).Scan(&ask); err != nil {
		t.Fatalf("store the conversation file's ask: %v", err)
	}
	apitest.SeedExec(t, database, "legacy posts' creation events and versions", `
		with comment_event as (
			insert into events (artifact_id, seq, type, actor, payload, notify)
			select c.artifact_id, 1, 'comment.created', c.author, to_jsonb(c), false
			from comments c where c.id = $1::uuid returning id, created_at
		), ask_event as (
			insert into events (artifact_id, seq, type, actor, payload, notify)
			select a.artifact_id, 2, 'ask.opened', a.author, to_jsonb(a), false
			from asks a where a.id = $2::uuid returning id, created_at
		)
		insert into search_text_versions (kind, id, project_key, event_id, event_seq, started_at, body, body_from, search)
		select 'comment', c.id::text, 'HOME', e.id, 1, e.created_at, c.body, 'event', to_tsvector('english', c.body)
		from comments c cross join comment_event e where c.id = $1::uuid
		union all
		select 'ask', a.id::text, 'HOME', e.id, 2, e.created_at, body, 'event', to_tsvector('english', body)
		from asks a cross join ask_event e cross join lateral (select a.question || ' ' || ask_search_suffix(a.options, a.answer) as body) text
		where a.id = $2::uuid`, comment, ask)
	const identity = "owner-rule"
	giveEmbeddings(t, database)
	apitest.SeedExec(t, database, "the window of the conversation file's ask", `
		insert into embeddings_given (kind, id, text_snapshot, content_hash, embedded_hash, model, embedding, embedded_at, covers)
		values ('ask_part', $1, 'the spare key', md5($1), md5($1), $2, $3::vector, now(), array['b1'])`,
		refs.ItemAsk.WindowOwnerKey(ask)+"#c1", identity, embed.Literal(apitest.QueryVector()))
	apitest.SeedExec(t, database, "the vector of the project's issue", `
		insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, model, embedding, embedded_at)
		values ('issue', $1, 'Home notes', md5($1), md5($1), $2, $3::vector, now())
		on conflict (kind, id) do update set embedding = excluded.embedding, model = excluded.model,
			embedded_hash = embeddings.content_hash, embedded_at = excluded.embedded_at`, home, identity, embed.Literal(apitest.QueryVector()))
	seeded, err := database.Pool.Exec(ctx, `
		insert into search_text_versions (kind, id, project_key, event_id, event_seq, started_at, body, body_from, spec_artifact_id, spec_version, search)
		select 'issue', i.key, i.project_key, e.id, e.seq, e.created_at, i.title, 'event', s.id,
		       (select max(n.number) from artifact_versions n where n.artifact_id = s.id), to_tsvector('english', i.title)
		from issues i
		cross join lateral (select e.id, e.seq, e.created_at from events e where e.issue_key = i.key order by e.seq limit 1) e
		left join artifacts s on s.issue_key = i.key and s.is_primary
		where i.key = $1`, home)
	if err != nil || seeded.RowsAffected() != 1 {
		t.Fatalf("store the version of the issue %s: %v, %v; want one row", home, seeded, err)
	}
	apitest.FillMeaningVectors(t, ctx, database)
	var copies int
	if err := database.Pool.QueryRow(ctx, `select count(*) from meaning_vectors where kind = 'issue' and id = $1`, home).Scan(&copies); err != nil || copies != 1 {
		t.Fatalf("the copies of the issue %s: %d, %v; want one", home, copies, err)
	}
	apitest.AccessWrite(t, database, "make HOME private", func(tx pgx.Tx) error {
		_, _, err := access.SetVisibility(ctx, tx, deps.Events, "HOME", model.ProjectPrivate, model.Actor{Kind: "user", ID: "alice"})
		return err
	})
	cut := apitest.DatabaseCut(t, database)
	versions := store.TextVersions{Cut: cut.Time()}
	readers := []struct {
		name  string
		actor model.Actor
		want  bool
	}{
		{"server", model.Actor{Kind: "server", Credential: &model.Credential{}}, true},
		{"owning session", model.Actor{Kind: "session", ID: apitest.ConversationSession, Credential: &model.Credential{Session: apitest.ConversationSession}}, true},
		{"alice", model.BrowserActor("alice"), false},
		{"bob", model.BrowserActor("bob"), false},
		{"unrelated restricted member", model.BrowserActor(carol), false},
		{"shared token", model.Actor{Credential: &model.Credential{}}, false},
	}
	for _, reader := range readers {
		viewer := apitest.EveryProjectViewer
		if reader.name != "server" {
			var err error
			viewer, err = access.Resolve(ctx, database.Pool, reader.actor)
			if err != nil {
				t.Fatalf("resolve %s: %v", reader.name, err)
			}
		}
		for _, form := range []struct {
			name, author string
			ranksFirst   bool
		}{{"author-filtered", "alice", false}, {"unfiltered", "", true}} {
			statement, err := asof.Bind(searchkit.SearchAsOfQueryForTest(versions, form.ranksFirst, 0), cut)
			if err != nil {
				t.Fatalf("bind the %s historical search statement: %v", form.name, err)
			}
			parameters := *searchkit.NewSearchParametersForTest(searchkit.SearchParametersFieldsForTest{Text: "zebraquill OR spare", Author: form.author, Limit: search.SearchMaxLimitForTest, Who: reader.actor, Viewer: viewer})
			answer := apitest.ReadStatementAnswer(t, ctx, database, statement, searchkit.SearchQueryArgumentsForTest(ctx, parameters), nil)
			for _, item := range []string{"comment/" + comment, "ask/" + ask} {
				if found := slices.Contains(answer.Items, item); found != reader.want {
					t.Errorf("%s: %s reads %s at the cut: %t, want %t (items %v)", form.name, reader.name, item, found, reader.want, answer.Items)
				}
			}
			meaning, err := asof.Bind(searchkit.SearchAsOfMeaningQueryForTest(versions, form.ranksFirst, 0), cut)
			if err != nil {
				t.Fatalf("bind the %s historical meaning statement: %v", form.name, err)
			}
			(*searchkit.SearchParametersTextForTest(&parameters)) = "nothing any text holds"
			near := apitest.ReadStatementAnswer(t, ctx, database, meaning, searchMeaningArgumentsAtACut(t, database, cut, parameters, form.ranksFirst, identity), nil)
			if slices.Contains(near.Items, "ask/"+ask) {
				t.Errorf("%s: %s reads by its meaning at the cut the ask of a conversation's file, which has no copy (items %v)", form.name, reader.name, near.Items)
			}
			if reader.name == "server" && !slices.Contains(near.Items, "issue/"+home) {
				t.Errorf("control: %s: the server does not read the issue %s by its meaning at the cut (items %v)", form.name, home, near.Items)
			}
		}
	}

	const tailHidden = contracts.SearchKindDepth + 30
	rows, err := database.Pool.Query(ctx, `
		with reserved as (
			update artifacts set last_seq = greatest(last_seq, 2) + $1::int where session_id = $2
			returning id, last_seq - $1::int as before
		), written as (
			insert into asks (id, artifact_id, author, question)
			select ('00000000-0000-4000-a000-' || lpad(n::text, 12, '0'))::uuid,
			       a.id, '{"kind":"user","id":"alice"}', repeat('tailaskowner ', 20 + n)
			from reserved a cross join generate_series(1, $1::int) n
			returning *
		), written_events as (
			insert into events (artifact_id, seq, type, actor, payload, notify)
			select a.artifact_id, r.before + (row_number() over (order by a.id))::int,
			       'ask.opened', a.author, to_jsonb(a), false
			from written a join reserved r on r.id = a.artifact_id
			returning id, seq, created_at, payload
		), written_versions as (
			insert into search_text_versions (kind, id, project_key, event_id, event_seq, started_at, body, body_from, search)
			select 'ask', a.id::text, 'HOME', e.id, e.seq, e.created_at, a.question, 'event', to_tsvector('english', a.question)
			from written a join written_events e on e.payload->>'id' = a.id::text
			returning id
		)
		select 'ask/' || id from written_versions order by id desc`, tailHidden, apitest.ConversationSession)
	if err != nil {
		t.Fatalf("seed the conversation's asks past the historical bound: %v", err)
	}
	tailRows, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the conversation's historical ask identities: %v", err)
	}
	if len(tailRows) != tailHidden {
		t.Fatalf("seeded %d historical asks, want %d", len(tailRows), tailHidden)
	}
	cut = apitest.DatabaseCut(t, database)
	versions = store.TextVersions{Cut: cut.Time()}
	for _, reader := range readers {
		viewer := apitest.EveryProjectViewer
		if reader.name != "server" {
			viewer, err = access.Resolve(ctx, database.Pool, reader.actor)
			if err != nil {
				t.Fatalf("resolve %s for the historical ask tail: %v", reader.name, err)
			}
		}
		for _, form := range []struct {
			name, author string
			ranksFirst   bool
		}{{"author-filtered", "alice", false}, {"unfiltered", "", true}} {
			statement, err := asof.Bind(searchkit.SearchAsOfQueryForTest(versions, form.ranksFirst, 0), cut)
			if err != nil {
				t.Fatalf("bind the %s historical ask tail statement: %v", form.name, err)
			}
			parameters := *searchkit.NewSearchParametersForTest(searchkit.SearchParametersFieldsForTest{Text: "tailaskowner", Author: form.author, Limit: search.SearchMaxLimitForTest, Who: reader.actor, Viewer: viewer})
			answer := apitest.ReadStatementAnswer(t, ctx, database, statement, searchkit.SearchQueryArgumentsForTest(ctx, parameters), nil)
			var wantRows []string
			var total, reachable int64
			if reader.want {
				wantRows, total, reachable = tailRows[:search.SearchMaxLimitForTest], tailHidden, contracts.SearchKindDepth
			}
			if answer.Total != total || answer.Reachable != reachable || !slices.Equal(answer.Items, wantRows) {
				t.Errorf("%s: %s reads historical ask tail total=%d reachable=%d items=%v, want total=%d reachable=%d items=%v",
					form.name, reader.name, answer.Total, answer.Reachable, answer.Items, total, reachable, wantRows)
			}
		}
	}
}
