package refs

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type graphArmFixture struct {
	Table, FromKind, FromID, Kind, ToKind, ToID, SourceProject, TargetProject string
}

func seedGraphArms(t *testing.T, seeded backlinkFixture) []graphArmFixture {
	t.Helper()
	ctx := context.Background()
	if _, err := store.RecordSessionUse(ctx, seeded.database.Pool, store.SessionUse{Session: "session-backlink", Person: "alice"}); err != nil {
		t.Fatalf("record graph follower session use: %v", err)
	}
	tx, err := seeded.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin graph arm endpoints: %v", err)
	}
	defer tx.Rollback(ctx)
	comment := func(body string) string {
		return scanFixture(t, tx, "read comment "+body, `select id::text from comments where body = $1 order by created_at, id limit 1`, body)
	}
	ask := func(question string) string {
		return scanFixture(t, tx, "read ask "+question, `select id::text from asks where question = $1`, question)
	}
	anchoredAsk, ownedAsk := ask("anchored?"), ask("owned?")
	anchoredComment, ownedComment := comment("anchored"), comment("owned")
	citingComment, nestedReply := comment("a reply that cites"), comment("a nested reply")
	askReply := comment("an answer")
	rootMessage := scanFixture(t, tx, "read root message", `select id::text from messages where body = 'root'`)
	messageReply := scanFixture(t, tx, "read message reply", `select id::text from messages where body = 'reply'`)
	commentBlockReply := comment("about that paragraph")
	askPartReply := scanFixture(t, tx, "read reply to current ask part", `select id::text from comments where replies_to_block = $1`, seeded.askPart)
	messageBlock := "message/" + rootMessage + "#b1"
	messageBlockReply := scanFixture(t, tx, "read reply to current message block", `select id::text from messages where replies_to_block = $1`, messageBlock)
	partedAsk := ask("a question in parts?")
	blockComment := comment("three paragraphs")
	specBlock, notesBlock := seeded.specRef+"#b1", seeded.notesRef+"#b1"
	arms := []graphArmFixture{
		{Table: "refs", FromKind: "comment", FromID: citingComment, Kind: "mentions", ToKind: "issue", ToID: "CORE-1", SourceProject: "CORE", TargetProject: "CORE"},
		{Table: "issues", FromKind: "issue", FromID: "CORE-2", Kind: "child_of", ToKind: "issue", ToID: "CORE-1", SourceProject: "CORE", TargetProject: "CORE"},
		{Table: "issue_links", FromKind: "issue", FromID: "CORE-3", Kind: "blocked_by", ToKind: "issue", ToID: "CORE-1", SourceProject: "CORE", TargetProject: "CORE"},
		{Table: "artifacts", FromKind: "artifact", FromID: seeded.specID, Kind: "attached_to", ToKind: "issue", ToID: "CORE-1", SourceProject: "CORE", TargetProject: "CORE"},
		{Table: "asks", FromKind: "ask", FromID: anchoredAsk, Kind: "anchored_to", ToKind: "artifact", ToID: seeded.notesRef, SourceProject: "CORE", TargetProject: "CORE"},
		{Table: "comments", FromKind: "comment", FromID: anchoredComment, Kind: "anchored_to", ToKind: "artifact", ToID: seeded.notesRef, SourceProject: "CORE", TargetProject: "CORE"},
		{Table: "asks", FromKind: "ask", FromID: ownedAsk, Kind: "owned_by", ToKind: "artifact", ToID: seeded.notesRef, SourceProject: "CORE", TargetProject: "CORE"},
		{Table: "comments", FromKind: "comment", FromID: ownedComment, Kind: "owned_by", ToKind: "artifact", ToID: seeded.notesRef, SourceProject: "CORE", TargetProject: "CORE"},
		{Table: "comments", FromKind: "comment", FromID: citingComment, Kind: "replies_to", ToKind: "comment", ToID: ownedComment, SourceProject: "CORE", TargetProject: "CORE"},
		{Table: "comments", FromKind: "comment", FromID: nestedReply, Kind: "answers", ToKind: "comment", ToID: citingComment, SourceProject: "CORE", TargetProject: "CORE"},
		{Table: "comments", FromKind: "comment", FromID: askReply, Kind: "replies_to", ToKind: "ask", ToID: anchoredAsk, SourceProject: "CORE", TargetProject: "CORE"},
		{Table: "messages", FromKind: "message", FromID: messageReply, Kind: "replies_to", ToKind: "message", ToID: rootMessage, SourceProject: "CORE", TargetProject: "CORE"},
		{Table: "ask_followers", FromKind: "ask", FromID: anchoredAsk, Kind: "followed_by", ToKind: "session", ToID: "session-backlink", SourceProject: "CORE", TargetProject: ""},
		{Table: "components", FromKind: "component", FromID: "CORE/api", Kind: "part_of", ToKind: "component", ToID: "CORE/core", SourceProject: "CORE", TargetProject: "CORE"},
		{Table: "component_depends", FromKind: "component", FromID: "CORE/api", Kind: "depends_on", ToKind: "component", ToID: "CORE/core", SourceProject: "CORE", TargetProject: "CORE"},
		{Table: "issue_component_members", FromKind: "issue", FromID: "CORE-1", Kind: "affects", ToKind: "component", ToID: "CORE/core", SourceProject: "CORE", TargetProject: "CORE"},
		{Table: "block_refs", FromKind: "block", FromID: specBlock, Kind: "mentions", ToKind: "block", ToID: notesBlock, SourceProject: "CORE", TargetProject: "CORE"},
		{Table: "graph_tuples", FromKind: "lens", FromID: backlinkLens, Kind: "part_of", ToKind: "issue", ToID: "CORE-1", SourceProject: "CORE", TargetProject: "CORE"},
		{Table: "graph_tuples", FromKind: "lens_block", FromID: backlinkFinding, Kind: "part_of", ToKind: "lens", ToID: backlinkLens, SourceProject: "CORE", TargetProject: "CORE"},
		{Table: "document_blocks", FromKind: "block", FromID: specBlock, Kind: "part_of", ToKind: "artifact", ToID: seeded.specRef, SourceProject: "CORE", TargetProject: "CORE"},
		{Table: "comment_blocks", FromKind: "comment_block", FromID: seeded.commentBlock, Kind: "part_of", ToKind: "comment", ToID: blockComment, SourceProject: "CORE", TargetProject: "CORE"},
		{Table: "message_blocks", FromKind: "message_block", FromID: messageBlock, Kind: "part_of", ToKind: "message", ToID: rootMessage, SourceProject: "CORE", TargetProject: "CORE"},
		{Table: "ask_blocks", FromKind: "ask_block", FromID: seeded.askPart, Kind: "part_of", ToKind: "ask", ToID: partedAsk, SourceProject: "CORE", TargetProject: "CORE"},
		{Table: "comment_block_refs", FromKind: "comment_block", FromID: seeded.commentBlock, Kind: "mentions", ToKind: "issue", ToID: "CORE-2", SourceProject: "CORE", TargetProject: "CORE"},
		{Table: "message_block_refs", FromKind: "message_block", FromID: messageBlock, Kind: "mentions", ToKind: "artifact", ToID: seeded.notesRef, SourceProject: "CORE", TargetProject: "CORE"},
		{Table: "ask_block_refs", FromKind: "ask_block", FromID: seeded.askPart, Kind: "mentions", ToKind: "issue", ToID: "CORE-1", SourceProject: "CORE", TargetProject: "CORE"},
		{Table: "comments", FromKind: "comment", FromID: commentBlockReply, Kind: "replies_to", ToKind: "comment_block", ToID: seeded.commentBlock, SourceProject: "CORE", TargetProject: "CORE"},
		{Table: "comments", FromKind: "comment", FromID: askPartReply, Kind: "replies_to", ToKind: "ask_block", ToID: seeded.askPart, SourceProject: "CORE", TargetProject: "CORE"},
		{Table: "messages", FromKind: "message", FromID: messageBlockReply, Kind: "replies_to", ToKind: "message_block", ToID: messageBlock, SourceProject: "CORE", TargetProject: "CORE"},
	}
	ensureGraphArmNodes(t, tx, arms, map[string]string{seeded.specID: seeded.specRef, seeded.notesID: seeded.notesRef})
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit graph arm endpoints: %v", err)
	}
	return arms
}

func ensureGraphArmNodes(t *testing.T, tx pgx.Tx, arms []graphArmFixture, artifactRefs map[string]string) {
	t.Helper()
	seen := map[[2]string]bool{}
	ensure := func(kind, id, project string, byRefKey bool) {
		if kind == "lens_block" {
			kind = "block"
		}
		if kind == "artifact" && !byRefKey {
			id = artifactRefs[id]
		}
		key := [2]string{kind, id}
		if seen[key] {
			return
		}
		seen[key] = true
		var projectKey *string
		if project != "" {
			projectKey = &project
		}
		execFixture(t, tx, "ensure graph endpoint "+kind+" "+id, `
			insert into graph_nodes (kind, id, supertag, visibility, state, project_key, made_at, made_by, source_event)
			values ($1, $2, $1, 'project', 'live', $3, now(), '{"kind":"user","id":"alice"}', 0)
			on conflict (kind, id) do update set project_key = excluded.project_key
		`, kind, id, projectKey)
		if err := store.CopyKeys(context.Background(), tx, "graph_nodes", map[string]any{"kind": kind, "id": id}); err != nil {
			t.Fatalf("copy graph endpoint keys for %s/%s: %v", kind, id, err)
		}
	}
	for _, arm := range arms {
		ensure(arm.FromKind, arm.FromID, arm.SourceProject, false)
		ensure(arm.ToKind, arm.ToID, arm.TargetProject, true)
	}
}
