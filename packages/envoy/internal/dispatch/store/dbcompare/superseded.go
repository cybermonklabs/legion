package dbcompare

import (
	"context"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/supersedecases"
	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// NormalizeSuperseded removes only declared inert objects.
// Sequence numbers and their state are validated separately and are never rewritten.
func NormalizeSuperseded(ctx context.Context, conn *pgx.Conn, entries []supersedecases.Entry) error {
	for _, entry := range entries {
		for _, object := range entry.Objects {
			if object.Name == "" || strings.TrimSpace(object.RemoveSQL) == "" || strings.TrimSpace(object.Reason) == "" {
				return fmt.Errorf("listed object %q needs a name, removal statement and reason", object.Name)
			}
			if object.PurposefulDrop && strings.TrimSpace(object.LockReason) == "" {
				return fmt.Errorf("listed purposeful drop %s needs a lock reason", object.Name)
			}
			statements := pgmigrate.Statements(object.RemoveSQL)
			if len(statements) == 0 {
				return fmt.Errorf("listed object %s has no executable removal statement", object.Name)
			}
			for range 2 {
				for _, sql := range statements {
					if _, err := conn.Exec(ctx, sql); err != nil {
						return fmt.Errorf("remove listed object %s idempotently: %w", object.Name, err)
					}
				}
			}
		}
	}
	return nil
}

// CheckSupersededSequences requires every declared number to exist and its sequence to
// stand at or above the largest stored number before numeric differences are ignored.
func CheckSupersededSequences(ctx context.Context, conn *pgx.Conn, entries []supersedecases.Entry) error {
	for _, entry := range entries {
		for _, sequence := range entry.Sequences {
			if sequence.Name == "" || sequence.Table == "" || sequence.Column == "" || strings.TrimSpace(sequence.Reason) == "" {
				return fmt.Errorf("listed sequence %q needs its table, column and reason", sequence.Name)
			}
			table, err := relationSQL(ctx, conn, sequence.Table, "'r', 'p'")
			if err != nil {
				return err
			}
			column := pgx.Identifier{sequence.Column}.Sanitize()
			var count, present int64
			var highest *int64
			if err := conn.QueryRow(ctx, "select count(*), count("+column+"), max("+column+")::bigint from "+table).Scan(&count, &present, &highest); err != nil {
				return fmt.Errorf("check listed sequence values %s.%s: %w", sequence.Table, sequence.Column, err)
			}
			if count != present {
				return fmt.Errorf("listed sequence %s has missing values in %s.%s: %d rows, %d numbers", sequence.Name, sequence.Table, sequence.Column, count, present)
			}
			name, err := relationSQL(ctx, conn, sequence.Name, "'S'")
			if err != nil {
				return err
			}
			var last int64
			var called bool
			if err := conn.QueryRow(ctx, "select last_value, is_called from "+name).Scan(&last, &called); err != nil {
				return fmt.Errorf("check listed sequence %s: %w", sequence.Name, err)
			}
			if highest != nil && (!called || last < *highest) {
				return fmt.Errorf("listed sequence %s stands at %d (called=%t), below stored highest value %d in %s.%s", sequence.Name, last, called, *highest, sequence.Table, sequence.Column)
			}
		}
	}
	return nil
}

func relationSQL(ctx context.Context, conn *pgx.Conn, name, kinds string) (string, error) {
	var schema, relation string
	if err := conn.QueryRow(ctx, `select n.nspname::text, c.relname::text
		from pg_class c join pg_namespace n on n.oid = c.relnamespace
		where c.oid = to_regclass($1) and c.relkind in (`+kinds+`)`, name).Scan(&schema, &relation); err != nil {
		return "", fmt.Errorf("resolve listed relation %s: %w", name, err)
	}
	return pgx.Identifier{schema, relation}.Sanitize(), nil
}
