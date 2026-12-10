package envoyload

import (
	"context"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testexec"
)

// This unit test stands in only for the PostgreSQL programs. The production supervisor and
// recorder still start, own, stop and drain every child. A real database proof runs in a Job.
func TestRecordedPostgresSetupOwnsItsChildren(t *testing.T) {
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
			defer func() {
				// A failed assertion still stops all exact children it started.
				for _, child := range rec.children {
					_ = child.Signal(os.Kill)
					child.Abandon()
				}
				for _, child := range rec.children {
					testwait.Receive(t, "the owned Postgres setup child to end", child.Done())
				}
			}()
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
