package legionsession

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/sjawhar/envoy/pgdsn"
)

// OpenReader opens the harness log's dedicated provenance connection pool.
// The caller closes it after its handlers have drained. No file means no reader.
func OpenReader(ctx context.Context, file string) (*pgxpool.Pool, error) {
	const source = "harness reader connection string"
	if file == "" {
		return nil, nil
	}
	raw, err := os.ReadFile(file)
	if err != nil {
		return nil, fmt.Errorf("read the %s: %w", source, err)
	}
	dsn := strings.TrimSpace(string(raw))
	if dsn == "" {
		return nil, errors.New("the harness reader connection string file is empty")
	}
	if err := pgdsn.Refusal(source, dsn); err != nil {
		return nil, err
	}
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		return nil, pgdsn.ConnectError(source, dsn, err)
	}
	cfg.MinConns, cfg.MinIdleConns, cfg.MaxConns = 0, 0, 2
	pgdsn.SetRuntimeParam(cfg.ConnConfig.RuntimeParams, "application_name", "dispatch-harness-reader")
	pgdsn.SetRuntimeParam(cfg.ConnConfig.RuntimeParams, "default_transaction_read_only", "on")
	pgdsn.SetRuntimeParam(cfg.ConnConfig.RuntimeParams, "search_path", "pg_catalog, public")
	ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	reader, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, pgdsn.ConnectError(source, dsn, err)
	}
	// Membership is not enough: the login may also hold writer privileges or
	// access to the stored MCP headers.
	var allowed bool
	err = reader.QueryRow(ctx, `select pg_has_role(current_user, 'agentsession_reader', 'USAGE')
		and not pg_has_role(current_user, 'agentsession_driver', 'MEMBER')
		and not pg_has_role(current_user, 'agentsession_gateway', 'MEMBER')
		and not pg_has_role(current_user, 'agentsession_executor', 'MEMBER')
		and not has_any_column_privilege(current_user, 'public.session_mcp_servers', 'SELECT')
		and not has_any_column_privilege(current_user, 'public.sessions', 'INSERT,UPDATE')
		and not has_any_column_privilege(current_user, 'public.events', 'INSERT,UPDATE')
		and not has_table_privilege(current_user, 'public.sessions', 'DELETE,TRUNCATE')
		and not has_table_privilege(current_user, 'public.events', 'DELETE,TRUNCATE')`).Scan(&allowed)
	if err == nil && allowed {
		// Check the provenance lookup's schema and grants without reading a log event.
		_, err = reader.Exec(ctx, `select s.id, s.parent_id, s.owner, s.create_key, s.workspace, s.creation_attempt,
			s.root_id, s.fork_session, s.one_turn, s.lease_epoch, e.session_id, e.call_id, e.kind, e.epoch
			from public.sessions s, public.events e limit 0`)
	}
	if err != nil {
		reader.Close()
		return nil, fmt.Errorf("check harness reader schema and grants: %w", pgdsn.ConnectError(source, dsn, err))
	}
	if !allowed {
		reader.Close()
		return nil, errors.New("the connection string must name a least-privilege harness reader")
	}
	return reader, nil
}
