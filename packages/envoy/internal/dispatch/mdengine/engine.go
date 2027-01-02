// Package mdengine runs the editor's own Markdown code, packages/proof-editor's src/engine-bundle.ts,
// in V8 inside this process. A build without cgo has no V8, and every call there answers
// ErrUnavailable. Each call has a limit of CPU time and of heap. A call past either answers
// ErrCPULimit or ErrMemoryLimit, its isolate is replaced, and the next call answers as ever.
package mdengine

import (
	"errors"
	"time"
)

var (
	// ErrUnavailable is every answer of a build without cgo.
	ErrUnavailable = errors.New("the Markdown engine needs a cgo build")
	// ErrCPULimit is the answer of a call whose CPU time passed Config.CPULimit.
	ErrCPULimit = errors.New("mdengine: the call passed its CPU time limit")
	// ErrMemoryLimit is the answer of a call whose isolate's heap passed Config.HeapLimit.
	ErrMemoryLimit = errors.New("mdengine: the call passed its heap limit")
	// ErrRequestLimit is the answer of a call whose request is longer than Config.RequestLimit.
	ErrRequestLimit = errors.New("mdengine: the request is longer than its limit")
	// ErrClosed is the answer of a call after Close.
	ErrClosed = errors.New("mdengine: the engine is closed")
)

const (
	// DefaultCPULimit is the CPU time one call may take.
	DefaultCPULimit = 33 * time.Second
	// DefaultHeapLimit is the heap, in bytes, at which a call in one isolate is stopped.
	DefaultHeapLimit = 128 << 20
	// DefaultRequestLimit is the size, in bytes, of the largest request that a call takes.
	DefaultRequestLimit = 16 << 20
)

// V8Flags are the flags of V8 in this process. The first instance sets them.
var V8Flags = []string{"--no-turbofan", "--no-maglev-inlining"}

// Config sets up an Engine. A zero field takes its default.
type Config struct {
	Instances    int
	CPULimit     time.Duration
	HeapLimit    uint64
	RequestLimit int
	Clock        bool
	// Edit changes the text of the editor's file before it runs, for a measurement.
	Edit func(text string) string
}
