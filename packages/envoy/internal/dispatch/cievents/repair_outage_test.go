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
	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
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
	hold   *testnats.ReplyHold
	client *bus.Client
	js     natsgo.JetStreamContext
	github *readerRig
	step   *RepairStep
	logs   *bytes.Buffer
	pause  atomic.Pointer[outagePause]
	paused chan struct{}
	resume chan struct{}
}

// outagePause holds the first `of` requests whose method and path start with `at` until resume
// closes; paused closes when the last of them arrives.
type outagePause struct {
	at      string
	of      int32
	arrived atomic.Int32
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
	// The repair's permit admits a read only on a count the client's Counter keeps, as in Dispatch.
	r.github = newReaderRig(t, r.answer, githubapp.WithRateCounter(githubrate.NewCounter()))
	r.step = NewRepairStep(pool, &lanerepair.Publisher{Bus: r.client, GitHub: r.github.client, Readers: Readers(), RawStream: cievidence.CopiesStream},
		slog.New(slog.NewJSONHandler(r.logs, nil)))
	return r
}

func (r *outageRig) answer(w http.ResponseWriter, request *http.Request) {
	at := request.Method + " " + request.URL.Path
	if pause := r.pause.Load(); pause != nil && strings.HasPrefix(at, pause.at) {
		if n := pause.arrived.Add(1); n <= pause.of {
			if n == pause.of {
				close(r.paused)
			}
			<-r.resume
		}
	}
	id, object := strings.CutPrefix(at, "GET "+readsObject)
	switch {
	case at == "GET /repos/octo-org/octo-repo/installation":
		fmt.Fprint(w, `{"id":1,"app_slug":"cievents","permissions":{"checks":"read","metadata":"read"}}`)
	case at == mintToken:
		w.WriteHeader(http.StatusCreated)
		fmt.Fprintf(w, `{"token":"ghs_cievents","expires_at":%q,"permissions":{"checks":"read","metadata":"read"}}`,
			time.Now().Add(time.Hour).UTC().Format(time.RFC3339))
	case at == "GET /rate_limit":
		// The pass reads the installation's GitHub counts once, before its first read (repairPass.quota).
		reset := time.Now().Add(time.Hour).Unix()
		fmt.Fprintf(w, `{"resources":{"core":{"limit":15000,"used":1,"remaining":14999,"reset":%d},`+
			`"graphql":{"limit":5000,"used":0,"remaining":5000,"reset":%d}}}`, reset, reset)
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

// A repair pass whose NATS connection is down ends with the loss at once, as it runs under the
// delivery-reconcile lease: its NATS calls do not wait for the connection, and its reads end at the
// first one that lost it. The next pass, on a connection that is back, repairs the range, and reads
// each lost object once in all. Two objects more than a pass reads at once are lost.
//   - The connection is down before the pass: the pass reads nothing from GitHub.
//   - The connection goes down while the pass mints the installation's token, before the read of the
//     first object's boundary: the pass reads nothing from GitHub.
//   - The connection goes down while GitHub answers the reads in flight: the pass stores the answers
//     it cannot publish and starts no other read, and the next pass publishes the stored answers,
//     reads the other objects, and does not read an object again.
//
// The control: a pass whose NATS calls wait for the connection does not end while it is down; one
// whose reads go on after a read lost the connection does not end with the loss it names.
func TestALossPassWhoseConnectionIsDownEndsWithTheLossAndTheNextPassRepairsTheRange(t *testing.T) {
	t.Parallel()
	var lost []int64
	for id := range int64(CIRepairReadWorkers + 2) {
		lost = append(lost, 91+id)
	}
	for _, row := range []struct {
		name, pauseAt string
		pauseFor      int32
	}{
		{name: "down before the pass"},
		{name: "down before the read of the first object's boundary", pauseAt: mintToken, pauseFor: 1},
		{name: "down before the publish of the answers in flight", pauseAt: "GET " + readsObject, pauseFor: CIRepairReadWorkers},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newOutageRig(t, lost...)
			if row.pauseAt == "" {
				r.cut(t)
			} else {
				r.pause.Store(&outagePause{at: row.pauseAt, of: row.pauseFor})
			}
			ended := make(chan struct{})
			go func() {
				defer close(ended)
				r.step.Run(t.Context(), time.Now().Add(time.Hour))
			}()
			if row.pauseAt != "" {
				testwait.Receive(t, fmt.Sprintf("the pass to send %d requests %s", row.pauseFor, row.pauseAt), r.paused)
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
			reads, published := r.reads(t), r.published(t)
			inFlight := 0
			if row.pauseAt == "GET "+readsObject {
				inFlight = int(row.pauseFor)
			}
			slices.Sort(reads)
			if len(published) != 0 || len(reads) != inFlight || len(slices.Compact(slices.Clone(reads))) != len(reads) {
				t.Fatalf("the pass whose connection was down read %v from GitHub and published %v, want nothing published"+
					" and %d distinct objects read, the reads in flight when the connection was lost", reads, published, inFlight)
			}

			r.hold.Restore()
			testwait.Until(t, "the step's client to reconnect", func() (string, bool) {
				return r.client.Connection().Status().String(), r.client.Connection().IsConnected()
			})
			r.step.Run(t.Context(), time.Now().Add(time.Hour))
			reads, published = r.reads(t), r.published(t)
			slices.Sort(reads)
			slices.Sort(published)
			if !slices.Equal(reads, lost) || !slices.Equal(published, lost) {
				t.Fatalf("over that pass and the next one, on a connection that was back, the step read %v from GitHub and published %v, want each of %v read once and one answer for each; GitHub was asked %v:\n%s",
					reads, published, lost, r.github.requests(), r.logs)
			}
		})
	}
}
