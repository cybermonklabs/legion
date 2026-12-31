package deliverypromise

import (
	"archive/tar"
	"fmt"
	"io"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/modelreplay"
)

const model = "tests/models/delivery-promise/delivery_promise.qnt"

const tracesEnv = "LEGION_TEST_DELIVERY_PROMISE_TRACES"

const tracesDir = "_main/packages/envoy/modelreplay/deliverypromise/outcome-traces"

var outcomes = []struct {
	module, profile, outcome string
	takes                    []string
}{
	{"deliveredTrace", "window", "delivered", nil},
	{"retentionTrace", "absence", "retention_planted", nil},
	{"storeLossTrace", "restore", "store_loss", nil},
	{"contextRetiredTrace", "absence", "context_retired", nil},
	{"repositoryWithheldTrace", "authority", "repository_withheld", nil},
	{"restartTrace", "restartRestore", "delivered", []string{"restartOwner", "restore", "rebuildStep"}},
	{"forcedRestartTrace", "restartRestore", "delivered", []string{"restartOwner", "restore", "restartOwner", "rebuildStep"}},
}

func TestEachOutcomeTraceDecodes(t *testing.T) {
	names, archived := os.LookupEnv(tracesEnv)
	archives := strings.Fields(names)
	var quint modelreplay.QuintRunner
	srcdir := os.Getenv("TEST_SRCDIR")
	if archived && !filepath.IsAbs(srcdir) {
		t.Fatalf("%s needs an absolute TEST_SRCDIR, got %q", tracesEnv, srcdir)
	}
	if !archived {
		quint = modelreplay.Quint(t)
	}
	for _, want := range outcomes {
		t.Run(want.module, func(t *testing.T) {
			opts := modelreplay.RunOptions{Main: model, Module: want.module, Seed: "0x51a7", Traces: 1, Samples: 300, Steps: 60}
			t.Logf("Quint trace module=%s seed=%s, traces=%d, samples=%d, steps=%d",
				opts.Module, opts.Seed, opts.Traces, opts.Samples, opts.Steps)
			var traces []modelreplay.Trace
			if archived {
				traces = []modelreplay.Trace{readArchive(t, archives, srcdir, opts)}
			} else {
				traces = quint.Run(t, opts)
			}
			if len(traces) != opts.Traces {
				t.Fatalf("read %d traces, want %d", len(traces), opts.Traces)
			}
			stopped, took := -1, 0
			modelreplay.Replay(t, traces[0], func(state modelreplay.State) error {
				if state.Index == 0 && state.Action != "init" {
					return fmt.Errorf("first action %q, want init", state.Action)
				}
				profile, err := profileOf(state)
				if err != nil {
					return err
				}
				if profile != want.profile {
					return fmt.Errorf("profile %q, want %q", profile, want.profile)
				}
				found, err := hasOutcome(state, want.outcome)
				if err != nil {
					return err
				}
				if took < len(want.takes) && state.Action == want.takes[took] {
					took++
				}
				switch {
				case state.Action == "stutter" && stopped < 0:
					stopped = state.Index
				case state.Action != "stutter" && stopped >= 0:
					return fmt.Errorf("action %q after the trace stopped at state %d", state.Action, stopped)
				}
				if stopped >= 0 && !found {
					return fmt.Errorf("the trace stopped at state %d with no message whose outcome is %q", stopped, want.outcome)
				}
				return nil
			})
			if stopped < 0 {
				t.Fatalf("%s never reached a settled state with a message whose outcome is %q", traces[0].Name, want.outcome)
			}
			if took < len(want.takes) {
				t.Fatalf("%s stopped at state %d before it took %q, action %d of %q", traces[0].Name, stopped, want.takes[took], took+1, want.takes)
			}
			t.Logf("%s: settled with outcome %q at state %d of %d", traces[0].Name, want.outcome, stopped, len(traces[0].States))
		})
	}
}

func readArchive(t *testing.T, archives []string, srcdir string, opts modelreplay.RunOptions) modelreplay.Trace {
	t.Helper()
	name := tracesDir + "/" + opts.Module + ".tar"
	matches := 0
	for _, archive := range archives {
		if filepath.Base(archive) == opts.Module+".tar" {
			if archive != name {
				t.Fatalf("%s names %q, want %q", tracesEnv, archive, name)
			}
			matches++
		}
	}
	if matches != 1 {
		t.Fatalf("%s names %d copies of %q, want one", tracesEnv, matches, name)
	}
	f, err := os.Open(filepath.Join(srcdir, name))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	reader := tar.NewReader(f)
	header, err := reader.Next()
	if err != nil || header.Name != "options.txt" {
		t.Fatalf("%s must start with options.txt: %v", name, err)
	}
	want := fmt.Sprintf("%s --main=%s --n-traces=%d --max-samples=%d --max-steps=%d --seed=%s --mbt --n-threads=1 --backend=rust --verbosity=1\n",
		opts.Main, opts.Module, opts.Traces, opts.Samples, opts.Steps, opts.Seed)
	raw, err := io.ReadAll(reader)
	if err != nil || string(raw) != want {
		t.Fatalf("%s holds options %q, want %q: %v", name, raw, want, err)
	}
	header, err = reader.Next()
	if err != nil || header.Name != "trace_0.itf.json" {
		t.Fatalf("%s must contain trace_0.itf.json after options.txt: %v", name, err)
	}
	trace, err := modelreplay.ReadITF(reader)
	if err != nil {
		t.Fatalf("model replay unavailable: %s: %v", name, err)
	}
	if _, err := reader.Next(); err != io.EOF {
		t.Fatalf("%s must end after trace_0.itf.json: %v", name, err)
	}
	trace.Name = header.Name
	t.Logf("read %s: %d states", trace.Name, len(trace.States))
	return trace
}

func profileOf(state modelreplay.State) (string, error) {
	env, ok := state.Vars["env"].(modelreplay.Record)
	if !ok {
		return "", fmt.Errorf("expected an ITF record for env, got %v", state.Vars["env"])
	}
	profile, ok := env["profile"].(string)
	if !ok {
		return "", fmt.Errorf("expected a string env.profile, got %v", env["profile"])
	}
	return profile, nil
}

func hasOutcome(state modelreplay.State, outcome string) (bool, error) {
	fate, ok := state.Vars["fate"].(modelreplay.Map)
	if !ok {
		return false, fmt.Errorf("expected an ITF map for fate, got %v", state.Vars["fate"])
	}
	stream, ok := state.Vars["stream"].(modelreplay.List)
	if !ok {
		return false, fmt.Errorf("expected an ITF list for stream, got %v", state.Vars["stream"])
	}
	found := false
	for _, entry := range fate {
		key, ok := entry.Key.(modelreplay.Tuple)
		if !ok || len(key) != 2 {
			return false, fmt.Errorf("expected a (session, position) tuple as a fate key, got %v", entry.Key)
		}
		session, sessionOK := key[0].(string)
		position, positionOK := key[1].(*big.Int)
		if !sessionOK || (session != "s1" && session != "s2") || !positionOK {
			return false, fmt.Errorf("expected a session and a position in fate key %v", key)
		}
		if position.Sign() <= 0 || position.Cmp(big.NewInt(int64(len(stream)))) > 0 {
			return false, fmt.Errorf("fate key %v names no position of the %d-record stream", key, len(stream))
		}
		if err := isMessage(stream[position.Int64()-1]); err != nil {
			return false, fmt.Errorf("fate key %v: %w", key, err)
		}
		value, ok := entry.Value.(string)
		if !ok {
			return false, fmt.Errorf("expected a string outcome for fate key %v, got %v", key, entry.Value)
		}
		found = found || value == outcome
	}
	return found, nil
}

func isMessage(record modelreplay.Value) error {
	src, ok := record.(modelreplay.Record)
	if !ok {
		return fmt.Errorf("expected an ITF record in stream, got %v", record)
	}
	if kind, _ := src["kind"].(string); kind != "msg" {
		return fmt.Errorf("stream record of kind %v is not a message", src["kind"])
	}
	return nil
}
