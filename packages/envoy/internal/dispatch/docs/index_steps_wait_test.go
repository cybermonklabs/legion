package docs

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/graphcensus"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const (
	waitedOldText  = "Old words cite dispatch://CORE-2 and #q1."
	waitedNewText  = "New words cite dispatch://CORE-2 and #q1."
	waitedKeptText = "\n\nBoth versions hold this paragraph.\n"
)

type indexStepScene struct {
	run    func(ctx context.Context) (bool, error)
	change func(ctx context.Context, tx pgx.Tx) error
	stored string
	args   []any
}

type waitingIndexStep struct {
	name          string
	ready         func(t *testing.T, database *store.Store, service *Service) indexStepScene
	before        string
	after         string
	afterAChange  string
	idleOnAChange bool
}

var waitingIndexSteps = []waitingIndexStep{
	{
		name: "indexOwedDocument",
		ready: func(t *testing.T, database *store.Store, service *Service) indexStepScene {
			document := waitingDocument(t, database, service)
			return indexStepScene{
				run: func(ctx context.Context) (bool, error) {
					indexed, _, err := service.indexOwedDocument(ctx, owedDocument{id: document, version: 1}, nil)
					return indexed, err
				},
				change: writeNextVersion(document),
				stored: `select format('%s publications, indexed at %s',
						(select count(*) from events where type = 'references.published' and payload->>'artifact_id' = $1::text),
						coalesce((select version::text from document_block_versions where artifact_id = $1::text::uuid), 'none'))`,
				args: []any{document},
			}
		},
		before:       "0 publications, indexed at none",
		after:        "1 publications, indexed at 1",
		afterAChange: "0 publications, indexed at none", idleOnAChange: true,
	},
	{
		name: "windowDocument",
		ready: func(t *testing.T, database *store.Store, service *Service) indexStepScene {
			document := waitingDocument(t, database, service)
			if indexed, _, err := service.indexOwedDocument(t.Context(), owedDocument{id: document, version: 1}, nil); err != nil || !indexed {
				t.Fatalf("index the document before its windows = %t (%v), want it indexed", indexed, err)
			}
			return indexStepScene{
				run:    func(ctx context.Context) (bool, error) { return service.windowDocument(ctx, document) },
				change: writeNextVersion(document),
				stored: `select format('%s old, %s kept, owed %s',
						count(*) filter (where text_snapshot like '%Old words%'), count(*) filter (where text_snapshot like '%Both versions%'),
						(select windows_owed_at is not null from document_block_versions where artifact_id = $1::text::uuid))
					from embeddings where kind = '` + refs.DocumentWindowKind + `' and split_part(id, '#', 1) = $1::text`,
				args: []any{document},
			}
		},
		before:       "0 old, 0 kept, owed t",
		after:        "1 old, 1 kept, owed f",
		afterAChange: "0 old, 0 kept, owed t", idleOnAChange: true,
	},
	{
		name: "windowDocument of a retired document with no index",
		ready: func(t *testing.T, database *store.Store, service *Service) indexStepScene {
			document := waitingDocument(t, database, service)
			if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
				_, err := RetireDocument(t.Context(), tx, events.NewBroker(), document, model.Actor{Kind: "user", ID: "alice"}, "The test retires it.")
				return err
			}); err != nil {
				t.Fatalf("retire the document: %v", err)
			}
			return indexStepScene{
				run: func(ctx context.Context) (bool, error) {
					windowed, err := service.windowDocument(ctx, document)
					return !windowed, err
				},
				change: func(ctx context.Context, tx pgx.Tx) error {
					_, err := tx.Exec(ctx, `update document_block_versions set version = 1 where artifact_id = $1`, document)
					return err
				},
				stored: `select format('owed %s, %s windows', windows_owed_at is not null,
						(select count(*) from embeddings where kind = '` + refs.DocumentWindowKind + `' and split_part(id, '#', 1) = $1::text))
					from document_block_versions where artifact_id = $1::text::uuid`,
				args: []any{document},
			}
		},
		before:       "owed t, 0 windows",
		after:        "owed f, 0 windows",
		afterAChange: "owed f, 2 windows", idleOnAChange: true,
	},
	{
		name: "windowItem",
		ready: func(t *testing.T, database *store.Store, service *Service) indexStepScene {
			comment := waitingComment(t, database)
			if indexed, err := refs.IndexOwedItemBlocks(t.Context(), database.Pool, refs.OwedItemBlock{Kind: refs.ItemComment, ID: comment}, testOrigins); err != nil || !indexed {
				t.Fatalf("index the comment before its windows = %t (%v), want it indexed", indexed, err)
			}
			return indexStepScene{
				run:    func(ctx context.Context) (bool, error) { return service.windowItem(ctx, refs.ItemComment, comment) },
				change: editWaitingComment(comment),
				stored: `select format('%s old, %s new, owed %s, blocks owed %s',
						count(*) filter (where e.text_snapshot like '%Old words%'), count(*) filter (where e.text_snapshot like '%New words%'),
						s.windows_owed_at is not null, s.owed_at is not null)
					from comment_block_state s
					left join embeddings e on e.kind = '` + refs.ItemComment.WindowKind() + `' and split_part(e.id, '#', 1) = $2
					where s.comment_id = $1::text::uuid group by s.comment_id`,
				args: []any{comment, refs.ItemComment.WindowOwnerKey(comment)},
			}
		},
		before:       "0 old, 0 new, owed t, blocks owed f",
		after:        "1 old, 0 new, owed f, blocks owed f",
		afterAChange: "0 old, 0 new, owed t, blocks owed t", idleOnAChange: true,
	},
	{
		name: "recordReconciledExcerpts",
		ready: func(t *testing.T, database *store.Store, service *Service) indexStepScene {
			document := writeIndexedDocument(t, database, service, "waiting", waitedOldText+waitedKeptText)
			settle(t, database, document)
			if _, err := database.Pool.Exec(t.Context(), `
				with stale as (delete from reference_excerpt_freshness where artifact_id = $1::text::uuid)
				update refs set excerpt_version = null, excerpt_block_id = null, excerpt_text = null
				where from_kind = 'artifact' and from_id = $1::text
			`, document); err != nil {
				t.Fatalf("take the document's excerpts away: %v", err)
			}
			markdown, blocks, err := service.TextWithBlocks(t.Context(), document)
			if err != nil {
				t.Fatalf("read the document: %v", err)
			}
			located := refs.NewReader(t.Context(), database.Pool, model.Actor{Kind: "user", ID: "alice"}, "artifact", document, testOrigins).Mentions(markdown)
			excerpts := refs.MentionExcerpts(markdown, blockOffsetsOf(blocks), located, testOrigins)
			return indexStepScene{
				run: func(ctx context.Context) (bool, error) {
					outcome, err := service.recordReconciledExcerpts(ctx, refs.ExcerptDrift{FromID: document, Version: 1}, excerpts, &markdown, pmdoc.ServedSchema())
					return outcome == excerptRecorded, err
				},
				change: writeNextVersion(document),
				stored: `select format('%s excerpts of version 1, fresh at %s', count(*) filter (where excerpt_version = 1 and excerpt_text like 'Old words%'),
						coalesce((select version::text from reference_excerpt_freshness where artifact_id = $1::text::uuid), 'none'))
					from refs where from_kind = 'artifact' and from_id = $1::text`,
				args: []any{document},
			}
		},
		before:       "0 excerpts of version 1, fresh at none",
		after:        "1 excerpts of version 1, fresh at 1",
		afterAChange: "0 excerpts of version 1, fresh at none", idleOnAChange: true,
	},
	{
		name: "IndexOwedItemBlocks",
		ready: func(t *testing.T, database *store.Store, _ *Service) indexStepScene {
			comment := waitingComment(t, database)
			return waitingCommentScene(comment, func(ctx context.Context) (bool, error) {
				return refs.IndexOwedItemBlocks(ctx, database.Pool, refs.OwedItemBlock{Kind: refs.ItemComment, ID: comment}, testOrigins)
			})
		},
		before:       "revision 0, 0 old, 0 new, owed t, 0 queued",
		after:        "revision 1, 1 old, 0 new, owed f, 0 queued",
		afterAChange: "revision 1, 0 old, 1 new, owed f, 0 queued",
	},
	{
		name: "ReindexOwed",
		ready: func(t *testing.T, database *store.Store, _ *Service) indexStepScene {
			comment := waitingComment(t, database)
			var enqueuedAt time.Time
			if err := database.Pool.QueryRow(t.Context(),
				`insert into block_grammar_owed (kind, id) values ('comment', $1) returning enqueued_at`, comment).Scan(&enqueuedAt); err != nil {
				t.Fatalf("owe the comment an index with the block grammar: %v", err)
			}
			return waitingCommentScene(comment, func(ctx context.Context) (bool, error) {
				return refs.ReindexOwed(ctx, database.Pool, refs.Owed{
					Queue: refs.BlockGrammarOwed, Kind: "comment", ID: comment, EnqueuedAt: enqueuedAt,
				}, testOrigins)
			})
		},
		before:       "revision 0, 0 old, 0 new, owed t, 1 queued",
		after:        "revision 1, 1 old, 0 new, owed f, 0 queued",
		afterAChange: "revision 1, 0 old, 1 new, owed f, 0 queued",
	},
	{
		name: "ReindexScopeSource",
		ready: func(t *testing.T, database *store.Store, _ *Service) indexStepScene {
			comment := waitingComment(t, database)
			return waitingCommentScene(comment, func(ctx context.Context) (bool, error) {
				return refs.ReindexScopeSource(ctx, database.Pool, database.Pool, "comment", comment, testOrigins, refs.ScopeChange{WholeBecause: "the test asks for it"})
			})
		},
		before:       "revision 0, 0 old, 0 new, owed t, 0 queued",
		after:        "revision 1, 1 old, 0 new, owed f, 0 queued",
		afterAChange: "revision 1, 0 old, 1 new, owed f, 0 queued",
	},
	{
		name: "StateOrphanedGone",
		ready: func(t *testing.T, database *store.Store, _ *Service) indexStepScene {
			const orphan = "CORE-1/orphan"
			if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
				return graphstore.Write(t.Context(), tx, []graphstore.Node{
					graphstore.ArtifactNode(orphan, "CORE", "", model.Actor{Kind: "user", ID: "alice"}, time.Now().UTC()),
				}, nil)
			}); err != nil {
				t.Fatalf("write the node of a document with no row: %v", err)
			}
			return indexStepScene{
				run: func(ctx context.Context) (bool, error) {
					err := graphcensus.StateOrphanedGone(ctx, database, orphan)
					if errors.Is(err, graphcensus.ErrNotOrphaned) {
						return false, nil
					}
					return err == nil, err
				},
				change: func(ctx context.Context, tx pgx.Tx) error {
					_, err := tx.Exec(ctx, `
						insert into artifacts (issue_key, project_key, slug, name, kind, created_by)
						values ('CORE-1', 'CORE', 'orphan', 'orphan.md', 'doc', '{"kind":"user","id":"alice"}')
					`)
					return err
				},
				stored: `select format('%s, stated gone %s times', state, (select count(*) from graph_tuples
						where from_kind = '` + graphstore.KindArtifact + `' and from_id = $1 and kind = '` + graphstore.AttributeState + `' and to_id = '` + graphstore.StateGone + `'))
					from graph_nodes where kind = '` + graphstore.KindArtifact + `' and id = $1`,
				args: []any{orphan},
			}
		},
		before:       "live, stated gone 0 times",
		after:        "gone, stated gone 1 times",
		afterAChange: "live, stated gone 0 times", idleOnAChange: true,
	},
}

func waitingDocument(t *testing.T, database *store.Store, service *Service) string {
	t.Helper()
	document := createOwedDocument(t, database, service, "CORE-1", "", "waiting", waitedOldText+waitedKeptText, "")
	settle(t, database, document)
	return document
}

func writeNextVersion(document string) func(ctx context.Context, tx pgx.Tx) error {
	return func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `
			insert into artifact_versions (artifact_id, number, markdown, authors) values ($1, 2, $2, '[{"kind":"user","id":"alice"}]')
		`, document, waitedNewText+waitedKeptText)
		return err
	}
}

func waitingComment(t *testing.T, database *store.Store) string {
	t.Helper()
	var comment string
	if err := database.Pool.QueryRow(t.Context(), `
		insert into comments (issue_key, author, body) values ('CORE-1', '{"kind":"user","id":"alice"}', $1) returning id::text
	`, waitedOldText).Scan(&comment); err != nil {
		t.Fatalf("write the comment: %v", err)
	}
	return comment
}

func editWaitingComment(comment string) func(ctx context.Context, tx pgx.Tx) error {
	return func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `update comments set body = $2, edited_at = now() where id = $1`, comment, waitedNewText)
		return err
	}
}

func waitingCommentScene(comment string, run func(ctx context.Context) (bool, error)) indexStepScene {
	return indexStepScene{
		run: run, change: editWaitingComment(comment),
		stored: `select format('revision %s, %s old, %s new, owed %s, %s queued', s.revision,
				count(b.block_id) filter (where b.excerpt like 'Old words%'), count(b.block_id) filter (where b.excerpt like 'New words%'),
				s.owed_at is not null, (select count(*) from block_grammar_owed where kind = 'comment' and id = $1::text::uuid))
			from comment_block_state s left join comment_blocks b on b.comment_id = s.comment_id
			where s.comment_id = $1::text::uuid group by s.comment_id`,
		args: []any{comment},
	}
}

func TestEachIndexStepWaitsForABusyIssueWithNoConnection(t *testing.T) {
	t.Parallel()
	for _, step := range waitingIndexSteps {
		for _, changed := range []bool{false, true} {
			name, after, acts := step.name, step.after, true
			if changed {
				name, after, acts = name+" of what changed meanwhile", step.afterAChange, !step.idleOnAChange
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				database, service := blockIndexService(t)
				scene := step.ready(t, database, service)
				requireStored := func(when, want string) {
					t.Helper()
					var stored string
					if err := database.Pool.QueryRow(t.Context(), scene.stored, scene.args...).Scan(&stored); err != nil {
						t.Fatalf("read what %s stored: %v", step.name, err)
					}
					if stored != want {
						t.Errorf("%s the database holds %q, want %q", when, stored, want)
					}
				}
				requireStored("before "+step.name, step.before)
				storetest.RequireWaitBehindWrite(t, database, store.IssueOwner("CORE-1"), step.name, func(ctx context.Context, tx pgx.Tx) error {
					requireStored("while "+step.name+" waits", step.before)
					if !changed {
						return nil
					}
					return scene.change(ctx, tx)
				}, func(ctx context.Context) error {
					acted, err := scene.run(ctx)
					if err == nil && acted != acts {
						err = fmt.Errorf("it answered %t, want %t", acted, acts)
					}
					return err
				})
				requireStored("after "+step.name, after)
			})
		}
	}
}
