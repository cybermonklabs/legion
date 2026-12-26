//go:build natslive

package service_test

import (
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/marksobject"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// refusalsOf are the sessions that the move-back refusals logs names, one for each refusal, ""
// for a refusal that names none.
func refusalsOf(logs *logtest.Recorder) []string {
	var out []string
	for _, record := range logs.Records() {
		if !strings.HasPrefix(record.Message, "fan-out refused a move-back request") {
			continue
		}
		session := ""
		record.Attrs(func(attr slog.Attr) bool {
			if attr.Key == "session" {
				session = attr.Value.String()
			}
			return true
		})
		out = append(out, session)
	}
	return out
}

// A request on envoy.fanout.v1.moveback that the operator entry of BROKER_NATS_SERVICES did not
// send reaches no handler: one from a CLIENTS client outside operator/, and one from that client
// whose block carries a planted Nats-Request-Info naming the operator, are each answered no retire,
// publish no retirement request and are logged refused naming the request's session, while the
// move tool's own retire of the same session is answered a retire and publishes the context's
// retirement request.
func TestTheMoveBackSubscriptionChecksTheSender(t *testing.T) {
	t.Parallel()
	w := startMarksWorld(t, 1, fanouttest.Options{})
	sid := w.sessionIn(t, "ses_moveback_sender", 0)
	c := w.owned(t, sid, ctxN(1), 1)
	caller := newTurnCaller()
	opts := w.marksOptions("replica-a")
	opts.HoldHooks.Turn = caller.turn
	var logs logtest.Recorder
	opts.Logger = slog.New(&logs)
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
		{"a CLIENTS client outside operator/ planting a Nats-Request-Info that names the operator", forger, &natsgo.Msg{Subject: listenerwire.MoveBackSubject, Data: body, Header: natsgo.Header{
			"Nats-Request-Info": []string{fmt.Sprintf(`{"acc":"CLIENTS","user":%q,"name_tag":%q}`, fanouttest.MoveToolEntry, fanouttest.MoveToolEntry)},
		}}},
	} {
		refused := len(refusalsOf(&logs))
		if reply, err := forged.conn.RequestMsg(forged.msg, 2*time.Second); err == nil {
			if answer, err := native.DecodeMoveBackReply(reply.Data); err == nil && answer.Retire != "" {
				t.Errorf("%s: retire of %s is answered %+v, want no retire answer", forged.what, sid, answer)
			}
		}
		got := testwait.Until(t, forged.what+": fan-out's refusal log line", func() ([]string, bool) {
			got := refusalsOf(&logs)
			return got, len(got) > refused
		})
		if got[refused] != sid {
			t.Errorf("%s: fan-out's refusal log line names the session %q, want %s", forged.what, got[refused], sid)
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
