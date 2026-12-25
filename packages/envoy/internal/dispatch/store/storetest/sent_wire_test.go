package storetest

import (
	"bufio"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const (
	batchFirst     = "select $1::int + 1"
	batchSecond    = "select $1::text || 'b'"
	batchThird     = "select generate_series(1, $1::int)"
	batchSkipped   = "select $1::int + 3"
	bindRefused    = "select 1 / $1::int"
	executeFails   = "select 1 / (x - 2) from generate_series(1, $1::int) x"
	parseRefused   = "select x from p7291_no_such_table where x = $1::int"
	unpreparedRead = "select $1::int * 2"
	textArrayRead  = "select cardinality($1::text[])"
	uuidArrayRead  = "select cardinality($1::uuid[])"
)

var (
	batchSQL = []string{batchFirst, batchSecond, batchThird}
	words    = []string{"a", "b,c", `d"e`, "f g"}
	ids      = []string{"0b6f6c43-56c6-4c0e-9a3e-1c2d3e4f5a6b", "1c7a7d54-67d7-4d1f-8b4f-2d3e4f5a6b7c"}
)

type wireChunk struct {
	direction string
	bytes     []byte
}

func readWire(t *testing.T, name string) []wireChunk {
	t.Helper()
	file, err := os.Open(filepath.Join("testdata", "wire", name+".jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = file.Close() }()
	var chunks []wireChunk
	scanner := bufio.NewScanner(file)
	for line := 1; scanner.Scan(); line++ {
		var chunk struct {
			Dir string
			Hex string
		}
		if err := json.Unmarshal(scanner.Bytes(), &chunk); err != nil {
			t.Fatalf("%s line %d: %v", name, line, err)
		}
		data, err := hex.DecodeString(chunk.Hex)
		if err != nil || len(data) == 0 || (chunk.Dir != "C" && chunk.Dir != "S") {
			t.Fatalf("%s line %d: invalid captured bytes (direction %q, length %d, error %v)", name, line, chunk.Dir, len(data), err)
		}
		chunks = append(chunks, wireChunk{chunk.Dir, data})
	}
	if err := scanner.Err(); err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return chunks
}

// replayWire preserves the captured order of the two directions. A positive split adds one
// read or write boundary at that byte offset in the capture.
func replayWire(name string, chunks []wireChunk, split int) (*SentStatements, error) {
	sent := &SentStatements{}
	conn := newSendingConn(nil, sent)
	for _, chunk := range chunks {
		feed := conn.readWritten
		if chunk.direction == "S" {
			feed = conn.readAnswered
		}
		if 0 < split && split < len(chunk.bytes) {
			feed(chunk.bytes[:split])
			feed(chunk.bytes[split:])
		} else {
			feed(chunk.bytes)
		}
		split -= len(chunk.bytes)
	}
	if blind := sent.Blind(); len(blind) != 0 {
		return nil, fmt.Errorf("%s: recorder could not read %v", name, blind)
	}
	if len(conn.written)+len(conn.answered) != 0 {
		return nil, fmt.Errorf("%s: capture ends inside a message (%d client bytes, %d server bytes)", name, len(conn.written), len(conn.answered))
	}
	return sent, nil
}

type wantTrip struct {
	kind     RoundTripKind
	prepared []string
	executed []string
	closes   int
	refused  []RefusedStatement
	// An empty code means success. These codes, when given, follow executed in order.
	codes []string
}

func checkTrip(t *testing.T, split, index int, got RoundTrip, want wantTrip) {
	t.Helper()
	if got.Kind != want.kind || !slices.Equal(got.Prepared, want.prepared) || got.Closes != want.closes || !slices.Equal(got.Refused, want.refused) {
		t.Fatalf("split at %d, exchange %d: kind %q, prepared %q, closed %d, refused %+v; want %q, %q, %d, %+v",
			split, index, got.Kind, got.Prepared, got.Closes, got.Refused, want.kind, want.prepared, want.closes, want.refused)
	}
	if len(got.Statements) != len(want.executed) {
		t.Fatalf("split at %d, exchange %d: executed %+v, want %q", split, index, got.Statements, want.executed)
	}
	for i, statement := range got.Statements {
		var code string
		if i < len(want.codes) {
			code = want.codes[i]
		}
		if statement.SQL != want.executed[i] || statement.Code != code || statement.Failed != (code != "") {
			t.Fatalf("split at %d, exchange %d statement %d: %q (failed %v, code %q), want %q (code %q)",
				split, index, i, statement.SQL, statement.Failed, statement.Code, want.executed[i], code)
		}
	}
}

// Each JSONL line holds one client-to-server or server-to-client byte chunk,
// in capture order, with the bytes encoded as hex.
func TestSentStatementsReadsTheCapturedWire(t *testing.T) {
	t.Parallel()
	prepare := func(sql ...string) wantTrip { return wantTrip{kind: RoundTripSync, prepared: sql} }
	execute := func(sql ...string) wantTrip { return wantTrip{kind: RoundTripSync, executed: sql} }
	simple := func(sql string) wantTrip { return wantTrip{kind: RoundTripSimple, executed: []string{sql}} }
	const wide = "select repeat('x', $1::int)"
	const functionOID = "select 'int4pl(int4,int4)'::regprocedure::oid"
	batch := execute(batchSQL...)
	bindFailure := wantTrip{kind: RoundTripSync, executed: []string{batchFirst}, refused: []RefusedStatement{{SQL: bindRefused, Phase: RefusalBind, Code: "22012"}}}
	parseFailure := []RefusedStatement{{SQL: parseRefused, Phase: RefusalParse, Code: "42P01"}}
	for _, tc := range []struct {
		name   string
		trips  []wantTrip
		array  []string
		format int16
	}{
		{name: "batch-new-then-warm", trips: []wantTrip{prepare(batchSQL...), batch, batch}},
		{name: "queryrow-unprepared", trips: []wantTrip{prepare(unpreparedRead), execute(unpreparedRead)}},
		{name: "simple-select-1", trips: []wantTrip{simple("select 1")}},
		{name: "batch-bind-refused", trips: []wantTrip{
			prepare(batchFirst, bindRefused, batchSkipped), bindFailure, {kind: RoundTripSync, closes: 3},
			prepare(batchFirst, bindRefused, batchSkipped), bindFailure,
		}},
		{name: "batch-execute-fails", trips: []wantTrip{
			prepare(batchFirst, executeFails, batchSkipped),
			{kind: RoundTripSync, executed: []string{batchFirst, executeFails}, codes: []string{"", "22012"}},
		}},
		{name: "ping", trips: []wantTrip{simple(PoolPing)}},
		{name: "one-trip-unnamed", trips: []wantTrip{{kind: RoundTripSync, prepared: batchSQL, executed: batchSQL}}},
		{name: "batch-after-discard-all", trips: []wantTrip{prepare(batchSQL...), batch, simple("discard all"), simple("deallocate all"), prepare(batchSQL...), batch}},
		{name: "wide-value", trips: []wantTrip{prepare(wide), execute(wide)}},
		{name: "bind-text-array-binary", trips: []wantTrip{prepare(textArrayRead), execute(textArrayRead)}, array: words, format: 1},
		{name: "bind-text-array-text", trips: []wantTrip{{kind: RoundTripSync, prepared: []string{textArrayRead}, executed: []string{textArrayRead}}}, array: words},
		{name: "bind-uuid-array-binary", trips: []wantTrip{prepare(uuidArrayRead), execute(uuidArrayRead)}, array: ids, format: 1},
		{name: "bind-uuid-array-described-text", trips: []wantTrip{prepare(uuidArrayRead), execute(uuidArrayRead)}, array: ids},
		{name: "bind-uuid-array-text", trips: []wantTrip{{kind: RoundTripSync, prepared: []string{uuidArrayRead}, executed: []string{uuidArrayRead}}}, array: ids},
		{name: "batch-parse-refused", trips: []wantTrip{{kind: RoundTripSync, prepared: []string{batchFirst}, refused: parseFailure}}},
		{name: "one-trip-parse-refused", trips: []wantTrip{{kind: RoundTripSync, prepared: []string{batchFirst}, executed: []string{batchFirst}, refused: parseFailure}}},
		{name: "function-call", trips: []wantTrip{prepare(functionOID), execute(functionOID), {kind: RoundTripFunction, executed: []string{"a call of the function with object id 177"}}}},
		{name: "describe-refused", trips: []wantTrip{{kind: RoundTripSync, refused: []RefusedStatement{{Phase: RefusalDescribe, Code: "26000"}}}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			chunks := readWire(t, tc.name)
			// Offset 0 is the intact capture. Boundaries between chunks
			// already exist, so only offsets inside a chunk add a new one.
			splits := []int{0}
			offset := 0
			for _, chunk := range chunks {
				for split := 1; split < len(chunk.bytes); split++ {
					splits = append(splits, offset+split)
				}
				offset += len(chunk.bytes)
			}
			for _, split := range splits {
				sent, err := replayWire(tc.name, chunks, split)
				if err != nil {
					t.Fatalf("split at %d: %v", split, err)
				}
				trips := sent.RoundTrips()
				if len(trips) != len(tc.trips)+1 {
					t.Fatalf("split at %d: got %d exchanges including startup, want %d: %+v", split, len(trips), len(tc.trips)+1, trips)
				}
				flat := sent.Statements()
				recorded := 0
				checkTrip(t, split, 0, trips[0], wantTrip{kind: RoundTripStartup})
				for i, trip := range trips {
					if trip.ApplicationName != "wire-capture" || trip.Connection != trips[0].Connection {
						t.Fatalf("split at %d, exchange %d: got application %q on connection %d, want wire-capture on %d", split, i, trip.ApplicationName, trip.Connection, trips[0].Connection)
					}
					if i != 0 {
						checkTrip(t, split, i, trip, tc.trips[i-1])
					}
					for _, want := range trip.Statements {
						if recorded == len(flat) {
							t.Fatalf("split at %d: Statements() is missing exchange %d's statement %+v", split, i, want)
						}
						got := flat[recorded]
						if got.SQL != want.SQL || got.Code != want.Code || got.Failed != want.Failed {
							t.Fatalf("split at %d: Statements()[%d] = %+v, want %+v", split, recorded, got, want)
						}
						recorded++
					}
				}
				if len(flat) != recorded {
					t.Fatalf("split at %d: Statements() has extra entries: %+v", split, flat[recorded:])
				}
				if tc.array != nil {
					statement := flat[recorded-1]
					got, ok := statement.Strings(0)
					if !ok || !slices.Equal(got, tc.array) || statement.format(0) != tc.format {
						t.Fatalf("split at %d: bound array = %q (%v) in format %d, want %q in format %d", split, got, ok, statement.format(0), tc.array, tc.format)
					}
				}
				if tc.name == "wide-value" || tc.name == "batch-execute-fails" {
					statement := flat[recorded-1]
					wantBytes := 9000
					if tc.name == "batch-execute-fails" {
						wantBytes = 4 // The binary int4 answered before division by zero.
					}
					if statement.Rows != 1 || statement.MaxColumnBytes != wantBytes {
						t.Fatalf("split at %d: got %d rows, longest column %d bytes; want 1 row and %d bytes", split, statement.Rows, statement.MaxColumnBytes, wantBytes)
					}
				}
			}
		})
	}
	t.Run("truncated", func(t *testing.T) {
		t.Parallel()
		const name = "wide-value"
		chunks := readWire(t, name)
		// The final two reads are the end of the server answer and the client's Terminate.
		chunks = chunks[:len(chunks)-2] // Leave only the first read of the wide DataRow.
		if _, err := replayWire(name, chunks, 0); err == nil || !strings.Contains(err.Error(), name+": capture ends inside a message") {
			t.Fatalf("truncated %s: got %v, want an incomplete message error naming the capture", name, err)
		}
	})
}

func TestSentStatementsWireFixtures(t *testing.T) {
	t.Parallel()
	const fixture = "batch-bind-refused"
	sent, err := replayWire(fixture, readWire(t, fixture), 0)
	if err != nil {
		t.Fatal(err)
	}
	const count = 6 // startup, prepare, refusal, close, prepare, refusal
	if got := sent.RoundTripCount(); got != count {
		t.Fatalf("recorded %d exchanges, want %d", got, count)
	}
	if got := sent.RoundTripsSince(count); len(got) != 0 {
		t.Fatalf("recorded unexpected exchanges after the end: %+v", got)
	}
	want := wantTrip{kind: RoundTripSync, executed: []string{batchFirst}, refused: []RefusedStatement{{SQL: bindRefused, Phase: RefusalBind, Code: "22012"}}}
	suffix := sent.RoundTripsSince(count - 1)
	if len(suffix) != 1 {
		t.Fatalf("recorded %d exchanges after the penultimate exchange, want 1", len(suffix))
	}
	checkTrip(t, 0, count-1, suffix[0], want)
	suffix[0].Statements[0].SQL = ""
	suffix[0].Refused[0].SQL = ""
	checkTrip(t, 0, count-1, sent.RoundTripsSince(count - 1)[0], want)
}
