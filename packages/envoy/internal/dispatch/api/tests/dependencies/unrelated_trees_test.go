//go:build testhooks

package dependencies_test

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func (w *writing) answersBeside(t *testing.T, database *store.Store, other uint32) (lock string) {
	t.Helper()
	testwait.Eventually(t, "the write to answer, or to wait for the other one", func() bool {
		if len(w.answer) != 0 {
			return true
		}
		var blockers []int32
		if err := database.Pool.QueryRow(context.Background(), `
			select pg_blocking_pids($1::int), coalesce((select string_agg(concat_ws(' ', locktype, relation::regclass, classid, objid, mode), ', ') from pg_locks where pid = $1::int and not granted), '')`,
			w.backend.Load()).Scan(&blockers, &lock); err != nil {
			t.Fatal(err)
		}
		return slices.Contains(blockers, int32(other)) && lock != ""
	})
	if len(w.answer) != 0 {
		return ""
	}
	return lock
}

//nolint:paralleltest // The rig turns on the process-wide writer of qualified plan needs.
func TestDependencyWritesOnUnrelatedTreesDoNotWaitOnEachOther(t *testing.T) {
	sideBySide(t, dependencyKinds(), kindName, func(t *testing.T, rig *dependencyRig, i int, kind dependencyKind) {
		busy := kind.seed(t, rig, fmt.Sprintf("BUSY%d", i+1))
		busy.plant("beside", "")
		free := kind.seed(t, rig, fmt.Sprintf("FREE%d", i+1))
		for _, role := range []string{"moved", "above", "planned"} {
			free.plant(role, "")
		}
		first := start(t, rig.Handler, kind.request(busy), appendsEvent)
		backend := first.arrives(t)
		for _, second := range []struct {
			name    string
			request *http.Request
		}{
			{"the same write in another project", kind.request(free)},
			{"a reparent in another project", reparenting("moved", "above")(free)},
			{"a plan write in another project", planning("planned", 1, working("work", "above"))(free)},
			{"a plan write on another tree of the same project", planning("beside", 1, working("work"))(busy)},
		} {
			write := start(t, rig.Handler, second.request, nil)
			if lock := write.answersBeside(t, rig.Database, backend); lock != "" {
				t.Errorf("%s waits for a lock of the first write: %s", second.name, lock)
				first.resume()
			}
			if answer := write.answers(t); answer.Code/100 != 2 {
				t.Errorf("%s answered %d %s", second.name, answer.Code, answer.Body)
			}
		}
		if answer := first.answers(t); answer.Code/100 != 2 {
			t.Errorf("the first write answered %d %s", answer.Code, answer.Body)
		}
	})
}
