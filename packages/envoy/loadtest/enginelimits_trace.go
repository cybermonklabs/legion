package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	exptrace "golang.org/x/exp/trace"

	"github.com/sjawhar/envoy/internal/dispatch/mdengine"
)

// The engine calls a room's gate is held across (README.md, "The Markdown engine's costs and
// limits"). Dispatch times each engine call in an execution-trace region on the goroutine that
// makes it, and writes a log where a goroutine takes and releases a room's writer or close gate
// (mdengine/trace.go). The drive takes such a trace across one more round of a document's writes
// and reads each call's time, and whether the goroutine that made it held a gate the whole time,
// out of it.

// elTraced begins the op of each request of the traced round, which tracing slows: its rows stand
// apart from the untraced samples' write times.
const elTraced = "traced "

// The gate a call was made under, beside the gate kinds it was made under (mdengine.WriterGate,
// mdengine.CloseGate): none, or one the trace cannot vouch for either way.
const (
	elGateNone         = "none"
	elGateUnattributed = "unattributed"
)

// elEngineCall is one engine call a trace holds: its op, its gate (the kinds of every gate its
// goroutine took before it began and released after it ended, joined with "+"; elGateNone; or
// elGateUnattributed where a gate the trace holds only part of stood on its goroutine across it),
// its goroutine, its start and end on the trace's clock, and its time. OtherHeld is whether
// another goroutine held a gate at any moment of it.
type elEngineCall struct {
	Op        string  `json:"op"`
	Gate      string  `json:"gate"`
	OtherHeld bool    `json:"other_goroutine_held_a_gate"`
	Goroutine int64   `json:"goroutine"`
	StartNs   int64   `json:"start_ns"`
	EndNs     int64   `json:"end_ns"`
	ElapsedMs float64 `json:"elapsed_ms"`
}

// elEngineTrace is the trace of one document's traced round: the trace file beside
// engine-limits.json, how long it ran, each complete engine call it holds, and why any call or gate
// it holds only part of, or a gate that crossed goroutines, is left out of the gate-held calls.
type elEngineTrace struct {
	Doc         string         `json:"doc"`
	Bytes       int            `json:"bytes"`
	File        string         `json:"file"`
	Seconds     int            `json:"seconds"`
	Calls       []elEngineCall `json:"calls"`
	Diagnostics []string       `json:"diagnostics,omitempty"`
	Error       string         `json:"error,omitempty"`
}

// elTraceGate is one holding of a gate a trace holds: the goroutines and moments of its take and
// release, a zero moment for an end the trace does not hold.
type elTraceGate struct {
	id, kind, room        string
	taker, releaser       exptrace.GoID
	taken, released       exptrace.Time
	hasTaken, hasReleased bool
}

// paired is whether the trace holds both ends of the holding, on one goroutine.
func (g *elTraceGate) paired() bool {
	return g.hasTaken && g.hasReleased && g.taker == g.releaser
}

// covers is whether the holding stood on goroutine for the whole of [start, end].
func (g *elTraceGate) covers(goroutine exptrace.GoID, start, end exptrace.Time) bool {
	return g.paired() && g.taker == goroutine && g.taken <= start && end <= g.released
}

// touches is whether a goroutine of the holding's either end is goroutine, and the part of the
// holding the trace holds meets [start, end]: from its take, or the trace's start, to its release,
// or the trace's end.
func (g *elTraceGate) touches(goroutine exptrace.GoID, start, end exptrace.Time) bool {
	if !(g.hasTaken && g.taker == goroutine) && !(g.hasReleased && g.releaser == goroutine) {
		return false
	}
	return (!g.hasTaken || g.taken <= end) && (!g.hasReleased || start <= g.released)
}

// overlaps is whether the holding stood, on another goroutine than goroutine, at a moment of
// [start, end].
func (g *elTraceGate) overlaps(goroutine exptrace.GoID, start, end exptrace.Time) bool {
	if g.hasTaken && g.taker == goroutine {
		return false
	}
	return (!g.hasTaken || g.taken <= end) && (!g.hasReleased || start <= g.released)
}

// elReadEngineTrace reads an execution trace into its engine calls. A gate's take and release pair
// by the id they both carry, never by order: one transaction holds the writer slot of each
// document it writes and lets them go in the order it took them. A call is under a gate only where
// the trace holds the gate's take and release on the call's own goroutine around the whole call;
// a holding whose release is on another goroutine than its take, or whose take or release the
// trace lacks, leaves every call on either of its goroutines that it meets unattributed, and is
// named in the diagnostics.
func elReadEngineTrace(input io.Reader) (calls []elEngineCall, diagnostics []string, err error) {
	reader, err := exptrace.NewReader(input)
	if err != nil {
		return nil, nil, err
	}
	type begun struct {
		op string
		at exptrace.Time
	}
	open := map[exptrace.GoID][]begun{}
	byID := map[string]*elTraceGate{}
	var gates []*elTraceGate
	var goroutines []exptrace.GoID
	for {
		event, err := reader.ReadEvent()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, nil, err
		}
		goroutine, at := event.Goroutine(), event.Time()
		switch event.Kind() {
		case exptrace.EventRegionBegin:
			if op, ok := strings.CutPrefix(event.Region().Type, mdengine.CallRegion); ok {
				open[goroutine] = append(open[goroutine], begun{op, at})
			}
		case exptrace.EventRegionEnd:
			op, ok := strings.CutPrefix(event.Region().Type, mdengine.CallRegion)
			if !ok {
				continue
			}
			stack := open[goroutine]
			if len(stack) == 0 || stack[len(stack)-1].op != op {
				diagnostics = append(diagnostics, fmt.Sprintf("a %s call on goroutine %d began before the trace did", op, goroutine))
				continue
			}
			start := stack[len(stack)-1]
			open[goroutine] = stack[:len(stack)-1]
			calls = append(calls, elEngineCall{Op: op, Goroutine: int64(goroutine), StartNs: int64(start.at), EndNs: int64(at),
				ElapsedMs: float64(at.Sub(start.at)) / float64(time.Millisecond)})
			goroutines = append(goroutines, goroutine)
		case exptrace.EventLog:
			log := event.Log()
			taken := log.Category == mdengine.GateTaken
			if !taken && log.Category != mdengine.GateReleased {
				continue
			}
			fields := strings.SplitN(log.Message, " ", 3)
			if len(fields) != 3 {
				return nil, nil, fmt.Errorf("a gate log %q is not <id> <gate> <room>", log.Message)
			}
			id := fields[0]
			gate := byID[id]
			if gate == nil || id == "0" {
				gate = &elTraceGate{id: id, kind: fields[1], room: fields[2]}
				gates = append(gates, gate)
				if id != "0" {
					byID[id] = gate
				}
			}
			if taken {
				if gate.hasTaken {
					return nil, nil, fmt.Errorf("the gate holding %s is taken twice", id)
				}
				gate.taker, gate.taken, gate.hasTaken = goroutine, at, true
			} else {
				if gate.hasReleased {
					return nil, nil, fmt.Errorf("the gate holding %s is released twice", id)
				}
				gate.releaser, gate.released, gate.hasReleased = goroutine, at, true
			}
		}
	}
	for goroutine, stack := range open {
		for _, start := range stack {
			diagnostics = append(diagnostics, fmt.Sprintf("a %s call on goroutine %d ended after the trace did", start.op, goroutine))
		}
	}
	for _, gate := range gates {
		switch {
		case !gate.hasTaken:
			diagnostics = append(diagnostics, fmt.Sprintf("the %s gate of %s released on goroutine %d was taken before the trace began", gate.kind, gate.room, gate.releaser))
		case !gate.hasReleased:
			diagnostics = append(diagnostics, fmt.Sprintf("the %s gate of %s taken on goroutine %d was released after the trace ended", gate.kind, gate.room, gate.taker))
		case gate.taker != gate.releaser:
			diagnostics = append(diagnostics, fmt.Sprintf("the %s gate of %s was taken on goroutine %d and released on goroutine %d", gate.kind, gate.room, gate.taker, gate.releaser))
		}
	}
	for i := range calls {
		call := &calls[i]
		goroutine, start, end := goroutines[i], exptrace.Time(call.StartNs), exptrace.Time(call.EndNs)
		var kinds []string
		unattributed := false
		for _, gate := range gates {
			switch {
			case gate.covers(goroutine, start, end):
				if !slices.Contains(kinds, gate.kind) {
					kinds = append(kinds, gate.kind)
				}
			case !gate.paired() && gate.touches(goroutine, start, end):
				unattributed = true
			}
			if gate.overlaps(goroutine, start, end) {
				call.OtherHeld = true
			}
		}
		slices.Sort(kinds)
		switch {
		case unattributed:
			call.Gate = elGateUnattributed
		case len(kinds) == 0:
			call.Gate = elGateNone
		default:
			call.Gate = strings.Join(kinds, "+")
		}
	}
	slices.Sort(diagnostics)
	return calls, diagnostics, nil
}

// elTraceCapture is a trace the profiling listener is taking into a file, and the moment it ends.
type elTraceCapture struct {
	ends time.Time
	done chan error
}

// startTrace asks Dispatch's profiling listener for an execution trace of r.traceSeconds into
// path, and returns once Dispatch is tracing: the listener answers its headers only with the
// first bytes the started trace writes (net/http/pprof's Trace writes nothing before trace.Start).
func (r *elRun) startTrace(ctx context.Context, path string) (*elTraceCapture, error) {
	file, err := os.Create(path)
	if err != nil {
		return nil, err
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, r.pprof+"/debug/pprof/trace?seconds="+strconv.Itoa(r.traceSeconds), nil)
	if err != nil {
		_ = file.Close()
		return nil, err
	}
	asked := time.Now()
	response, err := r.client.Do(request)
	if err != nil {
		_ = file.Close()
		return nil, fmt.Errorf("ask %s for an execution trace: %w", r.pprof, err)
	}
	if response.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(response.Body, 1<<10))
		_ = response.Body.Close()
		_ = file.Close()
		return nil, fmt.Errorf("ask %s for an execution trace: %s %s", r.pprof, response.Status, body)
	}
	capture := &elTraceCapture{ends: asked.Add(time.Duration(r.traceSeconds) * time.Second), done: make(chan error, 1)}
	go func() {
		_, err := io.Copy(file, response.Body)
		capture.done <- errors.Join(err, response.Body.Close(), file.Close())
	}()
	return capture, nil
}

// traceDocument runs one more round of doc's writes, sample, with its room open, under an
// execution trace of Dispatch: the upload and the agent edit, made while a browser is in the room,
// then a browser update and its settlement. It keeps the trace beside engine-limits.json and its
// engine calls in engine_traces. The round's requests are measured and counted as every sample's
// are, under ops of their own (elTraced).
func (r *elRun) traceDocument(ctx context.Context, g *elGenerator, doc elDocument, sample int) error {
	result := elEngineTrace{Doc: doc.Name, Bytes: doc.Bytes, File: doc.Name + ".trace", Seconds: r.traceSeconds}
	defer func() { r.file.EngineTraces = append(r.file.EngineTraces, result) }()
	conn := r.openRoom(ctx, doc, sample, elTraced)
	if conn == nil {
		result.Error = "the room did not open, so no traced round ran"
		return nil
	}
	defer conn.close()
	r.quiet()
	path := filepath.Join(r.out, result.File)
	capture, err := r.startTrace(ctx, path)
	if err != nil {
		result.Error = err.Error()
		r.lg.Printf("%s: no traced round: %v", doc.Name, err)
		return nil
	}
	r.tracing = true
	rev, err := r.rewrite(ctx, g, doc, sample, elTraced)
	if err == nil && rev > 0 {
		if elRoomHolds(conn.ydoc, revisionToken(rev)) {
			r.settle(ctx, conn, doc, sample, elTraced)
		} else {
			r.measure(ctx, elTraced+"browser update settlement", doc, sample, func(context.Context) elAnswer {
				return elAnswer{err: fmt.Errorf("the room did not send the browser the traced edit's %s within %s", revisionToken(rev), elSettleMax)}
			})
		}
	}
	r.tracing = false
	finished := time.Now()
	if captureErr := <-capture.done; captureErr != nil {
		result.Error = captureErr.Error()
		return err
	}
	if finished.After(capture.ends) {
		result.Diagnostics = append(result.Diagnostics, fmt.Sprintf("the traced round ran %s past the trace's end, so the trace holds only part of it; raise -trace-seconds",
			finished.Sub(capture.ends).Round(time.Millisecond)))
	}
	file, openErr := os.Open(path)
	if openErr != nil {
		result.Error = openErr.Error()
		return err
	}
	defer file.Close()
	calls, diagnostics, readErr := elReadEngineTrace(bufio.NewReaderSize(file, 1<<20))
	if readErr != nil {
		result.Error = fmt.Sprintf("read %s: %v", result.File, readErr)
		return err
	}
	result.Calls, result.Diagnostics = calls, append(result.Diagnostics, diagnostics...)
	r.lg.Printf("%s: the traced round's trace holds %d engine calls, %d of them under a gate; %d diagnostics",
		doc.Name, len(calls), elHeldCalls(calls), len(result.Diagnostics))
	return err
}

// elHeldCalls is how many of calls were made under a gate.
func elHeldCalls(calls []elEngineCall) int {
	held := 0
	for _, call := range calls {
		if call.Gate != elGateNone && call.Gate != elGateUnattributed {
			held++
		}
	}
	return held
}

// elEngineCallSummary is the calls of one op under one gate in one document's trace: how many,
// and nearest-rank percentiles and the largest of their times.
type elEngineCallSummary struct {
	Doc  string  `json:"doc"`
	Op   string  `json:"op"`
	Gate string  `json:"gate"`
	N    int     `json:"n"`
	P50  float64 `json:"elapsed_ms_p50"`
	P95  float64 `json:"elapsed_ms_p95"`
	Max  float64 `json:"elapsed_ms_max"`
}

// elSummarizeEngineCalls is a row for each document, op and gate the traces hold a call of, in
// the order the traces first hold each.
func elSummarizeEngineCalls(traces []elEngineTrace) []elEngineCallSummary {
	var out []elEngineCallSummary
	for _, trace := range traces {
		type key struct{ op, gate string }
		var order []key
		elapsed := map[key][]float64{}
		for _, call := range trace.Calls {
			k := key{call.Op, call.Gate}
			if _, seen := elapsed[k]; !seen {
				order = append(order, k)
			}
			elapsed[k] = append(elapsed[k], call.ElapsedMs)
		}
		for _, k := range order {
			values := elapsed[k]
			slices.Sort(values)
			out = append(out, elEngineCallSummary{Doc: trace.Doc, Op: k.op, Gate: k.gate, N: len(values),
				P50: elRank(values, 50), P95: elRank(values, 95), Max: values[len(values)-1]})
		}
	}
	return out
}

func elEngineCallsMarkdown(b *strings.Builder, traces []elEngineTrace, summaries []elEngineCallSummary) {
	b.WriteString("\n## Engine calls while a room's gate is held\n\n")
	b.WriteString("One more round of each document's upload, agent edit and browser update settlement, with a browser in its room, under an execution trace of Dispatch. ")
	b.WriteString("A call is under a gate where the goroutine that made it took the room's writer slot or close gate before it began and released it after it ended; each call's time is in `engine_traces` and the trace files.\n\n")
	b.WriteString("| document | op | gate | calls | p50 ms | p95 ms | max ms |\n| --- | --- | --- | --- | --- | --- | --- |\n")
	for _, s := range summaries {
		fmt.Fprintf(b, "| %s | %s | %s | %d | %.3f | %.3f | %.3f |\n", s.Doc, s.Op, s.Gate, s.N, s.P50, s.P95, s.Max)
	}
	for _, trace := range traces {
		switch {
		case trace.Error != "":
			fmt.Fprintf(b, "\n%s: no reading: %s\n", trace.Doc, trace.Error)
		case len(trace.Calls) == 0:
			fmt.Fprintf(b, "\n%s: the trace holds no engine call, which is no reading of one: a build without the engine writes none.\n", trace.Doc)
		}
		for _, diagnostic := range trace.Diagnostics {
			fmt.Fprintf(b, "\n%s: %s.\n", trace.Doc, diagnostic)
		}
	}
}
