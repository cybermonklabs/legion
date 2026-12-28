package envoyload

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testexec"
)

func installPostgresStubs(t *testing.T) {
	t.Helper()
	bin := t.TempDir()
	programs := map[string]string{
		"initdb": "#!/bin/sh\nprintf 'initdb\\n'\n",
		"pg_ctl": `#!/bin/sh
printf '%s\n' "$@"
for arg; do last=$arg; done
if [ "$last" = start ]; then
  if [ "$PG_TEST_START_EXIT" = 0 ]; then
    mkdir -p "$2"
    sh -c 'trap "kill \$one \$two; exit 0" TERM; sleep 60 & one=$!; sleep 60 & two=$!; wait' >/dev/null 2>&1 </dev/null &
    echo $! > "$2/postmaster.pid"
  fi
  exit "$PG_TEST_START_EXIT"
fi
if [ -f "$2/postmaster.pid" ]; then kill "$(head -n 1 "$2/postmaster.pid")"; fi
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
	// Not parallel: t.Setenv puts the stub PostgreSQL programs on the process's PATH.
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

func procFile(pid, ppid int, start, own, reaped uint64) *fstest.MapFile {
	return &fstest.MapFile{Data: fmt.Appendf(nil, "%d (postgres: a (b) c) S %d 1 1 0 -1 0 0 0 0 0 %d 0 %d 0 20 0 1 0 %d 1000 10\n", pid, ppid, own, reaped, start)}
}

func smapsFile(pss ...int) *fstest.MapFile {
	var b strings.Builder
	for _, kb := range pss {
		fmt.Fprintf(&b, "7f00-7f01 rw-s 00000000 00:01 1 /dev/zero\nSize: 9999 kB\nRss: 9999 kB\nPss: %d kB\nPss_Dirty: 9999 kB\nSwapPss: 9999 kB\n", kb)
	}
	return &fstest.MapFile{Data: []byte(b.String())}
}

type procFS struct {
	fstest.MapFS
	before func(name string)
}

func (p procFS) ReadFile(name string) ([]byte, error) {
	p.before(name)
	return p.MapFS.ReadFile(name)
}

// A sample of a process tree is the postmaster and every process under it, no other: its memory is
// the sum of their proportional shares, so a page that several share counts once, and its CPU is
// their own time with that of each child they have reaped. A backend that ends while the tree is read
// has its time read again from the parent that reaped it, so the tree's CPU never falls.
func TestAProcessTreesSampleCountsEachOfItsProcessesOnce(t *testing.T) {
	t.Parallel()
	tree := func() fstest.MapFS {
		return fstest.MapFS{
			"41/stat": procFile(41, 1, 500, 100, 7), "41/smaps": smapsFile(1000, 24),
			"42/stat": procFile(42, 41, 510, 30, 0), "42/smaps": smapsFile(300),
			"43/stat": procFile(43, 42, 520, 5, 0), "43/smaps": smapsFile(12),
			"90/stat": procFile(90, 1, 10, 9999, 0), "90/smaps": smapsFile(9999),
			"self/stat": procFile(90, 1, 10, 9999, 0), "meminfo": {Data: []byte("MemTotal: 1 kB\n")},
		}
	}
	root := processTree{pid: 41, start: 500}
	sample, err := root.sample(tree())
	if want := (processTreeSample{processes: 3, memory: 1336 << 10, ticks: 142}); err != nil || sample != want {
		t.Fatalf("the tree's sample is %+v (%v), want %+v", sample, err, want)
	}

	ended := false
	files := tree()
	ending := procFS{MapFS: files, before: func(name string) {
		if name == "42/stat" && !ended {
			ended = true
			delete(files, "42/stat")
			delete(files, "42/smaps")
			delete(files, "43/stat")
			delete(files, "43/smaps")
			files["41/stat"] = procFile(41, 1, 500, 100, 7+35)
		}
	}}
	sample, err = root.sample(ending)
	if want := (processTreeSample{processes: 1, memory: 1024 << 10, ticks: 142}); err != nil || sample != want {
		t.Fatalf("a sample across a backend's end is %+v (%v), want %+v, with the backend's time from its parent", sample, err, want)
	}

	for name, change := range map[string]func(fstest.MapFS){
		"the postmaster is gone":            func(f fstest.MapFS) { delete(f, "41/stat") },
		"its PID is another process's":      func(f fstest.MapFS) { f["41/stat"] = procFile(41, 1, 501, 1, 0) },
		"the postmaster's memory is unread": func(f fstest.MapFS) { f["41/smaps"] = smapsFile() },
	} {
		files := tree()
		change(files)
		if sample, err := root.sample(files); err == nil {
			t.Errorf("%s: the sample is %+v, want an error", name, sample)
		}
	}
}

// A run's record holds the memory and CPU of every process the run starts, Prometheus and Postgres
// among them, Postgres as the postmaster and its backends together, and its samples hold the names
// of the consumers of every stream: a bucket's watcher beside the notification stream's consumers.
// The stand-ins are the PostgreSQL programs, Prometheus and Dispatch; each still runs as a process
// that the harness starts, samples and stops.
func TestARunRecordsEveryProcessAndTheConsumersOfEveryStream(t *testing.T) {
	// Not parallel: t.Setenv puts the stub PostgreSQL programs on the process's PATH.
	installPostgresStubs(t)
	t.Setenv("PG_TEST_START_EXIT", "0")
	t.Setenv("PG_TEST_VECTOR_EXIT", "0")
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	run := newWorkloadTestRun(ctx, t, nil)
	dispatch := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/healthz":
			_, _ = io.WriteString(w, `{"ok":true,"nats":true}`)
		case "/api/v1/issues":
			_, _ = io.WriteString(w, `{"primary_artifact_id":"artifact-1"}`)
		case "/metrics":
			http.NotFound(w, r)
		default:
			_, _ = io.WriteString(w, `{}`)
		}
	}))
	t.Cleanup(dispatch.Close)
	run.effective.Dispatch, run.effective.Run.Dispatch = true, DispatchOn
	run.effective.Run.Programs = append(run.effective.Run.Programs, RunProgram{Program: programDispatch, Mode: "server", Generations: []RunGeneration{{
		InstanceID: "dispatch-a", Address: strings.TrimPrefix(dispatch.URL, "http://"), InboxPrefix: "_INBOX.dispatch-a", NATSUser: "dispatch-a"}}})
	run.options.Fetch = func(_ context.Context, _, _, out string) error {
		return testexec.WriteFile(out, []byte("#!/bin/sh\nexec sleep 60\n"), 0o755)
	}
	const bucket = "KV_load_measurements"
	start := run.options.StartCluster
	run.options.StartCluster = func(ctx context.Context, auth AuthClusterSpec, configs []string) error {
		if err := start(ctx, auth, configs); err != nil {
			return err
		}
		_, err := run.rig.kv.WatchAll()
		return err
	}
	end := run.run(ctx, t, "load-coverage")
	if end.Status != StatusComplete {
		t.Fatalf("the run ended %s with %s", end.Status, workloadRaw(end.Failures))
	}
	summary, err := SummarizeR3(end)
	if err != nil {
		t.Fatal(err)
	}
	kinds := map[string]string{}
	for _, p := range summary.Processes {
		kinds[p.Name] = p.Kind
		if p.PeakMemoryBytes == nil || *p.PeakMemoryBytes == 0 || p.EndMemoryBytes == nil || p.PeakCPUCores == nil || p.EndCPUCores == nil {
			t.Errorf("process %s is recorded as %s, want its peak and end memory and CPU", p.Name, workloadRaw(p))
		}
		tree := 0
		if p.Name == "postgres" {
			tree = 3
		}
		if p.TreeProcesses != tree {
			t.Errorf("process %s is a tree of %d processes, want %d", p.Name, p.TreeProcesses, tree)
		}
	}
	want := map[string]string{"dispatch-a": "program", "harness": "harness", "listener-0": "program", "listener-1": "program",
		"nats-0": "nats_server", "postgres": "postgres", "prometheus": "prometheus"}
	if !maps.Equal(kinds, want) {
		t.Errorf("the record measures the processes %v, want %v", kinds, want)
	}
	reads := summary.ConsumerReads
	for _, stream := range []string{bus.Stream, bucket} {
		if r := reads.Streams[stream]; reads.Reads == 0 || r.Reads != reads.Reads-reads.Missed || r.MostConsumers == 0 {
			t.Errorf("consumer_reads is %s, want the consumers of %s in every sample", workloadRaw(reads), stream)
		}
	}
	named := map[string]bool{}
	for _, name := range run.store.names() {
		if !strings.HasPrefix(name, "events-") {
			continue
		}
		data, err := run.store.ReadObject(ctx, name, "")
		if err != nil {
			t.Fatal(err)
		}
		for raw := range bytes.Lines(data) {
			var line struct {
				Kind  string          `json:"kind"`
				Value json.RawMessage `json:"value"`
			}
			if err := json.Unmarshal(raw, &line); err != nil {
				t.Fatal(err)
			}
			if line.Kind != "consumers" {
				continue
			}
			var sample sampledConsumerRecord
			if err := json.Unmarshal(line.Value, &sample); err != nil {
				t.Fatal(err)
			}
			for _, info := range sample.Values {
				named[info.Stream] = named[info.Stream] || info.Name != ""
			}
		}
	}
	if !named[bus.Stream] || !named[bucket] {
		t.Errorf("the samples name consumers of the streams %v, want of %s and %s", named, bus.Stream, bucket)
	}
	for _, phase := range summary.Phases {
		if _, rated := phase.KVWritesPerS["load_measurements"]; !rated || len(phase.KVWritesPerS) != 1+len(bus.CopiedBuckets()) {
			t.Errorf("phase %s rates the buckets %v, want the harness's own and the run's", phase.Name, phase.KVWritesPerS)
		}
	}
	requireStoredRecordSchema(t, run.store, resultsObject)
}

// A process that the run started and that no sample measures fails the step by its name.
func TestAStartedProcessThatNoSampleMeasuresFailsTheStep(t *testing.T) {
	t.Parallel()
	rec := startedRecorder(t, newMemoryStore(), "unmeasured-process", "pod-1", time.Now().UTC(), ExecutorLoad)
	defer stopRecordedChildren(t, rec)
	w := newLoadWorkload(&ObserverContext{Recorder: rec}, WorkloadRuntimeOptions{})
	measured, err := rec.StartChild(t.Context(), "sidecar", "measured-0", exec.Command("sleep", "60"))
	if err != nil {
		t.Fatal(err)
	}
	w.measureChild("measured-0", "program", measured)
	if err := w.sampleProcesses(t.Context()); err != nil {
		t.Fatalf("a sample of each started process = %v", err)
	}
	if _, err := rec.StartChild(t.Context(), "sidecar", "unmeasured-0", exec.Command("sleep", "60")); err != nil {
		t.Fatal(err)
	}
	if err := w.sampleProcesses(t.Context()); err == nil || !strings.Contains(err.Error(), "unmeasured-0") {
		t.Fatalf("sample = %v, want an error that names unmeasured-0", err)
	}
}

// The setup's context ends as the setup asks for one stage's command, after every earlier stage
// started: that stage does not start, and the error names it. Each command already started stays
// the recorder's, and the cut attempt's finalization stops and drains it as it does on any setup
// failure. This unit test stands in only for the PostgreSQL programs, as the one above does.
func TestRecordedPostgresSetupStartsNoStageOnceItsContextEnds(t *testing.T) {
	// Not parallel: t.Setenv puts the stub PostgreSQL programs on the process's PATH.
	installPostgresStubs(t)
	t.Setenv("PG_TEST_START_EXIT", "0")
	t.Setenv("PG_TEST_VECTOR_EXIT", "0")
	for _, tc := range []struct {
		program string
		stage   string
		started []string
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
