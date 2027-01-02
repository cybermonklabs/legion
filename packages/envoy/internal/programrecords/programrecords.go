// Package programrecords keeps a stack's program records (natsgrant.ProgramRecords) as their file says
// them now, for each service that gives rights by them.
//
// A service starts with no file that it may not read or that holds a wrong record. Once it runs, it goes on
// with the records that it took last while the file is in such a state, so that nobody loses a right by it and
// nobody gets a new one.
package programrecords

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/natsgrant"
)

// Every is how often a running service reads the file again.
const Every = 5 * time.Second

// Settings are the file and how a service reads it. Parse returns an error for a file that the service cannot
// use.
type Settings struct {
	Path  string
	Parse func(raw []byte) (*natsgrant.ProgramRecords, error)
	Clock clock.Clock
	Log   *slog.Logger
}

// Source is the records of one file. Open makes it, and Run keeps it up to date.
type Source struct {
	settings Settings
	judged   judgement

	mu      sync.Mutex
	records *natsgrant.ProgramRecords
	fault   error
}

type judgement struct {
	raw     []byte
	records *natsgrant.ProgramRecords
	fault   error
}

// Open reads the file, and returns an error where a service may not start with it.
func Open(settings Settings) (*Source, error) {
	s := &Source{settings: settings}
	if err := s.read(); err != nil {
		return nil, err
	}
	s.records = s.judged.records
	return s, nil
}

func (s *Source) read() error {
	raw, err := os.ReadFile(s.settings.Path)
	if err != nil {
		return fmt.Errorf("program records: %w", err)
	}
	if s.judged.raw == nil || !bytes.Equal(raw, s.judged.raw) {
		records, err := s.settings.Parse(raw)
		if err != nil {
			err = fmt.Errorf("program records: %s: %w", s.settings.Path, err)
		}
		s.judged = judgement{raw: raw, records: records, fault: err}
	}
	return s.judged.fault
}

// Current is the records that the service goes by. The error says why the file as it stands now cannot take
// their place.
func (s *Source) Current() (*natsgrant.ProgramRecords, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.records, s.fault
}

// Run reads the file again each time that Every has passed, until ctx ends.
func (s *Source) Run(ctx context.Context) {
	ticker := clock.NewTicker(s.settings.Clock, Every, false)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C():
			ticker.Took()
		}
		s.Reread()
		ticker.Next()
	}
}

// Reread reads the file once. Run does so at each turn, and nobody may call it beside Run.
func (s *Source) Reread() {
	fault := s.read()
	s.mu.Lock()
	was, changed := s.fault, fault == nil && s.records != s.judged.records
	s.fault = fault
	if changed {
		s.records = s.judged.records
	}
	s.mu.Unlock()
	switch {
	case changed:
		s.settings.Log.Info("program records: the changed file counts from now on", "file", s.settings.Path)
	case fault != nil && (was == nil || was.Error() != fault.Error()):
		s.settings.Log.Error("program records: the file cannot be used, so the rights that it gave before go on and nobody gets a new one",
			"file", s.settings.Path, "error", strings.ReplaceAll(fault.Error(), "\n", "; "))
	}
}
