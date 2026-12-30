package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"reflect"
	"slices"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/privacyanswer"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	sessionUseTimeout = time.Second
	sessionUseBegin   = `begin; set local lock_timeout = '200ms'`
	sessionTieRetry   = `select set_config('lock_timeout', ceil(extract(epoch from current_setting('transaction_timeout')::interval) * 800)::text, true)
		where current_setting('lock_timeout')::interval not between interval '1 ms' and current_setting('transaction_timeout')::interval * 0.8`
)

const sessionTuplesRetry = time.Second

var sessionTuplesMarkedQuery = `select ` + store.SessionTuplesMarkedSQL(`$1::text`)

func heldToOneProject(caller ciphertoken.Caller) bool {
	return (caller.ProjectScope == ciphertoken.ProjectScopeNamed || caller.ResultsOnly) && len(caller.Projects) == 1
}

func (s *server) recordProvenSession(ctx context.Context, caller ciphertoken.Caller) error {
	use := store.SessionUse{Session: caller.Session, Person: caller.Person, Projects: caller.Projects, Broker: true}
	if heldToOneProject(caller) {
		use.Project = caller.Projects[0]
	}
	return s.recordSessionUse(asof.WithoutCut(ctx), use, false, caller.SessionUse)
}

func (s *server) recordNamedSession(ctx context.Context, caller model.Actor, session string) error {
	noteNamedAgent(ctx, session)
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
	return s.recordSessionUse(ctx, use, true, nil)
}

func (s *server) recordNamedRead(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		caller, human, admitted := admittedCallerOf(r)
		if admitted && !human && !credentialProvesSession(caller) {
			if session := requestSession(r); session != "" {
				if err := s.recordNamedSession(r.Context(), caller, session); err != nil {
					s.writeHandlerError(w, r, err)
					return
				}
			}
		}
		next(w, r)
	}
}

type sessionUseState struct {
	settled bool
	marked  bool
	own     int64
	proven  *oauthwire.NumberedUse
}

func (s *server) recordSessionUse(ctx context.Context, use store.SessionUse, named bool, proven *oauthwire.NumberedUse) error {
	if s.deps.Store == nil || use.Session == "" || len(use.Session) > store.MaxSessionIDBytes || s.sessionRecords.recorded(use, proven) {
		return nil
	}
	if _, err := s.readyPool(); err != nil {
		return err
	}
	ctx = store.WithSystemWork(store.WithoutBeforeCommit(ctx))
	if !named && proven == nil && !s.knownPublic(ctx, s.deps.Store.Pool) {
		return errorf(apicode.DatabaseUnavailable, "the broker credential has no exact session-use record; retry when its use can be recorded")
	}
	state, unrecorded := s.writeSessionUseBriefly(ctx, use, named, proven)
	if unrecorded == nil {
		return s.finishSessionUse(ctx, use, state)
	}
	if s.knownPublic(ctx, s.deps.Store.Pool) {
		s.log().Warn("dispatch: a session's use was not recorded, so the request goes on without the record",
			"session", use.Session, "error", unrecorded)
		if s.deps.SessionUses != nil {
			key, _ := json.Marshal(struct {
				Use    store.SessionUse
				Proven *oauthwire.NumberedUse
			}{use, proven})
			s.deps.SessionUses.rememberUnrecorded(string(key), use.Session, func(ctx context.Context) error {
				state, err := s.writeSessionUseBriefly(store.WithSystemWork(ctx), use, named, proven)
				if err != nil {
					return err
				}
				return s.finishSessionUse(ctx, use, state)
			})
		}
		return nil
	}
	ctx, cancel := boundedTransaction(ctx)
	defer cancel()
	tx, err := s.begin(ctx)
	if err == nil {
		state, err = s.writeSessionUse(ctx, tx, use, named, proven)
	}
	if stoppedBeforeCommit(ctx, err) {
		return errorf(apicode.TransactionTimeout,
			"the session's use could not be recorded within %s, so the request was not applied; retry the request",
			serverTransactionBound)
	}
	if err != nil {
		return errorf(apicode.DatabaseUnavailable, "the session's use could not be recorded, so the request was not applied; retry the request")
	}
	return s.finishSessionUse(ctx, use, state)
}

func (s *server) finishSessionUse(ctx context.Context, use store.SessionUse, state sessionUseState) error {
	if state.own != 0 && s.deps.SessionUses != nil {
		if err := s.deps.SessionUses.Publish(ctx); err != nil {
			s.log().Warn("dispatch: publish a committed session use", "session", use.Session, "error", err)
		}
	}
	if state.marked {
		if err := s.followSessionTuples(ctx, use.Session); err != nil {
			return err
		}
	}
	if state.settled {
		s.sessionRecords.mu.Lock()
		record := s.sessionRecords.remember(use.Session)
		record.use, record.proven = use, state.proven
		s.sessionRecords.mu.Unlock()
	}
	return nil
}

func sessionTuplesMarked(ctx context.Context, q store.Queryer, session string) (bool, error) {
	var marked bool
	err := store.AsOwnerIn(ctx, q, store.OwnerRecordsSessionUse, func(q store.Queryer) error {
		return q.QueryRow(ctx, sessionTuplesMarkedQuery, session).Scan(&marked)
	})
	return marked, err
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

func (s *server) knownPublic(ctx context.Context, q store.Queryer) bool {
	ctx, cancel := s.clock().WithTimeout(ctx, sessionUseTimeout)
	defer cancel()
	var required bool
	err := store.AsOwnerIn(ctx, q, store.OwnerReadsAccess, func(q store.Queryer) error {
		return q.QueryRow(ctx, `select turned_on_at is not null or (`+privacyanswer.RequiredSQL+`) from public.row_security_switch where singleton`).Scan(&required)
	})
	if err != nil || required {
		return false
	}
	if s.deps.PrivacyHubAbsent {
		return true
	}
	on := storedSessionUseOn(ctx, s.deps.PrivacyAnswer, s.deps.PrivacyHubAbsent)
	return on != nil && !*on
}

func (s *server) writeSessionUseBriefly(ctx context.Context, use store.SessionUse, named bool, proven *oauthwire.NumberedUse) (sessionUseState, error) {
	ctx, cancel := s.clock().WithTimeout(ctx, sessionUseTimeout)
	defer cancel()
	tx, err := s.deps.Store.Pool.BeginTx(ctx, pgx.TxOptions{BeginQuery: sessionUseBegin})
	if err != nil {
		return sessionUseState{}, err
	}
	return s.writeSessionUse(ctx, tx, use, named, proven)
}

func (s *server) writeSessionUse(ctx context.Context, tx pgx.Tx, use store.SessionUse, named bool, proven *oauthwire.NumberedUse) (sessionUseState, error) {
	defer tx.Rollback(ctx)
	state := sessionUseState{proven: proven}
	if err := store.AsOwner(ctx, tx, store.OwnerRecordsSessionUse, func(tx pgx.Tx) error {
		if !named && proven != nil && (proven.Kind != oauthwire.UseRecord || proven.Session != use.Session) {
			return errors.New("the broker credential has no exact original session-use evidence")
		}
		var err error
		if named {
			projects := slices.Clone(use.Projects)
			if projects == nil {
				projects = []string{}
			}
			state.own, err = store.RecordOwnSessionUse(ctx, tx, oauthwire.OwnSessionUse{
				Kind: oauthwire.OwnUseRecord, Session: use.Session, Person: new(use.Person),
				Projects: &projects, TranscriptSources: json.RawMessage("null"),
			}, s.deps.SessionUses != nil && s.deps.SessionUses.BrokerConfigured)
		} else if proven != nil {
			state.own, err = store.RecordProvenSessionUse(ctx, tx, *proven, s.deps.SessionUses != nil && s.deps.SessionUses.BrokerConfigured)
		}
		if err == nil {
			state.settled, err = store.RecordSessionUse(ctx, tx, use)
			state.settled = state.settled && (named || proven != nil)
		}
		if err == nil && named {
			state.marked, err = sessionTuplesMarked(ctx, tx, use.Session)
		}
		return err
	}); err != nil {
		return sessionUseState{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return sessionUseState{}, err
	}
	return state, nil
}

func (s *server) tieSession(ctx context.Context, pool *store.Pool, session, person string) (bool, error) {
	ctx = store.WithoutBeforeCommit(asof.WithoutCut(ctx))
	err := writeSessionTie(ctx, pool, pgx.TxOptions{BeginQuery: sessionUseBegin}, session, person)
	if !store.ReadSQLState(err).Is(pgerrcode.LockNotAvailable) {
		return err == nil, err
	}
	if s.knownPublic(ctx, pool) {
		s.log().Warn("dispatch: a session was not tied to its person, so the request goes on without the tie",
			"session", session, "error", err)
		return false, nil
	}
	ctx, cancel := boundedTransaction(ctx)
	defer cancel()
	err = writeSessionTie(ctx, pool, pgx.TxOptions{}, session, person)
	if stoppedBeforeCommit(ctx, err) {
		return false, errorf(apicode.TransactionTimeout,
			"the session's person could not be recorded within %s, so the request was not applied; retry the request",
			serverTransactionBound)
	}
	return err == nil, err
}

func writeSessionTie(ctx context.Context, pool *store.Pool, options pgx.TxOptions, session, person string) error {
	tx, err := pool.BeginTx(ctx, options)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err := limitToTransactionBound(ctx, tx); err != nil {
		return err
	}
	if underTransactionBound(ctx) {
		if _, err := tx.Exec(ctx, sessionTieRetry); err != nil {
			return err
		}
	}
	if err := access.TieSession(ctx, tx, session, person); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (records *sessionRecords) recorded(use store.SessionUse, proven *oauthwire.NumberedUse) bool {
	records.mu.Lock()
	defer records.mu.Unlock()
	element, held := records.items[use.Session]
	if !held {
		return false
	}
	records.order.MoveToFront(element)
	record := element.Value.(*sessionRecord)
	last := record.use
	return last.Session == use.Session && last.Person == use.Person && last.Project == use.Project &&
		last.Broker == use.Broker && slices.Equal(last.Projects, use.Projects) && reflect.DeepEqual(record.proven, proven)
}
