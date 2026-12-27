package store

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
)

// ErrKeysNotHeld refuses a private project and a limited member while the database does not hold the keys of every
// stored row.
var ErrKeysNotHeld = errors.New("row security keys are not held by the database")

type keyConstraint struct {
	Table, Name, Definition string
}

func (c keyConstraint) addSQL() string {
	return fmt.Sprintf("alter table public.%s add constraint %s %s not valid;", pgx.Identifier{c.Table}.Sanitize(), pgx.Identifier{c.Name}.Sanitize(), c.Definition)
}

func (c keyConstraint) validateSQL() string {
	return fmt.Sprintf("alter table public.%s validate constraint %s;", pgx.Identifier{c.Table}.Sanitize(), pgx.Identifier{c.Name}.Sanitize())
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
		check := keyConstraint{Table: name, Name: name + "_row_security_key_check"}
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

// constraintsSQL adds each constraint without a read of the stored rows. It takes the tables in the order in which one
// write takes them (LockOrder), so it waits for a writer and does not deadlock with one.
func (l RowSecurityList) constraintsSQL() (string, error) {
	constraints, err := l.keyConstraints()
	if err != nil {
		return "", err
	}
	slices.SortStableFunc(constraints, func(a, b keyConstraint) int { return cmp.Compare(l[a.Table].place(), l[b.Table].place()) })
	var sql strings.Builder
	for _, constraint := range constraints {
		sql.WriteString(constraint.addSQL() + "\n")
	}
	return sql.String(), nil
}

// validationsSQL reads the stored rows of each table once for each of its constraints. Writers go on beside it.
func (l RowSecurityList) validationsSQL() (string, error) {
	constraints, err := l.keyConstraints()
	if err != nil {
		return "", err
	}
	var sql strings.Builder
	for _, constraint := range constraints {
		sql.WriteString(constraint.validateSQL() + "\n")
	}
	return sql.String(), nil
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

// CheckRowSecurityKeys refuses with ErrKeysNotHeld until the database holds the keys of every stored row: each table that
// RowSecurityClasses gives a policy has row security and that policy, and so has each of its partitions, also one that a
// server made while it ran; each constraint of keyConstraints is validated; each key fill has ended; and no mark of a row
// whose keys are still to be repaired is open. The refusal states no count, since its reader may see less than all rows.
func CheckRowSecurityKeys(ctx context.Context, q Queryer) error {
	return checkRowSecurityKeys(ctx, q, RowSecurityClasses)
}

func checkRowSecurityKeys(ctx context.Context, q Queryer, classes RowSecurityList) error {
	constraints, err := classes.keyConstraints()
	if err != nil {
		return err
	}
	var policyTables, policies, constraintTables, names []string
	for _, name := range slices.Sorted(maps.Keys(classes)) {
		table := classes[name]
		if table.View || table.PartitionOf != "" || table.TargetOnly || table.Surface != "" && !table.Activated ||
			!table.installed() && table.Class != RowSecurityServer {
			continue
		}
		metadata, err := RowSecurityMetadataFor(classes, name)
		if err != nil {
			return err
		}
		for _, policy := range metadata.Policies {
			policyTables, policies = append(policyTables, name), append(policies, policy.Name)
		}
	}
	for _, constraint := range constraints {
		constraintTables, names = append(constraintTables, constraint.Table), append(names, constraint.Name)
	}
	var fills []string
	for _, fill := range rowSecurityKeyFills() {
		fills = append(fills, cmp.Or(fill.progress, fill.table))
	}
	for _, held := range []struct {
		lacks, unheld string
		args          []any
	}{
		{"has no row security, or lacks the policy", `
			select coalesce(part.relid::regclass::text, wanted.name), wanted.policy
			from unnest($1::text[], $2::text[]) wanted(name, policy)
			left join lateral pg_catalog.pg_partition_tree(to_regclass(format('public.%I', wanted.name))) part on true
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
