package mergebot_test

import (
	"errors"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

func TestStagingUnlistedRunGraceIsTheBotsInterval(t *testing.T) {
	t.Parallel()
	r := newStagingRig(t)
	r.b.Intervals = mergebot.FastIntervals()
	r.g.noRuns = true
	r.step(t)
	s := r.first(t)
	if len(s.Pushes) != 1 || s.Pushes[0].SentAt.IsZero() || s.Pushes[0].Run != 0 {
		t.Fatalf("the push was not sent unbound: %+v", s)
	}
	if _, err := r.p.Exec(t.Context(), `update merge_bot_staging_pushes set sent_at=now()-interval '11 seconds' where staging=$1`, s.ID); err != nil {
		t.Fatal(err)
	}
	r.step(t)
	if got := r.first(t); got.Cancels["start"] != 1 || len(got.Pushes) != 2 {
		t.Fatalf("a run never listed past the bot's fast grace was not restarted: %+v", got)
	}
}

func TestStagingMissingBoundRunGraceIsTheBotsInterval(t *testing.T) {
	t.Parallel()
	r := newStagingRig(t)
	r.b.Intervals = mergebot.FastIntervals()
	r.g.jobs[100] = []mergebot.RunJob{{Name: mergebot.CIOKCheck, Status: "in_progress"}}
	r.step(t)
	s := r.first(t)
	if len(s.Pushes) != 1 || s.Pushes[0].Run != 100 {
		t.Fatalf("the push did not bind its run: %+v", s)
	}
	r.g.noRuns = true
	if _, err := r.p.Exec(t.Context(), `update merge_bot_staging_pushes set sent_at=now()-interval '11 seconds' where staging=$1`, s.ID); err != nil {
		t.Fatal(err)
	}
	r.step(t)
	if got := r.first(t); got.Cancels["start"] != 1 || len(got.Pushes) != 2 {
		t.Fatalf("a bound run missing past the bot's fast grace was not restarted: %+v", got)
	}
}

func TestDeploymentMissingRunGrace(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		grace  time.Duration
		pushes int
	}{{"Legion", 10 * time.Minute, 1}, {"operator", 2 * time.Minute, 2}} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newStagingRig(t)
			r.b.StagingConfig.RunGrace = row.grace
			r.g.noRuns = true
			r.step(t)
			first := r.first(t)
			if len(first.Pushes) != 1 || first.Pushes[0].SentAt.IsZero() || first.Pushes[0].Run != 0 {
				t.Fatalf("setup did not send an unbound push: %+v", first.Pushes)
			}
			if _, err := r.p.Exec(t.Context(), `update merge_bot_staging_pushes set sent_at=now()-interval '5 minutes' where staging=$1`, first.ID); err != nil {
				t.Fatal(err)
			}
			r.step(t)
			if got := len(r.first(t).Pushes); got != row.pushes {
				t.Fatalf("grace=%s, pushes=%d, want %d", row.grace, got, row.pushes)
			}
			t.Logf("grace=%s, pushes=%d", row.grace, row.pushes)
		})
	}
}

func TestDeploymentStallBudget(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		budget  time.Duration
		verdict mergebot.StagingVerdict
	}{{"Legion", 30 * time.Minute, ""}, {"operator", 3 * time.Minute, mergebot.StagingStalled}} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newStagingRig(t)
			r.b.StagingConfig.StallAfter = row.budget
			r.b.Builder = refusingStagingWork{StagingBuilder: r.builder, err: errors.New("worker unavailable")}
			r.step(t)
			first := r.first(t)
			if !first.EndedAt.IsZero() || first.SHA != "" {
				t.Fatalf("setup did not leave an unfinished build: %+v", first)
			}
			if _, err := r.p.Exec(t.Context(), `update merge_bot_stagings set started_at=now()-interval '5 minutes' where id=$1`, first.ID); err != nil {
				t.Fatal(err)
			}
			r.step(t)
			if got := r.first(t).Verdict; got != row.verdict {
				t.Fatalf("stall budget=%s, verdict=%q, want %q", row.budget, got, row.verdict)
			}
			t.Logf("stall budget=%s, verdict=%q", row.budget, row.verdict)
		})
	}
}

func TestDeploymentExemptJobDoesNotCauseARetry(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, exempt, cancelled string
		pushes                  int
	}{
		{"Legion", "private-names", "private-names", 1},
		{"operator", "policy scan", "policy scan", 1},
		{"different job still counts", "policy scan", "private-names", 2},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newStagingRig(t)
			r.b.StagingConfig.ExemptJob = row.exempt
			r.d.completed, r.d.conclusion = true, "success"
			r.g.jobs[100] = []mergebot.RunJob{
				{Name: "ci-ok", Status: "completed", Conclusion: "success"},
				{Name: row.cancelled, Status: "completed", Conclusion: "cancelled"},
			}
			r.step(t)
			r.step(t)
			s := r.first(t)
			if len(s.Pushes) != row.pushes || s.Verdict != mergebot.StagingPassed {
				t.Fatalf("exempt=%q, cancelled=%q, pushes=%d, verdict=%q, want %d passing", row.exempt, row.cancelled, len(s.Pushes), s.Verdict, row.pushes)
			}
			t.Logf("exempt=%q, cancelled=%q, pushes=%d, verdict=%q", row.exempt, row.cancelled, len(s.Pushes), s.Verdict)
		})
	}
}

func TestCompletedWorkflowCancelledBeforeJobsRetries(t *testing.T) {
	t.Parallel()
	r := newStagingRig(t)
	r.d.ended = map[int64]string{100: "cancelled"}
	r.g.jobs[100] = []mergebot.RunJob{}
	r.step(t)
	r.step(t)
	s := r.first(t)
	if len(s.Pushes) != 2 || s.Cancels["workflow"] != 1 || s.Verdict != mergebot.StagingPassed {
		t.Fatalf("cancelled run without jobs: pushes=%+v cancellations=%v verdict=%q", s.Pushes, s.Cancels, s.Verdict)
	}
	t.Logf("cancelled run without jobs: %d pushes, %d workflow cancellation, verdict=%q", len(s.Pushes), s.Cancels["workflow"], s.Verdict)
}
