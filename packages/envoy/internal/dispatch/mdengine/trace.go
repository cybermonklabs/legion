package mdengine

import (
	"context"
	"runtime/trace"
	"strconv"
	"sync/atomic"
)

// An execution trace of the process (runtime/trace, served by net/http/pprof's
// /debug/pprof/trace) times each engine call in a region of its own, of type CallRegion and the
// call's op, on the goroutine that made it: a call runs on its caller's goroutine from its
// request's encoding to its answer's decoding, its wait for an isolate included (Engine.Read and
// the other calls). A caller that holds a lock other writers of a document wait behind takes and
// releases it as a GateHold, which writes a log at each end, so a reader of the trace tells the
// calls made while a gate was held from the rest by the goroutine and the times alone. With no
// trace running, a region and a GateHold write nothing and make nothing.

// CallRegion begins the type of the region each engine call runs in, which ends with its op.
const CallRegion = "mdengine.call:"

const (
	callRead                = CallRegion + "read"
	callWrite               = CallRegion + "write"
	callWriteAttributes     = CallRegion + "writeAttributes"
	callWithoutHTMLComments = CallRegion + "withoutHTMLComments"
	callTableCodePipes      = CallRegion + "tableCodePipes"
)

// GateTaken and GateReleased are the categories of the logs a GateHold writes, each with the
// message "<id> <gate> <room>". The id pairs a release with its take wherever each ran; an id of 0
// is the release of a gate taken before the trace started, whose take the trace does not hold.
const (
	GateTaken    = "mdengine.gate.taken"
	GateReleased = "mdengine.gate.released"
)

// The gates of a document's room: a transaction's writer slot, and the gate a close holds
// exclusively and a repair committing into the room holds shared.
const (
	WriterGate = "writer"
	CloseGate  = "close"
)

// gateIDs numbers the gates taken while a trace runs.
var gateIDs atomic.Uint64

// GateHold is one holding of a room's gate, as the execution trace records it. Its zero value is a
// gate taken while no trace ran.
type GateHold struct {
	id         uint64
	gate, room string
}

// TakeGate records that the calling goroutine took gate of room: a log in the running trace, and
// none, and no id, while no trace runs.
func TakeGate(gate, room string) GateHold {
	if !trace.IsEnabled() {
		return GateHold{gate: gate, room: room}
	}
	held := GateHold{id: gateIDs.Add(1), gate: gate, room: room}
	trace.Log(context.Background(), GateTaken, held.message())
	return held
}

// Release records that the gate was let go of, on the calling goroutine, where a trace runs.
func (h GateHold) Release() {
	if trace.IsEnabled() {
		trace.Log(context.Background(), GateReleased, h.message())
	}
}

func (h GateHold) message() string {
	return strconv.FormatUint(h.id, 10) + " " + h.gate + " " + h.room
}
