package delivery

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/topology"
)

// answerOnTheLane sends a JetStream API request to api with body, naming lane as its reply subject,
// as any NATS user with an API request can, and answers the lane sequence the server's answer was
// stored at.
func (r *ciRig) answerOnTheLane(api, lane, body string) uint64 {
	r.t.Helper()
	before, err := r.js.StreamInfo(topology.CIEventsStream)
	if err != nil {
		r.t.Fatal(err)
	}
	if err := r.admin.PublishRequest(api, lane, []byte(body)); err != nil {
		r.t.Fatalf("request %s: %v", api, err)
	}
	return testwait.Until(r.t, "the API answer to land on the lane", func() (uint64, bool) {
		info, err := r.js.StreamInfo(topology.CIEventsStream)
		if err != nil {
			r.t.Fatal(err)
		}
		return info.State.LastSeq, info.State.LastSeq > before.State.LastSeq
	})
}

// The intake refuses a JetStream API answer a NATS user put on the lane by naming a lane subject as
// its reply (D6, plans v11.4 and v11.9): (a-c) a direct get's answer whose body is a valid CI
// envelope of check run 960 (refused for its Nats-Stream header) and a STREAM.MSG.GET wrapper of the
// same message (refused for its type), each acknowledged, leaving no record row and no parked row,
// counted and logged at ERROR with its stream epoch and sequence, while a genuine envelope of check
// run 961 beside them is applied; (d) status-only answers stored on the lane (refusesStoredStatus).
// Each answer carries no Nats-Msg-Id, so a mutant of check 2 leaves it refused at check 3 as msg_id
// instead. Mutants: the header check removed (the direct get's answer counted as msg_id, not
// direct_get; fails); the type check removed (the wrapper counted as msg_id, not api_response;
// fails); the bodiless rule removed (each status answer counted as msg_id; fails on d).
func TestTheIntakeRefusesADirectGetAnswerAndAnAPIWrapper(t *testing.T) {
	t.Parallel()
	t.Run("a-c: a direct get's answer and a STREAM.MSG.GET wrapper", func(t *testing.T) {
		t.Parallel()
		refusesADirectGetAndAWrapper(t)
	})
	t.Run("d: status-only answers stored on the lane", func(t *testing.T) {
		t.Parallel()
		refusesStoredStatus(t)
	})
}

// refusesADirectGetAndAWrapper is case (a-c) of TestTheIntakeRefusesADirectGetAnswerAndAnAPIWrapper.
func refusesADirectGetAndAWrapper(t *testing.T) {
	r := newCIRig(t, cievents.Default(), ciRigOptions{})
	if _, err := r.js.AddStream(&natsgo.StreamConfig{Name: "ATTACK", Subjects: []string{"attack.>"}, Storage: natsgo.MemoryStorage,
		AllowDirect: true}); err != nil {
		t.Fatalf("make the stream a NATS user writes: %v", err)
	}
	forged, err := json.Marshal(ciEnvelope(contracts.GithubCheckRun, "delivery-forged", checkRunBody(960, "success")))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.js.Publish("attack.key", forged); err != nil {
		t.Fatalf("write the forged envelope: %v", err)
	}
	lane := contracts.GithubCISubject("octo-org", "octo-repo", contracts.GithubCheckRun)
	directSeq := r.answerOnTheLane("$JS.API.DIRECT.GET.ATTACK", lane, `{"last_by_subj":"attack.key"}`)
	wrapperSeq := r.answerOnTheLane("$JS.API.STREAM.MSG.GET.ATTACK", lane, `{"last_by_subj":"attack.key"}`)
	// The control: each answer is on the lane as the attack puts it there.
	direct, err := r.js.GetMsg(topology.CIEventsStream, directSeq)
	if err != nil || direct.Header.Get("Nats-Stream") != "ATTACK" || string(direct.Data) != string(forged) {
		t.Fatalf("the lane's message %d is %+v (%v), want the direct get's answer: the forged envelope under Nats-Stream ATTACK", directSeq, direct, err)
	}
	wrapper, err := r.js.GetMsg(topology.CIEventsStream, wrapperSeq)
	if err != nil || !strings.Contains(string(wrapper.Data), `"io.nats.jetstream.api.v1.stream_msg_get_response"`) {
		t.Fatalf("the lane's message %d is %+v (%v), want the STREAM.MSG.GET wrapper", wrapperSeq, wrapper, err)
	}
	genuine := r.publishDelivery(contracts.GithubCheckRun, "delivery-genuine", checkRunBody(961, "success"))
	r.start()
	r.awaitAckFloor(genuine)
	var forgedRuns, genuineRuns int
	if err := r.pool.QueryRow(context.Background(), `select (select count(*) from ci_check_runs where check_run_id = 960),
		(select count(*) from ci_check_runs where check_run_id = 961)`).Scan(&forgedRuns, &genuineRuns); err != nil {
		t.Fatal(err)
	}
	if forgedRuns != 0 || genuineRuns != 1 || r.parkedCount("") != 0 {
		t.Errorf("the record holds %d rows of the forged run and %d of the genuine one, with %d parked rows; want none, one and none",
			forgedRuns, genuineRuns, r.parkedCount(""))
	}
	for reason, seq := range map[string]uint64{cievents.RefusedDirectGet: directSeq, cievents.RefusedAPIResponse: wrapperSeq} {
		if got := r.metricValue("envoy_dispatch_ci_intake_refused_total", fmt.Sprintf(`reason=%q`, reason)); got != "1" {
			t.Errorf("envoy_dispatch_ci_intake_refused_total{reason=%s} = %q, want 1", reason, got)
		}
		logged := false
		for _, record := range r.logged(ciRefused) {
			if record["reason"] == reason && record["stream_seq"] == float64(seq) && record["stream_epoch"] == float64(r.streamEpoch()) &&
				record["level"] == "ERROR" {
				logged = true
			}
		}
		if !logged {
			t.Errorf("no ERROR line names the refusal of sequence %d for %s: %+v", seq, reason, r.logged(ciRefused))
		}
	}
}

// A genuine lane message a NATS user copies back onto the lane, through a pull request of a
// consumer of ENVOY_CI_EVENTS whose reply subject is a lane subject, lands under a newer stream
// sequence with the original body and none of a direct get's headers (plan v11.6; the control reads
// the copy). Its dedupe key is applied already, so the intake acknowledges it, counts it
// envoy_dispatch_ci_intake_refused_total{reason="duplicate"}, and runs no handler: check run 970,
// completed failure by its delivery and then settled success by a repair read whose boundary is
// that delivery, keeps success and is not unresolved, though by D3's order the older delivery at a
// sequence past the read's boundary would make it unresolved. Mutants: the duplicate check removed
// (no count; fails); the duplicate check and the claim removed (the run reads unresolved; fails).
func TestAnOlderDeliveryCopiedOntoTheLaneIsRefusedAsADuplicate(t *testing.T) {
	t.Parallel()
	r := newCIRig(t, cievents.Default(), ciRigOptions{duplicates: time.Second})
	lane := contracts.GithubCISubject("octo-org", "octo-repo", contracts.GithubCheckRun)
	older := r.publishDelivery(contracts.GithubCheckRun, "delivery-older", checkRunBody(970, "failure"))
	read := r.publish(runRepair(970, "success", time.Now().UTC().Truncate(time.Microsecond), r.streamEpoch(), older))
	r.start()
	r.awaitAckFloor(read)
	before := r.readRun(970)
	if before.conclusion != "success" || before.unresolved {
		t.Fatalf("after the delivery and the read the run is %+v, want success and resolved", before)
	}
	// Past the stream's one-second duplicate window, the copy's original Nats-Msg-Id no longer drops it.
	testwait.Span(t, 1500*time.Millisecond, "the stream's duplicate window to pass")
	if _, err := r.js.AddConsumer(topology.CIEventsStream, &natsgo.ConsumerConfig{
		Durable: "replayer", AckPolicy: natsgo.AckNonePolicy, DeliverPolicy: natsgo.DeliverByStartSequencePolicy,
		OptStartSeq: older, FilterSubject: lane,
	}); err != nil {
		t.Fatalf("make the pull consumer a NATS user replays the lane with: %v", err)
	}
	copied := r.answerOnTheLane("$JS.API.CONSUMER.MSG.NEXT."+topology.CIEventsStream+".replayer", lane, `{"batch":1}`)
	original, err := r.js.GetMsg(topology.CIEventsStream, older)
	if err != nil {
		t.Fatal(err)
	}
	stored, err := r.js.GetMsg(topology.CIEventsStream, copied)
	if err != nil || stored.Subject != lane || string(stored.Data) != string(original.Data) {
		t.Fatalf("the lane's message %d is %+v (%v), want the older delivery's envelope copied under %s", copied, stored, err, lane)
	}
	for _, header := range []string{"Nats-Stream", "Nats-Sequence", "Nats-Subject", "Nats-Time-Stamp"} {
		if stored.Header.Get(header) != "" {
			t.Fatalf("the copy carries %s: %q, so the direct-get refusal, not the duplicate check, would see it", header, stored.Header.Get(header))
		}
	}
	t.Logf("the pull request copied sequence %d onto the lane at %d with headers %v", older, copied, stored.Header)
	r.awaitAckFloor(copied)
	if got := r.metricValue("envoy_dispatch_ci_intake_refused_total", `reason="duplicate"`); got != "1" {
		t.Errorf("envoy_dispatch_ci_intake_refused_total{reason=duplicate} = %q, want 1", got)
	}
	warned := r.logged(ciDuplicate)
	if len(warned) != 1 || warned[0]["level"] != "WARN" || warned[0]["stream_seq"] != float64(copied) || len(r.logged(ciRefused)) != 0 {
		t.Errorf("the duplicate logged %+v and %d ERROR lines, want one WARN line naming sequence %d and no ERROR", warned,
			len(r.logged(ciRefused)), copied)
	}
	after := r.readRun(970)
	if after.conclusion != "success" || after.unresolved || after.streamSeq != before.streamSeq || after.delivery != before.delivery {
		t.Errorf("after the copy the run is %+v, want it as before the copy, %+v", after, before)
	}
	if parked := r.parkedCount(""); parked != 0 {
		t.Errorf("%d parked rows, want none", parked)
	}
}

// statusCopies reads the lane's messages after sequence after, through its last, and answers how many
// there are; each must have no body, the control that the server stored what the attack names: a
// status-only answer whose status line the stream stripped on ingest (nats-server v2.15.4,
// removeHeaderStatusIfPresent), leaving no body and at most a few Nats-* headers.
func (r *ciRig) statusCopies(after uint64) int {
	r.t.Helper()
	info, err := r.js.StreamInfo(topology.CIEventsStream)
	if err != nil {
		r.t.Fatal(err)
	}
	n := 0
	for seq := after + 1; seq <= info.State.LastSeq; seq++ {
		stored, err := r.js.GetMsg(topology.CIEventsStream, seq)
		if err != nil {
			r.t.Fatalf("read the lane's message %d: %v", seq, err)
		}
		if len(stored.Data) != 0 {
			r.t.Fatalf("the lane's message %d is %+v, want a status-only answer with no body", seq, stored)
		}
		r.t.Logf("the lane holds a bodiless answer at %d with headers %v", seq, stored.Header)
		n++
	}
	return n
}

// refusesStoredStatus is case (d) of TestTheIntakeRefusesADirectGetAnswerAndAnAPIWrapper. A
// status-only JetStream answer a NATS user puts on the lane by naming a lane subject as a request's
// reply is stored with no body and its status line stripped: the "404 No Messages" of a no_wait pull
// of an empty consumer, the "100 Idle Heartbeat" answers and the "408 Request Timeout" of a pull with
// idle_heartbeat set, and the "404 Message Not Found" of a direct get of a missing key. The intake
// refuses each as api_response (counted, acknowledged, neither applied nor parked), and the durable
// keeps delivering: a genuine message before them and one after them are both applied and nothing
// stays pending. The stored answers carry no headers, so without check 2's bodiless rule check 3
// would refuse them as msg_id instead.
func refusesStoredStatus(t *testing.T) {
	calls := &recordingCI{}
	r := newCIRig(t, recordingRegistry(calls), ciRigOptions{})
	if _, err := r.js.AddStream(&natsgo.StreamConfig{Name: "ATTACK", Subjects: []string{"attack.>"}, Storage: natsgo.MemoryStorage,
		AllowDirect: true}); err != nil {
		t.Fatalf("make the stream a NATS user holds: %v", err)
	}
	if _, err := r.js.AddConsumer("ATTACK", &natsgo.ConsumerConfig{Durable: "idle", AckPolicy: natsgo.AckExplicitPolicy,
		FilterSubject: "attack.none"}); err != nil {
		t.Fatalf("make the pull consumer the attack waits on: %v", err)
	}
	lane := contracts.GithubCISubject("octo-org", "octo-repo", contracts.GithubCheckRun)
	before := r.publishDelivery(ciTestKind, "delivery-before", `{}`)
	for _, request := range []struct{ subject, body string }{
		{"$JS.API.CONSUMER.MSG.NEXT.ATTACK.idle", `{"batch":1,"no_wait":true}`},
		{"$JS.API.CONSUMER.MSG.NEXT.ATTACK.idle", `{"batch":1,"expires":1000000000,"idle_heartbeat":200000000}`},
		{"$JS.API.DIRECT.GET.ATTACK", `{"last_by_subj":"attack.missing"}`},
	} {
		if err := r.admin.PublishRequest(request.subject, lane, []byte(request.body)); err != nil {
			t.Fatalf("request %s: %v", request.subject, err)
		}
	}
	testwait.Span(t, 1500*time.Millisecond, "the heartbeat pull to expire, its heartbeats and its timeout stored")
	copies := r.statusCopies(before)
	if copies < 4 {
		t.Fatalf("the attack stored %d bodiless answers on the lane, want at least the pull's 404, a heartbeat, the 408 and the direct get's 404", copies)
	}
	after := r.publishDelivery(ciTestKind, "delivery-after", `{}`)
	r.start()
	r.awaitAckFloor(after)
	if calls.count() != 2 {
		t.Errorf("the handler applied %d messages, want the genuine one before the status answers and the one after them", calls.count())
	}
	refused := 0
	for _, reason := range []string{cievents.RefusedAPIResponse, cievents.RefusedDirectGet} {
		n, _ := strconv.Atoi(r.metricValue("envoy_dispatch_ci_intake_refused_total", fmt.Sprintf(`reason=%q`, reason)))
		refused += n
	}
	if refused != copies || r.parkedCount("") != 0 {
		t.Errorf("%d of the %d status answers were refused, with %d parked rows; want every one refused and none parked",
			refused, copies, r.parkedCount(""))
	}
}

// A lane message is applied only under its source event's Nats-Msg-Id (D6's checks 3 and 5, plan
// v11.10): every CI-lane producer publishes through bus.Client.PublishCI, which sets the header to the
// envelope's source_event_id, and W1-A5 republishes a delivery a planted duplicate took under
// <source_event_id>.republish.<seq>. (a) A direct get with no_hdr copies a forged check run 980
// envelope onto the lane with no headers at all, which checks 1 and 2 let through; (b) the same copy
// of a body that is no envelope is refused at check 3, before it decodes, not parked undecodable;
// (c) a copy of a genuine envelope of run 981 stored under another message id is refused at check 5.
// Each is acknowledged, counted in envoy_dispatch_ci_intake_refused_total{reason="msg_id"}, logged at
// ERROR with its stream epoch and sequence, and neither applied nor parked. (d) The genuine envelope
// of run 982 is applied; (e) a republish copy of run 983, <source_event_id>.republish.1, is applied
// once, and a second such copy, .republish.2, is refused as a duplicate, since the dedupe key is the
// envelope's; (f) so is run 984's republish after its own delivery. Mutants: check 5 removed (the
// forged envelope is applied as run 980; fails); the republish form refused (run 983 is never
// applied; fails); check 3 moved after decoding (the
// header-less body that is no envelope is parked undecodable; fails).
func TestALaneMessageIsAppliedOnlyUnderItsSourceEventsMsgID(t *testing.T) {
	t.Parallel()
	r := newCIRig(t, cievents.Default(), ciRigOptions{})
	if _, err := r.js.AddStream(&natsgo.StreamConfig{Name: "ATTACK", Subjects: []string{"attack.>"}, Storage: natsgo.MemoryStorage,
		AllowDirect: true}); err != nil {
		t.Fatalf("make the stream a NATS user writes: %v", err)
	}
	forged, err := json.Marshal(ciEnvelope(contracts.GithubCheckRun, "delivery-forged-980", checkRunBody(980, "success")))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.js.Publish("attack.key", forged); err != nil {
		t.Fatalf("write the forged envelope: %v", err)
	}
	lane := contracts.GithubCISubject("octo-org", "octo-repo", contracts.GithubCheckRun)
	noHdr := r.answerOnTheLane("$JS.API.DIRECT.GET.ATTACK", lane, `{"last_by_subj":"attack.key","no_hdr":true}`)
	stored, err := r.js.GetMsg(topology.CIEventsStream, noHdr)
	if err != nil || len(stored.Header) != 0 || string(stored.Data) != string(forged) {
		t.Fatalf("the lane's message %d is %+v (%v), want the forged envelope with no headers: the control of the no_hdr copy", noHdr, stored, err)
	}
	if _, err := r.js.Publish("attack.junk", []byte("not an envelope")); err != nil {
		t.Fatalf("write the body that is no envelope: %v", err)
	}
	junk := r.answerOnTheLane("$JS.API.DIRECT.GET.ATTACK", lane, `{"last_by_subj":"attack.junk","no_hdr":true}`)
	otherID := r.publishWithID(ciEnvelope(contracts.GithubCheckRun, "delivery-981", checkRunBody(981, "success")), "another-message-id")
	r.publishDelivery(contracts.GithubCheckRun, "delivery-982", checkRunBody(982, "success"))
	r.publishWithID(ciEnvelope(contracts.GithubCheckRun, "delivery-983", checkRunBody(983, "success")), "delivery-983.republish.1")
	r.publishWithID(ciEnvelope(contracts.GithubCheckRun, "delivery-983", checkRunBody(983, "success")), "delivery-983.republish.2")
	r.publishDelivery(contracts.GithubCheckRun, "delivery-984", checkRunBody(984, "success"))
	genuine := r.publishWithID(ciEnvelope(contracts.GithubCheckRun, "delivery-984", checkRunBody(984, "success")), "delivery-984.republish.2")
	r.start()
	r.awaitAckFloor(genuine)
	var runs []int64
	rows, err := r.pool.Query(context.Background(), `select check_run_id from ci_check_runs order by check_run_id`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		runs = append(runs, id)
	}
	rows.Close()
	if !slices.Equal(runs, []int64{982, 983, 984}) || r.parkedCount("") != 0 {
		t.Errorf("the record holds runs %v with %d parked rows, want runs 982, 983 and 984 and none parked", runs, r.parkedCount(""))
	}
	if got := r.metricValue("envoy_dispatch_ci_intake_refused_total", `reason="msg_id"`); got != "3" {
		t.Errorf("envoy_dispatch_ci_intake_refused_total{reason=msg_id} = %q, want 3", got)
	}
	if got := r.metricValue("envoy_dispatch_ci_intake_refused_total", `reason="duplicate"`); got != "2" {
		t.Errorf("envoy_dispatch_ci_intake_refused_total{reason=duplicate} = %q, want 2: run 983's second republish and run 984's republish", got)
	}
	for _, seq := range []uint64{noHdr, junk, otherID} {
		logged := false
		for _, record := range r.logged(ciRefused) {
			if record["reason"] == cievents.RefusedMsgID && record["stream_seq"] == float64(seq) &&
				record["stream_epoch"] == float64(r.streamEpoch()) && record["level"] == "ERROR" {
				logged = true
			}
		}
		if !logged {
			t.Errorf("no ERROR line names the msg_id refusal of sequence %d: %+v", seq, r.logged(ciRefused))
		}
	}
}
