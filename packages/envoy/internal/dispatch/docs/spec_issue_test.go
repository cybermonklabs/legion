package docs

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

type specIssue struct {
	t        *testing.T
	database *store.Store
	service  *Service
	key      string
	spec     string
}

func newSpecIssue(t *testing.T, markdown string) *specIssue {
	t.Helper()
	database := storetest.Open(t)
	if _, err := database.Pool.Exec(context.Background(), `
		insert into projects (key, name, default_assignee) values ('DOC', 'Documents', 'alice');
		insert into issues (key, project_key, number, title, created_by, rank)
		values ('DOC-1', 'DOC', 1, 'Document', '{"kind":"user","id":"alice"}', 'U');
	`); err != nil {
		t.Fatalf("create the issue: %v", err)
	}
	service := newTestServiceOn(t, database)
	service.settle = time.Hour
	issue := &specIssue{t: t, database: database, service: service, key: "DOC-1"}
	issue.spec = issue.document("spec", "spec.md", markdown)
	return issue
}

func (issue *specIssue) document(slug, name, markdown string) string {
	t := issue.t
	t.Helper()
	var id string
	if err := issue.database.Pool.QueryRow(context.Background(), `
		insert into artifacts (issue_key, project_key, slug, name, kind, is_primary, created_by)
		values ($3, 'DOC', $1, $2, 'doc', true, '{"kind":"user","id":"alice"}')
		returning id::text
	`, slug, name, issue.key).Scan(&id); err != nil {
		t.Fatalf("create document %s: %v", slug, err)
	}
	if err := joinedWrite(issue.service, func(ctx context.Context) error {
		written, err := issue.service.SeedText(ctx, id, markdown, model.Actor{Kind: "user", ID: "alice"})
		if err != nil {
			return err
		}
		tx, _ := txFromContext(ctx)
		if _, err := tx.Exec(ctx, `
			insert into artifact_versions (artifact_id, number, markdown, authors)
			values ($1, 1, $2, '[{"kind":"user","id":"alice"}]')
		`, id, written.Markdown); err != nil {
			return err
		}
		_, write, err := issue.service.IndexDocumentReferences(ctx, id, 1, written.Markdown)
		if err != nil {
			return err
		}
		return causeInWritePhase(ctx, tx, write, graphstore.NoEvent)
	}); err != nil {
		t.Fatalf("write document %s: %v", slug, err)
	}
	settleCurrentGeneration(t, issue.service, id)
	return id
}

func (issue *specIssue) replaceAsPerson(document, markdown string) {
	t := issue.t
	t.Helper()
	alice := model.Actor{Kind: "user", ID: "alice"}
	base := liveDocumentToken(t, issue.service, document)
	if err := joinedWrite(issue.service, func(ctx context.Context) error {
		if _, err := issue.service.ReplaceText(ctx, document, markdown, alice, base); err != nil {
			return err
		}
		written, err := issue.service.SnapshotVersion(ctx, document, alice)
		if err != nil {
			return err
		}
		tx, _ := txFromContext(ctx)
		return causeInWritePhase(ctx, tx, written.Blocks, graphstore.NoEvent)
	}); err != nil {
		t.Fatalf("replace %s: %v", document, err)
	}
	settleCurrentGeneration(t, issue.service, document)
}

func (issue *specIssue) write(document, markdown string, actor model.Actor, mark func(context.Context) context.Context) {
	t := issue.t
	t.Helper()
	base := liveDocumentToken(t, issue.service, document)
	if err := joinedWrite(issue.service, func(ctx context.Context) error {
		ctx = mark(ctx)
		if _, err := issue.service.ReplaceText(ctx, document, markdown, actor, base); err != nil {
			return err
		}
		written, err := issue.service.SnapshotVersion(ctx, document, actor)
		if err != nil {
			return err
		}
		tx, _ := txFromContext(ctx)
		return causeInWritePhase(ctx, tx, written.Blocks, graphstore.NoEvent)
	}); err != nil {
		t.Fatalf("replace %s: %v", document, err)
	}
	settleCurrentGeneration(t, issue.service, document)
}

func (issue *specIssue) latest(document string) string {
	issue.t.Helper()
	var markdown string
	if err := issue.database.Pool.QueryRow(context.Background(), `
		select markdown from artifact_versions where artifact_id = $1 order by number desc limit 1
	`, document).Scan(&markdown); err != nil {
		issue.t.Fatalf("read the newest version of %s: %v", document, err)
	}
	return markdown
}

func (issue *specIssue) answer(document, blockID, text string) string {
	t := issue.t
	t.Helper()
	ask := blockAskOn(t, issue.service, document, blockID)
	alice := model.Actor{Kind: "user", ID: "alice"}
	at := time.Now().UTC()
	change := asks.Answered(model.AskAnswer{User: "alice", Selected: []string{}, Text: &text, At: at})
	change.Who, change.At = alice, at
	settleAskAs(t, issue.service, document, blockID, ask.ID, alice, change)
	return ask.ID
}

func specAskBlock(id, question string) string {
	return ":::ask{#" + id + " urgency=\"med\" multiple=\"false\"}\n" + question + "\n:::\n\n"
}

func heldRemovalsOf(t *testing.T, database *store.Store, ask string) []graphstore.Tuple {
	t.Helper()
	held, err := graphstore.History(context.Background(), database.Pool, graphstore.KindAsk, ask, graphstore.TupleRemovedBy)
	if err != nil {
		t.Fatalf("read the removals of ask %s: %v", ask, err)
	}
	return held
}
