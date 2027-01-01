package docs

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

// TestRetireDocumentTakesTheStoreLockOrder drives a document's retirement (RetireDocument,
// retireDocument and writeRetiredNode) with the machinery of
// TestEveryDocsStoreWriterTakesTheStoreLockOrder: the path lists its steps in the order it takes
// them, the list is checked against the order written on api/inbox/inbox_read.go's
// markInboxReadThreads (requireTheDocsOrderAdmits), and each step is held in turn while the
// path's backend is read at the statement it waits at and at the table locks it holds
// (requireEachDocsStepIsWaitedAtInTurn). Under the issue's owner lock, the transaction advisory
// lock every writer of the issue takes (lockArtifactOwner, store.LockOwner), which locks no table
// and no row, the retirement states the document's artifact node gone, inserts its
// artifact_retirements row, clears its artifacts role, appends document.retired, and states the
// node's facts under that event.
//
// The node, the retirement row and the event are the path's first writes of their tables, so each
// is held as its table; the role's update and the facts come after a write of their tables in
// the same path or touch a row no other write of the path takes, and are held by a gate
// (gatedDocsWrites).
func TestRetireDocumentTakesTheStoreLockOrder(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	service := newTestServiceOn(t, database)
	service.settle = time.Hour
	r := &docsWriterRig{database: database, service: service}
	var issue, document, refKey string
	const retirement = "the retirement's event"
	caused := func(step docsStep, cause string) docsStep {
		step.caused, step.cause = true, cause
		return step
	}
	writer := docsWriter{
		name: "retireDocument",
		steps: []docsStep{
			{
				name: "the owner lock", order: docsOwnerStep,
				hold: func(t *testing.T, ctx context.Context, holder pgx.Tx, _ docsRun) {
					t.Helper()
					if err := store.LockOwner(ctx, holder, store.IssueOwner(issue)); err != nil {
						t.Fatalf("hold issue %s's owner lock: %v", issue, err)
					}
				},
				at: docsOwnerStatement,
			},
			{
				name: "the retired document's node", order: docsNodeStep,
				hold: gatedDocsWrites(r, "insert", "graph_nodes", func() string {
					return "new.kind = " + docsLiteral(graphstore.KindArtifact) + " and new.id = " + docsLiteral(refKey)
				}),
				at:    docsNodeStatement,
				takes: []docsTableLock{{"graph_nodes", docsRowExclusiveMode}},
			},
			{
				name: "the retired document's retirement row", order: docsProjectionStep, names: "the retired document's node",
				hold:  holdDocsTableWrites(r, "artifact_retirements"),
				at:    "insert into artifact_retirements",
				takes: []docsTableLock{{"artifact_retirements", docsRowExclusiveMode}},
			},
			{
				name: "the retired document's role cleared", order: docsProjectionStep, names: "the retired document's node",
				hold: gatedDocsWrites(r, "update", "artifacts", func() string {
					return "new.id = " + docsLiteral(document) + "::uuid and new.role is null"
				}),
				at:    "update artifacts set role = null",
				takes: []docsTableLock{{"artifacts", docsRowExclusiveMode}},
			},
			docsGatedEventStep(r, retirement, model.DocumentRetiredEventType),
			caused(docsStep{
				name: "the retirement's facts", order: docsTupleStep,
				hold: gatedDocsWrites(r, "insert", "graph_tuples", func() string {
					return "new.from_kind = " + docsLiteral(graphstore.KindArtifact) + " and new.from_id = " + docsLiteral(refKey)
				}),
				at:    docsTupleStatement,
				takes: []docsTableLock{{"graph_tuples", docsRowExclusiveMode}},
			}, retirement),
		},
		ready: func(t *testing.T, ctx context.Context) docsRun {
			r.named++
			project := fmt.Sprintf("RET%d", r.named)
			issue = project + "-1"
			for _, statement := range []string{
				`insert into projects (key, name, default_assignee) values ($1, $1, 'alice')`,
				`insert into issues (key, project_key, number, title, created_by, rank)
				 values ($1 || '-1', $1, 1, 'Retired', '{"kind":"user","id":"alice"}', 'U')`,
			} {
				if _, err := r.database.Pool.Exec(ctx, statement, project); err != nil {
					t.Fatalf("create issue %s: %v", issue, err)
				}
			}
			document = r.lockStepDocument(t, ctx, issue, project, "notes", "notes.md", "# Notes\n\nThe corpus lives in the database.\n")
			if err := r.database.Pool.QueryRow(ctx, `select ref_key from artifacts where id = $1`, document).Scan(&refKey); err != nil {
				t.Fatalf("read the ref_key of %s: %v", document, err)
			}
			retired := document
			return docsRun{
				document: retired,
				write: func() error {
					tx, err := r.database.Pool.Begin(ctx)
					if err != nil {
						return err
					}
					defer tx.Rollback(ctx)
					if _, err := RetireDocument(ctx, tx, events.NewBroker(), retired, model.Actor{Kind: "user", ID: "alice"}, "The test retires it."); err != nil {
						return fmt.Errorf("retire %s: %w", retired, err)
					}
					return tx.Commit(ctx)
				},
			}
		},
	}
	requireTheDocsOrderAdmits(t, writer)
	requireEachDocsStepIsWaitedAtInTurn(t, ctx, r, writer)
}

func (r *docsWriterRig) lockStepDocument(t *testing.T, ctx context.Context, issue, project, slug, name, markdown string) string {
	t.Helper()
	var id string
	if err := r.database.Pool.QueryRow(ctx, `
		insert into artifacts (issue_key, project_key, slug, name, kind, is_primary, created_by)
		values ($1, $2, $3, $4, 'doc', false, '{"kind":"user","id":"alice"}')
		returning id::text
	`, issue, project, slug, name).Scan(&id); err != nil {
		t.Fatalf("create document %s of %s: %v", slug, issue, err)
	}
	alice := model.Actor{Kind: "user", ID: "alice"}
	if err := joinedWrite(r.service, func(ctx context.Context) error {
		written, err := r.service.SeedText(ctx, id, markdown, alice)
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
		_, write, err := r.service.IndexDocumentReferences(ctx, id, 1, written.Markdown)
		if err != nil {
			return err
		}
		return causeInWritePhase(ctx, tx, write, graphstore.NoEvent)
	}); err != nil {
		t.Fatalf("write document %s of %s: %v", slug, issue, err)
	}
	settleCurrentGeneration(t, r.service, id)
	return id
}
