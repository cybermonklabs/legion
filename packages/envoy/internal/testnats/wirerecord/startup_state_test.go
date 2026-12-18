//go:build unix

package wirerecord_test

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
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
	return readSides(t, "capture-20261213-5125-b0", "startup-listener.json")
}

// readSides is the base and head operations of the fixture testdata/<dir>/<name>.
func readSides(t *testing.T, dir, name string) (base, head []wirerecord.Operation) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", dir, name))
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

// The B0 capture at 474990cdd2a8 (run 20261214T015354Z-474990cdd2a8-3879): the listener's startup
// creation of its push durable and its SUB of the durable's deliver subject, both on connection 1,
// and its CONSUMER.LIST of ENVOY_NOTIFICATIONS on connection 3 (raw indices 133, 134, 137, 141 and
// 147 of the base, 133, 134, 138, 139 and 143 of the head). The base recorded the SUB before the
// list request and its answer shows push_bound true; the head recorded the SUB after the request
// and its answer has no push_bound.
func startupPushBound(t *testing.T) (base, head []wirerecord.Operation) {
	t.Helper()
	return readSides(t, "capture-20261214-4749-b0", "startup-push-bound.json")
}

func listenerOnly(operations []wirerecord.Operation) map[string][]wirerecord.Operation {
	return map[string][]wirerecord.Operation{"envoy-listener": operations}
}

func indexWhere(t *testing.T, operations []wirerecord.Operation, what string, match func(wirerecord.Operation) bool) int {
	t.Helper()
	i := slices.IndexFunc(operations, match)
	if i < 0 {
		t.Fatalf("the fixture holds no %s", what)
	}
	return i
}

func deliverSubscription(t *testing.T, operations []wirerecord.Operation) int {
	t.Helper()
	return indexWhere(t, operations, "SUB", func(operation wirerecord.Operation) bool { return operation.Verb == "SUB" })
}

func listRequest(t *testing.T, operations []wirerecord.Operation) int {
	t.Helper()
	return indexWhere(t, operations, "consumer list request", func(operation wirerecord.Operation) bool {
		return strings.HasPrefix(operation.Subject, "$JS.API.CONSUMER.LIST.")
	})
}

// reordered is operations with the operation at from moved to index to of the result.
func reordered(operations []wirerecord.Operation, from, to int) []wirerecord.Operation {
	operation := operations[from]
	rest := slices.Delete(slices.Clone(operations), from, from+1)
	return slices.Insert(rest, to, operation)
}

// onSubscriptionConnection moves the list request and its answer to the connection of the SUB of
// the deliver subject.
func onSubscriptionConnection(t *testing.T, operations []wirerecord.Operation) {
	t.Helper()
	connection := operations[deliverSubscription(t, operations)].Connection
	operations[listRequest(t, operations)].Connection = connection
	operations[listResponse(t, operations)].Connection = connection
}

// subscribedBeforeRequest is head with its SUB of the deliver subject recorded just before its list
// request.
func subscribedBeforeRequest(t *testing.T, head []wirerecord.Operation) []wirerecord.Operation {
	t.Helper()
	return reordered(head, deliverSubscription(t, head), listRequest(t, head))
}

func clustered(consumer map[string]any) {
	consumer["cluster"] = map[string]any{"name": "envoy-test", "raft_group": "C-R3F-ROmbFjs2", "leader": "n2"}
}

func comparePrograms(base, head map[string][]wirerecord.Operation) []wirerecord.Difference {
	return wirerecord.CompareSteps(wirerecord.Capture{Programs: base}, wirerecord.Capture{Programs: head}, nil, wirerecord.Deltas{})
}

func TestAStartupPushBoundComparesAsEitherValueUntilTheTranscriptOrdersTheBind(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		change func(t *testing.T, base, head []wirerecord.Operation) ([]wirerecord.Operation, []wirerecord.Operation)
	}{
		{"the captured pair", func(t *testing.T, base, head []wirerecord.Operation) ([]wirerecord.Operation, []wirerecord.Operation) {
			return base, head
		}},
		{"an absent value with the SUB before the request on another connection", func(t *testing.T, base, head []wirerecord.Operation) ([]wirerecord.Operation, []wirerecord.Operation) {
			return base, subscribedBeforeRequest(t, head)
		}},
		{"an absent value with the SUB after the request on its connection", func(t *testing.T, base, head []wirerecord.Operation) ([]wirerecord.Operation, []wirerecord.Operation) {
			onSubscriptionConnection(t, base)
			onSubscriptionConnection(t, head)
			return base, head
		}},
		{"an absent value with the SUB before the request on its connection to a clustered durable", func(t *testing.T, base, head []wirerecord.Operation) ([]wirerecord.Operation, []wirerecord.Operation) {
			onSubscriptionConnection(t, base)
			onSubscriptionConnection(t, head)
			changeListed(t, base, clustered)
			changeListed(t, head, clustered)
			return base, subscribedBeforeRequest(t, head)
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			base, head := startupPushBound(t)
			base, head = row.change(t, base, head)
			if differences := comparePrograms(listenerOnly(base), listenerOnly(head)); len(differences) != 0 {
				t.Fatalf("compared as %v, want push_bound true and absent to compare as equal", differences)
			}
		})
	}
}

func TestAStartupPushBoundOutsideItsRuleDiffers(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		change func(t *testing.T, base, head []wirerecord.Operation) (map[string][]wirerecord.Operation, map[string][]wirerecord.Operation)
	}{
		{"push_bound true with no SUB of the deliver subject before the answer", func(t *testing.T, base, head []wirerecord.Operation) (map[string][]wirerecord.Operation, map[string][]wirerecord.Operation) {
			return listenerOnly(reordered(base, deliverSubscription(t, base), len(base)-1)), listenerOnly(head)
		}},
		{"push_bound absent with the SUB before the request on its connection to one server", func(t *testing.T, base, head []wirerecord.Operation) (map[string][]wirerecord.Operation, map[string][]wirerecord.Operation) {
			onSubscriptionConnection(t, base)
			onSubscriptionConnection(t, head)
			return listenerOnly(base), listenerOnly(subscribedBeforeRequest(t, head))
		}},
		{"a durable another program binds", func(t *testing.T, base, head []wirerecord.Operation) (map[string][]wirerecord.Operation, map[string][]wirerecord.Operation) {
			bindElsewhere := func(operations []wirerecord.Operation) map[string][]wirerecord.Operation {
				i := deliverSubscription(t, operations)
				return map[string][]wirerecord.Operation{
					"envoy-listener": slices.Delete(slices.Clone(operations), i, i+1),
					"natstail":       {operations[i]},
				}
			}
			return bindElsewhere(base), bindElsewhere(head)
		}},
		{"the answer after startup", func(t *testing.T, base, head []wirerecord.Operation) (map[string][]wirerecord.Operation, map[string][]wirerecord.Operation) {
			for _, operations := range [][]wirerecord.Operation{base, head} {
				operations[listResponse(t, operations)].Step = "step 19 send_undeployed"
			}
			return listenerOnly(base), listenerOnly(head)
		}},
		{"another changed field of the answer", func(t *testing.T, base, head []wirerecord.Operation) (map[string][]wirerecord.Operation, map[string][]wirerecord.Operation) {
			changeListed(t, head, func(consumer map[string]any) {
				consumer["config"].(map[string]any)["max_ack_pending"] = json.Number("257")
			})
			return listenerOnly(base), listenerOnly(head)
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			base, head := startupPushBound(t)
			differences := comparePrograms(row.change(t, base, head))
			if len(differences) == 0 {
				t.Fatal("compared as equal, want the list answer to differ")
			}
			for _, d := range differences {
				if !strings.Contains(d.What, "consumer_list_response") {
					t.Fatalf("compared as %v, want only the list answer to differ", differences)
				}
			}
		})
	}
}
