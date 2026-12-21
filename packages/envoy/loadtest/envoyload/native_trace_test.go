package envoyload

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/iotest"
	"time"

	"github.com/sjawhar/envoy/internal/testwait"
)

// nativeTraceTestProgram stands for fanoutproto's decision trace: it logs "fan-out decision trace"
// with its state at its start, from ENVOY_FANOUT_DECISION_TRACE, and at each SIGUSR1 (on) and
// SIGUSR2 (off), as fanoutproto does.
const nativeTraceTestProgram = `line() { printf '{"time":"%s","level":"INFO","msg":"fan-out decision trace","on":%s}\n' "$(date -u +%Y-%m-%dT%H:%M:%S.%NZ)" "$1"; }
trap 'line true' USR1
trap 'line false' USR2
if [ "$ENVOY_FANOUT_DECISION_TRACE" = on ]; then line true; else line false; fi
while :; do sleep 0.05; done`

// At each phase boundary of a native run the driver switches the decision trace of each running
// replica to the phase's decision_trace through the replica's supervisor, SIGUSR1 for on and SIGUSR2
// for off, even where the state does not change; a replica started during a phase, as a restart
// would start one, starts with that phase's state. Each phase's record says the state the phase
// intended and the one the replicas' own lines after its boundary show.
func TestEachPhaseBoundarySignalsEachReplicaToThePhasesDecisionTrace(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	phases := []EffectivePhase{{Name: "first", DecisionTrace: true}, {Name: "second"}, {Name: "third"}, {Name: "fourth", DecisionTrace: true}}
	w := &loadWorkload{oc: &ObserverContext{WorkDir: t.TempDir()}, native: newNativeWorkload(&EffectiveRun{Native: &EffectiveNative{}, Phases: phases})}
	if err := os.MkdirAll(filepath.Join(w.oc.WorkDir, "out"), 0o755); err != nil {
		t.Fatal(err)
	}
	start := func(id string) {
		t.Helper()
		env, err := w.nativeFanoutEnv(id)
		if err != nil {
			t.Fatal(err)
		}
		dir := w.replicaControlDir(id)
		writeTestFiles(t, dir, map[string][]byte{"env": workloadRaw(env)})
		log, err := os.Create(w.replicaLog(id))
		if err != nil {
			t.Fatal(err)
		}
		s := &NodeSupervisor{Args: []string{"/bin/bash", "-c", nativeTraceTestProgram}, EnvFile: filepath.Join(dir, "env"), Stdout: log, Grace: time.Second}
		serving, cancel := context.WithCancel(ctx)
		served := make(chan struct{})
		go func() {
			defer close(served)
			_ = s.serveControl(serving, dir, "", 10*time.Millisecond)
		}()
		t.Cleanup(func() {
			cancel()
			<-served
			_, _ = s.Shutdown(context.Background())
			_ = log.Close()
		})
		if _, err := w.replicaRequest(ctx, id, "start"); err != nil {
			t.Fatal(err)
		}
		w.native.replicas = append(w.native.replicas, id)
	}
	// states is each line of replica id's log that says the trace's state, "on" or "off".
	states := func(id string) []string {
		data, err := os.ReadFile(w.replicaLog(id))
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for line := range strings.Lines(string(data)) {
			switch {
			case strings.Contains(line, `"on":true`):
				out = append(out, "on")
			case strings.Contains(line, `"on":false`):
				out = append(out, "off")
			}
		}
		return out
	}
	await := func(id string, want []string) {
		t.Helper()
		got := testwait.Until(t, id+"'s trace line after the boundary", func() ([]string, bool) {
			got := states(id)
			return got, len(got) >= len(want)
		})
		if strings.Join(got, " ") != strings.Join(want, " ") {
			t.Errorf("%s's trace lines say %v, want %v", id, got, want)
		}
	}
	start("fanoutproto-0")
	start("fanoutproto-1")
	want := map[string][]string{"fanoutproto-0": {"on"}, "fanoutproto-1": {"on"}}
	for i, phase := range phases {
		if err := w.switchDecisionTrace(ctx, i, phase); err != nil {
			t.Fatalf("phase %s's switch: %v", phase.Name, err)
		}
		state := "off"
		if phase.DecisionTrace {
			state = "on"
		}
		for _, replica := range w.nativeReplicas() {
			if i > 0 {
				want[replica.InstanceID] = append(want[replica.InstanceID], state)
			}
			await(replica.InstanceID, want[replica.InstanceID])
		}
		if got := w.decisionTraceRecord(phase.Name); got == nil || *got != (DecisionTraceRecord{Intended: state, Observed: state}) {
			t.Errorf("phase %s's record of the decision trace is %+v, want %s intended and observed", phase.Name, got, state)
		}
		if phase.Name == "second" {
			start("fanoutproto-2")
			want["fanoutproto-2"] = []string{"off"}
			await("fanoutproto-2", want["fanoutproto-2"])
		}
	}
}

// A phase's observed decision trace is what the replicas' own "fan-out decision trace" lines since
// the phase's boundary say, never the phase's intent: the state every serving replica's lines agree
// on, and unknown where a replica logged no such line since the boundary, its lines disagree, two
// replicas disagree, a log cannot be read or no replica served. A line before the boundary and any
// other line are not read, a decision line longer than the read's buffer among them.
func TestAPhasesObservedDecisionTraceIsWhatTheReplicasLinesSinceItsBoundarySay(t *testing.T) {
	t.Parallel()
	boundary := time.Date(2026, 12, 21, 6, 0, 0, 0, time.UTC)
	line := func(at string, on string) string {
		return `{"time":"2026-12-21T` + at + `Z","level":"INFO","msg":"fan-out decision trace","on":` + on + "}\n"
	}
	other := `{"time":"2026-12-21T06:00:02Z","level":"INFO","msg":"fan-out prototype counts","on":true}` + "\n" + "not a JSON line\n"
	long := `{"time":"2026-12-21T06:00:02Z","level":"INFO","msg":"fan-out decided a source","recipients":["` + strings.Repeat("s/c", 40000) + `"]}` + "\n"
	for _, row := range []struct {
		name       string
		from       time.Time
		logs       []string
		unreadable bool
		want       string
	}{
		{name: "every replica off", from: boundary, logs: []string{line("06:00:01", "false"), line("06:00:01.5", "false") + other}, want: "off"},
		{name: "every replica on", from: boundary, logs: []string{line("06:00:01", "true")}, want: "on"},
		{name: "a line before the boundary", from: boundary, logs: []string{line("05:59:59", "true") + line("06:00:01", "false")}, want: "off"},
		{name: "the first phase reads from the start", from: time.Time{}, logs: []string{line("05:00:00", "true")}, want: "on"},
		{name: "a long decision line", from: boundary, logs: []string{long + line("06:00:03", "false") + long}, want: "off"},
		{name: "no line since the boundary", from: boundary, logs: []string{line("06:00:01", "false"), line("05:59:59", "false")}, want: "unknown"},
		{name: "a replica's lines disagree", from: boundary, logs: []string{line("06:00:01", "false") + line("06:05:00", "true")}, want: "unknown"},
		{name: "two replicas disagree", from: boundary, logs: []string{line("06:00:01", "false"), line("06:00:01", "true")}, want: "unknown"},
		{name: "a log that cannot be read", from: boundary, logs: []string{line("06:00:01", "false")}, unreadable: true, want: "unknown"},
		{name: "no replica served", from: boundary, want: "unknown"},
		{name: "only other lines", from: boundary, logs: []string{other}, want: "unknown"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			var logs []io.Reader
			for _, log := range row.logs {
				logs = append(logs, strings.NewReader(log))
			}
			if row.unreadable {
				logs = append(logs, iotest.ErrReader(errors.New("the log cannot be read")))
			}
			if got := observedDecisionTrace(row.from, logs); got != row.want {
				t.Errorf("the observed decision trace is %s, want %s", got, row.want)
			}
		})
	}
}
