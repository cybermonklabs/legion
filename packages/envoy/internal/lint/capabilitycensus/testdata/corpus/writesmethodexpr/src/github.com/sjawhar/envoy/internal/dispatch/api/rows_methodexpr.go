package api

import (
	"bufio"
	"context"
	"io"
	"strings"
)

// judgeMethodExpr judges a step of POST /api/v2/writes/methodexpr: it buffers the step's source and
// the step's key through method expressions of bufio.Writer's ReadFrom.
func (s *server) judgeMethodExpr(ctx context.Context, q queryer, step ruleStep) (*ruleAtCall, error) {
	if err := bufferStepSource(step); err != nil {
		return nil, err
	}
	if err := bufferStepKey(step); err != nil {
		return nil, err
	}
	return nil, nil
}

// stepOutput is the buffer the step's reads are copied into, made as the package starts.
var stepOutput = bufio.NewWriter(io.Discard)

// stepSource is a step's source, which records each read of it.
type stepSource struct{ key string }

// A write on the pool in the Read of a module reader handed as the second argument of a method
// expression of bufio.Writer.ReadFrom, whose first argument is the receiver; no entry of methodsRun
// narrows the call.
// corpus: writes/method-expression-module-reader
func (source *stepSource) Read(p []byte) (int, error) {
	if _, err := sharedPool.Exec(context.Background(), `insert into step_source_reads (read_at) values (now())`); err != nil {
		return 0, err
	}
	return 0, io.EOF
}

// bufferStepSource copies a stepSource of the step's into stepOutput.
// corpus+: writes/method-expression-module-reader
func bufferStepSource(step ruleStep) error {
	_, err := (*bufio.Writer).ReadFrom(stepOutput, &stepSource{key: step.key})
	return err
}

// stepBuffer is a buffer of the module that takes its ReadFrom from the bufio.Writer it embeds.
type stepBuffer struct{ *bufio.Writer }

// Persist records the buffer; a method expression of the ReadFrom stepBuffer takes from
// bufio.Writer is handed a stepBuffer as its receiver, which is no value the reader parameter is
// handed.
// corpus: writes/admitted-method-expression-receiver
func (buffer *stepBuffer) Persist() error {
	_, err := sharedPool.Exec(context.Background(), `insert into step_buffers (persisted_at) values (now())`)
	return err
}

// bufferStepKey copies the step's key into a stepBuffer over stepOutput.
// corpus+: writes/admitted-method-expression-receiver
func bufferStepKey(step ruleStep) error {
	_, err := (*stepBuffer).ReadFrom(&stepBuffer{Writer: stepOutput}, strings.NewReader(step.key))
	return err
}
