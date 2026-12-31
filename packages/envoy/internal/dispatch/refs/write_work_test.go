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

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
	"github.com/sjawhar/envoy/internal/explaintest"
)

var longWriteLinks = 2 * zzNumber("ZZ_LINKS")

func zzNumber(name string) int {
	number, err := strconv.Atoi(os.Getenv(name))
	if err != nil {
		panic(err)
	}
	return number
}

type longWrite struct {
	database                  *store.Store
	document, refKey, comment string
	at                        time.Time
}

func TestZZShortWrite(t *testing.T) {
	ctx := context.Background()
	long := seedLongWrite(t, ctx)
	for _, write := range []struct {
		name string
		sent []explaintest.Statement
	}{
		{"document-index", long.documentIndex(t, ctx)},
		{"document-references", long.references(t, ctx)},
		{"comment-index", long.commentIndex(t, ctx)},
	} {
		tx, err := long.database.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		var first, later float64
		for index, statement := range write.sent {
			var took []float64
			for run := 0; run < 60; run++ {
				if _, err := tx.Exec(ctx, "savepoint one"); err != nil {
					t.Fatal(err)
				}
				start := time.Now()
				if _, err := tx.Exec(ctx, statement.SQL, statement.Args...); err != nil {
					t.Fatalf("%v\n%s", err, statement.SQL)
				}
				took = append(took, float64(time.Since(start).Microseconds())/1000)
				if _, err := tx.Exec(ctx, "rollback to savepoint one"); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := tx.Exec(ctx, statement.SQL, statement.Args...); err != nil {
				t.Fatal(err)
			}
			one, early, late := took[0], zzMedian(took[1:5]), zzMedian(took[10:])
			first, later = first+early, later+late
			fmt.Printf("SHORT %s links=%s stats=%s %s %d first=%.2f early=%.2f late=%.2f %s\n", os.Getenv("ZZ_TREE"), os.Getenv("ZZ_LINKS"), os.Getenv("ZZ_STATS"),
				write.name, index, one, early, late, zzName(statement.SQL))
		}
		fmt.Printf("SHORT-SUM %s links=%s stats=%s %s statements=%d early=%.2f late=%.2f\n", os.Getenv("ZZ_TREE"), os.Getenv("ZZ_LINKS"), os.Getenv("ZZ_STATS"),
			write.name, len(write.sent), first, later)
		if err := tx.Rollback(ctx); err != nil {
			t.Fatal(err)
		}
		if os.Getenv("ZZ_LINKS") != "3" {
			continue
		}
		for _, mode := range explaintest.PlanCacheModes {
			for index, plan := range explaintest.ExplainEach(t, ctx, long.database.Pool, write.sent, mode) {
				if statement := write.sent[index].SQL; strings.Contains(statement, "unnest(") || strings.Contains(statement, "delete from refs") {
					fmt.Printf("PLAN %s stats=%s %s %d %s %s\n%s\n", os.Getenv("ZZ_TREE"), os.Getenv("ZZ_STATS"), write.name, index, mode, zzName(statement), explaintest.Outline(t, plan))
				}
			}
		}
	}
	var made, edited []float64
	for n := 0; n < 150; n++ {
		var id string
		var tookMade, tookEdited time.Duration
		if err := pgx.BeginFunc(ctx, long.database.Pool, func(tx pgx.Tx) error {
			id = createReferenceComment(t, tx, "CORE-1")
			start := time.Now()
			body := longBody("Said", 1, longWriteLinks)
			_, err := IndexItem(ctx, tx, ItemComment, id, body, text.Origins{}, long.at, text.ExtractAt(body, text.Origins{}), nil)
			tookMade = time.Since(start)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		if err := pgx.BeginFunc(ctx, long.database.Pool, func(tx pgx.Tx) error {
			start := time.Now()
			body := longBody("Said", longWriteLinks/2+1, longWriteLinks/2+longWriteLinks)
			_, err := IndexItem(ctx, tx, ItemComment, id, body, text.Origins{}, long.at.Add(time.Minute), text.ExtractAt(body, text.Origins{}), nil)
			tookEdited = time.Since(start)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		made, edited = append(made, float64(tookMade.Microseconds())/1000), append(edited, float64(tookEdited.Microseconds())/1000)
	}
	fmt.Printf("ITEM %s links=%s stats=%s made=%.2f edited=%.2f\n", os.Getenv("ZZ_TREE"), os.Getenv("ZZ_LINKS"), os.Getenv("ZZ_STATS"), zzMedian(made[20:]), zzMedian(edited[20:]))
}

func zzMedian(values []float64) float64 {
	sorted := slices.Sorted(slices.Values(values))
	return sorted[len(sorted)/2]
}

func zzName(statement string) string {
	words := strings.Fields(statement)
	for index, word := range words {
		if index+2 < len(words) && (word == "delete" || word == "update" && words[index+1] != "set" || word == "insert") {
			return strings.Join(words[index:index+3], " ")
		}
	}
	return strings.Join(words[:min(5, len(words))], " ")
}

func seedLongWrite(t *testing.T, ctx context.Context) longWrite {
	t.Helper()
	long := longWrite{database: storetest.Open(t), at: time.Now().UTC().Truncate(time.Microsecond)}
	if err := pgx.BeginFunc(ctx, long.database.Pool, func(tx pgx.Tx) error {
		createReferenceProject(t, tx, "CORE")
		createReferenceIssue(t, tx, "CORE-1", "CORE")
		long.document, long.refKey = createReferenceArtifact(t, tx, "CORE-1", "CORE", "long")
		long.comment = createReferenceComment(t, tx, "CORE-1")
		body := longBody("Said", 1, longWriteLinks)
		_, err := IndexItem(ctx, tx, ItemComment, long.comment, body, text.Origins{}, long.at, text.ExtractAt(body, text.Origins{}), nil)
		return err
	}); err != nil {
		t.Fatalf("store the document and the comment: %v", err)
	}
	if err := pgx.BeginFunc(ctx, long.database.Pool, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, fmt.Sprintf(`
			set local session_replication_role = replica;
			create temporary table source on commit drop as
				select md5('short document ' || d)::uuid::text as id, n from generate_series(1, 2000) d, generate_series(1, 8) n
				union all
				select '%[1]s'::text, n from generate_series(1, %[2]d) n;
			insert into document_blocks (artifact_id, block_id, node_id, type, text_sha256, excerpt, changed_version, changed_at)
				select id::uuid, 'b' || n, id || '#b' || n, 'paragraph', '', '', 1, now() from source;
			insert into document_block_texts (artifact_id, block_id, version, text)
				select id::uuid, 'b' || n, 1, 'The text.' from source;
			insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
				select 'block', '%[3]s#b' || n, 'paragraph', 'project', 'live', now(), '{"kind":"user","id":"alice"}', 0
				from generate_series(1, 2 * %[2]d) n;
			insert into block_refs (artifact_id, block_id, from_node, to_kind, to_id, kind, created_version)
				select id::uuid, 'b' || n, id || '#b' || n, 'issue', 'CORE-' || n, 'mentions', 1 from source;
			insert into refs (from_kind, from_id, to_kind, to_id)
				select 'artifact', id, 'issue', 'CORE-' || n from source;
			insert into comment_blocks (comment_id, block_id, node_id, position, type, text_sha256, excerpt, changed_revision, changed_at)
				select id::uuid, 'b' || n, id || '#b' || n, n, 'paragraph', '', '', 1, now() from source where id <> '%[1]s';
			insert into comment_block_refs (comment_id, block_id, from_node, to_kind, to_id, kind)
				select id::uuid, 'b' || n, id || '#b' || n, 'issue', 'CORE-' || n, 'mentions' from source where id <> '%[1]s';
			insert into refs (from_kind, from_id, to_kind, to_id)
				select 'comment', id, 'issue', 'CORE-' || n from source where id <> '%[1]s';
		`, long.document, longWriteLinks, long.refKey))
		return err
	}); err != nil {
		t.Fatalf("store the long document among 2,000 short ones: %v", err)
	}
	if os.Getenv("ZZ_STATS") == "yes" {
		expectOneRowForEachSource(t, ctx, long.database)
	}
	return long
}

func expectOneRowForEachSource(t *testing.T, ctx context.Context, database *store.Store) {
	t.Helper()
	for _, column := range []string{
		"document_blocks.artifact_id", "document_block_texts.artifact_id", "block_refs.artifact_id", "refs.from_id",
		"comment_blocks.comment_id", "comment_block_refs.comment_id",
	} {
		table, name, _ := strings.Cut(column, ".")
		if _, err := database.Pool.Exec(ctx, fmt.Sprintf(`alter table %s alter %s set (n_distinct = -1)`, table, name)); err != nil {
			t.Fatalf("state that each %s has one row: %v", column, err)
		}
		analyzeRelations(t, database, table)
	}
}

func longBody(words string, from, to int) string {
	var body strings.Builder
	for number := from; number <= to; number++ {
		fmt.Fprintf(&body, "%s in dispatch://CORE-%d, paragraph %d.\n\n", words, number, number)
	}
	return body.String()
}

func longPairs(from, to int) []blockPair {
	pairs := make([]blockPair, 0, to-from+1)
	for number := from; number <= to; number++ {
		pairs = append(pairs, blockPair{
			blockID: fmt.Sprintf("b%d", number), kind: "mentions", target: Target{Kind: "issue", ID: fmt.Sprintf("CORE-%d", number)},
		})
	}
	return pairs
}

func sentBy(t *testing.T, ctx context.Context, queue func(*store.WriteBatch)) []explaintest.Statement {
	t.Helper()
	return explaintest.BatchedBy(t, func(tx pgx.Tx) error {
		return store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
			queue(b)
			return nil
		})
	})
}

func (l longWrite) documentIndex(t *testing.T, ctx context.Context) []explaintest.Statement {
	t.Helper()
	half := longWriteLinks / 2
	position := int64(7)
	indexing := BlockIndexing{
		artifactID: l.document, refKey: l.refKey, version: 2, versionAt: l.at, form: versions.HeadForm,
		won: true, part: true, namesSurvivingRows: true,
		dropped: longPairs(1, half), pairs: longPairs(half+1, half+longWriteLinks),
	}
	var candidates []respellCandidate
	for index, pair := range indexing.pairs {
		link := indexedLink{blockPair: pair, createdAt: l.at, sourceSeq: &position, named: true}
		indexing.planned = append(indexing.planned, link)
		if index >= half {
			continue
		}
		indexing.copied, indexing.rehomed = append(indexing.copied, link), append(indexing.rehomed, link)
		indexing.respelledIDs = append(indexing.respelledIDs, pair.blockID)
		indexing.respelledSums, indexing.respelledExcerpts = append(indexing.respelledSums, "sum"), append(indexing.respelledExcerpts, "An excerpt.")
		candidates = append(candidates, respellCandidate{block: pmdoc.BlockOffset{ID: pair.blockID}, body: "The text.", storedAt: 1})
	}
	tx, err := l.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	read := &explaintest.RecordedTx{Tx: tx}
	if _, err := respelledBlocks(ctx, read, versions.HeadForm, l.document, candidates); err != nil {
		t.Fatalf("read the blocks that are only respelled: %v", err)
	}
	return append(sentBy(t, ctx, indexing.Queue), read.Holding(t, "document_block_history"))
}

func (l longWrite) references(t *testing.T, ctx context.Context) []explaintest.Statement {
	t.Helper()
	half := longWriteLinks / 2
	held := make([]Target, 0, longWriteLinks)
	excerpts := make(map[Target]model.GraphExcerpt, longWriteLinks)
	record := ExcerptRecord{fromID: l.document, version: 3, excerpts: excerpts}
	for _, pair := range longPairs(1, longWriteLinks) {
		held = append(held, pair.target)
	}
	for _, pair := range longPairs(half+1, half+longWriteLinks) {
		excerpts[pair.target] = model.GraphExcerpt{BlockID: pair.blockID, Text: "An excerpt."}
		record.differing = append(record.differing, pair.target)
	}
	body := longBody("See it", half+1, half+longWriteLinks)
	replacement := PlanReplaceFrom(held, "artifact", l.document, text.Refs(text.ExtractAt(body, text.Origins{})), nil)
	return sentBy(t, ctx, func(b *store.WriteBatch) {
		replacement.QueueWithExcerpts(b, 2, excerpts)
		QueueRecordExcerpts(b, l.document, 2, excerpts)
		record.Queue(b)
	})
}

func (l longWrite) commentIndex(t *testing.T, ctx context.Context) []explaintest.Statement {
	t.Helper()
	half := longWriteLinks / 2
	index, err := ReadItemIndex(ctx, l.database.Pool, ItemComment, l.comment)
	if err != nil {
		t.Fatalf("read the comment's block index: %v", err)
	}
	body := longBody("Said", half+1, half+longWriteLinks)
	indexing, err := PlanItemIndex(index, ItemComment, l.comment, body, text.Origins{}, l.at, text.ExtractAt(body, text.Origins{}), nil)
	if err != nil {
		t.Fatalf("plan the comment's block index: %v", err)
	}
	if len(indexing.kept) != half || len(indexing.dropped) != half || len(indexing.pairs) != longWriteLinks {
		t.Fatalf("the edit keeps %d blocks, drops %d links and holds %d, want %d, %d and %d",
			len(indexing.kept), len(indexing.dropped), len(indexing.pairs), half, half, longWriteLinks)
	}
	return sentBy(t, ctx, indexing.Queue)
}
