package processes

import (
	"context"
	"reflect"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestLiveReadsTheGraphProtocolAndEarlierRowsReadZero(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	ctx := context.Background()
	var id string
	if err := db.Pool.QueryRow(ctx, `insert into server_processes (instance, commit, dashboard_build, signing_keys) values (gen_random_uuid(), 'old', '', '{key}') returning instance::text`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	read := func(want int) {
		t.Helper()
		// Reflection keeps the tests-only red driver buildable on the incorporated main. The
		// failure is that Live's public record does not carry the protocol, not an undefined field.
		field := reflect.ValueOf(liveProcess(t, db, id)).FieldByName("GraphTransactionProtocol")
		if !field.IsValid() || field.Kind() != reflect.Int || int(field.Int()) != want {
			t.Fatalf("Live must read graph protocol %d (field=%v)", want, field)
		}
	}
	read(0)
	if _, err := db.Pool.Exec(ctx, `update server_processes set graph_transaction_protocol = 1 where instance = $1`, id); err != nil {
		t.Fatal(err)
	}
	read(1)
}

func TestALapsedEarlierProcessThatReturnsIsAnArrival(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := storetest.Open(t)
	registration := mustRegister(t, db, "graph-protocol-zero", "K0")
	registration.stop()
	<-registration.stopped
	arrival := func() int64 {
		t.Helper()
		var mark int64
		if err := db.Pool.QueryRow(ctx, `select arrival_id from graph_legacy_arrivals where kind = 'process' and id = $1`, registration.ID).Scan(&mark); err != nil {
			t.Fatal(err)
		}
		return mark
	}
	first := arrival()
	if refusal, err := registration.renew(ctx); refusal != nil || err != nil {
		t.Fatalf("plain heartbeat: refusal=%v error=%v", refusal, err)
	}
	if got := arrival(); got != first {
		t.Fatalf("plain heartbeat changed arrival %d to %d", first, got)
	}
	underRegistryLock(t, db, func(tx pgx.Tx) { lapse(t, tx, registration.ID) })
	if _, err := db.Pool.Exec(ctx, `update graph_head_state set phase = 'complete' where singleton`); err != nil {
		t.Fatal(err)
	}
	if refusal, err := registration.renew(ctx); refusal != nil || err != nil {
		t.Fatalf("lapsed heartbeat readmission: refusal=%v error=%v", refusal, err)
	}
	if got := arrival(); got <= first {
		t.Fatalf("readmission arrival=%d; want newer than %d", got, first)
	}
	var phase string
	if err := db.Pool.QueryRow(ctx, `select phase from graph_head_state where singleton`).Scan(&phase); err != nil || phase != "reconciling" {
		t.Fatalf("phase after arrival=%s: %v", phase, err)
	}
	underRegistryLock(t, db, func(tx pgx.Tx) { prunedRow(t, tx, registration.ID) })
	if refusal, err := registration.renew(ctx); refusal != nil || err != nil {
		t.Fatalf("pruned heartbeat readmission: refusal=%v error=%v", refusal, err)
	}
	if got := arrival(); got <= first {
		t.Fatalf("pruned readmission did not record arrival: %d", got)
	}
}
