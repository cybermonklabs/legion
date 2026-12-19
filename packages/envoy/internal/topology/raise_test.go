package topology_test

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	reconcile "github.com/sjawhar/envoy/internal/topology"
	"github.com/sjawhar/envoy/topology"
)

// raiseRow is a one-copy stream row whose byte limit, 8 MiB, is the one RaiseByteLimit raises a
// held stream to, with a 2-minute duplicate window.
func raiseRow() topology.Store {
	return topology.Store{Stream: &nats.StreamConfig{
		Name: "RAISE", Subjects: []string{"raise.>"}, Retention: nats.LimitsPolicy, Storage: nats.FileStorage,
		Replicas: 1, Discard: nats.DiscardOld, MaxAge: time.Hour, Duplicates: 2 * time.Minute, MaxBytes: 8 << 20,
	}}
}

// heldRaw is the raw configuration the hub returns for stream: each key of the config object of
// its info answer, as nats-server writes it.
func heldRaw(t *testing.T, conn *nats.Conn, stream string) map[string]json.RawMessage {
	t.Helper()
	msg, err := conn.RequestWithContext(testwait.Context(t), "$JS.API.STREAM.INFO."+stream, nil)
	if err != nil {
		t.Fatalf("read %s: %v", stream, err)
	}
	var answer struct {
		Config map[string]json.RawMessage `json:"config"`
	}
	if err := json.Unmarshal(msg.Data, &answer); err != nil || answer.Config == nil {
		t.Fatalf("decode %s's info %s: %v", stream, msg.Data, err)
	}
	return answer.Config
}

// withoutMaxBytes is config with its max_bytes key taken out.
func withoutMaxBytes(config map[string]json.RawMessage) map[string]json.RawMessage {
	rest := maps.Clone(config)
	delete(rest, "max_bytes")
	return rest
}

// sameKeys fails t unless a and b hold the same keys at the same JSON values.
func sameKeys(t *testing.T, what string, a, b map[string]json.RawMessage) {
	t.Helper()
	for key, value := range a {
		other, ok := b[key]
		if !ok {
			t.Errorf("%s lacks %s, which was %s", what, key, value)
			continue
		}
		if string(value) != string(other) {
			t.Errorf("%s holds %s at %s, which was %s", what, key, other, value)
		}
	}
	for key, value := range b {
		if _, ok := a[key]; !ok {
			t.Errorf("%s holds %s at %s, which it did not", what, key, value)
		}
	}
}

// A stream the hub holds at a byte limit below its row's, with a duplicate window of 3 minutes
// against the row's 2, is raised by one update to the row's byte limit: the update carries the
// raw configuration the hub held with max_bytes alone changed, and afterwards the hub holds every
// other key as it held it, the 3-minute window among them.
func TestRaiseByteLimitRaisesALowerLimitAndChangesNoOtherKey(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	conn := testnats.Connect(t, url)
	t.Cleanup(conn.Close)
	row := raiseRow()
	held := row.Config()
	held.MaxBytes = 1 << 20
	held.Duplicates = 3 * time.Minute
	testnats.CreateStreamOn(t, conn, held)
	before := heldRaw(t, conn, held.Name)
	updates, err := conn.SubscribeSync("$JS.API.STREAM.UPDATE." + held.Name)
	if err != nil {
		t.Fatal(err)
	}
	if err := conn.Flush(); err != nil {
		t.Fatal(err)
	}
	change, raise, err := reconcile.RaiseByteLimit(testwait.Context(t), conn, row)
	if err != nil || raise != reconcile.ByteLimitRaised {
		t.Fatalf("RaiseByteLimit returned %v (%v), want the limit raised", raise, err)
	}
	if want := (reconcile.Change{Stream: held.Name, Field: "max_bytes", From: strconv.Itoa(1 << 20), To: strconv.Itoa(8 << 20)}); change != want {
		t.Errorf("RaiseByteLimit returned %+v, want %+v", change, want)
	}
	if err := conn.Flush(); err != nil {
		t.Fatal(err)
	}
	sent, err := updates.NextMsg(0)
	if err != nil {
		t.Fatalf("RaiseByteLimit sent no update of %s", held.Name)
	}
	if extra, err := updates.NextMsg(0); err == nil {
		t.Errorf("RaiseByteLimit sent a second update: %s", extra.Data)
	}
	var body map[string]json.RawMessage
	if err := json.Unmarshal(sent.Data, &body); err != nil {
		t.Fatalf("decode the update %s: %v", sent.Data, err)
	}
	if got := string(body["max_bytes"]); got != strconv.Itoa(8<<20) {
		t.Errorf("the update sets max_bytes to %s, want %d", got, 8<<20)
	}
	sameKeys(t, "the update", withoutMaxBytes(before), withoutMaxBytes(body))
	after := heldRaw(t, conn, held.Name)
	if got := string(after["max_bytes"]); got != strconv.Itoa(8<<20) {
		t.Errorf("the hub holds max_bytes %s after the raise, want %d", got, 8<<20)
	}
	sameKeys(t, "the hub after the raise", withoutMaxBytes(before), withoutMaxBytes(after))
	if got, want := string(after["duplicate_window"]), strconv.FormatInt(int64(3*time.Minute), 10); got != want {
		t.Errorf("the hub holds duplicate_window %s after the raise, want the held %s", got, want)
	}
}

// countingRequests passes every request to conn and counts the updates among them.
type countingRequests struct {
	conn    *nats.Conn
	updates atomic.Int64
}

func (c *countingRequests) RequestWithContext(ctx context.Context, subject string, data []byte) (*nats.Msg, error) {
	if strings.HasPrefix(subject, "$JS.API.STREAM.UPDATE.") {
		c.updates.Add(1)
	}
	return c.conn.RequestWithContext(ctx, subject, data)
}

// A row that declares no byte limit raises a held limit to none, as Apply does, since no limit is
// the highest: a stream the hub holds at 1 MiB with a duplicate window of 3 minutes is raised by one
// update to max_bytes -1, and the hub then holds every other key as it held it.
func TestRaiseByteLimitRaisesAHeldLimitToARowWithNone(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	conn := testnats.Connect(t, url)
	t.Cleanup(conn.Close)
	row := raiseRow()
	row.Stream.MaxBytes = 0
	held := row.Config()
	held.MaxBytes = 1 << 20
	held.Duplicates = 3 * time.Minute
	testnats.CreateStreamOn(t, conn, held)
	before := heldRaw(t, conn, held.Name)
	requests := &countingRequests{conn: conn}
	change, raise, err := reconcile.RaiseByteLimit(testwait.Context(t), requests, row)
	if err != nil || raise != reconcile.ByteLimitRaised {
		t.Fatalf("RaiseByteLimit returned %v (%v), want the limit raised", raise, err)
	}
	if want := (reconcile.Change{Stream: held.Name, Field: "max_bytes", From: strconv.Itoa(1 << 20), To: "-1"}); change != want {
		t.Errorf("RaiseByteLimit returned %+v, want %+v", change, want)
	}
	if n := requests.updates.Load(); n != 1 {
		t.Errorf("RaiseByteLimit sent %d updates, want one", n)
	}
	after := heldRaw(t, conn, held.Name)
	if got := string(after["max_bytes"]); got != "-1" {
		t.Errorf("the hub holds max_bytes %s after the raise, want -1, no limit", got)
	}
	sameKeys(t, "the hub after the raise", withoutMaxBytes(before), withoutMaxBytes(after))
}

// A stream the hub holds at its row's byte limit, at twice it, or at no limit, keeps that limit:
// the row's needs no update, and a lower one would delete stored messages. RaiseByteLimit sends no
// update, reports the row's limit as at the row and the others as left, and names the limit the
// hub holds and the row's; for a stream the hub lacks it names nothing.
func TestRaiseByteLimitLeavesAHigherOrUnlimitedLimit(t *testing.T) {
	t.Parallel()
	for name, row := range map[string]struct {
		limit int64
		raise reconcile.ByteLimitRaise
	}{
		"the row's":       {8 << 20, reconcile.ByteLimitAtRow},
		"twice the row's": {16 << 20, reconcile.ByteLimitLeft},
		"no limit":        {0, reconcile.ByteLimitLeft},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, url := testnats.Start(t)
			conn := testnats.Connect(t, url)
			t.Cleanup(conn.Close)
			store := raiseRow()
			held := store.Config()
			held.MaxBytes = row.limit
			testnats.CreateStreamOn(t, conn, held)
			before := heldRaw(t, conn, held.Name)
			requests := &countingRequests{conn: conn}
			change, raise, err := reconcile.RaiseByteLimit(testwait.Context(t), requests, store)
			want := reconcile.Change{Stream: held.Name, Field: "max_bytes", From: string(before["max_bytes"]), To: strconv.Itoa(8 << 20)}
			if err != nil || raise != row.raise || change != want {
				t.Fatalf("RaiseByteLimit returned %v with %+v (%v), want %v and %+v", raise, change, err, row.raise, want)
			}
			if n := requests.updates.Load(); n != 0 {
				t.Errorf("RaiseByteLimit sent %d updates, want none", n)
			}
			sameKeys(t, "the hub", before, heldRaw(t, conn, held.Name))
		})
	}
	t.Run("an absent stream", func(t *testing.T) {
		t.Parallel()
		_, url := testnats.Start(t)
		conn := testnats.Connect(t, url)
		t.Cleanup(conn.Close)
		requests := &countingRequests{conn: conn}
		change, raise, err := reconcile.RaiseByteLimit(testwait.Context(t), requests, raiseRow())
		if err != nil || raise != reconcile.ByteLimitLeft || change != (reconcile.Change{}) {
			t.Fatalf("RaiseByteLimit returned %v with %+v (%v) on a hub without the stream, want the limit left and no change", raise, change, err)
		}
		if n := requests.updates.Load(); n != 0 {
			t.Errorf("RaiseByteLimit sent %d updates, want none", n)
		}
	})
}

// A server whose file store cannot reserve the row's byte limit refuses the raise: RaiseByteLimit
// returns the server's answer, insufficient storage resources, as an *APIError, and the hub holds
// the stream as it was.
func TestRaiseByteLimitReturnsTheServersRefusal(t *testing.T) {
	t.Parallel()
	_, url := testnats.StartConfig(t, "jetstream { max_file_store: 4194304 }\n", []string{"-js"}, true)
	conn := testnats.Connect(t, url)
	t.Cleanup(conn.Close)
	row := raiseRow()
	held := row.Config()
	held.MaxBytes = 1 << 20
	testnats.CreateStreamOn(t, conn, held)
	before := heldRaw(t, conn, held.Name)
	change, raise, err := reconcile.RaiseByteLimit(testwait.Context(t), conn, row)
	var answer *reconcile.APIError
	if raise != reconcile.ByteLimitLeft || change != (reconcile.Change{}) || !errors.As(err, &answer) {
		t.Fatalf("RaiseByteLimit returned %v with %+v (%v), want the server's refusal as an *APIError", raise, change, err)
	}
	if answer.ErrCode != 10047 || !strings.Contains(answer.Description, "insufficient storage resources") {
		t.Errorf("the refusal is %v, want nats-server's JSStorageResourcesExceededErr (10047, insufficient storage resources available)", answer)
	}
	for _, value := range []string{strconv.Itoa(1 << 20), strconv.Itoa(8 << 20)} {
		if !strings.Contains(err.Error(), value) {
			t.Errorf("the error %q names no %s", err, value)
		}
	}
	sameKeys(t, "the hub after the refusal", before, heldRaw(t, conn, held.Name))
}
