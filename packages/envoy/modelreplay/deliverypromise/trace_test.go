// Package deliverypromise checks that each kind of trace the delivery-promise model in
// tests/models/delivery-promise emits decodes through modelreplay's ITF reader.
package deliverypromise

import (
	"fmt"
	"math/big"
	"testing"

	"github.com/sjawhar/envoy/modelreplay"
)

// model is the delivery-promise model. Each trace module in it starts from one profile, takes a
// "stutter" step only once a settled session holds a message with the module's outcome, and
// stutters from then on up to the step bound, so the longest sampled trace, the one Quint
// writes, is one that reached the outcome.
const model = "tests/models/delivery-promise/delivery_promise.qnt"

// outcomes names each trace module of the model, the profile it starts from, the outcome its
// trace ends in and the actions it takes, in this order, before it stops: a delivered message,
// each kind of explicit gap, and delivery after an owner's restart and restore, including the
// forced restart after the restore rolls back a fence or the owner key and stops the owner.
var outcomes = []struct {
	module, profile, outcome string
	takes                    []string
}{
	{"deliveredTrace", "window", "delivered", nil},
	{"retentionTrace", "absence", "retention", nil},
	{"storeLossTrace", "restore", "store_loss", nil},
	{"contextRetiredTrace", "absence", "context_retired", nil},
	{"repositoryWithheldTrace", "authority", "repository_withheld", []string{"writerCopy", "writerPass"}},
	{"restartTrace", "restartRestore", "delivered", []string{"restartOwner", "restore", "rebuildStep"}},
	{"forcedRestartTrace", "restartRestore", "delivered", []string{"restartOwner", "restore", "restartOwner", "rebuildStep"}},
}

func TestEachOutcomeTraceDecodes(t *testing.T) {
	quint := modelreplay.Quint(t)
	for _, want := range outcomes {
		t.Run(want.module, func(t *testing.T) {
			opts := modelreplay.RunOptions{Main: model, Module: want.module, Seed: "0x51a7", Traces: 1, Samples: 300, Steps: 60}
			t.Logf("Quint trace module=%s seed=%s, traces=%d, samples=%d, steps=%d",
				opts.Module, opts.Seed, opts.Traces, opts.Samples, opts.Steps)
			traces := quint.Run(t, opts)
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
				if err := leadingCopyDecodes(state); err != nil {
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

// hasOutcome reports whether the state's fate map gives some session's message the outcome,
// and checks that each entry names a session and the source position of a published message.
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

// leadingCopyDecodes checks the state of the leading copy: each record of the stream and of
// ENVOY_CONTROL's copies (fanout.control), and the pass in flight (fanout.passing), carry the
// pass's decided fields and its chain fields; catch-up's witness names a copy and a stream length;
// and each mailbox message names the identity of ENVOY_NOTIFICATIONS fan-out read it under.
func leadingCopyDecodes(state modelreplay.State) error {
	fanout, ok := state.Vars["fanout"].(modelreplay.Record)
	if !ok {
		return fmt.Errorf("expected an ITF record for fanout, got %v", state.Vars["fanout"])
	}
	stream, _ := state.Vars["stream"].(modelreplay.List)
	control, ok := fanout["control"].(modelreplay.List)
	if !ok {
		return fmt.Errorf("expected an ITF list for fanout.control, got %v", fanout["control"])
	}
	records := append(append(modelreplay.List{fanout["passing"]}, stream...), control...)
	for _, record := range records {
		src, ok := record.(modelreplay.Record)
		if !ok {
			return fmt.Errorf("expected an ITF record of a pass's shape, got %v", record)
		}
		if _, ok := src["ok"].(bool); !ok {
			return fmt.Errorf("expected a boolean ok in %v", src)
		}
		if err := hasInts(src, "covered", "nid", "pred", "copy", "newest"); err != nil {
			return err
		}
	}
	for _, copied := range control {
		if kind, _ := copied.(modelreplay.Record)["kind"].(string); kind != "pass" {
			return fmt.Errorf("ENVOY_CONTROL's copy %v is no pass", copied)
		}
	}
	witness, ok := fanout["witness"].(modelreplay.Record)
	if !ok {
		return fmt.Errorf("expected an ITF record for fanout.witness, got %v", fanout["witness"])
	}
	if err := hasInts(witness, "copy", "through"); err != nil {
		return err
	}
	mailbox, _ := state.Vars["mailbox"].(modelreplay.Record)
	items, ok := mailbox["items"].(modelreplay.List)
	if !ok {
		return fmt.Errorf("expected an ITF list for mailbox.items, got %v", mailbox["items"])
	}
	for _, item := range items {
		it, ok := item.(modelreplay.Record)
		if !ok {
			return fmt.Errorf("expected an ITF record in mailbox.items, got %v", item)
		}
		if err := hasInts(it, "nid"); err != nil {
			return err
		}
	}
	return nil
}

// hasInts checks that record carries an integer in each of fields.
func hasInts(record modelreplay.Record, fields ...string) error {
	for _, field := range fields {
		if _, ok := record[field].(*big.Int); !ok {
			return fmt.Errorf("expected an integer %s in %v", field, record)
		}
	}
	return nil
}
