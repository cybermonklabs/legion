package refs

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

func probe(t *testing.T, database *store.Store, statement string, args ...any) (string, []string) {
	t.Helper()
	ctx := context.Background()
	var lines []string
	if err := storetest.WithoutStatementTimeout(ctx, database.Pool, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, "explain (analyze, buffers, timing off) "+statement, args...)
		if err != nil {
			return err
		}
		lines, err = pgx.CollectRows(rows, pgx.RowTo[string])
		return err
	}); err != nil {
		return "ERROR " + err.Error(), nil
	}
	total := ""
	for _, line := range lines {
		if strings.Contains(line, "Buffers:") {
			total = strings.TrimSpace(line)
			break
		}
	}
	return total + " | " + lines[len(lines)-1], lines
}

func TestZZProbe(t *testing.T) {
	const posts, early, replies = 5000, 200, 100
	ctx := context.Background()
	database := storetest.Open(t)
	kinds := []string{string(ItemComment), string(ItemAsk), string(ItemMessage)}
	for _, table := range []string{"comments", "asks", "messages", "comment_blocks", "ask_blocks", "message_blocks", "graph_nodes", "events"} {
		replyBlockExec(t, database, `alter table `+table+` set (autovacuum_enabled = false)`)
	}
	replyBlockExec(t, database, `insert into projects (key, name, default_assignee) values ('RBLOCK', 'RBLOCK', 'alice')`)
	replyBlockExec(t, database, `insert into issues (key, project_key, number, title, created_by, rank)
		values ('RBLOCK-1', 'RBLOCK', 1, 'Threads', '{"kind":"user","id":"alice"}', 'U')`)
	replyBlockExec(t, database, replyBlockPosts+replyBlockWrites, kinds, 1, early, posts)
	if err := testdb.ExecSetupMaintenance(ctx, database.Pool, `analyze`); err != nil {
		t.Fatal(err)
	}
	replyBlockExec(t, database, replyBlockPosts+replyBlockWrites, kinds, early+1, posts, posts)
	replyBlockExec(t, database, replyBlockReplies+replyBlockWrites, kinds, replies)
	cut := asof.CutAt(time.Now().Add(-30 * 24 * time.Hour))
	reader := VisibilityArg(model.Actor{Kind: "user", ID: "alice"})
	for _, state := range []string{"statistics of a load's start", "statistics of now"} {
		if state == "statistics of now" {
			if err := testdb.ExecSetupMaintenance(ctx, database.Pool, `analyze`); err != nil {
				t.Fatal(err)
			}
		}
		for _, kind := range []ItemKind{ItemComment, ItemAsk, ItemMessage} {
			statement, err := ReplyBlocksStatement(kind)
			if err != nil {
				t.Fatal(err)
			}
			tables, _ := kind.tables()
			replyTable, _ := repliesFrom(kind).tables()
			from := strings.Index(statement, "from unnest($1::uuid[]) named(id)")
			tail := `offset 0) post`
			end := strings.Index(statement, tail) + len(tail)
			where := strings.LastIndex(statement, "where "+VisibleKind(string(kind), "b."+tables.item+"::text", "$2"))
			if from < 0 || end < from || where < end {
				t.Fatal("the statement has another form")
			}
			build := func(source, condition string) string {
				return statement[:from] + source + statement[end:where] + "where " + condition + strings.TrimPrefix(statement[where:], "where ")
			}
			named := "r.id = any($1::uuid[]) and r.replies_to_block is not null and "
			variants := []struct{ name, text string }{
				{"every lookup by id", statement},
				{"old", build("from "+replyTable.items+" r join "+tables.blocks+" b on b.node_id = r.replies_to_block join "+tables.items+" post on post.id = b."+tables.item, named)},
				{"the post by id", build("from "+replyTable.items+" r join "+tables.blocks+" b on b.node_id = r.replies_to_block cross join lateral (select one.* from "+tables.items+" one where one.id = b."+tables.item+" offset 0) post", named)},
				{"the block and the post by id", build("from "+replyTable.items+" r cross join lateral (select one.* from "+tables.blocks+" one where one.node_id = r.replies_to_block offset 0) b cross join lateral (select one.* from "+tables.items+" one where one.id = b."+tables.item+" offset 0) post", named)},
				{"replies first, then the post by id", build("from (select one.* from "+replyTable.items+" one where one.id = any($1::uuid[]) and one.replies_to_block is not null offset 0) r join "+tables.blocks+" b on b.node_id = r.replies_to_block cross join lateral (select one.* from "+tables.items+" one where one.id = b."+tables.item+" offset 0) post", "")},
			}
			var ids []string
			if err := database.Pool.QueryRow(ctx, `select array_agg(md5('reply' || $1::text || g)::uuid::text) from generate_series(1, $2::int) g`,
				string(kind), replies).Scan(&ids); err != nil {
				t.Fatal(err)
			}
			for _, variant := range variants {
				bound, err := asof.Bind(variant.text, cut)
				if err != nil {
					t.Fatal(variant.name, err)
				}
				atCut, plan := probe(t, database, bound, ids, reader)
				now, _ := probe(t, database, variant.text, ids, reader)
				fmt.Printf("PROBE %s, %s, %s\n    cut: %s\n    now: %s\n", state, kind, variant.name, atCut, now)
				if state != "statistics of now" && variant.name != "old" {
					for i, line := range plan {
						if i < 150 {
							fmt.Printf("PLAN %.150s\n", line)
						}
					}
				}
			}
		}
	}
}
