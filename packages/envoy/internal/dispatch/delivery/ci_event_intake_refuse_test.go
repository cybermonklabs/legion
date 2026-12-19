package delivery

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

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
// its reply (D6, plan v11.4): a direct get's answer whose body is a valid CI envelope of check run
// 960 (refused for its Nats-Stream header), and a STREAM.MSG.GET wrapper of the same message
// (refused for its type). Each is acknowledged, leaves no record row and no parked row, moves
// envoy_dispatch_ci_intake_refused_total{reason}, and is logged at ERROR with its stream epoch and
// sequence; a genuine envelope of check run 961 beside them is applied. Mutants: the header check
// removed (the direct get's answer is applied as run 960; fails); the type check removed (the
// wrapper is parked undecodable; fails).
func TestTheIntakeRefusesADirectGetAnswerAndAnAPIWrapper(t *testing.T) {
	t.Parallel()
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
