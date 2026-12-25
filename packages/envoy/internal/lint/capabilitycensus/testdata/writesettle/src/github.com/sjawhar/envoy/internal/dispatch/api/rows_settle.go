package api

import (
	"context"

	"example.com/strategy"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// resolveCaller is the caller resolution, which the handler alone runs.
func (s *server) resolveCaller(ctx context.Context, pool *pgxpool.Pool) error {
	if err := s.refreshSignIn(ctx); err != nil {
		return err
	}
	if err := endSession(ctx, pool); err != nil {
		return err
	}
	return firstError(endSignIn(ctx, pool), tieSession(ctx, pool), tieOtherSession(ctx, pool), s.resolveStores(ctx, pool))
}

// judgeSteps reaches from a judge what the resolution's list admits on the handler's walk alone,
// and a third-party call that calls back into the module.
func (s *server) judgeSteps(ctx context.Context, q queryer, step ruleStep) (*ruleAtCall, error) {
	if err := s.refreshSignIn(ctx); err != nil {
		return nil, err
	}
	pool, err := s.readyPool()
	if err != nil {
		return nil, err
	}
	if err := endSignIn(ctx, pool); err != nil {
		return nil, err
	}
	return nil, strategy.New(proofStore{pool: pool}).Check(ctx, step.key)
}

func (s *server) judgeCommentWrite(ctx context.Context, q queryer, step ruleStep) (*ruleAtCall, error) {
	return nil, firstError(readSettledQueries(ctx, step.key == ""), endJudgedSession(ctx), readBuilt(ctx, step.key))
}

func (s *server) judgeDraftTransaction(ctx context.Context, q queryer, step ruleStep) (*ruleAtCall, error) {
	return nil, firstError(specForm(ctx, q, step.key), strategy.Run(ctx), noteStep(&stepBuffer{}, step.key), queueSteps(), sealStep(nil, step.key), journalStep(step.key))
}

// refreshSignIn renews the caller's sign-in, which Census.ResolutionCalls names.
func (s *server) refreshSignIn(ctx context.Context) error {
	_, err := sharedPool.Exec(ctx, `update people set refreshed_at = now()`)
	return err
}

// endSession ends a lapsed session in a transaction of its own, which the resolution's list admits.
func endSession(ctx context.Context, pool *pgxpool.Pool) error {
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// endSignIn is endSession's shape, which a judge reaches too.
func endSignIn(ctx context.Context, pool *pgxpool.Pool) error {
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// proofStore is the store the server hands the strategy.
type proofStore struct{ pool *pgxpool.Pool }

func (p proofStore) Record(ctx context.Context, key string) error {
	_, err := p.pool.Exec(ctx, `insert into proofs (key) values ($1)`, key)
	return err
}

var (
	openSteps   = `select key from steps where open`
	closedSteps = `select key from steps where not open`
	heldSteps   = `select key from steps where held`
	keptSteps   = `select key from steps where kept`
)

func init() {
	heldSteps = `delete from steps`
}

// keep takes the address of the variable it is handed.
func keep(query *string) {}

// readSettledQueries sends locals of package-level variables: two that hold their declared values,
// one an init assigns, and one whose address keep takes.
func readSettledQueries(ctx context.Context, open bool) error {
	query := openSteps
	if !open {
		query = closedSteps
	}
	if _, err := sharedPool.Exec(ctx, query); err != nil {
		return err
	}
	held := heldSteps
	if _, err := sharedPool.Exec(ctx, held); err != nil {
		return err
	}
	keep(&keptSteps)
	kept := keptSteps
	_, err := sharedPool.Exec(ctx, kept)
	return err
}

// auditHook is a hook the server registers with the strategy, which writes when it fires.
type auditHook struct{}

func (auditHook) Fire(ctx context.Context) error {
	_, err := sharedPool.Exec(ctx, `insert into hook_audits (fired_at) values (now())`)
	return err
}

// specForm is a judgment of a root's terms as a capability check runs it, with no lock.
func specForm(ctx context.Context, q queryer, root string) error {
	return readTerms(ctx, q, root)
}

// lockedSpecForm is the same judgment with the lock of root's terms taken first: a path of its
// own, which no judge runs.
func lockedSpecForm(ctx context.Context, q queryer, root string) error {
	if err := lockTerms(ctx, q, root); err != nil {
		return err
	}
	return readTerms(ctx, q, root)
}

func lockTerms(ctx context.Context, q queryer, root string) error {
	_, err := q.Exec(ctx, `select pg_advisory_xact_lock(hashtext($1))`, root)
	return err
}

func readTerms(ctx context.Context, q queryer, root string) error {
	var held bool
	return q.QueryRow(ctx, `select exists (select 1 from terms where root = $1)`, root).Scan(&held)
}

func firstError(errs ...error) error {
	for _, err := range errs {
		if err != nil {
			return err
		}
	}
	return nil
}

// endJudgedSession is endSession's shape, which a judge alone reaches.
func endJudgedSession(ctx context.Context) error {
	tx, err := sharedPool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// tieSession takes a shared lock beside its write of ties, in one statement the resolution's list
// names by that table and its columns.
func tieSession(ctx context.Context, pool *pgxpool.Pool) error {
	_, err := pool.Exec(ctx, `with locked as (select pg_advisory_xact_lock_shared(1)),
		written as (insert into ties (session_id, login) select $1, $2 from locked returning 1)
		select count(*) from written`, "", "")
	return err
}

// tieOtherSession takes the same lock beside a write of another table than its entry names.
func tieOtherSession(ctx context.Context, pool *pgxpool.Pool) error {
	_, err := pool.Exec(ctx, `with locked as (select pg_advisory_xact_lock_shared(1)),
		written as (insert into other_ties (session_id, login) select $1, $2 from locked returning 1)
		select count(*) from written`, "", "")
	return err
}
