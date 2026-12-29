package refs

import (
	"context"
	"fmt"
	"os"
	"slices"
	"strconv"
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

func zzForms(t *testing.T, kind ItemKind) map[string]string {
	t.Helper()
	tables, err := kind.tables()
	if err != nil {
		t.Fatal(err)
	}
	replies, _ := repliesFrom(kind).tables()
	owner, joins := `coalesce(a.project_key, ''), coalesce(a.slug, '')`, `
			left join lateral (
				select a.project_key, a.slug from artifacts a
				where r.issue_key is null and r.artifact_id is not null and a.id = r.artifact_id limit 1
			) a on true`
	if repliesFrom(kind) == ItemMessage {
		owner, joins = `'', ''`, ``
	}
	statusBody := "null::text"
	if kind == ItemComment {
		statusBody = `case when post.author->>'kind' = 'system' and post.author->>'id' = 'dispatch' then post.body end`
	}
	columns := `
		select r.id::text, b.node_id, b.block_id, b.excerpt, b.position is null, b.` + tables.item + `::text,
		       r.issue_key, ` + owner + `, r.replies_to_quote, r.replies_to_occurrence, ` + statusBody + `, ` + kind.postMarkColumns("post")
	visible := VisibleKind(string(kind), "b."+tables.item+"::text", "$2")
	laterals := `
		cross join lateral (select one.* from ` + tables.blocks + ` one where one.node_id = r.replies_to_block offset 0) b
		cross join lateral (select one.* from ` + tables.items + ` one where one.id = b.` + tables.item + ` offset 0) post` + joins
	return map[string]string{
		"1-old": columns + `
		from ` + replies.items + ` r
		join ` + tables.blocks + ` b on b.node_id = r.replies_to_block
		join ` + tables.items + ` post on post.id = b.` + tables.item + joins + `
		where r.id = any($1::uuid[]) and r.replies_to_block is not null
		  and ` + visible,
		"2-unnest": columns + `
		from unnest($1::uuid[]) named(id)
		cross join lateral (select one.* from ` + replies.items + ` one where one.id = named.id and one.replies_to_block is not null offset 0) r` + laterals + `
		where ` + visible,
		"3-any": columns + `
		from (select one.* from ` + replies.items + ` one where one.id = any($1::uuid[]) and one.replies_to_block is not null offset 0) r` + laterals + `
		where ` + visible,
	}
}

type zzRun struct {
	database *store.Store
	summary  []string
}

func (z *zzRun) measure(t *testing.T, scale, state string, kind ItemKind, replies int) {
	ctx := context.Background()
	cut := asof.CutAt(time.Now().Add(-30 * 24 * time.Hour))
	reader := VisibilityArg(model.Actor{Kind: "user", ID: "alice"})
	var ids []string
	if err := z.database.Pool.QueryRow(ctx, `select array_agg(md5('reply' || $1::text || g)::uuid::text) from generate_series(1, $2::int) g`,
		string(kind), replies).Scan(&ids); err != nil {
		t.Fatal(err)
	}
	forms := zzForms(t, kind)
	names := make([]string, 0, len(forms))
	for name := range forms {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, at := range []string{"cut", "present", "inbox at cut", "inbox at present"} {
		if strings.HasPrefix(at, "inbox") && kind == ItemMessage {
			continue
		}
		var want []string
		for _, name := range names {
			statement := forms[name]
			if strings.HasPrefix(at, "inbox") {
				statement = `with reply_ids(ids) as materialized (select $1::uuid[]) select * from (` +
					strings.ReplaceAll(statement, `$1::uuid[]`, `(select ids from reply_ids)::uuid[]`) + `) named`
			}
			if strings.HasSuffix(at, "cut") {
				bound, err := asof.Bind(statement, cut)
				if err != nil {
					t.Fatal(err)
				}
				statement = bound
			}
			label := fmt.Sprintf("%s | %s | %s | %s | %s", scale, state, kind, at, name)
			err := pgx.BeginFunc(ctx, z.database.Pool, func(tx pgx.Tx) error {
				if _, err := tx.Exec(ctx, `set local statement_timeout = '240s'`); err != nil {
					return err
				}
				var answered []string
				var took time.Duration
				for range 2 {
					start := time.Now()
					rows, err := tx.Query(ctx, statement, ids, reader)
					if err != nil {
						return err
					}
					answered, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (string, error) {
						values, err := row.Values()
						return fmt.Sprint(values), err
					})
					if err != nil {
						return err
					}
					took = time.Since(start)
					if took > 3*time.Second {
						break
					}
				}
				slices.Sort(answered)
				if want == nil {
					want = answered
				}
				same := slices.Equal(want, answered)
				rows, err := tx.Query(ctx, "explain (analyze, buffers) "+statement, ids, reader)
				if err != nil {
					return err
				}
				lines, err := pgx.CollectRows(rows, pgx.RowTo[string])
				if err != nil {
					return err
				}
				var buffers, execution, planning string
				for _, line := range lines {
					trimmed := strings.TrimSpace(line)
					if buffers == "" && strings.HasPrefix(trimmed, "Buffers:") {
						buffers = trimmed
					}
					if strings.HasPrefix(trimmed, "Execution Time:") {
						execution = trimmed
					}
					if strings.HasPrefix(trimmed, "Planning Time:") {
						planning = trimmed
					}
				}
				z.summary = append(z.summary, fmt.Sprintf("ZZ %s | rows %d same=%v | sent %.1f ms | %s | %s | %s", label, len(answered), same,
					float64(took.Microseconds())/1000, execution, planning, buffers))
				fmt.Printf("ZZPLAN %s\n", label)
				for _, line := range lines {
					if len(line) > 400 {
						line = line[:400]
					}
					fmt.Println("ZZP " + line)
				}
				return nil
			})
			if err != nil {
				z.summary = append(z.summary, fmt.Sprintf("ZZ %s | ERROR %v", label, err))
			}
		}
	}
}

func TestZZReplyBlocksRepro(t *testing.T) {
	ctx := context.Background()
	comments, err := strconv.Atoi(os.Getenv("ZZ_COMMENTS"))
	if err != nil {
		t.Skip("scratch")
	}
	half := os.Getenv("ZZ_HALF") != ""
	replies := 1000
	database := storetest.Open(t)
	z := &zzRun{database: database}
	defer func() {
		for _, line := range z.summary {
			fmt.Println(line)
		}
	}()
	tables := []string{"comments", "asks", "messages", "comment_blocks", "ask_blocks", "message_blocks", "graph_nodes", "events"}
	for _, table := range tables {
		replyBlockExec(t, database, `alter table `+table+` set (autovacuum_enabled = false)`)
		replyBlockExec(t, database, `alter table `+table+` disable trigger user`)
	}
	var version, buffers string
	if err := database.Pool.QueryRow(ctx, `select version(), current_setting('shared_buffers')`).Scan(&version, &buffers); err != nil {
		t.Fatal(err)
	}
	fmt.Println("ZZ", version, "shared_buffers", buffers)
	replyBlockExec(t, database, `insert into projects (key, name, default_assignee) values ('RBLOCK', 'RBLOCK', 'alice')`)
	replyBlockExec(t, database, `insert into issues (key, project_key, number, title, created_by, rank)
		values ('RBLOCK-1', 'RBLOCK', 1, 'Threads', '{"kind":"user","id":"alice"}', 'U')`)
	writes := strings.ReplaceAll(replyBlockWrites, `'A post.'`, `repeat('A post of words. ', 20)`)
	scale := fmt.Sprintf("%d comments", comments)
	others := comments / 5
	load := func(kind string, from, to, of int) {
		for at := from; at <= to; at += 50000 {
			replyBlockExec(t, database, replyBlockPosts+writes, []string{kind}, at, min(at+49999, to), of)
		}
	}
	started := time.Now()
	early := 3000
	if half {
		early = comments / 2
	}
	load("comment", 1, early, comments)
	load("ask", 1, min(early, others)/2+1000, others)
	load("message", 1, min(early, others)/2+1000, others)
	state := "early statistics"
	if half {
		state = "halfway statistics"
	} else {
		replyBlockExec(t, database, replyBlockReplies+writes, []string{"ask"}, replies)
		state = "statistics after the ask replies"
	}
	if err := testdb.ExecSetupMaintenance(ctx, database.Pool, `analyze`); err != nil {
		t.Fatal(err)
	}
	load("comment", early+1, comments, comments)
	load("ask", min(early, others)/2+1001, others, others)
	load("message", min(early, others)/2+1001, others, others)
	if half {
		replyBlockExec(t, database, replyBlockReplies+writes, []string{"ask"}, replies)
	}
	replyBlockExec(t, database, replyBlockReplies+writes, []string{"comment", "message"}, replies)
	fmt.Println("ZZ loaded in", time.Since(started))
	kinds := []ItemKind{ItemComment, ItemAsk, ItemMessage}
	for _, kind := range kinds {
		z.measure(t, scale, state, kind, replies)
	}
	if half {
		return
	}
	replyBlockExec(t, database, `select pg_clear_relation_stats('public', relname) from pg_class
		where relnamespace = 'public'::regnamespace and relname = any($1::text[])`, tables)
	replyBlockExec(t, database, `delete from pg_statistic where starelid in (
		select oid from pg_class where relnamespace = 'public'::regnamespace and relname = any($1::text[]))`, tables)
	for _, kind := range kinds {
		z.measure(t, scale, "no statistics", kind, replies)
	}
	if err := testdb.ExecSetupMaintenance(ctx, database.Pool, `vacuum analyze`); err != nil {
		t.Fatal(err)
	}
	for _, kind := range kinds {
		z.measure(t, scale, "current statistics", kind, replies)
	}
}
