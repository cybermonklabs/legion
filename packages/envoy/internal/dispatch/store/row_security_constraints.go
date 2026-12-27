package store

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
)

// ErrKeysNotHeld refuses a private project and a limited member while the database does not hold the keys of every
// stored row.
var ErrKeysNotHeld = errors.New("row security keys are not held by the database")

type keyConstraint struct {
	Table, Name, Definition string
}

func (c keyConstraint) validateSQL() string {
	return fmt.Sprintf("alter table public.%s validate constraint %s;", pgx.Identifier{c.Table}.Sanitize(), pgx.Identifier{c.Name}.Sanitize())
}

func keyCheckName(table string) string { return table + "_row_security_key_check" }

// RefusedByKeyCheck says whether err is the refusal of a row without its keys by the check of one of these tables. A row
// whose parent was removed at the same moment has no keys, and PostgreSQL tests a check before a foreign key, so a
// write that expects the refusal of its foreign key can get this one.
func RefusedByKeyCheck(err error, tables ...string) bool {
	state := ReadSQLState(err)
	return state.Is(pgerrcode.CheckViolation) && slices.ContainsFunc(tables, func(table string) bool { return state.PgError().ConstraintName == keyCheckName(table) })
}

// keyConstraints lists what holds the stored keys: on each keyed table a check that a row has all of its keys, and
// beside each foreign key to a parent whose own keys never change (FixedKeys) a second one that holds the copied key to
// the parent's. A parent that can move passes its new key on after its own write, so no foreign key can hold a copy of it.
func (l RowSecurityList) keyConstraints() ([]keyConstraint, error) {
	var constraints []keyConstraint
	for _, name := range slices.Sorted(maps.Keys(l)) {
		table := l[name]
		if !table.installed() || table.TargetOnly {
			continue
		}
		check := keyConstraint{Table: name, Name: keyCheckName(name)}
		if len(table.CustomKeyColumns) != 0 {
			if !slices.Equal(table.CustomKeyColumns, searchRecordKeyColumns) {
				return nil, fmt.Errorf("row security: %s has key columns of its own, and none of them says that its row is filled", name)
			}
			check.Definition = "check (maker_key is not null and filter_project_keys is not null)"
		} else {
			_, expression, ok := RowSecurityKeyCheck(l, name)
			if !ok {
				return nil, fmt.Errorf("row security: %s has keys and no check of them", name)
			}
			check.Definition = "check (" + expression + ")"
		}
		constraints = append(constraints, check)
		keys, err := RowSecurityForeignKeys(l, name)
		if err != nil {
			return nil, err
		}
		for _, key := range keys {
			if !key.Eligible || l[key.Parent].FixedKeys == "" {
				continue
			}
			actions, err := foreignKeyActionsSQL(key)
			if err != nil {
				return nil, err
			}
			constraints = append(constraints, keyConstraint{
				Table: name, Name: strings.TrimSuffix(key.Name, "_fkey") + "_row_security_fkey",
				Definition: fmt.Sprintf("foreign key (%s) references public.%s (%s)%s",
					quotedColumns(slices.Concat(key.Columns, key.ProtectionColumns)), pgx.Identifier{key.Parent}.Sanitize(),
					quotedColumns(slices.Concat(key.ParentColumns, key.ParentProtectionColumns)), actions),
			})
		}
	}
	for _, constraint := range constraints {
		if len(constraint.Name) > pgMaxIdentifierBytes {
			return nil, fmt.Errorf("row security: the name %s is longer than PostgreSQL keeps", constraint.Name)
		}
	}
	return constraints, nil
}

// validateKeyConstraints reads the stored rows for each constraint of keyConstraints that is not validated yet, those of
// the largest table last. Readers and writers of the table go on beside it. Where a stored row breaks one, that one stays
// as it is and the others are still validated.
func (s *Store) validateKeyConstraints(ctx context.Context, log *slog.Logger, around aroundBatch) error {
	unvalidated, err := s.unvalidatedKeyConstraints(ctx)
	if err != nil {
		return err
	}
	var failed []error
	for _, constraint := range unvalidated {
		_, err := around(ctx, func() (bool, error) { return true, s.validateKeyConstraint(ctx, constraint) })
		if errors.Is(err, ErrKeyFillPaused) || ctx.Err() != nil {
			return err
		}
		if err != nil {
			log.Error("dispatch: a constraint on stored keys is not validated", "table", constraint.Table, "constraint", constraint.Name, "error", err)
			failed = append(failed, fmt.Errorf("validate %s of %s: %w", constraint.Name, constraint.Table, err))
			continue
		}
		log.Info("dispatch: validated a constraint on stored keys", "table", constraint.Table, "constraint", constraint.Name)
	}
	return errors.Join(failed...)
}

func (s *Store) unvalidatedKeyConstraints(ctx context.Context) ([]keyConstraint, error) {
	constraints, err := RowSecurityClasses.keyConstraints()
	if err != nil {
		return nil, err
	}
	var tables, names []string
	for _, constraint := range constraints {
		tables, names = append(tables, constraint.Table), append(names, constraint.Name)
	}
	rows, err := s.Pool.Query(ctx, `
		select wanted.name, wanted.held, '' from unnest($1::text[], $2::text[]) with ordinality wanted(name, held, place)
		join pg_catalog.pg_constraint c on c.conrelid = to_regclass(format('public.%I', wanted.name)) and c.conname = wanted.held
		where not c.convalidated
		order by pg_catalog.pg_relation_size(c.conrelid), wanted.place`, tables, names)
	if err != nil {
		return nil, fmt.Errorf("read which constraints on stored keys are validated: %w", err)
	}
	unvalidated, err := pgx.CollectRows(rows, pgx.RowToStructByPos[keyConstraint])
	if err != nil {
		return nil, fmt.Errorf("read which constraints on stored keys are validated: %w", err)
	}
	return unvalidated, nil
}

// The wait for the lock holds up no reader or writer. It is longer than deadlock_timeout, after which PostgreSQL ends an
// autovacuum that holds the lock.
func (s *Store) validateKeyConstraint(ctx context.Context, constraint keyConstraint) error {
	return pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		for _, statement := range []string{"set local statement_timeout = 0", "set local lock_timeout = '5s'", constraint.validateSQL()} {
			if _, err := tx.Exec(ctx, statement); err != nil {
				return err
			}
		}
		return nil
	})
}

// KeysHeld says whether every key fill is done and every constraint on stored keys is validated.
func (s *Store) KeysHeld(ctx context.Context) (bool, error) {
	if done, err := s.KeyFillsDone(ctx); err != nil || !done {
		return false, err
	}
	unvalidated, err := s.unvalidatedKeyConstraints(ctx)
	return err == nil && len(unvalidated) == 0, err
}

func foreignKeyActionsSQL(key RowSecurityForeignKey) (string, error) {
	names := map[string]string{"a": "", "r": "restrict", "c": "cascade"}
	var sql strings.Builder
	for _, action := range []struct{ on, code string }{{" on update ", key.OnUpdate}, {" on delete ", key.OnDelete}} {
		name, known := names[action.code]
		if !known {
			return "", fmt.Errorf("row security: %s has the action %q, which its second foreign key cannot repeat", key.Name, action.code)
		}
		if name != "" {
			sql.WriteString(action.on + name)
		}
	}
	if key.Deferrable {
		sql.WriteString(" deferrable initially " + map[bool]string{true: "deferred", false: "immediate"}[key.InitiallyDeferred])
	}
	return sql.String(), nil
}

// CheckRowSecurityKeys refuses with ErrKeysNotHeld until the database holds the keys of every stored row: each table with
// stored keys, and each that is closed to requests, has row security and the policies of its class, and so has each of
// its partitions, also one that a server made while it ran; each constraint of keyConstraints is validated; each key fill has ended; and no mark of a row
// whose keys are still to be repaired is open. The refusal states no count, since its reader may see less than all rows.
func CheckRowSecurityKeys(ctx context.Context, q Queryer) error {
	return checkRowSecurityKeys(ctx, q, RowSecurityClasses)
}

// closedByTheirMigration are tables that no request may read or write, and that the class list does not mark as closed.
var closedByTheirMigration = []string{
	"github_repository_identity_cursor", "github_repository_observations", "live_undelivered_marks_owed", "podview_metric_refreshes",
	"pull_request_item_claim_marks", "pull_request_item_heads", "pull_request_items", "server_process_excerpts_owed_by_document",
	"session_tuple_marks",
}

// closed says whether a table has row security and lets no request through.
func (l RowSecurityList) closed(name string) bool {
	return l[name].Class == RowSecurityServer && l[name].Activated || slices.Contains(closedByTheirMigration, name)
}

// policied says whether a table has row security and policies, a partition as its parent has.
func (l RowSecurityList) policied(name string) bool {
	table := l[name]
	if table.PartitionOf != "" {
		return l.policied(table.PartitionOf)
	}
	return !table.View && (l.closed(name) || !table.TargetOnly && table.installed())
}

// heldPolicies answers, pair by pair, each table that has policies and the name of one of them.
func (l RowSecurityList) heldPolicies() (tables, policies []string, err error) {
	for _, name := range slices.Sorted(maps.Keys(l)) {
		if l[name].PartitionOf != "" || !l.policied(name) {
			continue
		}
		if l.closed(name) {
			tables, policies = append(tables, name, name), append(policies, RowSecurityPolicyName, "dispatch_other_roles")
			continue
		}
		metadata, err := RowSecurityMetadataFor(l, name)
		if err != nil {
			return nil, nil, err
		}
		for _, policy := range metadata.Policies {
			tables, policies = append(tables, name), append(policies, policy.Name)
		}
	}
	return tables, policies, nil
}

func checkRowSecurityKeys(ctx context.Context, q Queryer, classes RowSecurityList) error {
	constraints, err := classes.keyConstraints()
	if err != nil {
		return err
	}
	policyTables, policies, err := classes.heldPolicies()
	if err != nil {
		return err
	}
	var constraintTables, names []string
	for _, constraint := range constraints {
		constraintTables, names = append(constraintTables, constraint.Table), append(names, constraint.Name)
	}
	var fills []string
	for _, fill := range allKeyFills() {
		fills = append(fills, cmp.Or(fill.progress, fill.table))
	}
	for _, held := range []struct {
		lacks, unheld string
		args          []any
	}{
		{"has no row security, or lacks the policy", `
			select coalesce(part.relid::regclass::text, wanted.name), wanted.policy
			from unnest($1::text[], $2::text[]) wanted(name, policy)
			left join lateral (
				select to_regclass(format('public.%I', wanted.name)) as relid
				union select partition.relid from pg_catalog.pg_partition_tree(to_regclass(format('public.%I', wanted.name))) partition
			) part on true
			left join pg_catalog.pg_class c on c.oid = part.relid
			where c.relrowsecurity is not true
			   or not exists (select from pg_catalog.pg_policy rule where rule.polrelid = c.oid and rule.polname = wanted.policy)
			order by 1, 2 limit 1`, []any{policyTables, policies}},
		{"has not validated", `
			select wanted.name, wanted.held from unnest($1::text[], $2::text[]) wanted(name, held)
			where not exists (select from pg_catalog.pg_constraint c
				where c.conrelid = to_regclass(format('public.%I', wanted.name)) and c.conname = wanted.held and c.convalidated and c.conenforced)
			order by 1, 2 limit 1`, []any{constraintTables, names}},
		{"has not ended", `
			select 'key_fills', wanted.name from unnest($1::text[]) wanted(name)
			where not exists (select from public.key_fills fill where fill.table_name = wanted.name and fill.done_at is not null)
			order by 2 limit 1`, []any{fills}},
	} {
		var table, name string
		err := q.QueryRow(ctx, held.unheld, held.args...).Scan(&table, &name)
		if errors.Is(err, pgx.ErrNoRows) {
			continue
		}
		if err != nil {
			return fmt.Errorf("read what holds the row security keys: %w", err)
		}
		return fmt.Errorf("%w: %s %s %s", ErrKeysNotHeld, table, held.lacks, name)
	}
	for _, table := range RowSecurityOwedTables() {
		var open bool
		if err := q.QueryRow(ctx, "select exists (select from "+pgx.Identifier{"public", table}.Sanitize()+")").Scan(&open); err != nil {
			return fmt.Errorf("read the open marks of %s: %w", table, err)
		}
		if open {
			return fmt.Errorf("%w: %s marks a row whose keys are still to be repaired", ErrKeysNotHeld, table)
		}
	}
	return nil
}
