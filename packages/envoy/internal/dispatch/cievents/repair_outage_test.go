//envoyboundary:allow import github.com/sjawhar/envoy/internal/bus dispatch://INFRA-7349
package cievents

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/lanerepair"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	mintToken  = "POST /app/installations/1/access_tokens"
	readObject = "GET /repos/octo-org/octo-repo/check-runs/91"
)

type outageRig struct {
	hold    *testnats.ReplyHold
	client  *bus.Client
	js      natsgo.JetStreamContext
	step    *RepairStep
	logs    *bytes.Buffer
	reads   atomic.Int32
	pauseAt atomic.Pointer[string]
	paused  chan struct{}
	resume  chan struct{}
}

func newOutageRig(t *testing.T) *outageRig {
	t.Helper()
	ctx := t.Context()
	pool := storetest.Open(t).Pool
	_, url := testnats.Start(t)
	r := &outageRig{hold: testnats.StartReplyHold(t, url), logs: &bytes.Buffer{}, paused: make(chan struct{}), resume: make(chan struct{})}
	t.Cleanup(r.hold.Restore)
	js, err := testnats.Connect(t, url).JetStream()
	if err != nil {
		t.Fatal(err)
	}
	r.js = js
	if err := bustest.ProvisionCIEvidence(js, 1); err != nil {
		t.Fatal(err)
	}
	lane := bus.StreamConfig()
	lane.Replicas, lane.MaxBytes = 1, 1<<20
	if _, err := js.AddStream(&lane); err != nil {
		t.Fatal(err)
	}
	if _, err := js.AddConsumer(cievidence.ReceiptsStream, &natsgo.ConsumerConfig{
		Durable: cievidence.ReceiptsDurable, FilterSubject: cievidence.ReceiptsSubjects, AckPolicy: natsgo.AckExplicitPolicy,
	}); err != nil {
		t.Fatal(err)
	}
	r.client = bustest.Client(t, r.hold.URL(), bustest.Answered(t, bus.WithEnvironment(testnats.SeedOnly("")), bus.WithReconnectWait(10*time.Millisecond))...)
	for range 5 {
		if _, err := js.Publish(cievidence.CopiesSubjectPrefix+"octo-org.octo-repo.check_run.completed", []byte("copy")); err != nil {
			t.Fatal(err)
		}
	}
	if err := js.PurgeStream(cievidence.CopiesStream, &natsgo.StreamPurgeRequest{Sequence: 4}); err != nil {
		t.Fatal(err)
	}
	receipts, err := r.client.CIStreamInfo(ctx, cievidence.ReceiptsStream)
	if err != nil {
		t.Fatal(err)
	}
	copies, err := r.client.CIStreamInfo(ctx, cievidence.CopiesStream)
	if err != nil || copies.FirstSeq != 4 {
		t.Fatalf("the copy stream after its purge: %+v, %v; want first sequence 4", copies, err)
	}
	durable, err := r.client.CIConsumerInfoOn(ctx, cievidence.ReceiptsStream, cievidence.ReceiptsDurable)
	if err != nil {
		t.Fatal(err)
	}
	receipt := splitReceipt(t, 91, "lost-copy", copies.Epoch, 3, 1, receipts.Epoch)
	if applied := applyCommitted(t, pool, NewRegistry(), receipt)[0]; applied.Refused != "" || len(applied.Applied) != 1 {
		t.Fatalf("commit the lost copy's receipt: %+v", applied)
	}
	if _, err := pool.Exec(ctx, `insert into ci_event_positions
		(durable,worker,stream_epoch,last_applied_seq,last_applied_published_at,last_commit_at,consumer_created)
		values ($1,0,$2,1,now(),now(),0), ($3,0,$4,1,now(),now(),$5)`,
		bus.DispatchCICopiesPosition, copies.Epoch, cievidence.ReceiptsDurable, receipts.Epoch, durable.Created); err != nil {
		t.Fatal(err)
	}
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		_, err := CaptureCILoss(ctx, tx, bus.DispatchCIDurable, copies.Epoch, 1, receipts.Now, copies)
		return err
	}); err != nil {
		t.Fatalf("record the lost copies: %v", err)
	}
	app := newReaderRig(t, r.answer)
	r.step = NewRepairStep(pool, &lanerepair.Publisher{Bus: r.client, GitHub: app.client, Readers: Readers(), RawStream: cievidence.CopiesStream},
		slog.New(slog.NewJSONHandler(r.logs, nil)))
	return r
}

func (r *outageRig) answer(w http.ResponseWriter, request *http.Request) {
	at := request.Method + " " + request.URL.Path
	if at == readObject {
		r.reads.Add(1)
	}
	if pause := r.pauseAt.Load(); pause != nil && *pause == at && r.pauseAt.CompareAndSwap(pause, nil) {
		close(r.paused)
		<-r.resume
	}
	switch at {
	case "GET /repos/octo-org/octo-repo/installation":
		fmt.Fprint(w, `{"id":1,"app_slug":"cievents","permissions":{"checks":"read","metadata":"read"}}`)
	case mintToken:
		w.WriteHeader(http.StatusCreated)
		fmt.Fprintf(w, `{"token":"ghs_cievents","expires_at":%q,"permissions":{"checks":"read","metadata":"read"}}`,
			time.Now().Add(time.Hour).UTC().Format(time.RFC3339))
	case readObject:
		fmt.Fprintf(w, `{"id":91,"head_sha":%q,"status":"completed"}`, readerSHA)
	default:
		http.NotFound(w, request)
	}
}

func (r *outageRig) cut(t *testing.T) {
	t.Helper()
	r.hold.Cut()
	testwait.Until(t, "nats.go to read the step's connection down", func() (string, bool) {
		return r.client.Connection().Status().String(), !r.client.Connection().IsConnected()
	})
}

func (r *outageRig) answers(t *testing.T) []contracts.CIRepair {
	t.Helper()
	lane, err := r.js.StreamInfo(bus.Stream)
	if err != nil {
		t.Fatal(err)
	}
	var answers []contracts.CIRepair
	for seq := uint64(1); seq <= lane.State.LastSeq; seq++ {
		stored, err := r.js.GetMsg(bus.Stream, seq)
		if err != nil {
			t.Fatalf("read message %d of the CI lane: %v", seq, err)
		}
		var item contracts.Envelope
		if err := json.Unmarshal(stored.Data, &item); err != nil {
			t.Fatalf("decode message %d of the CI lane: %v", seq, err)
		}
		answer, err := contracts.DecodeCIRepair([]byte(item.Payload))
		if err != nil {
			t.Fatalf("decode the repair in message %d of the CI lane: %v", seq, err)
		}
		answers = append(answers, answer)
	}
	return answers
}

func TestALossPassWhoseConnectionIsDownEndsWithTheLossAndTheNextPassRepairsTheRange(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, pauseAt string
		reads         int32
	}{
		{name: "down before the pass", reads: 1},
		{name: "down before the read of the object's boundary", pauseAt: mintToken, reads: 1},
		{name: "down before the publish of GitHub's answer", pauseAt: readObject, reads: 2},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newOutageRig(t)
			if row.pauseAt == "" {
				r.cut(t)
			} else {
				r.pauseAt.Store(&row.pauseAt)
			}
			ended := make(chan struct{})
			go func() {
				defer close(ended)
				r.step.Run(t.Context(), time.Now().Add(time.Hour))
			}()
			if row.pauseAt != "" {
				testwait.Receive(t, "the pass to reach "+row.pauseAt, r.paused)
				r.cut(t)
				close(r.resume)
			}

			testwait.Receive(t, "the pass to end while its connection is down", ended)
			if r.client.Connection().IsConnected() {
				t.Fatal("the connection was back before the pass ended")
			}
			if logs := r.logs.String(); strings.Count(logs, "dispatch ci loss recovery: pass failed") != 1 || !strings.Contains(logs, bus.ErrRequestLostWithConnection.Error()) {
				t.Fatalf("the pass whose connection was down logged:\n%s\nwant one failed pass that names %q", logs, bus.ErrRequestLostWithConnection)
			}
			if answers := r.answers(t); len(answers) != 0 {
				t.Fatalf("the pass whose connection was down published %+v, want nothing", answers)
			}

			r.hold.Restore()
			testwait.Until(t, "the step's client to reconnect", func() (string, bool) {
				return r.client.Connection().Status().String(), r.client.Connection().IsConnected()
			})
			r.step.Run(t.Context(), time.Now().Add(time.Hour))
			answers := r.answers(t)
			if len(answers) != 1 || answers[0].ObjectID != 91 || r.reads.Load() != row.reads {
				t.Fatalf("after the pass once the connection was back the CI lane holds %+v and GitHub answered %d reads of the object, want one answer for object 91 and %d reads:\n%s",
					answers, r.reads.Load(), row.reads, r.logs)
			}
		})
	}
}
