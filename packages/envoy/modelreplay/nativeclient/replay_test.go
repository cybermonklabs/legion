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
	"slices"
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

// replayedModules are the trace modules the tests below replay, one top-level test each, so that a
// Bazel part can run each module's single-threaded Quint run on its own.
var replayedModules = []string{"deliveredTrace", "retentionTrace", "storeLossTrace", "contextRetiredTrace", "repositoryWithheldTrace", "restartTrace", "forcedRestartTrace", "notificationsRelandedTrace", "notificationsAgainTrace"}

func TestEachTraceModuleOfTheModelHasAReplayTest(t *testing.T) {
	t.Parallel()
	declared := traceModules(t)
	if !slices.Equal(slices.Sorted(slices.Values(declared)), slices.Sorted(slices.Values(replayedModules))) {
		t.Fatalf("%s declares trace modules %v, and the replay tests replay %v", model, declared, replayedModules)
	}
}

func TestTheClientMachineFollowsTheDeliveryPromiseModelDeliveredTrace(t *testing.T) {
	t.Parallel()
	followModule(t, "deliveredTrace")
}

func TestTheClientMachineFollowsTheDeliveryPromiseModelRetentionTrace(t *testing.T) {
	t.Parallel()
	followModule(t, "retentionTrace")
}

func TestTheClientMachineFollowsTheDeliveryPromiseModelStoreLossTrace(t *testing.T) {
	t.Parallel()
	followModule(t, "storeLossTrace")
}

func TestTheClientMachineFollowsTheDeliveryPromiseModelContextRetiredTrace(t *testing.T) {
	t.Parallel()
	followModule(t, "contextRetiredTrace")
}

func TestTheClientMachineFollowsTheDeliveryPromiseModelRepositoryWithheldTrace(t *testing.T) {
	t.Parallel()
	followModule(t, "repositoryWithheldTrace")
}

func TestTheClientMachineFollowsTheDeliveryPromiseModelRestartTrace(t *testing.T) {
	t.Parallel()
	followModule(t, "restartTrace")
}

func TestTheClientMachineFollowsTheDeliveryPromiseModelForcedRestartTrace(t *testing.T) {
	t.Parallel()
	followModule(t, "forcedRestartTrace")
}

func TestTheClientMachineFollowsTheDeliveryPromiseModelNotificationsRelandedTrace(t *testing.T) {
	t.Parallel()
	followModule(t, "notificationsRelandedTrace")
}

func TestTheClientMachineFollowsTheDeliveryPromiseModelNotificationsAgainTrace(t *testing.T) {
	t.Parallel()
	followModule(t, "notificationsAgainTrace")
}

// followModule replays each trace of one Quint run of module, which writes its traces to a
// directory of its own and shares no state with another module's run.
func followModule(t *testing.T, module string) {
	opts := modelreplay.RunOptions{Main: model, Module: module, Seed: seed, Traces: traces, Samples: samples, Steps: steps}
	read := modelreplay.Quint(t).Run(t, opts)
	if len(read) != traces {
		t.Fatalf("quint run %s --main=%s read %d traces, want %d", model, module, len(read), traces)
	}
	n, actions := 0, 0
	for _, trace := range read {
		t.Run(trace.Name, func(t *testing.T) { replayTrace(t, trace) })
		n += len(trace.States) - 1
		actions += actionSteps(trace)
	}
	t.Logf("model %s module %s seed %s: %d traces, %d steps, %d of them actions before the trace's closing stutters",
		model, module, seed, len(read), n, actions)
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

// The replay's actPoint, the model's, under rule 32 and the view's restart: a context under a
// restored identity activates at the first marker of its pair in force stored above
// restored_through, never at a rebuild_complete, at no marker at or below that bound and at no
// marker of another pair; with no restore, at its pair's first marker; after its view starts
// again, only above the mailbox_seq that the restart kept. Each case fails a transcription that
// takes one of those markers or completions.
func TestTheReplayKeepsActivationBeyondTheRestoredBoundary(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name           string
		items          []mailboxItem
		through, floor int64
		want           int
	}{
		{
			name: "a completion above the boundary activates nothing",
			items: []mailboxItem{
				{ctx: "N", kind: "register", src: 7},
				{ctx: "N", kind: "rebuild_complete"},
				{ctx: "N", kind: "copy"},
				{ctx: "N", kind: "stream_replaced"},
				{ctx: "N", kind: "rebuild_complete"},
			},
			through: 3,
			want:    never,
		},
		{
			name: "a registration above the boundary activates before the completion after it",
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
			name: "the first of two registration markers above the boundary wins",
			items: []mailboxItem{
				{ctx: "O", kind: "copy"},
				{ctx: "N", kind: "stream_replaced"},
				{ctx: "N", kind: "register", src: 7},
				{ctx: "N", kind: "copy"},
				{ctx: "N", kind: "register", src: 7},
				{ctx: "N", kind: "rebuild_complete"},
			},
			through: 2,
			want:    3,
		},
		{
			name: "the first of two registration markers wins with no restore",
			items: []mailboxItem{
				{ctx: "O", kind: "copy"},
				{ctx: "N", kind: "register", src: 7},
				{ctx: "N", kind: "copy"},
				{ctx: "N", kind: "register", src: 7},
			},
			through: noRestore,
			want:    2,
		},
		{
			name: "a registration marker stored again above the boundary wins over its kept copy",
			items: []mailboxItem{
				{ctx: "N", kind: "register", src: 7},
				{ctx: "O", kind: "copy"},
				{ctx: "N", kind: "stream_replaced"},
				{ctx: "N", kind: "register", src: 7},
				{ctx: "N", kind: "rebuild_complete"},
			},
			through: 2,
			want:    4,
		},
		{
			name: "the marker of another pair above the boundary activates nothing",
			items: []mailboxItem{
				{ctx: "N", kind: "stream_replaced"},
				{ctx: "N", kind: "register", src: 3},
				{ctx: "N", kind: "rebuild_complete"},
				{ctx: "O", kind: "copy"},
			},
			through: 0,
			want:    never,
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
		{
			name: "after the view starts again, its pair's marker at or below the kept mailbox_seq activates nothing",
			items: []mailboxItem{
				{ctx: "N", kind: "register", src: 7},
				{ctx: "N", kind: "copy"},
				{ctx: "N", kind: "register", src: 7},
				{ctx: "N", kind: "rebuild_complete"},
				{ctx: "N", kind: "register", src: 7},
			},
			through: noRestore,
			floor:   3,
			want:    5,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			raw := modelreplay.Record{
				"st": "up", "reading": false, "gapFlag": false, "live": modelreplay.List{},
			}
			for name, value := range map[string]int64{
				"sid": 2, "restoredThrough": tc.through, "floor": tc.floor, "reg": 7,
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
				t.Fatalf("activation point = %d, want %d for restored_through %d and floor %d", got, tc.want, tc.through, tc.floor)
			}
		})
	}
}
