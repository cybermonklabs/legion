// Package nativeclient replays the delivery-promise model's traces (tests/models/delivery-promise)
// against nativeclient's Machine, the client state machine of a session's native contexts. Each
// trace's steps drive the machine (driver_test.go says which inputs each model action stands
// for), and after each step the machine's view of every context must be the model's client
// record and its deliveries and gaps the model's fate (compare_test.go says where the two differ
// in shape and how the comparison maps them). A trace the machine does not follow fails the test.
package nativeclient

import (
	"fmt"
	"math/big"
	"os"
	"path/filepath"
	"regexp"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/modelreplay"
)

const (
	model = "tests/models/delivery-promise/delivery_promise.qnt"
	seed  = "0x51a7"
	// Each trace module stops its system once a settled session holds its outcome, within 30
	// steps (the model's README, "Bounds"), and repeats that state up to the step bound.
	traces, samples, steps = 12, 300, 60
)

// traceModule matches a trace module's declaration in the model file: each starts from one
// profile and stops at its outcome.
var traceModule = regexp.MustCompile(`(?m)^module (\w+Trace) \{`)

func TestTheClientMachineFollowsTheDeliveryPromiseModel(t *testing.T) {
	t.Parallel()
	modules := traceModules(t)
	quint := modelreplay.Quint(t)
	var mu sync.Mutex
	totalTraces, totalSteps, totalActions := 0, 0, 0
	// The modules run in parallel, so the totals are whole only once each module's subtest ends.
	t.Cleanup(func() {
		t.Logf("model %s seed %s: %d trace modules, %d traces, %d steps, %d of them actions before the closing stutters",
			model, seed, len(modules), totalTraces, totalSteps, totalActions)
	})
	for _, module := range modules {
		t.Run(module, func(t *testing.T) {
			// Nearly all of a module's time is its single-threaded Quint run, which writes its traces
			// to a directory of its own and shares no state with another module's.
			t.Parallel()
			opts := modelreplay.RunOptions{Main: model, Module: module, Seed: seed, Traces: traces, Samples: samples, Steps: steps}
			read := quint.Run(t, opts)
			if len(read) != traces {
				t.Fatalf("quint run %s --main=%s read %d traces, want %d", model, module, len(read), traces)
			}
			n, actions := 0, 0
			for _, trace := range read {
				t.Run(trace.Name, func(t *testing.T) { replayTrace(t, trace) })
				n += len(trace.States) - 1
				actions += actionSteps(trace)
			}
			mu.Lock()
			totalTraces += len(read)
			totalSteps += n
			totalActions += actions
			mu.Unlock()
			t.Logf("model %s module %s seed %s: %d traces, %d steps, %d of them actions before the trace's closing stutters",
				model, module, seed, len(read), n, actions)
		})
	}
}

// actionSteps counts the steps of trace that take an action of the system, not the stutter that
// repeats the state a trace module stops at.
func actionSteps(trace modelreplay.Trace) int {
	n := 0
	for _, s := range trace.States[1:] {
		if s.Action != "stutter" {
			n++
		}
	}
	return n
}

// traceModules are the trace modules the model file declares.
func traceModules(t *testing.T) []string {
	t.Helper()
	path, err := findModel()
	if err != nil {
		t.Fatal(err)
	}
	src, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var modules []string
	for _, m := range traceModule.FindAllSubmatch(src, -1) {
		modules = append(modules, string(m[1]))
	}
	if len(modules) == 0 {
		t.Fatalf("%s declares no trace module", model)
	}
	return modules
}

// findModel is the model file, in the nearest directory above the test's that holds it.
func findModel() (string, error) {
	dir, err := os.Getwd()
	if err != nil {
		return "", err
	}
	for {
		path := filepath.Join(dir, model)
		if _, err := os.Stat(path); err == nil {
			return path, nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", fmt.Errorf("no %s above the test's directory", model)
		}
		dir = parent
	}
}

func replayTrace(t *testing.T, trace modelreplay.Trace) {
	var r *replay
	modelreplay.Replay(t, trace, func(state modelreplay.State) error {
		post, err := decodeState(state)
		if err != nil {
			return fmt.Errorf("trace %s: %w", trace.Name, err)
		}
		if r == nil {
			r, err = newReplay(post)
		} else {
			err = r.step(post)
			if err == nil && post.action != "stutter" {
				err = r.probe()
			}
		}
		if err != nil {
			return fmt.Errorf("trace %s: %w", trace.Name, err)
		}
		return nil
	})
}

func TestTheReplayKeepsActivationBeyondTheRestoredBoundary(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		items   []mailboxItem
		through int64
		want    int
	}{
		{
			name: "the first new completion wins over a later completion",
			items: []mailboxItem{
				{ctx: "N", kind: "register", src: 7},
				{ctx: "N", kind: "rebuild_complete"},
				{ctx: "N", kind: "copy"},
				{ctx: "N", kind: "stream_replaced"},
				{ctx: "N", kind: "rebuild_complete"},
				{ctx: "N", kind: "rebuild_complete"},
			},
			through: 3,
			want:    5,
		},
		{
			name: "a registration above the boundary wins over completion",
			items: []mailboxItem{
				{ctx: "O", kind: "copy"},
				{ctx: "N", kind: "stream_replaced"},
				{ctx: "N", kind: "register", src: 7},
				{ctx: "N", kind: "rebuild_complete"},
			},
			through: 2,
			want:    3,
		},
		{
			name: "kept markers from an earlier restore activate nothing",
			items: []mailboxItem{
				{ctx: "N", kind: "stream_replaced"},
				{ctx: "N", kind: "rebuild_complete"},
				{ctx: "N", kind: "register", src: 7},
				{ctx: "N", kind: "copy"},
			},
			through: 4,
			want:    never,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			raw := modelreplay.Record{
				"st": "up", "reading": false, "gapFlag": false, "live": modelreplay.List{},
			}
			for name, value := range map[string]int64{
				"sid": 2, "restoredThrough": tc.through, "reg": 7,
				"mseq": 0, "rseq": 0, "srcSeq": 0, "accAt": 0, "offAt": 0,
			} {
				raw[name] = big.NewInt(value)
			}
			client, err := decodeClient(raw, "clients.N")
			if err != nil {
				t.Fatal(err)
			}
			m := modelState{items: tc.items, clients: map[string]clientState{"N": client}}
			if got := m.actPoint("N"); got != tc.want {
				t.Fatalf("activation point = %d, want %d for restored_through %d", got, tc.want, tc.through)
			}
		})
	}
}
