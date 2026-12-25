package api

import (
	"archive/zip"
	"context"
	"fmt"
	"io"
	"iter"
	"strconv"
	"strings"
	"sync"

	"github.com/sjawhar/envoy/internal/dispatch/sources"
)

// judgeFunc judges a step of POST /api/v2/writes/func: it registers the compressor of the step's
// archives, makes the step's ledger once, pulls the step's cursors, counts the fields of the step's
// key, gathers the step's key and its note in builders from a pool, and counts the sources of the
// step's key.
func (s *server) judgeFunc(ctx context.Context, q queryer, step ruleStep) (*ruleAtCall, error) {
	compressStep(step)
	_ = ledgerOnce(step)
	pullStepCursors(step)
	_ = countStepFields(step)
	_ = gatherStep(step)
	_ = noteStep(step)
	_ = sources.Total([]int{len(step.key)})
	return nil, nil
}

// stepSink is what a step's archives compress into, which records each write.
type stepSink struct{ key string }

// A write on the pool in the Write of a module writer that the compressor zip.RegisterCompressor
// is handed returns, which an archive writes each file of that method into; no entry of
// methodsRun narrows the call.
// corpus: writes/func-result-module-writer
func (sink *stepSink) Write(p []byte) (int, error) {
	if _, err := sharedPool.Exec(context.Background(), `insert into step_sinks (written_at) values (now())`); err != nil {
		return 0, err
	}
	return len(p), nil
}

func (sink *stepSink) Close() error { return nil }

// stepMethod is the compression method of a step's archives.
const stepMethod uint16 = 99

// compressStep registers the compressor of stepMethod, which answers a stepSink of the step's.
// corpus+: writes/func-result-module-writer
func compressStep(step ruleStep) {
	zip.RegisterCompressor(stepMethod, func(io.Writer) (io.WriteCloser, error) {
		return &stepSink{key: step.key}, nil
	})
}

// stepLedger is a step's ledger, which records each settlement.
type stepLedger struct{ key string }

// A write on the pool in the Settle of a module value that the func sync.OnceValue is handed
// returns, a func that takes nothing: what code outside the module does with what a func it calls
// returns is unseen, so each exported method of it runs there.
// corpus: writes/func-result-module-value
func (ledger *stepLedger) Settle() error {
	_, err := sharedPool.Exec(context.Background(), `insert into step_ledgers (settled_at) values (now())`)
	return err
}

// ledgerOnce answers a func that makes the step's ledger once.
// corpus+: writes/func-result-module-value
func ledgerOnce(step ruleStep) func() *stepLedger {
	return sync.OnceValue(func() *stepLedger { return &stepLedger{key: step.key} })
}

// stepCursor is a cursor over a step's keys, which records each advance.
type stepCursor struct{ key string }

// A write on the pool in the Advance of a module value that the sequence iter.Pull is handed
// passes to the func Pull passes it, a func that returns nothing of the module: what code outside
// the module does with what a func of its own is passed is unseen, so each exported method of it
// runs there.
// corpus: writes/func-parameter-module-value
func (cursor *stepCursor) Advance() error {
	_, err := sharedPool.Exec(context.Background(), `insert into step_cursors (advanced_at) values (now())`)
	return err
}

// pullStepCursors pulls the step's cursors, one cursor of the step's key. Its call of yield, a
// func Pull passes the sequence, is one the census cannot follow, which reports as well.
// corpus+: writes/func-parameter-module-value
func pullStepCursors(step ruleStep) {
	_, _ = iter.Pull(func(yield func(*stepCursor) bool) {
		yield(&stepCursor{key: step.key})
	})
}

// stepTally is the count of a step's fields, which records each count.
type stepTally struct{ fields int }

// Persist records the tally: strings.FieldsFunc is handed a func of a rune that answers a bool,
// which holds no value of the module, so it runs no method of the tally.
// corpus: writes/admitted-func-of-no-module-value
func (tally *stepTally) Persist() error {
	_, err := sharedPool.Exec(context.Background(), `insert into step_tallies (fields) values ($1)`, tally.fields)
	return err
}

func (tally *stepTally) String() string { return strconv.Itoa(tally.fields) }

// countStepFields counts the fields of the step's key between its slashes, in a stepTally.
// corpus+: writes/admitted-func-of-no-module-value
func countStepFields(step ruleStep) fmt.Stringer {
	return &stepTally{fields: len(strings.FieldsFunc(step.key, func(r rune) bool { return r == '/' }))}
}

// A write on the pool in the func a literal stored in a sync.Pool's New calls: Get runs what the
// pool's New holds where the pool keeps no value, a func no argument of the call hands it.
// corpus: writes/pool-new-writes
func newStepBuilder() *strings.Builder {
	_, _ = sharedPool.Exec(context.Background(), `insert into step_builders (made_at) values (now())`)
	return new(strings.Builder)
}

// stepBuilders keeps the builders a step's key is gathered in.
// corpus+: writes/pool-new-writes
var stepBuilders = sync.Pool{New: func() any { return newStepBuilder() }}

// gatherStep gathers the step's key in a builder from stepBuilders.
// corpus+: writes/pool-new-writes
func gatherStep(step ruleStep) string {
	builder := stepBuilders.Get().(*strings.Builder)
	builder.Reset()
	builder.WriteString(step.key)
	return builder.String()
}

// stepNotes keeps the builders a step's note is gathered in: the func its New holds makes a builder
// and writes nothing, so Get runs no write of its own.
// corpus: writes/admitted-pool-new-writes-nothing
var stepNotes = sync.Pool{New: func() any { return new(strings.Builder) }}

// noteStep gathers the step's note in a builder from stepNotes.
// corpus+: writes/admitted-pool-new-writes-nothing
func noteStep(step ruleStep) string {
	builder := stepNotes.Get().(*strings.Builder)
	builder.Reset()
	builder.WriteString("step " + step.key)
	return builder.String()
}
