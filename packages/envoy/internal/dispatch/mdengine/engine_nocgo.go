//go:build !cgo

package mdengine

import (
	"context"
	"encoding/json"
)

// Available reports whether this build runs the engine: a build without cgo holds no V8.
func Available() bool { return false }

// Engine is the engine of a build without cgo, whose every method answers ErrUnavailable.
type Engine struct{}

// New answers ErrUnavailable: a build without cgo holds no V8.
func New(Config) (*Engine, error) { return nil, ErrUnavailable }

// Shared answers ErrUnavailable: a build without cgo holds no V8.
func Shared() (*Engine, error) { return nil, ErrUnavailable }

// Install answers ErrUnavailable.
func (*Engine) Install([]byte) error { return ErrUnavailable }

// InstallIfNone answers ErrUnavailable.
func (*Engine) InstallIfNone([]byte) error { return ErrUnavailable }

// Read answers ErrUnavailable.
func (*Engine) Read(context.Context, string, ReadPolicy, bool) (ReadResult, error) {
	return ReadResult{}, ErrUnavailable
}

// Reads is 0: a build without cgo sends no read.
func (*Engine) Reads() uint64 { return 0 }

// Calls is 0: a build without cgo sends no call.
func (*Engine) Calls() uint64 { return 0 }

// FillYoungGenerationForTest answers ErrUnavailable.
func (*Engine) FillYoungGenerationForTest(int) error { return ErrUnavailable }

func (*Engine) ReadGeneration() (int, error) { return 0, ErrUnavailable }

// Write answers ErrUnavailable.
func (*Engine) Write(context.Context, json.RawMessage) (WriteResult, error) {
	return WriteResult{}, ErrUnavailable
}

// WriteWithin answers ErrUnavailable.
func (*Engine) WriteWithin(context.Context, json.RawMessage, WriteLimits) (WriteResult, error) {
	return WriteResult{}, ErrUnavailable
}

func (*Engine) WriteWithCodeFence(context.Context, json.RawMessage, int) (WriteResult, error) {
	return WriteResult{}, ErrUnavailable
}

// WriteAttributes answers ErrUnavailable.
func (*Engine) WriteAttributes(context.Context, string, []WrittenAttribute) (string, error) {
	return "", ErrUnavailable
}

func (*Engine) WithoutHTMLComments(context.Context, string) (HTMLCommentResult, error) {
	return HTMLCommentResult{}, ErrUnavailable
}

func (*Engine) TableCodePipes(context.Context, json.RawMessage) ([]TableCodePipeFact, error) {
	return nil, ErrUnavailable
}

// Close does nothing.
func (*Engine) Close() {}
