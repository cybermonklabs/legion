//go:build testhooks

package session

import (
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"slices"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// listByIDsSessions is how many sessions the registry of
// TestListByIDsOfTwentyThousandSessionsAnswersOnlyTheTenAsked holds, and listByIDsAsked how many of
// them its query names.
const (
	listByIDsSessions = 20_000
	listByIDsAsked    = 10
)

// Over a registry that holds 20,000 live sessions, a query for 10 of their ids (ListByIDs, which
// GET /v1/sessions?ids= reads) answers those 10 and no other, in session id order, each with its
// own registration and state. The sessions are written to the bucket before the registry opens,
// so its first read of the bucket, which WaitForCacheReady waits for, holds every one; the
// registry's clock stands where the registrations were stamped, so each reads live. The 10 are
// drawn from PCG(8474, 20000), a fixed seed. Control: an ids query that answers the whole list
// answers all 20,000 sessions, and the test fails.
func TestListByIDsOfTwentyThousandSessionsAnswersOnlyTheTenAsked(t *testing.T) {
	t.Parallel()
	conn := testnats.Connect(t, testnats.URL(t))
	t.Cleanup(conn.Close)
	testnats.CreateKeyValueOn(t, conn, &natsgo.KeyValueConfig{Bucket: bus.SessionBucket, TTL: BucketMaxAge, Storage: natsgo.FileStorage})
	clock := &heldClock{now: time.Now().Truncate(time.Millisecond)}
	ids := make([]string, listByIDsSessions)
	for i := range ids {
		ids[i] = fmt.Sprintf("ses_listed_%05d", i)
	}
	fillSessionBucket(t, conn, ids, clock.Now())
	registry, err := OpenSessionRegistry(t.Context(), conn, WithSessionReplicas(1), WithSessionClock(clock.Now))
	if err != nil {
		t.Fatalf("open the session registry: %v", err)
	}
	t.Cleanup(registry.StopWatch)
	if err := registry.WaitForCacheReady(testwait.Context(t)); err != nil {
		t.Fatalf("the session registry's first read of the filled bucket: %v", err)
	}
	if listed, err := registry.List(); err != nil || len(listed) != listByIDsSessions {
		t.Fatalf("the registry lists %d live sessions (%v), want every one of the %d written", len(listed), err, listByIDsSessions)
	}

	rng := rand.New(rand.NewPCG(8474, listByIDsSessions))
	asked := make([]string, 0, listByIDsAsked)
	for _, i := range rng.Perm(listByIDsSessions)[:listByIDsAsked] {
		asked = append(asked, ids[i])
	}
	rows, err := registry.ListByIDs(asked)
	if err != nil {
		t.Fatalf("ListByIDs(%v): %v", asked, err)
	}
	got := make([]string, 0, len(rows))
	for _, row := range rows {
		got = append(got, row.SessionID)
	}
	if want := slices.Sorted(slices.Values(asked)); !slices.Equal(got, want) {
		t.Fatalf("ListByIDs of %d ids among %d sessions answers %d rows, starting %v; want exactly %v",
			len(asked), listByIDsSessions, len(got), got[:min(len(got), listByIDsAsked)], want)
	}
	for _, row := range rows {
		if row.State != Live || row.Dir != "/listed/"+row.SessionID || row.UpdatedAt != clock.Now().UnixMilli() {
			t.Errorf("row = %+v, want %s's own live registration", row, row.SessionID)
		}
	}
}

// fillSessionBucket writes a live registration of each of ids, stamped at, to the session bucket
// conn reaches, as the value the registry writes under the session's key. The writes are
// asynchronous publishes to the keys' subjects, as internal/store's startRoleScanServer writes its
// role claim bucket, so tens of thousands are written in seconds; it returns once the server has
// acknowledged every one.
func fillSessionBucket(t *testing.T, conn *natsgo.Conn, ids []string, at time.Time) {
	t.Helper()
	failed := make(chan error, 1)
	js, err := conn.JetStream(testnats.MaxWait(t), natsgo.PublishAsyncMaxPending(1024),
		natsgo.PublishAsyncErrHandler(func(_ natsgo.JetStream, msg *natsgo.Msg, err error) {
			select {
			case failed <- fmt.Errorf("write %s: %w", msg.Subject, err):
			default:
			}
		}))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	for _, id := range ids {
		value, err := json.Marshal(SessionEntry{SessionID: id, MachineID: "test-machine", Dir: "/listed/" + id, UpdatedAt: at.UnixMilli()})
		if err != nil {
			t.Fatalf("encode %s's registration: %v", id, err)
		}
		if _, err := js.PublishAsync(testnats.KVSubject(bus.SessionBucket, id), value, natsgo.StallWait(time.Minute)); err != nil {
			t.Fatalf("write %s's registration: %v", id, err)
		}
	}
	testwait.Receive(t, "the server to acknowledge every registration written to the session bucket", js.PublishAsyncComplete())
	select {
	case err := <-failed:
		t.Fatal(err)
	default:
	}
}
