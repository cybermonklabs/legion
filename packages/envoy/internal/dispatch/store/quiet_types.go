package store

import (
	"context"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"
)

// quietTypeMigrations are the migrations that write block types, from the first that
// legion-envoy-v59.3.0 has not run. A running server reads the types again when a change of one is
// announced, and closes every open document where what it serves has changed: whoever types there
// loses the cursor, and the next keys act on the page. Any one announcement makes it read what all
// of them wrote. A server of this build reads the types when it starts, so it needs none.
var quietTypeMigrations = []int{20261225031719, 20261225031906, 20261225092945, 20261228103847, 20261228105606, 20261229064000, 20261231080953, 20261231181133, 20270101061452}

// quietly runs a migration's text so that its changes of the block types are not announced. The
// silent function and the return of the announcing one stand in the migration's own transaction:
// no other session sees the silent one, and a run that ends in the middle leaves none.
func quietly(ctx context.Context, tx pgx.Tx, version int, run func() error) error {
	if !slices.Contains(quietTypeMigrations, version) {
		return run()
	}
	var announcing string
	if err := tx.QueryRow(ctx, `select pg_get_functiondef('block_schema_changed()'::regprocedure)`, pgx.QueryExecModeExec).Scan(&announcing); err != nil {
		return fmt.Errorf("read the function that announces a changed block type: %w", err)
	}
	if _, err := tx.Exec(ctx, `create or replace function block_schema_changed() returns trigger language plpgsql as $$ begin return null; end $$`, pgx.QueryExecModeExec); err != nil {
		return fmt.Errorf("silence the function that announces a changed block type: %w", err)
	}
	if err := run(); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, announcing, pgx.QueryExecModeExec); err != nil {
		return fmt.Errorf("put back the function that announces a changed block type: %w", err)
	}
	return nil
}
