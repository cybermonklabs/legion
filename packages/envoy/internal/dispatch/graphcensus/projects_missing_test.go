package graphcensus

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/facts"
)

func TestTheProjectCensusNamesEveryRowWithNoNodeOrProject(t *testing.T) {
	database := storetest.Open(t)
	facts.LetRowsDiffer(t, database.Pool)
	ctx := context.Background()
	seeded := seedRowsWithoutNodes(t, ctx, database)

	incomplete, err := ProjectIncomplete(ctx, database.Pool, nil)
	if err != nil {
		t.Fatalf("read the incomplete rows: %v", err)
	}
	for _, want := range []string{
		"issue BACK-1: missing" + writerCure, "artifact BACK-1/notes-md: missing" + writerCure,
		"artifact BACK/runbook-md: missing" + writerCure,
		"artifact agent/" + seeded.session + "/photo-png: missing" + writerCure, "ask " + seeded.ask + ": missing" + writerCure,
		"comment " + seeded.comment + ": unscoped" + writerCure,
	} {
		if !slices.Contains(incomplete, want) {
			t.Errorf("ProjectIncomplete answers %v, which lacks %q", incomplete, want)
		}
	}
	for _, moved := range []string{seeded.issueMessage, seeded.direct, seeded.reply} {
		if line := "comment " + moved + ": missing" + writerCure; slices.Contains(incomplete, line) {
			t.Errorf("ProjectIncomplete answers %v, which names the moved post %s that the comment pass owes its node", incomplete, moved)
		}
	}
	requireMovedCommentCount(t, ctx, database, 3, "before the comment pass")
	writeCommentNodes(t, database)
	requireMovedCommentCount(t, ctx, database, 0, "after the comment pass")
}

func requireMovedCommentCount(t *testing.T, ctx context.Context, database *store.Store, want int64, when string) {
	t.Helper()
	census, err := ProjectCensus(ctx, database.Pool)
	if err != nil {
		t.Fatalf("take the project census %s: %v", when, err)
	}
	for _, kind := range census {
		if kind.Kind == graphstore.KindComment && kind.Moved != want {
			t.Errorf("%s the project census reads %+v for comments, want moved=%d", when, kind, want)
		}
	}
}

type seededRows struct {
	at                               time.Time
	session                          string
	ask, issueMessage, direct, reply string
	comment                          string
}

func seedRowsWithoutNodes(t *testing.T, ctx context.Context, database *store.Store) seededRows {
	t.Helper()
	seeded := seededRows{
		at:           time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC),
		session:      "01a1e0fe-90a3-76fa-b47a-7d62f39b4599",
		ask:          "11111111-1111-4111-8111-000000000001",
		issueMessage: "11111111-1111-4111-8111-000000000002",
		direct:       "11111111-1111-4111-8111-000000000003",
		reply:        "11111111-1111-4111-8111-000000000004",
		comment:      "11111111-1111-4111-8111-000000000005",
	}
	alice := `{"kind":"user","id":"alice"}`
	if _, err := database.Pool.Exec(ctx, `
		insert into projects (key, name, default_assignee) values ('BACK', 'Backfill', 'alice');
		insert into issues (key, project_key, number, title, created_by, rank, created_at)
		values ('BACK-1', 'BACK', 1, 'One', '`+alice+`', 'U', '2026-11-01 12:00:00+00');
		insert into artifacts (issue_key, project_key, slug, name, kind, created_by, created_at)
		values ('BACK-1', 'BACK', 'notes-md', 'notes.md', 'doc', '`+alice+`', '2026-11-01 12:00:00+00'),
		       (null, 'BACK', 'runbook-md', 'Runbook.md', 'doc', '`+alice+`', '2026-11-01 12:00:00+00');
		insert into artifacts (session_id, slug, name, kind, created_by, created_at)
		values ('`+seeded.session+`', 'photo-png', 'photo.png', 'image', '`+alice+`', '2026-11-01 12:00:00+00');
	`); err != nil {
		t.Fatalf("seed the project, the issue and the documents: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `
		insert into asks (id, issue_key, author, question, options, multiple, urgency, kind, created_at)
		values ($1, 'BACK-1', $2, 'Does it ship?', '[]', false, 'med', 'question', $3)
	`, seeded.ask, alice, seeded.at); err != nil {
		t.Fatalf("seed the ask: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `
		select set_config('dispatch.mirroring', 'on', true);
		insert into comments (id, issue_key, author, body, created_at, moved)
		values ('`+seeded.issueMessage+`', 'BACK-1', '`+alice+`', 'On the issue.', '2026-11-01 12:00:00+00', true);
		insert into comments (id, author, body, direct_session_id, created_at, moved)
		values ('`+seeded.direct+`', '`+alice+`', 'Directly.', '`+seeded.session+`', '2026-11-01 12:00:00+00', true);
		insert into comments (id, author, body, direct_session_id, reply_to, answers, created_at, moved)
		values ('`+seeded.reply+`', jsonb_build_object('kind', 'session', 'id', '`+seeded.session+`'), 'Answered.',
		        '`+seeded.session+`', '`+seeded.direct+`', '`+seeded.direct+`', '2026-11-01 12:01:00+00', true);
	`); err != nil {
		t.Fatalf("seed the comments the copy carried from the messages: %v", err)
	}
	node, tuples := graphstore.CommentFacts(nil, seeded.comment, model.Actor{Kind: "user", ID: "alice"}, seeded.at,
		graphstore.NoEvent, "", "", "", nil)
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		if err := graphstore.Write(ctx, tx, []graphstore.Node{node}, tuples); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `
			insert into comments (id, issue_key, author, body, created_at, node_kind, node_address)
			values ($1::uuid, 'BACK-1', $2, 'A remark.', $3, 'comment', $1)
		`, seeded.comment, alice, seeded.at)
		return err
	}); err != nil {
		t.Fatalf("seed the comment with a node naming no project: %v", err)
	}
	return seeded
}
