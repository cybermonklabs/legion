package legionagents

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/listenerwire"
)

// Terminal is the pending record of one terminal evidence read (INFRA-204): Dispatch's POST
// listenerwire.AnswerTerminalPath, which the listener forwards to the Legion daemon of Project, and
// the daemon's answer, which its POST to AnswerTerminalPath/<id> writes into Answer.
//
// The record lives in this bucket, under terminal.<id>, so that the daemon's answer reaches the
// waiting request whichever listener replica it lands on. Every replica of every listener machine
// shares the bucket, and the listener's NATS user writes, reads and deletes any of its keys already
// (natsgrant.KVWrite of bus.ListenerBuckets), so the read needs no grant it lacks. The terminal
// read depends on this registry being open anyway: it reads the session's entry. No reader of the
// registry reads these keys: every Store read names session., issue., role. or project. keys.
//
// The bucket keeps no TTL, so the waiting replica deletes its record when it answers. A replica
// that stops mid-read leaves its record; past Deadline it answers as no record, and it holds a few
// hundred bytes. Each delete leaves the bucket's small delete marker: the listener may not purge
// this bucket's stream.
type Terminal struct {
	Project  string                             `json:"project"`
	Session  string                             `json:"session"`
	Claim    string                             `json:"claim"`
	Deadline string                             `json:"deadline"`
	Answer   *listenerwire.AnswerTerminalAnswer `json:"answer,omitempty"`
}

func terminalKey(id string) string { return "terminal." + id }

// ValidateTerminalID takes an id of listenerwire.ValidAnswerTerminalToken, so it is one key token.
func ValidateTerminalID(id string) error {
	if !listenerwire.ValidAnswerTerminalToken(id) {
		return invalid("terminal read id %q is not 20 to 64 letters, digits, - or _", id)
	}
	return nil
}

// CreateTerminal writes the pending record of id, which must not exist.
func (s *Store) CreateTerminal(ctx context.Context, id string, record Terminal) error {
	if err := ValidateTerminalID(id); err != nil {
		return err
	}
	value, err := json.Marshal(record)
	if err != nil {
		return fmt.Errorf("encode terminal read %s: %w", id, err)
	}
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("write terminal read %s: %w", id, err)
	}
	callCtx, cancel := context.WithTimeout(ctx, s.readWait)
	defer cancel()
	if _, err := s.bucket().CreateWithin(callCtx, terminalKey(id), value); err != nil {
		return fmt.Errorf("write terminal read key %s: %w", terminalKey(id), err)
	}
	return nil
}

// Terminal reads the pending record of id and its revision. A record that is not there, one deleted
// included, is ErrNotFound.
func (s *Store) Terminal(ctx context.Context, id string) (Terminal, uint64, error) {
	if err := ValidateTerminalID(id); err != nil {
		return Terminal{}, 0, err
	}
	if err := ctx.Err(); err != nil {
		return Terminal{}, 0, err
	}
	callCtx, cancel := context.WithTimeout(ctx, s.readWait)
	defer cancel()
	found, err := s.bucket().GetWithin(callCtx, terminalKey(id))
	eventline.APIError("Store.Terminal", "DIRECT.GET", err)
	if errors.Is(err, nats.ErrKeyNotFound) {
		return Terminal{}, 0, fmt.Errorf("%w terminal read %s", ErrNotFound, id)
	}
	if err != nil {
		return Terminal{}, 0, fmt.Errorf("read terminal read %s: %w", id, err)
	}
	var record Terminal
	if err := json.Unmarshal(found.Value(), &record); err != nil {
		return Terminal{}, 0, fmt.Errorf("%w: terminal read %s: %w", ErrMalformedRecord, id, err)
	}
	return record, found.Revision(), nil
}

// AnswerTerminal writes record over the pending record of id at revision. A write since that
// revision refuses it with the bucket's compare-and-swap conflict (bus.IsCASConflict).
func (s *Store) AnswerTerminal(ctx context.Context, id string, revision uint64, record Terminal) error {
	if err := ValidateTerminalID(id); err != nil {
		return err
	}
	value, err := json.Marshal(record)
	if err != nil {
		return fmt.Errorf("encode terminal read %s: %w", id, err)
	}
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("write terminal read %s: %w", id, err)
	}
	callCtx, cancel := context.WithTimeout(ctx, s.readWait)
	defer cancel()
	if _, err := s.bucket().UpdateWithin(callCtx, terminalKey(id), value, revision); err != nil {
		return fmt.Errorf("answer terminal read key %s: %w", terminalKey(id), err)
	}
	return nil
}

// DeleteTerminal deletes the pending record of id.
func (s *Store) DeleteTerminal(ctx context.Context, id string) error {
	if err := ValidateTerminalID(id); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("delete terminal read %s: %w", id, err)
	}
	callCtx, cancel := context.WithTimeout(ctx, s.readWait)
	defer cancel()
	if err := s.bucket().DeleteWithin(callCtx, terminalKey(id)); err != nil {
		return fmt.Errorf("delete terminal read key %s: %w", terminalKey(id), err)
	}
	return nil
}
