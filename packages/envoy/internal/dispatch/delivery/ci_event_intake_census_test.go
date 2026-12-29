package delivery

import (
	"errors"
	"fmt"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A dedicated lane that makes its lost durable again logs one line a census can read: a fixed
// message, and fixed keys for the lane, the durable, the stream, the start, whether the start is
// the stored position, and a fixed reason.
func TestARecreateLogsItsLaneDurableStreamStartAndReason(t *testing.T) {
	t.Parallel()
	for _, lane := range dedicatedLaneCases() {
		t.Run(lane.name, func(t *testing.T) {
			t.Parallel()
			server, seed := dispatchGrantedServer(t)
			r := newCIRigOn(t, server.AdminURL, cievents.Default(), ciRigOptions{noDurable: true})
			makeDedicatedTestStream(t, r.js, lane.stream, lane.subjects)
			provisioned := provisionFromRow(t, r.js, lane.stream)
			first, stop := r.startLaneAs(server.URL(), seed, lane.durable)
			applied := r.publish(lane.message(1))
			r.awaitLane(first, applied, provisioned.Created)
			stop()
			if err := r.js.DeleteConsumer(lane.stream, lane.durable); err != nil {
				t.Fatal(err)
			}
			r.startLaneAs(server.URL(), seed, lane.durable)
			record := testwait.Until(t, "the recreate line of "+lane.durable, func() (map[string]any, bool) {
				records := r.logged(ciDurableMadeAgainLine)
				if len(records) == 0 {
					return nil, false
				}
				return records[0], true
			})
			want := map[string]any{
				"level": "INFO", "lane": lane.name, "durable": lane.durable, "stream": lane.stream,
				"start_seq": float64(applied + 1), "at_stored_position": true, "reason": "durable_missing",
			}
			for key, value := range want {
				if record[key] != value {
					t.Errorf("the recreate line has %s=%v, want %v: %+v", key, record[key], value, record)
				}
			}
		})
	}
}

// A bind that fails logs one line a census can read: the fixed bind message, and fixed keys for the
// lane, the durable, the stream and a fixed reason, with the raw error in a field of its own.
func TestAFailedBindLogsItsLaneDurableStreamAndReason(t *testing.T) {
	t.Parallel()
	r := newCIRig(t, cievents.Default(), ciRigOptions{noDurable: true})
	r.startLane(bus.DispatchCIDurable)
	record := testwait.Until(t, "a failed bind of "+bus.DispatchCIDurable, func() (map[string]any, bool) {
		for _, record := range r.logged(ciBindFailedLine) {
			if record["durable"] == bus.DispatchCIDurable {
				return record, true
			}
		}
		return nil, false
	})
	want := map[string]any{
		"level": "ERROR", "lane": "copies", "durable": bus.DispatchCIDurable, "stream": cievidence.CopiesStream,
		"reason": "stream_missing",
	}
	for key, value := range want {
		if record[key] != value {
			t.Errorf("the failed bind line has %s=%v, want %v: %+v", key, record[key], value, record)
		}
	}
	if raw, ok := record["error"].(string); !ok || raw == "" {
		t.Errorf("the failed bind line has error=%v, want the raw error as text: %+v", record["error"], record)
	}
	if _, err := r.js.StreamInfo(cievidence.CopiesStream); !errors.Is(err, natsgo.ErrStreamNotFound) {
		t.Errorf("%s reads %v, want stream not found", cievidence.CopiesStream, fmt.Sprint(err))
	}
}
