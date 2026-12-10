package upkeep

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// AppliedMessage is the message of the line the worker logs for each batch it commits, which
// loadgen upkeep-applied sums.
const AppliedMessage = "dispatch upkeep: applied"

type mark struct {
	id     int64
	source string
	key    *string
}

// Class is a row's key in search_upkeep_counts: its kind, the model of the vector that holds its
// current text (the empty string where none does), whether one does, and whether its queue row is
// dead.
type Class struct {
	Kind, Model   string
	Matched, Dead bool
}

func (r *runner) batch(ctx context.Context) (bool, error) {
	var first, last int64
	var selected, issues, numeric int
	var applied issueApplied
	err := r.write(ctx, func(tx pgx.Tx) error {
		g, err := ReadGateInTx(ctx, tx)
		if err != nil {
			return err
		}
		if !g.On {
			return errGateChanged
		}
		rows, err := tx.Query(ctx, firstMarks, OwnSources, batchSize)
		if err != nil {
			return err
		}
		marks, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (mark, error) {
			var m mark
			err := row.Scan(&m.id, &m.source, &m.key)
			return m, err
		})
		if err != nil {
			return err
		}
		expired, err := tx.Exec(ctx, `delete from search_upkeep_enqueues where written_at < now() - interval '7 days'`)
		if err != nil {
			return err
		}
		selected = len(marks)
		if selected == 0 {
			// A truncate can leave preserved text without an outstanding mark.
			deleted, err := deleteMarkTexts(ctx, tx)
			if err == nil && deleted == 0 && expired.RowsAffected() == 0 {
				return errNoBatchWrites
			}
			return err
		}
		first, last = marks[0].id, marks[selected-1].id

		// A truncate can replace a group's base and remove its marks. Take its input
		// tables' relation locks before applying, then only count marks still present.
		// Take these before issue slots too: a cascading truncate takes the relations
		// before it touches slots to preserve the markdown of outstanding issue marks.
		if _, err := tx.Exec(ctx, lockUpkeepInputs); err != nil {
			return err
		}
		var keys []string
		var ids []int64
		for _, m := range marks {
			switch m.source {
			case "issue_text", "issue_item":
				if m.key == nil {
					return fmt.Errorf("issue mark %d has no key", m.id)
				}
				keys = append(keys, *m.key)
			case "count", "window":
				ids = append(ids, m.id)
			}
		}
		slices.Sort(keys)
		keys = slices.Compact(keys)
		issues = len(keys)
		deltas := make(map[Class]int64)
		if len(keys) != 0 {
			owners := make([]store.Owner, len(keys))
			slots := make([]Slot, len(keys))
			for i, key := range keys {
				owners[i], slots[i] = store.IssueOwner(key), ItemSlot("issue", key)
			}
			if err := store.LockOwners(ctx, tx, owners...); err != nil {
				return err
			}
			if err := LockSlots(ctx, tx, slots...); err != nil {
				return err
			}
			applied, err = r.applyIssues(ctx, tx, keys)
			if err != nil {
				return err
			}
			if len(applied.ids) != 0 {
				last = max(last, slices.Max(applied.ids))
			}
			ids = append(ids, applied.ids...)
			if err := applyIssueClasses(ctx, tx, keys, deltas); err != nil {
				return err
			}
			// The classes already include the queue writes this batch made.
			if _, err := tx.Exec(ctx, `delete from search_upkeep_marks where source = any($1)
				and source = 'issue_item' and key = any($2) and xid = pg_current_xact_id()`, OwnSources, keys); err != nil {
				return err
			}
		}
		numeric, err = sumNumericMarks(ctx, tx, ids, deltas)
		if err != nil {
			return err
		}
		if err := AddCounts(ctx, tx, deltas); err != nil {
			return err
		}
		if err := deleteMarks(ctx, tx, ids); err != nil {
			return err
		}
		// Hold the state row through commit. Registration of the release before can
		// turn marking off while a batch reads its inputs, but cannot pass this check.
		active, err := LockActiveState(ctx, tx)
		if err != nil {
			return err
		}
		if !active {
			return errGateChanged
		}
		if r.beforeBatchCommit != nil {
			return r.beforeBatchCommit(ctx)
		}
		return nil
	})
	// superseded_marks are the batch's issue_text marks that a later mark of the same issue
	// followed, and superseded_markdown_bytes the markdown the batch read for them (both reads of
	// a mark whose kept markdown won): the load test's comparison reports them (loadgen
	// upkeep-applied).
	if err == nil && selected != 0 {
		r.Logger.Info(AppliedMessage, "first_id", first, "last_id", last,
			"numeric_marks", numeric, "issues", issues, "queued", applied.queued,
			"satisfied", applied.satisfied, "repairs", applied.repairs,
			"issue_text_marks", applied.textMarks, "superseded_marks", applied.superseded,
			"superseded_markdown_bytes", applied.supersededBytes, "committed_at", time.Now())
	}
	return selected != 0, err
}

func sumNumericMarks(ctx context.Context, tx pgx.Tx, ids []int64, deltas map[Class]int64) (int, error) {
	if len(ids) == 0 {
		return 0, nil
	}
	rows, err := tx.Query(ctx, `select source, kind, key, items from search_upkeep_marks
		where source = any($1) and source in ('count', 'window') and id = any($2)`, OwnSources, ids)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	n := 0
	for rows.Next() {
		var source string
		var c Class
		var key *string
		var items int64
		if err := rows.Scan(&source, &c.Kind, &key, &items); err != nil {
			return 0, err
		}
		if source == "window" {
			if key == nil {
				return 0, fmt.Errorf("window mark for %s has no class", c.Kind)
			}
			if err := json.Unmarshal([]byte(*key), &[3]any{&c.Model, &c.Matched, &c.Dead}); err != nil {
				return 0, fmt.Errorf("read window mark class %q: %w", *key, err)
			}
		}
		deltas[c] += items
		n++
	}
	return n, rows.Err()
}

// AddCounts adds each class's delta to its row of search_upkeep_counts, in class order, and
// writes nothing for a delta of 0. The worker's batch and the upkeep recount both add to the counts
// through it.
func AddCounts(ctx context.Context, tx pgx.Tx, deltas map[Class]int64) error {
	if len(deltas) == 0 {
		return nil
	}
	kinds, models := make([]string, 0, len(deltas)), make([]string, 0, len(deltas))
	matched, dead := make([]bool, 0, len(deltas)), make([]bool, 0, len(deltas))
	items := make([]int64, 0, len(deltas))
	for c, n := range deltas {
		if n != 0 {
			kinds, models = append(kinds, c.Kind), append(models, c.Model)
			matched, dead = append(matched, c.Matched), append(dead, c.Dead)
			items = append(items, n)
		}
	}
	if len(items) == 0 {
		return nil
	}
	_, err := tx.Exec(ctx, `insert into search_upkeep_counts as c (kind, model, matched, dead, items)
		select * from unnest($1::text[], $2::text[], $3::bool[], $4::bool[], $5::bigint[])
		as d(kind, model, matched, dead, items) order by kind, model, matched, dead
		on conflict (kind, model, matched, dead) do update set items = c.items + excluded.items`,
		kinds, models, matched, dead, items)
	return err
}

func deleteMarks(ctx context.Context, tx pgx.Tx, ids []int64) error {
	if len(ids) != 0 {
		if _, err := tx.Exec(ctx, `delete from search_upkeep_marks where source = any($1) and id = any($2)`, OwnSources, ids); err != nil {
			return err
		}
	}
	_, err := deleteMarkTexts(ctx, tx)
	return err
}

func deleteMarkTexts(ctx context.Context, tx pgx.Tx) (int64, error) {
	tag, err := tx.Exec(ctx, `delete from search_upkeep_mark_texts t
		where not exists (select from search_upkeep_marks m where m.source = any($1) and m.id = t.mark_id)`, OwnSources)
	return tag.RowsAffected(), err
}
