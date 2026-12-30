package codegraphsched

import (
	"errors"
	"slices"
	"testing"
	"time"
)

func TestC_R17UnmarkedAttemptAt25Hours(t *testing.T) {
	for _, tc := range []struct {
		name     string
		unmarked int
		restart  bool
	}{
		{"intermediate/restart", 3, true},
		{"intermediate/uninterrupted", 3, false},
		{"final/restart", 5, true},
		{"final/uninterrupted", 5, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := setup(t)
			f.add(true, engineA)
			waits := [...]time.Duration{time.Minute, 2 * time.Minute, 4 * time.Minute, 8 * time.Minute}
			var runID string
			var originalName string
			for number := 1; number <= 5; number++ {
				unmarked := number == tc.unmarked
				if unmarked {
					f.ports.stop = "after-create"
					if err := f.scheduler().Tick(f.ctx); !errors.Is(err, errStop) {
						t.Fatalf("create of unmarked attempt %d did not lose its response: %v", number, err)
					}
				} else {
					f.tick()
				}
				builds := f.ports.builds()
				if len(builds) != number {
					t.Fatalf("attempt %d: got %d build creates, want %d", number, len(builds), number)
				}
				job := f.latest()
				if number == 1 {
					runID = job.RunID
				}
				if job.Attempt != number || job.RunID != runID || job.RunSequence != 1 || job.Target != commitA {
					t.Fatalf("attempt %d did not continue the original run and target: %+v", number, job)
				}
				f.ports.finish(t, job, nil)
				if unmarked {
					originalName = job.Name
					var queued time.Time
					var issued, created, closed *time.Time
					requireOK(t, f.db.QueryRow(f.ctx, `select created_at, job_create_started_at, job_created_at, finished_at
						from codegraph_attempts where job_name = $1`, job.Name).Scan(&queued, &issued, &created, &closed))
					if issued == nil || !issued.Equal(queued) || created != nil || closed != nil || !queued.Equal(f.now) {
						t.Fatalf("fixture lacks an open attempt issued without a created mark: queued=%v issued=%v created=%v closed=%v", queued, issued, created, closed)
					}
					f.now = queued.Add(25 * time.Hour)
					delete(f.ports.jobs, job.Name)
					if tc.restart {
						f.restart()
					}
				}
				f.tick()
				if unmarked {
					for _, posted := range f.ports.builds()[number:] {
						if posted.Name == job.Name {
							t.Fatalf("recreated unmarked attempt %s at age 25 hours", job.Name)
						}
					}
					var outcome string
					var created, finished *time.Time
					requireOK(t, f.db.QueryRow(f.ctx, `select outcome, job_created_at, finished_at
						from codegraph_attempts where job_name = $1`, job.Name).Scan(&outcome, &created, &finished))
					if outcome != "no result" || created != nil || finished == nil || !finished.Equal(f.now) {
						t.Fatalf("25-hour attempt did not close as an unmarked failure: outcome=%q created=%v finished=%v", outcome, created, finished)
					}
				}
				if number < 5 {
					if got := f.runState(job.Name); got != "open" || len(f.ports.failures) != 0 {
						t.Fatalf("attempt %d ended the run before exhaustion: state=%q alerts=%v", number, got, f.ports.failures)
					}
					f.now = f.now.Add(waits[number-1])
				}
			}

			var state, outcome string
			var finished *time.Time
			requireOK(t, f.db.QueryRow(f.ctx, `select state, outcome, finished_at from codegraph_runs where run_id = $1`, runID).
				Scan(&state, &outcome, &finished))
			if state != "failed" || outcome != "no result" || finished == nil || !finished.Equal(f.now) || !slices.Equal(f.ports.failures, []string{"no result"}) {
				t.Fatalf("run did not fail with exactly one alert: state=%q outcome=%q finished=%v alerts=%v", state, outcome, finished, f.ports.failures)
			}
			f.tick()
			f.repair()
			f.tick()
			repair := f.latest()
			if repair.Attempt != 1 || repair.RunID == runID || repair.RunSequence != 2 || repair.Target != commitA || repair.Name == originalName {
				t.Fatalf("repair did not create a fresh run for the original target %s: %+v", commitA, repair)
			}
			var originalCreates int
			builds := f.ports.builds()
			for _, posted := range builds {
				if posted.Name == originalName {
					originalCreates++
				}
			}
			if originalCreates != 1 || len(builds) != 6 || !slices.Equal(f.ports.failures, []string{"no result"}) {
				t.Fatalf("history after repair: original Job %q created %d times, total creates=%d, alerts=%v", originalName, originalCreates, len(builds), f.ports.failures)
			}
		})
	}
}
