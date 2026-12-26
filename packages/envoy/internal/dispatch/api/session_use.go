package api

import (
	"context"
	"slices"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/privacyanswer"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	sessionUseTimeout  = time.Second
	sessionTuplesRetry = time.Second
)

var sessionTuplesMarkedQuery = `select ` + store.SessionTuplesMarkedSQL(`$1::text`)

func heldToOneProject(caller ciphertoken.Caller) bool {
	return (caller.ProjectScope == ciphertoken.ProjectScopeNamed || caller.ResultsOnly) && len(caller.Projects) == 1
}

func (s *server) recordProvenSession(ctx context.Context, caller ciphertoken.Caller) error {
	use := store.SessionUse{Session: caller.Session, Person: caller.Person, Projects: caller.Projects, Broker: true}
	if heldToOneProject(caller) {
		use.Project = caller.Projects[0]
	}
	return s.recordSessionUse(store.WithSystemWork(store.WithoutBeforeCommit(asof.WithoutCut(ctx))), use, false)
}

func (s *server) recordNamedSession(ctx context.Context, caller model.Actor, session string) error {
	if _, past := asof.CutFrom(ctx); past || credentialProvesSession(caller) {
		return nil
	}
	use := store.SessionUse{Session: session}
	if caller.Owner != nil {
		use.Person = model.CanonicalLogin(*caller.Owner)
	}
	if caller.Credential != nil {
		use.Projects = caller.Credential.Projects
	}
	return s.recordSessionUse(store.WithoutBeforeCommit(ctx), use, true)
}

func (s *server) recordSessionUse(ctx context.Context, use store.SessionUse, named bool) error {
	if s.deps.Store == nil || use.Session == "" || s.sessionRecords.recorded(use) {
		return nil
	}
	tx, err := s.begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	var settled, marked bool
	if err := store.AsOwner(ctx, tx, store.OwnerRecordsSessionUse, func(tx pgx.Tx) error {
		var err error
		settled, err = store.RecordSessionUse(ctx, tx, use)
		if err == nil && named {
			marked, err = sessionTuplesMarked(ctx, tx, use.Session)
		}
		return err
	}); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	if marked {
		if err := s.followSessionTuples(ctx, use.Session); err != nil {
			return err
		}
	}
	if !settled {
		return nil
	}
	s.sessionRecords.mu.Lock()
	defer s.sessionRecords.mu.Unlock()
	s.sessionRecords.remember(use.Session).use = use
	return nil
}

func sessionTuplesMarked(ctx context.Context, q store.Queryer, session string) (bool, error) {
	var marked bool
	err := store.AsOwnerIn(ctx, q, store.OwnerRecordsSessionUse, func(q store.Queryer) error {
		return q.QueryRow(ctx, sessionTuplesMarkedQuery, session).Scan(&marked)
	})
	return marked, err
}

func (s *server) knownPublic(ctx context.Context, q store.Queryer) bool {
	ctx, cancel := s.clock().WithTimeout(ctx, sessionUseTimeout)
	defer cancel()
	required, err := privacyanswer.Required(ctx, q)
	return err == nil && !required
}

func (s *server) followSessionTuples(ctx context.Context, session string) error {
	ctx, cancel := boundedTransaction(ctx)
	defer cancel()
	if s.knownPublic(ctx, s.deps.System.Pool) {
		return nil
	}
	return s.drainSessionTuples(ctx, session)
}

func (s *server) drainSessionTuples(ctx context.Context, session string) error {
	err := settleSessionTuples(ctx, s.deps.System, s.clock(), session)
	if stoppedBeforeCommit(ctx, err) {
		return sessionTuplesTimeout()
	}
	return err
}

func sessionTuplesTimeout() error {
	return errorf(apicode.TransactionTimeout,
		"the session's tuple keys could not be prepared within %s, so the request was not applied; retry the request",
		serverTransactionBound)
}

func settleSessionTuples(ctx context.Context, system *store.Store, c clock.Clock, session string) error {
	ctx = store.WithSystemWork(store.WithoutBeforeCommit(asof.WithoutCut(ctx)))
	for {
		state, err := system.StepSessionTuples(ctx, session)
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if !store.ReadSQLState(err).Is(pgerrcode.LockNotAvailable, "25P04", pgerrcode.DeadlockDetected) {
				return err
			}
			if err := c.Sleep(ctx, sessionTuplesRetry); err != nil {
				return err
			}
			continue
		}
		if !state.Marked {
			return nil
		}
	}
}

func (records *sessionRecords) recorded(use store.SessionUse) bool {
	records.mu.Lock()
	defer records.mu.Unlock()
	element, held := records.items[use.Session]
	if !held {
		return false
	}
	records.order.MoveToFront(element)
	last := element.Value.(*sessionRecord).use
	return last.Session == use.Session && last.Person == use.Person && last.Project == use.Project &&
		last.Broker == use.Broker && slices.Equal(last.Projects, use.Projects)
}
