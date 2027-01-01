package delivery

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/cievidence"
	"github.com/cybermonklabs/legion/packages/envoy/envoybus/envoybustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

type dedicatedRepairRig struct{ *repairRig }

func newDedicatedRepairRig(t *testing.T) dedicatedRepairRig {
	t.Helper()
	r := dedicatedRepairRig{newRepairRigWithOptions(t, ciRigOptions{})}
	if err := envoybustest.ProvisionCIEvidence(r.js, 1); err != nil {
		t.Fatal(err)
	}
	return r
}

func (r dedicatedRepairRig) startDedicated() (stop func()) {
	r.t.Helper()
	return r.startDedicatedWith(func() *ciIntakeTuning { return r.tuning })
}

func (r dedicatedRepairRig) startDedicatedWith(tuning func() *ciIntakeTuning) (stop func()) {
	r.t.Helper()
	ctx, cancel := context.WithCancel(r.t.Context())
	bound := metrics.New()
	ended, err := startDedicatedCIIntake(ctx, tuning, func(name string) (*envoybustest.Client, error) {
		return envoybustest.Connect([]string{r.url}, envoybustest.WithName(name))
	}, r.pool, storetest.RawLeases(r.t, r.pool), bound, CIWindow{})
	if err != nil {
		cancel()
		r.t.Fatal(err)
	}
	shutdown := func() {
		cancel()
		ended()
	}
	r.t.Cleanup(shutdown)
	testwait.Until(r.t, "the copy lane's bind, whose watch records a lost prefix", func() (string, bool) {
		text := strings.TrimSpace(string(bound.Text("envoy_dispatch_ci_intake_bound")))
		return text, strings.HasSuffix(text, "envoy_dispatch_ci_intake_bound 1")
	})
	return func() {
		shutdown()
		r.awaitNoPull(cievidence.CopiesStream, envoybustest.DispatchCIDurable)
		r.awaitNoPull(cievidence.ReceiptsStream, cievidence.ReceiptsDurable)
	}
}

func (r dedicatedRepairRig) awaitFloor(stream, durable string, seq uint64) {
	r.t.Helper()
	testwait.Until(r.t, fmt.Sprintf("%s.%s to acknowledge %d", stream, durable, seq), func() (string, bool) {
		info, err := r.js.ConsumerInfo(stream, durable)
		return fmt.Sprintf("%+v, %v\n%s", info, err, r.logs.String()), err == nil && info.AckFloor.Stream >= seq
	})
}

func (r dedicatedRepairRig) copyEpoch() int64 {
	r.t.Helper()
	stream, err := r.js.StreamInfo(cievidence.CopiesStream)
	if err != nil {
		r.t.Fatal(err)
	}
	return envoybustest.StreamEpoch(stream.Created)
}

func (r dedicatedRepairRig) expireCopies(last uint64) {
	r.t.Helper()
	r.expireStream(cievidence.CopiesStream, last)
}

func (r dedicatedRepairRig) expireStream(name string, last uint64) {
	r.t.Helper()
	stream, err := r.js.StreamInfo(name)
	if err != nil {
		r.t.Fatal(err)
	}
	config := stream.Config
	config.MaxAge, config.Duplicates = time.Second, time.Second
	if _, err := r.js.UpdateStream(&config); err != nil {
		r.t.Fatal(err)
	}
	testwait.Eventually(r.t, "the real age limit of "+name+" to expire the unread prefix", func() bool {
		info, err := r.js.StreamInfo(name)
		return err == nil && info.State.FirstSeq > last && info.Created.Equal(stream.Created)
	})
	if _, err := r.js.UpdateStream(&stream.Config); err != nil {
		r.t.Fatal(err)
	}
}

func (r dedicatedRepairRig) copyWithReceipt(kind, guid, body string) (seq uint64, receipt contracts.Envelope) {
	r.t.Helper()
	raw := ciEnvelope(kind, guid, body)
	if kind == contracts.GithubStatusKind {
		raw.Topic = ciCopySubjectOf(kind, "failure")
	}
	input := contracts.GithubEnvelopeInput{Event: kind, Delivery: guid, EventID: raw.EventID, TraceID: raw.TraceID}
	if err := json.Unmarshal([]byte(body), &input.Body); err != nil {
		r.t.Fatal(err)
	}
	seq = r.publish(raw)
	receipt, err := contracts.GitHubCIReceiptForCopy(input, seq, r.copyEpoch())
	if err != nil {
		r.t.Fatal(err)
	}
	return seq, contracts.GitHubCIReceiptForDispatch(raw, receipt)
}

func (r dedicatedRepairRig) publishReceipt(receipt contracts.Envelope) uint64 {
	r.t.Helper()
	return r.publishWithID(receipt, receipt.DedupeKey)
}

func (r dedicatedRepairRig) awaitReceipts(seq uint64) {
	r.t.Helper()
	r.awaitFloor(cievidence.ReceiptsStream, cievidence.ReceiptsDurable, seq)
	testwait.Until(r.t, fmt.Sprintf("the receipts position to reach %d", seq), func() (ciPosition, bool) {
		position, err := readCIPosition(context.Background(), r.pool, cievidence.ReceiptsDurable, false)
		if err != nil {
			r.t.Fatalf("read the receipts position: %v", err)
		}
		return position, position.lastAppliedSeq >= seq
	})
}

func (r dedicatedRepairRig) runRepair() {
	r.clock.set(time.Now().UTC())
	r.step.Run(r.t.Context(), time.Now().Add(5*time.Second))
}

func (r dedicatedRepairRig) repairUntilRead() {
	r.t.Helper()
	testwait.Until(r.t, "the receipt-backed recovery to read from GitHub", func() (string, bool) {
		r.runRepair()
		if len(r.paths()) > 0 {
			return "", true
		}
		var receipts, ranges int
		err := r.pool.QueryRow(r.t.Context(), `select (select count(*) from ci_receipt_debts),
			(select count(*) from ci_loss_recovery)`).Scan(&receipts, &ranges)
		return fmt.Sprintf("receipt rows=%d, loss ranges=%d, query=%v\n%s\n%s", receipts, ranges, err, r.logs.String(), r.stepLogs.String()), false
	})
}
