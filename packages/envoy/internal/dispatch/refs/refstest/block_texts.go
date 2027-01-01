package refstest

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
	"github.com/sjawhar/envoy/internal/dispatch/versions/versionstest"
	"github.com/sjawhar/envoy/internal/explaintest"
)

// The history SeedBlockTexts writes: SeededDocuments documents of one project, each holding one list,
// SeededList, of SeededItems items (SeededItem), over SeededVersions versions, and SeededEdit, the
// later version HoldBlockTextReads writes.
const (
	SeededDocuments = 150
	SeededItems     = 24
	SeededVersions  = 6
	SeededEdit      = SeededVersions + 1
	SeededList      = "list"
	SeededProject   = "BHP"

	blockTexts      = "document_block_texts"
	blockTextsKey   = blockTexts + "_pkey"
	blockTextsReads = "document_block_history"
)

// SeededItem is the block id of item n, from 1, of a seeded document's list.
func SeededItem(n int) string { return fmt.Sprintf("item-%03d", n) }

// SeededDocument is one document SeedBlockTexts wrote: its id, its ref_key and its slug.
type SeededDocument struct {
	ID, RefKey, Slug string
}

// SeededWriter is the version that wrote the text item n holds at version at, or the deletion: version
// 1 and SeededEdit write every item, each version between them a third of them, and SeededVersions
// deletes every eighth, which SeededEdit brings back.
func SeededWriter(n, at int) int {
	for version := at; version > 1; version-- {
		if version == SeededEdit || (n+version)%3 == 0 || seededDeletion(n, version) {
			return version
		}
	}
	return 1
}

func seededDeletion(n, version int) bool { return version == SeededVersions && n%8 == 0 }

// Item is the text item n of d holds at version at, "" where that version holds no such item.
func (d SeededDocument) Item(n, at int) string {
	writer := SeededWriter(n, at)
	if seededDeletion(n, writer) {
		return ""
	}
	return fmt.Sprintf("Item %d of %s, as version %d écrit it.", n, d.Slug, writer)
}

// Kept are the items version at holds.
func Kept(at int) []int {
	var kept []int
	for n := 1; n <= SeededItems; n++ {
		if !seededDeletion(n, SeededWriter(n, at)) {
			kept = append(kept, n)
		}
	}
	return kept
}

// List is the text the list of d holds at version at, which writes it: its items' texts, one a line.
// It is the version's Markdown too.
func (d SeededDocument) List(at int) string {
	var lines []string
	for _, n := range Kept(at) {
		lines = append(lines, d.Item(n, at))
	}
	return strings.Join(lines, "\n")
}

// SeedBlockTexts writes into database a history of block texts large enough that the planner reads one
// document of it through an index, analyzes it, and answers its documents in the order of their slugs.
// It writes no row of document_blocks, which a test in its own file seeds where its read needs one.
func SeedBlockTexts(t testing.TB, database *store.Store) []SeededDocument {
	t.Helper()
	ctx := context.Background()
	rows, err := database.Pool.Query(ctx, `
		with project as (
			insert into projects (key, name, default_assignee) values ($1, 'Block texts', 'alice') returning key
		)
		insert into artifacts (project_key, slug, name, kind, created_by)
		select key, 'history-' || lpad(n::text, 3, '0'), 'history-' || lpad(n::text, 3, '0'), 'doc', '{"kind":"user","id":"alice"}'
		from project cross join generate_series(1, $2::int) n
		returning id::text, ref_key, slug
	`, SeededProject, SeededDocuments)
	if err != nil {
		t.Fatalf("seed the history's documents: %v", err)
	}
	documents, err := pgx.CollectRows(rows, pgx.RowToStructByPos[SeededDocument])
	if err != nil {
		t.Fatalf("seed the history's documents: %v", err)
	}
	slices.SortFunc(documents, func(a, b SeededDocument) int { return strings.Compare(a.Slug, b.Slug) })
	writeSeededVersions(t, database, documents, 1, SeededVersions)
	return documents
}

func writeSeededVersions(t testing.TB, database *store.Store, documents []SeededDocument, first, last int) {
	t.Helper()
	ctx := context.Background()
	var ids, blocks []string
	var numbers []int
	var texts []*string
	var written [][]any
	at := time.Now()
	for _, document := range documents {
		write := func(block string, version int, text string) {
			ids, blocks, numbers = append(ids, document.ID), append(blocks, block), append(numbers, version)
			if text == "" {
				texts = append(texts, nil)
				return
			}
			texts = append(texts, &text)
		}
		for version := first; version <= last; version++ {
			markdown := document.List(version)
			row, err := versionstest.CopyRow(versions.HeadForm, uuid.NewString(), document.ID, version, markdown,
				`[{"kind":"user","id":"alice"}]`, false, at, 1, map[string]int{})
			if err != nil {
				t.Fatalf("make version %d of %s: %v", version, document.Slug, err)
			}
			written = append(written, row)
			write(SeededList, version, markdown)
			for n := 1; n <= SeededItems; n++ {
				if SeededWriter(n, version) == version {
					write(SeededItem(n), version, document.Item(n, version))
				}
			}
		}
	}
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin seeding the history: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := versionstest.CopyVersions(ctx, tx, versions.HeadForm, written); err != nil {
		t.Fatalf("seed the history's versions: %v", err)
	}
	if _, err := tx.Exec(ctx, `
		insert into document_indexed_versions (artifact_id, version)
		select distinct r.id, r.version from unnest($1::uuid[], $2::int[]) as r (id, version)
	`, ids, numbers); err != nil {
		t.Fatalf("seed the history's indexed versions: %v", err)
	}
	if _, err := tx.Exec(ctx, `
		insert into document_block_text_store (artifact_id, block_id, version, kept_text)
		select * from unnest($1::uuid[], $2::text[], $3::int[], $4::text[])
	`, ids, blocks, numbers, texts); err != nil {
		t.Fatalf("seed the history's texts: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the seeded history: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `analyze`); err != nil {
		t.Fatalf("analyze the seeded history: %v", err)
	}
}

// BlockTextRead is one read of a block's past text that HoldBlockTextReads holds.
type BlockTextRead struct {
	Name       string
	Read       func(ctx context.Context, tx *explaintest.RecordedTx) (string, error)
	Want       string
	Takes      []string
	OfTheStore bool
}

func TakeText(block string, version int) string    { return take("text", block, version) }
func TakeDigest(block string, version int) string  { return take("text_sha256", block, version) }
func TakeOpening(block string, version int) string { return take("opening", block, version) }

func take(column, block string, version int) string {
	return fmt.Sprintf("%s of %s@%d", column, block, version)
}

// HoldBlockTextReads holds each read of reads, for a history whose newest version is latest, over a
// history SeedBlockTexts wrote into database, which the caller may have added rows to:
//
//   - it answers what it wants, as the history was written, after SeededEdit wrote every block again,
//     after each past text that stands in its version is shortened, and from a database that pg_dump
//     and pg_restore made of that;
//   - its statement reads document_block_texts through its primary key alone, on the document, under
//     each plan a prepared statement is held to, unless it is OfTheStore. The control is a read of the
//     history by its text;
//   - its statement takes the text, the digest and the opening of the history's rows it says and of no
//     other, and none of them twice.
func HoldBlockTextReads(t *testing.T, database *store.Store, documents []SeededDocument, reads func(latest int) []BlockTextRead) {
	t.Helper()
	ctx := context.Background()
	statements := holdAnswers(t, database, "as first written", reads(SeededVersions), false)
	keys := explaintest.NewIndexKeys(database.Pool)
	control := explaintest.Statement{SQL: `select count(*) from ` + blockTextsReads + ` where text like '%écrit%'`}
	for _, mode := range explaintest.PlanCacheModes {
		for name, statement := range statements {
			requireReadThroughItsKey(t, keys, explaintest.ExplainBuffered(t, ctx, database.Pool, statement, mode, "json"), name+" under "+mode)
		}
		plan := explaintest.ExplainBuffered(t, ctx, database.Pool, control, mode, "json")
		explaintest.RequireControlFails(t, "a read of the history by its text under "+mode, "the control",
			"a read through the key from a read of every document's texts", plan,
			func(tb testing.TB) { requireReadThroughItsKey(tb, keys, plan, "the control") })
	}
	writeSeededVersions(t, database, documents, SeededEdit, SeededEdit)
	holdAnswers(t, database, "after a later edit", reads(SeededEdit), false)
	ShortenEveryPastText(t, database)
	holdAnswers(t, database, "with its past texts shortened", reads(SeededEdit), false)
	restored := storetest.Restore(t, database)
	holdAnswers(t, restored, "from a restore", reads(SeededEdit), false)
	recordTakes(t, restored)
	holdAnswers(t, restored, "with its takes recorded", reads(SeededEdit), true)
}

func holdAnswers(t *testing.T, database *store.Store, phase string, reads []BlockTextRead, takes bool) map[string]explaintest.Statement {
	t.Helper()
	statements := make(map[string]explaintest.Statement, len(reads))
	for _, read := range reads {
		tx, err := database.Pool.Begin(t.Context())
		if err != nil {
			t.Fatalf("begin %s: %v", read.Name, err)
		}
		recorded := &explaintest.RecordedTx{Tx: tx}
		answer, err := read.Read(t.Context(), recorded)
		var taken string
		if err == nil && takes {
			err = tx.QueryRow(t.Context(), `select coalesce(current_setting('`+takenSetting+`', true), '')`).Scan(&taken)
		}
		_ = tx.Rollback(t.Context())
		if err != nil {
			t.Errorf("%s, %s: %v", read.Name, phase, err)
			continue
		}
		if answer != read.Want {
			t.Errorf("%s, %s, answers\n%s\nwant\n%s", read.Name, phase, answer, read.Want)
		}
		if statement := recorded.Holding(t, blockTextsReads); !read.OfTheStore {
			statements[read.Name] = statement
		}
		if !takes {
			continue
		}
		got, want := strings.Split(strings.TrimSuffix(taken, "\n"), "\n"), slices.Sorted(slices.Values(read.Takes))
		slices.Sort(got)
		if len(want) == 0 {
			want = []string{""}
		}
		if !slices.Equal(got, want) {
			t.Errorf("%s takes\n%s\nof the history, want\n%s", read.Name, strings.Join(got, "\n"), strings.Join(want, "\n"))
		}
	}
	return statements
}

const takenSetting = "block_texts.taken"

func recordTakes(t *testing.T, database *store.Store) {
	t.Helper()
	for _, statement := range []string{
		`create function block_text_taken(what text, block text, version int, value text) returns text
		language plpgsql stable strict as $$
		begin
			perform set_config('` + takenSetting + `',
				coalesce(current_setting('` + takenSetting + `', true), '') || what || ' of ' || block || '@' || version || E'\n', true);
			return value;
		end $$`,
		`alter view ` + blockTextsReads + ` rename to recorded_history`,
		`create view ` + blockTextsReads + ` with (security_invoker = on) as
		select artifact_id, block_id, version, present,
		       block_text_taken('text', block_id, version, text) as text,
		       block_text_taken('text_sha256', block_id, version, text_sha256) as text_sha256,
		       block_text_taken('opening', block_id, version, opening) as opening
		from recorded_history`,
	} {
		if _, err := database.Pool.Exec(t.Context(), statement); err != nil {
			t.Fatalf("record what a read takes of the history: %v\n%s", err, statement)
		}
	}
}

func requireReadThroughItsKey(t testing.TB, keys *explaintest.IndexKeys, plan json.RawMessage, subject string) {
	t.Helper()
	keyed := func(scan, index, cond string) {
		t.Helper()
		if index != blockTextsKey || !explaintest.CondNamesFirstKey(cond, keys.FirstKey(t, blockTextsKey)) {
			t.Errorf("%s reads the history by %s on %q, not through %s on the document:\n%s",
				subject, scan, cond, blockTextsKey, explaintest.Outline(t, plan))
		}
	}
	read := 0
	for _, node := range explaintest.Nodes(t, plan) {
		if node.Relation != blockTexts || node.Type == "Bitmap Heap Scan" {
			continue
		}
		read++
		keyed(node.String(), node.Index, node.IndexCond)
	}
	for _, heap := range explaintest.BitmapHeapScans(t, plan, blockTexts) {
		read++
		for _, index := range heap.BitmapIndexScans {
			keyed(index.String(), index.Index, index.IndexCond)
		}
	}
	if read == 0 {
		t.Errorf("%s reads no %s:\n%s", subject, blockTexts, explaintest.Outline(t, plan))
	}
}

// ShortenEveryPastText leaves each text that a later row of its block follows in its version alone, where it stands there.
func ShortenEveryPastText(t *testing.T, database *store.Store) {
	t.Helper()
	tag, err := database.Pool.Exec(t.Context(), `with found as (
			select b.artifact_id, b.block_id, b.version,
				position(convert_to(b.kept_text, 'UTF8') in convert_to(artifact_version_text(b.artifact_id, b.version), 'UTF8')) as place
			from document_block_texts b
			where b.kept_text <> '' and exists (select from document_block_texts later
				where later.artifact_id = b.artifact_id and later.block_id = b.block_id and later.version > b.version))
		update document_block_texts t set kept_text = null, shortened_version = t.version,
			shortened_offset = f.place, shortened_length = octet_length(t.kept_text),
			shortened_sha256 = encode(sha256(convert_to(t.kept_text, 'UTF8')), 'hex'), shortened_opening = left(t.kept_text, 300)
		from found f
		where (t.artifact_id, t.block_id, t.version) = (f.artifact_id, f.block_id, f.version) and f.place > 0`)
	if err != nil || tag.RowsAffected() == 0 {
		t.Fatalf("shortened %d past texts, %v, want each one that stands in its version", tag.RowsAffected(), err)
	}
}
