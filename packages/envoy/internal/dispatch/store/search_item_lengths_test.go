package store

import (
	"math"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A count of the lengths is within 5% of the words of every text, where it reads a sample of the short
// texts, where long ones are rounded, and for a document, whose stored vector lacks its name. Uploaded
// files, which the table holds as documents, have a count of their own, outside the mean of every kind
// and that of documents. A later count follows the rows that are gone.
func TestACountOfTheLengthsIsNearTheWordsOfEveryText(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	s := openTestStore(t)
	const sample = 100
	seedSearchItemsExec(t, s, "short and long texts", `
		insert into search_items (kind, id, written_at, node_kind, node_id, text, search)
		select made.kind, made.id, now(), made.kind, made.node, made.head || made.body, to_tsvector('english', made.body)
		  from (select of.kind, of.kind || n as id, case when of.kind = 'document' then 'plan' || n || '.md plan' || n || E'\n' else '' end as head, 'HOME/plan' || n as node,
		               repeat('padding ', case when n % of.long = 0 then 700 + n else 20 + n % 9 end) as body
		          from (values ('comment', 1000, 90), ('document', 300, 3), ('ask', 40, 1000)) of(kind, items, long)
		         cross join lateral generate_series(1, of.items) n) made`)
	seedFileTextIssue(t, s)
	seedSearchItemsExec(t, s, "short and long files", `
		with files as (
			insert into artifacts (project_key, slug, name, kind, created_by)
			select 'FT', 'upload-' || n, 'upload-' || n || '.log', 'file', '{"kind":"user","id":"alice"}' from generate_series(1, 400) n returning id, substring(slug from 8)::int as n),
		stored as (
			insert into artifact_versions (artifact_id, number, content, mime, size, sha256, authors)
			select id, 1, '\x', 'text/plain', 0, '', '[]' from files)
		insert into search_items (kind, id, written_at, node_kind, node_id, text, search)
		select 'document', made.id, now(), 'document', made.node, made.head || made.body, to_tsvector('english', made.body)
		  from (select id::text as id, 'FT/upload-' || n as node, 'upload-' || n || '.log upload-' || n || E'\n' as head,
		               repeat('padding ', case when n % 2 = 0 then 3000 + n else 40 + n % 9 end) as body from files) made`)
	check := func(state string) {
		t.Helper()
		if counted, err := s.countSearchItemLengths(ctx, 0, sample); err != nil || !counted {
			t.Fatalf("counted the lengths: %v, %v", counted, err)
		}
		for kind, items := range map[string]int{"": 4, "comment": 1, "document": 1, "ask": 1, "file": 1} {
			var counted, exact float64
			var kinds int
			if err := s.Pool.QueryRow(ctx, `
				with held as (select case when f.artifact_id is null then s.kind else 'file' end as kind, s.text
				                from search_items s left join file_text f on f.artifact_id::text = s.id)
				select `+SearchItemMeanLength("$1::text")+`,
				       (select avg((select sum(cardinality(u.positions)) from unnest(to_tsvector('english', s.text)) u)) from held s where $1 = s.kind or $1 = '' and s.kind <> 'file')::float8,
				       (select count(*) from search_item_lengths l where $1 in ('', l.kind) and l.items = (select count(*) from held s where s.kind = l.kind))`, kind).Scan(&counted, &exact, &kinds); err != nil {
				t.Fatal(err)
			}
			if kinds != items || math.Abs(counted/exact-1) > 0.05 {
				t.Errorf("%s: the counted mean length of kind %q is %.1f words, want within 5%% of %.1f, and %d kinds have their number of items, want %d", state, kind, counted, exact, kinds, items)
			}
		}
	}
	check("every text")
	seedSearchItemsExec(t, s, "the long documents gone", `delete from search_items where kind = 'document' and octet_length(text) > search_items_bm25_min_bytes()
		and not exists (select from file_text f where f.artifact_id::text = search_items.id)`)
	check("without the long documents")
}

// Two workers make one count between them: one that finds the other's lease held counts nothing, nor
// does one soon after the other's count.
func TestOneSessionAtATimeCountsTheLengthsAndNoneSoonAfterAnother(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	s := openTestStore(t)
	seedSearchItemsExec(t, s, "a text", `insert into search_items (kind, id, written_at, node_kind, node_id, text, search)
		values ('comment', 'c1', now(), 'comment', 'c1', 'five words in this text', to_tsvector('english', 'five words in this text'))`)
	count := func(state string, age time.Duration, want bool) {
		t.Helper()
		if counted, err := s.CountSearchItemLengths(ctx, age); err != nil || counted != want {
			t.Errorf("%s: counted %v with the error %v, want %v", state, counted, err, want)
		}
	}
	other, err := s.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Rollback(ctx)
	if held, err := duty.TryTransactionLease(ctx, other, searchItemLengthsLease); err != nil || !held {
		t.Fatalf("take the lease as another worker: %v, %v", held, err)
	}
	count("while another worker counts", time.Minute, false)
	if err := other.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	count("once the other worker is gone", time.Minute, true)
	count("soon after a count", time.Minute, false)
	seedSearchItemsExec(t, s, "two minutes", `update search_item_lengths set counted_at = counted_at - interval '2 minutes'`)
	count("two minutes after a count", time.Minute, true)
}
