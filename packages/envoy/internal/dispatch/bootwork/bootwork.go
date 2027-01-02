// Package bootwork answers whether a Dispatch server's boot work is settled: which boot fill,
// queue or debt the server still owes on its database, by name. The load test's seed-finish
// (loadtest/seedfinish.go) waits on it before it measures a database. Its inventory test reads each call of
// cmd/dispatch's boot that writes the database or reaches the API's fill loops, each leased fill
// the API runs and each fill, queue or debt table the migrations make, and fails by name on one
// that no Work reads and no reason leaves out, and by file and line on a function value it cannot
// follow to the functions it may hold.
//
// It sits above store because three of the waits are the reference graph's own reads of what it
// owes (refs: the block index and the windows of documents and items), which store cannot import.
package bootwork

import (
	"context"
	"errors"
	"fmt"
	"math/bits"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/meaningwork"
)

const countCap = 1000

// Work is one boot fill, queue or debt a server owes after it boots and does on its own.
type Work struct {
	// Name names it in a refusal and in a record of what is owed.
	Name string
	// What says what the server still owes while it is owed.
	What string
	// Needs are the relations its read names, each a table of public or a table.column: on a
	// database without one of them, a build older than the migration that made it, it is owed
	// none of it.
	Needs []string
	// Tables are the fill, queue or debt tables it reads the state of.
	Tables []string
	count  func(ctx context.Context, q store.Queryer) (int64, error)
}

// Debt is one Work still owed, and how much: rows of a queue up to countCap, or 1 for a fill.
type Debt struct {
	Name  string `json:"name"`
	Count int64  `json:"count"`
}

func (d Debt) String() string {
	if d.Count >= countCap {
		return fmt.Sprintf("%s (%d or more)", d.Name, countCap)
	}
	return fmt.Sprintf("%s (%d)", d.Name, d.Count)
}

// Works is every boot fill, queue and debt the server owes after it boots, in the order a caller
// that waits on each in turn waits: the fills before the queues and debts their rows feed.
var Works = []Work{
	{
		Name:   "meaning_vectors",
		What:   "the meaning vector fill, each project's partition and each partition's graph",
		Needs:  []string{"meaning_vectors_fill", "projects"},
		Tables: []string{"meaning_vectors_fill"},
		count: func(ctx context.Context, q store.Queryer) (int64, error) {
			settled, err := meaningwork.Settled(ctx, q, meaningwork.Conditions{
				PartitionOwed: store.MeaningPartitionOwedSQL, PartitionMustGo: store.MeaningPartitionMustGoSQL, AwaitsGraph: store.MeaningPartitionAwaitsGraphSQL,
			})
			if errors.Is(err, pgx.ErrNoRows) {
				return 1, nil
			}
			return owedUnless(settled), err
		},
	},
	{
		Name:   "search_items_bm25_terms_fill",
		What:   "the BM25 counts fill of the long items stored before its triggers",
		Needs:  []string{"search_items_bm25_terms_fill"},
		Tables: []string{"search_items_bm25_terms_fill"},
		count:  rowCount(`select case when exists (select from public.search_items_bm25_terms_fill where done) then 0 else 1 end`),
	},
	{
		Name:   "anchor_artifact_spelling_fill",
		What:   "the fill that gives the document of each comment's and ask's anchor its canonical spelling",
		Needs:  []string{"anchor_artifact_spelling_fill"},
		Tables: []string{"anchor_artifact_spelling_fill"},
		count:  rowCount(`select case when exists (select from public.anchor_artifact_spelling_fill where done) then 0 else 1 end`),
	},
	{
		Name:   "key_fills",
		What:   "the key fill of the rows stored before their table had key columns, unless it is paused or its watch has ended",
		Needs:  []string{"key_fills", "key_fill_control"},
		Tables: []string{"key_fills", "key_fill_control"},
		count: rowCount(`select count(*) from public.key_fills where done_at is null
			and exists (select from public.key_fill_control 
				where not paused and (watched_until is null or watched_until >= now()))`),
	},
	{
		Name:   "session_tuple_marks",
		What:   "the sessions whose graph tuples owe new keys, which wait for the key fill while everything is public",
		Needs:  []string{"session_tuple_marks", "key_fills", "key_fill_control", "people.member_kind"},
		Tables: []string{"session_tuple_marks"},
		count: rowCount(`select count(*) from public.session_tuple_marks
			where public.dispatch_privacy_active() or exists (select from public.people where member_kind is distinct from 'full')
				or exists (select from public.key_fill_control where not paused and (watched_until is null or watched_until >= now()
					or not exists (select from public.key_fills where done_at is null)))`),
	},
	{
		Name:   "search_text_versions_fill",
		What:   "the keyword fill's events past its cursor",
		Needs:  []string{"search_text_versions_fill", "events"},
		Tables: []string{"search_text_versions_fill"},
		count: rowCount(`select count(*) from (select from public.events where id >
			coalesce((select event_id from public.search_text_versions_fill where id = 1), 0) limit ` + fmt.Sprint(countCap) + `) owed`),
	},
	{
		Name:  "search_indexes",
		What:  "the search indexes on search_items the boot or its background build makes",
		Needs: []string{"search_items"},
		count: func(ctx context.Context, q store.Queryer) (int64, error) {
			missing, err := store.ReadMissingSearchIndexes(ctx, q)
			return int64(bits.OnesCount32(uint32(missing))), err
		},
	},
	{
		Name:  "index_retirement",
		What:  "the drop of each index this release retires",
		Needs: []string{"schema_migrations"},
		count: func(ctx context.Context, q store.Queryer) (int64, error) {
			owed, err := store.IndexRetirementOwed(ctx, q)
			return owedUnless(!owed), err
		},
	},
	{
		Name:   "text_tree_rebuild",
		What:   "the display tree fill's pass at the display tree version of the build that started last",
		Needs:  []string{"text_tree_rebuild", "text_tree_builds"},
		Tables: []string{"text_tree_rebuild"},
		count: rowCount(`select case when exists (select from public.text_tree_rebuild r where r.done and r.version = (
			select b.version from public.text_tree_builds b where b.version is not null order by b.last_started desc limit 1))
			then 0 else 1 end`),
	},
	{
		Name:   "search_word_projects",
		What:   "the walk that counts the words of each project listed for it",
		Needs:  []string{"search_word_projects"},
		Tables: []string{"search_word_projects"},
		count:  rowCount(`select count(*) from (select from public.search_word_projects where listed limit ` + fmt.Sprint(countCap) + `) owed`),
	},
	{
		Name:   "search_upkeep",
		What:   "the activation of the search upkeep, which counts each window and issue once before any process embeds",
		Needs:  []string{"search_upkeep_state"},
		Tables: []string{"search_upkeep_state"},
		count:  rowCount(`select case when exists (select from public.search_upkeep_state where marking and activated_at is not null) then 0 else 1 end`),
	},
	queue("search_items_queue", "the search_items writes its triggers queued"),
	queue("search_coverage_deltas", "the search coverage counts' queued changes"),
	queue("search_upkeep_marks", "the search upkeep's marks of committed source changes"),
	queue("refs_forms_owed", "the texts owed the reference forms an earlier build indexed without"),
	queue("refs_decisions_forms_owed", "the texts owed the Decisions page's reference forms"),
	queue("refs_decisions_forms_seed_owed", "the texts stored before refs_decisions_forms_owed that owe its forms"),
	queue("refs_store_forms_owed", "the texts owed the reference forms of the store's node kinds"),
	queue("refs_result_forms_owed", "the texts owed the reference forms of a check result"),
	{
		Name:   "refs_one_source_seed_cursor",
		What:   "the seed of refs_one_source_seed_owed over the texts stored before the one source rule, each kind until its batches reach its end",
		Needs:  []string{"refs_one_source_seed_cursor"},
		Tables: []string{"refs_one_source_seed_cursor"},
		count:  rowCount(`select count(*) from public.refs_one_source_seed_cursor where done_at is null`),
	},
	queue("refs_one_source_owed", "the texts owed the reference forms of the one source rule"),
	queue("refs_one_source_seed_owed", "the texts stored before refs_one_source_owed that owe its forms"),
	queue("refs_grammar_owed", "the texts owed a re-index under the reference grammar"),
	queue("block_grammar_owed", "the texts owed a re-index under the block grammar"),
	{
		Name:   "block_index_documents",
		What:   "the documents owed a block index at this build's marking rule",
		Needs:  []string{"document_block_versions", "document_block_versions.store_owed_rule", "artifact_retirements"},
		Tables: []string{"document_block_versions"},
		count:  rowCount(`select count(*) from (`+refs.OwedBlockIndexDebts+` limit `+fmt.Sprint(countCap)+`) owed`, refs.BlockIndexMarkingRule),
	},
	itemBlockIndex("comment"),
	itemBlockIndex("message"),
	itemBlockIndex("ask"),
	{
		Name:   "document_windows",
		What:   "the documents whose search windows do not stand for their blocks",
		Needs:  []string{"document_block_versions", "document_block_versions.windows_owed_at"},
		Tables: []string{"document_block_versions"},
		count: func(ctx context.Context, q store.Queryer) (int64, error) {
			owed, err := refs.DocumentsOwedWindows(ctx, q, "", countCap)
			return int64(len(owed)), err
		},
	},
	itemWindows(refs.ItemComment),
	itemWindows(refs.ItemMessage),
	itemWindows(refs.ItemAsk),
	queue("doc_settlements_pending", "the documents owed a settlement"),
	queue("reference_excerpt_owed", "the documents owed their references' excerpts"),
	queue("meaning_vectors_owner_repairs", "the meaning vector owners queued for a repair"),
}

func queue(table, what string) Work {
	return Work{Name: table, What: what, Needs: []string{table}, Tables: []string{table},
		count: rowCount(`select count(*) from (select from public.` + table + ` limit ` + fmt.Sprint(countCap) + `) owed`)}
}

func itemBlockIndex(kind string) Work {
	table := kind + "_block_state"
	return Work{Name: kind + "_block_index", What: "the " + kind + "s owed a block index",
		Needs: []string{table, table + ".owed_at"}, Tables: []string{table},
		count: rowCount(`select count(*) from (select from public.` + table + ` where owed_at is not null limit ` + fmt.Sprint(countCap) + `) owed`)}
}

func itemWindows(kind refs.ItemKind) Work {
	table := string(kind) + "_block_state"
	return Work{Name: string(kind) + "_windows", What: "the " + string(kind) + "s whose search windows do not stand for their blocks",
		Needs: []string{table, table + ".windows_owed_at"}, Tables: []string{table},
		count: func(ctx context.Context, q store.Queryer) (int64, error) {
			owed, err := refs.ItemsOwedWindows(ctx, q, kind, "", countCap)
			return int64(len(owed)), err
		}}
}

func rowCount(statement string, args ...any) func(context.Context, store.Queryer) (int64, error) {
	return func(ctx context.Context, q store.Queryer) (int64, error) {
		var n int64
		err := q.QueryRow(ctx, statement, args...).Scan(&n)
		return n, err
	}
}

func owedUnless(settled bool) int64 {
	if settled {
		return 0
	}
	return 1
}

// Owed reads each of Works on q and answers each one still owed, in Works' order: none once the
// server's boot work is settled.
func Owed(ctx context.Context, q store.Queryer) ([]Debt, error) {
	var debts []Debt
	for _, work := range Works {
		n, err := work.Owed(ctx, q)
		if err != nil {
			return debts, err
		}
		if n > 0 {
			debts = append(debts, Debt{Name: work.Name, Count: n})
		}
	}
	return debts, nil
}

// Present reports whether the database q reads holds every relation w needs.
func (w Work) Present(ctx context.Context, q store.Queryer) (bool, error) {
	var present bool
	statement := presentStatement(w.Needs)
	if err := q.QueryRow(ctx, statement).Scan(&present); err != nil {
		return false, fmt.Errorf("%s: read whether the database holds %s: %w", w.Name, strings.Join(w.Needs, ", "), err)
	}
	return present, nil
}

// Owed reads how much of w the database q reads still owes: 0 where it owes none, and on a
// database without a relation w needs.
func (w Work) Owed(ctx context.Context, q store.Queryer) (int64, error) {
	present, err := w.Present(ctx, q)
	if err != nil || !present {
		return 0, err
	}
	n, err := w.count(ctx, q)
	if err != nil {
		return 0, fmt.Errorf("%s: read what it owes: %w", w.Name, err)
	}
	return n, nil
}

func presentStatement(needs []string) string {
	var parts []string
	for _, need := range needs {
		table, column, isColumn := strings.Cut(need, ".")
		if !isColumn {
			parts = append(parts, "to_regclass('public."+table+"') is not null")
			continue
		}
		parts = append(parts, "exists (select from pg_attribute where attrelid = to_regclass('public."+table+
			"') and attname = '"+column+"' and not attisdropped)")
	}
	return "select " + strings.Join(parts, " and ")
}
