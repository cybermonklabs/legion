package refs

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const ScopeCacheChannel = store.ScopeCacheChannel

const scopeCacheBatch = 128

// ScopeCache publishes dependency facts without reverse work in source transactions.
// One active fact survives commits; another process resumes it under the same lock.
type ScopeCache struct {
	Pool         *store.Pool
	Clock        clock.Clock
	BeforeCommit func()
	Manifest     string
}

// Run follows commit/reconnect wakes and checks idle storage for restore or rewrite changes.
func (w *ScopeCache) Run(ctx context.Context, wake <-chan struct{}) {
	clk := w.Clock
	if clk == nil {
		clk = clock.Real()
	}
	for ctx.Err() == nil {
		started := clk.Now()
		worked, err := w.Pass(ctx)
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			slog.Warn("dispatch: a scope dependency unit failed", "error", err)
		}
		if worked && err == nil {
			if clk.Sleep(ctx, clk.Now().Sub(started)) != nil {
				return
			}
			continue
		}
		timer := clk.NewTimer(max(5*time.Second, clk.Now().Sub(started)))
		select {
		case <-ctx.Done():
		case <-wake:
		case <-timer.C():
		}
		timer.Stop()
	}
}

var scopeCacheBegin = `begin isolation level repeatable read; set local transaction_timeout=0;
	set local transaction_timeout=4500; set local statement_timeout=3500; set local dispatch.scope_cache_worker=on`

// Pass commits bounded closure/reverse pages, fill progress and marks together.
func (w *ScopeCache) Pass(ctx context.Context) (worked bool, err error) {
	defer func() {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && (pgErr.Code == "40001" || pgErr.Code == "40P01") {
			worked, err = true, nil
		}
	}()
	tx, err := w.Pool.BeginTx(ctx, pgx.TxOptions{BeginQuery: scopeCacheBegin})
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var mine bool
	if err := tx.QueryRow(ctx, `select pg_try_advisory_xact_lock(hashtext('scope_cache'),0)`).Scan(&mine); err != nil {
		return false, err
	}
	if !mine {
		return false, nil
	}
	var storage, manifest string
	if err := tx.QueryRow(ctx, `select `+store.ScopeCacheStorageSQL+`, (`+store.ScopeCacheManifestSQL+`)`).Scan(&storage, &manifest); err != nil {
		return false, fmt.Errorf("read scope dependency storage: %w", err)
	}
	expected := w.Manifest
	if expected == "" {
		expected = store.ScopeCacheManifest
	}
	if storage == "" || expected == "" || manifest != expected {
		return false, nil
	}
	var generation, active int64
	var previous, definition, after string
	var phase int
	var complete bool
	if err := tx.QueryRow(ctx, `select generation,storage,definition,phase,after_key,complete,active from public.scope_cache_state where id=true`).Scan(
		&generation, &previous, &definition, &phase, &after, &complete, &active); err != nil {
		if !errors.Is(err, pgx.ErrNoRows) {
			return false, err
		}
		if _, err := tx.Exec(ctx, `insert into public.scope_cache_state default values`); err != nil {
			return false, err
		}
	}
	var resets []int64
	rows, err := tx.Query(ctx, `select id from public.scope_cache_pending where kind='everything' order by id limit $1`, scopeCacheBatch)
	if err != nil {
		return false, err
	}
	if resets, err = pgx.CollectRows(rows, pgx.RowTo[int64]); err != nil {
		return false, err
	}
	if previous != storage || definition != store.ScopeCacheManifest || len(resets) != 0 {
		if _, err := tx.Exec(ctx, `update public.scope_cache_state set generation=generation+1,storage=$1,definition=$2,phase=0,after_key='',complete=false,active=0 where id=true`, storage, store.ScopeCacheManifest); err != nil {
			return false, err
		}
		if _, err := tx.Exec(ctx, `delete from public.scope_cache_pending where id=any($1::bigint[])`, resets); err != nil {
			return false, err
		}
		return true, tx.Commit(ctx)
	}
	var markers []string
	for budget := scopeCacheBatch; budget > 0; {
		if active == 0 {
			if err := tx.QueryRow(ctx, `select coalesce(min(id),0) from public.scope_cache_pending`).Scan(&active); err != nil {
				return false, err
			}
			if active == 0 {
				break
			}
		}
		var visited int
		var marker *string
		if err := tx.QueryRow(ctx, `select visited,marked from public.scope_cache_process($1,$2,$3)`, active, generation, budget).Scan(&visited, &marker); err != nil {
			return false, fmt.Errorf("advance scope dependency fact %d: %w", active, err)
		}
		if marker != nil {
			markers = append(markers, *marker)
		}
		var remains bool
		if err := tx.QueryRow(ctx, `select exists(select from public.scope_cache_pending where id=$1)`, active).Scan(&remains); err != nil {
			return false, err
		}
		if !remains {
			active = 0
		}
		budget -= max(visited, 1)
		worked = true
	}
	if len(markers) != 0 {
		if _, err := tx.Exec(ctx, `select public.scope_cache_mark($1::text[])`, markers); err != nil {
			return false, err
		}
	}
	if worked {
		if _, err := tx.Exec(ctx, `update public.scope_cache_state set active=$1 where id=true`, active); err != nil {
			return false, err
		}
	}
	if !complete {
		var filling bool
		if err := tx.QueryRow(ctx, `select exists(select from public.scope_cache_pending where origin=2)`).Scan(&filling); err != nil {
			return false, err
		}
		if !filling {
			if phase < len(scopeCacheFill) {
				fill := scopeCacheFill[phase]
				rows, err := tx.Query(ctx, fill.query, after, scopeCacheBatch)
				if err != nil {
					return false, err
				}
				keys, err := pgx.CollectRows(rows, pgx.RowTo[string])
				if err != nil {
					return false, err
				}
				if len(keys) != 0 {
					if _, err := tx.Exec(ctx, `insert into public.scope_cache_pending(kind,key,origin,generation) select $1,k,2,$3 from unnest($2::text[]) k`, fill.kind, keys, generation); err != nil {
						return false, err
					}
					after = keys[len(keys)-1]
				}
				if len(keys) < scopeCacheBatch {
					phase++
					after = ""
				}
				if _, err := tx.Exec(ctx, `update public.scope_cache_state set phase=$1,after_key=$2 where id=true`, phase, after); err != nil {
					return false, err
				}
			} else if _, err := tx.Exec(ctx, `update public.scope_cache_state set complete=true where id=true`); err != nil {
				return false, err
			}
			worked = true
		}
	}
	cleaned, err := scopeCacheClean(ctx, tx, generation)
	if err != nil {
		return false, err
	}
	worked = worked || cleaned
	if !worked {
		return false, nil
	}
	if w.BeforeCommit != nil {
		w.BeforeCommit()
	}
	return true, tx.Commit(ctx)
}

func scopeCacheClean(ctx context.Context, tx pgx.Tx, generation int64) (bool, error) {
	worked := false
	for _, table := range []string{"scope_cache_reach", "scope_cache_sessions"} {
		result, err := tx.Exec(ctx, `delete from public.`+table+` r where r.ctid in (
			select q.ctid from public.`+table+` q where q.generation<$1 order by q.generation limit $2)`, generation, scopeCacheBatch)
		if err != nil {
			return false, err
		}
		worked = worked || result.RowsAffected() != 0
	}
	var retired *int64
	if err := tx.QueryRow(ctx, `select min(publication) from public.scope_cache_retired`).Scan(&retired); err != nil {
		return false, err
	}
	if retired != nil {
		for _, table := range []string{"scope_cache_reach", "scope_cache_sessions"} {
			if _, err := tx.Exec(ctx, `delete from public.`+table+` r where r.ctid in (
				select q.ctid from public.`+table+` q where q.publication=$1 limit $2)`, *retired, scopeCacheBatch); err != nil {
				return false, err
			}
		}
		if _, err := tx.Exec(ctx, `delete from public.scope_cache_retired where publication=$1
			and not exists(select from public.scope_cache_reach where publication=$1)
			and not exists(select from public.scope_cache_sessions where publication=$1)`, *retired); err != nil {
			return false, err
		}
		worked = true
	}
	return worked, nil
}

var scopeCacheFill = []struct{ kind, query string }{
	{"artifact", `select id::text from public.artifacts where $1='' or id>nullif($1,'')::uuid order by id limit $2`},
	{"ask", `select id::text from public.asks where $1='' or id>nullif($1,'')::uuid order by id limit $2`},
	{"comment", `select id::text from public.comments where $1='' or id>nullif($1,'')::uuid order by id limit $2`},
	{"message", `select id::text from public.messages where $1='' or id>nullif($1,'')::uuid order by id limit $2`},
}
