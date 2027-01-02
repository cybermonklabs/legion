// Package editorengine runs the editor's own Markdown code, packages/proof-editor's
// src/engine-bundle.ts, in V8 inside Dispatch's server.
//
// An Engine holds a fixed number of instances, each with a heap of its own, and each runs one call
// at a time. A call past a limit ends with an error, its instance is thrown away, and another
// starts in the background. Only a build with the tag editorengine, cgo and Linux holds the
// editor's code: in every other build New answers ErrUnavailable.
package editorengine

import (
	"errors"
	"time"
)

var (
	// ErrUnavailable is the answer of a build that does not hold the editor's code.
	ErrUnavailable = errors.New("editorengine: this build does not hold the editor's code, which needs Linux, cgo and the build tag editorengine")
	// ErrCPULimit is the answer of a call that used more CPU time than Config.CPULimit.
	ErrCPULimit = errors.New("editorengine: the call passed its CPU time limit")
	// ErrMemoryLimit is the answer of a call whose instance's heap passed Config.HeapLimit.
	ErrMemoryLimit = errors.New("editorengine: the call passed its memory limit")
	// ErrRequestLimit is the answer of a call whose request is longer than Config.RequestLimit.
	ErrRequestLimit = errors.New("editorengine: the request is longer than its limit")
	// ErrClosed is the answer of a call after Close.
	ErrClosed = errors.New("editorengine: the engine is closed")
)

const (
	// DefaultCPULimit is the CPU time that one call may take.
	DefaultCPULimit = 33 * time.Second
	// DefaultHeapLimit is the heap, in bytes, at which V8 stops a call.
	DefaultHeapLimit = 128 << 20
	// DefaultRequestLimit is the size, in bytes, of the largest request that a call takes. JSON.parse
	// does not stop at a memory limit, and the values of this much JSON fit in HeapGrowth times
	// DefaultHeapLimit.
	DefaultRequestLimit = 16 << 20
	// LargeRead is the size, in bytes, from which a request counts as large. The large requests
	// together take at most half of the instances, so that no small one waits for them.
	LargeRead = 128 << 10
	// LargeWrite is that size for a request that begins with {"op":"write". It carries a tree, and V8
	// writes each byte of one in about a fifth of the time that it reads a byte of Markdown.
	LargeWrite = 4 * LargeRead
	// RoomBytes is the heap that every instance of the process may hold together. V8 keeps the heaps
	// of a process in one reservation of 4 GiB, and ends the process when it is full.
	RoomBytes = 3 << 30
	// HeapGrowth is how many times its limit the heap of one instance can reach before its call ends:
	// V8 doubles the limit each time the heap reaches it, so that the call can end.
	HeapGrowth = 4
)

// Config sets up an Engine. A zero field takes its default, and Instances one for each processor
// that Go uses, as far as RoomBytes holds them.
type Config struct {
	Instances    int
	CPULimit     time.Duration
	HeapLimit    uint64
	RequestLimit int
}
