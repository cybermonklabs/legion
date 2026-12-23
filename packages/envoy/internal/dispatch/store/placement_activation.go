package store

import (
	"context"
	_ "embed"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// PlacementDarkVersion includes all staged placement keys and the empty activation ledger.
const PlacementDarkVersion = 20261223091616

//go:embed placement_reconcile.sql
var placementReconcileSQL string

var placementCommit = regexp.MustCompile(`^[0-9a-f]{40}$`)

// PlacementBounds limits each PostgreSQL lock wait and the entire write transaction.
// The operator chooses both limits from a rehearsal at representative row counts.
type PlacementBounds struct {
	Lock, Transaction time.Duration
}

// ActivatePlacement reconciles and attaches placement in the same transaction as its
// receipt. compatible names exact commits established by the release's provenance.
// A committed activation is read back, not repeated.
func (s *Store) ActivatePlacement(ctx context.Context, bounds PlacementBounds, compatible []string) (bool, error) {
	if len(compatible) == 0 {
		return false, fmt.Errorf("at least one verified floor-compatible commit is required")
	}
	allowed := make(map[string]struct{}, len(compatible))
	for _, commit := range compatible {
		if !placementCommit.MatchString(commit) {
			return false, fmt.Errorf("not a full build commit: %q", commit)
		}
		allowed[commit] = struct{}{}
	}
	already := false
	err := s.withPlacementTransaction(ctx, bounds, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		already, err = readPlacementState(ctx, tx)
		if err != nil || already {
			return err
		}
		commits, err := placementRegisteredCommits(ctx, tx, allowed)
		if err != nil {
			return err
		}
		if err := reconcilePlacement(ctx, tx); err != nil {
			return err
		}
		if err := requirePlacementCensus(ctx, tx); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `select definition from public.dispatch_placement_trigger_definitions() order by name`)
		if err != nil {
			return err
		}
		definitions, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return err
		}
		if len(definitions) != 4 {
			return fmt.Errorf("read placement trigger definitions: got %d, want four", len(definitions))
		}
		for _, definition := range definitions {
			if _, err := tx.Exec(ctx, definition); err != nil {
				return fmt.Errorf("attach placement triggers: %w", err)
			}
		}
		if _, err := tx.Exec(ctx, `insert into public.session_placement_activation (registered_commits) values ($1)`, commits); err != nil {
			return fmt.Errorf("record placement activation: %w", err)
		}
		_, err = tx.Exec(ctx, `select public.dispatch_require_session_placement_activation()`)
		return err
	})
	return already, err
}

// ReconcilePlacement repairs the same 6k keys without attaching or disabling triggers.
func (s *Store) ReconcilePlacement(ctx context.Context, bounds PlacementBounds) error {
	return s.withPlacementTransaction(ctx, bounds, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := readPlacementState(ctx, tx); err != nil {
			return err
		}
		if err := lockPlacementInputs(ctx, tx); err != nil {
			return err
		}
		return reconcilePlacement(ctx, tx)
	})
}

func (s *Store) withPlacementTransaction(ctx context.Context, bounds PlacementBounds, work func(context.Context, pgx.Tx) error) error {
	const maxSetting = (1<<31 - 1) * time.Millisecond
	if bounds.Lock < time.Millisecond || bounds.Transaction <= bounds.Lock || bounds.Transaction > maxSetting ||
		bounds.Lock%time.Millisecond != 0 || bounds.Transaction%time.Millisecond != 0 {
		return fmt.Errorf("require whole-millisecond bounds: 1ms <= lock timeout < transaction timeout <= %s", maxSetting)
	}
	ctx, cancel := context.WithTimeout(ctx, bounds.Transaction)
	defer cancel()
	tx, err := s.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return fmt.Errorf("begin placement transaction: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `select set_config('lock_timeout', $1, true), set_config('transaction_timeout', $2, true),
		set_config('search_path', 'pg_catalog, public, pg_temp', true), set_config('row_security', 'off', true)`,
		fmt.Sprintf("%dms", bounds.Lock.Milliseconds()), fmt.Sprintf("%dms", bounds.Transaction.Milliseconds())); err != nil {
	}
	var owner bool
	if err := tx.QueryRow(ctx, `select session_user = current_user and session_user = pg_get_userbyid(c.relowner)
		and current_setting('session_replication_role') = 'origin'
		from pg_class c where c.oid = 'public.session_placement_activation'::regclass`).Scan(&owner); err != nil {
		return fmt.Errorf("read the placement ledger owner: %w", err)
	}
	if !owner {
		return fmt.Errorf("placement requires the migration owner login with session_replication_role=origin")
	}
	if _, err := tx.Exec(ctx, `lock table public.session_placement_activation in share row exclusive mode`); err != nil {
		return fmt.Errorf("lock the placement ledger: %w", err)
	}
	if err := work(ctx, tx); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit placement (read the record and trigger definitions before retrying): %w", err)
	}
	return nil
}

func readPlacementState(ctx context.Context, tx pgx.Tx) (bool, error) {
	// The same mode CREATE TRIGGER takes. Acquire it before checking either
	// state, so concurrent trigger DDL cannot invalidate the retry readback.
	if _, err := tx.Exec(ctx, `lock table public.agent_sessions in share row exclusive mode`); err != nil {
		return false, fmt.Errorf("lock agent_sessions for placement: %w", err)
	}
	var active bool
	if err := tx.QueryRow(ctx, `select exists (select from public.session_placement_activation where singleton)`).Scan(&active); err != nil {
		return false, err
	}
	if active {
		_, err := tx.Exec(ctx, `select public.dispatch_require_session_placement_activation()`)
		return true, err
	}
	var attached *string
	if err := tx.QueryRow(ctx, `select string_agg(name, ', ' order by name)
		from public.dispatch_placement_trigger_state() where actual is not null`).Scan(&attached); err != nil {
		return false, err
	}
	if attached != nil {
		return false, fmt.Errorf("placement triggers exist without an activation record: %s", *attached)
	}
	return false, nil
}

func placementRegisteredCommits(ctx context.Context, tx pgx.Tx, allowed map[string]struct{}) ([]string, error) {
	if err := lockPlacementInputs(ctx, tx); err != nil {
		return nil, err
	}
	rows, err := tx.Query(ctx, `select distinct commit from public.server_processes`)
	if err != nil {
		return nil, fmt.Errorf("read registered builds: %w", err)
	}
	commits, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read registered builds: %w", err)
	}
	if len(commits) == 0 {
		return nil, fmt.Errorf("no registered processes")
	}
	for _, commit := range commits {
		if _, ok := allowed[commit]; !ok {
			return nil, fmt.Errorf("registered build %q is unknown or below the placement writer floor", commit)
		}
	}
	return commits, nil
}

func lockPlacementInputs(ctx context.Context, tx pgx.Tx) error {
	// Include all census relations, their other source tables, and the registry
	// and fill ledger. Without ONLY, PostgreSQL also locks their partitions.
	// Drain an existing reply insert before taking locks on the attempts,
	// events and expiries that the reply may still have to write.
	tables := []string{"public.messages", "public.server_processes", "public.key_fills",
		"public.issues", "public.projects", "public.project_controllers"}
	for _, fill := range keyFills {
		if fill.Table != "messages" && fill.Table != "agent_sessions" {
			tables = append(tables, pgx.Identifier{"public", fill.Table}.Sanitize())
		}
	}
	if _, err := tx.Exec(ctx, "lock table "+strings.Join(tables, ", ")+" in share mode"); err != nil {
		return fmt.Errorf("drain writes for placement: %w", err)
	}
	return nil
}

func reconcilePlacement(ctx context.Context, tx pgx.Tx) error {
	if _, err := tx.Exec(ctx, placementReconcileSQL); err != nil {
		return fmt.Errorf("reconcile placement keys: %w", err)
	}
	return nil
}

func requirePlacementCensus(ctx context.Context, tx pgx.Tx) error {
	rows, err := KeyCensus(ctx, tx)
	if err != nil {
		return err
	}
	byName := make(map[string]KeyCensusRow, len(rows))
	for _, row := range rows {
		byName[row.Table] = row
	}
	// agent_sessions supplies placement. An unplaced session legitimately has
	// no key, so its fill is required but does not have a census statement.
	// Dropping an affected relation from keyFills must not also drop its check.
	for _, table := range [...]string{
		"messages", "message_blocks", "message_block_state", "message_block_refs",
		"message_deliveries", "message_send_request_keys", "user_agent_thread_dismissed", "post_body_history",
		"session_owners", "session_titles", "user_agent_pin", "user_agent_read", "user_agent_reply_read",
		"user_agent_state", "delivery_session_group_members", "kept_delivery_expiries", "broadcasts",
		"events", "outbox_role_copy_expiries", "search_term_queue", "block_refs", "ask_block_refs",
		"comment_block_refs", "write_suggestions", "artifacts",
	} {
		if !byName[table].Checked {
			return fmt.Errorf("%s: missing census check", table)
		}
	}
	for _, name := range [...]string{"agent_sessions", "message_dependents_reread"} {
		if _, ok := byName[name]; !ok {
			return fmt.Errorf("%s: missing fill", name)
		}
	}
	for _, fill := range keyFills {
		row, ok := byName[fill.Table]
		if !ok || (!row.Checked && fill.Table != "agent_sessions") {
			return fmt.Errorf("%s: missing census check", fill.Table)
		}
	}
	for _, row := range rows {
		if row.DoneAt == nil {
			return fmt.Errorf("%s: fill is not done", row.Table)
		}
		if row.Rows != 0 {
			return fmt.Errorf("%s: %d mismatched keys", row.Table, row.Rows)
		}
	}
	return nil
}
