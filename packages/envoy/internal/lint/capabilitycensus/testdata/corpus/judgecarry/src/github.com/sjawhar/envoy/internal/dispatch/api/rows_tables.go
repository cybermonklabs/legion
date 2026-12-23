package api

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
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

// tablesDocsProbe drops the plan's error, which the tree's census table leaves to tablesPlan
// (Translation.Later).
// corpus: judgecarry/later-call-held-over-a-docs-settlement
func tablesDocsProbe(ctx context.Context, pool *pgxpool.Pool, move *tablesMove) error {
	equal, err := tablesRead(ctx, pool, move)
	if err != nil || !equal {
		return nil
	}
	return laterMapper(errLaterContended)
}

// tablesDocsWrite runs the probe of a closing move and settles the move's documents, which writes
// the table its plan reads, then plans every move, as writeIssueAttempt settles a close's
// documents (settleIssueBeforeClose).
// corpus+: judgecarry/later-call-held-over-a-docs-settlement
func tablesDocsWrite(ctx context.Context, pool *pgxpool.Pool, settlement *docs.Service, move *tablesMove) error {
	if move.key == "closing" {
		if err := tablesDocsProbe(ctx, pool, move); err != nil {
			return err
		}
		settlement.SettleMove(ctx, move.key)
	}
	return tablesPlan(ctx, pool, move)
}

// tablesDocsJudged holds the plan's answer as heldJudged does, though the write's settlement of the
// move's documents writes the table the plan reads between its probe and its plan.
// corpus+: judgecarry/later-call-held-over-a-docs-settlement
func tablesDocsJudged(ctx context.Context, pool *pgxpool.Pool, key string) error {
	move := &tablesMove{key: key}
	if key == "closing" {
		if err := tablesDocsProbe(ctx, pool, move); err != nil {
			return err
		}
	}
	held := tablesPlan(ctx, pool, move)
	if held != nil {
		return held
	}
	return nil
}

// tablesPausedProbe drops the plan's error, which the tree's census table leaves to tablesPlan
// (Translation.Later).
// corpus: judgecarry/later-call-held-over-an-unread-call
func tablesPausedProbe(ctx context.Context, pool *pgxpool.Pool, move *tablesMove) error {
	equal, err := tablesRead(ctx, pool, move)
	if err != nil || !equal {
		return nil
	}
	return laterMapper(errLaterContended)
}

// tablesPausedWrite runs the probe of a closing move and a call outside the module that no list of
// the census table passes, then plans every move.
// corpus+: judgecarry/later-call-held-over-an-unread-call
func tablesPausedWrite(ctx context.Context, pool *pgxpool.Pool, move *tablesMove) error {
	if move.key == "closing" {
		if err := tablesPausedProbe(ctx, pool, move); err != nil {
			return err
		}
		time.Sleep(0)
	}
	return tablesPlan(ctx, pool, move)
}

// tablesPausedJudged holds the plan's answer as heldJudged does, though the write makes a call the
// walk of the capability route's writes would report between its probe and its plan.
// corpus+: judgecarry/later-call-held-over-an-unread-call
func tablesPausedJudged(ctx context.Context, pool *pgxpool.Pool, key string) error {
	move := &tablesMove{key: key}
	if key == "closing" {
		if err := tablesPausedProbe(ctx, pool, move); err != nil {
			return err
		}
	}
	held := tablesPlan(ctx, pool, move)
	if held != nil {
		return held
	}
	return nil
}

// tablesQuotedProbe drops the plan's error, which the tree's census table leaves to tablesPlan
// (Translation.Later).
// corpus: judgecarry/later-call-held-over-a-quoted-write
func tablesQuotedProbe(ctx context.Context, pool *pgxpool.Pool, move *tablesMove) error {
	equal, err := tablesRead(ctx, pool, move)
	if err != nil || !equal {
		return nil
	}
	return laterMapper(errLaterContended)
}

// tablesQuotedWrite runs the probe of a closing move, inserts the move into the table its plan
// reads, named in quotes, then plans every move.
// corpus+: judgecarry/later-call-held-over-a-quoted-write
func tablesQuotedWrite(ctx context.Context, pool *pgxpool.Pool, move *tablesMove) error {
	if move.key == "closing" {
		if err := tablesQuotedProbe(ctx, pool, move); err != nil {
			return err
		}
		if _, err := pool.Exec(ctx, `insert into "moves" (key) values ($1)`, move.key); err != nil {
			return err
		}
	}
	return tablesPlan(ctx, pool, move)
}

// tablesQuotedJudged holds the plan's answer as heldJudged does, though the write inserts into the
// table the plan reads, named in quotes, between its probe and its plan.
// corpus+: judgecarry/later-call-held-over-a-quoted-write
func tablesQuotedJudged(ctx context.Context, pool *pgxpool.Pool, key string) error {
	move := &tablesMove{key: key}
	if key == "closing" {
		if err := tablesQuotedProbe(ctx, pool, move); err != nil {
			return err
		}
	}
	held := tablesPlan(ctx, pool, move)
	if held != nil {
		return held
	}
	return nil
}

// tablesViewRead reads a move's place through moves_view, a view of the moves table that the
// tree's census table names (Census.Views): a bad move is its error.
func tablesViewRead(ctx context.Context, pool *pgxpool.Pool, move *tablesMove) (bool, error) {
	equal, err := laterPlan(move.key)
	if err != nil {
		return false, err
	}
	if _, err := pool.Exec(ctx, `select key from moves_view where key = $1`, move.key); err != nil {
		return false, err
	}
	return equal, nil
}

// tablesViewPlan refuses a bad move through laterMapper, reading it through the view.
func tablesViewPlan(ctx context.Context, pool *pgxpool.Pool, move *tablesMove) error {
	if _, err := tablesViewRead(ctx, pool, move); err != nil {
		return laterMapper(err)
	}
	return nil
}

// tablesViewProbe drops the plan's error, which the tree's census table leaves to tablesViewPlan
// (Translation.Later).
// corpus: judgecarry/later-call-held-reading-a-view
func tablesViewProbe(ctx context.Context, pool *pgxpool.Pool, move *tablesMove) error {
	equal, err := tablesViewRead(ctx, pool, move)
	if err != nil || !equal {
		return nil
	}
	return laterMapper(errLaterContended)
}

// tablesViewWrite runs the probe of a closing move, inserts the move into the table the view its
// plan reads selects from, then plans every move.
// corpus+: judgecarry/later-call-held-reading-a-view
func tablesViewWrite(ctx context.Context, pool *pgxpool.Pool, move *tablesMove) error {
	if move.key == "closing" {
		if err := tablesViewProbe(ctx, pool, move); err != nil {
			return err
		}
		if _, err := pool.Exec(ctx, `insert into moves (key) values ($1)`, move.key); err != nil {
			return err
		}
	}
	return tablesViewPlan(ctx, pool, move)
}

// tablesViewJudged holds the plan's answer as heldJudged does, though the write inserts into the
// table beneath the view the plan reads between its probe and its plan.
// corpus+: judgecarry/later-call-held-reading-a-view
func tablesViewJudged(ctx context.Context, pool *pgxpool.Pool, key string) error {
	move := &tablesMove{key: key}
	if key == "closing" {
		if err := tablesViewProbe(ctx, pool, move); err != nil {
			return err
		}
	}
	held := tablesViewPlan(ctx, pool, move)
	if held != nil {
		return held
	}
	return nil
}

// tablesCopyProbe drops the plan's error, which the tree's census table leaves to tablesPlan
// (Translation.Later).
// corpus: judgecarry/copy-from-between-a-pair
func tablesCopyProbe(ctx context.Context, pool *pgxpool.Pool, move *tablesMove) error {
	equal, err := tablesRead(ctx, pool, move)
	if err != nil || !equal {
		return nil
	}
	return laterMapper(errLaterContended)
}

// tablesCopyWrite runs the probe of a closing move, copies rows into the table its plan reads,
// then plans every move.
// corpus+: judgecarry/copy-from-between-a-pair
func tablesCopyWrite(ctx context.Context, pool *pgxpool.Pool, move *tablesMove) error {
	if move.key == "closing" {
		if err := tablesCopyProbe(ctx, pool, move); err != nil {
			return err
		}
		if _, err := pool.Exec(ctx, `copy moves (key) from stdin`); err != nil {
			return err
		}
	}
	return tablesPlan(ctx, pool, move)
}

// tablesCopyJudged holds the plan's answer as heldJudged does, though the write copies rows into
// the table the plan reads between its probe and its plan.
// corpus+: judgecarry/copy-from-between-a-pair
func tablesCopyJudged(ctx context.Context, pool *pgxpool.Pool, key string) error {
	move := &tablesMove{key: key}
	if key == "closing" {
		if err := tablesCopyProbe(ctx, pool, move); err != nil {
			return err
		}
	}
	held := tablesPlan(ctx, pool, move)
	if held != nil {
		return held
	}
	return nil
}

// tablesIntoProbe drops the plan's error, which the tree's census table leaves to tablesPlan
// (Translation.Later).
// corpus: judgecarry/select-into-between-a-pair
func tablesIntoProbe(ctx context.Context, pool *pgxpool.Pool, move *tablesMove) error {
	equal, err := tablesRead(ctx, pool, move)
	if err != nil || !equal {
		return nil
	}
	return laterMapper(errLaterContended)
}

// tablesIntoWrite runs the probe of a closing move, selects rows into the table its plan reads,
// then plans every move.
// corpus+: judgecarry/select-into-between-a-pair
func tablesIntoWrite(ctx context.Context, pool *pgxpool.Pool, move *tablesMove) error {
	if move.key == "closing" {
		if err := tablesIntoProbe(ctx, pool, move); err != nil {
			return err
		}
		if _, err := pool.Exec(ctx, `select key into moves from move_drafts where key = $1`, move.key); err != nil {
			return err
		}
	}
	return tablesPlan(ctx, pool, move)
}

// tablesIntoJudged holds the plan's answer as heldJudged does, though the write selects rows into
// the table the plan reads between its probe and its plan.
// corpus+: judgecarry/select-into-between-a-pair
func tablesIntoJudged(ctx context.Context, pool *pgxpool.Pool, key string) error {
	move := &tablesMove{key: key}
	if key == "closing" {
		if err := tablesIntoProbe(ctx, pool, move); err != nil {
			return err
		}
	}
	held := tablesPlan(ctx, pool, move)
	if held != nil {
		return held
	}
	return nil
}

// tablesShadowRead reads a move's place from the moves table, beside a subquery whose own with
// names a common table expression moves, which hides the table within that with alone: a bad move
// is its error.
func tablesShadowRead(ctx context.Context, pool *pgxpool.Pool, move *tablesMove) (bool, error) {
	equal, err := laterPlan(move.key)
	if err != nil {
		return false, err
	}
	if _, err := pool.Exec(ctx, `select key from moves where key = $1 and exists (with moves as (select $1::text as key) select 1 from moves)`,
		move.key); err != nil {
		return false, err
	}
	return equal, nil
}

// tablesShadowPlan refuses a bad move through laterMapper, reading it as tablesShadowRead does.
func tablesShadowPlan(ctx context.Context, pool *pgxpool.Pool, move *tablesMove) error {
	if _, err := tablesShadowRead(ctx, pool, move); err != nil {
		return laterMapper(err)
	}
	return nil
}

// tablesShadowProbe drops the plan's error, which the tree's census table leaves to
// tablesShadowPlan (Translation.Later).
// corpus: judgecarry/cte-named-as-a-table-read-outside-it
func tablesShadowProbe(ctx context.Context, pool *pgxpool.Pool, move *tablesMove) error {
	equal, err := tablesShadowRead(ctx, pool, move)
	if err != nil || !equal {
		return nil
	}
	return laterMapper(errLaterContended)
}

// tablesShadowWrite runs the probe of a closing move, inserts the move into the table its plan
// reads outside the with that hides it, then plans every move.
// corpus+: judgecarry/cte-named-as-a-table-read-outside-it
func tablesShadowWrite(ctx context.Context, pool *pgxpool.Pool, move *tablesMove) error {
	if move.key == "closing" {
		if err := tablesShadowProbe(ctx, pool, move); err != nil {
			return err
		}
		if _, err := pool.Exec(ctx, `insert into moves (key) values ($1)`, move.key); err != nil {
			return err
		}
	}
	return tablesShadowPlan(ctx, pool, move)
}

// tablesShadowJudged holds the plan's answer as heldJudged does, though the write inserts into the
// table the plan reads between its probe and its plan.
// corpus+: judgecarry/cte-named-as-a-table-read-outside-it
func tablesShadowJudged(ctx context.Context, pool *pgxpool.Pool, key string) error {
	move := &tablesMove{key: key}
	if key == "closing" {
		if err := tablesShadowProbe(ctx, pool, move); err != nil {
			return err
		}
	}
	held := tablesShadowPlan(ctx, pool, move)
	if held != nil {
		return held
	}
	return nil
}

// tablesNestedRead reads a move's place from the moves table through a subquery in its from list,
// whose alias lists its columns, an exists and an any, each a parenthesis the grammar reads, which
// calls nothing: a bad move is its error.
func tablesNestedRead(ctx context.Context, pool *pgxpool.Pool, move *tablesMove) (bool, error) {
	equal, err := laterPlan(move.key)
	if err != nil {
		return false, err
	}
	if _, err := pool.Exec(ctx, `select key from (select key from moves where key = any($1)) as requested (key)
		where exists (select 1 from moves where moves.key = requested.key)`, []string{move.key}); err != nil {
		return false, err
	}
	return equal, nil
}

// tablesNestedPlan refuses a bad move through laterMapper, reading it as tablesNestedRead does.
func tablesNestedPlan(ctx context.Context, pool *pgxpool.Pool, move *tablesMove) error {
	if _, err := tablesNestedRead(ctx, pool, move); err != nil {
		return laterMapper(err)
	}
	return nil
}

// tablesNestedProbe drops the plan's error, which the tree's census table leaves to
// tablesNestedPlan (Translation.Later), with the code of the judge and the write that make both
// calls pinned (Translation.Holds).
// corpus: judgecarry/admitted-later-call-held-over-a-read-of-nested-queries
func tablesNestedProbe(ctx context.Context, pool *pgxpool.Pool, move *tablesMove) error {
	equal, err := tablesNestedRead(ctx, pool, move)
	if err != nil || !equal {
		return nil
	}
	return laterMapper(errLaterContended)
}

// tablesNestedWrite runs the probe of a closing move, inserts a note of the move into a table its
// plan does not read, then plans every move.
// corpus+: judgecarry/admitted-later-call-held-over-a-read-of-nested-queries
func tablesNestedWrite(ctx context.Context, pool *pgxpool.Pool, move *tablesMove) error {
	if move.key == "closing" {
		if err := tablesNestedProbe(ctx, pool, move); err != nil {
			return err
		}
		if _, err := pool.Exec(ctx, `insert into move_notes (key) values ($1)`, move.key); err != nil {
			return err
		}
	}
	return tablesNestedPlan(ctx, pool, move)
}

// tablesNestedJudged holds the plan's answer as heldJudged does: the write's insert between its
// probe and its plan writes no table the plan reads.
// corpus+: judgecarry/admitted-later-call-held-over-a-read-of-nested-queries
func tablesNestedJudged(ctx context.Context, pool *pgxpool.Pool, key string) error {
	move := &tablesMove{key: key}
	if key == "closing" {
		if err := tablesNestedProbe(ctx, pool, move); err != nil {
			return err
		}
	}
	held := tablesNestedPlan(ctx, pool, move)
	if held != nil {
		return held
	}
	return nil
}

// tablesUnscannedProbe drops the plan's error, which the tree's census table leaves to tablesPlan
// (Translation.Later).
// corpus: judgecarry/later-call-held-over-an-unscannable-statement
func tablesUnscannedProbe(ctx context.Context, pool *pgxpool.Pool, move *tablesMove) error {
	equal, err := tablesRead(ctx, pool, move)
	if err != nil || !equal {
		return nil
	}
	return laterMapper(errLaterContended)
}

// tablesUnscannedWrite runs the probe of a closing move and sends a write whose text Postgres's
// scanner does not read, then plans every move.
// corpus+: judgecarry/later-call-held-over-an-unscannable-statement
func tablesUnscannedWrite(ctx context.Context, pool *pgxpool.Pool, move *tablesMove) error {
	if move.key == "closing" {
		if err := tablesUnscannedProbe(ctx, pool, move); err != nil {
			return err
		}
		if _, err := pool.Exec(ctx, `insert into moves (key) values ($1) 'x`, move.key); err != nil {
			return err
		}
	}
	return tablesPlan(ctx, pool, move)
}

// tablesUnscannedJudged holds the plan's answer as heldJudged does, though the write sends a
// statement the census cannot read between its probe and its plan.
// corpus+: judgecarry/later-call-held-over-an-unscannable-statement
func tablesUnscannedJudged(ctx context.Context, pool *pgxpool.Pool, key string) error {
	move := &tablesMove{key: key}
	if key == "closing" {
		if err := tablesUnscannedProbe(ctx, pool, move); err != nil {
			return err
		}
	}
	held := tablesPlan(ctx, pool, move)
	if held != nil {
		return held
	}
	return nil
}

// tablesKeyed are the settlements of each kind of move, by a key that holds a colon, which no
// non-test file stores.
var tablesKeyed map[string]func()

// tablesKeyedProbe drops the plan's error, which the tree's census table leaves to tablesPlan
// (Translation.Later).
// corpus: judgecarry/later-call-held-over-a-report-whose-fault-holds-a-colon
func tablesKeyedProbe(ctx context.Context, pool *pgxpool.Pool, move *tablesMove) error {
	equal, err := tablesRead(ctx, pool, move)
	if err != nil || !equal {
		return nil
	}
	return laterMapper(errLaterContended)
}

// tablesKeyedWrite runs the probe of a closing move and a settlement of tablesKeyed, which the walk
// of the writes reports, then plans every move.
// corpus+: judgecarry/later-call-held-over-a-report-whose-fault-holds-a-colon
func tablesKeyedWrite(ctx context.Context, pool *pgxpool.Pool, move *tablesMove) error {
	if move.key == "closing" {
		if err := tablesKeyedProbe(ctx, pool, move); err != nil {
			return err
		}
		tablesKeyed["settle: moves"]()
	}
	return tablesPlan(ctx, pool, move)
}

// tablesKeyedJudged holds the plan's answer as heldJudged does, though the write makes a call the
// walk of the writes reports between its probe and its plan.
// corpus+: judgecarry/later-call-held-over-a-report-whose-fault-holds-a-colon
func tablesKeyedJudged(ctx context.Context, pool *pgxpool.Pool, key string) error {
	move := &tablesMove{key: key}
	if key == "closing" {
		if err := tablesKeyedProbe(ctx, pool, move); err != nil {
			return err
		}
	}
	held := tablesPlan(ctx, pool, move)
	if held != nil {
		return held
	}
	return nil
}

// tablesOracle settles a move; the program makes a value of it only from a request's context, so
// it cannot list its implementations.
type tablesOracle interface {
	Settle(key string)
}

// tablesOracleKey is the context key of a request's tablesOracle.
type tablesOracleKey struct{}

// tablesOracleProbe drops the plan's error, which the tree's census table leaves to tablesPlan
// (Translation.Later).
// corpus: judgecarry/later-call-held-over-an-unlisted-interface-call
func tablesOracleProbe(ctx context.Context, pool *pgxpool.Pool, move *tablesMove) error {
	equal, err := tablesRead(ctx, pool, move)
	if err != nil || !equal {
		return nil
	}
	return laterMapper(errLaterContended)
}

// tablesOracleWrite runs the probe of a closing move and a settlement by the request's
// tablesOracle, which the walk of the writes reports, then plans every move.
// corpus+: judgecarry/later-call-held-over-an-unlisted-interface-call
func tablesOracleWrite(ctx context.Context, pool *pgxpool.Pool, move *tablesMove) error {
	if move.key == "closing" {
		if err := tablesOracleProbe(ctx, pool, move); err != nil {
			return err
		}
		if oracle, ok := ctx.Value(tablesOracleKey{}).(tablesOracle); ok {
			oracle.Settle(move.key)
		}
	}
	return tablesPlan(ctx, pool, move)
}

// tablesOracleJudged holds the plan's answer as heldJudged does, though the write makes a call the
// walk of the writes reports between its probe and its plan.
// corpus+: judgecarry/later-call-held-over-an-unlisted-interface-call
func tablesOracleJudged(ctx context.Context, pool *pgxpool.Pool, key string) error {
	move := &tablesMove{key: key}
	if key == "closing" {
		if err := tablesOracleProbe(ctx, pool, move); err != nil {
			return err
		}
	}
	held := tablesPlan(ctx, pool, move)
	if held != nil {
		return held
	}
	return nil
}

// tablesNeverProbe drops the plan's error, which the tree's census table leaves to tablesPlan
// (Translation.Later), with a pin in its Holds of the code of tablesNeverAtCall from before an edit
// that put its at-call behind a condition that never holds.
// corpus: judgecarry/later-held-at-call-code-moved
func tablesNeverProbe(ctx context.Context, pool *pgxpool.Pool, move *tablesMove) error {
	equal, err := tablesRead(ctx, pool, move)
	if err != nil || !equal {
		return nil
	}
	return laterMapper(errLaterContended)
}

// tablesNeverWrite runs the probe of a closing move and settles it with a statement the census
// cannot read, then plans every move.
// corpus+: judgecarry/later-held-at-call-code-moved
func tablesNeverWrite(ctx context.Context, pool *pgxpool.Pool, move *tablesMove) error {
	if move.key == "closing" {
		if err := tablesNeverProbe(ctx, pool, move); err != nil {
			return err
		}
		tablesSettled(ctx, pool, "settle", move.key)
	}
	return tablesPlan(ctx, pool, move)
}

// tablesNeverAtCall would answer a move's plan at call time, as tablesAtCall does, but its at-call
// sits behind a condition that never holds, so it answers none.
// corpus+: judgecarry/later-held-at-call-code-moved
func tablesNeverAtCall(move *tablesMove) *ruleAtCall {
	if true || move.key == "" {
		return nil
	}
	return ruleAtCallOf(apicode.IssueClaimed, "only the write plans the move", tablesPlan)
}

// tablesNeverJudged answers the plan at call time through tablesNeverAtCall right after the probe,
// as tablesAtCallJudged does through tablesAtCall.
// corpus+: judgecarry/later-held-at-call-code-moved
func tablesNeverJudged(ctx context.Context, pool *pgxpool.Pool, key string) (*ruleAtCall, error) {
	move := &tablesMove{key: key}
	if key == "closing" {
		if err := tablesNeverProbe(ctx, pool, move); err != nil {
			return nil, err
		}
		if atCall := tablesNeverAtCall(move); atCall != nil {
			return atCall, nil
		}
	}
	if err := tablesPlan(ctx, pool, move); err != nil {
		return nil, err
	}
	return nil, nil
}

// tablesNote is a note on a move whose GoString reads the moves table: a method fmt runs of a value
// it formats with %#v.
type tablesNote struct {
	pool *pgxpool.Pool
	key  string
}

// GoString reads the move the note is on.
func (note tablesNote) GoString() string {
	_, _ = note.pool.Exec(context.Background(), `select key from moves where key = $1`, note.key)
	return note.key
}

// tablesCountedPlan refuses a bad move through laterMapper, and a move whose key is past its
// length through errorf, which hands fmt.Sprintf the arguments it is handed: here the key and a
// count, neither of which can hold a tablesNote, so the plan reads nothing.
func tablesCountedPlan(move *tablesMove) error {
	if _, err := laterPlan(move.key); err != nil {
		return laterMapper(err)
	}
	if over := len(move.key) - 8; over > 0 {
		return errorf(apicode.InvalidBody, "the move %s is %d past its length", move.key, over)
	}
	return nil
}

// tablesCountedProbe drops the plan's error, which the tree's census table leaves to
// tablesCountedPlan (Translation.Later), with the code of the judge and the write that make both
// calls pinned (Translation.Holds).
// corpus: judgecarry/admitted-later-call-held-handing-its-arguments
func tablesCountedProbe(move *tablesMove) error {
	equal, err := laterPlan(move.key)
	if err != nil || !equal {
		return nil
	}
	return laterMapper(errLaterContended)
}

// tablesCountedWrite runs the probe of a closing move, inserts the move into the moves table, then
// plans every move.
// corpus+: judgecarry/admitted-later-call-held-handing-its-arguments
func tablesCountedWrite(ctx context.Context, pool *pgxpool.Pool, move *tablesMove) error {
	if move.key == "closing" {
		if err := tablesCountedProbe(move); err != nil {
			return err
		}
		if _, err := pool.Exec(ctx, `insert into moves (key) values ($1)`, move.key); err != nil {
			return err
		}
	}
	return tablesCountedPlan(move)
}

// tablesCountedJudged holds the plan's answer as heldJudged does: the write's insert between its
// probe and its plan writes nothing the plan reads, since what errorf hands fmt.Sprintf is only
// what the plan hands errorf.
// corpus+: judgecarry/admitted-later-call-held-handing-its-arguments
func tablesCountedJudged(key string) error {
	move := &tablesMove{key: key}
	if key == "closing" {
		if err := tablesCountedProbe(move); err != nil {
			return err
		}
	}
	held := tablesCountedPlan(move)
	if held != nil {
		return held
	}
	return nil
}
