package api

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/dispatch/privacyanswer"
	"github.com/sjawhar/envoy/internal/dispatch/sessionuse"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// SessionUseFloorStore reads and conditionally replaces Dispatch's opaque hub floor.
type SessionUseFloorStore interface {
	Read(context.Context) (envoybus.SessionUseFloorEntry, error)
	Write(context.Context, []byte, uint64) (uint64, error)
}

// SessionUseService orders immutable database evidence before its bounded hub publication.
// DatabaseGeneration must be the store pool's connection-break generation, not LISTEN's.
type SessionUseService struct {
	Store              *store.Store
	Floor              SessionUseFloorStore
	PrivacyAnswer      *privacyanswer.Guard
	PrivacyHubAbsent   bool
	BrokerConfigured   bool
	DatabaseGeneration func() uint64
	Clock              clock.Clock
	Log                *slog.Logger

	mu         sync.Mutex
	publishing chan struct{}
	pending    map[string]*pendingSessionUse
	observed   bool
	generation uint64
	floor      sessionuse.Floor
}

type pendingSessionUse struct {
	session string
	since   time.Time
	alerted bool
	retry   func(context.Context) error
}

func (s *SessionUseService) clock() clock.Clock {
	if s.Clock != nil {
		return s.Clock
	}
	return clock.Real()
}

func (s *SessionUseService) logger() *slog.Logger {
	if s.Log != nil {
		return s.Log
	}
	return slog.Default()
}

// HubObserved is false until this process reads the hub in the current database generation.
func (s *SessionUseService) HubObserved() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.observed && s.DatabaseGeneration != nil && s.generation == s.DatabaseGeneration()
}

// Complete joins process-local hub observation with the caller's database snapshot. A use that this process still tries to
// record leaves the evidence incomplete.
func (s *SessionUseService) Complete(ctx context.Context, q store.Queryer) (bool, error) {
	s.mu.Lock()
	observed, generation, floor, unrecorded := s.observed, s.generation, s.floor, len(s.pending) != 0
	s.mu.Unlock()
	if unrecorded {
		return false, nil
	}
	if !s.BrokerConfigured {
		return store.SessionUseEvidenceReady(ctx, q, 0, nil, false)
	}
	if !observed || s.DatabaseGeneration == nil || generation != s.DatabaseGeneration() {
		return false, nil
	}
	ready, err := store.SessionUseEvidenceReady(ctx, q, floor.Broker, floor.Outstanding, true)
	return ready && generation == s.DatabaseGeneration(), err
}

// Ingest confirms only committed rows, then refreshes the answer after the hub attempt.
func (s *SessionUseService) Ingest(ctx context.Context, batch oauthwire.NumberedUses) (oauthwire.UseConfirmation, error) {
	ctx = store.WithSystemWork(store.WithoutBeforeCommit(ctx))
	ctx, cancel := s.clock().WithTimeout(ctx, serverTransactionBound)
	defer cancel()
	tx, err := s.Store.Pool.Begin(ctx)
	if err != nil {
		return oauthwire.UseConfirmation{}, err
	}
	defer tx.Rollback(context.Background())
	var committed oauthwire.UseConfirmation
	err = store.AsOwner(ctx, tx, store.OwnerRecordsSessionUse, func(tx pgx.Tx) error {
		var err error
		committed, err = store.IngestBrokerUses(ctx, tx, batch)
		return err
	})
	if err != nil {
		return oauthwire.UseConfirmation{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return oauthwire.UseConfirmation{}, err
	}
	if err := s.Publish(ctx); err != nil {
		s.logger().Warn("dispatch: publish committed session-use evidence", "error", err)
	}
	stored := storedSessionUseOn(ctx, s.PrivacyAnswer, s.PrivacyHubAbsent)
	tx, err = s.Store.Pool.Begin(ctx)
	if err != nil {
		return oauthwire.UseConfirmation{}, err
	}
	defer tx.Rollback(context.Background())
	var answer oauthwire.UseConfirmation
	err = store.AsOwner(ctx, tx, store.OwnerRecordsSessionUse, func(tx pgx.Tx) error {
		var err error
		answer, err = store.ReadSessionUseConfirmation(ctx, tx, batch, committed)
		if err != nil {
			return err
		}
		answer.EffectiveOn, err = s.effectiveOn(ctx, tx, stored)
		return err
	})
	if err != nil {
		return oauthwire.UseConfirmation{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return oauthwire.UseConfirmation{}, err
	}
	return answer, nil
}

func (s *SessionUseService) effectiveOn(ctx context.Context, q store.Queryer, stored *bool) (*bool, error) {
	var required bool
	if err := q.QueryRow(ctx, `select turned_on_at is not null or (`+privacyanswer.RequiredSQL+`) from public.row_security_switch where singleton`).Scan(&required); err != nil {
		return nil, err
	}
	if required {
		return new(true), nil
	}
	return stored, nil
}

func storedSessionUseOn(ctx context.Context, guard *privacyanswer.Guard, absent bool) *bool {
	if absent {
		return new(false)
	}
	if guard == nil || guard.Client == nil {
		return nil
	}
	entry, err := guard.Client.Read(ctx)
	if err != nil {
		return nil
	}
	switch entry.Kind {
	case envoybus.PrivacyAnswerPut:
		switch string(entry.Value) {
		case envoybus.PrivacyAnswerOpen:
			return new(false)
		case envoybus.PrivacyAnswerRestricted:
			return new(true)
		}
	}
	return nil
}

// Publish observes the hub before replacing its floor; unknown identities become durable losses.
// An exact retention acknowledgement or replicated closure is the only reason an identity drops out.
func (s *SessionUseService) Publish(ctx context.Context) error {
	if !s.BrokerConfigured {
		return nil
	}
	ctx, cancel := s.clock().WithTimeout(store.WithSystemWork(store.WithoutBeforeCommit(ctx)), sessionUseTimeout)
	defer cancel()
	s.mu.Lock()
	if s.publishing == nil {
		s.publishing = make(chan struct{}, 1)
	}
	turn := s.publishing
	s.mu.Unlock()
	select {
	case turn <- struct{}{}:
		defer func() { <-turn }()
	case <-ctx.Done():
		return ctx.Err()
	}
	if s.Floor == nil || s.DatabaseGeneration == nil {
		return errors.New("session-use floor requires its hub and database generation")
	}
	generation := s.DatabaseGeneration()
	for ctx.Err() == nil {
		entry, err := s.Floor.Read(ctx)
		if err != nil {
			return err
		}
		var remote sessionuse.Floor
		switch entry.Kind {
		case envoybus.PrivacyAnswerAbsent:
		case envoybus.PrivacyAnswerPut:
			remote, err = sessionuse.ParseFloor(entry.Value)
			if err != nil {
				return err
			}
		default:
			return errors.New("session-use floor is not an authoritative client value")
		}
		if generation != s.DatabaseGeneration() {
			return errors.New("database connection changed while reading the session-use floor")
		}
		desired, err := s.observe(ctx, remote)
		if err != nil {
			return err
		}
		body, err := desired.MarshalJSON()
		if err != nil {
			return err
		}
		if entry.Kind != envoybus.PrivacyAnswerPut || !bytes.Equal(body, entry.Value) {
			if _, err := s.Floor.Write(ctx, body, entry.Revision); err != nil {
				if envoybus.SessionUseFloorMoved(err) {
					continue
				}
				return err
			}
		}
		if generation != s.DatabaseGeneration() {
			return errors.New("database connection changed while publishing the session-use floor")
		}
		s.mu.Lock()
		s.observed, s.generation, s.floor = true, generation, desired
		s.mu.Unlock()
		return nil
	}
	return ctx.Err()
}

func (s *SessionUseService) observe(ctx context.Context, remote sessionuse.Floor) (sessionuse.Floor, error) {
	tx, err := s.Store.Pool.Begin(ctx)
	if err != nil {
		return sessionuse.Floor{}, err
	}
	defer tx.Rollback(context.Background())
	var desired sessionuse.Floor
	err = store.AsOwner(ctx, tx, store.OwnerRecordsSessionUse, func(tx pgx.Tx) error {
		state, err := store.ObserveSessionUseFloor(ctx, tx, remote.Broker, remote.Outstanding)
		if err != nil {
			return err
		}
		desired.Broker = max(state.Broker, remote.Broker)
		desired.Outstanding, err = store.ReadSessionUseOutstanding(ctx, tx)
		return err
	})
	if err != nil {
		return sessionuse.Floor{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return sessionuse.Floor{}, fmt.Errorf("commit the observed session-use floor: %w", err)
	}
	return desired, nil
}

// Run retries hub observation in each process, including processes that receive no broker messages.
func (s *SessionUseService) Run(ctx context.Context) {
	for ctx.Err() == nil {
		if err := s.Publish(ctx); err != nil && ctx.Err() == nil {
			s.logger().Warn("dispatch: reconcile the session-use floor", "error", err)
		}
		s.RetryPending(ctx)
		if err := s.clock().Sleep(ctx, 5*time.Second); err != nil {
			return
		}
	}
}

func (s *SessionUseService) rememberUnrecorded(key, session string, retry func(context.Context) error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.pending == nil {
		s.pending = make(map[string]*pendingSessionUse)
	}
	if _, found := s.pending[key]; !found {
		s.pending[key] = &pendingSessionUse{session: session, since: s.clock().Now(), retry: retry}
	}
}

// RetryPending retries public uses that could not commit and alerts once after ten minutes.
func (s *SessionUseService) RetryPending(ctx context.Context) {
	s.mu.Lock()
	pending := make(map[string]*pendingSessionUse, len(s.pending))
	for key, use := range s.pending {
		pending[key] = use
	}
	s.mu.Unlock()
	for key, use := range pending {
		if ctx.Err() != nil {
			return
		}
		err := use.retry(ctx)
		s.mu.Lock()
		if err == nil {
			if s.pending[key] == use {
				delete(s.pending, key)
			}
		} else if !use.alerted && s.clock().Now().Sub(use.since) >= 10*time.Minute {
			use.alerted = true
			s.logger().Error("dispatch: a session use has not been recorded for ten minutes; mark its use unknown before making a project private",
				"session", use.session, "error", err)
		}
		s.mu.Unlock()
	}
}
