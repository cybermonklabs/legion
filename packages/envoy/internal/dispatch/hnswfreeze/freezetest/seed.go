package freezetest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/hnswfreeze"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/meaningwork"
	"github.com/sjawhar/envoy/internal/dispatch/upkeep"
)

func (h Harness) Warm(ctx context.Context, p Process, label string) error {
	ticks := time.NewTicker(time.Second)
	defer ticks.Stop()
	for {
		probes := map[string]any{}
		ready := true
		request, err := http.NewRequestWithContext(ctx, http.MethodGet, p.URL+"/healthz", nil)
		if err != nil {
			return err
		}
		response, err := (&http.Client{Timeout: 5 * time.Second}).Do(request)
		if err != nil {
			return err
		}
		var health struct {
			Commit *string `json:"commit"`
		}
		decoded := json.NewDecoder(response.Body).Decode(&health)
		_, _ = io.Copy(io.Discard, response.Body)
		response.Body.Close()
		if decoded != nil {
			return decoded
		}
		probes["health_commit"] = health.Commit
		for _, probe := range []struct {
			name string
			read func(context.Context) (bool, error)
		}{
			{"search_indexes", h.DB.SearchIndexesReady},
			{"meaning_vector_graphs", func(ctx context.Context) (bool, error) {
				return meaningwork.Settled(ctx, h.DB.Pool, meaningwork.Conditions{
					PartitionOwed: store.MeaningPartitionOwedSQL, PartitionMustGo: store.MeaningPartitionMustGoSQL, AwaitsGraph: store.MeaningPartitionAwaitsGraphSQL,
				})
			}},
		} {
			done, err := probe.read(ctx)
			if err != nil {
				return err
			}
			probes[probe.name] = done
			ready = ready && done
		}
		var cursors, queues, tree bool
		if err := h.DB.Pool.QueryRow(ctx, `select
			not exists(select from refs_one_source_seed_cursor where done_at is null),
			not exists(select from refs_forms_owed where kind <> 'message')
			and not exists(select from refs_decisions_forms_owed where kind <> 'message')
			and not exists(select from refs_decisions_forms_seed_owed where kind <> 'message')
			and not exists(select from refs_store_forms_owed where kind <> 'message')
			and not exists(select from refs_result_forms_owed where kind <> 'message')
			and not exists(select from refs_one_source_owed where kind <> 'message')
			and not exists(select from refs_one_source_seed_owed where kind <> 'message')
			and not exists(select from search_items_queue),
			exists(select from text_tree_rebuild where version=$1 and done)`, pmdoc.DisplayTreeVersionNow()).Scan(&cursors, &queues, &tree); err != nil {
			return err
		}
		legacySettled, err := h.legacyCoverageSettled(ctx)
		if err != nil {
			return err
		}
		queues = queues && legacySettled
		probes["boot_cursors_empty"], probes["refs_and_search_queues_empty"], probes["current_display_tree_done"] = cursors, queues, tree
		probes["display_tree_version"] = pmdoc.DisplayTreeVersionNow()
		ready = ready && cursors && queues && tree
		var hasMembershipRepair bool
		if err := h.DB.Pool.QueryRow(ctx, `select to_regclass('public.embedding_window_membership_repair') is not null`).Scan(&hasMembershipRepair); err != nil {
			return err
		}
		if hasMembershipRepair {
			var repaired bool
			if err := h.DB.Pool.QueryRow(ctx, `select exists (
				select from embedding_window_membership_repair where id and completed_at is not null)`).Scan(&repaired); err != nil {
				return err
			}
			probes["window_membership_repaired"] = repaired
			ready = ready && repaired
		}
		var documentsEmpty, blockGrammarEmpty, refsGrammarEmpty, itemBlocksEmpty, settlementsEmpty bool
		if err := h.DB.Pool.QueryRow(ctx, `select
			not exists(`+refs.OwedBlockIndexDebts+`),
			not exists(select from block_grammar_owed where kind <> 'message'),
			not exists(select from refs_grammar_owed where kind <> 'message'),
			not exists(select from comment_block_state where owed_at is not null)
			and not exists(select from ask_block_state where owed_at is not null),
			not exists(select from doc_settlements_pending)`, refs.BlockIndexMarkingRule).Scan(
			&documentsEmpty, &blockGrammarEmpty, &refsGrammarEmpty, &itemBlocksEmpty, &settlementsEmpty); err != nil {
			return err
		}
		probes["block_index_documents_empty"], probes["block_grammar_owed_empty"], probes["refs_grammar_owed_empty"] = documentsEmpty, blockGrammarEmpty, refsGrammarEmpty
		probes["item_block_index_owed_empty"], probes["doc_settlements_pending_empty"] = itemBlocksEmpty, settlementsEmpty
		ready = ready && documentsEmpty && blockGrammarEmpty && refsGrammarEmpty && itemBlocksEmpty && settlementsEmpty
		documents, err := refs.DocumentsOwedWindows(ctx, h.DB.Pool, "", 1)
		if err != nil {
			return err
		}
		probes["document_windows_empty"] = len(documents) == 0
		ready = ready && len(documents) == 0
		for _, kind := range []refs.ItemKind{refs.ItemComment, refs.ItemAsk} {
			items, err := refs.ItemsOwedWindows(ctx, h.DB.Pool, kind, "", 1)
			if err != nil {
				return err
			}
			probes[string(kind)+"_windows_empty"] = len(items) == 0
			ready = ready && len(items) == 0
		}
		probes["at"] = time.Now().UTC()
		ready = ready && response.StatusCode == http.StatusOK
		if err := h.record(label+"-completion-probes", probes); err != nil {
			return err
		}
		if ready {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("background fills still owe work: %v: %w", probes, ctx.Err())
		case <-ticks.C:
		}
	}
}

func (h Harness) legacyCoverageSettled(ctx context.Context) (bool, error) {
	tx, err := h.DB.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	kept, err := upkeep.HoldKeptTriggers(ctx, tx)
	if err != nil {
		return false, err
	}
	settled := true
	if kept {
		if err := tx.QueryRow(ctx, `select not exists(select from public.search_coverage_deltas)`).Scan(&settled); err != nil {
			return false, err
		}
	}
	return settled, tx.Commit(ctx)
}

type heapSize struct {
	Table      string `json:"table"`
	Frozen     string `json:"relfrozenxid"`
	Age        int64  `json:"age"`
	HeapPages  int64  `json:"heap_pages"`
	ToastPages int64  `json:"toast_pages"`
	Rows       int64  `json:"estimated_rows"`
}

func (h Harness) sizes(ctx context.Context) ([]heapSize, error) {
	rows, err := h.DB.Pool.Query(ctx, `select format('%I.%I',n.nspname,c.relname), c.relfrozenxid::text, age(c.relfrozenxid)::bigint,
		pg_relation_size(c.oid)/current_setting('block_size')::int,
		case when c.reltoastrelid=0 then 0 else pg_relation_size(c.reltoastrelid)/current_setting('block_size')::int end,
		c.reltuples::bigint from pg_class c join pg_namespace n on n.oid=c.relnamespace
		where `+hnswfreeze.Population+` order by n.nspname,c.relname`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (heapSize, error) {
		var s heapSize
		err := row.Scan(&s.Table, &s.Frozen, &s.Age, &s.HeapPages, &s.ToastPages, &s.Rows)
		return s, err
	})
}
func unchanged(before, after []heapSize) bool {
	if len(before) != len(after) {
		return false
	}
	for i := range before {
		if before[i].Table != after[i].Table || before[i].Frozen != after[i].Frozen {
			return false
		}
	}
	return true
}

func HoldOrdinaryAutovacuum(ctx context.Context, db *store.Store) ([]string, error) {
	heaps, err := (Harness{DB: db}).hnswHeaps(ctx)
	if err != nil {
		return nil, err
	}
	for _, heap := range heaps {
		if _, err := db.Pool.Exec(ctx, `alter table `+heap+` set (autovacuum_enabled=false)`); err != nil {
			return heaps, fmt.Errorf("hold autovacuum off %s: %w", heap, err)
		}
	}
	return heaps, nil
}

func (h Harness) Seed(ctx context.Context, main func() (Process, error)) (err error) {
	warm, err := h.start(ctx, "seed-warm", math.MaxInt64, time.Second)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, warm.Stop()) }()
	if err = h.Warm(ctx, warm, "seed-warm"); err != nil {
		return err
	}
	if err = h.inventory(ctx, warm); err != nil {
		return err
	}
	if err = warm.Stop(); err != nil {
		return err
	}
	if len(lines(warm.Logs(), runMessage, "")) != 0 {
		return failed("seed_high_threshold", "warm server ran a vacuum")
	}
	held, err := HoldOrdinaryAutovacuum(ctx, h.DB)
	if err != nil {
		return err
	}
	if err = h.record("seed-autovacuum-held", map[string]any{"tables": held}); err != nil {
		return err
	}
	before, err := h.sizes(ctx)
	if err != nil {
		return err
	}
	if len(before) == 0 {
		return failed("seed_fixture", "no HNSW heaps")
	}
	var embeddingsRows int64
	if err = h.DB.Pool.QueryRow(ctx, `select count(*) from embeddings`).Scan(&embeddingsRows); err != nil {
		return err
	}
	if err = h.record("seed-size", map[string]any{"heaps": before, "embeddings_rows": embeddingsRows}); err != nil {
		return err
	}
	base, err := main()
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, base.Stop()) }()
	if err = h.Warm(ctx, base, "seed-main"); err != nil {
		return err
	}
	if err = base.Stop(); err != nil {
		return err
	}
	after, err := h.sizes(ctx)
	if err != nil {
		return err
	}
	if !unchanged(before, after) || len(lines(base.Logs(), runMessage, "")) != 0 {
		return failed("seed_main_control", "main changed relfrozenxid or logged a freeze")
	}
	if err = h.record("seed-main-control", map[string]any{"before": before, "after": after, "freeze_lines": 0}); err != nil {
		return err
	}
	head, err := h.start(ctx, "seed-high-control", math.MaxInt64, time.Second)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, head.Stop()) }()
	if err = h.Warm(ctx, head, "seed-high-control"); err != nil {
		return err
	}
	if err = h.inventory(ctx, head); err != nil {
		return err
	}
	if err = head.Stop(); err != nil {
		return err
	}
	after, err = h.sizes(ctx)
	if err != nil {
		return err
	}
	if !unchanged(before, after) || len(lines(head.Logs(), runMessage, "")) != 0 {
		return failed("seed_high_control", "high-threshold head changed relfrozenxid or logged a freeze")
	}
	if err = h.record("seed-high-control", map[string]any{"before": before, "after": after, "freeze_lines": 0}); err != nil {
		return err
	}
	low, err := h.start(ctx, "seed-low", 1, time.Hour)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, low.Stop()) }()
	if err = h.Warm(ctx, low, "seed-low"); err != nil {
		return err
	}
	if err = h.inventory(ctx, low); err != nil {
		return err
	}
	for _, heap := range before {
		line, runErr := h.run(ctx, low, heap.Table, "done", 0)
		if runErr != nil {
			return runErr
		}
		if err = h.completed(ctx, line, heap.Table, true); err != nil {
			return err
		}
		if err = h.record("seed-run-"+fileSafeName(heap.Table), map[string]any{"size_before": heap, "run": line}); err != nil {
			return err
		}
	}
	if err = low.Stop(); err != nil {
		return err
	}
	after, err = h.sizes(ctx)
	if err != nil {
		return err
	}
	if unchanged(before, after) {
		return failed("seed_low", "no frozen xid changed")
	}
	return h.record("seed-measurement", map[string]any{"before": before, "after": after, "embeddings_rows": embeddingsRows, "completed_runs": lines(low.Logs(), runMessage, "")})
}

func fileSafeName(name string) string {
	out := []byte(name)
	for i, c := range out {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_') {
			out[i] = '_'
		}
	}
	return string(out)
}
