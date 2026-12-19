//go:build unix

package held

import (
	"bytes"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/intake/delivery"
	"github.com/sjawhar/envoy/internal/intake/intaketest"
)

// This fixed gob stream defines only Delivery.Route and Delivery.Digest. Fixed
// wire IDs make its 179 bytes independent of the encoder's global registrations.
// Both descriptor names differ from Record and delivery.Delivery.
func routeDigestRecord179(t *testing.T, digest string) []byte {
	t.Helper()
	data := []byte{44, 127, 3, 1, 1, 17}
	data = append(data, "MinimalHeldRecord"...)
	data = append(data, 1, 255, 128, 0, 1, 1, 1, 8)
	data = append(data, "Delivery"...)
	data = append(data, 1, 255, 130, 0, 0, 0)
	data = append(data, 54, 255, 129, 3, 1, 1, 19)
	data = append(data, "MinimalDeliveryData"...)
	data = append(data, 1, 255, 130, 0, 1, 2, 1, 5)
	data = append(data, "Route"...)
	data = append(data, 1, 12, 0, 1, 6)
	data = append(data, "Digest"...)
	data = append(data, 1, 12, 0, 0, 0)
	data = append(data, 78, 255, 128, 1, 1, 5)
	data = append(data, "slack"...)
	data = append(data, 1, 64)
	data = append(data, digest...)
	data = append(data, 0, 0)
	if len(data) != 179 {
		t.Fatalf("route/digest-only fixture is %d bytes, want 179", len(data))
	}
	r, err := decode(data)
	if err != nil || r.Delivery.Route != delivery.Slack || r.Delivery.Digest != digest || r.Delivery.Attempt != "" || !r.Delivery.Received.IsZero() {
		t.Fatalf("179-byte fixture does not decode to its intended incomplete record: %+v, %v", r, err)
	}
	return data
}

func heldValidationStore(t *testing.T) (*Store, bus.KeyValue, *clocktest.Fake, *bytes.Buffer) {
	t.Helper()
	rig := intaketest.NewRig(t)
	client := bustest.HeldClient(t, rig.URL, bus.WithStreamMessageReads(),
		bus.WithEnvironment(func(string) (string, bool) { return "", false }))
	kv, err := bus.OpenKeyValue(t.Context(), client.Connection(), client.JS(), bus.IntakeHeldBucket)
	if err != nil {
		t.Fatal(err)
	}
	clk := clocktest.New(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	logs := new(bytes.Buffer)
	store, err := Open(kv, clk, WithLogger(slog.New(slog.NewJSONHandler(logs, nil))))
	if err != nil {
		t.Fatal(err)
	}
	return store, kv, clk, logs
}

// Each reader reports to the subtest that runs it. A production reader logs a
// refused record; the calibration baseline is a test seam with no logger.
type heldValidationReader struct {
	name       string
	production bool
	read       func(*testing.T) error
}

func heldValidationReaders(store *Store, kv bus.KeyValue, clk *clocktest.Fake, receipt delivery.Identity) []heldValidationReader {
	key := Key(receipt)
	return []heldValidationReader{
		{"read", true, func(t *testing.T) error { _, err := store.read(t.Context(), key); return err }},
		{"listing", true, func(t *testing.T) error { _, err := store.List(t.Context()); return err }},
		{"admin visit", true, func(t *testing.T) error {
			return store.Visit(t.Context(), func(Record) error {
				t.Error("invalid record reached admin visitor")
				return nil
			})
		}},
		{"retry update", true, func(t *testing.T) error { return store.SetNextTry(t.Context(), receipt, clk.Now()) }},
		{"reclaim", true, func(t *testing.T) error {
			named, revision, err := store.NamesObject(t.Context(), key, "unreferenced-object")
			if named || revision != 0 {
				t.Errorf("corrupt held value returned reclaim authorization: named=%t revision=%d", named, revision)
			}
			return err
		}},
		{"attempt preparation", true, func(t *testing.T) error {
			// An old scheduling hint must not turn corrupt replacement bytes
			// into a started try, a not-found erase, or a conditional deletion.
			r := storedRecord{Record: Record{NextTry: clk.Now()}, key: key, revision: 1}
			store.remember(r)
			owner, err := store.beginOwner()
			if err != nil {
				return err
			}
			defer store.endOwner(owner)
			c, ok := store.claimNext(owner, routeNumber(receipt.Route()), clk.Now())
			if !ok {
				t.Fatal("the corrupt-record attempt had no scheduling hint")
			}
			defer store.releaseClaim(c)
			_, ready, err := store.prepare(t.Context(), c, clk)
			if ready {
				t.Error("corrupt held record became a started attempt")
			}
			return err
		}},
		{"refresh", true, func(t *testing.T) error { return ProofRefresh(t.Context(), store) }},
		{"calibration warm", false, func(t *testing.T) error { return ProofWarm(t.Context(), kv) }},
	}
}

func TestEveryHeldRecordReaderRejectsCorruptStructure(t *testing.T) {
	store, kv, clk, logs := heldValidationStore(t)
	valid, receipt := smallestHeldRecord(t, delivery.Slack, "", false)
	key := Key(receipt)
	readers := heldValidationReaders(store, kv, clk, receipt)
	type row struct {
		name string
		edit func(*delivery.Delivery)
	}
	rows := []row{
		{"179-byte route and digest only", nil},
		{"no attempt", func(d *delivery.Delivery) { d.Attempt = "" }},
		{"long attempt", func(d *delivery.Delivery) { d.Attempt = strings.Repeat("a", 23) }},
		{"no received time", func(d *delivery.Delivery) { d.Received = time.Time{} }},
		{"invalid route", func(d *delivery.Delivery) { d.Route = "other" }},
		{"different identity", func(d *delivery.Delivery) { d.SenderID = "another sender" }},
		{"short digest", func(d *delivery.Delivery) { d.Digest = d.Digest[:63] }},
		{"uppercase digest", func(d *delivery.Delivery) { d.Digest = strings.ToUpper(d.Digest) }},
		{"nonhex digest", func(d *delivery.Delivery) { d.Digest = strings.Repeat("g", 64) }},
		{"negative inline size", func(d *delivery.Delivery) { d.Size = -1 }},
		{"inline size mismatch", func(d *delivery.Delivery) { d.Size = 1 }},
		{"inline body mismatch", func(d *delivery.Delivery) { d.Body = []byte("x") }},
		{"large body without object", func(d *delivery.Delivery) { d.Body = make([]byte, delivery.InlineLimit+1); d.Size = int64(len(d.Body)) }},
		{"small object size", func(d *delivery.Delivery) {
			d.Object = delivery.ObjectName(receipt, d.Attempt)
			d.Size = delivery.InlineLimit
		}},
		{"negative object size", func(d *delivery.Delivery) { d.Object = delivery.ObjectName(receipt, d.Attempt); d.Size = -1 }},
		{"object retains a body", func(d *delivery.Delivery) {
			d.Object = delivery.ObjectName(receipt, d.Attempt)
			d.Size = delivery.InlineLimit + 1
			d.Body = []byte("x")
		}},
		{"wrong object identity", func(d *delivery.Delivery) {
			d.Object = "github." + strings.TrimPrefix(delivery.ObjectName(receipt, d.Attempt), "slack.")
			d.Size = delivery.InlineLimit + 1
		}},
		{"wrong object digest", func(d *delivery.Delivery) {
			d.Object = key + "." + strings.Repeat("0", 64) + ".a"
			d.Size = delivery.InlineLimit + 1
		}},
		{"wrong object attempt", func(d *delivery.Delivery) {
			d.Object = delivery.ObjectName(receipt, "b")
			d.Size = delivery.InlineLimit + 1
		}},
		{"extra object segment", func(d *delivery.Delivery) {
			d.Object = delivery.ObjectName(receipt, d.Attempt) + ".extra"
			d.Size = delivery.InlineLimit + 1
		}},
	}
	for _, bad := range []string{"a.b", "*", ">", "a b", "a\t", "a\n", "\x00", "\x1f", "\x7f", "\x80", "雪"} {
		rows = append(rows, row{fmt.Sprintf("invalid attempt %q", bad), func(d *delivery.Delivery) { d.Attempt = bad }})
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			r := valid
			data := routeDigestRecord179(t, r.Delivery.Digest)
			if row.edit != nil {
				row.edit(&r.Delivery)
				var err error
				data, err = encode(r)
				if err != nil {
					t.Fatal(err)
				}
			}
			revision, err := kv.Put(key, data)
			if err != nil {
				t.Fatal(err)
			}
			for _, reader := range readers {
				t.Run(reader.name, func(t *testing.T) {
					logs.Reset()
					if err := reader.read(t); err == nil || errors.Is(err, nats.ErrKeyNotFound) {
						t.Errorf("corrupt record accepted or treated as absence: %v", err)
					}
					after, err := kv.GetFromLeader(t.Context(), key)
					if err != nil || after.Revision() != revision || !bytes.Equal(after.Value(), data) {
						t.Fatalf("corrupt record was changed or deleted: %v", err)
					}
					if reader.production && !strings.Contains(logs.String(), `"level":"ERROR","msg":"intake held record invalid"`) {
						t.Error("the reader did not log the corrupt record at ERROR")
					}
				})
			}
		})
	}
}

func TestHeldRecordReadersAcceptMinimalValidRecords(t *testing.T) {
	store, kv, _, _ := heldValidationStore(t)
	for _, route := range delivery.Routes() {
		for _, sender := range []string{"a", ""} {
			if sender == "" && route != delivery.Slack {
				continue
			}
			for _, object := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/sender=%q/object=%t", route, sender, object), func(t *testing.T) {
					r, identity := smallestHeldRecord(t, route, sender, object)
					key := Key(identity)
					for _, wire := range []string{"writer", "trimmed"} {
						data, err := encode(r)
						if err != nil {
							t.Fatal(err)
						}
						if wire == "trimmed" {
							data = trimmedHeldRecord(t, r)
						}
						if _, err := kv.Put(key, data); err != nil {
							t.Fatal(err)
						}
						if _, err := store.read(t.Context(), key); err != nil {
							t.Fatalf("%s read: %v", wire, err)
						}
						named, _, err := store.NamesObject(t.Context(), key, r.Delivery.Object)
						if err != nil || !named {
							t.Fatalf("%s reclaim reference: %t, %v", wire, named, err)
						}
						if err := ProofWarm(t.Context(), kv); err != nil {
							t.Fatalf("%s baseline: %v", wire, err)
						}
						if err := ProofRefresh(t.Context(), store); err != nil {
							t.Fatalf("%s refresh: %v", wire, err)
						}
						if _, err := store.List(t.Context()); err != nil {
							t.Fatalf("%s listing: %v", wire, err)
						}
					}
				})
			}
		}
	}
}

// Structural validity must not inspect JSON or re-hash a payload. In particular,
// a syntactically valid digest need not be re-derived to validate held metadata.
func TestHeldRecordValidationDoesNotValidatePayload(t *testing.T) {
	t.Parallel()
	for _, body := range []string{"null", "[]", `{"type":`, "not JSON", `{"type":"event_callback"}`} {
		r, identity := smallestHeldRecord(t, delivery.Slack, "", false)
		r.Delivery.Body, r.Delivery.Size = []byte(body), int64(len(body))
		if err := checkRecord(r.Delivery, Key(identity)); err != nil {
			t.Errorf("structurally valid body %q refused: %v", body, err)
		}
	}
	r, identity := smallestHeldRecord(t, delivery.GitHub, "a", false)
	r.Delivery.Attempt = strings.Repeat("!", 22)
	if err := checkRecord(r.Delivery, Key(identity)); err != nil {
		t.Errorf("22-byte printable subject token refused: %v", err)
	}
}
