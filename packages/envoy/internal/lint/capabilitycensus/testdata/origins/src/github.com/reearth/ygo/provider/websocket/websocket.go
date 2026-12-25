// Package websocket stands in for ygo's websocket provider outside the module: a room server whose
// Apply answers the errors of the hooks it holds and of its persistence adapter's load, as
// program's hookErrors reads it.
package websocket

import (
	"context"
	"errors"
	"fmt"

	"github.com/reearth/ygo/crdt"
)

// ErrInjectRefused wraps the refusal of the OnInject hook.
var ErrInjectRefused = errors.New("inject refused")

// InjectInfo is what an OnInject hook is told of an inject.
type InjectInfo struct{ Room string }

// PersistenceAdapter loads a room's stored state.
type PersistenceAdapter interface {
	LoadDoc(room string) ([]byte, error)
}

// PersistenceAdapterLoadContext is a PersistenceAdapter whose load takes the caller's context.
type PersistenceAdapterLoadContext interface {
	LoadDocContext(ctx context.Context, room string) ([]byte, error)
}

// Server holds the rooms and the hooks Apply runs.
type Server struct {
	OnInject       func(ctx context.Context, info InjectInfo) error
	OnLoadDocument func(ctx context.Context, room string, doc *crdt.Doc) error
	persistence    PersistenceAdapter
}

// NewServerWithPersistence is a server whose rooms load through p.
func NewServerWithPersistence(p PersistenceAdapter) *Server { return &Server{persistence: p} }

// Apply runs fn on room's document: it answers OnInject's refusal wrapped, and the failure of the
// room's load, the adapter's or OnLoadDocument's.
func (s *Server) Apply(ctx context.Context, room string, fn func(doc *crdt.Doc, transact func(func(*crdt.Transaction)))) error {
	if s.OnInject != nil {
		if err := s.OnInject(ctx, InjectInfo{Room: room}); err != nil {
			return fmt.Errorf("%w: %w", ErrInjectRefused, err)
		}
	}
	if _, err := s.persistence.LoadDoc(room); err != nil {
		return fmt.Errorf("loading room %q: %w", room, err)
	}
	doc := &crdt.Doc{}
	if s.OnLoadDocument != nil {
		if err := s.OnLoadDocument(ctx, room, doc); err != nil {
			return fmt.Errorf("OnLoadDocument for room %q: %w", room, err)
		}
	}
	fn(doc, func(func(*crdt.Transaction)) {})
	return nil
}
