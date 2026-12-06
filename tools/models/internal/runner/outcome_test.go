package runner

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/legion/tools/models/internal/checker"
	"github.com/sjawhar/legion/tools/models/internal/manifest"
	"github.com/sjawhar/legion/tools/models/internal/selection"
	"github.com/sjawhar/legion/tools/models/internal/verdict"
)

// checkpointedOutcomeFixture runs the existing mutex/live fixture through Runner.Run, rather
// than the session-only search helpers. The caller supplies only the TLC answers and stop time.
func checkpointedOutcomeFixture(t *testing.T) (Runner, []selection.Model, Options, *bytes.Buffer) {
	t.Helper()
	s, m := searchFixture(t)
	m.Properties = []manifest.Property{{Name: "mutex", Kind: "hold"}, {Name: "live", Kind: "hold", Temporal: true}}
	s.env["APALACHE_VERSION"], s.env["JAVA_HOME"] = "0.62.4", "/jre"
	s.Tools = func(context.Context, string, bool, io.Writer) (map[string]string, error) { return s.env, nil }
	ck, err := OpenCheckpoints(t.TempDir(), m.ID, "ci", "row", continuedCommit, 1, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	return s.Runner, []selection.Model{selected(*m, "exhaustive")}, Options{Depth: "ci", Jobs: 1, Checkpoints: ck}, s.Stdout.(*bytes.Buffer)
}

// readRowOutcome also holds the durable rows to the actual report lines printed by Runner.Run.
func readRowOutcome(t *testing.T, options Options, stdout *bytes.Buffer, began time.Time, code int, status outcomeStatus) rowOutcome {
	t.Helper()
	var got rowOutcome
	if err := readJSON(filepath.Join(options.Checkpoints.Dir, "outcome.json"), &got); err != nil {
		t.Fatal(err)
	}
	ck := options.Checkpoints
	if got.rowRecord != (rowRecord{ck.Model, ck.Depth, ck.Row, ck.Commit}) || got.Status != status || got.ExitCode != code ||
		got.Written.Before(began) || got.Written.After(time.Now()) || got.Written.Location() != time.UTC || got.Rows == nil {
		t.Fatalf("outcome %+v; want status %s, exit %d, this row's identity, rows and write time", got, status, code)
	}
	printed := []outcomeRow{}
	for line := range strings.SplitSeq(stdout.String(), "\n") {
		word, _, _ := strings.Cut(line, " ")
		if slices.Contains([]string{verdict.Pass, verdict.Fail, verdict.NoResult, verdict.NotRun, verdict.Deferred}, word) && strings.Contains(line, " [backend=") {
			printed = append(printed, outcomeRow{Status: word, Line: line})
		}
	}
	if !reflect.DeepEqual(got.Rows, printed) {
		t.Fatalf("durable rows %+v; printed rows %+v", got.Rows, printed)
	}
	return got
}

// outcomeInterruptWriter delivers an interrupt while the final summary is being written.
type outcomeInterruptWriter struct {
	io.Writer
	cancel context.CancelFunc
}

func (w outcomeInterruptWriter) Write(data []byte) (int, error) {
	if bytes.HasPrefix(data, []byte("## Formal models\n")) {
		w.cancel()
	}
	return w.Writer.Write(data)
}

func TestCheckpointedRowRunWritesOutcome(t *testing.T) {
	for _, name := range []string{"pass", "fail", "own-time", "interrupt", "report-interrupt", "report-error", "own-time-report-error", "summary-error", "zero", "tools-error", "setup-error", "scratch-error", "notrun", "mixed-fail", "mixed-unrelated-noresult", "overwrite"} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("MODELS_JAVA", "1")
			if name == "notrun" {
				t.Setenv("MODELS_JAVA", "0")
			}
			synctest.Test(t, func(t *testing.T) {
				r, models, options, stdout := checkpointedOutcomeFixture(t)
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				waiting := slices.Contains([]string{"own-time", "own-time-report-error", "mixed-fail", "mixed-unrelated-noresult", "overwrite"}, name)
				if waiting {
					options.Checkpoints.Deadline = time.Now().Add(wrapUp + 3*time.Second)
				}
				var started []string
				r.Capture = func(ctx context.Context, c checker.Command) checker.Output {
					if isTranspile(c) {
						return transpiledFrom(t, c)
					}
					if !isTLC(c) {
						t.Errorf("unexpected checker: %v", c.Args)
						return checker.Output{Code: -1, Problem: "unexpected checker"}
					}
					check := tlcCheckOf(t, c)
					started = append(started, check)
					if check == "q_inv == mutex" {
						switch name {
						case "fail", "mixed-fail":
							return checker.Output{Text: tlcBad, Code: 12, Elapsed: new(time.Second)}
						case "mixed-unrelated-noresult":
							return checker.Output{Code: -1, Problem: "checker unavailable", Elapsed: new(time.Second)}
						}
					}
					if check == "q_temporalProps == live" {
						if name == "interrupt" {
							cancel()
							return checker.Output{Code: -1, Problem: checker.Interrupted, Elapsed: new(time.Second)}
						}
						if waiting {
							<-ctx.Done()
							return checker.Output{Code: -1, Problem: checker.Interrupted, Elapsed: new(time.Second)}
						}
					}
					return checker.Output{Text: tlcOK, Elapsed: new(time.Second)}
				}
				wantStatus, wantCode, wantErr := outcomePass, 0, false
				switch name {
				case "fail", "mixed-fail":
					wantStatus, wantCode = outcomeFail, 1
				case "own-time", "overwrite":
					wantStatus, wantCode = outcomeContinues, 1
				case "interrupt", "mixed-unrelated-noresult":
					wantStatus, wantCode = outcomeNoResult, 1
				case "report-interrupt":
					r.Stdout = outcomeInterruptWriter{Writer: stdout, cancel: cancel}
					wantStatus, wantCode = outcomeNoResult, 1
				case "report-error", "own-time-report-error":
					options.Report = options.Checkpoints.Dir // A directory cannot be a report file.
					wantStatus, wantCode, wantErr = outcomeNoResult, 1, true
				case "summary-error":
					options.Summary = options.Checkpoints.Dir
					wantStatus, wantCode, wantErr = outcomeNoResult, 1, true
				case "zero":
					models, wantStatus = nil, outcomeNoResult
				case "tools-error":
					r.Tools = func(context.Context, string, bool, io.Writer) (map[string]string, error) {
						return nil, errors.New("tools unavailable")
					}
					wantStatus, wantCode = outcomeNoResult, 1
				case "setup-error":
					models[0].Dir = "missing-model-directory"
					wantStatus, wantCode = outcomeNoResult, 1
				case "scratch-error":
					t.Setenv("TMPDIR", filepath.Join(options.Checkpoints.Dir, "missing"))
					wantStatus, wantCode, wantErr = outcomeNoResult, 1, true
				case "notrun":
					wantStatus, wantCode = outcomeNotRun, 3
				}
				began := time.Now()
				code, err := r.Run(ctx, models, options)
				if code != wantCode || (err != nil) != wantErr {
					t.Fatalf("Run = (%d, %v); want (%d, error=%t)", code, err, wantCode, wantErr)
				}
				got := readRowOutcome(t, options, stdout, began, code, wantStatus)
				switch name {
				case "pass", "fail", "own-time", "mixed-fail", "mixed-unrelated-noresult", "overwrite", "report-interrupt", "report-error", "own-time-report-error", "summary-error":
					if !slices.Equal(started, []string{"q_inv == mutex", "q_temporalProps == live"}) || len(got.Rows) != 2 {
						t.Fatalf("started %q; outcome %+v", started, got)
					}
					first, second := verdict.Pass, verdict.Pass
					if name == "fail" || name == "mixed-fail" {
						first = verdict.Fail
					} else if name == "mixed-unrelated-noresult" {
						first = verdict.NoResult
						if !strings.Contains(got.Rows[0].Line, "checker unavailable") {
							t.Fatalf("unrelated error lost: %+v", got.Rows)
						}
					}
					if waiting {
						second = verdict.NoResult
					}
					if got.Rows[0].Status != first || got.Rows[1].Status != second {
						t.Fatalf("row verdicts %+v; want %s, %s", got.Rows, first, second)
					}
					if waiting && (got.Rows[1].Status != verdict.NoResult || !strings.Contains(got.Rows[1].Line, options.Checkpoints.tail())) {
						t.Fatalf("unfinished check did not name its continuation: %+v", got.Rows)
					}
				case "zero", "scratch-error":
					if len(got.Rows) != 0 || len(started) != 0 {
						t.Fatalf("unexpected rows or checker calls: %+v, %q", got.Rows, started)
					}
				case "interrupt":
					if len(got.Rows) != 2 || got.Rows[0].Status != verdict.Pass || got.Rows[1].Status != verdict.NoResult || !strings.Contains(got.Rows[1].Line, "selection: interrupted") {
						t.Fatalf("interrupted outcome lost its report: %+v", got.Rows)
					}
				case "tools-error", "setup-error":
					stage := strings.TrimSuffix(name, "-error")
					if len(started) != 0 || len(got.Rows) == 0 || got.Rows[0].Status != verdict.NoResult || !strings.Contains(got.Rows[0].Line, " "+stage+": ") {
						t.Fatalf("setup failure did not retain its diagnostic: %+v, started %q", got.Rows, started)
					}
				case "notrun":
					if len(started) != 0 || len(got.Rows) != 2 || got.Rows[0].Status != verdict.NotRun || got.Rows[1].Status != verdict.NotRun {
						t.Fatalf("unavailable Java did not retain NOTRUN: %+v, started %q", got.Rows, started)
					}
				}
				if name != "overwrite" {
					return
				}
				// The next invocation reads mutex's completed check, finishes live, and replaces
				// the continuation outcome in the same store with a terminal pass.
				waiting, started = false, nil
				options.Checkpoints.Deadline = time.Time{}
				stdout.Reset()
				began = time.Now()
				code, err = r.Run(ctx, models, options)
				if code != 0 || err != nil || !slices.Equal(started, []string{"q_temporalProps == live"}) {
					t.Fatalf("second Run = (%d, %v), started %q", code, err, started)
				}
				readRowOutcome(t, options, stdout, began, code, outcomePass)
			})
		})
	}
}

func TestCheckpointedRowOutcomeWriteFailure(t *testing.T) {
	t.Setenv("MODELS_JAVA", "1")
	r, models, options, stdout := checkpointedOutcomeFixture(t)
	path := filepath.Join(options.Checkpoints.Dir, "outcome.json")
	file(t, path, "held", "a directory cannot be replaced by an outcome file")
	r.Capture = func(_ context.Context, c checker.Command) checker.Output {
		if isTranspile(c) {
			return transpiledFrom(t, c)
		}
		if !isTLC(c) {
			t.Errorf("unexpected checker: %v", c.Args)
		}
		return checker.Output{Text: tlcOK, Elapsed: new(time.Second)}
	}
	code, err := r.Run(t.Context(), models, options)
	if code != 1 || err == nil || !strings.Contains(err.Error(), "write row outcome "+path+":") || strings.Count(stdout.String(), "PASS fixture ") != 2 {
		t.Fatalf("Run = (%d, %v), output:\n%s", code, err, stdout)
	}
	if data, err := os.ReadFile(filepath.Join(path, "held")); err != nil || string(data) != "a directory cannot be replaced by an outcome file" {
		t.Fatalf("failed write changed the obstructing directory: %q, %v", data, err)
	}
}
