package api

import (
	"context"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/dispatchwire"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// TestPastTimeSearchAppliesTheConversationFilesOwnerRule runs the actual historical
// keyword statement over legacy posts of a conversation file. Their owner is the
// session, not HOME: even a restricted member of HOME must not read them.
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
	// No route creates posts on these legacy files. Give the seeded rows the
	// creation events and text versions a historical statement reads. The text
	// table requires a project key; the unscoped, filtered arm must use the post's
	// actual owner rather than this fixture key.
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
		select 'ask', a.id::text, 'HOME', e.id, 2, e.created_at, a.question, 'event', to_tsvector('english', a.question)
		from asks a cross join ask_event e where a.id = $2::uuid`, comment, ask)
	accessWrite(t, database, "make HOME private", func(tx pgx.Tx) error {
		_, _, err := access.SetVisibility(ctx, tx, deps.Events, "HOME", model.ProjectPrivate, model.Actor{ActorRecord: dispatchwire.ActorRecord{Kind: "user", ID: "alice"}})
		return err
	})
	cut := databaseCut(t, database)
	versions := store.TextVersions{Cut: cut.Time()}
	statement, err := asof.Bind(searchAsOfQuery(versions, false, 0), cut)
	if err != nil {
		t.Fatalf("bind the historical search statement: %v", err)
	}
	readers := []struct {
		name  string
		actor model.Actor
		want  bool
	}{
		{"server", model.Actor{ActorRecord: dispatchwire.ActorRecord{Kind: "server"}, Credential: &model.Credential{}}, true},
		{"owning session", model.Actor{ActorRecord: dispatchwire.ActorRecord{Kind: "session", ID: conversationSession}, Credential: &model.Credential{Session: conversationSession}}, true},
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
		parameters := searchParameters{text: "zebraquill OR spare", author: "alice", limit: searchMaxLimit, who: reader.actor, viewer: viewer}
		answer := readStatementAnswer(t, ctx, database, statement, searchQueryArguments(parameters), nil)
		for _, item := range []string{"comment/" + comment, "ask/" + ask} {
			if found := slices.Contains(answer.items, item); found != reader.want {
				t.Errorf("%s reads %s at the cut: %t, want %t (items %v)", reader.name, item, found, reader.want, answer.items)
			}
		}
	}
}
