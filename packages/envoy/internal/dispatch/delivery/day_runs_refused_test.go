package delivery

import (
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

func TestADayPastTheRunBoundIsRefusedByNameAndTheNextDayAnswered(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	settings := DeliverySettings{DeployRepo: waitingRepo, ProductionJobNames: []string{waitingJob}, ProductionApplyStepName: new(waitingStep)}
	names := settings.Production().JudgedJobNames()
	days := []time.Time{time.Date(2024, 6, 1, 0, 0, 0, 0, time.UTC), time.Date(2024, 6, 2, 0, 0, 0, 0, time.UTC)}
	end := days[1].AddDate(0, 0, 1)
	const bound = 50

	seedFirstDay := func(t *testing.T, from, to int) {
		t.Helper()
		for _, seed := range []struct {
			kind, branch, event string
			first               int
		}{{"pr_checks", "feature/x", "pull_request", 1}, {"deploy", "main", "push", 1_000_000}} {
			if _, err := pool.Exec(ctx, `
				insert into delivery_runs (repo, run_id, kind, pr_number, head_sha, head_commit_at,
					started_at, completed_at, created_at, url, head_branch, event, conclusion)
				select $1::text, $2::bigint + n, $3::text, case when $3::text = 'pr_checks' then (n % 10)::int + 1 end,
					lpad(($2::bigint + n)::text, 40, '0'), at, at, at + interval '1 minute', at,
					'https://github.com/' || $1::text || '/actions/runs/' || ($2::bigint + n), $4::text, $5::text, 'success'
				from generate_series($6::int, $7::int - 1) n, lateral (select $8::timestamptz + n * interval '500 milliseconds' as at) moment
			`, settings.DeployRepo, seed.first, seed.kind, seed.branch, seed.event, from, to, days[0].Add(time.Minute)); err != nil {
				t.Fatalf("seed %d %s runs on the first day: %v", to-from, seed.kind, err)
			}
		}
	}

	seedFirstDay(t, 0, bound)
	second := days[1].Add(2 * time.Hour)
	if _, err := pool.Exec(ctx, `
		insert into delivery_runs (repo, run_id, kind, pr_number, head_sha, head_commit_at,
			started_at, completed_at, created_at, url, head_branch, event, conclusion)
		values ($1, 5000001, 'pr_checks', 7, lpad('5000001', 40, '0'), $2, $2, $2::timestamptz + interval '10 minutes', $2,
			'https://github.com/' || $1 || '/actions/runs/5000001', 'feature/y', 'pull_request', 'success'),
		($1, 5000002, 'deploy', null, lpad('5000002', 40, '0'), $2, $2, $2::timestamptz + interval '1 hour', $2,
			'https://github.com/' || $1 || '/actions/runs/5000002', 'main', 'push', 'success')
	`, settings.DeployRepo, second); err != nil {
		t.Fatalf("seed the second day's runs: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		insert into delivery_run_jobs (repo, run_id, name, started_at, completed_at, conclusion, apply_step, apply_step_conclusion)
		values ($1, 5000001, 'test / unit', $2, $2::timestamptz + interval '10 minutes', 'success', null, null),
		($1, 5000002, $3, $2, $2::timestamptz + interval '1 hour', 'success', $4, 'success')
	`, settings.DeployRepo, second, waitingJob, waitingStep); err != nil {
		t.Fatalf("seed the second day's jobs: %v", err)
	}

	t.Run("at the bound", func(t *testing.T) {
		ci, err := readCIDays(ctx, pool, settings.DeployRepo, days, names, bound)
		if err != nil {
			t.Fatal(err)
		}
		wantCI, err := ReadCIRows(ctx, pool, settings.DeployRepo, days[0], days[1], names)
		if err != nil {
			t.Fatal(err)
		}
		if len(ci) != len(days) {
			t.Fatalf("ReadCIDays answered %d days, want %d", len(ci), len(days))
		}
		if ci[0].Refused != nil || ci[1].Refused != nil {
			t.Errorf("ReadCIDays refused a day at or below the bound: %v, %v", ci[0].Refused, ci[1].Refused)
		}
		if len(ci[0].Checks.Runs) != bound || len(ci[0].Deploys.Runs) != bound || !reflect.DeepEqual(ci[0].CIRows, wantCI) {
			t.Errorf("first day's CI holds %d checks and %d pushes, want all %d of each in ReadCIRows' order and with its jobs",
				len(ci[0].Checks.Runs), len(ci[0].Deploys.Runs), bound)
		}

		deploys, err := readDaysDeploys(ctx, pool, settings, days, false, bound)
		if err != nil {
			t.Fatal(err)
		}
		wantDeploys, err := ReadDeploys(ctx, pool, settings, days[0], days[1])
		if err != nil {
			t.Fatal(err)
		}
		if len(deploys.Deploys) != len(days) || len(deploys.Refused) != len(days) {
			t.Fatalf("ReadDaysDeploys answered %d days with %d refusal slots, want %d of each", len(deploys.Deploys), len(deploys.Refused), len(days))
		}
		if deploys.Refused[0] != nil || deploys.Refused[1] != nil {
			t.Errorf("ReadDaysDeploys refused a day at or below the bound: %v, %v", deploys.Refused[0], deploys.Refused[1])
		}
		if len(deploys.Deploys[0].Started.Runs) != bound || !reflect.DeepEqual(deploys.Deploys[0], wantDeploys) {
			t.Errorf("first day's deploys hold %d runs, want all %d in ReadDeploys' order and with its jobs", len(deploys.Deploys[0].Started.Runs), bound)
		}
	})

	t.Run("at the bound with applies, which the next day's first ship joins", func(t *testing.T) {
		wantDeploys, err := ReadDeploys(ctx, pool, settings, days[0], days[1])
		if err != nil {
			t.Fatal(err)
		}
		const applyRuns = bound + 1
		answered, err := readDaysDeploys(ctx, pool, settings, days, true, applyRuns)
		if err != nil {
			t.Fatal(err)
		}
		if answered.Refused[0] != nil || answered.Refused[1] != nil {
			t.Errorf("ReadDaysDeploys refused a day at or below the bound: %v, %v", answered.Refused[0], answered.Refused[1])
		}
		if len(answered.Deploys[0].Started.Runs) != bound || !reflect.DeepEqual(answered.Deploys[0], wantDeploys) {
			t.Errorf("first day's deploys hold %d runs, want all %d in ReadDeploys' order and with its jobs", len(answered.Deploys[0].Started.Runs), bound)
		}
		refused, err := readDaysDeploys(ctx, pool, settings, days, true, bound)
		if err != nil {
			t.Fatal(err)
		}
		if got := refused.Refused[0]; got == nil || got.Rows != RefusedApplyRuns {
			t.Errorf("a day of %d started runs and %d apply runs, read with bound %d, is refused as %v, want %s", bound, applyRuns, bound, got, RefusedApplyRuns)
		}
	})

	t.Run("one past the bound", func(t *testing.T) {
		seedFirstDay(t, bound, bound+1)
		firstWindow := fmt.Sprintf("[%s, %s)", days[0].Format(time.RFC3339Nano), days[1].Format(time.RFC3339Nano))
		checkRefusal := func(t *testing.T, got *RefusedWindow, want RefusedRows) {
			t.Helper()
			if got == nil || !got.From.Equal(days[0]) || !got.To.Equal(days[1]) || got.Repo != settings.DeployRepo || got.Bound != bound || got.Rows != want {
				t.Fatalf("first day's refusal is %#v, want %s of %s in %s, bound %d", got, want, settings.DeployRepo, firstWindow, bound)
			}
			text := got.String()
			for _, part := range []string{firstWindow, fmt.Sprintf("more than %d ", bound), settings.DeployRepo, string(want)} {
				if !strings.Contains(text, part) {
					t.Errorf("refusal %q does not name %q", text, part)
				}
			}
		}

		ci, err := readCIDays(ctx, pool, settings.DeployRepo, days, names, bound)
		if err != nil {
			t.Fatal(err)
		}
		wantCI, err := ReadCIRows(ctx, pool, settings.DeployRepo, days[1], end, names)
		if err != nil {
			t.Fatal(err)
		}
		if len(wantCI.Checks.Runs) != 1 || len(wantCI.Deploys.Runs) != 1 {
			t.Fatalf("the second day's own read holds %d check runs and %d deploys, want one of each", len(wantCI.Checks.Runs), len(wantCI.Deploys.Runs))
		}
		if len(ci) != len(days) {
			t.Fatalf("ReadCIDays answered %d days, want %d", len(ci), len(days))
		}
		checkRefusal(t, ci[0].Refused, RefusedPRChecksRuns)
		if !reflect.DeepEqual(ci[0].CIRows, CIRows{}) {
			t.Error("ReadCIDays returned rows for the refused first day")
		}
		if ci[1].Refused != nil || !reflect.DeepEqual(ci[1].CIRows, wantCI) {
			t.Errorf("ReadCIDays did not match the second day's ReadCIRows (refusal: %v)", ci[1].Refused)
		}

		wantDeploys, err := ReadDeploys(ctx, pool, settings, days[1], end)
		if err != nil {
			t.Fatal(err)
		}
		if len(wantDeploys.Started.Runs) != 1 || len(wantDeploys.Applies) != 1 {
			t.Fatalf("the second day's own read holds %d deploy runs and %d applies, want one of each", len(wantDeploys.Started.Runs), len(wantDeploys.Applies))
		}
		for _, applies := range []bool{false, true} {
			t.Run(fmt.Sprintf("applies=%v", applies), func(t *testing.T) {
				deploys, err := readDaysDeploys(ctx, pool, settings, days, applies, bound)
				if err != nil {
					t.Fatal(err)
				}
				if len(deploys.Deploys) != len(days) || len(deploys.Refused) != len(days) {
					t.Fatalf("ReadDaysDeploys answered %d days with %d refusal slots, want %d of each", len(deploys.Deploys), len(deploys.Refused), len(days))
				}
				checkRefusal(t, deploys.Refused[0], RefusedDeployRuns)
				if !reflect.DeepEqual(deploys.Deploys[0], Deploys{}) {
					t.Error("ReadDaysDeploys returned deploys for the refused first day")
				}
				if deploys.Refused[1] != nil || !reflect.DeepEqual(deploys.Deploys[1], wantDeploys) {
					t.Errorf("ReadDaysDeploys did not match the second day's ReadDeploys (refusal: %v)", deploys.Refused[1])
				}
				if applies {
					if _, err := deploys.Applies.Since(days[0]); err == nil {
						t.Error("Applies.Since answered apply runs for the refused first day")
					}
					if runs := deploys.Applies.Runs; len(runs) != 1 || runs[0].RunID != 5000002 {
						t.Errorf("shared apply list has %d runs, want only run 5000002 from the answered second day", len(runs))
					}
				}
			})
		}
	})

	t.Run("the exported reads send the production bound", func(t *testing.T) {
		statements := &storetest.StatementArgsRecorder{}
		traced := storetest.Traced(t, pool, statements, nil)
		ci, err := ReadCIDays(ctx, traced, settings.DeployRepo, days, names)
		if err != nil {
			t.Fatal(err)
		}
		if ci[0].Refused != nil || len(ci[0].Checks.Runs) != bound+1 || len(ci[0].Deploys.Runs) != bound+1 {
			t.Errorf("ReadCIDays answered %d checks and %d pushes of the first day (refusal: %v), want %d of each",
				len(ci[0].Checks.Runs), len(ci[0].Deploys.Runs), ci[0].Refused, bound+1)
		}
		for _, applies := range []bool{false, true} {
			deploys, err := ReadDaysDeploys(ctx, traced, settings, days, applies)
			if err != nil {
				t.Fatal(err)
			}
			if deploys.Refused[0] != nil || len(deploys.Deploys[0].Started.Runs) != bound+1 {
				t.Errorf("ReadDaysDeploys with applies=%v answered %d deploy runs of the first day (refusal: %v), want %d",
					applies, len(deploys.Deploys[0].Started.Runs), deploys.Refused[0], bound+1)
			}
		}
		if _, err := ReadCIRows(ctx, traced, settings.DeployRepo, days[0], days[1], names); err != nil {
			t.Fatal(err)
		}
		if _, err := ReadDeploys(ctx, traced, settings, days[0], days[1]); err != nil {
			t.Fatal(err)
		}
		for _, reads := range []struct {
			what, window string
			sent, limit  int
		}{
			{"the days' runs", "as d(from_at, to_at, i)", 4, maxRunsPerWindow + 1},
			{"one window's runs", "started_at >= $3 and started_at < $4", 3, maxRunsPerWindow},
		} {
			sent := statements.Matching("delivery_runs", reads.window)
			if len(sent) != reads.sent {
				t.Errorf("the exported reads sent %d reads of %s, want %d", len(sent), reads.what, reads.sent)
			}
			for _, statement := range sent {
				if got := statement.Args[len(statement.Args)-1]; got != reads.limit {
					t.Errorf("a read of %s is limited to %v runs, want %d:\n%s", reads.what, got, reads.limit, statement.SQL)
				}
			}
		}
	})
}
