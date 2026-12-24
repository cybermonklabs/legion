//go:build natslive

package service_test

import (
	"fmt"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/marksobject"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// A request on envoy.fanout.v1.moveback that the operator entry of BROKER_NATS_SERVICES did not
// send reaches no handler: one from a CLIENTS client outside operator/, and one from the operator's
// own connection whose block carries a planted Nats-Request-Info naming the operator, are each
// answered no retire and publish no retirement request, while the move tool's own retire of the
// same session is answered a retire and publishes the context's retirement request.
func TestTheMoveBackSubscriptionChecksTheSender(t *testing.T) {
	t.Parallel()
	t.Skip("waits on INFRA-8633's part (11): the envoy.fanout.v1.moveback subscription")
	w := startMarksWorld(t, 1, fanouttest.Options{})
	sid := w.sessionIn(t, "ses_moveback_sender", 0)
	c := w.owned(t, sid, ctxN(1), 1)
	caller := newTurnCaller()
	opts := w.marksOptions("replica-a")
	opts.HoldHooks.Turn = caller.turn
	r := w.run(t, 0, opts, nil)
	w.awaitGate(t, r, caller)
	w.awaitRegistered(t, c)
	body, err := native.EncodeMoveBackRequest(native.MoveBackRequest{Session: sid, RunID: "run-sender"})
	if err != nil {
		t.Fatalf("encode retire of %s: %v", sid, err)
	}
	operator := w.rig.ConnectClients(t, 0, fanouttest.MoveToolEntry)
	forger := w.rig.ConnectClients(t, 0, "agent/forger")
	for _, forged := range []struct {
		what string
		conn *natsgo.Conn
		msg  *natsgo.Msg
	}{
		{"a CLIENTS client outside operator/", forger, &natsgo.Msg{Subject: listenerwire.MoveBackSubject, Data: body}},
		{"the operator's block with a planted Nats-Request-Info", operator, &natsgo.Msg{Subject: listenerwire.MoveBackSubject, Data: body, Header: natsgo.Header{
			"Nats-Request-Info": []string{fmt.Sprintf(`{"acc":"CLIENTS","user":%q,"name_tag":%q}`, fanouttest.MoveToolEntry, fanouttest.MoveToolEntry)},
		}}},
	} {
		if reply, err := forged.conn.RequestMsg(forged.msg, 2*time.Second); err == nil {
			if answer, err := native.DecodeMoveBackReply(reply.Data); err == nil && answer.Retire != "" {
				t.Errorf("%s: retire of %s is answered %+v, want no retire answer", forged.what, sid, answer)
			}
		}
		time.Sleep(time.Second)
		if requests := w.requestsOf(t, sid); len(requests) != 0 {
			t.Fatalf("%s: fan-out published %d retirement requests of %s, want none", forged.what, len(requests), sid)
		}
	}
	reply, err := operator.Request(listenerwire.MoveBackSubject, body, 5*time.Second)
	if err != nil {
		t.Fatalf("the move tool's retire of %s: %v", sid, err)
	}
	if answer, err := native.DecodeMoveBackReply(reply.Data); err != nil || answer.Retire == "" {
		t.Fatalf("the move tool's retire of %s is answered %q (%v), want a retire answer", sid, reply.Data, err)
	}
	testwait.Until(t, "the move tool's retire to publish the context's retirement request", func() (int, bool) {
		n := len(w.requestsOf(t, sid))
		return n, n > 0
	})
}

// Both lag series carry the partition label in one form: for each of partitions 0, 7 and 10,
// envoy_marks_ends_lag_seconds and INFRA-8633's envoy_fanout_partition_lag_seconds are served with
// the same label, the partition's number in base 10, so a rule that joins them by (partition)
// matches the two.
func TestTheLagSeriesShareThePartitionLabel(t *testing.T) {
	t.Parallel()
	t.Skip("waits on INFRA-8633's lag gauge envoy_fanout_partition_lag_seconds")
	w := startHoldWorld(t, 11, fanouttest.Options{Marks: true})
	r := w.run(t, 0, markSeriesOptions(w, "replica-a", marksobject.SettingNone), nil)
	w.awaitOwned(t, r.Service, "the replica to run all 11 partitions")
	testwait.Until(t, "both lag series served for partitions 0, 7 and 10", func() ([]string, bool) {
		_, samples := metricsOf(t, r.Service)
		var missing []string
		for _, p := range []string{"0", "7", "10"} {
			for _, series := range []string{"envoy_fanout_partition_lag_seconds", "envoy_marks_ends_lag_seconds"} {
				if _, ok := samples[series+`{partition="`+p+`"}`]; !ok {
					missing = append(missing, series+" of "+p)
				}
			}
		}
		return missing, len(missing) == 0
	})
}
