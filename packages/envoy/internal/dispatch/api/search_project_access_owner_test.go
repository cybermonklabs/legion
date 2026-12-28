package api

import (
	"context"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/access"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asof"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/embed"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

func TestPastTimeSearchAppliesTheConversationFilesOwnerRule(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	handler, database, deps, _ := newRegisteredTestServer(t, testServerOptions{})
	createInteractionIssue(t, handler, "HOME", "Home notes", "Notes on the home.")
	const carol = "carol@example.com"
	seedMember(t, database, deps, carol, "restricted", "HOME")
	seedMember(t, database, deps, "bob", "full", "")
	comment := seedConversationFileComment(t, database)
	var ask string
	if err := database.Pool.QueryRow(ctx, `
		insert into asks (artifact_id, author, question)
		select a.id, '{"kind":"user","id":"alice"}', 'Where is the spare key kept?'
		from artifacts a where a.session_id = $1 returning id::text`, conversationSession).Scan(&ask); err != nil {
		t.Fatalf("store the conversation file's ask: %v", err)
	}
	seedExec(t, database, "legacy posts' creation events and versions", `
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
	seedExec(t, database, "the window of the conversation file's ask", `
		insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, model, embedding, embedded_at, covers)
		values ('ask_part', $1, 'the spare key', md5($1), md5($1), $2, $3::vector, now(), array['b1'])`,
		refs.ItemAsk.WindowOwnerKey(ask)+"#c1", identity, embed.Literal(queryVector()))
	accessWrite(t, database, "make HOME private", func(tx pgx.Tx) error {
		_, _, err := access.SetVisibility(ctx, tx, deps.Events, "HOME", model.ProjectPrivate, model.Actor{Kind: "user", ID: "alice"})
		return err
	})
	cut := databaseCut(t, database)
	versions := store.TextVersions{Cut: cut.Time()}
	readers := []struct {
		name  string
		actor model.Actor
		want  bool
	}{
		{"server", model.Actor{Kind: "server", Credential: &model.Credential{}}, true},
		{"owning session", model.Actor{Kind: "session", ID: conversationSession, Credential: &model.Credential{Session: conversationSession}}, true},
		{"alice", model.BrowserActor("alice"), false},
		{"bob", model.BrowserActor("bob"), false},
		{"unrelated restricted member", model.BrowserActor(carol), false},
		{"shared token", model.Actor{Credential: &model.Credential{}}, false},
	}
	for _, reader := range readers {
		viewer := everyProjectViewer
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
			statement, err := asof.Bind(searchAsOfQuery(versions, form.ranksFirst, 0), cut)
			if err != nil {
				t.Fatalf("bind the %s historical search statement: %v", form.name, err)
			}
			parameters := searchParameters{text: "zebraquill OR spare", author: form.author, limit: searchMaxLimit, who: reader.actor, viewer: viewer}
			answer := readStatementAnswer(t, ctx, database, statement, searchQueryArguments(ctx, parameters), nil)
			for _, item := range []string{"comment/" + comment, "ask/" + ask} {
				if found := slices.Contains(answer.items, item); found != reader.want {
					t.Errorf("%s: %s reads %s at the cut: %t, want %t (items %v)", form.name, reader.name, item, found, reader.want, answer.items)
				}
			}
			meaning, err := asof.Bind(searchAsOfMeaningQuery(versions, form.ranksFirst, 0), cut)
			if err != nil {
				t.Fatalf("bind the %s historical meaning statement: %v", form.name, err)
			}
			parameters.text = "nothing any text holds"
			near := readStatementAnswer(t, ctx, database, meaning, searchMeaningQueryArguments(ctx, parameters, queryVector(), identity), nil)
			if found := slices.Contains(near.items, "ask/"+ask); found != reader.want {
				t.Errorf("%s: %s reads the ask by its meaning at the cut: %t, want %t (items %v)", form.name, reader.name, found, reader.want, near.items)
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
		select 'ask/' || id from written_versions order by id desc`, tailHidden, conversationSession)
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
	cut = databaseCut(t, database)
	versions = store.TextVersions{Cut: cut.Time()}
	for _, reader := range readers {
		viewer := everyProjectViewer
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
			statement, err := asof.Bind(searchAsOfQuery(versions, form.ranksFirst, 0), cut)
			if err != nil {
				t.Fatalf("bind the %s historical ask tail statement: %v", form.name, err)
			}
			parameters := searchParameters{text: "tailaskowner", author: form.author, limit: searchMaxLimit, who: reader.actor, viewer: viewer}
			answer := readStatementAnswer(t, ctx, database, statement, searchQueryArguments(ctx, parameters), nil)
			var wantRows []string
			var total, reachable int64
			if reader.want {
				wantRows, total, reachable = tailRows[:searchMaxLimit], tailHidden, contracts.SearchKindDepth
			}
			if answer.total != total || answer.reachable != reachable || !slices.Equal(answer.items, wantRows) {
				t.Errorf("%s: %s reads historical ask tail total=%d reachable=%d items=%v, want total=%d reachable=%d items=%v",
					form.name, reader.name, answer.total, answer.reachable, answer.items, total, reachable, wantRows)
			}
		}
	}
}
