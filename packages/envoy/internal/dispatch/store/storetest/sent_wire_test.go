package storetest

import (
	"bufio"
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/testcleanup"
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

// wireLine is one line of a capture: the bytes of one write of the client ("C") or one read of the
// server's answers ("S"), as hex.
type wireLine struct {
	Dir string `json:"dir"`
	Hex string `json:"hex"`
}

func readWire(t *testing.T, name string) []wireChunk {
	t.Helper()
	return readWireFile(t, filepath.Join("testdata", "wire", name+".jsonl"))
}

func readWireFile(t *testing.T, path string) []wireChunk {
	t.Helper()
	file, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = file.Close() }()
	var chunks []wireChunk
	scanner := bufio.NewScanner(file)
	// One line holds one whole read or write, which can pass the scanner's 64 KiB default.
	scanner.Buffer(nil, 64<<20)
	for line := 1; scanner.Scan(); line++ {
		var chunk wireLine
		if err := json.Unmarshal(scanner.Bytes(), &chunk); err != nil {
			t.Fatalf("%s line %d: %v", path, line, err)
		}
		data, err := hex.DecodeString(chunk.Hex)
		if err != nil || len(data) == 0 || (chunk.Dir != "C" && chunk.Dir != "S") {
			t.Fatalf("%s line %d: invalid captured bytes (direction %q, length %d, error %v)", path, line, chunk.Dir, len(data), err)
		}
		chunks = append(chunks, wireChunk{chunk.Dir, data})
	}
	if err := scanner.Err(); err != nil {
		t.Fatalf("%s: %v", path, err)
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

// captureDirEnv names the directory captureWire writes the wire of each recorded connection to,
// and from which TestSentStatementsReadsTheCapturedWire replays it. Unset, nothing is captured
// and only testdata/wire is replayed.
const captureDirEnv = "CAPTURE_PG_WIRE_DIR"

// captureWire is the SentStoreOption that, while CAPTURE_PG_WIRE_DIR names a directory, writes
// there the bytes of each pool connection the recorded store opens, in testdata/wire's form:
// <test>.<connection>.jsonl, one line per write of the client and per read of the server's
// answers, in the order the connection made them. Once the connection has closed it writes beside
// it <test>.<connection>.trips.json, the exchanges the recorder read live from the same bytes
// (RoundTrips). After the test it fails on a capture it could not write and on a connection that
// never closed. Unset, it changes nothing.
//
// It wraps the recorder's own connection (sendingConn), which pgxpool's BeforeConnect hands it
// through each new connection's dial, so the bytes are those the server took and gave, and the
// connection's number is the recorder's.
func captureWire(t *testing.T) SentStoreOption {
	t.Helper()
	dir := os.Getenv(captureDirEnv)
	if dir == "" {
		return func(*pgxpool.Config) {}
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("make the capture directory: %v", err)
	}
	prefix := filepath.Join(dir, strings.Map(func(r rune) rune {
		if r == '-' || r == '_' || ('0' <= r && r <= '9') || ('a' <= r && r <= 'z') || ('A' <= r && r <= 'Z') {
			return r
		}
		return '-'
	}, t.Name()))
	captures := &wireCaptures{open: map[string]bool{}}
	// Registered before SentStore registers its pool's close, so it runs after that close, which
	// returns once every connection has closed.
	testcleanup.Add(t, func() {
		captures.mu.Lock()
		defer captures.mu.Unlock()
		for capture := range captures.open {
			t.Errorf("capture %s: its connection never closed, so its exchanges were not written", capture)
		}
		if err := errors.Join(captures.failed...); err != nil {
			t.Errorf("capture the wire: %v", err)
		}
	})
	return func(config *pgxpool.Config) {
		before := config.BeforeConnect
		config.BeforeConnect = func(ctx context.Context, connection *pgx.ConnConfig) error {
			if before != nil {
				if err := before(ctx, connection); err != nil {
					return err
				}
			}
			dial := connection.DialFunc
			connection.DialFunc = func(ctx context.Context, network, address string) (net.Conn, error) {
				dialed, err := dial(ctx, network, address)
				if err != nil {
					return nil, err
				}
				recorded, ok := dialed.(*sendingConn)
				if !ok {
					_ = dialed.Close()
					return nil, fmt.Errorf("the recorded dial answered a %T, not the recorder's connection", dialed)
				}
				// Nothing has been read or written on it yet, so its trip is the recorder's alone.
				base := fmt.Sprintf("%s.%d", prefix, recorded.trip.Connection)
				file, err := os.Create(base + ".jsonl")
				if err != nil {
					_ = dialed.Close()
					return nil, err
				}
				captures.mu.Lock()
				captures.open[base] = true
				captures.mu.Unlock()
				return &capturingConn{sendingConn: recorded, captures: captures, base: base, connection: recorded.trip.Connection, file: file}, nil
			}
			return nil
		}
	}
}

// wireCaptures is what captureWire's connections report to the test after it: each capture whose
// connection has not closed yet, and each failure to write one.
type wireCaptures struct {
	mu     sync.Mutex
	open   map[string]bool
	failed []error
}

// capturingConn writes each write and read of the recorder's connection it wraps to its capture
// (captureWire): a write before it reaches the server, so each answer to it comes later in the
// capture, and a read once it has returned.
type capturingConn struct {
	*sendingConn
	captures   *wireCaptures
	base       string
	connection int
	writing    sync.Mutex // Guards file and err; the recorder's own mu is sendingConn's.
	file       *os.File
	err        error
	closed     sync.Once
}

func (c *capturingConn) Write(p []byte) (int, error) {
	c.capture("C", p)
	return c.sendingConn.Write(p)
}

func (c *capturingConn) Read(p []byte) (int, error) {
	n, err := c.sendingConn.Read(p)
	c.capture("S", p[:n])
	return n, err
}

func (c *capturingConn) capture(direction string, p []byte) {
	if len(p) == 0 {
		return
	}
	line, err := json.Marshal(wireLine{Dir: direction, Hex: hex.EncodeToString(p)})
	c.writing.Lock()
	defer c.writing.Unlock()
	if c.err != nil {
		return
	}
	if err == nil {
		_, err = c.file.Write(append(line, '\n'))
	}
	c.err = err
}

func (c *capturingConn) Close() error {
	err := c.sendingConn.Close()
	c.closed.Do(c.finish)
	return err
}

// finish closes the capture and writes beside it the exchanges the recorder read on this
// connection, which has closed and reads nothing more.
func (c *capturingConn) finish() {
	var trips []RoundTrip
	for _, trip := range c.recorder.RoundTrips() {
		if trip.Connection == c.connection {
			trips = append(trips, trip)
		}
	}
	c.writing.Lock()
	failed := errors.Join(c.err, c.file.Close())
	c.writing.Unlock()
	if failed == nil {
		var data []byte
		if data, failed = json.MarshalIndent(trips, "", "\t"); failed == nil {
			failed = os.WriteFile(c.base+".trips.json", append(data, '\n'), 0o644)
		}
	}
	c.captures.mu.Lock()
	defer c.captures.mu.Unlock()
	delete(c.captures.open, c.base)
	if failed != nil {
		c.captures.failed = append(c.captures.failed, fmt.Errorf("%s: %w", c.base, failed))
	}
}

// comparableTrips is trips as a capture's trips file keeps them: what JSON holds of each exchange
// (no bound value), with no connection number, which counts the connections of one recorder.
func comparableTrips(t *testing.T, trips []RoundTrip) []byte {
	t.Helper()
	trips = slices.Clone(trips)
	for i := range trips {
		trips[i].Connection = 0
	}
	data, err := json.Marshal(trips)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// splits is each offset at which a replay of chunks cuts one read or write in two: 0, the intact
// capture, and each offset inside a chunk, since the boundaries between chunks already exist.
func splits(chunks []wireChunk) []int {
	offsets := []int{0}
	offset := 0
	for _, chunk := range chunks {
		for split := 1; split < len(chunk.bytes); split++ {
			offsets = append(offsets, offset+split)
		}
		offset += len(chunk.bytes)
	}
	return offsets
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
	bindFailure := wantTrip{kind: RoundTripSync, executed: []string{batchFirst}, refused: []RefusedStatement{{SQL: bindRefused, Phase: RefusalBind, Code: pgerrcode.DivisionByZero}}}
	parseFailure := []RefusedStatement{{SQL: parseRefused, Phase: RefusalParse, Code: pgerrcode.UndefinedTable}}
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
			{kind: RoundTripSync, executed: []string{batchFirst, executeFails}, codes: []string{"", pgerrcode.DivisionByZero}},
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
		{name: "describe-refused", trips: []wantTrip{{kind: RoundTripSync, refused: []RefusedStatement{{Phase: RefusalDescribe, Code: pgerrcode.InvalidSQLStatementName}}}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			chunks := readWire(t, tc.name)
			for _, split := range splits(chunks) {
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
	// With CAPTURE_PG_WIRE_DIR set, each capture captureWire wrote there is replayed too, cut at
	// every offset, and must read again the exchanges the recorder read live from the same bytes.
	if dir := os.Getenv(captureDirEnv); dir != "" {
		t.Run("captured", func(t *testing.T) {
			t.Parallel()
			captures, err := filepath.Glob(filepath.Join(dir, "*.jsonl"))
			if err != nil || len(captures) == 0 {
				t.Fatalf("%s=%s holds no capture (%v): run a test that passes captureWire with it set first", captureDirEnv, dir, err)
			}
			for _, capture := range captures {
				base := strings.TrimSuffix(capture, ".jsonl")
				t.Run(filepath.Base(base), func(t *testing.T) {
					t.Parallel()
					chunks := readWireFile(t, capture)
					data, err := os.ReadFile(base + ".trips.json")
					if err != nil {
						t.Fatalf("the exchanges read live: %v", err)
					}
					var live []RoundTrip
					if err := json.Unmarshal(data, &live); err != nil {
						t.Fatalf("%s.trips.json: %v", base, err)
					}
					if len(live) == 0 || live[0].Kind != RoundTripStartup {
						t.Fatalf("%s.trips.json: got %+v, want the connection's startup first", base, live)
					}
					want := comparableTrips(t, live)
					for _, split := range splits(chunks) {
						sent, err := replayWire(capture, chunks, split)
						if err != nil {
							t.Fatalf("split at %d: %v", split, err)
						}
						if got := comparableTrips(t, sent.RoundTrips()); !bytes.Equal(got, want) {
							t.Fatalf("split at %d: the replay read the exchanges\n%s\nwant those read live\n%s", split, got, want)
						}
					}
				})
			}
		})
	}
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
	want := wantTrip{kind: RoundTripSync, executed: []string{batchFirst}, refused: []RefusedStatement{{SQL: bindRefused, Phase: RefusalBind, Code: pgerrcode.DivisionByZero}}}
	suffix := sent.RoundTripsSince(count - 1)
	if len(suffix) != 1 {
		t.Fatalf("recorded %d exchanges after the penultimate exchange, want 1", len(suffix))
	}
	checkTrip(t, 0, count-1, suffix[0], want)
	suffix[0].Statements[0].SQL = ""
	suffix[0].Refused[0].SQL = ""
	checkTrip(t, 0, count-1, sent.RoundTripsSince(count - 1)[0], want)
}
