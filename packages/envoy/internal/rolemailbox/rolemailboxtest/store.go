// Package rolemailboxtest holds a rolemailbox.Store in memory and the cases that every rolemailbox.Store
// passes.
package rolemailboxtest

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/rolemailbox"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

// Store is a rolemailbox.Store in memory. It answers as the one on NATS does, and has the same parts.
type Store struct {
	now  func() time.Time
	room int

	mu         sync.Mutex
	losses     [topology.RoleMailStreams]int
	last       [topology.RoleMailStreams]uint64
	used       [topology.RoleMailStreams]int
	messages   map[string]rolemailbox.Copy
	broken     map[string]bool
	leaderless [topology.RoleMailStreams]bool
	cutoffs    [topology.RoleMailStreams]map[contracts.CutoffGroup]rolemailbox.Cutoff
}

func partOf(subject string) topology.RoleMailStream {
	project, below, _ := strings.Cut(strings.TrimPrefix(subject, native.RoleMailboxPrefix), ".")
	role, _, _ := strings.Cut(below, ".")
	return topology.RoleMailStreamOf(project, role)
}

// NewStore returns an empty store that stamps each message with now and has room for so many bytes in each part.
func NewStore(now func() time.Time, room int) *Store {
	return &Store{now: now, room: room, messages: map[string]rolemailbox.Copy{}, broken: map[string]bool{}}
}

// Aim stores a message that no Put made, unless its subject holds one.
func (s *Store) Aim(subject string) { s.Stray(subject, nil) }

// Stray is Aim with a header.
func (s *Store) Stray(subject string, meta map[string]string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, there := s.messages[subject]; !there {
		s.hold(subject, s.now(), meta, []byte(`{"type":"an answer of the server"}`))
	}
}

func (s *Store) hold(subject string, first time.Time, meta map[string]string, body []byte) {
	_, id, _ := rolemailbox.Parse(subject)
	s.messages[subject] = rolemailbox.Copy{Ref: rolemailbox.Ref{ID: id, Sequence: s.next(subject)}, First: first, Meta: meta, Body: body}
	s.used[partOf(subject)] += len(subject) + len(body)
}

func (s *Store) drop(subject string) {
	s.used[partOf(subject)] -= len(subject) + len(s.messages[subject].Body)
	delete(s.messages, subject)
}

func (s *Store) next(subject string) uint64 {
	part := partOf(subject)
	s.last[part]++
	return s.last[part]
}

// Break makes the message of a subject unreadable, or readable again.
func (s *Store) Break(subject string, broken bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.broken[subject] = broken
}

// StopLeader takes the parts with these mailboxes their leader, so that nothing there gets an answer, or gives
// them one again. Without a mailbox it does so to every part.
func (s *Store) StopLeader(stopped bool, of ...rolemailbox.Name) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, part := range partsOf(of) {
		s.leaderless[part] = stopped
	}
}

func partsOf(of []rolemailbox.Name) []topology.RoleMailStream {
	var parts []topology.RoleMailStream
	for part := range topology.RoleMailStreams {
		if len(of) == 0 || slices.ContainsFunc(of, func(name rolemailbox.Name) bool { return partOf(string(name)) == part }) {
			parts = append(parts, part)
		}
	}
	return parts
}

// Hold makes the store stand still: no call returns before release is called.
func (s *Store) Hold() (release func()) {
	s.mu.Lock()
	return s.mu.Unlock
}

// Lose makes the parts with these mailboxes new ones: empty, each with another identity, and with sequences
// from 1. Without a mailbox it does so to every part.
func (s *Store) Lose(of ...rolemailbox.Name) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, part := range partsOf(of) {
		s.losses[part]++
		s.last[part], s.used[part] = 0, 0
		maps.DeleteFunc(s.messages, func(subject string, _ rolemailbox.Copy) bool { return partOf(subject) == part })
		maps.DeleteFunc(s.broken, func(subject string, _ bool) bool { return partOf(subject) == part })
		s.cutoffs[part] = nil
	}
}

func (s *Store) answers(ctx context.Context, part topology.RoleMailStream) error {
	if s.leaderless[part] || ctx.Err() != nil {
		return rolemailbox.ErrTryAgain
	}
	return nil
}

func (s *Store) takes(ctx context.Context, subject string) error {
	if _, _, ok := rolemailbox.Parse(subject); !ok {
		return fmt.Errorf("%w: %q is not the subject of one copy", rolemailbox.ErrInvalid, subject)
	}
	return s.answers(ctx, partOf(subject))
}

// Identity implements rolemailbox.Store.
func (s *Store) Identity(ctx context.Context, of rolemailbox.Name) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	part := partOf(string(of))
	return fmt.Sprintf("in-memory-%d-%d", part, s.losses[part]), s.answers(ctx, part)
}

// CutOff writes a cutoff of a group into every part, as a mover does.
func (s *Store) CutOff(group contracts.CutoffGroup, number uint64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for part := range s.cutoffs {
		if s.cutoffs[part] == nil {
			s.cutoffs[part] = map[contracts.CutoffGroup]rolemailbox.Cutoff{}
		}
		s.last[part]++
		s.cutoffs[part][group] = rolemailbox.Cutoff{Group: group, Number: number, Sequence: s.last[part]}
	}
}

// LoseCutoffs deletes every cutoff and nothing else.
func (s *Store) LoseCutoffs() {
	s.mu.Lock()
	defer s.mu.Unlock()
	clear(s.cutoffs[:])
}

func (s *Store) cutoff(part topology.RoleMailStream, group contracts.CutoffGroup) rolemailbox.Cutoff {
	if last, stands := s.cutoffs[part][group]; stands {
		return last
	}
	return rolemailbox.Cutoff{Group: group}
}

// Cutoff implements rolemailbox.Store.
func (s *Store) Cutoff(ctx context.Context, of rolemailbox.Name, group contracts.CutoffGroup) (rolemailbox.Cutoff, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	part := partOf(string(of))
	return s.cutoff(part, group), s.answers(ctx, part)
}

// Put implements rolemailbox.Store.
func (s *Store) Put(ctx context.Context, subject string, meta map[string]string, body []byte, read rolemailbox.Cutoff) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.takes(ctx, subject); err != nil {
		return err
	}
	if s.cutoff(partOf(subject), read.Group).Sequence != read.Sequence {
		return rolemailbox.ErrCutOff
	}
	if _, there := s.messages[subject]; there {
		return rolemailbox.ErrThere
	}
	if s.used[partOf(subject)]+len(subject)+len(body) > s.room {
		return rolemailbox.ErrFull
	}
	s.hold(subject, s.now(), maps.Clone(meta), slices.Clone(body))
	return nil
}

// Read implements rolemailbox.Store.
func (s *Store) Read(ctx context.Context, subject string) (rolemailbox.Copy, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.takes(ctx, subject); err != nil {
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
	if err := s.answers(ctx, partOf(string(of))); err != nil {
		return nil, err
	}
	return s.list(func(name rolemailbox.Name, _ string) bool { return name == of }), nil
}

// Parts implements rolemailbox.Store.
func (s *Store) Parts(ctx context.Context) []rolemailbox.Part {
	s.mu.Lock()
	defer s.mu.Unlock()
	parts := make([]rolemailbox.Part, topology.RoleMailStreams)
	for part := range topology.RoleMailStreams {
		if err := s.answers(ctx, part); err != nil {
			parts[part].Err = err
			continue
		}
		parts[part].Subjects = s.list(func(_ rolemailbox.Name, subject string) bool { return partOf(subject) == part })
		for subject := range s.messages {
			if _, _, ok := rolemailbox.Parse(subject); !ok && partOf(subject) == part && !strings.HasPrefix(subject, barriers) {
				parts[part].Strays = append(parts[part].Strays, subject)
			}
		}
		slices.Sort(parts[part].Strays)
	}
	return parts
}

const barriers = "barrier."

// Barrier is the subject under which this store holds the barrier of a part. Its subjects have no number of a
// part, so the real one would name a copy here.
func Barrier(part topology.RoleMailStream) string { return barriers + strconv.Itoa(int(part)) }

func (s *Store) list(takes func(of rolemailbox.Name, subject string) bool) []string {
	var listed []string
	for subject := range s.messages {
		if of, _, ok := rolemailbox.Parse(subject); ok && takes(of, subject) {
			listed = append(listed, subject)
		}
	}
	slices.Sort(listed)
	return listed
}

// Stored is the subject of every message, also of one that is no copy.
func (s *Store) Stored() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Sorted(maps.Keys(s.messages))
}

// End implements rolemailbox.Store.
func (s *Store) End(ctx context.Context, subject string, sequence uint64) error {
	if sequence == 0 {
		return fmt.Errorf("%w: a delete of %q at 0", rolemailbox.ErrInvalid, subject)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.takes(ctx, subject); err != nil {
		return err
	}
	c, err := s.read(subject)
	switch {
	case err != nil:
		return err
	case c.Sequence > sequence:
		return rolemailbox.ErrGone
	}
	s.drop(subject)
	return nil
}

// EndStray implements rolemailbox.Store.
func (s *Store) EndStray(ctx context.Context, part int, subject string, keep func(c rolemailbox.Copy) bool) error {
	if !rolemailbox.Literal(subject) {
		return fmt.Errorf("%w: a delete of %q", rolemailbox.ErrInvalid, subject)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.answers(ctx, topology.RoleMailStream(part)); err != nil {
		return err
	}
	c, err := s.read(subject)
	if err != nil {
		return err
	}
	if keep(c) {
		return rolemailbox.ErrUnreadable
	}
	s.drop(subject)
	return nil
}
