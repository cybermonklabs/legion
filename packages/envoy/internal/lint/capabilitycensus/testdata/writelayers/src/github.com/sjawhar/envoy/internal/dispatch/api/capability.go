package api

import (
	"context"
	"errors"
	"fmt"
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

// judgeStep judges step on q, the check's read-only transaction: the step's count, the read of
// the step's body-named targets, then the route's judge, on an unreadQueryer in place of q where
// the body names no key.
func (s *server) judgeStep(ctx context.Context, q queryer, step ruleStep, judge capabilityJudge) (*ruleAtCall, error) {
	if err := scanStep(ctx, q, step.route); err != nil {
		return nil, err
	}
	if read, declared := stepBodyTargets[step.route]; declared {
		readable, err := read(s, ctx, q, step)
		if err != nil {
			return nil, err
		}
		if !readable {
			return nil, nil
		}
	}
	if step.key == "" {
		q = unreadQueryer{}
	}
	return judge(s, ctx, q, step)
}

// unreadQueryer answers each statement with errUnread.
type unreadQueryer struct{}

var errUnread = errors.New("the step's target is unread")

func (unreadQueryer) Exec(context.Context, string, ...any) (pgx.CommandTag, error) {
	return pgx.CommandTag{}, errUnread
}

func (unreadQueryer) Query(context.Context, string, ...any) (pgx.Rows, error) { return nil, errUnread }

func (unreadQueryer) QueryRow(context.Context, string, ...any) pgx.Row { return unreadRow{} }

// unreadRow is unreadQueryer's row.
type unreadRow struct{}

func (unreadRow) Scan(...any) error { return errUnread }

// The capability route's handler.
func (s *server) postCapabilityCheck(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	pool, err := s.readyPool()
	if err != nil {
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
func (s *server) handleSteps(w http.ResponseWriter, r *http.Request) {}

// judgeSteps judges a step of POST /api/v2/writes/steps, which refuses nothing: it reads the
// step's count on q, the check's transaction, through readWith's callback.
func (s *server) judgeSteps(ctx context.Context, q queryer, step ruleStep) (*ruleAtCall, error) {
	return nil, readWith(ctx, q, step.route, scanLater)
}

// stepRead reads a step's row on q.
type stepRead func(ctx context.Context, q queryer, key string) error

// readWith forwards read, retaining q for its invocation.
func readWith(ctx context.Context, q queryer, key string, read stepRead) error {
	return invokeRead(ctx, q, key, read)
}

func invokeRead(ctx context.Context, q queryer, key string, read stepRead) error {
	return read(ctx, q, key)
}

// scanLater scans the step's count on q from a literal, which reads q as scanLater's.
func scanLater(ctx context.Context, q queryer, key string) error {
	return func() error { return scanStep(ctx, q, key) }()
}

// stepName and stepNote name a step; label stores one or the other in a name its caller leaves
// nil. Neither has a method of a statement on the transaction: the summary records stepName, since
// its check returns an error, and records no method of stepNote.
type stepName struct{ key string }

func (n stepName) String() string { return n.key }

func (n stepName) check() error {
	if n.key == "" {
		return errUnread
	}
	return nil
}

type stepNote struct{}

func (stepNote) String() string { return "" }

func label(name fmt.Stringer, noted bool) string {
	if name == nil {
		name = stepName{}
	}
	if noted {
		name = stepNote{}
	}
	return name.String()
}
