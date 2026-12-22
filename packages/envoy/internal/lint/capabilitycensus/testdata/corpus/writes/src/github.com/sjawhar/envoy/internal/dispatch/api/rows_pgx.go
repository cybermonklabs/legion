package api

import (
	"context"
	"database/sql/driver"

	"github.com/jackc/pgx/v5"
)

// stepCursor is where a judge's scan of a step's cursor lands, through its own Scan.
type stepCursor struct{ key string }

// A write on the pool in the Scan of a module destination that a judge's scan runs.
// corpus: writes/pgx-scan-module-scanner
func (cursor *stepCursor) Scan(src any) error {
	_, err := sharedPool.Exec(context.Background(), `insert into step_cursors (key) values ($1)`, cursor.key)
	return err
}

// readStepCursor scans the step's cursor on q into a stepCursor.
// corpus+: writes/pgx-scan-module-scanner
func readStepCursor(ctx context.Context, q queryer, step ruleStep) error {
	var cursor stepCursor
	return q.QueryRow(ctx, `select cursor from step_cursors where key = $1`, step.key).Scan(&cursor)
}

// stepKeyValue is the key a judge hands a statement, which pgx encodes through its Value.
type stepKeyValue struct{ key string }

// A write on the pool in the Value of a module argument that pgx encodes for a judge's statement.
// corpus: writes/pgx-argument-module-valuer
func (value stepKeyValue) Value() (driver.Value, error) {
	if _, err := sharedPool.Exec(context.Background(), `insert into step_key_values (key) values ($1)`, value.key); err != nil {
		return nil, err
	}
	return value.key, nil
}

// readStepByKeyValue reads on q whether the step is held, by a stepKeyValue.
// corpus+: writes/pgx-argument-module-valuer
func readStepByKeyValue(ctx context.Context, q queryer, step ruleStep) error {
	var held bool
	return q.QueryRow(ctx, `select exists (select 1 from steps where key = $1)`, stepKeyValue{key: step.key}).Scan(&held)
}

// stepPayload is a step's JSON payload, which pgx's JSON codec decodes through its UnmarshalJSON.
type stepPayload struct{ key string }

// A write on the pool in the UnmarshalJSON of a module destination that pgx's JSON codec runs on
// a judge's scan.
// corpus: writes/pgx-json-destination-module-unmarshaler
func (payload *stepPayload) UnmarshalJSON(data []byte) error {
	_, err := sharedPool.Exec(context.Background(), `insert into step_payloads (key) values ($1)`, payload.key)
	return err
}

// readStepPayload scans the step's payload on q into a stepPayload.
// corpus+: writes/pgx-json-destination-module-unmarshaler
func readStepPayload(ctx context.Context, q queryer, step ruleStep) error {
	var payload stepPayload
	return q.QueryRow(ctx, `select payload from steps where key = $1`, step.key).Scan(&payload)
}

// stepTracer is the pool's tracer, which the program's start sets on the pool's configuration.
type stepTracer struct{}

// A write on the pool in the tracer's start of a statement, which pgx runs at each statement.
// corpus: writes/pgx-tracer-module-writer
func (stepTracer) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	_, _ = sharedPool.Exec(context.Background(), `insert into step_traces (started_at) values (now())`)
	return ctx
}

// stepContext is a context that carries a step's key, and records each read of its values.
type stepContext struct {
	context.Context
	key string
}

// A write on the pool in the Value of a module context, which context.WithCancel runs as it
// derives a context from it, to find the context's own cancellation.
// corpus: writes/module-context-value-writes
func (c stepContext) Value(key any) any {
	_, _ = sharedPool.Exec(context.Background(), `insert into step_context_reads (key) values ($1)`, c.key)
	return c.Context.Value(key)
}

// cancelStepContext derives a context from a stepContext and cancels it.
// corpus+: writes/module-context-value-writes
func cancelStepContext(ctx context.Context, step ruleStep) {
	_, cancel := context.WithCancel(stepContext{Context: ctx, key: step.key})
	cancel()
}
