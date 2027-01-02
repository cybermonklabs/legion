package refs

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
	"github.com/sjawhar/envoy/internal/explaintest"
)

type listedWrite struct {
	database                  *store.Store
	document, refKey, comment string
	at                        time.Time
	links                     int
}

type otherDocuments struct {
	count int
	named string
}

type listedStatistics int

const (
	noStatistics listedStatistics = iota
	ofTheRows
	ofNoRowYet
)

var namingEightEach = otherDocuments{2000, "1, 2, 3, 4, 5, 6, 7, 8"}

func TestTheWorkOfAWriteGrowsWithItsListsAlone(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for _, stored := range []struct {
		name        string
		links, most int
		others      otherDocuments
		statistics  listedStatistics
		control     func(listedWrite) explaintest.Statement
	}{
		{"a long list with statistics", 1500, 1500 * 1500 / 10, namingEightEach, ofTheRows, listedWrite.deleteNamingItsDocumentByAConstant},
		{"a long list without statistics", 1500, 1500 * 1500 / 10, namingEightEach, noStatistics, nil},
		{"a long list without statistics and no other document", 1500, 1500 * 1500 / 10, otherDocuments{0, "1"}, noStatistics, nil},
		{"a short list with statistics", 8, 500, namingEightEach, ofTheRows, nil},
		{"a short list without statistics", 8, 500, namingEightEach, noStatistics, listedWrite.deleteReadThroughItsTargets},
		{"a short list without statistics in a table small enough to read whole", 8, 5000, otherDocuments{100, namingEightEach.named}, noStatistics, nil},
		{"a short list without statistics among 20,000 rows of others", 8, 500, otherDocuments{10000, "1, 5"}, noStatistics, listedWrite.deleteComparingEachColumn},
		{"1,000 links in tables analyzed before their rows were committed", 1000, 1000 * 1000 / 10, otherDocuments{0, "1"}, ofNoRowYet, listedWrite.deletePlannedForEveryLength},
	} {
		t.Run(stored.name, func(t *testing.T) {
			t.Parallel()
			write := seedListedWrite(t, ctx, stored.links, stored.others, stored.statistics)
			for _, part := range []struct {
				name  string
				sent  []explaintest.Statement
				lists int
			}{
				{"the index of a document", write.documentIndex(t, ctx), 7},
				{"the references of a document", write.references(t, ctx), 5},
				{"the index of a comment", write.commentIndex(t, ctx), 3},
			} {
				for _, mode := range explaintest.PlanCacheModes {
					lists := 0
					for index, plan := range explaintest.ExplainEach(t, ctx, write.database.Pool, part.sent, mode) {
						statement := part.sent[index].SQL
						if !strings.Contains(statement, "unnest(") {
							continue
						}
						lists++
						handled := explaintest.RowsHandled(explaintest.Nodes(t, plan))
						if handled > float64(stored.most) {
							t.Errorf("%s under %s: %d links make this statement handle %.0f rows, more than %d\n%s\n%s",
								part.name, mode, stored.links, handled, stored.most, statement, explaintest.Outline(t, plan))
							continue
						}
						t.Logf("%s under %s: %.0f rows: %s", part.name, mode, handled, strings.Join(strings.Fields(statement)[:6], " "))
					}
					if lists < part.lists {
						t.Errorf("%s sends %d statements that take a list, want at least %d", part.name, lists, part.lists)
					}
				}
			}
			if stored.control == nil {
				return
			}
			plan := explaintest.ExplainEach(t, ctx, write.database.Pool, []explaintest.Statement{stored.control(write)}, "force_generic_plan")[0]
			if handled := explaintest.RowsHandled(explaintest.Nodes(t, plan)); handled <= float64(stored.most) {
				t.Errorf("the control handles %.0f rows, no more than %d, so this test cannot tell its plan:\n%s", handled, stored.most, explaintest.Outline(t, plan))
			}
		})
	}
}

func (w listedWrite) deleteNamingItsDocumentByAConstant() explaintest.Statement {
	blockIDs, kinds, toKinds, toIDs := pairColumns(listedPairs(1, w.links))
	return explaintest.Statement{SQL: `
		delete from block_refs r where r.artifact_id = $1::uuid and not exists (
			select 1 from unnest($2::text[], $3::text[], $4::text[], $5::text[]) as p (block_id, kind, to_kind, to_id)
			where p.block_id = r.block_id and p.kind = r.kind and p.to_kind = r.to_kind and p.to_id = r.to_id)
	`, Args: []any{w.document, blockIDs, kinds, toKinds, toIDs}}
}

func (w listedWrite) deletePlannedForEveryLength() explaintest.Statement {
	_, _, toKinds, toIDs := pairColumns(listedPairs(1, w.links))
	return explaintest.Statement{SQL: `
		with p as materialized (
			select 'artifact'::text as from_kind, $1::text as from_id, named.* from unnest($2::text[], $3::text[]) as named (to_kind, to_id))
		delete from refs r using p where ` + isNamedReference, Args: []any{w.document, toKinds, toIDs}}
}

func (w listedWrite) deleteComparingEachColumn() explaintest.Statement {
	_, _, toKinds, toIDs := pairColumns(listedPairs(1, w.links))
	return explaintest.Statement{SQL: `
		with p as materialized (
			select 'artifact'::text as from_kind, $1::text as from_id, named.* from unnest($2::text[], $3::text[]) as named (to_kind, to_id))
		delete from refs r using p
		where r.from_kind = p.from_kind and r.from_id = p.from_id and r.to_kind = p.to_kind and r.to_id = p.to_id
	`, Args: []any{w.document, toKinds, toIDs}}
}

func (w listedWrite) deleteReadThroughItsTargets() explaintest.Statement {
	_, _, _, toIDs := pairColumns(listedPairs(1, w.links))
	return explaintest.Statement{SQL: `
		delete from refs where from_kind = 'artifact' and from_id = $1 and to_kind = 'issue' and to_id = any($2::text[])
	`, Args: []any{w.document, toIDs}}
}

var listedTables = map[string]string{
	"document_blocks": "artifact_id", "document_block_texts": "artifact_id", "block_refs": "artifact_id", "refs": "from_id",
	"comment_blocks": "comment_id", "comment_block_refs": "comment_id",
}

func seedListedWrite(t *testing.T, ctx context.Context, links int, others otherDocuments, statistics listedStatistics) listedWrite {
	t.Helper()
	write := listedWrite{database: storetest.Open(t), at: time.Now().UTC().Truncate(time.Microsecond), links: links}
	for table := range listedTables {
		if _, err := write.database.Pool.Exec(ctx, fmt.Sprintf(`alter table %s set (autovacuum_enabled = off)`, table)); err != nil {
			t.Fatalf("keep %s from being analyzed on its own: %v", table, err)
		}
	}
	for _, table := range []string{"block_refs", "refs", "comment_block_refs"} {
		if _, err := write.database.Pool.Exec(ctx, fmt.Sprintf(`alter table %s disable trigger text_links_follow_insert,
			disable trigger text_links_follow_update, disable trigger text_links_follow_delete`, table)); err != nil {
			t.Fatalf("keep the links of %s out of text_links: %v", table, err)
		}
	}
	if err := pgx.BeginFunc(ctx, write.database.Pool, func(tx pgx.Tx) error {
		createReferenceProject(t, tx, "CORE")
		createReferenceIssue(t, tx, "CORE-1", "CORE")
		write.document, write.refKey = createReferenceArtifact(t, tx, "CORE-1", "CORE", "listed")
		write.comment = createReferenceComment(t, tx, "CORE-1")
		body := listedBody("Said", 1, links)
		if err := indexWritten(ctx, tx, ItemComment, write.comment, body, text.Origins{}, write.at, text.ExtractAt(body, text.Origins{})); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, fmt.Sprintf(`
			set local session_replication_role = replica;
			create temporary table source on commit drop as
				select md5('other document ' || d)::uuid::text as id, n from generate_series(1, %[5]d) d, unnest(array[%[6]s]) n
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
				select 'comment', case when id = '%[1]s' then '%[4]s' else id end, 'issue', 'CORE-' || n from source;
		`, write.document, links, write.refKey, write.comment, others.count, others.named)); err != nil {
			return err
		}
		if statistics == ofNoRowYet {
			for table := range listedTables {
				analyzeRelations(t, write.database, table)
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("store the document and the comment among %d other documents: %v", others.count, err)
	}
	for table, source := range listedTables {
		if statistics != ofTheRows {
			break
		}
		if _, err := write.database.Pool.Exec(ctx, fmt.Sprintf(`alter table %s alter %s set (n_distinct = -1)`, table, source)); err != nil {
			t.Fatalf("state that each source has one row of %s: %v", table, err)
		}
		analyzeRelations(t, write.database, table)
	}
	var analyzed int
	if err := write.database.Pool.QueryRow(ctx, `select count(distinct tablename) from pg_stats where schemaname = 'public' and tablename = any($1)`,
		slices.Collect(maps.Keys(listedTables))).Scan(&analyzed); err != nil {
		t.Fatalf("count the tables with statistics: %v", err)
	}
	if want := map[listedStatistics]int{ofTheRows: len(listedTables)}[statistics]; analyzed != want {
		t.Fatalf("%d of the write's tables have statistics, want %d", analyzed, want)
	}
	return write
}

func listedBody(words string, from, to int) string {
	var body strings.Builder
	for number := from; number <= to; number++ {
		fmt.Fprintf(&body, "%s in dispatch://CORE-%d, paragraph %d.\n\n", words, number, number)
	}
	return body.String()
}

func listedPairs(from, to int) []blockPair {
	pairs := make([]blockPair, 0, to-from+1)
	for number := from; number <= to; number++ {
		pairs = append(pairs, blockPair{
			blockID: fmt.Sprintf("b%d", number), kind: graphstore.LinkMentions, target: Target{Kind: "issue", ID: fmt.Sprintf("CORE-%d", number)},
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

func (w listedWrite) documentIndex(t *testing.T, ctx context.Context) []explaintest.Statement {
	t.Helper()
	half := w.links / 2
	position := int64(7)
	indexing := BlockIndexing{
		artifactID: w.document, refKey: w.refKey, version: 2, versionAt: w.at, form: versions.HeadForm,
		won: true, part: true, namesSurvivingRows: true,
		dropped: listedPairs(1, half), pairs: listedPairs(half+1, half+w.links),
	}
	var candidates []respellCandidate
	for index, pair := range indexing.pairs {
		link := indexedLink{blockPair: pair, createdAt: w.at, sourceSeq: &position, named: true}
		indexing.planned = append(indexing.planned, link)
		if index >= half {
			continue
		}
		indexing.copied = append(indexing.copied, link)
		if index%2 == 0 {
			indexing.rehomed = append(indexing.rehomed, link)
		}
		indexing.respelledIDs = append(indexing.respelledIDs, pair.blockID)
		indexing.respelledSums, indexing.respelledExcerpts = append(indexing.respelledSums, "sum"), append(indexing.respelledExcerpts, "An excerpt.")
		candidates = append(candidates, respellCandidate{block: pmdoc.BlockOffset{ID: pair.blockID}, body: "The text.", storedAt: 1})
	}
	tx, err := w.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	read := &explaintest.RecordedTx{Tx: tx}
	if _, err := respelledBlocks(ctx, read, versions.HeadForm, w.document, candidates); err != nil {
		t.Fatalf("read the blocks that are only respelled: %v", err)
	}
	return append(sentBy(t, ctx, indexing.Queue), read.Holding(t, "document_block_history"))
}

func (w listedWrite) references(t *testing.T, ctx context.Context) []explaintest.Statement {
	t.Helper()
	half := w.links / 2
	held := make([]Target, 0, w.links)
	excerpts := make(map[Target]model.GraphExcerpt, w.links)
	record := ExcerptRecord{fromID: w.document, version: 3, excerpts: excerpts}
	for _, pair := range listedPairs(1, w.links) {
		held = append(held, pair.target)
	}
	for _, pair := range listedPairs(half+1, half+w.links) {
		excerpts[pair.target] = model.GraphExcerpt{BlockID: pair.blockID, Text: "An excerpt."}
		record.differing = append(record.differing, pair.target)
	}
	body := listedBody("See it", half+1, half+w.links)
	replacement := PlanReplaceFrom(held, "artifact", w.document, text.Refs(text.ExtractAt(body, text.Origins{})), nil)
	return sentBy(t, ctx, func(b *store.WriteBatch) {
		replacement.QueueWithExcerpts(b, 2, excerpts)
		QueueRecordExcerpts(b, w.document, 2, excerpts)
		record.Queue(b)
	})
}

func (w listedWrite) commentIndex(t *testing.T, ctx context.Context) []explaintest.Statement {
	t.Helper()
	half := w.links / 2
	index, err := ReadItemIndex(ctx, w.database.Pool, ItemComment, w.comment)
	if err != nil {
		t.Fatalf("read the comment's block index: %v", err)
	}
	body := listedBody("Said", half+1, half+w.links)
	indexing, err := PlanItemIndex(index, ItemComment, w.comment, body, text.Origins{}, w.at, text.ExtractAt(body, text.Origins{}), nil)
	if err != nil {
		t.Fatalf("plan the comment's block index: %v", err)
	}
	if len(indexing.kept) != half || len(indexing.dropped) != half || len(indexing.pairs) != w.links {
		t.Fatalf("the edit keeps %d blocks, drops %d links and holds %d, want %d, %d and %d",
			len(indexing.kept), len(indexing.dropped), len(indexing.pairs), half, half, w.links)
	}
	if _, err := w.database.Pool.Exec(ctx, `update comments set body = $2 where id = $1::uuid`, w.comment, body); err != nil {
		t.Fatalf("write the comment's words: %v", err)
	}
	return sentBy(t, ctx, indexing.Queue)
}
