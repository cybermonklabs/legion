package upkeep

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
)

const AppliedMessage = "dispatch upkeep: applied"

type mark struct {
	id     int64
	source string
	key    *string
}

type Class struct {
	Kind, Model   string
	Matched, Dead bool
}

func (r *runner) batch(ctx context.Context) (bool, error) {
	var first, last, pageEnd int64
	var selected, issues, numeric int
	var applied issueApplied
	size := cmp.Or(r.markBatchSize, batchSize)
	err := r.write(ctx, func(tx pgx.Tx) error {
		g, err := ReadGateInTx(ctx, tx)
		if err != nil {
			return err
		}
		if !g.On {
			return errGateChanged
		}
		dropped, err := tx.Exec(ctx, `delete from search_upkeep_marks where source = any($1)
			and xid >= pg_snapshot_xmax(pg_current_snapshot())`, OwnSources)
		if err != nil {
			return err
		}
		rows, err := tx.Query(ctx, firstMarks, OwnSources, size, r.markAfter)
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
			deleted, err := deleteMarkTexts(ctx, tx)
			if err == nil && deleted == 0 && expired.RowsAffected() == 0 && dropped.RowsAffected() == 0 {
				return errNoBatchWrites
			}
			return err
		}
		first, last = marks[0].id, marks[selected-1].id
		pageEnd = last

		if err := lockInputs(ctx, tx); err != nil {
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
		if len(keys) != 0 {
			if keys, err = LockIssues(ctx, tx, keys); err != nil {
				return err
			}
		}
		issues = len(keys)
		deltas := make(map[Class]int64)
		if len(keys) != 0 {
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
	full := err == nil && selected == size
	if err == nil {
		r.markAfter = 0
		if full {
			r.markAfter = pageEnd
		}
	}
	progressed := issues != 0 || numeric != 0
	if err == nil && progressed {
		r.Logger.Info(AppliedMessage, "first_id", first, "last_id", last,
			"numeric_marks", numeric, "issues", issues, "queued", applied.queued,
			"satisfied", applied.satisfied, "repairs", applied.repairs,
			"issue_text_marks", applied.textMarks, "superseded_marks", applied.superseded,
			"superseded_markdown_bytes", applied.supersededBytes, "committed_at", time.Now())
	}
	return progressed || full, err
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
