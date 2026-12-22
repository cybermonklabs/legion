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
	"github.com/sjawhar/envoy/internal/dispatch/legionfacts"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// factsStartBound reads only complete rows using the proof's text-log convention.
// The first pass is after the private start. TextHandler floors KindTime to milliseconds,
// so adding a millisecond rounds outward rather than pretending the logged value is exact.
// No matching complete line means the first pass has not been observed yet, not quietness.
func factsStartBound(raw string) (string, time.Time, error) {
	passes := lines(raw, "dispatch: Legion facts pass started", "")
	if len(passes) == 0 {
		return "", time.Time{}, nil
	}
	started := field(passes[0], "started")
	at, err := time.Parse(time.RFC3339Nano, started)
	if err != nil {
		return started, time.Time{}, fmt.Errorf("read the first Legion facts pass's started field %q: %w", started, err)
	}
	if at.IsZero() {
		return started, time.Time{}, fmt.Errorf("the first Legion facts pass's started field is zero")
	}
	return started, at.Add(time.Millisecond), nil
}

// Warm observes the completion of every background fill that the seed leaves owed.
// Health alone is not this barrier; its decisions counter must also be present, non-null and zero.
// It resolves the unique live registry row matching that health commit once and captures the
// first complete pass from this process's own logs once. The retained identity, raw field and
// conservative loop-start upper bound are returned for the fresh post-stop facts observation.
func (h Harness) Warm(ctx context.Context, p Process, label string) (legionfacts.ProcessIdentity, error) {
	ticks := time.NewTicker(time.Second)
	defer ticks.Stop()
	var identity legionfacts.ProcessIdentity
	for {
		probes := map[string]any{}
		ready := true
		request, err := http.NewRequestWithContext(ctx, http.MethodGet, p.URL+"/healthz", nil)
		if err != nil {
			return identity, err
		}
		response, err := (&http.Client{Timeout: 5 * time.Second}).Do(request)
		if err != nil {
			return identity, err
		}
		var health struct {
			Commit    *string `json:"commit"`
			Decisions *int64  `json:"decisions_step_owed"`
		}
		decoded := json.NewDecoder(response.Body).Decode(&health)
		_, _ = io.Copy(io.Discard, response.Body)
		response.Body.Close()
		if decoded != nil {
			return identity, decoded
		}
		build := ""
		if health.Commit != nil {
			build = *health.Commit
		}
		if identity.ID == "" {
			// Proof servers run serially in each database. Never guess which of zero or
			// multiple matching processes answered health, or substitute the observation time.
			live, err := processes.Live(ctx, h.DB.Pool)
			if err != nil {
				return identity, err
			}
			matches := 0
			for _, one := range live {
				if one.Commit == build {
					identity = legionfacts.ProcessIdentity{ID: one.ID, Commit: one.Commit, StartedAt: one.StartedAt}
					matches++
				}
			}
			if matches != 1 || identity.StartedAt.IsZero() {
				return identity, fmt.Errorf("identify the observed server: health commit %q matches %d live registry rows with no unique actual start", build, matches)
			}
		} else if identity.Commit != build {
			return identity, fmt.Errorf("the observed server's health commit changed from %q to %q", identity.Commit, build)
		}
		probes["health_commit"], probes["decisions_step_owed"] = health.Commit, health.Decisions
		if identity.FactsLoopStartUpperBound.IsZero() && p.Logs != nil {
			// Stop copying and scanning this process's growing log once its first pass is found.
			raw, bound, err := factsStartBound(p.Logs())
			identity.FactsPassStartedRaw, identity.FactsLoopStartUpperBound = raw, bound
			if err != nil {
				probes["legion_facts_process"], probes["legion_facts_quiet"] = identity, false
				probes["legion_facts_error"] = err.Error()
				return identity, errors.Join(err, h.record(label+"-completion-probes", probes))
			}
		}
		if identity.FactsLoopStartUpperBound.IsZero() {
			// There is no facts snapshot until standing has a real bound. Still observe every
			// other completion predicate and wait in the existing Warm polling loop.
			probes["legion_facts_process"], probes["legion_facts"] = identity, nil
			probes["legion_facts_owed"], probes["legion_facts_quiet"] = []string{"facts_loop_start_missing"}, false
			ready = false
		} else {
			facts, err := legionfacts.Owed(ctx, h.DB.Pool, identity, time.Now().UTC())
			probes["legion_facts"] = facts
			probes["legion_facts_owed"], probes["legion_facts_quiet"] = facts.Debt, err == nil && len(facts.Debt) == 0
			if err != nil {
				probes["legion_facts_error"] = err.Error()
				return identity, errors.Join(err, h.record(label+"-completion-probes", probes))
			}
			ready = ready && len(facts.Debt) == 0
		}
		for _, probe := range []struct {
			name string
			read func(context.Context) (bool, error)
		}{
			{"embeddings_project_key", h.DB.EmbeddingProjectKeyFillDone},
			{"search_items", h.DB.SearchItemsFillDone},
			{"search_indexes", h.DB.SearchIndexesReady},
			{"priority_members", h.DB.PriorityMembersFillDone},
			{"priority_members_fields", h.DB.PriorityMembersFieldsFillDone},
			{"priority_members_order", h.DB.PriorityMembersOrderFillDone},
			{"issue_resolved", h.DB.IssueResolvedFillDone},
			{"meaning_vector_graphs", h.DB.MeaningVectorWorkSettled},
		} {
			done, err := probe.read(ctx)
			if err != nil {
				return identity, err
			}
			probes[probe.name] = done
			ready = ready && done
		}
		var cursors, queues, coverage, tree bool
		if err := h.DB.Pool.QueryRow(ctx, `select
			not exists(select from session_titles_backfill) and not exists(select from issue_sessions_fill),
			not exists(select from refs_forms_owed) and not exists(select from refs_decisions_forms_owed)
			and not exists(select from refs_decisions_forms_seed_owed) and not exists(select from refs_store_forms_owed)
			and not exists(select from refs_result_forms_owed)
			and not exists(select from search_items_queue) and not exists(select from search_coverage_deltas),
			exists(select from search_coverage_filled),
			exists(select from text_tree_rebuild where version=$1 and done)`, pmdoc.DisplayTreeVersionNow()).Scan(&cursors, &queues, &coverage, &tree); err != nil {
			return identity, err
		}
		probes["boot_cursors_empty"], probes["refs_and_search_queues_empty"], probes["coverage_filled"], probes["current_display_tree_done"] = cursors, queues, coverage, tree
		probes["display_tree_version"] = pmdoc.DisplayTreeVersionNow()
		ready = ready && cursors && queues && coverage && tree
		var documentsEmpty, blockGrammarEmpty, refsGrammarEmpty, itemBlocksEmpty, settlementsEmpty bool
		if err := h.DB.Pool.QueryRow(ctx, `select
			not exists(`+refs.OwedBlockIndexDebts+`),
			not exists(select from block_grammar_owed),
			not exists(select from refs_grammar_owed),
			not exists(select from comment_block_state where owed_at is not null)
			and not exists(select from message_block_state where owed_at is not null)
			and not exists(select from ask_block_state where owed_at is not null),
			not exists(select from doc_settlements_pending)`, refs.BlockIndexMarkingRule).Scan(
			&documentsEmpty, &blockGrammarEmpty, &refsGrammarEmpty, &itemBlocksEmpty, &settlementsEmpty); err != nil {
			return identity, err
		}
		probes["block_index_documents_empty"], probes["block_grammar_owed_empty"], probes["refs_grammar_owed_empty"] = documentsEmpty, blockGrammarEmpty, refsGrammarEmpty
		probes["item_block_index_owed_empty"], probes["doc_settlements_pending_empty"] = itemBlocksEmpty, settlementsEmpty
		ready = ready && documentsEmpty && blockGrammarEmpty && refsGrammarEmpty && itemBlocksEmpty && settlementsEmpty
		documents, err := refs.DocumentsOwedWindows(ctx, h.DB.Pool, "", 1)
		if err != nil {
			return identity, err
		}
		probes["document_windows_empty"] = len(documents) == 0
		ready = ready && len(documents) == 0
		for _, kind := range []refs.ItemKind{refs.ItemComment, refs.ItemMessage, refs.ItemAsk} {
			items, err := refs.ItemsOwedWindows(ctx, h.DB.Pool, kind, "", 1)
			if err != nil {
				return identity, err
			}
			probes[string(kind)+"_windows_empty"] = len(items) == 0
			ready = ready && len(items) == 0
		}
		probes["at"] = time.Now().UTC()
		ready = ready && response.StatusCode == http.StatusOK && health.Decisions != nil && *health.Decisions == 0
		if err := h.record(label+"-completion-probes", probes); err != nil {
			return identity, err
		}
		if ready {
			return identity, nil
		}
		select {
		case <-ctx.Done():
			return identity, fmt.Errorf("background fills still owe work: %v: %w", probes, ctx.Err())
		case <-ticks.C:
		}
	}
}

type heapSize struct {
	Table      string `json:"table"`
	Frozen     string `json:"relfrozenxid"`
	Age        int64  `json:"age"`
	HeapPages  int64  `json:"heap_pages"`
	ToastPages int64  `json:"toast_pages"`
	Rows       int64  `json:"estimated_rows"`
}

// sizes is each HNSW heap the freeze may vacuum (hnswfreeze.FreezePopulation and HNSWIndexed), the
// heaps the seeded measurement reports, with its size and relfrozenxid.
func (h Harness) sizes(ctx context.Context) ([]heapSize, error) {
	rows, err := h.DB.Pool.Query(ctx, `select format('%I.%I',n.nspname,c.relname), c.relfrozenxid::text, age(c.relfrozenxid)::bigint,
		pg_relation_size(c.oid)/current_setting('block_size')::int,
		case when c.reltoastrelid=0 then 0 else pg_relation_size(c.reltoastrelid)/current_setting('block_size')::int end,
		c.reltuples::bigint from pg_class c join pg_namespace n on n.oid=c.relnamespace
		where `+hnswfreeze.FreezePopulation+` and `+hnswfreeze.HNSWIndexed+` order by n.nspname,c.relname`)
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

// HoldOrdinaryAutovacuum turns ordinary autovacuum off on every heap the freeze inventories
// (hnswHeaps), so none moves a control's relfrozenxid; no wraparound vacuum is forced
// in the seeded measurement and no instance setting changes. The seed's driver calls it on the
// migrated database before seeding, and Seed again before its first size read, since a server
// builds the meaning-vector graph of a partition the seed created and that heap joins the
// population only then. It returns the heaps.
func HoldOrdinaryAutovacuum(ctx context.Context, db *store.Store) ([]string, error) {
	heaps, err := (Harness{DB: db}).hnswHeaps(ctx)
	if err != nil {
		return nil, err
	}
	for _, heap := range heaps {
		// hnswHeaps quotes each part with format's %I, so the name is safe to splice.
		if _, err := db.Pool.Exec(ctx, `alter table `+heap+` set (autovacuum_enabled=false)`); err != nil {
			return heaps, fmt.Errorf("hold autovacuum off %s: %w", heap, err)
		}
	}
	return heaps, nil
}

// Seed measures the checkout's unmodified --scale 1 fixture. The caller has already seeded it.
// main starts the recorded main binary, not a mock or a switch in the product. All three
// measurement arms reuse this one database serially, after its persisted fills owe nothing.
func (h Harness) Seed(ctx context.Context, main func() (Process, error)) (err error) {
	warm, err := h.start(ctx, "seed-warm", math.MaxInt64, time.Second)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, warm.Stop()) }()
	if _, err = h.Warm(ctx, warm, "seed-warm"); err != nil {
		return err
	}
	if err = h.inventory(ctx, warm); err != nil {
		return err
	}
	if len(lines(warm.Logs(), runMessage, "")) != 0 {
		return failed("seed_high_threshold", "warm server ran a vacuum")
	}
	if err = warm.Stop(); err != nil {
		return err
	}
	// The warm server built each project's meaning-vector graph, so heaps the seed created have
	// joined the HNSW population since prepare held autovacuum off the ones migration made.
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
	if _, err = h.Warm(ctx, base, "seed-main"); err != nil {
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
	headIdentity, err := h.Warm(ctx, head, "seed-high-control")
	if err != nil {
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
	// The last high-threshold process rechecked all persisted fills and has stopped. Retain its
	// registry identity, raw pass field and loop-start upper bound after its registry row is gone.
	// The fresh snapshot must be quiet before the same stamped low binary can start and freeze.
	at := time.Now().UTC()
	facts, err := legionfacts.Owed(ctx, h.DB.Pool, headIdentity, at)
	if err != nil {
		return err
	}
	if err = h.record("seed-pre-low-facts", map[string]any{
		"health_commit": headIdentity.Commit, "legion_facts": facts,
		"legion_facts_owed": facts.Debt, "legion_facts_quiet": len(facts.Debt) == 0, "at": at,
	}); err != nil {
		return err
	}
	if len(facts.Debt) > 0 {
		return failed("seed_pre_low_facts", "Legion facts still owe work after the high control stopped: %v", facts.Debt)
	}
	low, err := h.start(ctx, "seed-low", 1, time.Hour)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, low.Stop()) }()
	if _, err = h.Warm(ctx, low, "seed-low"); err != nil {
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
