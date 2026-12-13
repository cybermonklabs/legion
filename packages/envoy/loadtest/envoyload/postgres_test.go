package envoyload

import (
	"context"
	"errors"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testexec"
)

// installPostgresStubs puts stand-ins for initdb, pg_ctl and psql first on PATH: pg_ctl's start
// exits $PG_TEST_START_EXIT and psql exits $PG_TEST_VECTOR_EXIT.
func installPostgresStubs(t *testing.T) {
	t.Helper()
	bin := t.TempDir()
	programs := map[string]string{
		"initdb": "#!/bin/sh\nprintf 'initdb\\n'\n",
		"pg_ctl": `#!/bin/sh
printf '%s\n' "$@"
for arg; do last=$arg; done
if [ "$last" = start ]; then exit "$PG_TEST_START_EXIT"; fi
`,
		"psql": `#!/bin/sh
printf '%s\n' "$@"
exit "$PG_TEST_VECTOR_EXIT"
`,
	}
	for name, body := range programs {
		if err := testexec.WriteFile(filepath.Join(bin, name), []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
}

// stopRecordedChildren stops every child rec started, so a failed assertion still ends them.
func stopRecordedChildren(t *testing.T, rec *AttemptRecorder) {
	t.Helper()
	for _, child := range rec.children {
		_ = child.Signal(os.Kill)
		child.Abandon()
	}
	for _, child := range rec.children {
		testwait.Receive(t, "the owned Postgres setup child to end", child.Done())
	}
}

// This unit test stands in only for the PostgreSQL programs. The production supervisor and
// recorder still start, own, stop and drain every child. A real database proof runs in a Job.
func TestRecordedPostgresSetupOwnsItsChildren(t *testing.T) {
	installPostgresStubs(t)
	t.Setenv("LEGION_TEST_PG_DSN", "postgres://inherited.invalid/shared")
	for _, tc := range []struct{ name, startExit, vectorExit string }{
		{"ready", "0", "0"},
		{"vector-failure", "0", "7"},
		{"startup-failure", "7", "0"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("PG_TEST_START_EXIT", tc.startExit)
			t.Setenv("PG_TEST_VECTOR_EXIT", tc.vectorExit)
			store := newMemoryStore()
			rec := startedRecorder(t, store, "postgres-"+tc.name, "pod-1", time.Now().UTC(), ExecutorExternalTest)
			workDir := t.TempDir()
			defer stopRecordedChildren(t, rec)
			dsn, setupErr := startRecordedPostgres(context.Background(), rec, workDir, nil, 10*time.Second)
			if (setupErr != nil) != (tc.startExit != "0" || tc.vectorExit != "0") {
				t.Fatalf("%s returned DSN=%q error=%v", tc.name, dsn, setupErr)
			}
			if setupErr == nil {
				parsed, err := url.Parse(dsn)
				if err != nil || parsed.Query().Get("host") != filepath.Join(workDir, "postgres") ||
					dsn == os.Getenv("LEGION_TEST_PG_DSN") {
					t.Fatalf("Postgres DSN does not name the attempt's private socket: %q (%v)", dsn, err)
				}
			}
			cfg := FinalizeConfig{}
			if setupErr != nil {
				cfg.Failed = true
				cfg.Failures = []FailureRecord{{Kind: "setup", Detail: setupErr.Error()}}
			}
			end, _, err := rec.FinalizeAndPublish(context.Background(), cfg)
			if err != nil {
				t.Fatal(err)
			}
			if setupErr != nil && (end.Status != StatusFailed || !slices.Contains(failureKinds(end.Failures), "setup")) {
				t.Fatalf("setup failure was hidden: status=%s failures=%+v", end.Status, end.Failures)
			}
			for _, output := range end.ProcessOutput {
				if problems := output.Problems(); len(problems) != 0 {
					t.Fatalf("owned %s output was not finalized: %v", output.InstanceID, problems)
				}
			}
			for _, child := range rec.children {
				select {
				case <-child.Done():
				default:
					t.Fatalf("setup left an owned child running after finalization: %s", child.Output().InstanceID)
				}
			}
		})
	}
}

// The setup's context ends as the setup asks for one stage's command, after every earlier stage
// started: that stage does not start, and the error names it. Each command already started stays
// the recorder's, and the cut attempt's finalization stops and drains it as it does on any setup
// failure. This unit test stands in only for the PostgreSQL programs, as the one above does.
func TestRecordedPostgresSetupStartsNoStageOnceItsContextEnds(t *testing.T) {
	installPostgresStubs(t)
	t.Setenv("PG_TEST_START_EXIT", "0")
	t.Setenv("PG_TEST_VECTOR_EXIT", "0")
	for _, tc := range []struct {
		program string   // the program whose command the setup asks for as its context ends
		stage   string   // that stage's instance id
		started []string // the instance ids of the stages started before it
	}{
		{"initdb", "postgres-init", nil},
		{"sh", "postgres", []string{"postgres-init"}},
		{"psql", "postgres-vector", []string{"postgres-init", "postgres"}},
	} {
		t.Run(tc.stage, func(t *testing.T) {
			ctx := &finalizationTestDeadline{Context: context.Background(), done: make(chan struct{}), at: time.Now().Add(time.Hour)}
			command := func(_ context.Context, name string, args ...string) *exec.Cmd {
				if filepath.Base(name) == tc.program {
					close(ctx.done)
				}
				return exec.Command(name, args...)
			}
			rec := startedRecorder(t, newMemoryStore(), "postgres-cut-"+tc.stage, "pod-1", time.Now().UTC(), ExecutorExternalTest)
			defer stopRecordedChildren(t, rec)
			dsn, setupErr := startRecordedPostgres(ctx, rec, t.TempDir(), command, 10*time.Second)
			if !errors.Is(setupErr, context.DeadlineExceeded) || !strings.Contains(setupErr.Error(), tc.stage+" not started") {
				t.Fatalf("setup cut before %s returned DSN=%q error=%v, want that stage refused for the ended context", tc.stage, dsn, setupErr)
			}
			var started []string
			for _, child := range rec.children {
				started = append(started, child.Output().InstanceID)
			}
			if !slices.Equal(started, tc.started) {
				t.Fatalf("setup cut before %s started %v, want %v", tc.stage, started, tc.started)
			}
			end, _, err := rec.FinalizeAndPublish(context.Background(), FinalizeConfig{
				CutShort: true,
				Failures: []FailureRecord{{Kind: "setup", Detail: setupErr.Error()}},
			})
			if err != nil {
				t.Fatal(err)
			}
			if end.Status != StatusCutShort || !slices.Contains(failureKinds(end.Failures), "setup") || len(end.ProcessOutput) != len(tc.started) {
				t.Fatalf("cut setup ended status=%s failures=%+v outputs=%d", end.Status, end.Failures, len(end.ProcessOutput))
			}
			for _, output := range end.ProcessOutput {
				if problems := output.Problems(); len(problems) != 0 {
					t.Fatalf("owned %s output was not finalized: %v", output.InstanceID, problems)
				}
			}
			for _, child := range rec.children {
				select {
				case <-child.Done():
				default:
					t.Fatalf("the cut setup left an owned child running after finalization: %s", child.Output().InstanceID)
				}
			}
		})
	}
}
