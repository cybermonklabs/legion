package store

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
)

const keyCheckMade = "Dispatch made this check from the rule "

// KeyCheck is the check by which PostgreSQL refuses a row of Table without complete keys, as the database has it now. Its
// comment holds a hash of the rule that it was made from, because PostgreSQL gives the rule itself back in other words.
//
// Gone says that the database no longer has the table. Stands says that a new row is held to the rule that this build has for
// it, OtherRule that it is held to another one, and Validated that every stored row meets this build's rule too.
type KeyCheck struct {
	Table     string
	Gone      bool
	Stands    bool
	OtherRule bool
	Validated bool

	rule string
}

// Open says whether the check has still to be added or validated.
func (check KeyCheck) Open() bool { return !check.Gone && !check.Validated }

// KeyChecks reads the check of each table of KeyCountTables, in their order.
func KeyChecks(ctx context.Context, q Queryer) ([]KeyCheck, error) {
	names := KeyCountTables()
	checks := make([]KeyCheck, len(names))
	for index, name := range names {
		rule, err := RowSecurityClasses.keyCheckRule(name)
		if err != nil {
			return nil, err
		}
		checks[index] = KeyCheck{Table: name, rule: rule}
	}
	rows, err := q.Query(ctx, `select wanted.place, to_regclass('public.' || wanted.name) is null, held.oid is not null, coalesce(held.convalidated, false),
			coalesce(pg_catalog.obj_description(held.oid, 'pg_constraint'), '')
		from unnest($1::text[]) with ordinality wanted (name, place)
		left join pg_catalog.pg_constraint held on held.conrelid = to_regclass('public.' || wanted.name) and held.conname = wanted.name || $2`, names, keyCheckSuffix)
	if err != nil {
		return nil, fmt.Errorf("read the checks of the stored keys: %w", err)
	}
	var place int
	var gone, held, validated bool
	var made string
	if _, err := pgx.ForEachRow(rows, []any{&place, &gone, &held, &validated, &made}, func() error {
		check := &checks[place-1]
		check.Gone, check.Stands = gone, held && made == check.made()
		check.OtherRule, check.Validated = held && !check.Stands, check.Stands && validated
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read the checks of the stored keys: %w", err)
	}
	return checks, nil
}

// KeyTablesWithoutRule names the tables of the database whose rows need keys while no rule of this build for them is active:
// their class waits for a later release, or they have a column for a key and no class.
func KeyTablesWithoutRule(ctx context.Context, q Queryer) ([]string, error) {
	names, err := KeyTablesNotCounted(ctx, q)
	if err != nil {
		return nil, err
	}
	var there []string
	if err := q.QueryRow(ctx, `select coalesce(array_agg(name), '{}') from unnest($1::text[]) name where to_regclass('public.' || name) is not null`, classesWithoutRule()).Scan(&there); err != nil {
		return nil, fmt.Errorf("read which tables with keys have no active rule: %w", err)
	}
	names = append(names, there...)
	slices.Sort(names)
	return slices.Compact(names), nil
}

func classesWithoutRule() []string {
	return slices.DeleteFunc(slices.Sorted(maps.Keys(RowSecurityClasses)), func(name string) bool {
		table := RowSecurityClasses[name]
		return !table.Keyed() || table.View || table.PartitionOf != "" || table.keysJudged()
	})
}

func (check KeyCheck) made() string {
	sum := sha256.Sum256([]byte(check.rule))
	return keyCheckMade + hex.EncodeToString(sum[:4])
}

func (check KeyCheck) relation() string { return pgx.Identifier{"public", check.Table}.Sanitize() }

func (check KeyCheck) name() string { return pgx.Identifier{check.Table + keyCheckSuffix}.Sanitize() }

// Broken counts the stored rows that the check refuses.
func (check KeyCheck) Broken(ctx context.Context, q Queryer) (rows int64, err error) {
	if err := q.QueryRow(ctx, `select count(*) from `+check.relation()+` where (`+check.rule+`) is not true`).Scan(&rows); err != nil {
		return 0, keyTableGone(ctx, q, check.Table, fmt.Errorf("count the rows of %s without keys: %w", check.Table, err))
	}
	return rows, nil
}

// RepairSQL updates the rows that the check refuses, so that their trigger reads the keys from the source of each again.
func (check KeyCheck) RepairSQL() string {
	column := pgx.Identifier{RowSecurityClasses.KeyColumns(check.Table)[0]}.Sanitize()
	return fmt.Sprintf(`update %s set %s = %[2]s where (%[3]s) is not true`, check.relation(), column, check.rule)
}

func (check KeyCheck) addSQL() string {
	return fmt.Sprintf(`alter table %s drop constraint if exists %s, add constraint %[2]s check (%[3]s) not valid; comment on constraint %[2]s on %[1]s is %[4]s`,
		check.relation(), check.name(), check.rule, QuoteLiteral(check.made()))
}

// Add has PostgreSQL hold each new row of the table to this build's rule, in place of another rule under the same name.
// Every read and write of the table waits from the moment on that it asks for the table, so it gives up after limit. Below the
// server's deadlock_timeout that also spares an autovacuum, which PostgreSQL would cancel for it.
func (check KeyCheck) Add(ctx context.Context, conn *pgx.Conn, limit time.Duration) error {
	if _, err := conn.Exec(ctx, fmt.Sprintf(`set local statement_timeout = %d; `, limit.Milliseconds())+check.addSQL(), pgx.QueryExecModeSimpleProtocol); err != nil {
		return keyTableGone(ctx, conn, check.Table, fmt.Errorf("add the check of %s: %w", check.Table, err))
	}
	return nil
}

func (check KeyCheck) validateSQL() string {
	return `alter table ` + check.relation() + ` validate constraint ` + check.name()
}

// Validate has PostgreSQL hold every stored row of the table to the check. Reads and writes of the table go on meanwhile.
func (check KeyCheck) Validate(ctx context.Context, conn *pgx.Conn) error {
	if _, err := conn.Exec(ctx, check.validateSQL()); err != nil {
		return keyTableGone(ctx, conn, check.Table, fmt.Errorf("validate the check of %s: %w", check.Table, err))
	}
	return nil
}

func (l RowSecurityList) keyCheckRule(name string) (string, error) {
	if _, rule, ok := RowSecurityKeyCheck(l, name); ok {
		return rule, nil
	}
	if len(l[name].CustomKeyColumns) == 0 {
		return "", fmt.Errorf("row security: %s has keys and no check of them", name)
	}
	keys, err := RowSecurityStoredKeysOf(l, name)
	return keys.Complete, err
}
