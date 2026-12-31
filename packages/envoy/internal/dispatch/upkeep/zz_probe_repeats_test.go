package upkeep_test

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func init() { joinedRepeats = repeatsBeside }

// repeatsBeside gives the load copies of the vectors, a graph and the two maintenance steps that read them, and counts the calls of the new trigger functions.
func repeatsBeside(t *testing.T, f *fixture) (func(context.Context) (string, error), func()) {
	t.Helper()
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
	marked, stale := 0, 0
	step := func(ctx context.Context) (string, error) {
		n, err := store.MarkMeaningVectorRepeats(ctx, f.Pool)
		if err != nil {
			return "repeat pass", err
		}
		gone, _, err := store.SweepStaleMeaningVectorCopies(ctx, f.Pool)
		if err != nil {
			return "sweep of stale copies", err
		}
		marked += n
		stale += int(gone)
		if n > 0 {
			return "pass that marked owners", nil
		}
		return "pass with nothing to mark", nil
	}
	return step, func() {
		text, hidden := calls("meaning_vectors_queue_text_change"), calls("meaning_vectors_owner_hidden")
		t.Logf("RESULT %s new triggers: %d graphs built; changed window texts queued %d times, hidden owners %d; %d queue rows written, %d left; %d owners marked, %d stale copies deleted; copies now %d, repeats %d", t.Name(),
			len(built), text, hidden, number(t, f, `select case when is_called then last_value else 0 end from meaning_vectors_repeat_queue_id_seq`)-first, number(t, f, `select count(*) from meaning_vectors_repeat_queue`),
			marked, stale, number(t, f, `select count(*) from meaning_vectors`), number(t, f, `select count(*) from meaning_vectors where text_repeat`))
		if len(built) == 0 || text == 0 || hidden == 0 || marked == 0 {
			t.Error("the new triggers or the repeat pass did not run: this load says nothing about them")
		}
	}
}
