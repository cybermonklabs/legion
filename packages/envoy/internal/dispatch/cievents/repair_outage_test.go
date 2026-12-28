//envoyboundary:allow import github.com/sjawhar/envoy/internal/bus dispatch://INFRA-7349
package cievents

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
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
	mintToken   = "POST /app/installations/1/access_tokens"
	readsObject = "/repos/octo-org/octo-repo/check-runs/"
)

type outageRig struct {
	hold    *testnats.ReplyHold
	client  *bus.Client
	js      natsgo.JetStreamContext
	github  *readerRig
	step    *RepairStep
	logs    *bytes.Buffer
	pauseAt atomic.Pointer[string]
	paused  chan struct{}
	resume  chan struct{}
}

func newOutageRig(t *testing.T, lost ...int64) *outageRig {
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
	r.client = bustest.HeldClient(t, r.hold.URL(), bus.WithEnvironment(testnats.SeedOnly("")), bus.WithReconnectWait(10*time.Millisecond))
	for range len(lost) + 3 {
		if _, err := js.Publish(cievidence.CopiesSubjectPrefix+"octo-org.octo-repo.check_run.completed", []byte("copy")); err != nil {
			t.Fatal(err)
		}
	}
	retained := uint64(len(lost) + 2)
	if err := js.PurgeStream(cievidence.CopiesStream, &natsgo.StreamPurgeRequest{Sequence: retained}); err != nil {
		t.Fatal(err)
	}
	receipts, err := r.client.CIStreamInfo(ctx, cievidence.ReceiptsStream)
	if err != nil {
		t.Fatal(err)
	}
	copies, err := r.client.CIStreamInfo(ctx, cievidence.CopiesStream)
	if err != nil || copies.FirstSeq != retained {
		t.Fatalf("the copy stream after its purge: %+v, %v; want first sequence %d", copies, err, retained)
	}
	durable, err := r.client.CIConsumerInfoOn(ctx, cievidence.ReceiptsStream, cievidence.ReceiptsDurable)
	if err != nil {
		t.Fatal(err)
	}
	for i, id := range lost {
		receipt := splitReceipt(t, id, fmt.Sprintf("lost-copy-%d", id), copies.Epoch, uint64(i+2), uint64(i+1), receipts.Epoch)
		if applied := applyCommitted(t, pool, NewRegistry(), receipt)[0]; applied.Refused != "" || len(applied.Applied) != 1 {
			t.Fatalf("commit the receipt of lost object %d: %+v", id, applied)
		}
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
	r.github = newReaderRig(t, r.answer)
	r.step = NewRepairStep(pool, &lanerepair.Publisher{Bus: r.client, GitHub: r.github.client, Readers: Readers(), RawStream: cievidence.CopiesStream},
		slog.New(slog.NewJSONHandler(r.logs, nil)))
	return r
}

func (r *outageRig) answer(w http.ResponseWriter, request *http.Request) {
	at := request.Method + " " + request.URL.Path
	if pause := r.pauseAt.Load(); pause != nil && *pause == at && r.pauseAt.CompareAndSwap(pause, nil) {
		close(r.paused)
		<-r.resume
	}
	id, object := strings.CutPrefix(at, "GET "+readsObject)
	switch {
	case at == "GET /repos/octo-org/octo-repo/installation":
		fmt.Fprint(w, `{"id":1,"app_slug":"cievents","permissions":{"checks":"read","metadata":"read"}}`)
	case at == mintToken:
		w.WriteHeader(http.StatusCreated)
		fmt.Fprintf(w, `{"token":"ghs_cievents","expires_at":%q,"permissions":{"checks":"read","metadata":"read"}}`,
			time.Now().Add(time.Hour).UTC().Format(time.RFC3339))
	case object:
		fmt.Fprintf(w, `{"id":%s,"head_sha":%q,"status":"completed"}`, id, readerSHA)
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

func (r *outageRig) reads(t *testing.T) []int64 {
	t.Helper()
	var ids []int64
	for _, request := range r.github.requests() {
		if object, found := strings.CutPrefix(request.path, readsObject); found {
			id, err := strconv.ParseInt(object, 10, 64)
			if err != nil {
				t.Fatalf("GitHub was asked for the check run %q: %v", object, err)
			}
			ids = append(ids, id)
		}
	}
	return ids
}

func (r *outageRig) published(t *testing.T) []int64 {
	t.Helper()
	lane, err := r.js.StreamInfo(bus.Stream)
	if err != nil {
		t.Fatal(err)
	}
	var ids []int64
	for seq := max(lane.State.FirstSeq, 1); seq <= lane.State.LastSeq; seq++ {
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
		ids = append(ids, answer.ObjectID)
	}
	return ids
}

func TestALossPassWhoseConnectionIsDownEndsWithTheLossAndTheNextPassRepairsTheRange(t *testing.T) {
	t.Parallel()
	lost := []int64{91, 92, 93}
	for _, row := range []struct {
		name, pauseAt string
		first, both   []int64
	}{
		{name: "down before the pass", both: lost},
		{name: "down before the read of the first object's boundary", pauseAt: mintToken, both: lost},
		{name: "down before the publish of the first answer", pauseAt: "GET " + readsObject + "91", first: []int64{91}, both: []int64{91, 91, 92, 93}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newOutageRig(t, lost...)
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
			if reads, published := r.reads(t), r.published(t); !slices.Equal(reads, row.first) || len(published) != 0 {
				t.Fatalf("the pass whose connection was down read %v from GitHub and published %v, want the reads %v and nothing published", reads, published, row.first)
			}

			r.hold.Restore()
			testwait.Until(t, "the step's client to reconnect", func() (string, bool) {
				return r.client.Connection().Status().String(), r.client.Connection().IsConnected()
			})
			r.step.Run(t.Context(), time.Now().Add(time.Hour))
			if reads, published := r.reads(t), r.published(t); !slices.Equal(reads, row.both) || !slices.Equal(published, lost) {
				t.Fatalf("over that pass and the next one, on a connection that was back, the step read %v from GitHub and published %v, want the reads %v and one answer for each of %v:\n%s",
					reads, published, row.both, lost, r.logs)
			}
		})
	}
}

func TestALossPassWhosePublishAFullStreamRefusesKeepsItsClaimAndReadsGitHubOnce(t *testing.T) {
	t.Parallel()
	r := newOutageRig(t, 91)
	lane, err := r.js.StreamInfo(bus.Stream)
	if err != nil {
		t.Fatal(err)
	}
	full := lane.Config
	full.MaxMsgs, full.Discard = 1, natsgo.DiscardNew
	if _, err := r.js.UpdateStream(&full); err != nil {
		t.Fatalf("bound the CI lane to one message: %v", err)
	}
	if _, err := r.js.Publish(contracts.GithubSubject("octo-org", "octo-repo", "ci.check_run.completed"), []byte("{}")); err != nil {
		t.Fatalf("fill the CI lane: %v", err)
	}
	r.step.Run(t.Context(), time.Now().Add(time.Hour))
	if reads, logs := r.reads(t), r.logs.String(); !slices.Equal(reads, []int64{91}) || strings.Count(logs, "receipt remains unread") != 1 || strings.Contains(logs, bus.ErrRequestLostWithConnection.Error()) {
		t.Fatalf("the pass whose publish the full stream refused read %v from GitHub and logged:\n%s\nwant one read of 91 and one receipt that remains unread, on a connection that held", reads, logs)
	}

	if err := r.js.PurgeStream(bus.Stream); err != nil {
		t.Fatalf("empty the CI lane: %v", err)
	}
	r.logs.Reset()
	r.step.Run(t.Context(), time.Now().Add(time.Hour))
	if logs := r.logs.String(); strings.Count(logs, "dispatch ci loss recovery: scan") != 1 || !strings.Contains(logs, `"scanned":0`) {
		t.Fatalf("the pass once the stream had room logged:\n%s\nwant one scan of the lost range that found no unclaimed receipt", logs)
	}
	if reads, published := r.reads(t), r.published(t); !slices.Equal(reads, []int64{91}) || len(published) != 0 {
		t.Fatalf("after the pass once the stream had room the step had read %v from GitHub and published %v, want the claim kept: one read of 91 and no answer", reads, published)
	}
}
