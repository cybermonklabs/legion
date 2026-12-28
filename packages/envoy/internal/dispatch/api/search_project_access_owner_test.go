package api

import (
	"context"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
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
	seedExec(t, database, "legacy posts' creation events", `
		with comment_event as (
			insert into events (artifact_id, seq, type, actor, payload, notify)
			select c.artifact_id, 1, 'comment.created', c.author, to_jsonb(c), false
			from comments c where c.id = $1::uuid
		)
		insert into events (artifact_id, seq, type, actor, payload, notify)
		select a.artifact_id, 2, 'ask.opened', a.author, to_jsonb(a), false
		from asks a where a.id = $2::uuid`, comment, ask)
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
	fillTextVersionsPast(t, database, cut)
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
	tails := []struct {
		kind, table, text, eventType, idPart, word string
		rows                                       []string
	}{
		{kind: "ask", table: "asks", text: "question", eventType: "ask.opened", idPart: "a000", word: "tailaskowner"},
		{kind: "comment", table: "comments", text: "body", eventType: "comment.created", idPart: "b000", word: "tailcommentowner"},
	}
	for i, tail := range tails {
		rows, err := database.Pool.Query(ctx, `
			with reserved as (
				update artifacts set last_seq = greatest(last_seq, 2) + $1::int where session_id = $2
				returning id, last_seq - $1::int as before
			), written as (
				insert into `+tail.table+` (id, artifact_id, author, `+tail.text+`)
				select ('00000000-0000-4000-' || $3::text || '-' || lpad(n::text, 12, '0'))::uuid,
				       a.id, '{"kind":"user","id":"alice"}', repeat($4::text || ' ', 20 + n)
				from reserved a cross join generate_series(1, $1::int) n
				returning *
			), written_events as (
				insert into events (artifact_id, seq, type, actor, payload, notify)
				select w.artifact_id, r.before + (row_number() over (order by w.id))::int,
				       $5::text, w.author, to_jsonb(w), false
				from written w join reserved r on r.id = w.artifact_id
				returning id, seq, created_at, payload
			), written_versions as (
				insert into search_text_versions (kind, id, project_key, event_id, event_seq, started_at, body, body_from, search)
				select $6::text, w.id::text, 'HOME', e.id, e.seq, e.created_at, w.`+tail.text+`, 'event', to_tsvector('english', w.`+tail.text+`)
				from written w join written_events e on e.payload->>'id' = w.id::text
				returning id
			)
			select $6::text || '/' || id from written_versions order by id desc`,
			tailHidden, conversationSession, tail.idPart, tail.word, tail.eventType, tail.kind)
		if err != nil {
			t.Fatalf("seed the conversation's %ss past the historical bound: %v", tail.kind, err)
		}
		tails[i].rows, err = pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatalf("read the conversation's historical %s identities: %v", tail.kind, err)
		}
		if len(tails[i].rows) != tailHidden {
			t.Fatalf("seeded %d historical %ss, want %d", len(tails[i].rows), tail.kind, tailHidden)
		}
	}
	cut = databaseCut(t, database)
	versions = store.TextVersions{Cut: cut.Time()}
	for _, reader := range readers {
		viewer := everyProjectViewer
		if reader.name != "server" {
			var err error
			viewer, err = access.Resolve(ctx, database.Pool, reader.actor)
			if err != nil {
				t.Fatalf("resolve %s for the historical tails: %v", reader.name, err)
			}
		}
		for _, form := range []struct {
			name, author string
			ranksFirst   bool
		}{{"author-filtered", "alice", false}, {"unfiltered", "", true}} {
			statement, err := asof.Bind(searchAsOfQuery(versions, form.ranksFirst, 0), cut)
			if err != nil {
				t.Fatalf("bind the %s historical tail statement: %v", form.name, err)
			}
			for _, tail := range tails {
				parameters := searchParameters{text: tail.word, author: form.author, limit: searchMaxLimit, who: reader.actor, viewer: viewer}
				answer := readStatementAnswer(t, ctx, database, statement, searchQueryArguments(ctx, parameters), nil)
				var wantRows []string
				var total, reachable int64
				if reader.want {
					wantRows, total, reachable = tail.rows[:searchMaxLimit], tailHidden, contracts.SearchKindDepth
				}
				if answer.total != total || answer.reachable != reachable || !slices.Equal(answer.items, wantRows) {
					t.Errorf("%s: %s reads historical %s tail total=%d reachable=%d items=%v, want total=%d reachable=%d items=%v",
						form.name, reader.name, tail.kind, answer.total, answer.reachable, answer.items, total, reachable, wantRows)
				}
			}
		}
	}
}
