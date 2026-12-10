//go:build unix

package intakeprocessor_test

import (
	"fmt"
	"math/big"
	"strings"

	"github.com/sjawhar/envoy/modelreplay"
)

// The stages of a handling in tests/models/intake-processor/intake_processor.qnt.
const (
	stageIdle = iota
	stageSecond
	stageLane
	stageAck
)

// modelDelivery is one delivery of the model's deliveries.
type modelDelivery struct {
	receipt                        string
	stored, refused, ci, held, gap bool
	stage, notified                int
	ackedOnCopy                    bool
}

// modelRequest is the model's verify request.
type modelRequest struct {
	status, pull, suite string
	episode, evidence   int
}

// modelState is one state of a trace: the variables of the module processor, which the trace
// names with the instance's prefix (intake_processor::P::deliveries).
type modelState struct {
	deliveries map[string]modelDelivery
	pending    []string
	lane       string
	crashes    int
	request    modelRequest
}

// readModel is the state a trace's state holds. The trace names each variable with the module
// path of the instance it is in (intake_processor::P::deliveries), which the replay drops.
func readModel(state modelreplay.State) (modelState, error) {
	vars := make(map[string]modelreplay.Value, len(state.Vars))
	for name, value := range state.Vars {
		if i := strings.LastIndex(name, "::"); i >= 0 {
			name = name[i+len("::"):]
		}
		vars[name] = value
	}
	var m modelState
	var err error
	if m.deliveries, err = readDeliveries(vars["deliveries"]); err != nil {
		return m, err
	}
	pending, ok := vars["pending"].(modelreplay.List)
	if !ok {
		return m, fmt.Errorf("expected an ITF list for pending, got %v", vars["pending"])
	}
	for _, item := range pending {
		name, ok := item.(string)
		if !ok {
			return m, fmt.Errorf("expected a delivery's name in pending, got %v", item)
		}
		m.pending = append(m.pending, name)
	}
	if m.lane, ok = vars["lane"].(string); !ok {
		return m, fmt.Errorf("expected a string for lane, got %v", vars["lane"])
	}
	if m.crashes, err = integer(vars["crashes"], "crashes"); err != nil {
		return m, err
	}
	m.request, err = readRequest(vars["request"])
	return m, err
}

func readDeliveries(value modelreplay.Value) (map[string]modelDelivery, error) {
	entries, ok := value.(modelreplay.Map)
	if !ok {
		return nil, fmt.Errorf("expected an ITF map for deliveries, got %v", value)
	}
	deliveries := make(map[string]modelDelivery, len(entries))
	for _, entry := range entries {
		name, ok := entry.Key.(string)
		record, isRecord := entry.Value.(modelreplay.Record)
		if !ok || !isRecord {
			return nil, fmt.Errorf("expected a delivery's name and record, got %v", entry)
		}
		var d modelDelivery
		var err error
		fields := []struct {
			name string
			into *bool
		}{
			{"stored", &d.stored}, {"refused", &d.refused}, {"ci", &d.ci}, {"held", &d.held},
			{"gap", &d.gap}, {"ackedOnCopy", &d.ackedOnCopy},
		}
		for _, field := range fields {
			if *field.into, ok = record[field.name].(bool); !ok {
				return nil, fmt.Errorf("expected a bool for %s.%s, got %v", name, field.name, record[field.name])
			}
		}
		if d.receipt, ok = record["receipt"].(string); !ok {
			return nil, fmt.Errorf("expected a string for %s.receipt, got %v", name, record["receipt"])
		}
		if d.stage, err = integer(record["stage"], name+".stage"); err != nil {
			return nil, err
		}
		if d.notified, err = integer(record["notified"], name+".notified"); err != nil {
			return nil, err
		}
		deliveries[name] = d
	}
	return deliveries, nil
}

func readRequest(value modelreplay.Value) (modelRequest, error) {
	record, ok := value.(modelreplay.Record)
	if !ok {
		return modelRequest{}, fmt.Errorf("expected an ITF record for request, got %v", value)
	}
	var r modelRequest
	for name, into := range map[string]*string{"status": &r.status, "pull": &r.pull, "suite": &r.suite} {
		if *into, ok = record[name].(string); !ok {
			return r, fmt.Errorf("expected a string for request.%s, got %v", name, record[name])
		}
	}
	var err error
	if r.episode, err = integer(record["episode"], "request.episode"); err != nil {
		return r, err
	}
	r.evidence, err = integer(record["evidence"], "request.evidence")
	return r, err
}

func integer(value modelreplay.Value, what string) (int, error) {
	n, ok := value.(*big.Int)
	if !ok || !n.IsInt64() {
		return 0, fmt.Errorf("expected an integer for %s, got %v", what, value)
	}
	return int(n.Int64()), nil
}

// pick is the nondeterministic choice name of a state's action, as its ITF trace records it.
func pick[T any](state modelreplay.State, name string) (T, error) {
	var zero T
	variant, ok := state.NondetPicks[name].(modelreplay.Variant)
	if !ok || variant.Tag != "Some" {
		return zero, fmt.Errorf("expected the pick %s of %s, got %v", name, state.Action, state.NondetPicks[name])
	}
	value, ok := variant.Value.(T)
	if !ok {
		return zero, fmt.Errorf("expected the pick %s of %s to be a %T, got %v", name, state.Action, zero, variant.Value)
	}
	return value, nil
}
