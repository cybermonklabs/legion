package api

import (
	"context"
	"net/http"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// queryer is the pgx surface shared by the pool and a transaction, which a judge reads on.
type queryer interface {
	Exec(ctx context.Context, sql string, args ...any) (pgx.CommandTag, error)
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// ruleStep is one planned step a capability check judges: its route and the key its path names.
type ruleStep struct {
	route, key string
}

// capabilityJudge is a route's judge, registered as a method expression such as
// (*server).judgeSteps.
type capabilityJudge func(s *server, ctx context.Context, q queryer, step ruleStep) (*ruleAtCall, error)

// capabilityJudges is the judge of each route a capability check judges, by route.
var capabilityJudges = map[string]capabilityJudge{}

// stepBodyTargetRead answers whether the rows a step's body names are held.
type stepBodyTargetRead func(s *server, ctx context.Context, q queryer, step ruleStep) (bool, error)

// stepBodyTargets is the read of the body-named targets of each route that has them; no route
// of this tree has one.
var stepBodyTargets = map[string]stepBodyTargetRead{}

// declareStepBodyTargets declares read the read of route's body-named targets.
func declareStepBodyTargets(route string, read stepBodyTargetRead) bool {
	stepBodyTargets[route] = read
	return true
}

// sharedPool is the server's pool.
var sharedPool = &pgxpool.Pool{}

// readyPool is the server's pool once it is ready.
func (s *server) readyPool() (*pgxpool.Pool, error) { return sharedPool, nil }

// judgeStep judges step on q, the check's read-only transaction: the read of the step's
// body-named targets, then the route's judge.
func (s *server) judgeStep(ctx context.Context, q queryer, step ruleStep, judge capabilityJudge) (*ruleAtCall, error) {
	if read, declared := stepBodyTargets[step.route]; declared {
		readable, err := read(s, ctx, q, step)
		if err != nil {
			return nil, err
		}
		if !readable {
			return nil, nil
		}
	}
	return judge(s, ctx, q, step)
}

// The capability route's handler.
func (s *server) postCapabilityCheck(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	pool, err := s.readyPool()
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if err := s.resolveCaller(ctx, pool); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	defer func() { _ = tx.Rollback(ctx) }()
	step := ruleStep{route: r.URL.Path}
	atCall, err := s.judgeStep(ctx, tx, step, capabilityJudges[step.route])
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if err := tx.Rollback(ctx); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, atCall)
}

// handleSteps serves POST /api/v2/writes/steps.
func (s *server) handleSteps(w http.ResponseWriter, r *http.Request) {
	_ = noteStep(ledgerWriter{}, r.URL.Path)
	_ = runStep(writeStepRow)
}

// handleComments serves POST /api/v2/writes/comments.
func (s *server) handleComments(w http.ResponseWriter, r *http.Request) {}

// handleDrafts serves POST /api/v2/writes/drafts.
func (s *server) handleDrafts(w http.ResponseWriter, r *http.Request) {}
