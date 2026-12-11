package held_test

import (
	"bytes"
	"context"
	"encoding/gob"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/intake/delivery"
	"github.com/sjawhar/envoy/internal/intake/held"
	"github.com/sjawhar/envoy/internal/intake/intaketest"
	"github.com/sjawhar/envoy/internal/intake/lease"
	"github.com/sjawhar/envoy/internal/metrics"
)

const comparisonBytesPerRecord = 32

// Every count/shape uses a fresh component process. The identical-population
// baseline has warmed leader/client state but no held store, index or timer.
// Servers, stored bodies and dataset generation all live outside that process.
func TestTheCompactHeldIndexPreservesSchedulingAndFences(t *testing.T) {
	server := startHeldServer(t)
	var minimal [2]calibrationRead
	for _, shape := range []string{"minimal", "inline", "object", "long-sender"} {
		var reads [2]calibrationRead
		for i, count := range []int{1024, 2048} {
			fill := server.control(t, proofCommand{Operation: "fill", Shape: shape, Count: count})
			if fill.Count != count {
				t.Fatalf("external fill: %d records, want %d", fill.Count, count)
			}
			reads[i] = runCalibration(t, server.URL, shape, count, "measure")
			r := reads[i]
			if r.Count != count || r.ServerPID != server.PID || r.PID == server.PID {
				t.Fatalf("not an isolated measurement of the actual population: %+v", r)
			}
			assertRetainedCalibration(t, r)
			// Check each decode's corresponding bound, not only a largest
			// measurement against a possibly different sample's largest bound.
			if r.RefreshExcess > 0 || r.Peak > r.RefreshBound {
				t.Errorf("%s at %d: paused refresh peak %d B, maximum derived %d B, worst corresponding-bound excess %d B", shape, count, r.Peak, r.RefreshBound, r.RefreshExcess)
			}
			if r.TransientExcess > 0 || r.TransientBaseline > r.TransientBound {
				t.Errorf("%s at %d: no-held page/decode peak %d B, maximum derived %d B, worst corresponding-bound excess %d B", shape, count, r.TransientBaseline, r.TransientBound, r.TransientExcess)
			}
			if r.IndexExcess > 0 || r.IndexPeak > r.IndexPeakBound {
				t.Errorf("%s at %d: paused refresh less same-population no-held decode peak retains %d B, single-index/growth bound %d B, worst corresponding-bound excess %d B", shape, count, r.IndexPeak, r.IndexPeakBound, r.IndexExcess)
			}
			if r.Decodes != count {
				t.Errorf("%s at %d: paused after %d decodes, want every one of %d", shape, count, r.Decodes, count)
			}
			t.Logf("%s: %+v", shape, r)
		}
		delta := (reads[1].Derived - reads[0].Derived) - (reads[1].Retained - reads[0].Retained)
		if abs64(delta) > comparisonBytesPerRecord*int64(reads[1].Count-reads[0].Count) {
			t.Errorf("%s: derived and observed growth differ by %d B, beyond 32 B per added record", shape, delta)
		}
		if shape == "minimal" {
			minimal = reads
		} else {
			for i, r := range reads {
				if difference := abs64(r.Retained - minimal[i].Retained); difference > comparisonBytesPerRecord*int64(r.Count) {
					t.Errorf("%s versus minimal at equal population %d: retained difference %d B exceeds 32 B per record", shape, r.Count, difference)
				}
			}
		}
	}
	t.Run("all due, exact times, leader rereads and prepublication fences", func(t *testing.T) {
		server.control(t, proofCommand{Operation: "fill", Shape: "minimal", Count: 0})
		exerciseCompactScheduling(t, server)
	})
	t.Run("independent reads, admin walks and single-owner claims", func(t *testing.T) {
		exerciseIndependentHeldReads(t, server)
	})
}

func assertRetainedCalibration(t *testing.T, r calibrationRead) {
	t.Helper()
	if r.Retained > r.Derived || r.Derived-r.Retained > comparisonBytesPerRecord*int64(r.Count) {
		t.Errorf("%s at %d: total post-GC held state less identical-population no-held baseline = %d B; actual-layout sum %d B must cover it within 32 B per record; terms %+v", r.Shape, r.Count, r.Retained, r.Derived, r.Terms)
	}
}

func TestTheHeldIndexBoundsFailedScanChurn(t *testing.T) {
	server := startHeldServer(t)
	r := runCalibration(t, server.URL, "minimal", 1000, "churn")
	if len(r.Rounds) != 10 {
		t.Fatalf("churn measured %d rounds, want ten", len(r.Rounds))
	}
	for i, round := range r.Rounds {
		if round.Live != 0 || round.Written != 1000 || !round.Failed || !round.Recovered {
			t.Errorf("round %d did not exercise writes, peer removal, failed scan and durable recovery: %+v", i+1, round)
		}
		// One-sided only. Zero live records does not require an empty cache.
		// The permitted changes are THIS round, never lifetime writes.
		if round.Retained > round.Bound {
			t.Errorf("round %d: retained %d B, above actual-layout upper bound %d B at externally observed live=%d plus this round's 1000 changes", i+1, round.Retained, round.Bound, round.Live)
		}
		if round.Entries > round.Live+1000 {
			t.Errorf("round %d: %d retained entries exceed independently observed live=%d plus only this round's 1000 changes", i+1, round.Entries, round.Live)
		}
	}
	t.Logf("failed-scan churn: %+v", r)
}

func abs64(n int64) int64 {
	if n < 0 {
		return -n
	}
	return n
}

func runCalibration(t *testing.T, url, shape string, count int, role string) calibrationRead {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), heldCopy(t))
	cmd.Env = append(os.Environ(), heldHelperRole+"="+role, "ENVOY_HELD_TEST_URL="+url,
		"ENVOY_HELD_TEST_SHAPE="+shape, fmt.Sprintf("ENVOY_HELD_TEST_COUNT=%d", count))
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("isolated %s: %v\n%s", role, err, out)
	}
	var r calibrationRead
	if err := json.Unmarshal(out, &r); err != nil {
		t.Fatalf("isolated %s answer: %v\n%s", role, err, out)
	}
	return r
}

func proofClient(t *testing.T, url string) (*bus.Client, bus.KeyValue) {
	t.Helper()
	client, err := bus.Connect([]string{url}, bus.WithName(t.Name()), bus.WithStreamMessageReads(),
		bus.WithEnvironment(func(string) (string, bool) { return "", false }))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.Close)
	kv, err := bus.OpenKeyValue(t.Context(), client.Connection(), client.JS(), bus.IntakeHeldBucket)
	if err != nil {
		t.Fatal(err)
	}
	return client, kv
}

func exerciseCompactScheduling(t *testing.T, server *heldServer) {
	client, kv := proofClient(t, server.URL)
	base := time.Date(2500, 1, 1, 0, 0, 0, 0, time.UTC)
	clk := clocktest.New(base)
	store, err := held.Open(kv, clk)
	if err != nil {
		t.Fatal(err)
	}
	peer, err := held.Open(kv, clk)
	if err != nil {
		t.Fatal(err)
	}
	state, err := bus.OpenKeyValue(t.Context(), client.Connection(), client.JS(), bus.IntakeStateBucket)
	if err != nil {
		t.Fatal(err)
	}
	l, err := lease.New(lease.Config{State: state.Legacy(), Name: held.LeaseName, Holder: t.Name(), Term: held.LeaseTerm, Clock: clk})
	if err != nil {
		t.Fatal(err)
	}
	logger := slog.New(slog.NewJSONHandler(io.Discard, nil))
	// More than a pool on each route, all due together. Distinct nanoseconds
	// outside UnixNano's range must not collapse; include zero and year 1000.
	var expected [2][]string
	identities := make(map[string]delivery.Identity)
	for lane, route := range delivery.Routes() {
		for i := range 3 * held.ConcurrentTriesPerRoute {
			id := fmt.Sprintf("%s-all-due-%03d", route, i)
			due := base.Add(time.Duration(i) * time.Nanosecond)
			if i == 0 {
				due = time.Time{}
			}
			if i == 1 {
				due = time.Date(1000, 1, 1, 0, 0, 0, 1, time.UTC)
			}
			d := intaketest.Delivery(route, id, []byte("original"))
			identities[id] = intaketest.Identity(t, d.Route, d.SenderID, d.Digest)
			if _, err := store.Hold(t.Context(), d, "original reason \xff"); err != nil {
				t.Fatal(err)
			}
			if err := store.SetNextTry(t.Context(), identities[id], due); err != nil {
				t.Fatal(err)
			}
			expected[lane] = append(expected[lane], held.Key(identities[id]))
		}
	}
	clk.Set(base.Add(time.Second))
	var mu sync.Mutex
	var starts [2][]string
	var changed bool
	timer, err := held.NewTimer(held.TimerConfig{Store: store, Lease: l, Clock: clk, Logger: logger, Metrics: metrics.New(),
		Publish: func(ctx context.Context, d delivery.Delivery) error {
			mu.Lock()
			defer mu.Unlock()
			lane := 0
			if d.Route == delivery.Slack {
				lane = 1
			}
			identity := identities[d.SenderID]
			starts[lane] = append(starts[lane], held.Key(identity))
			wantBody := "original"
			if d.SenderID == "github-all-due-022" {
				wantBody = "leader successor"
			}
			if string(d.Body) != wantBody {
				return fmt.Errorf("publication did not reread the complete durable record: %q, want %q", d.Body, wantBody)
			}
			// Mutate AFTER the publication captured its revision. Neither an
			// old successful publication nor an old retry owns the successor.
			if d.SenderID == "github-all-due-000" {
				changed = true
				if err := peer.SetNextTry(ctx, identity, base.Add(time.Hour)); err != nil {
					return err
				}
				return nil
			}
			if d.SenderID == "slack-all-due-000" {
				if err := kv.Delete(held.Key(identity)); err != nil {
					return err
				}
				_, err := peer.Hold(ctx, intaketest.Delivery(d.Route, d.SenderID, []byte("successor")), "successor reason")
				if err != nil {
					return err
				}
			}
			return bus.ErrRefused
		}})
	if err != nil {
		t.Fatal(err)
	}
	// Then mutate without touching this store's index. Publication must see
	// the actual current record, not the value the complete scan decoded.
	if err := held.ProofRefresh(t.Context(), store); err != nil {
		t.Fatal(err)
	}
	const postponed = "github-all-due-023"
	if err := peer.SetNextTry(t.Context(), identities[postponed], base.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	const missing = "github-all-due-021"
	if err := kv.Delete(held.Key(identities[missing])); err != nil {
		t.Fatal(err)
	}
	const replaced = "github-all-due-022"
	entry, err := kv.GetFromLeader(t.Context(), held.Key(identities[replaced]))
	if err != nil {
		t.Fatal(err)
	}
	var replacement held.Record
	if err := gob.NewDecoder(bytes.NewReader(entry.Value())).Decode(&replacement); err != nil {
		t.Fatal(err)
	}
	successor := intaketest.Delivery(replacement.Delivery.Route, replacement.Delivery.SenderID, []byte("leader successor"))
	replacement.Delivery.Body, replacement.Delivery.Digest, replacement.Delivery.Size = successor.Body, successor.Digest, successor.Size
	replacement.Reason = "leader reason \xff"
	var encoded bytes.Buffer
	if err := gob.NewEncoder(&encoded).Encode(replacement); err != nil {
		t.Fatal(err)
	}
	if _, err := kv.Update(held.Key(identities[replaced]), encoded.Bytes(), entry.Revision()); err != nil {
		t.Fatal(err)
	}
	held.ProofMarkRefreshed(timer, clk.Now())
	report, err := timer.Pass(t.Context())
	// Two CAS conflicts are expected; every other due record must still run.
	if err == nil || !changed || report.Tried != 6*held.ConcurrentTriesPerRoute-2 {
		t.Fatalf("all-due pass: report %+v, changed %t, error %v", report, changed, err)
	}
	for lane := range expected {
		want := expected[lane]
		if lane == 0 {
			want = slices.DeleteFunc(slices.Clone(want), func(key string) bool {
				return key == held.Key(identities[postponed]) || key == held.Key(identities[missing])
			})
		}
		if !slices.Equal(starts[lane], want) {
			t.Errorf("route %d starts %v, want exact oldest-due order %v", lane, starts[lane], want)
		}
	}
	records, err := store.List(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(records) != 6*held.ConcurrentTriesPerRoute-1 {
		t.Fatalf("a CAS successor or a failing retry was lost: %d", len(records))
	}
	for _, r := range records {
		switch r.Delivery.SenderID {
		case "github-all-due-000", postponed:
			if !r.NextTry.Equal(base.Add(time.Hour)) || r.Tries != 0 {
				t.Errorf("postponed successor changed: %+v", r)
			}
		case "slack-all-due-000":
			if string(r.Delivery.Body) != "successor" || r.Reason != "successor reason" || r.Tries != 0 {
				t.Errorf("old retry overwrote successor: %+v", r)
			}
		case replaced:
			if string(r.Delivery.Body) != "leader successor" || r.Reason != "leader reason \xff" || r.Tries != 1 {
				t.Errorf("retry lost the reread successor: %+v", r)
			}
		default:
			if r.Tries != 1 || r.Reason != "original reason \xff" {
				t.Errorf("durable retry fields changed: %+v", r)
			}
		}
	}
}
