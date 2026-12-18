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
	change, raised, err := reconcile.RaiseByteLimit(testwait.Context(t), conn, row)
	if err != nil || !raised {
		t.Fatalf("RaiseByteLimit raised %t (%v), want the limit raised", raised, err)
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

// A stream the hub holds at its row's byte limit, at twice it, or at no limit, keeps that limit:
// the row's needs no update, and a lower one would delete stored messages. RaiseByteLimit reports
// nothing raised, sends no update, and names the limit the hub holds and the row's, so its caller
// can tell a limit that is the row's from one that differs; for a stream the hub lacks it names
// nothing.
func TestRaiseByteLimitLeavesAHigherOrUnlimitedLimit(t *testing.T) {
	t.Parallel()
	for name, limit := range map[string]int64{"the row's": 8 << 20, "twice the row's": 16 << 20, "no limit": 0} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, url := testnats.Start(t)
			conn := testnats.Connect(t, url)
			t.Cleanup(conn.Close)
			row := raiseRow()
			held := row.Config()
			held.MaxBytes = limit
			testnats.CreateStreamOn(t, conn, held)
			before := heldRaw(t, conn, held.Name)
			requests := &countingRequests{conn: conn}
			change, raised, err := reconcile.RaiseByteLimit(testwait.Context(t), requests, row)
			want := reconcile.Change{Stream: held.Name, Field: "max_bytes", From: string(before["max_bytes"]), To: strconv.Itoa(8 << 20)}
			if err != nil || raised || change != want {
				t.Fatalf("RaiseByteLimit raised %t with %+v (%v), want nothing raised and %+v", raised, change, err, want)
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
		change, raised, err := reconcile.RaiseByteLimit(testwait.Context(t), requests, raiseRow())
		if err != nil || raised || change != (reconcile.Change{}) {
			t.Fatalf("RaiseByteLimit raised %t with %+v (%v) on a hub without the stream, want nothing raised", raised, change, err)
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
	change, raised, err := reconcile.RaiseByteLimit(testwait.Context(t), conn, row)
	var answer *reconcile.APIError
	if raised || change != (reconcile.Change{}) || !errors.As(err, &answer) {
		t.Fatalf("RaiseByteLimit raised %t with %+v (%v), want the server's refusal as an *APIError", raised, change, err)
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

// heldConfig answers each read of a stream's info with config, a raw configuration as a hub could
// hold it, and passes every other request to Requester.
type heldConfig struct {
	reconcile.Requester
	config string
}

func (h heldConfig) RequestWithContext(ctx context.Context, subject string, data []byte) (*nats.Msg, error) {
	if strings.HasPrefix(subject, "$JS.API.STREAM.INFO.") {
		return &nats.Msg{Subject: subject, Data: []byte(`{"config":` + h.config + `}`)}, nil
	}
	return h.Requester.RequestWithContext(ctx, subject, data)
}

// RaiseByteLimit reads the held max_bytes as Check reads it. A configuration without the key holds
// no byte limit: RaiseByteLimit raises nothing, sends no update, returns no error and names the
// held limit as 0. One whose max_bytes is no integer, which nats-server never writes, returns an
// error naming the key and sends no update. The control, a held max_bytes below the row's, sends
// the one update, which the hub, holding no stream, answers "stream not found", so an update sent
// in either other case fails the test.
func TestRaiseByteLimitReadsTheHeldMaxBytesAsCheckDoes(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, config string
		change       reconcile.Change
		updates      int64
		fails        bool
	}{
		{"no max_bytes key", `{"name":"RAISE"}`, reconcile.Change{Stream: "RAISE", Field: "max_bytes", From: "0", To: strconv.Itoa(8 << 20)}, 0, false},
		{"a max_bytes that is no integer", `{"name":"RAISE","max_bytes":"1048576"}`, reconcile.Change{}, 0, true},
		{"control: a max_bytes below the row's", `{"name":"RAISE","max_bytes":1048576}`, reconcile.Change{}, 1, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			_, url := testnats.Start(t)
			conn := testnats.Connect(t, url)
			t.Cleanup(conn.Close)
			requests := &countingRequests{conn: conn}
			change, raised, err := reconcile.RaiseByteLimit(testwait.Context(t), heldConfig{Requester: requests, config: row.config}, raiseRow())
			if raised || change != row.change || (err != nil) != row.fails {
				t.Fatalf("RaiseByteLimit on the held configuration %s raised %t with %+v (%v), want nothing raised, %+v, and an error: %t", row.config, raised, change, err, row.change, row.fails)
			}
			if err != nil && !strings.Contains(err.Error(), "max_bytes") {
				t.Errorf("the error %q names no max_bytes", err)
			}
			if n := requests.updates.Load(); n != row.updates {
				t.Errorf("RaiseByteLimit sent %d updates, want %d", n, row.updates)
			}
		})
	}
}
