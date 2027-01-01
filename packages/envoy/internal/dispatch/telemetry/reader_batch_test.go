package telemetry_test

import (
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry/telemetrytest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The shipped reader stores a backlog in few inserts when each insert takes longer than the reader
// takes to fill a batch, and it closes a batch of large messages long before the 500th of them.
func TestTheReaderStoresABacklogInFullBatches(t *testing.T) {
	const (
		backlog     = 2250
		mostInserts = 10
		large       = 16
		largeBytes  = 1_000_000
		mostBytes   = 9 << 20
	)
	store := migratedStoreNoReader(t)
	admin := store.Client(telemetrytest.Admin)
	store.CreateControlDatabase(t)
	for _, statement := range []string{
		"CREATE TABLE control.slow_inserts (slept UInt8) ENGINE = Null",
		"CREATE MATERIALIZED VIEW control.slow_inserts_mv TO control.slow_inserts DEFINER = CURRENT_USER SQL SECURITY DEFINER AS SELECT sleep(1.5) AS slept FROM events.bus",
	} {
		if err := admin.Exec(t.Context(), statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	dropSlow := func() {
		if err := admin.Exec(t.Context(), "DROP VIEW IF EXISTS control.slow_inserts_mv SYNC"); err != nil {
			t.Fatalf("end the slow inserts: %v", err)
		}
	}
	publish := func(name string, n, bytes int) {
		t.Helper()
		body := fmt.Appendf(nil, `{"batch":%q,"filler":%q}`, name, strings.Repeat("x", bytes))
		for range n {
			if _, err := store.JS.PublishAsync(noLossSubject, body); err != nil {
				t.Fatal(err)
			}
		}
		select {
		case <-store.JS.PublishAsyncComplete():
		case <-testwait.Context(t).Done():
			t.Fatalf("the stream did not store the %d messages of %q", n, name)
		}
	}
	stored := func(name string) (inserts, rows int) {
		t.Helper()
		answer := store.Query(t, telemetrytest.Admin, "SELECT uniqExact(written_at), count() FROM events.bus WHERE JSONExtractString(body, 'batch') = '"+name+"'")
		if _, err := fmt.Sscan(answer, &inserts, &rows); err != nil {
			t.Fatalf("the inserts and rows of %q: %q: %v", name, answer, err)
		}
		return inserts, rows
	}

	publish("backlog", backlog, 0)
	began := time.Now()
	store.StartReaderOn(t, telemetry.ReaderConfig)
	testwait.Until(t, "the reader to store the backlog", func() (string, bool) {
		inserts, rows := stored("backlog")
		if inserts > mostInserts {
			t.Fatalf("the reader stored %d of %d waiting messages in %d inserts of 1.5 s or more, want at most %d inserts for all of them", rows, backlog, inserts, mostInserts)
		}
		return strconv.Itoa(rows), rows == backlog
	})
	inserts, _ := stored("backlog")
	t.Logf("%d messages in %d inserts and %s", backlog, inserts, time.Since(began).Round(time.Millisecond))

	dropSlow()
	publish("large", large, largeBytes)
	testwait.Until(t, "the reader to store the large messages", func() (string, bool) {
		_, rows := stored("large")
		return strconv.Itoa(rows), rows == large
	})
	if most := count(t, store, "SELECT max(bytes) FROM (SELECT sum(length(body)) AS bytes FROM events.bus WHERE JSONExtractString(body, 'batch') = 'large' GROUP BY written_at)"); most > mostBytes {
		t.Errorf("one insert holds %d bytes of messages of %d bytes each, want at most %d", most, largeBytes, mostBytes)
	}
}
