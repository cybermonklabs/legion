package redeliver_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/redeliver"
	"github.com/sjawhar/envoy/internal/testnats"
)

func TestRedeliveryStateOpensWithThreeReplicas(t *testing.T) {
	t.Parallel()
	const copies = 3
	cluster := testnats.StartCluster(t, copies)
	conn := testnats.Connect(t, cluster.URL())
	t.Cleanup(conn.Close)
	js, err := conn.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := redeliver.OpenState(t.Context(), conn, js, copies); err != nil {
		t.Fatal(err)
	}
	testnats.AwaitStreamCopies(t, js, "KV_"+bus.WebhookRedeliveryBucket, copies)
}

var updateBucketGolden = flag.Bool("update", false, "rewrite testdata/bucket-golden.json from the bucket TestTheRedeliveryBucketKeepsItsFormat builds")

const bucketGolden = "testdata/bucket-golden.json"

const rewriteBucketGolden = "go -C packages/envoy test -count=1 -run '^TestTheRedeliveryBucketKeepsItsFormat$' ./internal/redeliver/ -args -update"

const (
	goldenOpenGUID      = "10000000-0000-4000-8000-000000000001"
	goldenBackoffGUID   = "20000000-0000-4000-8000-000000000002"
	goldenClaimedGUID   = "30000000-0000-4000-8000-000000000003"
	goldenDeliveredGUID = "40000000-0000-4000-8000-000000000004"
	goldenExpiredGUID   = "50000000-0000-4000-8000-000000000005"
	goldenUndoneGUID    = "60000000-0000-4000-8000-000000000006"
	goldenUnreadGUID    = "70000000-0000-4000-8000-000000000007"
	goldenSettledGUID   = "80000000-0000-4000-8000-000000000008"
)

const goldenHolder = "golden-holder"

var goldenStart = time.Date(2026, time.January, 15, 10, 0, 30, 0, time.UTC)

type goldenState struct {
	name  string
	guid  string
	holds []string
	lacks []string
}

var goldenStates = []goldenState{
	{name: "open and due", guid: goldenOpenGUID, holds: []string{"delivery", "awaiting", "pending", "seen"}, lacks: []string{"next_attempt_at", "in_flight", "delivered", "expired"}},
	{name: "in backoff", guid: goldenBackoffGUID, holds: []string{"delivery", "next_attempt_at", "pending", "seen"}, lacks: []string{"in_flight", "delivered", "expired"}},
	{name: "claimed", guid: goldenClaimedGUID, holds: []string{"delivery", "in_flight", "claimed_at", "pending", "seen"}, lacks: []string{"delivered", "expired"}},
	{name: "delivered", guid: goldenDeliveredGUID, holds: []string{"delivery", "delivered", "seen"}, lacks: []string{"pending", "in_flight", "expired", "settled_by"}},
	{name: "expired", guid: goldenExpiredGUID, holds: []string{"delivery", "expired", "expired_reason", "seen"}, lacks: []string{"pending", "in_flight", "delivered"}},
	{
		name: "first claim undone", guid: goldenUndoneGUID,
		holds: []string{"delivery", "pending", "first_delivered_at", "seen"},
		lacks: []string{"next_attempt_at", "last_attempt_at", "in_flight", "claimed_at", "delivered", "expired"},
	},
	{
		name: "awaiting its read-back", guid: goldenUnreadGUID,
		holds: []string{"delivery", "awaiting", "unanswered", "next_attempt_at", "pending", "seen"},
		lacks: []string{"in_flight", "delivered", "expired"},
	},
	{
		name: "settled by its event", guid: goldenSettledGUID,
		holds: []string{"delivery", "delivered", "settled_by", "seen"},
		lacks: []string{"pending", "in_flight", "expired"},
	},
}

func TestTheRedeliveryBucketKeepsItsFormat(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.clock.Set(goldenStart)
	h.webhook.SetRedeliver(func(attempt githubtest.Attempt) int {
		switch attempt.GUID {
		case goldenBackoffGUID:
			return http.StatusServiceUnavailable
		case goldenUnreadGUID, goldenSettledGUID:
			return 0
		}
		return http.StatusOK
	})

	h.fail(goldenOpenGUID, http.StatusServiceUnavailable, time.Minute)
	h.sweepAndDie(false)

	h.clock.Set(goldenStart.Add(10 * time.Second))
	h.fail(goldenUnreadGUID, http.StatusServiceUnavailable, time.Minute)
	expired := h.fail(goldenExpiredGUID, http.StatusServiceUnavailable, time.Minute)
	h.fail(goldenDeliveredGUID, http.StatusServiceUnavailable, time.Minute)
	h.fail(goldenBackoffGUID, http.StatusServiceUnavailable, time.Minute)
	h.fail(goldenSettledGUID, http.StatusServiceUnavailable, time.Minute)
	h.webhook.Refuse(expired.ID, http.StatusNotFound)
	requireGoldenOutcomes(t, "the sweep at 10:00:40", h.sweep(), map[string]redeliver.Outcome{
		goldenOpenGUID:      redeliver.ClaimedElsewhere,
		goldenBackoffGUID:   redeliver.Redelivered,
		goldenDeliveredGUID: redeliver.Redelivered,
		goldenExpiredGUID:   redeliver.Expired,
		goldenUnreadGUID:    redeliver.Redelivered,
		goldenSettledGUID:   redeliver.Redelivered,
	})
	if settled, err := redeliver.Settle(h.state, "", goldenSettledGUID, h.clock.Now(), slog.New(slog.NewTextHandler(h.logs, nil))); err != nil || !settled {
		t.Fatalf("the listener's settle of the redelivery at 10:00:40: settled %t, error %v; want it settled", settled, err)
	}

	h.clock.Set(goldenStart.Add(20 * time.Second))
	h.fail(goldenClaimedGUID, http.StatusServiceUnavailable, 5*time.Second)
	h.sweepAndDie(false)

	h.clock.Set(goldenStart.Add(30 * time.Second))
	report := h.sweep()
	requireGoldenOutcomes(t, "the sweep at 10:01:00", report, map[string]redeliver.Outcome{
		goldenOpenGUID:      redeliver.ClaimedElsewhere,
		goldenBackoffGUID:   redeliver.Waiting,
		goldenClaimedGUID:   redeliver.ClaimedElsewhere,
		goldenDeliveredGUID: redeliver.Closed,
		goldenSettledGUID:   redeliver.Closed,
		goldenExpiredGUID:   redeliver.Closed,
	})
	if !report.Complete {
		t.Fatalf("the sweep at 10:01:00 is not complete, so it wrote no cursor: %+v", report)
	}

	h.clock.Set(goldenStart.Add(claimDeadline + 10*time.Second))
	h.webhook.Limit(http.MethodPost, http.StatusTooManyRequests, http.Header{"Retry-After": {"60"}})
	requireGoldenOutcomes(t, "the sweep at 10:01:40", h.sweep(), map[string]redeliver.Outcome{
		goldenOpenGUID:    redeliver.RateLimited,
		goldenBackoffGUID: redeliver.Waiting,
		goldenClaimedGUID: redeliver.ClaimedElsewhere,
		goldenUnreadGUID:  redeliver.Waiting,
	})

	resumed := goldenStart.Add(claimDeadline + 70*time.Second)
	if held := h.hold(); !held.Until.Equal(resumed) {
		t.Fatalf("the sweep at 10:01:40 held every sweep until %s, want %s", held.Until.Format(time.RFC3339), resumed.Format(time.RFC3339))
	}
	h.clock.Set(resumed)
	undone := h.fail(goldenUndoneGUID, http.StatusServiceUnavailable, 5*time.Second)
	if slices.Contains(h.keys(), "guid."+goldenUndoneGUID) {
		t.Fatalf("the bucket holds a record of %s before discovery", goldenUndoneGUID)
	}
	before := len(h.requests())
	report = h.sweep()
	requireGoldenOutcomes(t, "the sweep at 10:02:40", report, map[string]redeliver.Outcome{
		goldenUndoneGUID: redeliver.RateLimited,
	})
	if got := h.requests()[before:]; !slices.Equal(got, []int64{undone.ID}) {
		t.Fatalf("the sweep at 10:02:40 requested %v, want only %d, the undone claim", got, undone.ID)
	}

	// A named hook records its own progress. Closed failures fill its listing without
	// changing the eight delivery records above or sending requests under another hook.
	const hook, filler = "backlog", "guid-closed-filler"
	if _, err := h.state.Put(redeliver.RecordKey(hook, filler), []byte(`{"attempts":1,"delivered":true}`)); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		h.clock.Advance(redeliver.Interval)
		now := h.clock.Now()
		for i := range 101 {
			h.deliverAt(filler, "check_suite", http.StatusServiceUnavailable, now.Add(-time.Minute+time.Duration(i)*time.Millisecond))
		}
		h.webhook.FailListingAfter(1, http.StatusBadGateway)
		sweeper := h.sweeper()
		sweeper.Hook = hook
		report, err := sweeper.Sweep(t.Context())
		var status *githubapp.StatusError
		if !errors.As(err, &status) || status.Status != http.StatusBadGateway || report.ListingRequests != 2 {
			t.Fatalf("the backlog sweep must stop at its second page: %+v, %v", report, err)
		}
	}

	holder := h.sweeper()
	holder.Holder = goldenHolder
	if held, err := holder.TakeLease(t.Context()); err != nil || !held {
		t.Fatalf("take the lease as %s: held %t, error %v", goldenHolder, held, err)
	}

	held := h.bucketValues()
	got := make(map[string]any, len(held))
	for key, value := range held {
		if key == "backlog.listing" {
			value = bytes.ReplaceAll(value, []byte(h.webhook.URL()), []byte("https://api.github.com"))
		}
		got[key] = goldenValue(value)
	}
	h.requireGoldenStates(got)
	if *updateBucketGolden {
		if t.Failed() {
			t.Fatalf("%s not written: the bucket does not hold each state the golden pins", bucketGolden)
		}
		var encoded bytes.Buffer
		encoder := json.NewEncoder(&encoded)
		encoder.SetEscapeHTML(false)
		encoder.SetIndent("", "  ")
		if err := encoder.Encode(got); err != nil {
			t.Fatalf("encode the bucket: %v", err)
		}
		if err := os.WriteFile(bucketGolden, encoded.Bytes(), 0o644); err != nil {
			t.Fatal(err)
		}
		t.Logf("wrote %s", bucketGolden)
		return
	}
	data, err := os.ReadFile(bucketGolden)
	if err != nil {
		t.Fatalf("read %s (%s writes it): %v", bucketGolden, rewriteBucketGolden, err)
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	var want map[string]any
	if err := decoder.Decode(&want); err != nil {
		t.Fatalf("decode %s: %v", bucketGolden, err)
	}
	diffs := bucketDiffs(want, got)
	for _, diff := range diffs {
		t.Error(diff)
	}
	if len(diffs) > 0 {
		t.Errorf("the bucket is not %s; for an intentional change update doc.go and rewrite the golden: %s", bucketGolden, rewriteBucketGolden)
	}
}

func requireGoldenOutcomes(t *testing.T, step string, report redeliver.Report, want map[string]redeliver.Outcome) {
	t.Helper()
	for _, state := range goldenStates {
		wanted, named := want[state.guid]
		if !named {
			continue
		}
		if got := outcome(report, state.guid); got != wanted {
			t.Fatalf("%s: the %s delivery's outcome is %q, want %q", step, state.name, got, wanted)
		}
	}
}

func (h *harness) bucketValues() map[string][]byte {
	h.t.Helper()
	held := map[string][]byte{}
	if _, err := kvwatch.ScanExistingKeys(context.Background(), h.state, jetstream.AllKeys, "redelivery state", kvwatch.ScanIdleTimeout, slog.Default(), func(entry kvwatch.Entry) error {
		held[entry.Key] = slices.Clone(entry.Value)
		return nil
	}); err != nil {
		h.t.Fatalf("read the state bucket: %v", err)
	}
	return held
}

func (h *harness) requireGoldenStates(got map[string]any) {
	h.t.Helper()
	listing, _ := got["backlog.listing"].(map[string]any)
	owed, _ := listing["owed"].([]any)
	if len(owed) != 2 || listing["older_first"] != true {
		h.t.Errorf("the backlog listing %s should hold two unfinished stretches and give the older one the next turn", shownGolden(listing))
	}
	named := map[string]bool{}
	for _, state := range goldenStates {
		key := "guid." + state.guid
		record, ok := got[key].(map[string]any)
		if !ok {
			h.t.Errorf("the %s record %s is %s, want a JSON object", state.name, key, shownGolden(got[key]))
			continue
		}
		for _, member := range state.holds {
			if _, held := record[member]; !held {
				h.t.Errorf("the %s record %s holds no member %s", state.name, key, member)
			}
		}
		for _, member := range state.lacks {
			if value, held := record[member]; held {
				h.t.Errorf("the %s record %s holds %s %s, which a record in that state lacks", state.name, key, member, shownGolden(value))
			}
		}
		delivery, _ := record["delivery"].(map[string]any)
		if delivery["guid"] != state.guid {
			h.t.Errorf("the %s record's delivery GUID is %v, want %s", state.name, delivery["guid"], state.guid)
		}
		value, names := record["pending"]
		if !names {
			continue
		}
		pending, _ := value.(string)
		if !strings.HasPrefix(pending, redeliver.PendingPrefix) {
			h.t.Errorf("the %s record %s names the index entry %s, want a key under %s", state.name, key, shownGolden(value), redeliver.PendingPrefix)
			continue
		}
		named[pending] = true
		if _, held := got[pending]; !held {
			h.t.Errorf("the bucket holds no index entry %s, which the %s record names", pending, state.name)
		}
	}
	for key := range got {
		if strings.HasPrefix(key, redeliver.PendingPrefix) && !named[key] {
			h.t.Errorf("the bucket holds the index entry %s, which no record names", key)
		}
	}
	cursor, held := got["cursor"]
	if !held {
		h.t.Errorf("the bucket holds no cursor")
	} else if object, _ := cursor.(map[string]any); object["indexed"] != true || object["measured"] != true {
		h.t.Errorf("the cursor %s is not marked indexed and measured", shownGolden(cursor))
	}
	hold, _ := got["hold"].(map[string]any)
	for _, member := range []string{"until", "strikes", "struck_at"} {
		if _, held := hold[member]; !held {
			h.t.Errorf("the hold %s holds no member %s", shownGolden(got["hold"]), member)
		}
	}
	lease, _ := got["lease"].(map[string]any)
	if _, until := lease["until"]; lease["holder"] != goldenHolder || !until {
		h.t.Errorf("the lease %s does not name its holder %s and when it lapses", shownGolden(got["lease"]), goldenHolder)
	}
}

func goldenValue(value []byte) any {
	if trimmed := bytes.TrimSpace(value); len(trimmed) > 0 && trimmed[0] == '{' && json.Valid(trimmed) {
		decoder := json.NewDecoder(bytes.NewReader(trimmed))
		decoder.UseNumber()
		var object map[string]any
		if err := decoder.Decode(&object); err == nil {
			return object
		}
	}
	return string(value)
}

func bucketDiffs(want, got map[string]any) []string {
	var diffs []string
	for _, key := range sortedUnion(want, got) {
		wanted, inWant := want[key]
		value, inGot := got[key]
		switch {
		case !inGot:
			diffs = append(diffs, fmt.Sprintf("key %s: the golden holds it, with %s; the bucket does not", key, shownGolden(wanted)))
		case !inWant:
			diffs = append(diffs, fmt.Sprintf("key %s: the bucket holds it, with %s; the golden does not", key, shownGolden(value)))
		default:
			diffs = append(diffs, valueDiffs(key, "$", wanted, value)...)
		}
	}
	return diffs
}

func valueDiffs(key, path string, want, got any) []string {
	switch wanted := want.(type) {
	case map[string]any:
		object, ok := got.(map[string]any)
		if !ok {
			break
		}
		var diffs []string
		for _, member := range sortedUnion(wanted, object) {
			at := path + "." + member
			wantedMember, inWant := wanted[member]
			gotMember, inGot := object[member]
			switch {
			case !inGot:
				diffs = append(diffs, fmt.Sprintf("key %s, member %s: the golden holds %s; the bucket holds no such member", key, at, shownGolden(wantedMember)))
			case !inWant:
				diffs = append(diffs, fmt.Sprintf("key %s, member %s: the bucket holds %s; the golden holds no such member", key, at, shownGolden(gotMember)))
			default:
				diffs = append(diffs, valueDiffs(key, at, wantedMember, gotMember)...)
			}
		}
		return diffs
	case []any:
		list, ok := got.([]any)
		if !ok || len(list) != len(wanted) {
			break
		}
		var diffs []string
		for i := range wanted {
			diffs = append(diffs, valueDiffs(key, fmt.Sprintf("%s[%d]", path, i), wanted[i], list[i])...)
		}
		return diffs
	default:
		if want == got {
			return nil
		}
	}
	where := "key " + key
	if path != "$" {
		where += ", member " + path
	}
	return []string{fmt.Sprintf("%s: the golden holds %s; the bucket holds %s", where, shownGolden(want), shownGolden(got))}
}

func sortedUnion[V any](a, b map[string]V) []string {
	keys := make([]string, 0, len(a)+len(b))
	for key := range a {
		keys = append(keys, key)
	}
	for key := range b {
		if _, inA := a[key]; !inA {
			keys = append(keys, key)
		}
	}
	slices.Sort(keys)
	return keys
}

func shownGolden(value any) string {
	encoded, err := json.Marshal(value)
	if err != nil {
		return fmt.Sprintf("%v", value)
	}
	return string(encoded)
}
