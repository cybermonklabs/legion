package api

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const operatorCountsOwedQuery = `
	with held as (
	  select s.project_key, s.search
	    from search_items s
	    left join search_word_projects p on p.project_key = s.project_key
	   where s.project_key = any($1)
	     and (p.listed is not true or (p.cursor_kind is not null and (s.kind, s.id) <= (p.cursor_kind, p.cursor_id)))
	)
	select h.project_key, '', count(*) from held h where length(h.search) > 0 group by h.project_key
	union all
	select h.project_key, w.word, count(*) from held h cross join lateral unnest(tsvector_to_array(h.search)) as w (word)
	 group by h.project_key, w.word`

const operatorCountsKeptQuery = `
	select project_key, '', items from search_word_projects where project_key = any($1) and items <> 0
	union all
	select project_key, word, items from search_word_counts where project_key = any($1) and items <> 0`

func operatorCounts(t *testing.T, tx pgx.Tx, query string, projects []string) map[string]int64 {
	t.Helper()
	rows, err := tx.Query(testwait.Context(t), query, projects)
	if err != nil {
		t.Fatalf("read the word counts of %v: %v", projects, err)
	}
	defer rows.Close()
	counts := map[string]int64{}
	for rows.Next() {
		var project, word string
		var count int64
		if err := rows.Scan(&project, &word, &count); err != nil {
			t.Fatal(err)
		}
		key := project + " " + word
		if word == "" {
			key = project + " (items)"
		}
		counts[key] = count
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return counts
}

func operatorCountDifferences(owed, kept map[string]int64) []string {
	differ := []string{}
	for key, count := range owed {
		if kept[key] != count {
			differ = append(differ, fmt.Sprintf("%s: kept %d, the rows hold %d", key, kept[key], count))
		}
	}
	for key, count := range kept {
		if _, held := owed[key]; !held {
			differ = append(differ, fmt.Sprintf("%s: kept %d, the rows hold 0", key, count))
		}
	}
	slices.Sort(differ)
	return differ
}

func TestMeasureSearchWordCountsOperatorLines(t *testing.T) {
	ctx := testwait.Context(t)
	database := storetest.Open(t)
	projects := []string{"MEASUREA", "MEASUREB", "MEASUREC"}
	for _, statement := range []string{
		`update search_items_fill set done = true, completed_at = now()`,
		`insert into search_items (kind, id, project_key, written_at, node_kind, node_id, text, search)
		 values ('issue', 'MEASUREA-1', 'MEASUREA', now(), 'issue', 'MEASUREA-1', 'alpha beta', 'alpha beta'::tsvector),
		        ('issue', 'MEASUREA-2', 'MEASUREA', now(), 'issue', 'MEASUREA-2', 'beta', 'beta'::tsvector),
		        ('issue', 'MEASUREB-1', 'MEASUREB', now(), 'issue', 'MEASUREB-1', 'gamma', 'gamma'::tsvector),
		        ('issue', 'MEASUREC-1', 'MEASUREC', now(), 'issue', 'MEASUREC-1', 'delta', 'delta'::tsvector)`,
	} {
		if _, err := database.Pool.Exec(ctx, statement); err != nil {
			t.Fatal(err)
		}
	}
	for _, project := range projects {
		if err := database.RecountSearchWordCounts(ctx, project); err != nil {
			t.Fatal(err)
		}
	}
	records := &logtest.Recorder{}
	logtest.SetDefault(t, records)
	last := 0
	emit := func(phase string, wantListed []string, wantRows, wantRelists int64, wantCounts map[string]int64) {
		t.Helper()
		tx, err := database.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		owed := operatorCounts(t, tx, operatorCountsOwedQuery, projects)
		kept := operatorCounts(t, tx, operatorCountsKeptQuery, projects)
		var projectRows, words, items json.RawMessage
		var listed []string
		var relists, rowCount int64
		var fillDone bool
		if err := tx.QueryRow(ctx, `select
			(select coalesce(jsonb_agg(to_jsonb(p) order by p.project_key), '[]'::jsonb)
			   from search_word_projects p where project_key = any($1)),
			(select coalesce(jsonb_agg(to_jsonb(c) order by c.project_key, c.word), '[]'::jsonb)
			   from search_word_counts c where project_key = any($1)),
			(select coalesce(jsonb_agg(jsonb_build_object('kind', s.kind, 'id', s.id, 'project', s.project_key,
			                                            'words', tsvector_to_array(s.search)) order by s.kind, s.id), '[]'::jsonb)
			   from search_items s where project_key = any($1)),
			(select coalesce(array_agg(project_key order by project_key), '{}') from search_word_projects where listed),
			(select coalesce(sum(relists), 0) from search_word_projects),
			(select count(*) from search_items where project_key = any($1)),
			(select done from search_items_fill)`, projects).
			Scan(&projectRows, &words, &items, &listed, &relists, &rowCount, &fillDone); err != nil {
			t.Fatal(err)
		}
		if listed == nil {
			listed = []string{}
		}
		all := records.Records()
		lines := make([]map[string]any, 0, len(all)-last)
		for _, record := range all[last:] {
			attrs := map[string]any{}
			record.Attrs(func(attr slog.Attr) bool {
				attrs[attr.Key] = attr.Value.Any()
				return true
			})
			lines = append(lines, map[string]any{"time": record.Time, "level": record.Level.String(), "message": record.Message, "attrs": attrs})
		}
		last = len(all)
		differences := operatorCountDifferences(owed, kept)
		out, err := json.Marshal(map[string]any{"phase": phase, "projects": projectRows, "words": words, "items": items,
			"listed": listed, "relists": relists, "row_count": rowCount, "search_items_fill_done": fillDone,
			"owed": owed, "kept": kept, "differences": differences, "lines": lines})
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("COUNTS_OPERATOR_MEASUREMENT %s", out)
		if !fillDone || !slices.Equal(listed, wantListed) || rowCount != wantRows || relists != wantRelists ||
			len(differences) != 0 || !maps.Equal(kept, wantCounts) {
			t.Fatalf("%s: listed=%v rows=%d relists=%d kept=%v differences=%v; want listed=%v rows=%d relists=%d kept=%v",
				phase, listed, rowCount, relists, kept, differences, wantListed, wantRows, wantRelists, wantCounts)
		}
	}
	full := map[string]int64{"MEASUREA (items)": 2, "MEASUREA alpha": 1, "MEASUREA beta": 2,
		"MEASUREB (items)": 1, "MEASUREB gamma": 1, "MEASUREC (items)": 1, "MEASUREC delta": 1}
	emit("initial-populated-listed", projects, 4, 0, map[string]int64{})
	leases := sweepLeases(t, database)
	fake := clocktest.New(fillClockStart)
	walkCtx, stop := context.WithCancel(ctx)
	returned := make(chan struct{})
	go func() {
		defer close(returned)
		runSearchWordCountsFillOn(walkCtx, fake, database, leases)
	}()
	defer func() {
		stop()
		testwait.Receive(t, "the measurement loop to stop", returned)
	}()
	wait := fake.AwaitArmed(t, "the measurement loop's first wait", 1)
	lookAgain := func(phase string) {
		t.Helper()
		fake.Set(wait[0])
		wait = fake.AwaitArmed(t, "the measurement loop's wait after "+phase, 1)
	}
	emit("initial-walk-finished", nil, 4, 0, full)
	lookAgain("the first empty look")
	emit("initial-empty-look", nil, 4, 0, full)
	lookAgain("a second empty look")
	emit("stable-empty-look", nil, 4, 0, full)
	for _, statement := range []string{
		`delete from search_word_counts where project_key = 'MEASUREA' and word = 'alpha'`,
		`delete from search_items where kind = 'issue' and id = 'MEASUREA-1'`,
	} {
		if _, err := database.Pool.Exec(ctx, statement); err != nil {
			t.Fatal(err)
		}
	}
	if err := database.RecountSearchWordCounts(ctx, "MEASUREC"); err != nil {
		t.Fatal(err)
	}
	emit("one-trigger-relist-and-one-manual-recount-pending", []string{"MEASUREA", "MEASUREC"}, 3, 1,
		map[string]int64{"MEASUREB (items)": 1, "MEASUREB gamma": 1})
	lookAgain("the walk")
	after := map[string]int64{"MEASUREA (items)": 1, "MEASUREA beta": 1,
		"MEASUREB (items)": 1, "MEASUREB gamma": 1, "MEASUREC (items)": 1, "MEASUREC delta": 1}
	emit("walk-finished", nil, 3, 1, after)
	lookAgain("the first empty look after the walk")
	emit("empty-after-walk", nil, 3, 1, after)
	lookAgain("a stable empty look after the walk")
	emit("stable-empty-after-walk", nil, 3, 1, after)
}
