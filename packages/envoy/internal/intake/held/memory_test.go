package held

import (
	"bytes"
	"crypto/sha256"
	"encoding/gob"
	"encoding/hex"
	"fmt"
	"reflect"
	"testing"
	"time"
	"unsafe"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/intake/delivery"
)

func TestCompactMemoryDerivationIncludesEachAllocationOnce(t *testing.T) {
	t.Parallel()
	t.Run("running pools are not charged twice during refresh", func(t *testing.T) {
		without := DeriveIndexMemory(nil, [2]int{}, false)
		with := DeriveIndexMemory(nil, [2]int{}, true)
		if got, want := with.RefreshBound(0, 0, 0)-without.RefreshBound(0, 0, 0), with.Retained()-without.Retained(); got != want {
			t.Fatalf("refresh adds %d bytes for the timer and pools, want their single retained term of %d", got, want)
		}
	})
	t.Run("the pinned allocator's final classes and large boundary", func(t *testing.T) {
		for _, row := range []struct {
			bytes    uint64
			pointers bool
			want     uint64
		}{
			{512, true, 512},
			{513, true, 576},
			{18433, false, 19072},
			{19072, true, 20480},
			{32760, true, 32768},
			{32761, true, 32768},
			{32768, true, 32768},
			{32769, false, 40960},
		} {
			if got := allocationRound(row.bytes, row.pointers); got != row.want {
				t.Errorf("round %d bytes (pointers %t) = %d, want %d", row.bytes, row.pointers, got, row.want)
			}
		}
	})
	t.Run("direct Store.refreshRoute charges fixed pool state and every concurrent-read term", func(t *testing.T) {
		const (
			listed       = 1000
			encoded      = 2048
			materialized = 4096
		)
		terms := refreshRouteTerms(listed, encoded, materialized)
		byName := make(map[string]uint64, len(terms))
		var sum uint64
		for _, term := range terms {
			if term.Bytes == 0 {
				t.Errorf("refresh term %q charged zero bytes", term.Name)
			}
			byName[term.Name] = term.Bytes
			sum += term.Bytes
		}
		required := []string{
			"stored-key page walk",
			"refresh pool fixed state: closures, WaitGroup, child context, unbuffered channel and first-error",
			"concurrent raw base64 JSON replies",
			"concurrent decoded gob bytes",
			"concurrent materialized records",
			"concurrent leader reply and header structs",
			"concurrent NATS client request bookkeeping",
			"concurrent receipt identity representations",
			"refresh worker goroutine stacks",
			"failed-scan late replies",
		}
		for _, name := range required {
			if byName[name] == 0 {
				t.Errorf("missing or zero refresh memory term %q", name)
			}
		}
		if got, want := byName["concurrent decoded gob bytes"], uint64(RefreshReadsPerRoute)*allocationRound(encoded, false); got != want {
			t.Errorf("concurrent decoded gob bytes = %d, want %d", got, want)
		}
		if got, want := byName["concurrent materialized records"], uint64(RefreshReadsPerRoute)*materialized; got != want {
			t.Errorf("concurrent materialized records = %d, want %d", got, want)
		}
		if got, want := byName["refresh worker goroutine stacks"], uint64(RefreshReadsPerRoute)*refreshWorkerStackBytes; got != want {
			t.Errorf("refresh worker goroutine stacks = %d, want %d", got, want)
		}
		minRespChans := uint64(RefreshReadsPerRoute) * (allocationRound(uint64(unsafe.Sizeof(channelLayout{})), true) +
			allocationRound(nats.RequestChanLen*uint64(unsafe.Sizeof((*nats.Msg)(nil))), true))
		if got := byName["concurrent NATS client request bookkeeping"]; got <= minRespChans {
			t.Errorf("NATS request bookkeeping %d must cover %d response channels of cap %d plus inbox strings and respMap", got, RefreshReadsPerRoute, nats.RequestChanLen)
		}
		minLate := uint64(RefreshReadsPerRoute) * allocationRound((encoded*4+2)/3+4096, false)
		if got := byName["failed-scan late replies"]; got <= minLate {
			t.Errorf("failed-scan late replies %d must exceed %d raw reply buffers", got, minLate)
		}
		// Direct Store.refreshRoute path (includeTimer=false) must charge both
		// routes' fixed pool state and concurrent-read terms.
		without := DeriveIndexMemory(nil, [2]int{}, false)
		if got, want := without.RefreshBound(listed, encoded, materialized)-without.Retained(), 2*sum; got != want {
			t.Fatalf("direct refresh bound delta = %d, want 2 * route terms (%d)", got, want)
		}
		// Scaling check: +delta materialized per read adds 2*RefreshReadsPerRoute*delta.
		const delta uint64 = 1024
		if got, want := without.RefreshBound(listed, encoded, materialized+delta)-without.RefreshBound(listed, encoded, materialized), 2*uint64(RefreshReadsPerRoute)*delta; got != want {
			t.Fatalf("materialized delta scaled by %d, want %d (2 * RefreshReadsPerRoute * delta)", got, want)
		}
	})
}

// Gob matches struct fields by name, not the writer's type name or complete
// field list. The wire value holds only the fields this minimal record sets.
func trimmedHeldWire(r Record) any {
	value := reflect.ValueOf(r.Delivery)
	var fields []reflect.StructField
	for _, name := range []string{"Route", "Attempt", "SenderID", "Received", "Digest", "Size", "Object"} {
		field := value.FieldByName(name)
		if !field.IsZero() {
			fields = append(fields, reflect.StructField{Name: name, Type: field.Type()})
		}
	}
	d := reflect.New(reflect.StructOf(fields)).Elem()
	for _, field := range fields {
		d.FieldByName(field.Name).Set(value.FieldByName(field.Name))
	}
	wire := reflect.New(reflect.StructOf([]reflect.StructField{{Name: "Delivery", Type: d.Type()}})).Elem()
	wire.Field(0).Set(d)
	return wire.Interface()
}

func trimmedHeldRecord(t *testing.T, r Record) []byte {
	t.Helper()
	var b bytes.Buffer
	if err := gob.NewEncoder(&b).Encode(trimmedHeldWire(r)); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// encodeTwice writes v twice on one gob.Encoder. The first write is a whole
// stream, as a fresh encoder writes it: v's type descriptors and its value.
// The second sends no descriptor again, so its length is v's value message alone.
func encodeTwice(t *testing.T, v any) (stream []byte, value int) {
	t.Helper()
	var b bytes.Buffer
	enc := gob.NewEncoder(&b)
	if err := enc.Encode(v); err != nil {
		t.Fatal(err)
	}
	n := b.Len()
	if err := enc.Encode(v); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()[:n:n], b.Len() - n
}

// smallestHeldRecord is the shortest delivery the receiver's writer accepts
// (Delivery.Message), as Hold stores it: an object-backed delivery carries a
// real body above the inline limit until Message accepts it, then keeps only
// its object's metadata.
func smallestHeldRecord(t *testing.T, route delivery.Route, sender string, object bool) (Record, delivery.Identity) {
	t.Helper()
	var body []byte
	if object {
		body = make([]byte, delivery.InlineLimit+1)
	}
	sum := sha256.Sum256(body)
	d := delivery.Delivery{Route: route, SenderID: sender, Attempt: "a",
		Received: time.Date(1, 1, 1, 0, 0, 0, 1, time.UTC), Digest: hex.EncodeToString(sum[:]),
		Size: int64(len(body)), Body: body}
	identity, err := delivery.NewIdentity(d.Route, d.SenderID, d.Digest)
	if err != nil {
		t.Fatalf("shortest receipt identity is invalid: %v", err)
	}
	if object {
		d.Object = delivery.ObjectName(identity, d.Attempt)
	}
	if _, err := d.Message(); err != nil {
		t.Fatalf("shortest receipt is invalid: %v", err)
	}
	if object {
		d.Body = nil // Hold stores an object's metadata, not its body.
	}
	return Record{Delivery: d}, identity
}

func TestMinimumEncodedRecordBytesCoversTrimmedRecords(t *testing.T) {
	t.Parallel()
	inline, object := MinimumEncodedRecordBytes()
	for _, row := range []struct {
		route  delivery.Route
		sender string
	}{
		{delivery.GitHub, "a"},
		{delivery.Slack, "a"},
		{delivery.Slack, ""},
	} {
		for _, objectBacked := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/sender=%q/object=%t", row.route, row.sender, objectBacked), func(t *testing.T) {
				r, identity := smallestHeldRecord(t, row.route, row.sender, objectBacked)
				full, err := encode(r)
				if err != nil {
					t.Fatal(err)
				}
				floor := inline
				if objectBacked {
					floor = object
				}
				for name, wire := range map[string]any{"writer": r, "trimmed": trimmedHeldWire(r)} {
					stream, value := encodeTwice(t, wire)
					if name == "writer" && !bytes.Equal(stream, full) {
						t.Fatal("the writer's first gob write is not the stream encode stores")
					}
					decoded, err := decodeRecord(Key(identity), stream)
					if err != nil {
						t.Fatalf("%s minimal record refused: %v", name, err)
					}
					if !reflect.DeepEqual(decoded, r) {
						t.Fatalf("%s lost required fields: %+v", name, decoded)
					}
					// Descriptors can be most of a short stream. Only the value
					// message shows a floor that counts more than the record holds.
					if floor == 0 || floor > uint64(value) || floor > uint64(len(stream)) {
						t.Errorf("%s floor %d exceeds its %d-byte value message or %d-byte stream", name, floor, value, len(stream))
					}
					t.Logf("%s: stream=%d value=%d floor=%d", name, len(stream), value, floor)
				}
			})
		}
	}
	const bucketBytes = 2500 << 20
	if want := uint64(bucketBytes) / min(inline, object); MaximumHeldPopulation(bucketBytes) != want {
		t.Fatal("the population bound does not use the smaller required-field floor")
	}
	t.Logf("inline floor=%d object floor=%d maximum population=%d", inline, object, MaximumHeldPopulation(bucketBytes))
}
