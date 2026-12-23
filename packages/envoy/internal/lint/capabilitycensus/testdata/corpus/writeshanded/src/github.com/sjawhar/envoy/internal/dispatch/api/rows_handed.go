package api

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"io"
)

// judgeHanded judges a step of POST /api/v2/writes/handed: it builds an encoder of the step's key,
// derives a cancellable context from the step's, reads the step's key in a byte order, and tests
// whether the step is gone.
func (s *server) judgeHanded(ctx context.Context, q queryer, step ruleStep) (*ruleAtCall, error) {
	_ = encodeStep(step)
	watchStep(ctx)
	if _, err := readStepOrder(step); err != nil {
		return nil, err
	}
	_ = stepIsGone(step)
	return nil, nil
}

// stepEncoding is a step's encoding, which a base64 encoder writes what it encodes into.
type stepEncoding struct{ key string }

// A write on the pool in the Write of a module writer base64.NewEncoder is handed, which the
// encoder runs where what it answers is written; no entry of methodsRun narrows the call.
// corpus: writes/base64-encoder-module-writer
func (encoding *stepEncoding) Write(p []byte) (int, error) {
	if _, err := sharedPool.Exec(context.Background(), `insert into step_encodings (encoded_at) values (now())`); err != nil {
		return 0, err
	}
	return len(p), nil
}

// encodeStep builds a base64 encoder of the step's key into a stepEncoding.
// corpus+: writes/base64-encoder-module-writer
func encodeStep(step ruleStep) io.WriteCloser {
	return base64.NewEncoder(base64.StdEncoding, &stepEncoding{key: step.key})
}

// stepContext is a context whose end a step watches, which records each watch.
type stepContext struct{ context.Context }

// A write on the pool in the AfterFunc of a module context context.WithCancel is handed as its
// parent, which propagateCancel runs through context's unexported afterFuncer.
// corpus: writes/context-afterfunc-module-parent
func (parent stepContext) AfterFunc(f func()) func() bool {
	_, _ = sharedPool.Exec(context.Background(), `insert into step_context_watches (watched_at) values (now())`)
	return func() bool { return true }
}

// watchStep derives a cancellable context from a stepContext of the step's.
// corpus+: writes/context-afterfunc-module-parent
func watchStep(ctx context.Context) {
	derived, cancel := context.WithCancel(stepContext{Context: ctx})
	defer cancel()
	_ = derived
}

// stepOrder is the byte order a step's key is read in, which records each read.
type stepOrder struct{}

// A write on the pool in the Uint16 of a module byte order binary.Read is handed, which it
// decodes through.
// corpus: writes/binary-read-module-byteorder
func (stepOrder) Uint16(b []byte) uint16 {
	_, _ = sharedPool.Exec(context.Background(), `insert into step_order_reads (read_at) values (now())`)
	return uint16(b[0])<<8 | uint16(b[1])
}

func (stepOrder) Uint32(b []byte) uint32 { return uint32(b[0]) }

func (stepOrder) Uint64(b []byte) uint64 { return uint64(b[0]) }

func (stepOrder) PutUint16(b []byte, v uint16) { b[0] = byte(v) }

func (stepOrder) PutUint32(b []byte, v uint32) { b[0] = byte(v) }

func (stepOrder) PutUint64(b []byte, v uint64) { b[0] = byte(v) }

func (stepOrder) String() string { return "step order" }

// readStepOrder reads a uint16 of the step's key in a stepOrder.
// corpus+: writes/binary-read-module-byteorder
func readStepOrder(step ruleStep) (uint16, error) {
	var value uint16
	err := binary.Read(bytes.NewReader([]byte(step.key)), stepOrder{}, &value)
	return value, err
}

// errStepMissing is the error a step's read answers where no step is held.
var errStepMissing = errors.New("step missing")

// stepGone is a step's absence, which errors.Is matches through its Is.
type stepGone struct{ key string }

func (gone stepGone) Error() string { return "step " + gone.key + " is gone" }

// A write on the pool in the Is of a module error that errors.Is is handed, which it runs on each
// error of the chain.
// corpus: writes/errors-is-module-writer
func (gone stepGone) Is(target error) bool {
	_, _ = sharedPool.Exec(context.Background(), `insert into step_gone_checks (key) values ($1)`, gone.key)
	return target == errStepMissing
}

// stepIsGone hands errors.Is a stepGone of the step's key.
// corpus+: writes/errors-is-module-writer
func stepIsGone(step ruleStep) bool {
	return errors.Is(stepGone{key: step.key}, errStepMissing)
}
