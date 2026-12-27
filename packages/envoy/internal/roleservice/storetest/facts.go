package storetest

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/roleservice"
	"github.com/sjawhar/envoy/rolelease"
)

// World is every store of the role service in memory, with a clock that a test moves.
type World struct {
	Leases, Links Bucket

	mu       sync.Mutex
	now      time.Time
	presence map[[2]string]time.Time
	since    time.Time
	marks    map[string]rolelease.Mark
	private  map[string]rolelease.Answer
}

// NewWorld starts at this time, with a store of presences that is an hour old.
func NewWorld(now time.Time) *World {
	return &World{
		now: now, since: now.Add(-time.Hour), presence: map[[2]string]time.Time{},
		marks: map[string]rolelease.Mark{}, private: map[string]rolelease.Answer{},
	}
}

// Engine is an engine on this world. Each call gives another one on the same stores.
func (w *World) Engine() *roleservice.Engine {
	return roleservice.New(w.Stores(), w.Now, slog.New(slog.DiscardHandler))
}

func (w *World) Stores() roleservice.Stores {
	return roleservice.Stores{Leases: &w.Leases, Links: &w.Links, Presence: presences{w}, Marks: marks{w}, Projects: projects{w}}
}

func (w *World) Now() time.Time {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.now
}

// Pass moves the clock.
func (w *World) Pass(d time.Duration) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.now = w.now.Add(d)
}

// Seen writes the presence of a process now.
func (w *World) Seen(session, process string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.presence[[2]string{session, process}] = w.now
}

// Mark sets the suspend mark of a session.
func (w *World) Mark(session string, mark rolelease.Mark) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.marks[session] = mark
}

// Private makes a project private, or one that nobody can judge now. Every other project is public.
func (w *World) Private(project string, public rolelease.Answer) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.private[project] = public
}

type presences struct{ *World }

func (w presences) Read(_ context.Context, session, process string) (rolelease.Presence, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return rolelease.Presence{Read: true, Seen: w.presence[[2]string{session, process}], Since: w.since}, nil
}

type marks struct{ *World }

func (w marks) Read(_ context.Context, session string) (rolelease.Mark, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if mark, ok := w.marks[session]; ok {
		return mark, nil
	}
	return rolelease.Mark{Stands: rolelease.No}, nil
}

type projects struct{ *World }

func (w projects) Public(_ context.Context, project string) rolelease.Answer {
	w.mu.Lock()
	defer w.mu.Unlock()
	if public, ok := w.private[project]; ok {
		return public
	}
	return rolelease.Yes
}
