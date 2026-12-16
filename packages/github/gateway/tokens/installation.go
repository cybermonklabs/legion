package tokens

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
)

// channel is where a rotation tells every replica that an installation's token changed; its
// payload is the installation id.
const channel = "gateway_token"

// held is a replica's copy of an installation token: the shared one, or, while the database cannot
// be used, one of its own, with when it next tries the database.
type held struct {
	token   Token
	shared  bool
	retryAt time.Time
}

// databaseError is a failure to use the database, which degrades the replica rather than failing
// the read. minted is a token a rotation minted before its write failed, which the replica then
// keeps as its own.
type databaseError struct {
	err    error
	minted *Token
}

func (e *databaseError) Error() string { return "tokens: the database: " + e.err.Error() }
func (e *databaseError) Unwrap() error { return e.err }

// Current answers the installation's token. Every replica answers the same one, stored sealed in
// Postgres; the replica that finds it within rotateBefore of its expiry replaces it, once, under a
// lock all replicas take, raising its generation, deleting the validators of older generations and
// those of generation 0 unused for seven days, and notifying the others. While the database cannot
// be used the replica mints a token of its own (Token.Generation).
func (t *Tokens) Current(ctx context.Context, installation int64) (Token, error) {
	if token, ok := t.fresh(installation); ok {
		return token, nil
	}
	v, err := t.do(ctx, "current:"+strconv.FormatInt(installation, 10), func(ctx context.Context) (any, error) {
		return t.load(ctx, installation)
	})
	if err != nil {
		return Token{}, err
	}
	return v.(Token), nil
}

// fresh answers the copy held while it serves: while rotateBefore or more of it is left, until the
// next try of the database for a token of the replica's own; and, while more than minUsable is
// left, until the next try of a rotation that failed, so that a GitHub outage at a rotation costs
// one try each degradedRetry rather than one at every read.
func (t *Tokens) fresh(installation int64) (Token, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	h := t.current[installation]
	if h == nil {
		return Token{}, false
	}
	now := t.now()
	switch left := h.token.Expires.Sub(now); {
	case left >= rotateBefore:
		return h.token, h.shared || t.pool == nil || now.Before(h.retryAt)
	case left > minUsable:
		return h.token, now.Before(h.retryAt)
	}
	return Token{}, false
}

func (t *Tokens) load(ctx context.Context, installation int64) (Token, error) {
	if token, ok := t.fresh(installation); ok {
		return token, nil
	}
	if t.pool == nil {
		return t.own(ctx, installation, nil)
	}
	token, failed, err := t.shared(ctx, installation)
	var unreachable *databaseError
	if errors.As(err, &unreachable) {
		t.degrade(true)
		return t.own(ctx, installation, unreachable.minted)
	}
	if err != nil {
		return Token{}, err
	}
	t.degrade(false)
	h := &held{token: token, shared: true}
	if failed {
		h.retryAt = t.now().Add(degradedRetry)
	}
	t.mu.Lock()
	t.current[installation] = h
	t.mu.Unlock()
	return token, nil
}

// shared reads the stored token and, where it is due, replaces it. failed says the replacement's
// mint failed and the token answered is the stored one, which still has more than minUsable left.
func (t *Tokens) shared(ctx context.Context, installation int64) (_ Token, failed bool, _ error) {
	tx, err := t.pool.Begin(ctx)
	if err != nil {
		return Token{}, false, &databaseError{err: err}
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if _, err := tx.Exec(ctx, "select pg_advisory_xact_lock(hashtextextended($1, 0))",
		"gateway.installation_tokens:"+strconv.FormatInt(installation, 10)); err != nil {
		return Token{}, false, &databaseError{err: err}
	}
	var stored *Token
	var generation int64
	var sealed []byte
	var expires time.Time
	err = tx.QueryRow(ctx, "select generation, sealed, expires_at from gateway.installation_tokens where installation_id = $1",
		installation).Scan(&generation, &sealed, &expires)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
	case err != nil:
		return Token{}, false, &databaseError{err: err}
	default:
		value, err := t.open(installation, generation, sealed)
		if err != nil {
			return Token{}, false, err
		}
		stored = &Token{Value: value, Generation: generation, Expires: expires}
		if expires.Sub(t.now()) >= rotateBefore {
			return *stored, false, nil
		}
	}

	answer, err := t.mint(ctx, installation, nil)
	if err != nil {
		if stored != nil && stored.Expires.Sub(t.now()) > minUsable {
			return *stored, true, nil
		}
		return Token{}, false, err
	}
	t.minted("installation")
	next := Token{Value: answer.Token, Generation: generation + 1, Expires: answer.ExpiresAt}
	if _, err := tx.Exec(ctx, `insert into gateway.installation_tokens (installation_id, generation, sealed, expires_at, permissions, minted_at)
		values ($1, $2, $3, $4, $5, now())
		on conflict (installation_id) do update set generation = excluded.generation, sealed = excluded.sealed,
			expires_at = excluded.expires_at, permissions = excluded.permissions, minted_at = excluded.minted_at`,
		installation, next.Generation, t.sealed(installation, next.Generation, next.Value), next.Expires, answer.Permissions); err != nil {
		return Token{}, false, &databaseError{err: err, minted: &next}
	}
	if _, err := tx.Exec(ctx, `delete from gateway.validators where installation_id = $1
		and (generation <> 0 and generation < $2 or generation = 0 and used_at < now() - interval '7 days')`,
		installation, next.Generation); err != nil {
		return Token{}, false, &databaseError{err: err, minted: &next}
	}
	if _, err := tx.Exec(ctx, "select pg_notify($1, $2)", channel, strconv.FormatInt(installation, 10)); err != nil {
		return Token{}, false, &databaseError{err: err, minted: &next}
	}
	if err := tx.Commit(ctx); err != nil {
		return Token{}, false, &databaseError{err: err, minted: &next}
	}
	return next, false, nil
}

// own answers the replica's own token of the installation: the one it holds while rotateBefore of
// it is left, else minted, else a new one, else the one it holds while more than minUsable of it is
// left; and tries the database again degradedRetry from now.
func (t *Tokens) own(ctx context.Context, installation int64, minted *Token) (Token, error) {
	now := t.now()
	t.mu.Lock()
	h := t.current[installation]
	if h != nil && !h.shared && h.token.Expires.Sub(now) >= rotateBefore {
		h.retryAt = now.Add(degradedRetry)
		t.mu.Unlock()
		return h.token, nil
	}
	t.mu.Unlock()
	token := Token{}
	if minted != nil {
		token = *minted
	} else {
		answer, err := t.mint(ctx, installation, nil)
		if err == nil {
			t.minted("installation")
			token = Token{Value: answer.Token, Expires: answer.ExpiresAt}
		} else if h == nil || h.token.Expires.Sub(now) <= minUsable {
			return Token{}, fmt.Errorf("tokens: installation %d, with no database: %w", installation, err)
		} else {
			t.mu.Lock()
			defer t.mu.Unlock()
			h.retryAt = now.Add(degradedRetry)
			return h.token, nil
		}
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.ownGeneration--
	token.Generation = t.ownGeneration
	t.current[installation] = &held{token: token, retryAt: now.Add(degradedRetry)}
	return token, nil
}

// forget drops the shared copy of the installation's token, so the next read takes the stored one,
// and has a replica's own token try the database at its next read.
func (t *Tokens) forget(installation int64) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.forgetLocked(installation)
}

func (t *Tokens) forgetAll() {
	t.mu.Lock()
	defer t.mu.Unlock()
	for installation := range t.current {
		t.forgetLocked(installation)
	}
}

func (t *Tokens) forgetLocked(installation int64) {
	h := t.current[installation]
	switch {
	case h == nil:
	case h.shared:
		delete(t.current, installation)
	default:
		h.retryAt = time.Time{}
	}
}
