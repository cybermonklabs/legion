package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestRecallObserveValidAndUnknownCounts(t *testing.T) {
	r := observationTestRequest(t)
	f := observationTestFake(r)
	dir := t.TempDir()
	var out bytes.Buffer
	rec, err := recallObserve(context.Background(), dir, r, false, f, &out)
	if err != nil {
		t.Fatal(err)
	}
	if rec.Schema != "recall-observation-v1" || rec.Outcome != "manifest_finished_with_unavailable_units" || !rec.HostResumePermitted || !rec.ClaimRetained {
		t.Fatalf("receipt: %+v", rec)
	}
	if got := rec.Protocol.Units["document_ordinary_filter_sample"].CountMeaning; got != "selected_filter_cases" {
		t.Fatalf("ordinary cases became row cardinality: %s", got)
	}
	if rec.Protocol.Units["document_author_sample"].Counts["rows"] != nil {
		t.Fatal("unknown became zero")
	}
	if strings.Contains(out.String(), "PRIVATE_CANARY") {
		t.Fatal("private data entered public output")
	}
	for _, phase := range recallObserveIntervalNames {
		if rec.Intervals[phase].Limit <= 0 {
			t.Fatalf("missing bound: %s", phase)
		}
	}
	if slices.Index(f.calls, "terminal_persistence") > slices.Index(f.calls, "collect") {
		t.Fatal("collection preceded terminal persistence")
	}
}

func TestRecallObservePrereadRefusal(t *testing.T) {
	r := observationTestRequest(t)
	f := observationTestFake(r)
	*f.terminal.ExitStatus = 3
	f.terminal.Condition = "Failed"
	f.source = map[string][]byte{"outcome/stdout": []byte("REFUSED|input|CB_RECALL_FROZEN_AT\n"), "outcome/stderr": nil, "outcome/exit": []byte("3\n")}
	rec, err := recallObserve(context.Background(), t.TempDir(), r, false, f, &bytes.Buffer{})
	var status exitStatusError
	if !errors.As(err, &status) || status.status != 3 || rec.Outcome != "input_refused" || !rec.EvidenceAbsent || rec.Protocol.RefusedInput != "CB_RECALL_FROZEN_AT" {
		t.Fatalf("refusal fabricated evidence: %+v %v", rec, err)
	}
}

func TestRecallObserveDeadlineIncomplete(t *testing.T) {
	r := observationTestRequest(t)
	f := observationTestFake(r)
	*f.terminal.ExitStatus = 5
	f.terminal.Condition = "Failed"
	f.source["outcome/exit"] = []byte("5\n")
	f.source["outcome/stdout"] = []byte(fmt.Sprintf("O|unit|connections|setup|rank|0|state|incomplete|seconds|1|reason|deadline\nO|count|connections|rows|unknown\nO|summary|incomplete|measurement_only|version|%s\nO|end|wall_seconds|1|exit|5|version|%s\n", r.ContentVersion, r.ContentVersion))
	rec, err := recallObserve(context.Background(), t.TempDir(), r, false, f, &bytes.Buffer{})
	var status exitStatusError
	if !errors.As(err, &status) || status.status != 5 || rec.Outcome != "incomplete" || rec.Protocol.Units["connections"].Counts["rows"] != nil {
		t.Fatalf("deadline: %+v %v", rec, err)
	}
}

func TestRecallObserveExactBackendStop(t *testing.T) {
	for _, scenario := range []string{"cooperative", "cancel", "terminate", "pid-reuse", "pending", "unreadable"} {
		t.Run(scenario, func(t *testing.T) {
			r := observationTestRequest(t)
			r.ClaimUID = "claim-original"
			f := observationTestFake(r)
			b := observationTestBackend(r)
			f.backends = []recallObserveBackend{b}
			switch scenario {
			case "cancel":
				f.activities = []*recallObserveBackend{&b, &b, nil}
			case "terminate":
				f.activities = []*recallObserveBackend{&b, &b, &b, &b, nil}
			case "pid-reuse":
				changed := b
				changed.BackendStart = changed.BackendStart.Add(time.Second)
				f.activities = []*recallObserveBackend{&changed}
			case "pending":
				f.backends[0].BackendStart = time.Time{}
			case "unreadable":
				f.activityErr = errors.New("activity refused")
			}
			dir := t.TempDir()
			if _, err := f.collect(context.Background(), r, dir); err != nil {
				t.Fatal(err)
			}
			backend := b
			if scenario == "pending" {
				backend = f.backends[0]
			}
			identity, _ := json.Marshal(map[string]any{"kind": "observation_backend_identity", "value": backend})
			if scenario == "pending" {
				identity, _ = json.Marshal(map[string]any{"kind": "observation_connection_opened", "value": map[string]any{"backend": backend, "guard_and_backend_identity": "pending"}})
			}
			evidence := append(append([]byte{}, f.source["output/evidence.jsonl"]...), append(identity, '\n')...)
			if err := os.WriteFile(filepath.Join(dir, "output/evidence.jsonl"), evidence, 0600); err != nil {
				t.Fatal(err)
			}
			request := filepath.Join(dir, "request.json")
			if err := writeRecallDispositionJSON(request, r); err != nil {
				t.Fatal(err)
			}
			backendErr := recallObserveWriterBackend(context.Background(), request, dir, f)
			monitor, err := os.ReadFile(filepath.Join(dir, "outcome/monitor.json"))
			if err != nil {
				t.Fatal(err)
			}
			f.source["outcome/monitor.json"] = monitor
			f.source["output/evidence.jsonl"] = evidence
			rec, err := recallObserve(context.Background(), t.TempDir(), r, false, f, &bytes.Buffer{})
			if backendErr != nil && err == nil {
				t.Fatal("backend failure lost its hold")
			}
			unknown := observationOneOf(scenario, "pid-reuse", "pending", "unreadable")
			if unknown && (err == nil || rec.HostResumePermitted || rec.BackendsUnknown != 1) {
				t.Fatalf("unknown host resumed: %+v %v", rec, err)
			}
			if !unknown && (err != nil || !rec.HostResumePermitted) {
				t.Fatalf("terminal host held: %+v %v", rec, err)
			}
			if slices.Contains(f.calls, "cancel") != (scenario == "cancel" || scenario == "terminate") {
				t.Fatalf("wrong cancel: %v", f.calls)
			}
			if slices.Contains(f.calls, "terminate") != (scenario == "terminate") {
				t.Fatalf("wrong terminate: %v", f.calls)
			}
			public, err := os.ReadFile(filepath.Join(rec.StateDirectory, "observation.json"))
			if err != nil || bytes.Contains(public, []byte(b.Application)) {
				t.Fatal("public receipt missing or backend identity published")
			}
		})
	}
}

func TestRecallObserveCollectionRetryAndManagerReplacement(t *testing.T) {
	for _, scenario := range []string{"collection-retry", "pod-loss", "manager-loss"} {
		t.Run(scenario, func(t *testing.T) {
			r := observationTestRequest(t)
			f := observationTestFake(r)
			dir := t.TempDir()
			if scenario == "collection-retry" {
				f.collectionErr = errors.New("interrupted transfer")
			}
			if scenario == "pod-loss" {
				f.terminal.Condition = "Lost"
				f.terminal.ExitStatus = nil
			}
			if scenario == "manager-loss" {
				f.phaseError = "terminal_persistence"
			}
			_, err := recallObserve(context.Background(), dir, r, false, f, &bytes.Buffer{})
			if err == nil {
				t.Fatal("incomplete first attempt succeeded")
			}
			before := len(f.calls)
			f.collectionErr = nil
			f.phaseError = ""
			rec, resumeErr := recallObserve(context.Background(), dir, recallObserveRequest{}, true, f, &bytes.Buffer{})
			if scenario == "pod-loss" {
				var status exitStatusError
				if !errors.As(resumeErr, &status) || status.status != 5 || rec.HostResumePermitted || rec.BackendsUnknown == 0 || !rec.ClaimRetained || rec.Collection == nil {
					t.Fatalf("pod loss did not retain unknown hold after collection: %+v %v", rec, resumeErr)
				}
			} else if resumeErr != nil || !rec.HostResumePermitted || rec.Collection == nil || rec.Outcome != "manifest_finished_with_unavailable_units" {
				t.Fatalf("same-attempt recovery failed: %+v %v", rec, resumeErr)
			}
			for _, call := range f.calls[before:] {
				if observationOneOf(call, "submit", "staging_build", "transfer", "readiness", "observation_work") {
					t.Fatalf("resume reran observation: %v", f.calls)
				}
			}
			writers := 0
			for _, call := range f.calls {
				if call == "submit" {
					writers++
				}
			}
			if writers != 1 {
				t.Fatalf("writer count %d", writers)
			}
		})
	}
}

func TestRecallObserveCollectionIntegrityMismatch(t *testing.T) {
	for _, scenario := range []string{"digest", "bytes"} {
		t.Run(scenario, func(t *testing.T) {
			r := observationTestRequest(t)
			f := observationTestFake(r)
			f.corrupt = "outcome/stdout"
			f.wrongBytes = scenario == "bytes"
			rec, err := recallObserve(context.Background(), t.TempDir(), r, false, f, &bytes.Buffer{})
			if err == nil || rec.HostResumePermitted || !rec.ClaimRetained {
				t.Fatalf("integrity mismatch accepted: %+v %v", rec, err)
			}
		})
	}
}

func TestRecallObserveCrossModeReceipts(t *testing.T) {
	r := observationTestRequest(t)
	code := 0
	for _, input := range []string{"V|pass\nE|wall_seconds|1|exit|0|version|" + r.ContentVersion + "\n", `{"schema":"recall-terminal-v1","exit_status":0}`} {
		if _, err := parseRecallObserveProtocol(strings.NewReader(input), r.ContentVersion, &code); err == nil {
			t.Fatal("full-check protocol accepted as observation")
		}
	}
	dir := t.TempDir()
	f := observationTestFake(r)
	if _, err := f.collect(context.Background(), r, dir); err != nil {
		t.Fatal(err)
	}
	if recallCompleted(dir, r.ContentVersion) {
		t.Fatal("observation satisfied full-check completion")
	}
	got, _, kinds, _, err := readRecallEvidence(filepath.Join(dir, "output/evidence.jsonl"))
	if err != nil || got.Version != "" || kinds["identity"] {
		t.Fatal("observation satisfied qualifying evidence identity")
	}
	var terminal recallObserveTerminal
	if err := decodeRecallDispositionJSON([]byte(`{"schema":"recall-terminal-v1"}`), &terminal); err != nil {
		t.Fatal(err)
	}
	if terminal.validate(r) == nil {
		t.Fatal("full-check terminal accepted as observation")
	}
}

func TestRecallObserveRealClusterCustodyRefusal(t *testing.T) {
	r := observationTestRequest(t)
	dir := filepath.Join(t.TempDir(), "state")
	_, err := recallObserve(context.Background(), dir, r, false, &kubeRecallObserve{}, &bytes.Buffer{})
	if !errors.Is(err, errRecallCustody) {
		t.Fatalf("real cluster not refused: %v", err)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatal("custody refusal wrote state or created resources")
	}
}

func TestRecallObserveInputBoundsAndTargetBinding(t *testing.T) {
	r := observationTestRequest(t)
	for _, mutate := range []func(*recallObserveRequest){func(r *recallObserveRequest) { r.ApprovedUntil = r.FrozenAt }, func(r *recallObserveRequest) { r.Bounds.Work = campaignDuration(time.Hour + time.Second) }, func(r *recallObserveRequest) { r.Bounds.Collection = 0 }, func(r *recallObserveRequest) { r.Instance.Address = r.ProductionAddress }, func(r *recallObserveRequest) { r.Cache = "cold" }} {
		bad := r
		mutate(&bad)
		if bad.validate(time.Now()) == nil {
			t.Fatalf("invalid request accepted: %+v", bad)
		}
	}
	instance := r.Instance
	shape := tableShape{Name: "n4-48", Layout: "A", Case: shapeAlone, Copy: tableCopyDerived, Tier: instance.Tier, Edition: instance.Edition, DiskType: instance.DiskType, StorageGB: instance.DiskGB, IOPS: instance.IOPS, ThroughputMiBps: instance.Throughput}
	if err := recallObserveShapeBinding(shape, instance); err != nil {
		t.Fatal(err)
	}
	for _, mutate := range []func(*tableShape, *recallObserveInstance){func(s *tableShape, _ *recallObserveInstance) { s.Name = "ep-32-cache" }, func(_ *tableShape, i *recallObserveInstance) { i.Tier = "db-perf-optimized-N-32" }, func(_ *tableShape, i *recallObserveInstance) { i.DiskType = "PD_SSD" }, func(s *tableShape, _ *recallObserveInstance) { s.Layout = "A'" }} {
		s, i := shape, instance
		mutate(&s, &i)
		if recallObserveShapeBinding(s, i) == nil {
			t.Fatal("non-A actual instance accepted")
		}
	}
}

func TestRecallObserveBuildLockCancellationAndRelease(t *testing.T) {
	path := filepath.Join(t.TempDir(), "lock")
	unlock, err := acquireRecallBuildLock(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	for _, deadline := range []bool{false, true} {
		ctx, cancel := context.WithCancel(context.Background())
		if deadline {
			ctx, cancel = context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
		} else {
			cancel()
		}
		_, err := acquireRecallBuildLock(ctx, path)
		cancel()
		want := context.Canceled
		if deadline {
			want = context.DeadlineExceeded
		}
		if !errors.Is(err, want) {
			t.Fatalf("contended lock returned %v, want %v", err, want)
		}
	}
	unlock()
	file, err := os.OpenFile(path, os.O_RDWR, 0600)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	if err := syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatal("canceled waiter retained lock")
	}
	if err := syscall.Flock(int(file.Fd()), syscall.LOCK_UN); err != nil {
		t.Fatal(err)
	}
	released, err := acquireRecallBuildLock(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	released()
}

type runSessionsFake struct {
	calls      []string
	found      []recallObserveBackend
	foundErr   error
	activities []*recallObserveBackend
}

func (f *runSessionsFake) tagged(_ context.Context, target recallBackendTarget, application string) ([]recallObserveBackend, error) {
	f.calls = append(f.calls, "tagged "+target.Instance+" "+application)
	return f.found, f.foundErr
}

func (f *runSessionsFake) activity(_ context.Context, _ recallBackendTarget, _ recallObserveBackend) (*recallObserveBackend, error) {
	f.calls = append(f.calls, "activity")
	if len(f.activities) == 0 {
		return nil, nil
	}
	next := f.activities[0]
	f.activities = f.activities[1:]
	return next, nil
}

func (f *runSessionsFake) signal(_ context.Context, _ recallBackendTarget, b recallObserveBackend, terminate bool) (bool, error) {
	if b.PID != 42 || b.Application != "a56-run:4e65d3fbe8ad6535" || b.Database != "dispatch" || b.User != "scratch" {
		return false, errors.New("signal outside the attempt's exact tagged backend")
	}
	f.calls = append(f.calls, map[bool]string{false: "cancel", true: "terminate"}[terminate])
	return true, nil
}

func runSessionsRequest(t *testing.T, dir string, change func(*recallSessionsRequest)) string {
	t.Helper()
	r := recallSessionsRequest{Schema: "recall-sessions-request-v1", Attempt: "run-1", Application: "a56-run:4e65d3fbe8ad6535", Seconds: 300,
		Target: recallBackendTarget{Instance: "scratch-host", Address: "192.0.2.1", ProductionAddress: "192.0.2.2", InstancePrefix: "scratch-", NeighbourPrefix: "nbr_"}}
	if err := os.MkdirAll(filepath.Join(dir, "claim", "outcome"), 0o700); err != nil {
		t.Fatal(err)
	}
	if change != nil {
		change(&r)
	}
	path := filepath.Join(dir, "recall.sessions")
	if err := writeRecallDispositionJSON(path, r); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestRecallSessionsConfirmsOnlyTheAttemptsTaggedBackends(t *testing.T) {
	tagged := recallObserveBackend{PID: 42, BackendStart: time.Date(2026, 12, 27, 6, 0, 0, 0, time.UTC), Database: "dispatch", User: "scratch", Application: "a56-run:4e65d3fbe8ad6535"}
	reused := tagged
	reused.BackendStart = reused.BackendStart.Add(time.Second)
	other := tagged
	other.Application = "a56-run:0000000000000000"
	for _, tc := range []struct {
		name              string
		fake              runSessionsFake
		signals           []string
		terminal, unknown int
	}{
		{name: "none"},
		{name: "ended", fake: runSessionsFake{found: []recallObserveBackend{tagged}}, terminal: 1},
		{name: "cancel", fake: runSessionsFake{found: []recallObserveBackend{tagged}, activities: []*recallObserveBackend{&tagged, &tagged, nil}}, signals: []string{"cancel"}, terminal: 1},
		{name: "terminate", fake: runSessionsFake{found: []recallObserveBackend{tagged}, activities: []*recallObserveBackend{&tagged, &tagged, &tagged, &tagged, nil}},
			signals: []string{"cancel", "terminate"}, terminal: 1},
		{name: "running", fake: runSessionsFake{found: []recallObserveBackend{tagged}, activities: []*recallObserveBackend{&tagged, &tagged, &tagged, &tagged, &tagged}},
			signals: []string{"cancel", "terminate"}, unknown: 1},
		{name: "pid-reuse", fake: runSessionsFake{found: []recallObserveBackend{tagged}, activities: []*recallObserveBackend{&tagged, &reused}}, signals: nil, unknown: 1},
		{name: "unreadable", fake: runSessionsFake{foundErr: errors.New("pg_stat_activity refused")}, unknown: 1},
		{name: "other-tag", fake: runSessionsFake{found: []recallObserveBackend{other}}, unknown: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			request := runSessionsRequest(t, dir, nil)
			private := filepath.Join(dir, "claim")
			f := tc.fake
			err := recallRunSessions(context.Background(), request, private, &f)
			if (err != nil) != (tc.unknown != 0) {
				t.Fatalf("the confirmation with %d unknown backends returned %v, want an error only while one is unknown", tc.unknown, err)
			}
			if len(f.calls) == 0 || f.calls[0] != "tagged scratch-host a56-run:4e65d3fbe8ad6535" {
				t.Errorf("the confirmation read %q, want the attempt's tag on the guarded scratch instance first", f.calls)
			}
			var signals []string
			for _, call := range f.calls {
				if call == "cancel" || call == "terminate" {
					signals = append(signals, call)
				}
			}
			if !slices.Equal(signals, tc.signals) {
				t.Errorf("the confirmation sent %q, want %q", signals, tc.signals)
			}
			var monitor recallObserveMonitor
			if _, err := readRecallDispositionJSON(filepath.Join(private, "outcome", "monitor.json"), &monitor); err != nil {
				t.Fatal(err)
			}
			if monitor.Schema != "recall-run-monitor-v1" || monitor.Attempt != "run-1" || monitor.Application != "a56-run:4e65d3fbe8ad6535" ||
				monitor.Summary.Terminal != tc.terminal || monitor.Summary.Unknown != tc.unknown || monitor.LimitSeconds != 300 || monitor.EndedAt.Before(monitor.StartedAt) {
				t.Errorf("the session receipt is %+v, want the attempt's tag with %d terminal and %d unknown backends within its 300 s bound", monitor, tc.terminal, tc.unknown)
			}
		})
	}
}

func TestRecallSessionsRefusesARequestThatIsNotTheAttemptsTag(t *testing.T) {
	for name, change := range map[string]func(*recallSessionsRequest){
		"other-tag":  func(r *recallSessionsRequest) { r.Application = "a56-run:0000000000000000" },
		"no-bound":   func(r *recallSessionsRequest) { r.Seconds = 0 },
		"production": func(r *recallSessionsRequest) { r.Target.ProductionAddress = r.Target.Address },
		"no-prefix":  func(r *recallSessionsRequest) { r.Target.Instance = "other-host" },
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			f := runSessionsFake{}
			if err := recallRunSessions(context.Background(), runSessionsRequest(t, dir, change), filepath.Join(dir, "claim"), &f); err == nil || len(f.calls) != 0 {
				t.Fatalf("a request %s was taken (%v) or read the server (%q)", name, err, f.calls)
			}
			if _, err := os.Stat(filepath.Join(dir, "claim", "outcome", "monitor.json")); !os.IsNotExist(err) {
				t.Error("a refused request wrote a session receipt")
			}
		})
	}
	dir := t.TempDir()
	if err := runRecallSessions([]string{"-request", runSessionsRequest(t, dir, nil), "-private", dir}); !errors.Is(err, errRecallCustody) {
		t.Fatalf("an ordinary run of recall-sessions outside the writer returned %v, want the custody refusal", err)
	}
}
