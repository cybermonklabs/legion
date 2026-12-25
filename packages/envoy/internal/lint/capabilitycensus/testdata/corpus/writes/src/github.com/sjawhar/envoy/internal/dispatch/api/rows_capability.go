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
	CopyFrom(ctx context.Context, tableName pgx.Identifier, columnNames []string, rowSrc pgx.CopyFromSource) (int64, error)
}

// ruleStep is one planned step a capability check judges: its route, the key its path names and
// the kind of row it targets.
type ruleStep struct {
	route, key, kind string
}

// capabilityJudge is a route's judge, registered as a method expression such as
// (*server).judgeSteps.
type capabilityJudge func(s *server, ctx context.Context, q queryer, step ruleStep) (*ruleAtCall, error)

// capabilityJudges is the judge of each route a capability check judges, by route.
var capabilityJudges = map[string]capabilityJudge{}

// stepBodyTargetRead answers whether the rows a step's body names are held, read as the route's
// handler first reads them.
type stepBodyTargetRead func(s *server, ctx context.Context, q queryer, step ruleStep) (bool, error)

// stepBodyTargets is the read of the body-named targets of each route that has them, by route,
// each given with its judge (readsBodyTargets).
var stepBodyTargets = map[string]stepBodyTargetRead{}

// readsBodyTargets is the option of declareCapabilityJudge that gives read as the read of its
// route's body-named targets.
func readsBodyTargets(read stepBodyTargetRead) stepBodyTargetRead {
	return read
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
	if err := s.callerOf(ctx, pool, r); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if err := s.touchIssuesDetached(pool); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if err := s.revokeExpiredTokens(ctx, pool); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if err := touchIssuesFirst(ctx, pool); err != nil {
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

// callerOf resolves the request's caller: an agent token's use is recorded, and a broker caller's
// DPoP proof is spent.
func (s *server) callerOf(ctx context.Context, pool *pgxpool.Pool, r *http.Request) error {
	if token := r.Header["Authorization"]; len(token) > 0 {
		if err := s.touchAgentToken(ctx, pool, token[0]); err != nil {
			return err
		}
		if err := s.touchQualifiedToken(ctx, pool, token[0]); err != nil {
			return err
		}
		if err := s.markAgentTokenSeen(ctx, pool, token[0]); err != nil {
			return err
		}
		if err := s.lockTokenQuoted(ctx, pool, token[0]); err != nil {
			return err
		}
		if err := s.lockTokenDeleted(ctx, pool, token[0]); err != nil {
			return err
		}
	}
	proof := r.Header["Dpop"]
	if len(proof) == 0 {
		return nil
	}
	return s.spendProof(ctx, pool, proof[0], r.URL.Path)
}

// The caller resolution's record of an agent token's use, the write its list names.
// corpus: writes/admitted-resolution-token
func (s *server) touchAgentToken(ctx context.Context, pool *pgxpool.Pool, token string) error {
	if _, err := pool.Exec(ctx, `update agent_tokens set last_used_at = now() where token_hash = $1`, token); err != nil {
		return err
	}
	return nil
}

// The same record, at a site whose entry in the caller resolution's list names the table with its
// schema, public, as the write does.
// corpus: writes/admitted-resolution-schema-qualified
func (s *server) touchQualifiedToken(ctx context.Context, pool *pgxpool.Pool, token string) error {
	if _, err := pool.Exec(ctx, `update public.agent_tokens set last_used_at = now() where token_hash = $1`, token); err != nil {
		return err
	}
	return nil
}

// Writes through sendTokenWrite, a site the caller resolution's list names, of the table and the
// columns its entry names: one whose text the census reads, and one Postgres's scanner does not
// read, so no function it calls is known.
// corpus: writes/unscanned-write-at-resolution-site
func (s *server) markAgentTokenSeen(ctx context.Context, pool *pgxpool.Pool, token string) error {
	if err := sendTokenWrite(ctx, pool, `update agent_tokens set last_used_at = now() where token_hash = $1`, token); err != nil {
		return err
	}
	return sendTokenWrite(ctx, pool, `update agent_tokens set last_used_at = now() where token_hash = $1 and kind <> 'agent`, token)
}

// sendTokenWrite sends sql, a write of an agent token's row, on pool.
func sendTokenWrite(ctx context.Context, pool *pgxpool.Pool, sql, token string) error {
	_, err := pool.Exec(ctx, sql, token)
	return err
}

// sendTokenLock sends sql on pool, at a site whose entry in the caller resolution's list names no
// table, as an entry names a lock's read.
func sendTokenLock(ctx context.Context, pool *pgxpool.Pool, sql, token string) error {
	_, err := pool.Exec(ctx, sql, token)
	return err
}

// A lock through sendTokenLock, which its entry admits, and a write there of a table named in
// quotes.
// corpus: writes/quoted-write-at-a-resolution-site-of-no-table
func (s *server) lockTokenQuoted(ctx context.Context, pool *pgxpool.Pool, token string) error {
	if err := sendTokenLock(ctx, pool, `select pg_advisory_xact_lock(hashtext($1))`, token); err != nil {
		return err
	}
	return sendTokenLock(ctx, pool, `update "agent_tokens" set last_used_at = now() where token_hash = $1`, token)
}

// A lock through sendTokenLock, which its entry admits, and a delete there, which writes no
// columns.
// corpus: writes/delete-at-a-resolution-site-of-no-table
func (s *server) lockTokenDeleted(ctx context.Context, pool *pgxpool.Pool, token string) error {
	if err := sendTokenLock(ctx, pool, `select pg_advisory_xact_lock(hashtext($1))`, token); err != nil {
		return err
	}
	return sendTokenLock(ctx, pool, `delete from agent_tokens where token_hash = $1 and revoked_at is not null`, token)
}

// The caller resolution's spend of a broker caller's proof, the write its list names.
// corpus: writes/admitted-resolution
func (s *server) spendProof(ctx context.Context, pool *pgxpool.Pool, jti, htu string) error {
	if _, err := pool.Exec(ctx, `insert into dpop_proofs (jti, htu, expires_at) values ($1, $2, now() + interval '5 minutes')`, jti, htu); err != nil {
		return err
	}
	return nil
}

// A write on a background context before the check's transaction begins.
// corpus: writes/ow40-detached-context
func (s *server) touchIssuesDetached(pool *pgxpool.Pool) error {
	_, err := pool.Exec(context.Background(), `update issues set title = title where false`)
	return err
}

// A write before the check's transaction to a table the resolution list names, of a column the
// list does not name.
// corpus: writes/nc15-resolution-table-other-column
func (s *server) revokeExpiredTokens(ctx context.Context, pool *pgxpool.Pool) error {
	if _, err := pool.Exec(ctx, `update agent_tokens set revoked_at = now() where expires_at < now()`); err != nil {
		return err
	}
	return nil
}

// stepBodyTargetsHeld reads whether the rows the step's body names are held, on q.
func (s *server) stepBodyTargetsHeld(ctx context.Context, q queryer, step ruleStep) (bool, error) {
	if err := s.noteBodyTargets(ctx, step); err != nil {
		return false, err
	}
	var held bool
	if err := q.QueryRow(ctx, `select exists (select 1 from body_targets where key = $1)`, step.key).Scan(&held); err != nil {
		return false, err
	}
	return held, nil
}

// A write on the pool beneath the route's registered body read.
// corpus: writes/beneath-step-body-read
func (s *server) noteBodyTargets(ctx context.Context, step ruleStep) error {
	pool, err := s.readyPool()
	if err != nil {
		return err
	}
	if _, err := pool.Exec(ctx, `update body_targets set seen_at = now() where key = $1`, step.key); err != nil {
		return err
	}
	return nil
}

// A write on the request's own context before the read-only transaction begins.
// corpus: writes/nc2-write-before-transaction
func touchIssuesFirst(ctx context.Context, pool *pgxpool.Pool) error {
	_, err := pool.Exec(ctx, `update issues set title = title where key = (select key from issues limit 1)`)
	return err
}
