// Package signinendstest is a sign-in service for tests, with the list of ends that signinends reads. It signs
// nothing: what it gives for a signed reply is a text that names the reply, so that a test can tell which one
// a program has stored.
package signinendstest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/signinends"
)

// UnknownKind is a kind that no program asks for.
const UnknownKind signinends.Kind = "room"

// Service is the list and what a test does to it. It is a signinends.Client itself, and Start also serves it
// over HTTP. Hold is how long Changes waits for an entry while there is none, and PageSize is the most entries
// of a page. Kinds are those that the program names, and nil is each but UnknownKind. Set them before the first
// request.
type Service struct {
	Hold     time.Duration
	PageSize int
	Kinds    []signinends.Kind

	mu       sync.Mutex
	history  string
	entries  []signinends.Entry
	kept     int64
	fault    error
	skips    bool
	changed  chan struct{}
	requests []string
}

// New is a service whose list is empty and has the name history.
func New(history string) *Service {
	return &Service{PageSize: 2, history: history, changed: make(chan struct{})}
}

func (s *Service) change(do func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	do()
	close(s.changed)
	s.changed = make(chan struct{})
}

// RecordID is the ID of a record: its one part, or a JSON array of several.
func RecordID(parts ...string) string {
	if len(parts) == 1 {
		return parts[0]
	}
	id, err := json.Marshal(parts)
	if err != nil {
		panic(err)
	}
	return string(id)
}

// End ends the record of kind that parts name, and answers its entry.
func (s *Service) End(kind signinends.Kind, parts ...string) signinends.Entry {
	var entry signinends.Entry
	s.change(func() {
		number := int64(len(s.entries)) + 1
		entry = signinends.Entry{
			Number: number, ID: fmt.Sprintf("%s-%d", s.history, number), Time: time.Now().UTC().Truncate(time.Microsecond),
			Kind: kind, Parts: parts, RecordID: RecordID(parts...),
		}
		s.entries = append(s.entries, entry)
	})
	return entry
}

// Learn makes each end of UnknownKind one of kind, as if the program that asks had learned it.
func (s *Service) Learn(kind signinends.Kind) {
	s.change(func() {
		for i := range s.entries {
			if s.entries[i].Kind == UnknownKind {
				s.entries[i].Kind = kind
			}
		}
	})
}

// Forget has the service answer no request any more that names a position before number.
func (s *Service) Forget(number int64) { s.change(func() { s.kept = number }) }

// Skip has each later reply to Changes lack its first entry.
func (s *Service) Skip(skips bool) { s.change(func() { s.skips = skips }) }

// Restore begins the new list history, with the ends of the old one.
func (s *Service) Restore(history string) {
	s.change(func() {
		s.history, s.kept = history, 0
		s.entries = slices.Clone(s.entries)
		for i := range s.entries {
			s.entries[i].ID = fmt.Sprintf("%s-%d", history, i+1)
		}
	})
}

// Rewind takes the list back to its first entries, as a restore from a backup would without a new history.
func (s *Service) Rewind(entries int) {
	s.change(func() { s.entries = slices.Clone(s.entries[:entries]) })
}

// Fail has each later request end with err, or succeed again where err is nil.
func (s *Service) Fail(err error) { s.change(func() { s.fault = err }) }

// Position is the place of the list's last entry.
func (s *Service) Position() signinends.Position {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.position()
}

func (s *Service) position() signinends.Position {
	at := signinends.Position{History: s.history, Number: int64(len(s.entries))}
	if at.Number > 0 {
		at.EntryID = s.entries[at.Number-1].ID
	}
	return at
}

// Requests are the requests so far, each as "changes <history> <number>" or "page <number>".
func (s *Service) Requests() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.requests)
}

func (s *Service) restart(reason signinends.Reason) error {
	return &signinends.RestartError{Reason: reason, Latest: s.position()}
}

func (s *Service) signed(request string) []byte {
	return fmt.Appendf(nil, "%s answered at %s %d, request %d", request, s.history, len(s.entries), len(s.requests))
}

func (s *Service) follows(after signinends.Position) error {
	switch {
	case after.History != s.history:
		return s.restart("another_history")
	case after.Number < s.kept:
		return s.restart("too_old")
	case after.Number > int64(len(s.entries)), after.Number > 0 && s.entries[after.Number-1].ID != after.EntryID:
		return s.restart("unknown_entry")
	}
	return s.fault
}

func (s *Service) unknown(entries []signinends.Entry) error {
	known := slices.DeleteFunc(slices.Clone(entries), func(entry signinends.Entry) bool {
		return entry.Kind == UnknownKind || s.Kinds != nil && !slices.Contains(s.Kinds, entry.Kind)
	})
	if len(known) == len(entries) {
		return nil
	}
	return &signinends.UnsupportedKindError{Count: len(entries) - len(known), Known: known}
}

// Changes is the one of signinends.Client.
func (s *Service) Changes(ctx context.Context, after signinends.Position) (signinends.Changes, error) {
	request := fmt.Sprintf("changes %s %d", after.History, after.Number)
	s.mu.Lock()
	s.requests = append(s.requests, request)
	over := time.NewTimer(s.Hold)
	defer over.Stop()
	for waiting := s.Hold > 0; waiting && s.follows(after) == nil && int64(len(s.entries)) == after.Number; {
		changed := s.changed
		s.mu.Unlock()
		select {
		case <-changed:
		case <-over.C:
			waiting = false
		case <-ctx.Done():
			return signinends.Changes{}, ctx.Err()
		}
		s.mu.Lock()
	}
	defer s.mu.Unlock()
	if err := s.follows(after); err != nil {
		return signinends.Changes{}, err
	}
	entries := slices.Clone(s.entries[after.Number:])
	if err := s.unknown(entries); err != nil {
		return signinends.Changes{}, err
	}
	if s.skips && len(entries) > 0 {
		entries = entries[1:]
	}
	return signinends.Changes{Position: s.position(), Entries: entries, Signed: s.signed(request)}, nil
}

// Snapshot is the one of signinends.Client.
func (s *Service) Snapshot(_ context.Context, from signinends.Cursor) (signinends.Page, error) {
	request := fmt.Sprintf("page %d", from.After)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.requests = append(s.requests, request)
	if s.fault != nil {
		return signinends.Page{}, s.fault
	}
	at := from.At
	if from == (signinends.Cursor{}) {
		at = s.position()
	} else if at.History != s.history || at.Number > int64(len(s.entries)) {
		return signinends.Page{}, s.restart("another_history")
	}
	end := min(from.After+int64(s.PageSize), at.Number)
	entries := slices.Clone(s.entries[from.After:end])
	if err := s.unknown(entries); err != nil {
		return signinends.Page{}, err
	}
	return signinends.Page{
		Position: at, Entries: entries, Next: signinends.Cursor{At: at, After: end}, Last: end == at.Number, Signed: s.signed(request),
	}, nil
}

// Answer is the body of each answer over HTTP, with one of its members set. A POST of a signinends.Position to
// /changes and one of a signinends.Cursor to /snapshot ask for it.
type Answer struct {
	Changes     *signinends.Changes              `json:",omitempty"`
	Page        *signinends.Page                 `json:",omitempty"`
	Restart     *signinends.RestartError         `json:",omitempty"`
	Unsupported *signinends.UnsupportedKindError `json:",omitempty"`
}

// Start serves the list over HTTP until the end of the test, and answers its address.
func (s *Service) Start(t testing.TB) string {
	t.Helper()
	routes := http.NewServeMux()
	routes.HandleFunc("POST /changes", func(w http.ResponseWriter, r *http.Request) {
		var after signinends.Position
		if !read(w, r, &after) {
			return
		}
		changes, err := s.Changes(r.Context(), after)
		write(w, Answer{Changes: &changes}, err)
	})
	routes.HandleFunc("POST /snapshot", func(w http.ResponseWriter, r *http.Request) {
		var from signinends.Cursor
		if !read(w, r, &from) {
			return
		}
		page, err := s.Snapshot(r.Context(), from)
		write(w, Answer{Page: &page}, err)
	})
	server := httptest.NewServer(routes)
	t.Cleanup(server.Close)
	return strings.TrimSuffix(server.URL, "/")
}

func read(w http.ResponseWriter, r *http.Request, into any) bool {
	if err := json.NewDecoder(r.Body).Decode(into); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return false
	}
	return true
}

func write(w http.ResponseWriter, answer Answer, err error) {
	var restart *signinends.RestartError
	var unsupported *signinends.UnsupportedKindError
	switch {
	case errors.As(err, &restart):
		answer = Answer{Restart: restart}
	case errors.As(err, &unsupported):
		answer = Answer{Unsupported: unsupported}
	case err != nil:
		http.Error(w, err.Error(), http.StatusServiceUnavailable)
		return
	}
	_ = json.NewEncoder(w).Encode(answer)
}
