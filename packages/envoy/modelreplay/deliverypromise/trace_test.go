package deliverypromise

import (
	"archive/tar"
	"bytes"
	"errors"
	"fmt"
	"io"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/modelreplay"
	"github.com/sjawhar/envoy/modelreplay/quintrun"
)

const model = "tests/models/delivery-promise/delivery_promise.qnt"

const tracesEnv = "LEGION_TEST_DELIVERY_PROMISE_TRACES"

const tracesDir = "_main/packages/envoy/modelreplay/deliverypromise/outcome-traces"

var outcomes = []struct {
	module, profile, outcome string
	takes                    []string
}{
	{"deliveredTrace", "window", "delivered", nil},
	{"retentionTrace", "absence", "retention", nil},
	{"storeLossTrace", "restore", "store_loss", nil},
	{"contextRetiredTrace", "absence", "context_retired", nil},
	{"repositoryWithheldTrace", "authority", "repository_withheld", nil},
	{"restartTrace", "restartRestore", "delivered", []string{"restartOwner", "restore", "rebuildStep"}},
	{"forcedRestartTrace", "restartRestore", "delivered", []string{"restartOwner", "restore", "restartOwner", "rebuildStep"}},
}

type identity struct {
	srcdir           string
	model            []byte
	quint, evaluator string
}

func TestEachOutcomeTraceDecodes(t *testing.T) {
	names, archived := os.LookupEnv(tracesEnv)
	archives := strings.Fields(names)
	var quint modelreplay.QuintRunner
	var current identity
	if archived {
		current = currentIdentity(t)
	} else {
		quint = modelreplay.Quint(t)
	}
	for _, want := range outcomes {
		t.Run(want.module, func(t *testing.T) {
			opts := modelreplay.RunOptions{Main: model, Module: want.module, Seed: "0x51a7", Traces: 1, Samples: 300, Steps: 60}
			t.Logf("Quint trace module=%s seed=%s, traces=%d, samples=%d, steps=%d",
				opts.Module, opts.Seed, opts.Traces, opts.Samples, opts.Steps)
			var traces []modelreplay.Trace
			if archived {
				traces = readArchive(t, archives, current, opts)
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

func currentIdentity(t *testing.T) identity {
	t.Helper()
	srcdir := os.Getenv("TEST_SRCDIR")
	if !filepath.IsAbs(srcdir) {
		t.Fatalf("%s names archives in the Bazel runfiles, and TEST_SRCDIR %q is not an absolute path", tracesEnv, srcdir)
	}
	root, err := modelreplay.RepoRoot()
	if err != nil {
		t.Fatal(err)
	}
	content, err := os.ReadFile(filepath.Join(root, model))
	if err != nil {
		t.Fatal(err)
	}
	return identity{srcdir: srcdir, model: content, quint: pinVersion(t, "QUINT_ROW", "quint"), evaluator: pinVersion(t, "QUINT_EVALUATOR_ROW", "quint-evaluator")}
}

func pinVersion(t *testing.T, env, name string) string {
	t.Helper()
	path := os.Getenv(env)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read the %s pin row that %s names: %v", name, env, err)
	}
	fields := strings.Fields(string(data))
	if len(fields) != 3 || fields[0] != name && fields[0] != name+"-aarch64" {
		t.Fatalf("%s (%s) does not name a %s pin row", env, path, name)
	}
	return fields[1]
}

func readArchive(t *testing.T, archives []string, current identity, opts modelreplay.RunOptions) []modelreplay.Trace {
	t.Helper()
	var found []string
	for _, path := range archives {
		if filepath.Base(path) == opts.Module+".tar" {
			found = append(found, path)
		}
	}
	if len(found) != 1 {
		t.Fatalf("%s names %d archives %s.tar, want one: %q", tracesEnv, len(found), opts.Module, archives)
	}
	if want := tracesDir + "/" + opts.Module + ".tar"; found[0] != want {
		t.Fatalf("%s names %s, want the runfiles path %s", tracesEnv, found[0], want)
	}
	path := filepath.Join(current.srcdir, found[0])
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	reader := tar.NewReader(f)
	want := fmt.Sprintf("%s --main=%s --n-traces=%d --max-samples=%d --max-steps=%d --seed=%s --mbt --n-threads=1 --backend=rust --verbosity=1\nquint %s\nquint-evaluator %s\n",
		opts.Main, opts.Module, opts.Traces, opts.Samples, opts.Steps, opts.Seed, current.quint, current.evaluator)
	header, err := reader.Next()
	if err != nil {
		t.Fatalf("read %s options.txt, want %q: %v", path, want, err)
	}
	if header.Name != "options.txt" {
		t.Fatalf("%s starts with %q, want options.txt containing %q", path, header.Name, want)
	}
	raw, err := io.ReadAll(reader)
	if err != nil {
		t.Fatalf("read %s options.txt: %v", path, err)
	}
	if got := string(raw); got != want {
		t.Fatalf("%s holds a trace of %q, want %q", path, got, want)
	}
	if run := quintrun.Record(opts) + "\n"; !strings.HasPrefix(string(raw), run) {
		t.Fatalf("%s holds a trace of %q, and the runner of this test runs %q", path, raw, run)
	}
	header, err = reader.Next()
	if err != nil || header.Name != filepath.Base(model) {
		t.Fatalf("%s holds no %s after options.txt (%v)", path, filepath.Base(model), err)
	}
	built, err := io.ReadAll(reader)
	if err != nil {
		t.Fatalf("read %s %s: %v", path, header.Name, err)
	}
	if !bytes.Equal(built, current.model) {
		t.Fatalf("%s holds a trace of another %s than the current %s", path, header.Name, model)
	}
	var traces []modelreplay.Trace
	for {
		header, err := reader.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatalf("read %s: %v", path, err)
		}
		if !strings.HasPrefix(header.Name, "trace_") || !strings.HasSuffix(header.Name, ".itf.json") {
			t.Fatalf("%s holds %s, want only options.txt, %s and trace_*.itf.json", path, header.Name, filepath.Base(model))
		}
		trace, err := modelreplay.ReadITF(reader)
		if err != nil {
			t.Fatalf("model replay unavailable: %s: %v", header.Name, err)
		}
		trace.Name = header.Name
		t.Logf("read %s: %d states", trace.Name, len(trace.States))
		traces = append(traces, trace)
	}
	return traces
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
