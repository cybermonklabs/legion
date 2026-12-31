package delivery

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

type dedicatedRepairRig struct{ *repairRig }

func newDedicatedRepairRig(t *testing.T) dedicatedRepairRig {
	t.Helper()
	r := dedicatedRepairRig{newRepairRigWithOptions(t, ciRigOptions{maxAge: 72 * time.Hour})}
	if err := envoybustest.ProvisionCIEvidence(r.js, 1); err != nil {
		t.Fatal(err)
	}
	r.publisher.RawStream = cievidence.CopiesStream
	return r
}

func (r dedicatedRepairRig) startDedicated() (stop func()) {
	r.t.Helper()
	return r.startDedicatedWith(shortCIIntakeWaits)
}

func (r dedicatedRepairRig) startDedicatedWith(tuning func() *ciIntakeTuning) (stop func()) {
	r.t.Helper()
	ctx, cancel := context.WithCancel(r.t.Context())
	ended, err := startDedicatedCIIntake(ctx, tuning, func(name string) (*envoybustest.Client, error) {
		return envoybustest.Connect([]string{r.url}, envoybustest.WithName(name))
	}, r.pool, storetest.RawLeases(r.t, r.pool), nil, CIWindow{})
	if err != nil {
		cancel()
		r.t.Fatal(err)
	}
	shutdown := func() {
		cancel()
		ended()
	}
	r.t.Cleanup(shutdown)
	return func() {
		shutdown()
		r.awaitNoPull(cievidence.CopiesStream, envoybustest.DispatchCIDurable)
		r.awaitNoPull(cievidence.ReceiptsStream, cievidence.ReceiptsDurable)
	}
}

func (r dedicatedRepairRig) awaitFloor(stream, durable string, seq uint64) {
	r.t.Helper()
	if !testwait.Holds(time.Minute, testwait.Poll, func() bool {
		info, err := r.js.ConsumerInfo(stream, durable)
		return err == nil && info.AckFloor.Stream >= seq
	}) {
		info, err := r.js.ConsumerInfo(stream, durable)
		r.t.Fatalf("%s.%s did not acknowledge %d: %+v, %v\n%s", stream, durable, seq, info, err, r.logs.String())
	}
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
	stream, err := r.js.StreamInfo(cievidence.CopiesStream)
	if err != nil {
		r.t.Fatal(err)
	}
	config := stream.Config
	config.MaxAge, config.Duplicates = time.Second, time.Second
	if _, err := r.js.UpdateStream(&config); err != nil {
		r.t.Fatal(err)
	}
	testwait.Eventually(r.t, "the real copy age limit to expire the unread prefix", func() bool {
		info, err := r.js.StreamInfo(cievidence.CopiesStream)
		return err == nil && info.State.FirstSeq > last && info.Created.Equal(stream.Created)
	})
}

func (r dedicatedRepairRig) runRepair() {
	r.clock.set(time.Now().UTC())
	r.step.Run(r.t.Context(), time.Now().Add(5*time.Second))
}

func (r dedicatedRepairRig) repairUntilRead() {
	r.t.Helper()
	if !testwait.Holds(time.Minute, testwait.Poll, func() bool {
		r.runRepair()
		return len(r.paths()) > 0
	}) {
		var receipts, ranges int
		err := r.pool.QueryRow(r.t.Context(), `select (select count(*) from ci_receipt_debts),
			(select count(*) from ci_loss_recovery)`).Scan(&receipts, &ranges)
		r.t.Fatalf("receipt-backed recovery read nothing: receipt rows=%d, loss ranges=%d, query=%v\n%s\n%s",
			receipts, ranges, err, r.logs.String(), r.stepLogs.String())
	}
}
