package querycapture

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

func TestCaptureRejectsUnapprovedArguments(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		sql string
		args []any
	}{
		{"unknown SQL", "select $1::text /* secret SQL */", []any{"PRIVATE-SENTINEL"}},
		{"wrong positional type", "select coalesce(max(id), 0) from events", []any{"PRIVATE-SENTINEL"}},
		{"rewriter", "select coalesce(max(id), 0) from events", []any{pgx.NamedArgs{"secret": "PRIVATE-SENTINEL"}}},
		{"unestablished option", "select coalesce(max(id), 0) from events", []any{pgx.QueryResultFormats{1}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var sink bytes.Buffer
			c := newCapture(t, &sink)
			ctx := WithCall(Attach(context.Background(), c), Call{Caller: "r06.only"})
			ctx = c.TraceQueryStart(ctx, nil, pgx.TraceQueryStartData{SQL: tc.sql, Args: tc.args})
			c.TraceQueryEnd(ctx, nil, pgx.TraceQueryEndData{})
			if err := c.Close(); err == nil { t.Fatal("unapproved argument did not invalidate capture") }
			if strings.Contains(sink.String(), "PRIVATE-SENTINEL") || strings.Contains(sink.String(), "secret SQL") { t.Fatal("unsafe input escaped into output") }
			records := decodeRecords(t, sink.Bytes())
			for _, r := range records { if r.Query != nil && len(r.Query.Arguments) != 0 { t.Fatal("rejected arguments were retained") } }
		})
	}
}

func TestDisabledHelpersAllocateNothing(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	if got := testing.AllocsPerRun(100, func() {
		if Attach(ctx, nil) != ctx || WithAttempt(ctx) != ctx || WithCall(ctx, Call{Caller: "r06.only"}) != ctx || Carry(ctx, ctx) != ctx { panic("disabled helper replaced context") }
		Emit(ctx, Projection{})
		Lifecycle(ctx, LifeEvent{})
	}); got != 0 { t.Fatalf("disabled helper allocations = %v, want 0", got) }
}

func TestCaptureFreezesOrderedInputs(t *testing.T) {
	t.Parallel()
	for _, in := range [][]string{nil, {}, {"synthetic-b", "synthetic-a", "synthetic-b"}} {
		var sink bytes.Buffer
		c := newCapture(t, &sink)
		ctx := WithCall(Attach(context.Background(), c), Call{Caller: "synthetic.scope"})
		Emit(ctx, Projection{Scope: &ScopeProjection{Kind: ScopeDetail, Keys: in}})
		if len(in) != 0 { in[0] = "changed" }
		if err := c.Close(); err != nil { t.Fatal(err) }
		for _, r := range decodeRecords(t, sink.Bytes()) {
			if r.Projection == nil { continue }
			got := r.Projection.Scope.Keys
			if (got == nil) != (in == nil) { t.Fatal("nil and empty scope collapsed") }
			if len(got) != 0 && strings.Join(got, ",") != "synthetic-b,synthetic-a,synthetic-b" { t.Fatalf("scope changed: %v", got) }
		}
	}
}

func TestCaptureFrameIntegrity(t *testing.T) {
	t.Parallel()
	r := Record{Version: SchemaVersion, CaptureID: "synthetic-capture", RunID: "synthetic-run", Build: "synthetic-build", Sequence: 1, At: time.Date(2026, 1, 2, 3, 4, 5, 123456789, time.UTC), Kind: RecordProjection,
		Projection: &Projection{Scope: &ScopeProjection{Kind: ScopeDetail, Keys: []string{strings.Repeat("synthetic-\"quoted\"-", 2000)}}}}
	lines, err := EncodeRecord(r, MaxFrameBytes)
	if err != nil { t.Fatal(err) }
	if len(lines) < 2 { t.Fatal("large record was not chunked") }
	for _, line := range lines {
		if len(line) > MaxFrameBytes { t.Fatalf("escaped line has %d bytes", len(line)) }
		if _, capture, err := DecodeFrame(strings.TrimSuffix(string(line), "\n")); err != nil || !capture { t.Fatalf("frame: capture=%v err=%v", capture, err) }
		cut := line[:len(line)-10]
		if _, _, err := DecodeFrame(string(cut)); err == nil { t.Fatal("truncated frame accepted") }
		mutated := bytes.Replace(line, []byte("synthetic-capture"), []byte("synthetic-replace"), 1)
		if bytes.Equal(mutated, line) { mutated = bytes.Clone(line); mutated[10] ^= 1 }
		if _, _, err := DecodeFrame(strings.TrimSuffix(string(mutated), "\n")); err == nil { t.Fatal("changed frame accepted") }
	}
}

func TestCaptureSinkFailure(t *testing.T) {
	t.Parallel()
	c := newCapture(t, failingSink{})
	ctx := WithCall(Attach(context.Background(), c), Call{Caller: "r06.only"})
	ctx = c.TraceQueryStart(ctx, nil, pgx.TraceQueryStartData{SQL: "select coalesce(max(id), 0) from events"})
	c.TraceQueryEnd(ctx, nil, pgx.TraceQueryEndData{})
	if err := c.Close(); err == nil { t.Fatal("sink loss did not invalidate capture") }
	if strings.Contains(c.Err().Error(), "PRIVATE-SINK-ERROR") { t.Fatal("sink error text leaked") }
}

type failingSink struct{}
func (failingSink) Write([]byte) (int, error) { return 0, errors.New("PRIVATE-SINK-ERROR") }

func newCapture(t *testing.T, w interface{ Write([]byte) (int, error) }) *Capture {
	t.Helper()
	c, err := New(Config{CaptureID: "synthetic-capture", RunID: "synthetic-run", Build: "synthetic-build", Writer: w})
	if err != nil { t.Fatal(err) }
	return c
}

func decodeRecords(t *testing.T, data []byte) []Record {
	t.Helper()
	var records []Record
	var raw []byte
	for _, line := range bytes.Split(bytes.TrimSpace(data), []byte{'\n'}) {
		frame, capture, err := DecodeFrame(string(line))
		if err != nil { t.Fatal(err) }
		if !capture { continue }
		part, err := decodeFrameData(frame)
		if err != nil { t.Fatal(err) }
		raw = append(raw, part...)
		if frame.Part != frame.Parts { continue }
		var record Record
		if err := json.Unmarshal(raw, &record); err != nil { t.Fatal(err) }
		records = append(records, record)
		raw = nil
	}
	return records
}
