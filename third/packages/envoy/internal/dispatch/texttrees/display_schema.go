package texttrees

import (
	"context"
	"errors"
	"sync"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// ErrSchemaMoved tells a display read that a block schema install overtook it. What gives an answer
// its one schema reads again on it, and no client is answered with it.
var ErrSchemaMoved = errors.New("a block schema install overtook the display read")

type DisplaySchemaKey struct{}

type DisplaySchemaState struct {
	mu       sync.Mutex
	Schema   pmdoc.Schema `json:"-" dispatch:"private"`
	Pinned   bool         `json:"-" dispatch:"private"`
	accepted bool
	err      error
	keeps    []func()
}

func DisplayState(ctx context.Context) *DisplaySchemaState {
	if ctx == nil {
		return nil
	}
	state, _ := ctx.Value(DisplaySchemaKey{}).(*DisplaySchemaState)
	return state
}

func DisplayFailure(ctx context.Context, err error) {
	if state := DisplayState(ctx); state != nil {
		state.mu.Lock()
		state.err = err
		state.keeps = nil
		state.mu.Unlock()
	}
}

func DisplayError(ctx context.Context) error {
	if state := DisplayState(ctx); state != nil {
		state.mu.Lock()
		defer state.mu.Unlock()
		return state.err
	}
	return nil
}

func UnderDisplaySchema[T any](ctx context.Context, work func(context.Context, pmdoc.Schema) (T, error)) (T, pmdoc.Schema, error) {
	return displayUnderSchema(ctx, false, work)
}

func PrepareDisplayResponse[T any](ctx context.Context, work func(context.Context, pmdoc.Schema) (T, error)) (T, pmdoc.Schema, error) {
	return displayUnderSchema(ctx, true, work)
}

// PinDisplaySchema gives every part of an answer that goes out in parts the schema served now: a part
// that was sent cannot be read again after an install. The returned state is accepted for each part.
func PinDisplaySchema(ctx context.Context) (context.Context, *DisplaySchemaState) {
	schema := pmdoc.ServedSchema()
	state := &DisplaySchemaState{Schema: schema, Pinned: true, accepted: true}
	return context.WithValue(docs.WithCapturedSchema(ctx, schema), DisplaySchemaKey{}, state), state
}

func displayUnderSchema[T any](ctx context.Context, response bool, work func(context.Context, pmdoc.Schema) (T, error)) (T, pmdoc.Schema, error) {
	parent := DisplayState(ctx)
	if parent != nil && parent.Pinned {
		made, err := work(ctx, parent.Schema)
		return made, parent.Schema, err
	}
	var state *DisplaySchemaState
	made, schema, err := pmdoc.UnderOneSchema(ctx, func(schema pmdoc.Schema) (T, error) {
		state = &DisplaySchemaState{Schema: schema, Pinned: true}
		return work(context.WithValue(docs.WithCapturedSchema(ctx, schema), DisplaySchemaKey{}, state), schema)
	})
	var zero T
	if schema == (pmdoc.Schema{}) {
		return zero, schema, err
	}
	state.mu.Lock()
	failure, keeps := state.err, state.keeps
	state.keeps = nil
	state.mu.Unlock()
	if failure != nil {
		err = failure
	}
	if err != nil {
		return zero, schema, err
	}
	if parent == nil {
		for _, keep := range keeps {
			keep()
		}
		return made, schema, nil
	}
	parent.mu.Lock()
	defer parent.mu.Unlock()
	if parent.Schema != (pmdoc.Schema{}) && parent.Schema != schema {
		parent.err = ErrSchemaMoved
		parent.keeps = nil
	}
	if parent.err == nil {
		parent.Schema = schema
		parent.keeps = append(parent.keeps, keeps...)
		parent.accepted = response
	}
	return made, schema, nil
}

func KeepDisplayAnswer(ctx context.Context, keep func()) {
	state := DisplayState(ctx)
	if state == nil {
		keep()
		return
	}
	state.mu.Lock()
	defer state.mu.Unlock()
	if state.err == nil {
		state.keeps = append(state.keeps, keep)
	}
}

// Accept ends the state for one answer: it returns the reason to refuse the answer, or runs what
// the answer kept for the moment it is served.
func (state *DisplaySchemaState) Accept() error {
	state.mu.Lock()
	err, keeps := state.err, state.keeps
	if !state.accepted && state.Schema != (pmdoc.Schema{}) && state.Schema != pmdoc.ServedSchema() {
		err = ErrSchemaMoved
	}
	state.keeps = nil
	state.accepted = err == nil
	state.mu.Unlock()
	if err != nil {
		return err
	}
	for _, keep := range keeps {
		keep()
	}
	return nil
}
