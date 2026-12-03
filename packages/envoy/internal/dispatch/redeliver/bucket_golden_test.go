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

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/githubapptest"
	"github.com/sjawhar/envoy/internal/dispatch/redeliver"
	"github.com/sjawhar/envoy/internal/kvwatch"
)

var updateBucketGolden = flag.Bool("update", false, "rewrite testdata/bucket-golden.json from the bucket TestTheRedeliveryBucketKeepsItsFormat builds")

// bucketGolden is the redelivery bucket as today's sweep leaves it, from this package's directory:
// an object of every key the bucket holds, sorted, each value that is a JSON object as that object
// and any other value as a JSON string of its bytes. Envoy intake (dispatch://INFRA-7056) takes
// the bucket over from the sweep and reads its format from this file and from
// .dispatch/architecture/dispatch-redeliver.md, which carries the rules the bytes do not.
const bucketGolden = "testdata/bucket-golden.json"

const rewriteBucketGolden = "go -C packages/envoy test -count=1 -run '^TestTheRedeliveryBucketKeepsItsFormat$' ./internal/dispatch/redeliver/ -args -update"

// The deliveries of the golden, one for each state a record takes, by GUIDs fixed in the shape
// GitHub gives an X-GitHub-Delivery.
const (
	goldenOpenGUID      = "10000000-0000-4000-8000-000000000001"
	goldenBackoffGUID   = "20000000-0000-4000-8000-000000000002"
	goldenClaimedGUID   = "30000000-0000-4000-8000-000000000003"
	goldenDeliveredGUID = "40000000-0000-4000-8000-000000000004"
	goldenExpiredGUID   = "50000000-0000-4000-8000-000000000005"
)

// goldenStart is the moment the test's clock is set to before its first sweep. Every time the
// bucket holds is read off that clock, so the golden is the same bytes on every run. Its seconds
// are not zero, so the index keys show the minute they are truncated to.
var goldenStart = time.Date(2026, time.January, 15, 10, 0, 30, 0, time.UTC)

// goldenState is one record of the golden: the members it holds and the members it lacks, which
// is what makes it the state it is named for, and whether it is open, which is whether it names an
// index entry the bucket holds.
type goldenState struct {
	name  string
	guid  string
	holds []string
	lacks []string
	open  bool
}

var goldenStates = []goldenState{
	{name: "open and due", guid: goldenOpenGUID, holds: []string{"delivery", "pending"}, lacks: []string{"next_attempt_at", "in_flight", "delivered", "expired"}, open: true},
	{name: "in backoff", guid: goldenBackoffGUID, holds: []string{"delivery", "next_attempt_at", "pending"}, lacks: []string{"in_flight", "delivered", "expired"}, open: true},
	{name: "claimed", guid: goldenClaimedGUID, holds: []string{"delivery", "in_flight", "claimed_at", "pending"}, lacks: []string{"delivered", "expired"}, open: true},
	{name: "delivered", guid: goldenDeliveredGUID, holds: []string{"delivery", "delivered"}, lacks: []string{"pending", "in_flight", "expired"}},
	{name: "expired", guid: goldenExpiredGUID, holds: []string{"delivery", "expired", "expired_reason"}, lacks: []string{"pending", "in_flight", "delivered"}},
}

// TestTheRedeliveryBucketKeepsItsFormat holds the bucket today's sweep writes to
// testdata/bucket-golden.json: one record in each state (open and due with no next_attempt_at, in
// backoff with a next_attempt_at, claimed in_flight, delivered, expired), the index entry each open
// record names, the cursor marked indexed and the back-fill marker. Each key is compared exactly,
// and each value as JSON with its members in any order, so a change of a member's name, type or
// default, or of the key layout, fails here until the same change rewrites the golden:
// rewriteBucketGolden.
//
// The sweep reaches every state itself, on the harness's GitHub and a clock set to goldenStart:
// the open record is a claim a sweeper died under, claimed again once void and put back as it was
// when GitHub rate-limited the request (undoClaim), which is the one way the sweep leaves an open
// record with no next request.
func TestTheRedeliveryBucketKeepsItsFormat(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.clock.Set(goldenStart)
	h.webhook.SetRedeliver(func(attempt githubapptest.Attempt) int {
		if attempt.GUID == goldenBackoffGUID {
			return http.StatusServiceUnavailable
		}
		return http.StatusOK
	})

	// 10:00:30. The first sweep writes the back-fill marker, claims the open delivery and dies
	// before its request.
	h.fail(goldenOpenGUID, http.StatusServiceUnavailable, time.Minute)
	h.sweepAndDie(false)

	// 10:00:40. A sweep asks for three more deliveries. GitHub answers the backoff delivery's
	// request with another failed attempt, the delivered one's with an OK attempt, and the expired
	// one's with a 404. The attempts are recorded oldest first, as GitHub lists them newest first.
	h.clock.Set(goldenStart.Add(10 * time.Second))
	expired := h.fail(goldenExpiredGUID, http.StatusServiceUnavailable, time.Minute)
	h.fail(goldenDeliveredGUID, http.StatusServiceUnavailable, time.Minute)
	h.fail(goldenBackoffGUID, http.StatusServiceUnavailable, time.Minute)
	h.webhook.Refuse(expired.ID, http.StatusNotFound)
	requireGoldenOutcomes(t, "the sweep at 10:00:40", h.sweep(redeliver.Options{}), map[string]redeliver.Outcome{
		goldenOpenGUID:      redeliver.ClaimedElsewhere,
		goldenBackoffGUID:   redeliver.Redelivered,
		goldenDeliveredGUID: redeliver.Redelivered,
		goldenExpiredGUID:   redeliver.Expired,
	})

	// 10:00:50. The claimed delivery's attempt is the newest listed, so it is the first request
	// of the next sweep, whose sweeper dies after its claim.
	h.clock.Set(goldenStart.Add(20 * time.Second))
	h.fail(goldenClaimedGUID, http.StatusServiceUnavailable, 5*time.Second)
	h.sweepAndDie(false)

	// 10:01:00. A complete sweep closes the delivered record on GitHub's OK attempt and writes
	// the cursor. Both claims still stand.
	h.clock.Set(goldenStart.Add(30 * time.Second))
	report := h.sweep(redeliver.Options{})
	requireGoldenOutcomes(t, "the sweep at 10:01:00", report, map[string]redeliver.Outcome{
		goldenOpenGUID:      redeliver.ClaimedElsewhere,
		goldenBackoffGUID:   redeliver.Waiting,
		goldenClaimedGUID:   redeliver.ClaimedElsewhere,
		goldenDeliveredGUID: redeliver.Delivered,
		goldenExpiredGUID:   redeliver.Closed,
	})
	if !report.Complete {
		t.Fatalf("the sweep at 10:01:00 is not complete, so it wrote no cursor: %+v", report)
	}

	// 10:01:40. The open delivery's claim, made at 10:00:30, is void; the claimed delivery's, made
	// at 10:00:50, still stands. The sweep claims the open delivery again, GitHub rate-limits the
	// request, and the sweep puts the record back as it was before this claim.
	h.clock.Set(goldenStart.Add(claimDeadline + 10*time.Second))
	h.webhook.Limit(http.MethodPost, http.StatusTooManyRequests, http.Header{"Retry-After": {"60"}})
	requireGoldenOutcomes(t, "the sweep at 10:01:40", h.sweep(redeliver.Options{}), map[string]redeliver.Outcome{
		goldenOpenGUID:      redeliver.RateLimited,
		goldenBackoffGUID:   redeliver.Waiting,
		goldenClaimedGUID:   redeliver.ClaimedElsewhere,
		goldenDeliveredGUID: redeliver.Closed,
		goldenExpiredGUID:   redeliver.Closed,
	})

	held := h.bucketValues()
	got := make(map[string]any, len(held))
	for key, value := range held {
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
		t.Errorf("the bucket is not %s. Envoy intake (dispatch://INFRA-7056) reads that format; when the change is meant, "+
			"change intake and .dispatch/architecture/dispatch-redeliver.md with it and rewrite the golden: %s", bucketGolden, rewriteBucketGolden)
	}
}

// requireGoldenOutcomes fails the test unless each delivery of want had its outcome in report:
// the sweep reached the state the golden's step is for.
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

// bucketValues is every key the state bucket holds with its value, read through the scan every
// listing of the bucket goes through (kvwatch.ScanExistingKeys). A deleted key is left out, as a
// Get answers none for it.
func (h *harness) bucketValues() map[string][]byte {
	h.t.Helper()
	held := map[string][]byte{}
	if _, err := kvwatch.ScanExistingKeys(context.Background(), h.state, jetstream.AllKeys, "redelivery state", kvwatch.ScanIdleTimeout, slog.Default(), func(entry kvwatch.Entry) error {
		held[entry.Key] = slices.Clone(entry.Value)
		return nil
	}, jetstream.IgnoreDeletes()); err != nil {
		h.t.Fatalf("read the state bucket: %v", err)
	}
	return held
}

// requireGoldenStates checks that the bucket holds what the golden is meant to pin: the record of
// each state, read by its key guid.<GUID>; the index entry each open record names, read by its
// key, which the bucket holds as no record's but an open one's; and the cursor, read by its key
// cursor and marked indexed.
func (h *harness) requireGoldenStates(got map[string]any) {
	h.t.Helper()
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
		if !state.open {
			continue
		}
		pending, _ := record["pending"].(string)
		if !strings.HasPrefix(pending, redeliver.PendingPrefix) {
			h.t.Errorf("the %s record %s names the index entry %s, want a key under %s", state.name, key, shownGolden(record["pending"]), redeliver.PendingPrefix)
			continue
		}
		named[pending] = true
		if _, err := h.state.Get(pending); err != nil {
			h.t.Errorf("the index entry %s the %s record names: %v", pending, state.name, err)
		}
	}
	for key := range got {
		if strings.HasPrefix(key, redeliver.PendingPrefix) && !named[key] {
			h.t.Errorf("the bucket holds the index entry %s, which no open record names", key)
		}
	}
	entry, err := h.state.Get("cursor")
	switch {
	case errors.Is(err, natsgo.ErrKeyNotFound):
		h.t.Errorf("the bucket holds no cursor")
	case err != nil:
		h.t.Errorf("read the cursor: %v", err)
	default:
		cursor, _ := goldenValue(entry.Value()).(map[string]any)
		if cursor["indexed"] != true {
			h.t.Errorf("the cursor %s is not marked indexed", entry.Value())
		}
	}
}

// goldenValue is a value of the bucket as the golden holds it: one that is a JSON object as that
// object, its numbers as written (a delivery's id passes float64's exact range), and any other --
// an index entry's, which is empty -- as a string of its bytes.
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

// bucketDiffs names each difference between the golden, want, and the bucket, got: a key one of
// them holds and the other does not, and in a value each member, by its JSON path from the
// value's root ($), that one holds and the other does not or that the two hold with another type
// or value. A value the golden holds as a string is the bucket's bytes, compared byte for byte.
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
		// A scalar is a json.Number, a string, a bool or nil, all comparable, and two of another
		// type are unequal.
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

// shownGolden is a value as JSON, so a number and a string of the same digits read apart.
func shownGolden(value any) string {
	encoded, err := json.Marshal(value)
	if err != nil {
		return fmt.Sprintf("%v", value)
	}
	return string(encoded)
}
