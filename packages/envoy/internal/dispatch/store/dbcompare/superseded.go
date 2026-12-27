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
// It requires each removal to succeed where its object is absent.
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
