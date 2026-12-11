package held_test

import (
	"bytes"
	"context"
	"encoding/gob"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/intake/delivery"
	"github.com/sjawhar/envoy/internal/intake/held"
	"github.com/sjawhar/envoy/internal/intake/intaketest"
	"github.com/sjawhar/envoy/internal/intake/lease"
)

func exerciseWholeDuePopulation(t *testing.T, server *heldServer) {
	const count = 1024
	fill := server.control(t, proofCommand{Operation: "fill", Shape: "minimal", Count: count})
	if fill.Count != count {
		t.Fatalf("all-due fill: %d, want %d", fill.Count, count)
	}
	client, kv := proofClient(t, server.URL)
	clk := clocktest.New(time.Date(2500, 1, 1, 0, 0, 1, 0, time.UTC))
	store, err := held.Open(kv, clk)
	if err != nil {
		t.Fatal(err)
	}
	state, err := bus.OpenKeyValue(t.Context(), client.Connection(), client.JS(), bus.IntakeStateBucket)
	if err != nil {
		t.Fatal(err)
	}
	l, err := lease.New(lease.Config{State: state.Legacy(), Name: held.LeaseName + ".population", Holder: t.Name(), Term: held.LeaseTerm, Clock: clk})
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	next := [2]int{0, 1}
	timer, err := held.NewTimer(held.TimerConfig{Store: store, Lease: l, Clock: clk,
		Logger: slog.New(slog.NewJSONHandler(io.Discard, nil)),
		Publish: func(_ context.Context, d delivery.Delivery) error {
			mu.Lock()
			defer mu.Unlock()
			lane := 0
			if d.Route == delivery.Slack {
				lane = 1
			}
			i := next[lane]
			want := fmt.Sprintf("%08d-%04d-4000-8000-%012d", 0, i%10000, i)
			if d.SenderID != want {
				return fmt.Errorf("route %s materialized %q, want oldest due %q", d.Route, d.SenderID, want)
			}
			next[lane] += 2
			return nil
		}})
	if err != nil {
		t.Fatal(err)
	}
	report, err := timer.Pass(t.Context())
	if err != nil || report.Tried != count || report.Published != count || next != [2]int{count, count + 1} {
		t.Fatalf("whole all-due population: %+v, next %v, %v", report, next, err)
	}
	records, err := store.List(t.Context())
	if err != nil || len(records) != 0 {
		t.Fatalf("all-due population left %d records: %v", len(records), err)
	}
}

func exerciseAttemptIdentityValidation(t *testing.T, server *heldServer) {
	server.control(t, proofCommand{Operation: "fill", Shape: "minimal", Count: 0})
	client, kv := proofClient(t, server.URL)
	clk := clocktest.New(time.Now().UTC())
	store, err := held.Open(kv, clk)
	if err != nil {
		t.Fatal(err)
	}
	const sender = "identity-check"
	d := intaketest.Delivery(delivery.GitHub, sender, nil)
	identity := intaketest.Identity(t, d.Route, d.SenderID, d.Digest)
	if _, err := store.Hold(t.Context(), d, held.ReasonRefused); err != nil {
		t.Fatal(err)
	}
	if err := store.SetNextTry(t.Context(), identity, clk.Now()); err != nil {
		t.Fatal(err)
	}
	key := held.Key(identity)
	entry, err := kv.GetFromLeader(t.Context(), key)
	if err != nil {
		t.Fatal(err)
	}
	var r held.Record
	if err := gob.NewDecoder(bytes.NewReader(entry.Value())).Decode(&r); err != nil {
		t.Fatal(err)
	}
	r.Delivery.SenderID = "a different identity"
	var data bytes.Buffer
	if err := gob.NewEncoder(&data).Encode(r); err != nil {
		t.Fatal(err)
	}
	revision, err := kv.Update(key, data.Bytes(), entry.Revision())
	if err != nil {
		t.Fatal(err)
	}
	state, err := bus.OpenKeyValue(t.Context(), client.Connection(), client.JS(), bus.IntakeStateBucket)
	if err != nil {
		t.Fatal(err)
	}
	l, err := lease.New(lease.Config{State: state.Legacy(), Name: held.LeaseName + ".identity", Holder: t.Name(), Term: held.LeaseTerm, Clock: clk})
	if err != nil {
		t.Fatal(err)
	}
	published := false
	timer, err := held.NewTimer(held.TimerConfig{Store: store, Lease: l, Clock: clk,
		Logger:  slog.New(slog.NewJSONHandler(io.Discard, nil)),
		Publish: func(context.Context, delivery.Delivery) error { published = true; return nil }})
	if err != nil {
		t.Fatal(err)
	}
	// Skip a scan: the index still names the original identity. It is the
	// per-attempt reread, not refresh, that must refuse this replacement.
	held.ProofMarkRefreshed(timer, clk.Now())
	report, err := timer.Pass(t.Context())
	if err == nil || !strings.Contains(err.Error(), "record identity does not match") || published || report.Tried != 0 {
		t.Fatalf("mismatched attempt identity published=%t, report %+v, error %v", published, report, err)
	}
	after, err := kv.GetFromLeader(t.Context(), key)
	if err != nil || after.Revision() != revision {
		t.Fatalf("identity refusal changed the durable replacement: %v", err)
	}
}
