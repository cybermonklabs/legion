package upkeep_test

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func init() { joinedRepeats = repeatsBeside }

// repeatsBeside gives the load copies of the vectors, a graph and the two maintenance steps that read them, and counts the calls of the new trigger functions.
// Before each step it plants copies of live windows in the partition of a second project, which the sweep must delete, and lets a finished sweep start again.
func repeatsBeside(t *testing.T, f *fixture) (func(context.Context) (string, error), func()) {
	t.Helper()
	exec(t, f.Pool, `insert into projects (key, name, default_assignee) values ('MVTO', 'Moved to', 'alice@d.example')`)
	exec(t, f.Pool, `update meaning_vectors_fill set done = true, paused = false, requires_backup = false`)
	must(t, f.Store.EnsureMeaningVectorPartitions(t.Context()))
	built, err := f.Store.BuildMeaningVectorIndexes(t.Context(), store.GraphBuildBudget{})
	must(t, err)
	exec(t, f.Pool, `alter function meaning_vectors_queue_text_change() set track_functions = 'pl'`)
	exec(t, f.Pool, `alter function meaning_vectors_owner_hidden() set track_functions = 'pl'`)
	first := number(t, f, `select case when is_called then last_value else 0 end from meaning_vectors_repeat_queue_id_seq`)
	calls := func(name string) int {
		return number(t, f, `select coalesce(sum(calls), 0) from pg_stat_user_functions where funcname = '`+name+`'`)
	}
	const elsewhere = `select count(*) from meaning_vectors where project_key = 'MVTO'`
	const restart = `update meaning_vectors_stale_sweep set done = false, done_at = null, after_kind = null, after_owner = null`
	marked, stale, planted, sweeps, held := 0, 0, 0, 0, 0
	step := func(ctx context.Context) (string, error) {
		tag, err := f.Pool.Exec(ctx, `insert into meaning_vectors (project_key, kind, id, owner_id, author_kind, model, embedding)
			select 'MVTO', kind, id, owner_id, author_kind, model, embedding from meaning_vectors where project_key <> 'MVTO' order by random() limit 60
			on conflict do nothing`)
		if err != nil {
			return "planting stale copies", err
		}
		planted += int(tag.RowsAffected())
		n, err := store.MarkMeaningVectorRepeats(ctx, f.Pool)
		if err != nil {
			return "repeat pass", err
		}
		gone, done, err := store.SweepStaleMeaningVectorCopies(ctx, f.Pool)
		if err != nil {
			return "sweep of stale copies", err
		}
		marked += n
		stale += int(gone)
		if done {
			sweeps++
			if _, err := f.Pool.Exec(ctx, restart); err != nil {
				return "start of the next sweep", err
			}
		} else {
			held++
		}
		if n > 0 {
			return "pass that marked owners", nil
		}
		return "pass with nothing to mark", nil
	}
	return step, func() {
		text, hidden := calls("meaning_vectors_queue_text_change"), calls("meaning_vectors_owner_hidden")
		left := number(t, f, elsewhere)
		exec(t, f.Pool, restart)
		for range 50 {
			gone, done, err := store.SweepStaleMeaningVectorCopies(t.Context(), f.Pool)
			must(t, err)
			stale += int(gone)
			if done {
				break
			}
		}
		t.Logf("RESULT %s new triggers: %d graphs built; changed window texts queued %d times, hidden owners %d; %d queue rows written, %d left; %d owners marked; copies now %d, repeats %d", t.Name(),
			len(built), text, hidden, number(t, f, `select case when is_called then last_value else 0 end from meaning_vectors_repeat_queue_id_seq`)-first, number(t, f, `select count(*) from meaning_vectors_repeat_queue`),
			marked, number(t, f, `select count(*) from meaning_vectors where project_key <> 'MVTO'`), number(t, f, `select count(*) from meaning_vectors where text_repeat`))
		after := number(t, f, elsewhere)
		t.Logf("RESULT %s new triggers, sweep: %d stale copies planted, %d deleted by the sweep; %d whole sweeps, %d passes that a held owner ended; %d stale copies when the load stopped, %d after one more sweep", t.Name(), planted, stale, sweeps, held, left, after)
		if len(built) == 0 || text == 0 || hidden == 0 || marked == 0 {
			t.Error("the new triggers or the repeat pass did not run: this load says nothing about them")
		}
		if stale == 0 || sweeps < 2 || after != 0 {
			t.Error("the sweep of stale copies did not run or left some: this load says nothing about it")
		}
	}
}
