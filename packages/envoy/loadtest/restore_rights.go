package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"regexp"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/pgmigrate"
)

const rightsOnlyFlag = "rights-only"

const equalRequestRolesSQL = `do $$
begin
  if to_regprocedure('public.dispatch_equal_request_roles()') is not null then
    perform public.dispatch_equal_request_roles();
  end if;
end
$$`

var (
	rightsText      = regexp.MustCompile(`(?i)\b(grant|revoke)\b`)
	rightsStatement = regexp.MustCompile(`(?is)^(grant|revoke|alter\s+default\s+privileges)\b`)
	rightsBlock     = regexp.MustCompile(`(?is)^do\b`)
	moreThanRights  = regexp.MustCompile(`(?i)\b(alter|create|drop|insert|delete\s+from|truncate|execute\s+(format|pg_catalog|')|perform|raise)\b`)

	rightsOfNothing = map[string]bool{"3F000": true, "42P01": true, "42703": true, "42704": true, "42883": true}
)

type restoredRights struct {
	Files        int   `json:"files"`
	Statements   int   `json:"statements"`
	Gone         int   `json:"gone"`
	UnknownFiles []int `json:"unknown_files,omitempty"`
}

type rightsOfFile struct {
	version    int
	name       string
	statements []string
}

func rightsOfMigrations(migrations []pgmigrate.Migration, applied []int) (files []rightsOfFile, unknown []int) {
	held := make(map[int]pgmigrate.Migration, len(migrations))
	for _, m := range migrations {
		held[m.Version] = m
	}
	for _, version := range applied {
		m, ok := held[version]
		if !ok {
			unknown = append(unknown, version)
			continue
		}
		if !rightsText.MatchString(m.SQL) {
			continue
		}
		file := rightsOfFile{version: version, name: m.Name}
		for _, statement := range pgmigrate.Statements(m.SQL) {
			if rightsStatement.MatchString(statement) ||
				rightsBlock.MatchString(statement) && rightsText.MatchString(statement) && !moreThanRights.MatchString(statement) {
				file.statements = append(file.statements, statement)
			}
		}
		if len(file.statements) > 0 {
			files = append(files, file)
		}
	}
	return files, unknown
}

func restoreRights(ctx context.Context, conn *pgx.Conn, logger *log.Logger) (*restoredRights, error) {
	started := time.Now()
	var migrated bool
	if err := conn.QueryRow(ctx, `select to_regclass('public.schema_migrations') is not null`).Scan(&migrated); err != nil {
		return nil, fmt.Errorf("give back the rights: read the applied migrations: %w", err)
	}
	if !migrated {
		logger.Print("gave back no rights: the database holds no list of applied migrations")
		return &restoredRights{}, nil
	}
	rows, err := conn.Query(ctx, `select version::bigint from public.schema_migrations order by version`)
	if err != nil {
		return nil, fmt.Errorf("give back the rights: read the applied migrations: %w", err)
	}
	applied, err := pgx.CollectRows(rows, pgx.RowTo[int])
	if err != nil {
		return nil, fmt.Errorf("give back the rights: read the applied migrations: %w", err)
	}
	migrations, err := store.EmbeddedMigrations()
	if err != nil {
		return nil, fmt.Errorf("give back the rights: %w", err)
	}
	files, unknown := rightsOfMigrations(migrations, applied)
	out := &restoredRights{Files: len(files), UnknownFiles: unknown}
	if err := pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
		for _, file := range files {
			for _, statement := range file.statements {
				gone, err := runRightsStatement(ctx, tx, statement)
				if err != nil {
					return fmt.Errorf("%s: %w", file.name, err)
				}
				if gone {
					out.Gone++
				} else {
					out.Statements++
				}
			}
		}
		_, err := tx.Exec(ctx, equalRequestRolesSQL, pgx.QueryExecModeSimpleProtocol)
		return err
	}); err != nil {
		return nil, fmt.Errorf("give back the rights: %w", err)
	}
	logger.Printf("gave back the rights of %d applied migrations in %s: %d statements ran, %d name something that is gone, and this program lacks %d applied files",
		out.Files, time.Since(started).Round(time.Millisecond), out.Statements, out.Gone, len(out.UnknownFiles))
	return out, nil
}

func giveBackRights(ctx context.Context, dsn string, logger *log.Logger) (*restoredRights, error) {
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		return nil, fmt.Errorf("give back the rights: connect to the target: %w", err)
	}
	defer func() { _ = conn.Close(context.WithoutCancel(ctx)) }()
	_, recorded, err := readRestoreSource(ctx, conn)
	if err != nil {
		return nil, err
	}
	if !recorded {
		return nil, fmt.Errorf("give back the rights: the database holds no %s.source, so loadgen restore did not finish here", restoreSourceSchema)
	}
	rights, err := restoreRights(ctx, conn, logger)
	if err != nil {
		return nil, err
	}
	record, err := json.Marshal(rights)
	if err != nil {
		return nil, err
	}
	if _, err := conn.Exec(ctx, `update `+restoreSourceSchema+`.source set record = jsonb_set(record, '{rights}', $1)`, record); err != nil {
		return nil, fmt.Errorf("record the rights: %w", err)
	}
	var copied bool
	if err := conn.QueryRow(ctx, `select to_regclass('public.loadtest_copy_progress') is not null`).Scan(&copied); err != nil {
		return nil, fmt.Errorf("record the rights: %w", err)
	}
	if copied {
		if _, err := conn.Exec(ctx, `update public.loadtest_copy_progress set record = jsonb_set(record, '{source,rights}', $1)
			where step = $2 and table_name = '' and replica = 0 and record ? 'source'`, record, copyStepCensus); err != nil {
			return nil, fmt.Errorf("record the rights in the copy's census: %w", err)
		}
	}
	return rights, nil
}

func runRightsStatement(ctx context.Context, tx pgx.Tx, statement string) (gone bool, err error) {
	err = pgx.BeginFunc(ctx, tx, func(part pgx.Tx) error {
		_, err := part.Exec(ctx, statement, pgx.QueryExecModeSimpleProtocol)
		return err
	})
	var refused *pgconn.PgError
	if errors.As(err, &refused) && rightsOfNothing[refused.Code] {
		return true, nil
	}
	return false, err
}
