package store

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	textRepeatDocument      = "d0000000-0000-4000-8000-000000000001"
	textRepeatOtherDocument = "e0000000-0000-4000-8000-000000000001"
	textRepeatComment       = "c0000000-0000-4000-8000-000000000001"
)

const signedVector = `(select array_agg(case when g % 3 = 1 or g > 1024 then 0.5 else -0.25 end order by g)
	from generate_series(1, 1536) g)::real[]`

var signedVectorBits = func() string {
	var bits strings.Builder
	for i := 1; i <= 1024; i++ {
		if i%3 == 1 {
			bits.WriteByte('1')
		} else {
			bits.WriteByte('0')
		}
	}
	return bits.String()
}()

// Each copy of meaning_vectors holds the bits of its own kind alone: a document window's
// document_bits and a comment window's comment_bits are the sign bits of the vector's first 1,024
// values, and null on every other kind and on a window marked text_repeat, which is how the graph on
// each column leaves out the windows it must not hold without a predicate. embedding_prefix is
// null on the document and comment kinds and the vector's first 1,024 values on the other three.
func TestTheBitsColumnsHoldTheQuantizedPrefixOfTheirOwnKindAlone(t *testing.T) {
	t.Parallel()
	db := openLabelTestStore(t)
	ctx := testwait.Context(t)
	if err := db.EnsureMeaningVectorPartitions(ctx); err != nil {
		t.Fatal(err)
	}
	execFixture(t, ctx, db, "copy a window of each kind", `insert into meaning_vectors (project_key, kind, id, owner_id, author_kind, model, embedding)
		select 'LABL', k.kind, k.id, k.owner, 'user', 'model', (`+signedVector+`)::halfvec(1536)
		  from (values ('issue', 'LABL-1', 'LABL-1'), ('ask_part', 'ask/a#p1', 'a'), ('message_block', 'message/m#b1', 'm'),
		               ('document_block', $1 || '#b1', $1), ('comment_block', 'comment/' || $2 || '#b1', $2)) k(kind, id, owner)`,
		textRepeatDocument, textRepeatComment)
	type stored struct {
		prefix, prefixIsTheVectors bool
		document, comment          *string
	}
	read := func(stage string) map[string]stored {
		t.Helper()
		rows, err := db.Pool.Query(ctx, `select kind, embedding_prefix is not null,
				coalesce(embedding_prefix = public.subvector(embedding, 1, 1024)::public.halfvec(1024), false),
				document_bits::text, comment_bits::text
			from meaning_vectors where project_key = 'LABL'`)
		if err != nil {
			t.Fatalf("%s: read the copies: %v", stage, err)
		}
		got := map[string]stored{}
		for rows.Next() {
			var kind string
			var s stored
			if err := rows.Scan(&kind, &s.prefix, &s.prefixIsTheVectors, &s.document, &s.comment); err != nil {
				t.Fatalf("%s: %v", stage, err)
			}
			got[kind] = s
		}
		if err := rows.Err(); err != nil {
			t.Fatalf("%s: %v", stage, err)
		}
		return got
	}
	text := func(value *string) string {
		if value == nil {
			return "null"
		}
		return *value
	}
	check := func(stage string, repeat bool) {
		t.Helper()
		got := read(stage)
		for _, kind := range []string{"issue", "ask_part", "message_block"} {
			if s := got[kind]; !s.prefix || !s.prefixIsTheVectors || s.document != nil || s.comment != nil {
				t.Errorf("%s: the %s copy holds prefix %t (the vector's first values: %t), document bits %s, comment bits %s; want the prefix and no bits",
					stage, kind, s.prefix, s.prefixIsTheVectors, text(s.document), text(s.comment))
			}
		}
		want := map[bool]string{false: signedVectorBits, true: "null"}[repeat]
		if s := got["document_block"]; s.prefix || text(s.document) != want || s.comment != nil {
			t.Errorf("%s: the document copy holds prefix %t, document bits %s, comment bits %s; want no prefix, document bits %s and no comment bits",
				stage, s.prefix, text(s.document), text(s.comment), want)
		}
		if s := got["comment_block"]; s.prefix || s.document != nil || text(s.comment) != want {
			t.Errorf("%s: the comment copy holds prefix %t, document bits %s, comment bits %s; want no prefix, no document bits and comment bits %s",
				stage, s.prefix, text(s.document), text(s.comment), want)
		}
	}
	check("as copied", false)
	execFixture(t, ctx, db, "mark the document and comment copies repeats", `update meaning_vectors set text_repeat = true where project_key = 'LABL'`)
	check("marked text_repeat", true)
	execFixture(t, ctx, db, "clear the marks", `update meaning_vectors set text_repeat = false where project_key = 'LABL'`)
	check("unmarked", false)
}

func repeatQueue(t *testing.T, ctx context.Context, db *Store) []string {
	t.Helper()
	rows, err := db.Pool.Query(ctx, `select coalesce(project_key, '-') || ' ' || kind || ' ' || owner_id from meaning_vectors_repeat_queue order by 1`)
	if err != nil {
		t.Fatalf("read the repeat queue: %v", err)
	}
	queued, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the repeat queue: %v", err)
	}
	return queued
}

// Each write that can make a document or comment window a repeat of another window of its owner,
// or end it being one, queues the owner for the repeat pass, in the write's own transaction: a
// copy's insert, delete and change of its vector, model or owner, a change of a window's text in
// embeddings, which leaves the vector as it was until the window is embedded again, and the end of
// that embedding where it stores the vector that stood, which writes no copy. A write that changes
// none of them, and a write of another kind's copy, queues nothing.
func TestEachWriteThatCanMakeAWindowARepeatQueuesItsOwner(t *testing.T) {
	t.Parallel()
	db := openLabelTestStore(t)
	ctx := testwait.Context(t)
	if err := db.EnsureMeaningVectorPartitions(ctx); err != nil {
		t.Fatal(err)
	}
	other := "d0000000-0000-4000-8000-000000000002"
	for _, step := range []struct {
		what, sql string
		want      []string
	}{
		{"copy an issue window", `insert into meaning_vectors (project_key, kind, id, owner_id, author_kind, model, embedding)
			values ('LABL', 'issue', 'LABL-1', 'LABL-1', 'user', 'model', (` + signedVector + `)::halfvec(1536))`, nil},
		{"copy a document window", `insert into meaning_vectors (project_key, kind, id, owner_id, author_kind, model, embedding)
			values ('LABL', 'document_block', '` + textRepeatDocument + `#b1', '` + textRepeatDocument + `', 'user', 'model', (` + signedVector + `)::halfvec(1536))`,
			[]string{"LABL document_block " + textRepeatDocument}},
		{"change the copy's author kind", `update meaning_vectors set author_kind = 'session' where kind = 'document_block'`, nil},
		{"mark the copy a repeat", `update meaning_vectors set text_repeat = true where kind = 'document_block'`, nil},
		{"change the copy's vector", `update meaning_vectors set embedding = (` + signedVector + `)::halfvec(1536) where kind = 'document_block'`,
			[]string{"LABL document_block " + textRepeatDocument}},
		{"change the copy's model", `update meaning_vectors set model = 'other' where kind = 'document_block'`,
			[]string{"LABL document_block " + textRepeatDocument}},
		{"move the copy to another owner", `update meaning_vectors set owner_id = '` + other + `' where kind = 'document_block'`,
			[]string{"LABL document_block " + textRepeatDocument, "LABL document_block " + other}},
		{"delete the copy", `delete from meaning_vectors where kind = 'document_block'`, []string{"LABL document_block " + other}},
		{"queue a comment window with no vector yet", `insert into embeddings (kind, id, text_snapshot, content_hash, project_key)
			values ('comment_block', 'comment/` + textRepeatComment + `#b1', 'first', 'h1', 'LABL'),
			       ('document_block', '` + textRepeatDocument + `#b1', 'first', 'h1', 'LABL')`, nil},
		{"leave the windows' text as it was", `update embeddings set text_snapshot = 'first' where kind in ('comment_block', 'document_block')`, nil},
		{"change the windows' text", `update embeddings set text_snapshot = 'second', content_hash = 'h2' where kind in ('comment_block', 'document_block')`,
			[]string{"LABL comment_block " + textRepeatComment, "LABL document_block " + textRepeatDocument}},
		{"change an issue's text", `insert into embeddings (kind, id, text_snapshot, content_hash, project_key) values ('issue', 'LABL-9', 'first', 'h1', 'LABL');
			update embeddings set content_hash = 'h2' where kind = 'issue' and id = 'LABL-9'`, nil},
		{"give each window the vector of its older text", `update embeddings set embedding = ` + readableCopiesVector + `, model = 'model', embedded_hash = 'h1'
			where project_key = 'LABL'`, nil},
		{"embed another older text of each window to the vector that stood", `update embeddings set embedding = ` + readableCopiesVector + `, model = 'model', embedded_hash = 'h0'
			where project_key = 'LABL'`, nil},
		{"embed each window's text to the vector that stood", `update embeddings set embedding = ` + readableCopiesVector + `, model = 'model', embedded_hash = content_hash
			where project_key = 'LABL'`,
			[]string{"LABL comment_block " + textRepeatComment, "LABL document_block " + textRepeatDocument}},
		{"change the windows' text once more", `update embeddings set content_hash = 'h3' where project_key = 'LABL' and kind in ('comment_block', 'document_block')`,
			[]string{"LABL comment_block " + textRepeatComment, "LABL document_block " + textRepeatDocument}},
		{"embed each window's text to another vector, whose copy queues the owner where the window has one", `update embeddings set embedding = (` + signedVector + `)::vector, embedded_hash = content_hash
			where project_key = 'LABL'`, nil},
		{"embed the same text again", `update embeddings set embedding = (` + signedVector + `)::vector, model = 'model', embedded_hash = content_hash
			where project_key = 'LABL'`, nil},
	} {
		execFixture(t, ctx, db, "clear the queue", `delete from meaning_vectors_repeat_queue`)
		execFixture(t, ctx, db, step.what, step.sql)
		got := repeatQueue(t, ctx, db)
		if strings.Join(got, "; ") != strings.Join(step.want, "; ") {
			t.Errorf("%s: the queue holds %q, want %q", step.what, got, step.want)
		}
	}
}

func textRepeatFixture(t *testing.T) *Store {
	t.Helper()
	db := openLabelTestStore(t)
	ctx := testwait.Context(t)
	for index, document := range []string{textRepeatDocument, textRepeatOtherDocument} {
		execFixture(t, ctx, db, "seed a document", `insert into artifacts (id, project_key, slug, name, kind, created_by)
			values ($1::uuid, 'LABL', $2, 'Document', 'doc', '{"kind":"user","id":"alice"}')`, document, fmt.Sprintf("repeat-%d", index))
	}
	execFixture(t, ctx, db, "seed a comment", `insert into comments (id, issue_key, author, body)
		values ($1::uuid, 'LABL-1', '{"kind":"user","id":"alice"}', 'A comment')`, textRepeatComment)
	execFixture(t, ctx, db, "take away the windows the comment's triggers owed", `delete from embeddings where kind = 'comment_block'`)
	execFixture(t, ctx, db, "embed the windows", `insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, embedding, model, embedded_at)
		select w.kind, w.id, 'text', w.hash, w.embedded, `+readableCopiesVector+`, 'model', now()
		  from (values ('document_block', $1 || '#b1', 'same', 'same'), ('document_block', $1 || '#b2', 'same', 'same'),
		               ('document_block', $1 || '#b3', 'other', 'other'), ('document_block', $1 || '#b4', 'same', 'older'),
		               ('document_block', $2 || '#b1', 'same', 'same'), ('document_block', $2 || '#b2', 'same', 'same'),
		               ('comment_block', 'comment/' || $3 || '#b1', 'same', 'same'), ('comment_block', 'comment/' || $3 || '#b2', 'same', 'same')
		       ) w(kind, id, hash, embedded)`, textRepeatDocument, textRepeatOtherDocument, textRepeatComment)
	if err := db.EnsureMeaningVectorPartitions(ctx); err != nil {
		t.Fatal(err)
	}
	var copies int
	if err := db.Pool.QueryRow(ctx, `select count(*) from meaning_vectors_p_labl where kind in ('document_block', 'comment_block')`).Scan(&copies); err != nil || copies != 8 {
		t.Fatalf("LABL's partition holds %d document and comment copies (%v), want the fixture's 8", copies, err)
	}
	return db
}

func repeats(t *testing.T, ctx context.Context, db *Store) []string {
	t.Helper()
	rows, err := db.Pool.Query(ctx, `select id from meaning_vectors where project_key = 'LABL' and text_repeat order by id`)
	if err != nil {
		t.Fatalf("read the marked copies: %v", err)
	}
	marked, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the marked copies: %v", err)
	}
	return marked
}

// meaning_vectors_set_repeats marks each document or comment window whose source is current and
// that an earlier window of the same owner and model, by id, with a current source, repeats word for
// word (the same content_hash), and clears the mark of every other: of the whole partition, of one
// owner, or of a range of owners. A window whose vector is of an older text is not current, so it
// is no repeat and makes none.
func TestSetRepeatsMarksEachWindowThatRepeatsAnEarlierCurrentWindowOfItsOwner(t *testing.T) {
	t.Parallel()
	db := textRepeatFixture(t)
	ctx := testwait.Context(t)
	set := func(what string, owner, lo, hi *string, want int64) {
		t.Helper()
		var marked int64
		if err := db.Pool.QueryRow(ctx, `select meaning_vectors_set_repeats('LABL', $1, $2, $3)`, owner, lo, hi).Scan(&marked); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		if marked != want {
			t.Errorf("%s changed %d marks, want %d", what, marked, want)
		}
	}
	text := func(s string) *string { return &s }
	want := func(stage string, ids ...string) {
		t.Helper()
		if got := repeats(t, ctx, db); strings.Join(got, " ") != strings.Join(ids, " ") {
			t.Errorf("%s: the marked copies are %q, want %q", stage, got, ids)
		}
	}
	set("the range of the first document's owners", nil, text("d"), text("e"), 1)
	want("after the first document's range", textRepeatDocument+"#b2")
	set("the rest of the partition", nil, nil, nil, 2)
	want("after the whole partition", "comment/"+textRepeatComment+"#b2", textRepeatDocument+"#b2", textRepeatOtherDocument+"#b2")
	set("the whole partition again", nil, nil, nil, 0)
	execFixture(t, ctx, db, "change b1's text, which leaves its vector of the old text", `update embeddings set content_hash = 'new' where id = $1`, textRepeatDocument+"#b1")
	set("the other document alone", text(textRepeatOtherDocument), nil, nil, 0)
	want("before the changed document's owner is set", "comment/"+textRepeatComment+"#b2", textRepeatDocument+"#b2", textRepeatOtherDocument+"#b2")
	set("the changed document alone", text(textRepeatDocument), nil, nil, 1)
	want("after b1 stopped being current", "comment/"+textRepeatComment+"#b2", textRepeatOtherDocument+"#b2")
}

// A window whose text comes to repeat an earlier window's is marked although its new vector is the
// one that stood, and although a pass ran before the text was embedded: the vector's copy does not
// change then, so only the window's becoming current says that its owner's repeats changed.
func TestARepeatThatIsEmbeddedToTheSameVectorIsMarked(t *testing.T) {
	t.Parallel()
	db := textRepeatFixture(t)
	ctx := testwait.Context(t)
	readyMeaningFill(t, ctx, db)
	(partitionedProject{db: db, key: "LABL", partition: "meaning_vectors_p_labl"}).jobs(t)
	pass := func() {
		t.Helper()
		if _, err := MarkMeaningVectorRepeats(ctx, db.Pool); err != nil {
			t.Fatal(err)
		}
	}
	const window = textRepeatDocument + "#b3"
	execFixture(t, ctx, db, "write b1's text into b3", `update embeddings set content_hash = 'same' where id = $1`, window)
	pass()
	if got := repeats(t, ctx, db); slices.Contains(got, window) {
		t.Fatalf("control: b3 is marked before its text is embedded: %q", got)
	}
	execFixture(t, ctx, db, "embed b3's text to the same vector", `update embeddings set embedded_hash = content_hash, embedding = `+readableCopiesVector+` where id = $1`, window)
	pass()
	if got := repeats(t, ctx, db); !slices.Contains(got, window) {
		t.Errorf("once b3's text is embedded the marked copies are %q, want b3 among them", got)
	}
}

// The repeat pass takes each queued owner of a partition that has had its first graph build, in a
// short transaction of its own: it marks the owner's repeats and deletes the queue rows it read.
// Before that build it takes none of the partition's owners, whose marks the build's bulk statement
// sets. An owner whose key a writer holds stays queued for a later pass, as the fill leaves such an
// owner. The backlog gauge counts every row that waits after the process's last pass, the rows that
// wait for the first graph build among them, and answers nothing before its first pass.
func TestTheRepeatPassMarksEachQueuedOwnerAndLeavesABusyOneQueued(t *testing.T) {
	t.Parallel()
	db := textRepeatFixture(t)
	ctx := testwait.Context(t)
	registry := metrics.New()
	db.Pool.RegisterMeaningVectorRepeatMetrics(registry)
	const gauge = "envoy_dispatch_meaning_vector_repeat_queue_rows"
	backlog := func(stage, want string) {
		t.Helper()
		var sample string
		for _, line := range strings.Split(string(registry.Text(gauge)), "\n") {
			if strings.HasPrefix(line, gauge+" ") {
				sample = strings.TrimPrefix(line, gauge+" ")
			}
		}
		if sample != want {
			t.Errorf("%s: the backlog gauge reads %q, want %q", stage, sample, want)
		}
	}
	backlog("before any pass", "")
	queued := func(owner string) int {
		t.Helper()
		var n int
		if err := db.Pool.QueryRow(ctx, `select count(*) from meaning_vectors_repeat_queue where owner_id = $1`, owner).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if queued(textRepeatOtherDocument) == 0 || queued(textRepeatDocument) == 0 || queued(textRepeatComment) == 0 {
		t.Fatalf("control: the fixture's copies queued no owner")
	}
	if owners, err := MarkMeaningVectorRepeats(ctx, db.Pool); err != nil || owners != 0 || len(repeats(t, ctx, db)) != 0 {
		t.Fatalf("the pass before LABL's first graph build marked %d owners (%v) and the copies %q, want none", owners, err, repeats(t, ctx, db))
	}
	waiting := len(repeatQueue(t, ctx, db))
	if waiting == 0 {
		t.Fatal("control: no row waits for LABL's first graph build")
	}
	backlog("before LABL's first graph build", fmt.Sprint(waiting))
	execFixture(t, ctx, db, "build LABL's document graph", `create index `+MeaningGraphName("meaning_vectors_p_labl", "document")+
		` on public.meaning_vectors_p_labl using hnsw (document_bits bit_hamming_ops) with (m = 16, ef_construction = 64)`)
	writer, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Rollback(context.Background())
	if _, err := writer.Exec(ctx, `select pg_advisory_xact_lock_shared(hashtextextended('meaning_vectors:comment_block/comment/' || $1, 0))`, textRepeatComment); err != nil {
		t.Fatal(err)
	}
	owners, err := MarkMeaningVectorRepeats(ctx, db.Pool)
	if err != nil || owners != 2 {
		t.Fatalf("the pass beside a writer of the comment marked %d owners (%v), want the two documents", owners, err)
	}
	if got := repeats(t, ctx, db); strings.Join(got, " ") != textRepeatDocument+"#b2 "+textRepeatOtherDocument+"#b2" {
		t.Errorf("beside the comment's writer the marked copies are %q, want the documents' b2", got)
	}
	if queued(textRepeatDocument) != 0 || queued(textRepeatOtherDocument) != 0 {
		t.Errorf("the documents' queue rows stay after the pass marked them")
	}
	left := queued(textRepeatComment)
	if left == 0 {
		t.Errorf("the pass took the comment's queue rows while a writer held its key")
	}
	backlog("after the pass beside the writer", fmt.Sprint(left))
	if err := writer.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if owners, err := MarkMeaningVectorRepeats(ctx, db.Pool); err != nil || owners != 1 {
		t.Fatalf("the pass once the writer ended marked %d owners (%v), want the comment", owners, err)
	}
	if got := repeats(t, ctx, db); len(got) != 3 || queued(textRepeatComment) != 0 {
		t.Errorf("once the writer ended the marked copies are %q and the comment has %d queue rows, want the three b2 and none", got, queued(textRepeatComment))
	}
	backlog("after the queue emptied", "0")
}

// The repeat pass goes on past an owner whose marking fails, as the owner repair does: the owner
// first in the queue is refused every mark (a trigger raises P0001), and one pass still marks the
// two behind it, keeps the first queued and warns of it by its id. The control drops the trigger:
// the next pass marks the first owner too.
func TestAnOwnerWhoseMarkingKeepsFailingHoldsNoOwnerBehindIt(t *testing.T) {
	db := textRepeatFixture(t)
	ctx := testwait.Context(t)
	execFixture(t, ctx, db, "build LABL's document graph", `create index `+MeaningGraphName("meaning_vectors_p_labl", "document")+
		` on public.meaning_vectors_p_labl using hnsw (document_bits bit_hamming_ops) with (m = 16, ef_construction = 64)`)
	var failing string
	if err := db.Pool.QueryRow(ctx, `select owner_id from meaning_vectors_repeat_queue order by id limit 1`).Scan(&failing); err != nil {
		t.Fatal(err)
	}
	execFixture(t, ctx, db, "refuse the first owner's marks", `create function refuse_repeat_mark() returns trigger language plpgsql as $$
		begin
		  if new.owner_id = '`+failing+`' then raise exception 'the mark is refused'; end if;
		  return new;
		end $$;
		create trigger refuse_repeat_mark before update of text_repeat on meaning_vectors for each row execute function refuse_repeat_mark()`)
	queued := func() (owners []string) {
		t.Helper()
		if err := db.Pool.QueryRow(ctx, `select coalesce(array_agg(distinct owner_id), '{}') from meaning_vectors_repeat_queue`).Scan(&owners); err != nil {
			t.Fatal(err)
		}
		return owners
	}
	logs := captureLogs(t)
	if owners, err := MarkMeaningVectorRepeats(ctx, db.Pool); err != nil || owners != 2 {
		t.Errorf("the pass whose first owner is refused marked %d owners (%v), want the two behind it", owners, err)
	}
	if got, marks := queued(), repeats(t, ctx, db); len(got) != 1 || got[0] != failing || len(marks) != 2 {
		t.Errorf("after the pass the queue names %q and the marked copies are %q, want %q alone queued and two marks", got, marks, failing)
	}
	if logged := logs.String(); !strings.Contains(logged, meaningVectorRepeatFailedLine) || !strings.Contains(logged, "owner="+failing) {
		t.Errorf("the pass logged %q, want a warning that names %s", logged, failing)
	}
	execFixture(t, ctx, db, "stop refusing the marks", `drop trigger refuse_repeat_mark on meaning_vectors; drop function refuse_repeat_mark()`)
	if owners, err := MarkMeaningVectorRepeats(ctx, db.Pool); err != nil || owners != 1 || len(queued()) != 0 || len(repeats(t, ctx, db)) != 3 {
		t.Fatalf("control: once no mark was refused the pass marked %d owners (%v), the queue names %q and the marked copies are %q; want the first owner marked", owners, err, queued(), repeats(t, ctx, db))
	}
}

// The marking before a partition's first graph build waits for no writer of an owner. Beside a
// writer that has deleted one document's copies and not committed, it marks every other owner's
// repeats and queues that document, which the queue did not name, so the repeat pass marks it once
// the writer gives up.
func TestTheFirstMarkingLeavesAnOwnerAWriterHoldsToTheRepeatPass(t *testing.T) {
	t.Parallel()
	db := textRepeatFixture(t)
	ctx := testwait.Context(t)
	execFixture(t, ctx, db, "empty the queue, as it is of copies older than the queue", `delete from meaning_vectors_repeat_queue`)
	writer, err := connectForTest(t, ctx, db).Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := writer.Exec(ctx, `delete from embeddings where kind = 'document_block' and split_part(id, '#', 1) = $1`, textRepeatDocument); err != nil {
		t.Fatalf("delete the document's windows: %v", err)
	}
	marking := connectForTest(t, ctx, db)
	marked := make(chan error, 1)
	go func() { marked <- markPartitionRepeats(ctx, marking, "meaning_vectors_p_labl") }()
	err, answered := awaitBlockedBy(t, db, writer.Conn().PgConn().PID(), marking.PgConn().PID(), marked)
	if !answered {
		if err := writer.Rollback(ctx); err != nil {
			t.Fatal(err)
		}
		t.Fatalf("the marking waited for the document's writer, then answered %v; want it to pass the document over", testwait.Receive(t, "the marking", marked))
	}
	if err != nil {
		t.Fatalf("mark LABL's repeats beside the writer: %v", err)
	}
	if got := repeats(t, ctx, db); strings.Join(got, " ") != "comment/"+textRepeatComment+"#b2 "+textRepeatOtherDocument+"#b2" {
		t.Errorf("beside the document's writer the marked copies are %q, want the comment's and the other document's b2", got)
	}
	if got := repeatQueue(t, ctx, db); strings.Join(got, "; ") != "LABL document_block "+textRepeatDocument {
		t.Errorf("after the marking the queue names %q, want the held document once", got)
	}
	if err := writer.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	execFixture(t, ctx, db, "build LABL's document graph", `create index `+MeaningGraphName("meaning_vectors_p_labl", "document")+
		` on public.meaning_vectors_p_labl using hnsw (document_bits bit_hamming_ops) with (m = 16, ef_construction = 64)`)
	if owners, err := MarkMeaningVectorRepeats(ctx, db.Pool); err != nil || owners != 1 {
		t.Fatalf("the repeat pass once the writer gave up marked %d owners (%v), want the document", owners, err)
	}
	if got, left := repeats(t, ctx, db), repeatQueue(t, ctx, db); len(got) != 3 || len(left) != 0 {
		t.Errorf("after the repeat pass the marked copies are %q and the queue names %q, want the three b2 and nothing", got, left)
	}
}

// The marking runs a range of owners again where PostgreSQL ends it to break a deadlock (40P01).
// A trigger raises that state at the first mark alone: a sequence keeps its count over a rollback.
func TestTheFirstMarkingRunsARangeAgainAfterADeadlock(t *testing.T) {
	t.Parallel()
	db := textRepeatFixture(t)
	ctx := testwait.Context(t)
	execFixture(t, ctx, db, "end the first mark with a deadlock", `create sequence repeat_marks;
		create function deadlock_first_mark() returns trigger language plpgsql as $$
		begin
		  if nextval('repeat_marks') = 1 then raise exception 'deadlock detected' using errcode = '40P01'; end if;
		  return new;
		end $$;
		create trigger deadlock_first_mark before update of text_repeat on meaning_vectors for each row execute function deadlock_first_mark()`)
	if err := markPartitionRepeats(ctx, connectForTest(t, ctx, db), "meaning_vectors_p_labl"); err != nil {
		t.Fatalf("mark LABL's repeats: %v", err)
	}
	if got := repeats(t, ctx, db); len(got) != 3 {
		t.Errorf("the marked copies are %q, want the three b2", got)
	}
	var marks int
	if err := db.Pool.QueryRow(ctx, `select last_value from repeat_marks`).Scan(&marks); err != nil || marks != 4 {
		t.Errorf("control: the trigger ran %d times (%v), want once for the ended mark and three times after it", marks, err)
	}
}
