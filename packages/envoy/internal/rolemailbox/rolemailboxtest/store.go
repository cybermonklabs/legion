// Package rolemailboxtest holds a rolemailbox.Store in memory and the cases that every rolemailbox.Store
// passes.
package rolemailboxtest

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/rolemailbox"
)

// Store is a rolemailbox.Store in memory. It answers as the one on NATS does.
type Store struct {
	now  func() time.Time
	room int

	mu         sync.Mutex
	losses     int
	last       uint64
	messages   map[string]rolemailbox.Copy
	broken     map[string]bool
	leaderless bool
}

// NewStore returns an empty store that stamps each message with now and has room for so many bytes.
func NewStore(now func() time.Time, room int) *Store {
	return &Store{now: now, room: room, messages: map[string]rolemailbox.Copy{}, broken: map[string]bool{}}
}

// Aim stores a message that no Put made, unless its subject holds one.
func (s *Store) Aim(subject string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, there := s.messages[subject]; !there {
		s.last++
		_, id, _ := rolemailbox.Parse(subject)
		s.messages[subject] = rolemailbox.Copy{Ref: rolemailbox.Ref{ID: id, Sequence: s.last}, First: s.now(), Body: []byte(`{"type":"an answer of the server"}`)}
	}
}

// Break makes the message of a subject unreadable, or readable again.
func (s *Store) Break(subject string, broken bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.broken[subject] = broken
}

// StopLeader takes the store its leader, so that nothing gets an answer, or gives it one again.
func (s *Store) StopLeader(stopped bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.leaderless = stopped
}

// Hold makes the store stand still: no call returns before release is called.
func (s *Store) Hold() (release func()) {
	s.mu.Lock()
	return s.mu.Unlock
}

// Lose makes the store a new one: empty, with another identity, and with sequences from 1.
func (s *Store) Lose() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.losses++
	s.last = 0
	clear(s.messages)
	clear(s.broken)
}

func (s *Store) answers(ctx context.Context) error {
	if s.leaderless || ctx.Err() != nil {
		return rolemailbox.ErrTryAgain
	}
	return nil
}

// Identity implements rolemailbox.Store.
func (s *Store) Identity(ctx context.Context) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return fmt.Sprintf("in-memory-%d", s.losses), s.answers(ctx)
}

// Put implements rolemailbox.Store.
func (s *Store) Put(ctx context.Context, subject string, meta map[string]string, body []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.answers(ctx); err != nil {
		return err
	}
	if _, there := s.messages[subject]; there {
		_, err := s.read(subject)
		return err
	}
	used := len(subject) + len(body)
	for held, m := range s.messages {
		used += len(held) + len(m.Body)
	}
	if used > s.room {
		return rolemailbox.ErrFull
	}
	s.last++
	_, id, _ := rolemailbox.Parse(subject)
	s.messages[subject] = rolemailbox.Copy{
		Ref: rolemailbox.Ref{ID: id, Sequence: s.last}, First: s.now(), Meta: maps.Clone(meta), Body: slices.Clone(body),
	}
	return nil
}

// Read implements rolemailbox.Store.
func (s *Store) Read(ctx context.Context, subject string) (rolemailbox.Copy, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.answers(ctx); err != nil {
		return rolemailbox.Copy{}, err
	}
	return s.read(subject)
}

func (s *Store) read(subject string) (rolemailbox.Copy, error) {
	c, there := s.messages[subject]
	if !there {
		return rolemailbox.Copy{}, rolemailbox.ErrGone
	}
	if s.broken[subject] {
		return rolemailbox.Copy{}, rolemailbox.ErrUnreadable
	}
	c.Meta, c.Body = maps.Clone(c.Meta), slices.Clone(c.Body)
	return c, nil
}

// Subjects implements rolemailbox.Store.
func (s *Store) Subjects(ctx context.Context, of rolemailbox.Name) ([]string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.answers(ctx); err != nil {
		return nil, err
	}
	var listed []string
	for subject := range s.messages {
		word, below := strings.CutPrefix(subject, string(of)+".")
		if of == "" || below && !strings.Contains(word, ".") {
			listed = append(listed, subject)
		}
	}
	slices.Sort(listed)
	return listed, nil
}

// End implements rolemailbox.Store.
func (s *Store) End(ctx context.Context, subject string, sequence uint64) error {
	if _, _, ok := rolemailbox.Parse(subject); !ok || sequence == 0 {
		return fmt.Errorf("%w: a delete of %q at %d", rolemailbox.ErrInvalid, subject, sequence)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.answers(ctx); err != nil {
		return err
	}
	c, err := s.read(subject)
	switch {
	case err != nil:
		return err
	case c.Sequence > sequence:
		return rolemailbox.ErrGone
	}
	delete(s.messages, subject)
	return nil
}
