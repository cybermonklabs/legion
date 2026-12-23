package api

import (
	"context"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

// tablesMove is a move a write plans on the database, handed through a pointer.
type tablesMove struct {
	key string
}

// tablesRead reads a move's place from the moves table, as boardrank.PlanMove reads the board: a
// bad move is its error.
func tablesRead(ctx context.Context, pool *pgxpool.Pool, move *tablesMove) (bool, error) {
	equal, err := laterPlan(move.key)
	if err != nil {
		return false, err
	}
	if _, err := pool.Exec(ctx, `select key from moves where key = $1`, move.key); err != nil {
		return false, err
	}
	return equal, nil
}

// tablesPlan refuses a bad move through laterMapper, as planBoardMove does.
func tablesPlan(ctx context.Context, pool *pgxpool.Pool, move *tablesMove) error {
	if _, err := tablesRead(ctx, pool, move); err != nil {
		return laterMapper(err)
	}
	return nil
}

// tablesStatements is the statement of each kind of settlement, looked up at run time, which the
// census cannot read.
var tablesStatements = map[string]string{
	"settle": `update moves set settled = true where key = $1`,
}

// tablesSettled sends a settlement's statement, as a close's settlement does before the write
// plans its move.
func tablesSettled(ctx context.Context, pool *pgxpool.Pool, kind, key string) {
	_, _ = pool.Exec(ctx, tablesStatements[kind], key)
}

// tablesProbe drops the plan's error, which the tree's census table leaves to tablesPlan
// (Translation.Later).
// corpus: judgecarry/later-call-held-over-a-write
func tablesProbe(ctx context.Context, pool *pgxpool.Pool, move *tablesMove) error {
	equal, err := tablesRead(ctx, pool, move)
	if err != nil || !equal {
		return nil
	}
	return laterMapper(errLaterContended)
}

// tablesWrite runs the probe of a closing move, inserts the move into the table its plan reads,
// then plans every move.
// corpus+: judgecarry/later-call-held-over-a-write
func tablesWrite(ctx context.Context, pool *pgxpool.Pool, move *tablesMove) error {
	if move.key == "closing" {
		if err := tablesProbe(ctx, pool, move); err != nil {
			return err
		}
		if _, err := pool.Exec(ctx, `insert into moves (key) values ($1)`, move.key); err != nil {
			return err
		}
	}
	return tablesPlan(ctx, pool, move)
}

// tablesJudged holds the plan's answer as heldJudged does, though the write inserts into the table
// the plan reads between its probe and its plan.
// corpus+: judgecarry/later-call-held-over-a-write
func tablesJudged(ctx context.Context, pool *pgxpool.Pool, key string) error {
	move := &tablesMove{key: key}
	if key == "closing" {
		if err := tablesProbe(ctx, pool, move); err != nil {
			return err
		}
	}
	held := tablesPlan(ctx, pool, move)
	if held != nil {
		return held
	}
	return nil
}

// tablesSettleProbe drops the plan's error, which the tree's census table leaves to tablesPlan
// (Translation.Later).
// corpus: judgecarry/admitted-later-call-at-call
func tablesSettleProbe(ctx context.Context, pool *pgxpool.Pool, move *tablesMove) error {
	equal, err := tablesRead(ctx, pool, move)
	if err != nil || !equal {
		return nil
	}
	return laterMapper(errLaterContended)
}

// tablesSettleWrite runs the probe and the earlier refusal of a closing move and settles it with a
// statement the census cannot read, then plans every move, as writeIssueAttempt settles a close.
// corpus+: judgecarry/admitted-later-call-at-call
func tablesSettleWrite(ctx context.Context, pool *pgxpool.Pool, move *tablesMove) error {
	if move.key == "closing" {
		if err := tablesSettleProbe(ctx, pool, move); err != nil {
			return err
		}
		if err := heldEarlierRefusal(move.key); err != nil {
			return err
		}
		tablesSettled(ctx, pool, "settle", move.key)
	}
	return tablesPlan(ctx, pool, move)
}

// tablesAtCall answers a move's plan at call time, as closeMoveAtCall does.
func tablesAtCall(move *tablesMove) *ruleAtCall {
	if move.key == "" {
		return nil
	}
	return ruleAtCallOf(apicode.IssueClaimed, "only the write plans the move", tablesPlan)
}

// tablesAtCallJudged answers the plan at call time right after the probe, and returns that at-call
// where the write plans, after the earlier refusal, as judgeIssueWrite answers closeMoveAtCall.
// corpus+: judgecarry/admitted-later-call-at-call
func tablesAtCallJudged(ctx context.Context, pool *pgxpool.Pool, key string) (*ruleAtCall, error) {
	move := &tablesMove{key: key}
	if key == "closing" {
		if err := tablesSettleProbe(ctx, pool, move); err != nil {
			return nil, err
		}
		atCall := tablesAtCall(move)
		if err := heldEarlierRefusal(key); err != nil {
			return nil, err
		}
		if atCall != nil {
			return atCall, nil
		}
	}
	if err := tablesPlan(ctx, pool, move); err != nil {
		return nil, err
	}
	return nil, nil
}

// tablesUnreadProbe drops the plan's error, which the tree's census table leaves to tablesPlan
// (Translation.Later).
// corpus: judgecarry/later-call-held-over-an-unread-statement
func tablesUnreadProbe(ctx context.Context, pool *pgxpool.Pool, move *tablesMove) error {
	equal, err := tablesRead(ctx, pool, move)
	if err != nil || !equal {
		return nil
	}
	return laterMapper(errLaterContended)
}

// tablesUnreadWrite runs the probe of a closing move and settles it with a statement the census
// cannot read, then plans every move.
// corpus+: judgecarry/later-call-held-over-an-unread-statement
func tablesUnreadWrite(ctx context.Context, pool *pgxpool.Pool, move *tablesMove) error {
	if move.key == "closing" {
		if err := tablesUnreadProbe(ctx, pool, move); err != nil {
			return err
		}
		tablesSettled(ctx, pool, "settle", move.key)
	}
	return tablesPlan(ctx, pool, move)
}

// tablesUnreadJudged holds the plan's answer as heldJudged does, though the write settles the move
// with a statement the census cannot read between its probe and its plan.
// corpus+: judgecarry/later-call-held-over-an-unread-statement
func tablesUnreadJudged(ctx context.Context, pool *pgxpool.Pool, key string) error {
	move := &tablesMove{key: key}
	if key == "closing" {
		if err := tablesUnreadProbe(ctx, pool, move); err != nil {
			return err
		}
	}
	held := tablesPlan(ctx, pool, move)
	if held != nil {
		return held
	}
	return nil
}

// tablesTwoProbe drops the plan's error, which the tree's census table leaves to tablesPlan
// (Translation.Later).
// corpus: judgecarry/later-call-held-over-two-statements
func tablesTwoProbe(ctx context.Context, pool *pgxpool.Pool, move *tablesMove) error {
	equal, err := tablesRead(ctx, pool, move)
	if err != nil || !equal {
		return nil
	}
	return laterMapper(errLaterContended)
}

// tablesTwoWrite runs the probe of a closing move, inserts the move into the table its plan reads
// and settles it with a statement the census cannot read, then plans every move.
// corpus+: judgecarry/later-call-held-over-two-statements
func tablesTwoWrite(ctx context.Context, pool *pgxpool.Pool, move *tablesMove) error {
	if move.key == "closing" {
		if err := tablesTwoProbe(ctx, pool, move); err != nil {
			return err
		}
		if _, err := pool.Exec(ctx, `insert into moves (key) values ($1)`, move.key); err != nil {
			return err
		}
		tablesSettled(ctx, pool, "settle", move.key)
	}
	return tablesPlan(ctx, pool, move)
}

// tablesTwoJudged holds the plan's answer as heldJudged does, though the write sends both of those
// statements between its probe and its plan.
// corpus+: judgecarry/later-call-held-over-two-statements
func tablesTwoJudged(ctx context.Context, pool *pgxpool.Pool, key string) error {
	move := &tablesMove{key: key}
	if key == "closing" {
		if err := tablesTwoProbe(ctx, pool, move); err != nil {
			return err
		}
	}
	held := tablesPlan(ctx, pool, move)
	if held != nil {
		return held
	}
	return nil
}
