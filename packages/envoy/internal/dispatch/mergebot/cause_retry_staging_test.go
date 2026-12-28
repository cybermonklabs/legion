package mergebot_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

func stagingFile(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func retryRig(t *testing.T) *stagingRig {
	t.Helper()
	r := newStagingRig(t)
	r.g.jobs[100] = redStagingJobs()
	r.g.failures[100] = mergebot.RunFailures{Jobs: failureEntries(stagingFile(t, "staging-failed-targets.json"))}
	return r
}

func requireNoRetry(t *testing.T, r *stagingRig, want mergebot.StagingVerdict) {
	t.Helper()
	r.step(t)
	s := r.first(t)
	if len(s.Pushes) != 1 || s.Pushes[0].HasRetry || s.Verdict != want {
		t.Fatalf("unexpected retry or verdict: %+v; logs %s", s, r.logs.String())
	}
}

func TestMergeBotDoesNotStartAKeyedRetryFromAFailedTest(t *testing.T) {
	t.Parallel()
	requireNoRetry(t, retryRig(t), mergebot.StagingLeaves)
}

func TestMergeBotNeverLandsOnAStoredRetry(t *testing.T) {
	for _, row := range []struct {
		name, reason, pairs string
		pretested           bool
	}{
		{"retry push", "retry", historicalPairs(), false},
		{"carried retry push", "outside_cancel", historicalPairs(), false},
		{"retry marker without pairs", "retry", `[]`, false},
		{"retry accepted before upgrade", "retry", historicalPairs(), true},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := retryRig(t)
			gh := wireLandingGitHub(r)
			r.b.Modes[stagingRepo] = mergebot.ModeLand
			r.g.jobs[100] = []mergebot.RunJob{{Name: contracts.CIOKJob, Status: "in_progress"}}
			r.step(t)
			s := r.first(t)
			if len(s.Pushes) != 1 || s.Pushes[0].Run != 100 || s.Verdict != "" {
				t.Fatalf("original staging was not in flight: %+v", s)
			}
			ref := fmt.Sprintf("automation/merge-bot/%s/2", s.ID)
			if _, err := r.p.Exec(t.Context(), `insert into merge_bot_staging_pushes(repo,staging,n,ref,reason,run,sent_at,completed_at,retry) values($1,$2,2,$3,$4,200,now(),now(),$5::jsonb)`, stagingRepo, s.ID, ref, row.reason, row.pairs); err != nil {
				t.Fatal(err)
			}
			if row.pretested {
				if ok, err := r.s.EndStaging(t.Context(), stagingRepo, s.ID, 2, 200, mergebot.StagingPassed, nil, nil, mergebot.ModeLand); err != nil || !ok {
					t.Fatalf("could not seed a recorded pass: %t, %v", ok, err)
				}
			}
			r.g.jobs[200] = greenStagingJobs()
			r.g.runs = []mergebot.StagingRun{{
				Branch: ref, GroupRun: mergebot.GroupRun{ID: 200, Attempt: 1, Completed: true, Conclusion: "success"},
			}}
			r.step(t)
			got := r.first(t)
			want := mergebot.StagingRetryUnproven
			if row.pretested {
				want = mergebot.StagingNotReady
			}
			if got.Verdict != want || got.EndedAt.IsZero() || len(got.Pushes) != 2 || len(recoveryLeft(t, r)) != 0 {
				t.Fatalf("legacy retry should not land or name a member: %+v; logs %s", got, r.logs.String())
			}
			if len(gh.calls) != 0 {
				t.Fatalf("legacy retry triggered GitHub writes: %v", gh.calls)
			}
			var intact bool
			if err := r.p.QueryRow(t.Context(), `select retry=$3::jsonb from merge_bot_staging_pushes where repo=$1 and staging=$2 and n=2`, stagingRepo, s.ID, row.pairs).Scan(&intact); err != nil || !intact {
				t.Fatalf("legacy evidence changed: %t, %v", intact, err)
			}
		})
	}
}

func historicalPairs() string {
	return `[{"Target":"//pkg:x_test","Key":"` + strings.Repeat("a", 64) + `","Members":[2]}]`
}

func TestMergeBotRedGroupDoesNotDependOnUnusedFailureTimestamp(t *testing.T) {
	t.Parallel()
	t.Run("GitHub refuses the timestamp", func(t *testing.T) {
		r := retryRig(t)
		r.b.StagingGitHub = noFailureTimestamp{r.g}
		requireNoRetry(t, r, mergebot.StagingLeaves)
	})
	t.Run("database has no timestamp column", func(t *testing.T) {
		r := retryRig(t)
		var present bool
		if err := r.p.QueryRow(t.Context(), `select exists (
			select from pg_attribute
			where attrelid = 'public.merge_bot_stagings'::regclass
				and attname = 'first_failure' and not attisdropped
		)`).Scan(&present); err != nil {
			t.Fatal(err)
		}
		if present {
			t.Fatal("merge_bot_stagings still has the first_failure column")
		}
		requireNoRetry(t, r, mergebot.StagingLeaves)
	})
}

type noFailureTimestamp struct{ mergebot.StagingReads }

func (noFailureTimestamp) AttemptStarted(context.Context, string, int64, int) (time.Time, error) {
	return time.Time{}, errors.New("GitHub refuses the unused attempt start")
}
