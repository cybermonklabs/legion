//go:build testhooks

package rest_test

import (
	"context"
	"crypto/sha256"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/listseed"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

type listSeedCommitDB struct {
	listseed.DB
	afterCommit func(context.Context) error
}

func (d listSeedCommitDB) Begin(ctx context.Context) (pgx.Tx, error) {
	tx, err := d.DB.Begin(ctx)
	if err != nil {
		return nil, err
	}
	return listSeedCommitTx{Tx: tx, afterCommit: d.afterCommit}, nil
}

type listSeedCommitTx struct {
	pgx.Tx
	afterCommit func(context.Context) error
}

func (tx listSeedCommitTx) Commit(ctx context.Context) error {
	if err := tx.Tx.Commit(ctx); err != nil {
		return err
	}
	return tx.afterCommit(ctx)
}

func TestTheListSeedPublishesQuotedSourcesWithTheirBlocksBeforeIndexing(t *testing.T) {
	t.Parallel()
	for _, indexBetweenCommits := range []bool{true, false} {
		name := "index after seed"
		if indexBetweenCommits {
			name = "index between seed commits"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			ctx := context.Background()
			sources := []struct {
				id, body string
			}{
				{listseed.ID("issue-comment", 1), "Comment 1 on the issue."},
				{listseed.ID("document-comment", 1), "Comment 1 on the document."},
			}
			published := make(map[string]bool)
			indexSource := func(ctx context.Context, id string) error {
				owed, err := refs.OwedItemBlocks(ctx, database.Pool, 100)
				if err != nil {
					return fmt.Errorf("list the source's owed index: %w", err)
				}
				discovered := false
				for _, item := range owed {
					if item.Kind == refs.ItemComment && item.ID == id {
						discovered = true
						break
					}
				}
				if !discovered {
					return fmt.Errorf("the ordinary block index scanner did not discover source %s", id)
				}
				indexed, err := refs.IndexOwedItemBlocks(ctx, database.Pool,
					refs.OwedItemBlock{Kind: refs.ItemComment, ID: id}, text.Origins{})
				if err != nil {
					return fmt.Errorf("index source %s: %w", id, err)
				}
				if !indexed {
					return fmt.Errorf("source %s owed no first block index", id)
				}
				return nil
			}
			seedDB := listSeedCommitDB{DB: database.Pool, afterCommit: func(ctx context.Context) error {
				for _, source := range sources {
					if _, seen := published[source.id]; seen {
						continue
					}
					var visible, blockVisible, indexOwed bool
					if err := database.Pool.QueryRow(ctx, `
						select exists (select 1 from comments where id = $1::uuid),
						       exists (select 1 from comment_blocks where comment_id = $1::uuid and block_id = 'b1'),
						       exists (select 1 from comment_block_state where comment_id = $1::uuid and owed_at is not null)
					`, source.id).Scan(&visible, &blockVisible, &indexOwed); err != nil {
						return fmt.Errorf("read committed source %s: %w", source.id, err)
					}
					if !visible {
						continue
					}
					if !indexOwed {
						return fmt.Errorf("source %s first became visible without its owed block index", source.id)
					}
					published[source.id] = blockVisible
					if indexBetweenCommits {
						if err := indexSource(ctx, source.id); err != nil {
							return err
						}
					}
				}
				return nil
			}}
			sizes := listseed.Sizes{Sessions: 2, Asks: 5, IssueComments: 1, DocumentComments: 1}
			corpus, err := listseed.Seed(ctx, seedDB, sizes)
			if err != nil {
				t.Fatalf("seed with the real block indexer: %v", err)
			}
			if len(corpus.IssueComments) != 1 || corpus.IssueComments[0] != sources[0].id ||
				len(corpus.DocumentComments) != 1 || corpus.DocumentComments[0] != sources[1].id {
				t.Fatalf("corpus comments = %v, %v; want %s, %s",
					corpus.IssueComments, corpus.DocumentComments, sources[0].id, sources[1].id)
			}
			for _, source := range sources {
				if !indexBetweenCommits {
					if err := indexSource(ctx, source.id); err != nil {
						t.Fatal(err)
					}
				}
				if blockVisible, indexed := published[source.id]; !indexed || !blockVisible {
					t.Errorf("source %s first became visible with b1 = %v, observed = %v; want both true", source.id, blockVisible, indexed)
				}
				var body, nodeID, blockType, sum, excerpt, blockText, stateSum string
				var position, changedRevision, revision, nextBlock, blockCount, refCount int
				var createdAt, blockCreatedAt, madeAt, changedAt time.Time
				var current, settled bool
				if err := database.Pool.QueryRow(ctx, `
					select c.body, c.created_at, b.node_id, b.position, b.type, b.text_sha256, b.excerpt,
					       b.created_at, b.made_at, b.changed_revision, b.changed_at, b.removed_at is null,
					       bt.text, s.revision, s.next_block, s.body_sha256, s.owed_at is null,
					       (select count(*) from comment_blocks all_blocks where all_blocks.comment_id = c.id),
					       (select count(*) from refs r where r.from_kind = 'comment' and r.from_id = c.id::text)
					         + (select count(*) from comment_block_refs br where br.comment_id = c.id)
					from comments c
					join comment_blocks b on b.comment_id = c.id and b.block_id = 'b1'
					join comment_block_texts bt on bt.comment_id = c.id and bt.block_id = 'b1' and bt.revision = 1
					join comment_block_state s on s.comment_id = c.id
					where c.id = $1::uuid
				`, source.id).Scan(&body, &createdAt, &nodeID, &position, &blockType, &sum, &excerpt,
					&blockCreatedAt, &madeAt, &changedRevision, &changedAt, &current, &blockText,
					&revision, &nextBlock, &stateSum, &settled, &blockCount, &refCount); err != nil {
					t.Fatalf("read indexed source %s: %v", source.id, err)
				}
				wantNode := "comment/" + source.id + "#b1"
				wantSum := fmt.Sprintf("%x", sha256.Sum256([]byte(source.body)))
				if body != source.body || excerpt != source.body || blockText != source.body || nodeID != wantNode || sum != wantSum {
					t.Errorf("source %s body/block = (%q, %q, %q, %q, %q); want (%q, %q, %q, %q, %q)",
						source.id, body, excerpt, blockText, nodeID, sum, source.body, source.body, source.body, wantNode, wantSum)
				}
				if position != 0 || blockType != "paragraph" || changedRevision != 1 || !current || blockCount != 1 || refCount != 0 {
					t.Errorf("source %s block = position %d, type %q, changed revision %d, current %v, count %d, refs %d; want 0, paragraph, 1, true, 1, 0",
						source.id, position, blockType, changedRevision, current, blockCount, refCount)
				}
				writtenAt := listseed.Epoch.Add(time.Second)
				if !createdAt.Equal(writtenAt) || !blockCreatedAt.Equal(listseed.Epoch) || !madeAt.Equal(listseed.Epoch) || !changedAt.Equal(writtenAt) {
					t.Errorf("source %s times = created %s, block created %s, made %s, changed %s; want %s, %s, %s, %s",
						source.id, createdAt, blockCreatedAt, madeAt, changedAt, writtenAt, listseed.Epoch, listseed.Epoch, writtenAt)
				}
				if revision != 1 || nextBlock != 2 || stateSum != wantSum || !settled {
					t.Errorf("source %s state = revision %d, next block %d, body sum %q, settled %v; want 1, 2, %q, true",
						source.id, revision, nextBlock, stateSum, settled, wantSum)
				}
				if indexed, err := refs.IndexOwedItemBlocks(ctx, database.Pool,
					refs.OwedItemBlock{Kind: refs.ItemComment, ID: source.id}, text.Origins{}); err != nil || indexed {
					t.Errorf("index source %s again = %v, %v; want false, nil", source.id, indexed, err)
				}
			}
		})
	}
}
