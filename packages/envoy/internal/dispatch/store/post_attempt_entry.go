package store

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"sync"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

type postAttemptDatabase struct {
	Network  string
	Endpoint string
	Name     string
}

var postAttemptActiveDatabases sync.Map

// EnterPostAttemptWrite must run after the transaction's owner locks and before it
// locks or changes any post, mention or attempt row, including writes that only
// update delivery data. allocatePosts names every post that will get a new attempt.
func EnterPostAttemptWrite(ctx context.Context, tx pgx.Tx, allocatePosts []string) (active bool, err error) {
	var posts []string
	if len(allocatePosts) > 0 {
		posts = make([]string, len(allocatePosts))
		for i, post := range allocatePosts {
			if len(post) == 38 && (post[0] != '{' || post[37] != '}') {
				return false, fmt.Errorf("post attempt allocation id %q is not a UUID", post)
			}
			id, err := uuid.Parse(post)
			if err != nil {
				return false, fmt.Errorf("parse post attempt allocation id %q: %w", post, err)
			}
			posts[i] = id.String()
		}
		slices.Sort(posts)
		posts = slices.Compact(posts)
	}

	var isolation, recordedActive, recordedPosts, databaseName string
	if err := tx.QueryRow(ctx, `select
		current_setting('transaction_isolation'),
		coalesce(current_setting('dispatch.post_attempt_active', true), ''),
		coalesce(nullif(current_setting('dispatch.post_attempt_posts', true), ''), '[]'),
		current_database()`).Scan(&isolation, &recordedActive, &recordedPosts, &databaseName); err != nil {
		return false, fmt.Errorf("read post attempt transaction state: %w", err)
	}
	if isolation != "read committed" {
		return false, fmt.Errorf("post attempt writes require READ COMMITTED, got %s", isolation)
	}
	var recorded []string
	if recordedPosts != "[]" {
		if err := json.Unmarshal([]byte(recordedPosts), &recorded); err != nil {
			return false, fmt.Errorf("read recorded post attempt allocations: %w", err)
		}
	}
	if len(recorded) > 0 {
		for _, post := range posts {
			if !slices.Contains(recorded, post) {
				return false, fmt.Errorf("post attempt allocation for %s was not named before the transaction's post locks", post)
			}
		}
	}
	if recordedActive == "off" {
		return false, nil
	}
	if recordedActive == "on" {
		if len(posts) == 0 || len(recorded) > 0 {
			return true, nil
		}
		active = true
	} else {
		endpoint := tx.Conn().PgConn().Conn().RemoteAddr()
		database := postAttemptDatabase{Network: endpoint.Network(), Endpoint: endpoint.String(), Name: databaseName}
		_, active = postAttemptActiveDatabases.Load(database)
		if !active {
			if err := ExecLockWait(ctx, tx, `select pg_advisory_xact_lock_shared($1::int, $2::int)`, MirrorCarryArmNamespace, MirrorCarryArmKey); err != nil {
				return false, fmt.Errorf("lock post attempt activation: %w", err)
			}
			exists, err := postAttemptFlagExists(ctx, tx)
			if err != nil {
				return false, err
			}
			if exists {
				if err := tx.QueryRow(ctx, `select armed from public.mirror_carry_armed`).Scan(&active); err != nil {
					return false, fmt.Errorf("read post attempt activation: %w", err)
				}
				if active {
					postAttemptActiveDatabases.Store(database, struct{}{})
				}
			}
		}
	}

	activeSetting, postSetting := "off", "[]"
	if active {
		activeSetting = "on"
		if len(posts) > 0 {
			if err := ExecLockWait(ctx, tx, `
				select pg_advisory_xact_lock(x'50415454'::int, key)
				from (select distinct hashtext(post::uuid::text) as key
					from unnest($1::text[]) as posts(post) order by key offset 0) keys`, posts); err != nil {
				return false, fmt.Errorf("lock post attempt allocations: %w", err)
			}
			encoded, err := json.Marshal(posts)
			if err != nil {
				return false, fmt.Errorf("encode post attempt allocations: %w", err)
			}
			postSetting = string(encoded)
		}
	}
	if _, err := tx.Exec(ctx, `select
		set_config('dispatch.post_attempt_active', $1, true),
		set_config('dispatch.post_attempt_posts', $2, true)`, activeSetting, postSetting); err != nil {
		return false, fmt.Errorf("record post attempt transaction state: %w", err)
	}
	return active, nil
}

func postAttemptFlagExists(ctx context.Context, tx pgx.Tx) (bool, error) {
	var exists bool
	if err := tx.QueryRow(ctx, `select exists (
		select from pg_catalog.pg_class c
		join pg_catalog.pg_namespace n on n.oid = c.relnamespace
		where n.nspname = 'public' and c.relname = 'mirror_carry_armed'
		  and c.relkind in ('r', 'p'))`).Scan(&exists); err != nil {
		return false, fmt.Errorf("read post attempt activation catalog: %w", err)
	}
	return exists, nil
}
