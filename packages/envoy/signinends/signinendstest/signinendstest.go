// Package signinendstest is a sign-in service for tests, with the list of ends that signinends reads. A program asks it
// over HTTP through package signinclient, and a test of one step can ask it as a signinends.Client in its own process.
// That one signs nothing: what it gives for a signed reply is a text that names the reply, so that a test can tell
// which one a program has stored.
package signinendstest

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/signinclient"
	"github.com/sjawhar/envoy/signinclient/signinclienttest"
	"github.com/sjawhar/envoy/signinends"
)

// Source is the name that the service signs its replies with.
const Source = signinclienttest.Source

// UnknownKind is a kind that no program asks for.
const UnknownKind signinends.Kind = "room"

// Service is the list and what a test does to it. It is a signinends.Client itself, and Start serves it over HTTP.
// Hold is how long Changes waits for an entry while there is none, and PageSize is the most entries of a page. Kinds
// are those that the program in the same process names, and nil is each but UnknownKind. Wait is how long each reply
// over HTTP has the program wait before its next request. Set them before the first request.
type Service struct {
	Hold     time.Duration
	Wait     time.Duration
	PageSize int
	Kinds    []signinends.Kind

	mu       sync.Mutex
	history  string
	entries  []signinends.Entry
	kept     int64
	fault    error
	skips    bool
	repeats  bool
	forges   bool
	rewinds  int
	replied  string
	changed  chan struct{}
	requests []string
	held     *heldPage
}

type heldPage struct {
	once        sync.Once
	asked, goOn chan struct{}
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
			Number: number, ID: fmt.Sprintf("%s-%d", s.history, number) + strings.Repeat("-again", s.rewinds), Time: time.Now().UTC().Truncate(time.Microsecond),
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

// Rename gives entry number another ID.
func (s *Service) Rename(number int64, id string) { s.change(func() { s.entries[number-1].ID = id }) }

// Skip has each later reply to Changes lack its first entry, which a signinclient.Client takes for malformed.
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

// Rewind takes the list back to its first entries, as a restore from a backup would without a new history, and answers
// the ones it took. Each later entry has another ID than the lost one of its number.
func (s *Service) Rewind(entries int) (taken []signinends.Entry) {
	s.change(func() {
		taken = slices.Clone(s.entries[entries:])
		s.entries = slices.Clone(s.entries[:entries])
		s.rewinds++
	})
	return taken
}

// Return brings entries back that a Rewind took from the end of the list.
func (s *Service) Return(taken []signinends.Entry) {
	s.change(func() { s.entries = append(s.entries, taken...) })
}

// Repeat has each later signed reply be the one before it, which answers another request.
func (s *Service) Repeat(repeats bool) { s.change(func() { s.repeats = repeats }) }

// Forge has another key sign each later reply, under the ID of the service's own one.
func (s *Service) Forge(forges bool) { s.change(func() { s.forges = forges }) }

// Fail has each later request end with err, or succeed again where err is nil.
func (s *Service) Fail(err error) { s.change(func() { s.fault = err }) }

// HoldLastPage has each later request over HTTP for a last page wait until goOn, which the end of the test calls as well.
// asked is closed once one waits.
func (s *Service) HoldLastPage(t testing.TB) (asked <-chan struct{}, goOn func()) {
	t.Helper()
	held := &heldPage{asked: make(chan struct{}), goOn: make(chan struct{})}
	s.change(func() { s.held = held })
	goOn = sync.OnceFunc(func() {
		s.change(func() { s.held = nil })
		close(held.goOn)
	})
	t.Cleanup(goOn)
	return held.asked, goOn
}

func (s *Service) waitForLastPage() {
	held := s.held
	if held == nil {
		return
	}
	held.once.Do(func() { close(held.asked) })
	s.mu.Unlock()
	<-held.goOn
	s.mu.Lock()
}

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

func (s *Service) restart(reason signinclient.Reason) error {
	return &signinends.RestartError{Reason: reason, Latest: s.position()}
}

func (s *Service) signed(request string) []byte {
	return fmt.Appendf(nil, "%s answered at %s %d, request %d", request, s.history, len(s.entries), len(s.requests))
}

func (s *Service) follows(after signinends.Position) error {
	switch {
	case after.History != s.history:
		return s.restart(signinclient.ReasonHistory)
	case after.Number > int64(len(s.entries)), after.Number > 0 && s.entries[after.Number-1].ID != after.EntryID:
		return s.restart(signinclient.ReasonConflict)
	case after.Number < min(s.kept, int64(len(s.entries))):
		return s.restart(signinclient.ReasonGap)
	}
	return s.fault
}

func (s *Service) unknown(at signinends.Position, entries []signinends.Entry) error {
	var kinds []signinends.Kind
	known := slices.DeleteFunc(slices.Clone(entries), func(entry signinends.Entry) bool {
		unknown := entry.Kind == UnknownKind || s.Kinds != nil && !slices.Contains(s.Kinds, entry.Kind)
		if unknown && !slices.Contains(kinds, entry.Kind) {
			kinds = append(kinds, entry.Kind)
		}
		return unknown
	})
	if len(known) == len(entries) {
		return nil
	}
	return &signinends.UnsupportedKindError{Count: len(entries) - len(known), Kinds: kinds, Known: known, Latest: at}
}

func (s *Service) after(ctx context.Context, after signinends.Position) ([]signinends.Entry, error) {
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
		}
		s.mu.Lock()
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
	}
	if err := s.follows(after); err != nil {
		return nil, err
	}
	entries := slices.Clone(s.entries[after.Number:])
	if s.skips && len(entries) > 0 {
		entries = entries[1:]
	}
	return entries, nil
}

func (s *Service) page(from signinends.Cursor) (at signinends.Position, entries []signinends.Entry, err error) {
	if s.fault != nil {
		return at, nil, s.fault
	}
	at = from.At
	if from == (signinends.Cursor{}) {
		at = s.position()
	} else if err := s.follows(at); err != nil {
		return at, nil, err
	}
	return at, slices.Clone(s.entries[from.After:min(from.After+int64(s.PageSize), at.Number)]), nil
}

func (s *Service) asked(request string) string {
	s.requests = append(s.requests, request)
	return request
}

func (s *Service) against(highest, at signinends.Position) error {
	if reason := signinends.Against(highest, at); reason != "" {
		return s.restart(reason)
	}
	return nil
}

// Changes is the one of signinends.Client. As a signinclient.Client does, it takes no highest that is behind after or
// has its entry ID.
func (s *Service) Changes(ctx context.Context, after, highest signinends.Position) (signinends.Changes, error) {
	if highest != after && (highest.History != after.History || highest.Number <= after.Number || highest.EntryID == after.EntryID) {
		return signinends.Changes{}, fmt.Errorf("the highest position %v is behind %v", highest, after)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	request := s.asked(fmt.Sprintf("changes %s %d", after.History, after.Number))
	entries, err := s.after(ctx, after)
	at := s.position()
	if err == nil && len(entries) > 0 && entries[0].Number != after.Number+1 {
		err = fmt.Errorf("%w: its entries are not consecutive", signinends.ErrMalformed)
	}
	if err == nil {
		err = s.against(highest, at)
	}
	if err == nil {
		err = s.unknown(at, entries)
	}
	if err != nil {
		return signinends.Changes{}, err
	}
	return signinends.Changes{Position: at, Entries: entries, Signed: s.signed(request)}, nil
}

// Snapshot is the one of signinends.Client.
func (s *Service) Snapshot(_ context.Context, from signinends.Cursor, highest signinends.Position) (signinends.Page, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	request := s.asked(fmt.Sprintf("page %d", from.After))
	at, entries, err := s.page(from)
	if err == nil {
		err = s.against(highest, at)
	}
	if err == nil {
		err = s.unknown(at, entries)
	}
	if err != nil {
		return signinends.Page{}, err
	}
	end := from.After + int64(len(entries))
	return signinends.Page{
		Position: at, Entries: entries, Next: signinends.Cursor{At: at, After: end}, Last: end == at.Number, Signed: s.signed(request),
	}, nil
}

// Start serves the list over HTTP until the end of the test, and answers its address and the keys that sign it.
func (s *Service) Start(t testing.TB) (address string, keys map[string]ed25519.PublicKey) {
	t.Helper()
	own, stranger := signinclienttest.New(t), signinclienttest.New(t)
	address = signinclienttest.Serve(t, func(question signinclienttest.Question) string {
		s.mu.Lock()
		defer s.mu.Unlock()
		content := s.content(question)
		switch {
		case content == nil:
			return "the service is at fault"
		case s.repeats:
			return s.replied
		case s.forges:
			return stranger.Reply(content)
		}
		s.replied = own.Reply(content)
		return s.replied
	})
	return address, map[string]ed25519.PublicKey{signinclienttest.KeyID: own.Public}
}

func (s *Service) content(question signinclienttest.Question) signinclienttest.Fields {
	var at signinends.Position
	var entries []signinends.Entry
	var err error
	outcome := "changes"
	if question.After != nil {
		after := signinends.Position(*question.After)
		s.asked(fmt.Sprintf("changes %s %d", after.History, after.Number))
		entries, err = s.after(context.Background(), after)
		at = s.position()
	} else {
		outcome = "page"
		from := signinends.Cursor{At: signinends.Position(question.Snapshot.At), After: question.Snapshot.After}
		s.asked(fmt.Sprintf("page %d", from.After))
		at, entries, err = s.page(from)
		if err == nil && from.After+int64(len(entries)) == at.Number {
			s.waitForLastPage()
		}
	}
	var restart *signinends.RestartError
	switch {
	case errors.As(err, &restart):
		content := question.Answer(string(restart.Reason), signinclienttest.Position(restart.Latest))
		content["wait_ms"] = s.Wait.Milliseconds()
		return content
	case err != nil:
		return nil
	}
	var ends []signinclienttest.Entry
	for _, entry := range entries {
		ends = append(ends, signinclienttest.Entry{Number: entry.Number, EntryID: entry.ID, Time: entry.Time, Kind: string(entry.Kind), Parts: entry.Parts})
	}
	content := question.Answer(outcome, signinclienttest.Position(at), ends...)
	content["wait_ms"] = s.Wait.Milliseconds()
	if outcome == "page" {
		content["more"] = question.Snapshot.After+int64(len(entries)) != at.Number
	}
	return content
}
