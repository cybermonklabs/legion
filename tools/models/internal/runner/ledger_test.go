package runner

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/tools/models/internal/checker"
)

// ledgerFixture uses the real whole/continued boundaries, but never starts a checker process.
func ledgerFixture(t *testing.T, kind string) (*Checkpoints, func(context.Context, time.Duration, checker.Run) checker.Output) {
	t.Helper()
	s, m := searchFixture(t)
	q, err := s.newSearch(t.Context(), *m, "simulate", *m.Depths["ci"].Simulate)
	if err != nil {
		t.Fatal(err)
	}
	ck, err := OpenCheckpoints(t.TempDir(), "fixture", "ci", "row", continuedCommit, 1, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	ck.Beat, ck.Slice = 20*time.Millisecond, 300*time.Millisecond
	tree := t.TempDir()
	file(t, tree, "fixture.tla", "---- MODULE fixture ----\n====\n")
	return ck, func(ctx context.Context, limit time.Duration, run checker.Run) checker.Output {
		s.Capture = run
		if kind == "continued" {
			return q.continued(ctx, ck, &tlaModule{dir: tree}, "fixture", tlcCheck{op: "q_inv", expr: "mutex"}, "config", nil, t.TempDir(), "main", limit, nil)
		}
		out, _, _ := q.whole(ctx, ck, tree, "ledger check", limit, func(ctx context.Context, remaining time.Duration) (checker.Output, string, []byte) {
			return run(ctx, checker.Command{Timeout: remaining}), "", nil
		})
		return out
	}
}

func ledgerCheckDir(t *testing.T, ck *Checkpoints) string {
	t.Helper()
	dirs, err := filepath.Glob(filepath.Join(ck.Dir, "checks", "*"))
	if err != nil || len(dirs) != 1 {
		t.Fatalf("check directories %v: %v", dirs, err)
	}
	return dirs[0]
}

func ledgerCredit(t *testing.T, ck *Checkpoints, epoch string) time.Duration {
	t.Helper()
	var credit struct{ Credit time.Duration }
	if err := readJSON(filepath.Join(ledgerCheckDir(t, ck), "ledger", epoch, "credit.json"), &credit); err != nil {
		t.Fatalf("missing acknowledged credit: %v", err)
	}
	return credit.Credit
}

func ledgerDie(t *testing.T, attempt func(context.Context, time.Duration, checker.Run) checker.Output, limit time.Duration) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	defer func() {
		if got := recover(); got != "abrupt loss" {
			t.Fatalf("death boundary recovered %v", got)
		}
	}()
	attempt(ctx, limit, func(context.Context, checker.Command) checker.Output { panic("abrupt loss") })
}

func TestLedgerAbruptLossChargesOnceAcrossRepeatedDeaths(t *testing.T) {
	for _, kind := range []string{"continued", "whole"} {
		t.Run(kind, func(t *testing.T) {
			ck, attempt := ledgerFixture(t, kind)
			limit := 2 * time.Second
			ledgerDie(t, attempt, limit)
			first := ledgerCredit(t, ck, "e1")
			ledgerDie(t, attempt, limit)
			second := ledgerCredit(t, ck, "e2")
			out := attempt(t.Context(), limit, func(_ context.Context, c checker.Command) checker.Output {
				if want := limit - first - second; c.Timeout != want {
					t.Errorf("grant %s, want %s after charging each lost epoch once", c.Timeout, want)
				}
				return checker.Output{Code: -1, Problem: checker.TimedOutAfter(c.Timeout), Timeout: c.Timeout, Elapsed: new(10 * time.Millisecond)}
			})
			if out.Elapsed == nil || *out.Elapsed != 10*time.Millisecond || !strings.Contains(out.Problem, "measured ") || !strings.Contains(out.Problem, "charged ") || !out.TimedOut() {
				t.Fatalf("lost credits presented as measured runtime or pass: %+v", out)
			}
		})
	}
}

func TestLedgerIdleGapAddsNoChargeAndClosedBeatsCredit(t *testing.T) {
	for _, kind := range []string{"continued", "whole"} {
		t.Run(kind, func(t *testing.T) {
			ck, attempt := ledgerFixture(t, kind)
			// Old timestamps model a long idle interval without sleeping.
			ledgerDie(t, attempt, 2*time.Second)
			dir := ledgerCheckDir(t, ck)
			path := filepath.Join(dir, "ledger", "e1", "credit.json")
			old := time.Unix(1, 0)
			if err := os.Chtimes(path, old, old); err != nil {
				t.Fatal(err)
			}
			credit := ledgerCredit(t, ck, "e1")
			idle, stopIdle := context.WithCancel(t.Context())
			attempt(idle, 2*time.Second, func(_ context.Context, c checker.Command) checker.Output {
				if c.Timeout != 2*time.Second-credit {
					t.Errorf("idle gap changed the grant to %s", c.Timeout)
				}
				stopIdle()
				return checker.Output{Code: -1, Problem: checker.Interrupted}
			})
			if err := writeJSON(filepath.Join(dir, "ledger", "e1", "closed.json"), struct{ Elapsed time.Duration }{17 * time.Millisecond}); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(t.Context())
			out := attempt(ctx, 2*time.Second, func(_ context.Context, c checker.Command) checker.Output {
				if c.Timeout != 2*time.Second-17*time.Millisecond {
					t.Errorf("grant %s includes idle time or superseded credit", c.Timeout)
				}
				cancel()
				return checker.Output{Code: -1, Problem: checker.Interrupted, Elapsed: new(11 * time.Millisecond)}
			})
			if out.Elapsed == nil || *out.Elapsed != 28*time.Millisecond || out.Problem != checker.Interrupted {
				t.Fatalf("closed epochs did not preserve exact output: %+v", out)
			}
		})
	}
}

func TestLedgerFailedOpenNeverStartsChecker(t *testing.T) {
	for _, kind := range []string{"continued", "whole"} {
		t.Run(kind, func(t *testing.T) {
			ck, attempt := ledgerFixture(t, kind)
			ck.ledgerWrite = func(path string, value any) error {
				if filepath.Base(path) == "credit.json" {
					return errors.New("store refused credit")
				}
				return writeJSON(path, value)
			}
			started := false
			out := attempt(t.Context(), time.Second, func(context.Context, checker.Command) checker.Output {
				started = true
				return checker.Output{Text: tlcOK, Elapsed: new(time.Millisecond)}
			})
			if started || out.Code >= 0 || !strings.Contains(out.Problem, "ledger") || !strings.HasSuffix(out.Problem, ck.tail()) {
				t.Fatalf("failed open started=%t, output %+v", started, out)
			}
			ck.ledgerWrite = nil
			attempt(t.Context(), time.Second, func(_ context.Context, c checker.Command) checker.Output {
				if c.Timeout != time.Second {
					t.Errorf("failed open charged an unlanded credit: grant %s", c.Timeout)
				}
				return checker.Output{Text: tlcOK, Elapsed: new(time.Millisecond)}
			})
		})
	}
}

func TestLedgerStalledRenewalExpiresWithoutLateRevival(t *testing.T) {
	for _, kind := range []string{"continued", "whole"} {
		t.Run(kind, func(t *testing.T) {
			ck, attempt := ledgerFixture(t, kind)
			entered, unblock, landed := make(chan struct{}), make(chan struct{}), make(chan struct{})
			var credits atomic.Int32
			ck.ledgerWrite = func(path string, value any) error {
				if filepath.Base(path) == "credit.json" && credits.Add(1) == 2 {
					close(entered)
					<-unblock
					err := writeJSON(path, value)
					close(landed)
					return err
				}
				return writeJSON(path, value)
			}
			var runTime time.Duration
			out := attempt(t.Context(), 2*time.Second, func(ctx context.Context, _ checker.Command) checker.Output {
				started := time.Now()
				select {
				case <-entered:
				case <-time.After(time.Second):
					t.Error("renewal never reached the store")
					return checker.Output{Text: tlcOK, Elapsed: new(time.Millisecond)}
				}
				select {
				case <-ctx.Done():
					runTime = time.Since(started)
				case <-time.After(time.Second):
					t.Error("stalled renewal did not cancel the checker")
				}
				return checker.Output{Text: tlcOK, Elapsed: &runTime}
			})
			close(unblock)
			select {
			case <-landed:
			case <-time.After(time.Second):
				t.Error("late write never returned")
			}
			if out.Code >= 0 || out.TimedOut() || !strings.Contains(out.Problem, "ledger could not record the time") || !strings.HasSuffix(out.Problem, ck.tail()) || runTime <= 0 || runTime > ck.Slice || credits.Load() != 2 {
				t.Fatalf("guard revived or exceeded credit: output %+v, runtime %s, credits %d", out, runTime, credits.Load())
			}
		})
	}
}

func TestLedgerCreditsClipAtBoundAndTimeoutIsFinal(t *testing.T) {
	for _, kind := range []string{"continued", "whole"} {
		t.Run(kind, func(t *testing.T) {
			ck, attempt := ledgerFixture(t, kind)
			limit := 600 * time.Millisecond
			var largest atomic.Int64
			ck.ledgerWrite = func(path string, value any) error {
				if filepath.Base(path) == "credit.json" {
					data := value.(ledgerCreditRecord)
					if data.Credit > limit {
						t.Errorf("credit %s exceeds bound %s", data.Credit, limit)
					}
					largest.Store(int64(data.Credit))
				}
				return writeJSON(path, value)
			}
			out := attempt(t.Context(), limit, func(ctx context.Context, _ checker.Command) checker.Output {
				started := time.Now()
				select {
				case <-ctx.Done():
				case <-time.After(time.Second):
					t.Error("clipped credit did not stop the checker")
				}
				return checker.Output{Text: tlcOK, Elapsed: new(time.Since(started))}
			})
			if largest.Load() != int64(limit) || !out.TimedOut() || out.Problem != checker.TimedOutAfter(limit) || out.Code >= 0 {
				t.Fatalf("clipped credit was not a final timeout: %+v, largest %s", out, time.Duration(largest.Load()))
			}
			attempt(t.Context(), limit, func(context.Context, checker.Command) checker.Output {
				t.Error("final timeout restarted the checker")
				return checker.Output{}
			})
		})
	}
}

func TestLedgerGracefulInterruptionChargesExactMeasurement(t *testing.T) {
	for _, kind := range []string{"continued", "whole"} {
		t.Run(kind, func(t *testing.T) {
			ck, attempt := ledgerFixture(t, kind)
			ctx, cancel := context.WithCancel(t.Context())
			attempt(ctx, time.Second, func(context.Context, checker.Command) checker.Output {
				cancel()
				return checker.Output{Code: -1, Problem: checker.Interrupted, Elapsed: new(13 * time.Millisecond)}
			})
			var closed struct{ Elapsed time.Duration }
			if err := readJSON(filepath.Join(ledgerCheckDir(t, ck), "ledger", "e1", "closed.json"), &closed); err != nil || closed.Elapsed != 13*time.Millisecond {
				t.Fatalf("exact close %+v: %v", closed, err)
			}
			attempt(t.Context(), time.Second, func(_ context.Context, c checker.Command) checker.Output {
				if c.Timeout != time.Second-closed.Elapsed {
					t.Errorf("graceful grant %s, want exact unused bound", c.Timeout)
				}
				return checker.Output{Text: tlcOK, Elapsed: new(time.Millisecond)}
			})
		})
	}
}

func TestLedgerLegacyBalanceImportsOnceAndIsUnverified(t *testing.T) {
	for _, kind := range []string{"continued", "whole"} {
		t.Run(kind, func(t *testing.T) {
			ck, attempt := ledgerFixture(t, kind)
			// Discover the existing check key without allowing a command to complete.
			ledgerDie(t, attempt, 2*time.Second)
			dir := ledgerCheckDir(t, ck)
			if err := os.RemoveAll(filepath.Join(dir, "ledger")); err != nil {
				t.Fatal(err)
			}
			state := checkpointRecord{Spent: 40 * time.Millisecond}
			if kind == "continued" {
				state.Generation, state.Run = 1, tlcRunDir
				file(t, filepath.Join(dir, "g1", tlcRunDir), "queue.chkpt", "legacy checkpoint")
			}
			if err := writeJSON(filepath.Join(dir, "checkpoint.json"), state); err != nil {
				t.Fatal(err)
			}
			for i := range 2 {
				ctx, cancel := context.WithCancel(t.Context())
				out := attempt(ctx, 2*time.Second, func(_ context.Context, c checker.Command) checker.Output {
					if want := 2*time.Second - 40*time.Millisecond - time.Duration(i)*10*time.Millisecond; c.Timeout != want {
						t.Errorf("legacy grant %s, want %s", c.Timeout, want)
					}
					if kind == "continued" {
						data, err := os.ReadFile(filepath.Join(argAfterFlag(c, "-recover"), "queue.chkpt"))
						if err != nil || string(data) != "legacy checkpoint" {
							t.Errorf("legacy checkpoint was not recovered: %q, %v", data, err)
						}
					}
					cancel()
					return checker.Output{Code: -1, Problem: checker.Interrupted, Elapsed: new(10 * time.Millisecond)}
				})
				if !strings.Contains(out.Problem, "unverified legacy") || !strings.Contains(out.Problem, "measured ") || !strings.Contains(out.Problem, "charged ") {
					t.Fatalf("legacy balance reported as exact: %+v", out)
				}
			}
		})
	}
}

func TestLedgerFailedCloseLeavesCreditCharged(t *testing.T) {
	for _, kind := range []string{"continued", "whole"} {
		t.Run(kind, func(t *testing.T) {
			ck, attempt := ledgerFixture(t, kind)
			ck.ledgerWrite = func(path string, value any) error {
				if filepath.Base(path) == "closed.json" {
					return errors.New("close refused")
				}
				return writeJSON(path, value)
			}
			ctx, cancel := context.WithCancel(t.Context())
			out := attempt(ctx, time.Second, func(context.Context, checker.Command) checker.Output {
				cancel()
				return checker.Output{Code: -1, Problem: checker.Interrupted, Elapsed: new(10 * time.Millisecond)}
			})
			credit := ledgerCredit(t, ck, "e1")
			if !strings.Contains(out.Problem, "charged ") {
				t.Fatalf("failed close hidden: %+v", out)
			}
			attempt(t.Context(), time.Second, func(_ context.Context, c checker.Command) checker.Output {
				if c.Timeout != time.Second-credit {
					t.Errorf("failed close grant %s, want credit charged", c.Timeout)
				}
				return checker.Output{Text: tlcOK, Elapsed: new(time.Millisecond)}
			})
		})
	}
}

func TestLedgerLateAbandonedCreditSaturatesAbsorbedCharge(t *testing.T) {
	for _, kind := range []string{"continued", "whole"} {
		t.Run(kind, func(t *testing.T) {
			ck, attempt := ledgerFixture(t, kind)
			limit := 700 * time.Millisecond
			entered, unblock, landed, clipped := make(chan struct{}), make(chan struct{}), make(chan struct{}), make(chan struct{})
			var release sync.Once
			defer release.Do(func() { close(unblock) })
			var oldCredits atomic.Int32
			ck.ledgerWrite = func(path string, value any) error {
				if filepath.Base(path) == "credit.json" {
					if filepath.Base(filepath.Dir(path)) == "e1" && oldCredits.Add(1) == 2 {
						close(entered)
						<-unblock
						err := writeJSON(path, value)
						close(landed)
						return err
					}
					if filepath.Base(filepath.Dir(path)) == "e2" && value.(ledgerCreditRecord).Credit == limit-ck.Slice {
						err := writeJSON(path, value)
						close(clipped)
						return err
					}
				}
				return writeJSON(path, value)
			}
			ledgerDie(t, func(ctx context.Context, limit time.Duration, _ checker.Run) checker.Output {
				return attempt(ctx, limit, func(context.Context, checker.Command) checker.Output {
					select {
					case <-entered:
					case <-time.After(time.Second):
						t.Error("old renewal did not reach the store")
					}
					panic("abrupt loss")
				})
			}, limit)
			ledgerDie(t, func(ctx context.Context, limit time.Duration, _ checker.Run) checker.Output {
				return attempt(ctx, limit, func(context.Context, checker.Command) checker.Output {
					select {
					case <-clipped:
					case <-time.After(time.Second):
						t.Error("next epoch did not record its remaining bound")
					}
					release.Do(func() { close(unblock) })
					select {
					case <-landed:
					case <-time.After(time.Second):
						t.Error("old credit did not land after the next epoch opened")
					}
					panic("abrupt loss")
				})
			}, limit)
			if raw := ledgerCredit(t, ck, "e1") + ledgerCredit(t, ck, "e2"); raw <= limit {
				t.Fatalf("fixture did not produce excess raw credit: %s", raw)
			}
			out := attempt(t.Context(), limit, func(context.Context, checker.Command) checker.Output {
				t.Error("saturated charge restarted the checker")
				return checker.Output{Text: tlcOK}
			})
			want := checker.TimedOutAfter(limit) + "; measured 0s, charged 0.7s"
			if out.Problem != want || !out.TimedOut() || out.Code >= 0 || out.Elapsed == nil || *out.Elapsed != 0 {
				t.Fatalf("absorbed charge did not saturate at the bound: %+v, want %q", out, want)
			}
		})
	}
}
