package refs

import (
	"context"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
	"github.com/sjawhar/envoy/internal/explaintest"
)

// citingTexts is a document and a comment whose paragraphs each cite one issue.
type citingTexts struct {
	tx                pgx.Tx
	document, comment string
}

const documentLinks, documentReferences, commentLinks, commentReferences = "the document's links", "the document's references", "the comment's links", "the comment's references"

func createCitedIssues(t *testing.T, tx pgx.Tx, count int) {
	t.Helper()
	createReferenceProject(t, tx, "CORE")
	if _, err := tx.Exec(context.Background(), `insert into issues (key, project_key, number, title, created_by, rank)
		select 'CORE-' || n, 'CORE', n, 'Issue', '{"kind":"user","id":"alice"}', lpad(n::text, 6, '0') from generate_series(1, $1::int) n`, count); err != nil {
		t.Fatalf("create %d issues: %v", count, err)
	}
}

func createCitingTexts(t *testing.T, tx pgx.Tx, issue string) citingTexts {
	t.Helper()
	document, _ := createReferenceArtifact(t, tx, issue, "CORE", "notes")
	return citingTexts{tx: tx, document: document, comment: createReferenceComment(t, tx, issue)}
}

// save writes a version of both texts, whose paragraph b<n> cites the issue of the nth number, and hands each of its
// four writes to write by name.
func (c citingTexts) save(t *testing.T, version int, issues []int, write func(name string, queue func() error)) {
	t.Helper()
	ctx, origins := context.Background(), text.NewOrigins("https://dispatch.example")
	parts := []part{{"last", "paragraph", "Nothing is cited here."}}
	for index, issue := range issues {
		parts = append(parts, part{"b" + strconv.Itoa(index+1), "paragraph", "Here dispatch://CORE-" + strconv.Itoa(issue) + " is cited."})
	}
	body, blocks := documentOf(parts)
	located := text.ExtractAt(body, origins)
	write(documentLinks, func() error {
		_, _, stated, err := IndexBlocks(ctx, c.tx, versions.HeadForm, c.document, version, time.Now(), body, blocks, located, nil, origins, TypedFacts{})
		if err != nil {
			return err
		}
		return graphstore.Caused(ctx, c.tx, stated, graphstore.NoEvent)
	})
	write(documentReferences, func() error {
		replacement, err := PlanReplace(ctx, c.tx, "artifact", c.document, text.Refs(located), nil)
		if err != nil {
			return err
		}
		return store.RunWrite(ctx, c.tx, func(b *store.WriteBatch) error {
			replacement.QueueWithExcerpts(b, version, map[Target]model.GraphExcerpt{{Kind: "issue", ID: "CORE-1"}: {BlockID: "b1", Text: "Here."}})
			return nil
		})
	})
	write(commentLinks, func() error {
		_, err := IndexItem(ctx, c.tx, ItemComment, c.comment, body, origins, time.Now(), located, nil)
		return err
	})
	write(commentReferences, func() error {
		_, err := replaceRefs(ctx, c.tx, "comment", c.comment, text.Refs(located), nil, true)
		return err
	})
}

func (c citingTexts) standing(t *testing.T) []string {
	t.Helper()
	rows, err := c.tx.Query(context.Background(), `
		select concat_ws(' ', 'document', block_id, kind, to_kind, to_id, to_types::text) from block_refs where artifact_id = $1::uuid
		union all select concat_ws(' ', 'comment', block_id, kind, to_kind, to_id) from comment_block_refs where comment_id = $2::uuid
		union all select concat_ws(' ', from_kind, kind, to_kind, to_id, excerpt_block_id, excerpt_text) from refs where from_id in ($1::uuid::text, $2::uuid::text)
		order by 1`, c.document, c.comment)
	if err != nil {
		t.Fatal(err)
	}
	standing, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	return standing
}

func written(t *testing.T) func(string, func() error) {
	return func(name string, queue func() error) {
		t.Helper()
		if err := queue(); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
	}
}

func numbersTo(count int) []int {
	numbers := make([]int, count)
	for index := range numbers {
		numbers[index] = index + 1
	}
	return numbers
}

// interceptedBatches hands each batch to before and then sends it.
type interceptedBatches struct {
	pgx.Tx
	before func(*pgx.Batch)
}

func (t interceptedBatches) SendBatch(ctx context.Context, b *pgx.Batch) pgx.BatchResults {
	t.before(b)
	return t.Tx.SendBatch(ctx, b)
}

var standingLinksLeftOut = regexp.MustCompile(`(?s)where \([^\n]*\) not in \(\s*select standing\b.*?\)\s*on conflict`)

func TestAnEditProposesOnlyTheLinksItWrites(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	const cited = 40
	edit := func(before func(*pgx.Batch)) (proposed map[string]map[string]int, standing []string) {
		t.Helper()
		begun, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer begun.Rollback(ctx)
		tx := interceptedBatches{begun, before}
		exec := func(statement string) {
			t.Helper()
			if _, err := tx.Exec(ctx, statement); err != nil {
				t.Fatalf("%s: %v", statement, err)
			}
		}
		createCitedIssues(t, tx, cited+1)
		texts := createCitingTexts(t, tx, "CORE-1")
		texts.save(t, 1, numbersTo(cited), written(t))
		exec(`update block_refs set to_types = array['risk'] where block_id = 'b3'`)
		exec(`create temp table proposed (relation text)`)
		exec(`create function public.count_proposed() returns trigger language plpgsql as
			$$ begin insert into pg_temp.proposed values (tg_table_name); return new; end $$`)
		for _, table := range []string{"block_refs", "refs", "comment_block_refs", "document_blocks", "document_block_texts",
			"comment_blocks", "comment_block_texts", "graph_nodes", "graph_tuples"} {
			exec(`create trigger a_count_proposed before insert on ` + table + ` for each row execute function public.count_proposed()`)
		}

		proposed = map[string]map[string]int{}
		moved := numbersTo(cited)
		moved[6] = cited + 1
		texts.save(t, 2, moved, func(name string, queue func() error) {
			t.Helper()
			exec(`delete from pg_temp.proposed`)
			written(t)(name, queue)
			rows, err := tx.Query(ctx, `select relation, count(*)::int from pg_temp.proposed group by relation`)
			if err != nil {
				t.Fatal(err)
			}
			counts := map[string]int{}
			var relation string
			var count int
			if _, err := pgx.ForEachRow(rows, []any{&relation, &count}, func() error {
				counts[relation] = count
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			proposed[name] = counts
		})
		return proposed, texts.standing(t)
	}

	proposed, standing := edit(func(*pgx.Batch) {})
	every, standingAfterEvery := edit(func(b *pgx.Batch) {
		for _, queued := range b.QueuedQueries {
			queued.SQL = standingLinksLeftOut.ReplaceAllString(queued.SQL, "on conflict")
		}
	})
	t.Logf("rows proposed by an edit of one of %d links: %v; with every link proposed: %v", cited, proposed, every)
	for name, want := range map[string]struct {
		table string
		rows  int
	}{
		documentLinks:      {"block_refs", 2},
		documentReferences: {"refs", 1},
		commentLinks:       {"comment_block_refs", 1},
		commentReferences:  {"refs", 1},
	} {
		if got := proposed[name][want.table]; got != want.rows {
			t.Errorf("%s: the edit proposed %d rows to %s, want %d", name, got, want.table, want.rows)
		}
		for table, rows := range proposed[name] {
			if rows >= cited {
				t.Errorf("%s: the edit proposed %d rows to %s, which grows with the text", name, rows, table)
			}
		}
		if got := every[name][want.table]; got != cited {
			t.Errorf("%s: with every link proposed, %s got %d rows, want %d, so the count proves nothing", name, want.table, got, cited)
		}
	}
	if len(standing) != 4*cited || !slices.Contains(standing, "document b7 mentions issue CORE-41") || !slices.Contains(standing, "document b3 mentions issue CORE-3") {
		t.Errorf("the edit left %d links, want %d with b7's new target and b3 without its old types: %q", len(standing), 4*cited, standing)
	}
	if !slices.Equal(standing, standingAfterEvery) {
		t.Errorf("the edit left\n%q\nand with every link proposed\n%q", standing, standingAfterEvery)
	}
}

func TestATextThatDropsItsLinksHoldsNone(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	tx, err := storetest.Open(t).Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	createCitedIssues(t, tx, 3)
	texts, others := createCitingTexts(t, tx, "CORE-1"), createCitingTexts(t, tx, "CORE-2")
	others.save(t, 1, numbersTo(3), written(t))
	kept := others.standing(t)
	for version, links := range []int{3, 1, 0} {
		texts.save(t, version+1, numbersTo(links), written(t))
		if standing := texts.standing(t); len(standing) != 4*links {
			t.Errorf("the texts cite %d issues and hold %d links, want %d: %q", links, len(standing), 4*links, standing)
		}
	}
	if standing := others.standing(t); len(kept) != 12 || !slices.Equal(standing, kept) {
		t.Errorf("the other texts hold %q, want their 12 links of before: %q", standing, kept)
	}
}

// rowsReadBySeventhRun is the number of rows that the plan nodes of statement's seventh run on tx's connection read. By
// then Postgres has chosen between the generic plan of a prepared statement and a plan for its arguments.
func rowsReadBySeventhRun(t *testing.T, tx pgx.Tx, statement string, args []any) (read float64) {
	t.Helper()
	ctx := context.Background()
	const name = "seventh_run"
	prepared, err := tx.Conn().Prepare(ctx, name, statement)
	if err != nil {
		t.Fatalf("prepare %s: %v", statement, err)
	}
	defer func() { _ = tx.Conn().Deallocate(ctx, name) }()
	literals := make([]string, len(args))
	for index, argument := range args {
		encoded, err := tx.Conn().TypeMap().Encode(prepared.ParamOIDs[index], pgx.TextFormatCode, argument, []byte{})
		if err != nil {
			t.Fatalf("write argument %d (%T) as a literal: %v", index+1, argument, err)
		}
		if literals[index] = "null"; encoded != nil {
			literals[index] = store.QuoteLiteral(string(encoded))
		}
	}
	var raw []byte
	for range 7 {
		run, err := tx.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if err := run.QueryRow(ctx, "explain (analyze, format json) execute "+name+"("+strings.Join(literals, ", ")+")").Scan(&raw); err != nil {
			t.Fatalf("run %s: %v", statement, err)
		}
		if err := run.Rollback(ctx); err != nil {
			t.Fatal(err)
		}
	}
	for _, node := range explaintest.Nodes(t, explaintest.OnePlan(t, raw)) {
		read += node.Loops * (node.Rows + node.RowsRemovedByFilter)
	}
	return read
}

func TestTheSeventhEditOnAConnectionComparesNoPairs(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	begun, err := storetest.Open(t).Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer begun.Rollback(ctx)
	const cited, bound = 1000, 20 * 1000
	const documentDelete, documentInsert = documentLinks + ": delete from block_refs", documentLinks + ": insert into block_refs"
	const commentDelete, referencesDelete = commentLinks + ": delete from comment_block_refs", commentReferences + ": delete from refs"
	pairs := map[string]func(statement string) string{
		documentDelete: func(string) string {
			return `delete from block_refs r where r.artifact_id = $1 and not exists (
				select 1 from unnest($2::text[], $3::text[], $4::text[], $5::text[]) as p (block_id, kind, to_kind, to_id)
				where p.block_id = r.block_id and p.kind = r.kind and p.to_kind = r.to_kind and p.to_id = r.to_id)
				and ($6::text[] is null or (r.kind = any($6::text[]) and r.block_id = any($7::text[])))`
		},
		documentInsert: func(statement string) string {
			return standingLinksLeftOut.ReplaceAllLiteralString(statement, `where not exists (
				select 1 from (select * from block_refs where artifact_id = $1::uuid offset 0) held
				where held.block_id = p.block_id and held.kind = p.kind and held.to_kind = p.to_kind and held.to_id = p.to_id
				and held.to_types is not distinct from string_to_array(p.to_types, ' '))
				on conflict`)
		},
		commentDelete: func(string) string {
			return `delete from comment_block_refs r where r.comment_id = $1::uuid and not exists (
				select 1 from unnest($2::text[], $3::text[], $4::text[], $5::text[]) as p (block_id, kind, to_kind, to_id)
				where p.block_id = r.block_id and p.kind = r.kind and p.to_kind = r.to_kind and p.to_id = r.to_id)`
		},
		referencesDelete: func(string) string {
			return `delete from refs where from_kind = $1 and from_id = $2 and to_kind = any($5) and not exists (
				select 1 from unnest($3::text[], $4::text[]) as target(kind, id) where target.kind = refs.to_kind and target.id = refs.to_id)`
		},
	}

	linkWrite := regexp.MustCompile(`^\s*(delete from|insert into) (block_refs|comment_block_refs|refs)\b`)
	saving, judged := "", map[string]bool{}
	tx := interceptedBatches{begun, func(b *pgx.Batch) {
		for _, queued := range b.QueuedQueries {
			write := linkWrite.FindStringSubmatch(queued.SQL)
			if saving == "" || write == nil {
				continue
			}
			name := saving + ": " + write[1] + " " + write[2]
			judged[name] = true
			read := rowsReadBySeventhRun(t, begun, queued.SQL, queued.Arguments)
			if read > bound {
				t.Errorf("%s reads %.0f rows for %d links on its seventh run, want at most %d", name, read, cited, bound)
			}
			if control := pairs[name]; control != nil {
				everyPair := rowsReadBySeventhRun(t, begun, control(queued.SQL), queued.Arguments)
				t.Logf("%s reads %.0f rows on its seventh run, and %.0f as a not exists", name, read, everyPair)
				if everyPair <= bound {
					t.Errorf("%s as a not exists reads %.0f rows, within the bound of %d, so the bound proves nothing", name, everyPair, bound)
				}
			}
		}
	}}
	createCitedIssues(t, tx, cited+1)
	texts := createCitingTexts(t, tx, "CORE-1")
	texts.save(t, 1, numbersTo(cited), written(t))
	// Most texts hold one link, which is what a generic plan expects of the text it reads.
	for _, statement := range []string{
		`set local session_replication_role = replica`,
		`insert into block_refs (artifact_id, block_id, from_node, to_kind, to_id, created_version)
			select gen_random_uuid(), 'b1', 'other/' || n, 'issue', 'CORE-' || n, 1 from generate_series(1, 20000) n`,
		`insert into comment_block_refs (comment_id, block_id, from_node, to_kind, to_id)
			select gen_random_uuid(), 'b1', 'other/' || n, 'issue', 'CORE-' || n from generate_series(1, 20000) n`,
		`insert into refs (from_kind, from_id, to_kind, to_id)
			select 'comment', gen_random_uuid()::text, 'issue', 'CORE-' || n from generate_series(1, 20000) n`,
		`set local session_replication_role = origin`,
		`analyze block_refs`, `analyze comment_block_refs`, `analyze refs`,
	} {
		if _, err := tx.Exec(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	moved := numbersTo(cited)
	moved[6] = cited + 1
	texts.save(t, 2, moved, func(name string, queue func() error) {
		t.Helper()
		saving = name
		written(t)(name, queue)
	})
	if len(judged) != 8 {
		t.Errorf("the edit sent the link writes %v, want a delete and an insert of each of the four", slices.Sorted(maps.Keys(judged)))
	}
	for name := range pairs {
		if !judged[name] {
			t.Errorf("the edit did not send %s", name)
		}
	}
}
