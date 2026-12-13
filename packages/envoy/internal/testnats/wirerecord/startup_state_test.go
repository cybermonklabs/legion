//go:build unix

package wirerecord_test

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/testnats/wirerecord"
)

// The B0 capture at 512560749661 (run 20261213T132111Z-512560749661-57af): the listener's startup
// CONSUMER.LIST of ENVOY_NOTIFICATIONS, the wake it publishes beside it, and its durable's two startup
// deliveries with their +ACKs. The base's list was answered before the wake was stored, and the
// head's after the wake was delivered and before its +ACK.
func startupListener(t *testing.T) (base, head []wirerecord.Operation) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", "capture-20261213-5125-b0", "startup-listener.json"))
	if err != nil {
		t.Fatal(err)
	}
	var sides struct {
		Base []wirerecord.Operation `json:"base"`
		Head []wirerecord.Operation `json:"head"`
	}
	if err := json.Unmarshal(data, &sides); err != nil {
		t.Fatal(err)
	}
	return sides.Base, sides.Head
}

func compareListener(base, head []wirerecord.Operation) []wirerecord.Difference {
	capture := func(operations []wirerecord.Operation) wirerecord.Capture {
		return wirerecord.Capture{Programs: map[string][]wirerecord.Operation{"envoy-listener": operations}}
	}
	return wirerecord.CompareSteps(capture(base), capture(head), nil, wirerecord.Deltas{})
}

// listResponse is the index of the consumer list answer among operations.
func listResponse(t *testing.T, operations []wirerecord.Operation) int {
	t.Helper()
	for i, operation := range operations {
		if operation.Direction == "server" && strings.Contains(operation.Payload, "consumer_list_response") {
			return i
		}
	}
	t.Fatal("the fixture holds no consumer list answer")
	return -1
}

// changeListed rewrites the one consumer of operations' list answer.
func changeListed(t *testing.T, operations []wirerecord.Operation, change func(consumer map[string]any)) {
	t.Helper()
	i := listResponse(t, operations)
	decoder := json.NewDecoder(strings.NewReader(operations[i].Payload))
	decoder.UseNumber()
	var answer map[string]any
	if err := decoder.Decode(&answer); err != nil {
		t.Fatal(err)
	}
	change(answer["consumers"].([]any)[0].(map[string]any))
	encoded, err := json.Marshal(answer)
	if err != nil {
		t.Fatal(err)
	}
	operations[i].Payload = string(encoded)
}

func position(consumer, stream int, active bool) map[string]any {
	p := map[string]any{"consumer_seq": json.Number(fmt.Sprint(consumer)), "stream_seq": json.Number(fmt.Sprint(stream))}
	if active {
		p["last_active"] = "2026-12-13T13:45:42.081751995Z"
	}
	return p
}

func TestAStartupConsumerReadMayLandAtAnyStateOfItsStartupDeliveries(t *testing.T) {
	t.Parallel()
	base, head := startupListener(t)
	if differences := compareListener(base, head); len(differences) != 0 {
		t.Fatalf("the base read at nothing delivered and the head read at the wake delivered compared as %v", differences)
	}
}

func TestAStartupConsumerReadOutsideItsStartupStatesDiffers(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		change func(t *testing.T, base, head []wirerecord.Operation) ([]wirerecord.Operation, []wirerecord.Operation)
	}{
		{"a delivered position ahead of every startup delivery", func(t *testing.T, base, head []wirerecord.Operation) ([]wirerecord.Operation, []wirerecord.Operation) {
			changeListed(t, head, func(consumer map[string]any) {
				consumer["delivered"] = position(3, 3, true)
			})
			return base, head
		}},
		{"an ack floor past the last startup +ACK", func(t *testing.T, base, head []wirerecord.Operation) ([]wirerecord.Operation, []wirerecord.Operation) {
			// Both sides lose the second delivery's +ACK, so only the wake's +ACK was sent.
			drop := func(operations []wirerecord.Operation) []wirerecord.Operation {
				return operations[:len(operations)-1]
			}
			base, head = drop(base), drop(head)
			changeListed(t, head, func(consumer map[string]any) {
				consumer["delivered"] = position(2, 2, true)
				consumer["ack_floor"] = position(2, 2, true)
				consumer["num_ack_pending"] = json.Number("0")
			})
			return base, head
		}},
		{"fields that mix two startup states", func(t *testing.T, base, head []wirerecord.Operation) ([]wirerecord.Operation, []wirerecord.Operation) {
			// The wake delivered and unacknowledged, with the acknowledged state's num_ack_pending.
			changeListed(t, head, func(consumer map[string]any) {
				consumer["num_ack_pending"] = json.Number("0")
			})
			return base, head
		}},
		{"the read outside startup", func(t *testing.T, base, head []wirerecord.Operation) ([]wirerecord.Operation, []wirerecord.Operation) {
			for _, operations := range [][]wirerecord.Operation{base, head} {
				operations[listResponse(t, operations)].Step = "step 19 send_undeployed"
			}
			return base, head
		}},
		{"a changed configuration field", func(t *testing.T, base, head []wirerecord.Operation) ([]wirerecord.Operation, []wirerecord.Operation) {
			changeListed(t, head, func(consumer map[string]any) {
				consumer["config"].(map[string]any)["max_ack_pending"] = json.Number("257")
			})
			return base, head
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			base, head := startupListener(t)
			base, head = row.change(t, base, head)
			differences := compareListener(base, head)
			if !strings.Contains(fmt.Sprint(differences), "consumer_list_response") {
				t.Fatalf("compared as %v, want the list answer to differ", differences)
			}
		})
	}
}
