// Package coldstart prepares the seeded databases used by the two-build cold-start tests.
package coldstart

import (
	"context"
	"fmt"
	"net/url"
	"os/exec"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/kepttriggers"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

func TemplateName(dropped bool) string {
	if dropped {
		return "dispatch_cold_start_dropped"
	}
	return "dispatch_cold_start_kept"
}

// Seed fills an empty database after selecting the schema the case will start on.
func Seed(ctx context.Context, database *store.Store, seedBinary string, dropped bool) error {
	if dropped {
		if _, err := database.Pool.Exec(ctx, kepttriggers.DropSQL); err != nil {
			return fmt.Errorf("drop the cold-start triggers: %w", err)
		}
	}
	cmd := exec.CommandContext(ctx, seedBinary, "--no-migrate", "--scale", "0.0002", "--database-url", database.Pool.Config().ConnString())
	if output, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("seed the cold start: %w\n%s", err, output)
	}
	return nil
}

// BuildTemplates copies the migrated template on the snapshot builder's private PostgreSQL server.
func BuildTemplates(ctx context.Context, socket, migrated, seedBinary string) error {
	server := url.URL{
		Scheme:   "postgres",
		User:     url.User("postgres"),
		RawQuery: url.Values{"host": {socket}, "sslmode": {"disable"}}.Encode(),
	}
	admin, err := pgx.Connect(ctx, testdb.DatabaseURL(server, "postgres"))
	if err != nil {
		return fmt.Errorf("open the snapshot server: %w", err)
	}
	defer admin.Close(context.Background())

	for _, dropped := range []bool{false, true} {
		name := TemplateName(dropped)
		identifier := pgx.Identifier{name}.Sanitize()
		if _, err := admin.Exec(ctx, "create database "+identifier+" template "+pgx.Identifier{migrated}.Sanitize()+" strategy file_copy"); err != nil {
			return fmt.Errorf("copy the migrated template to %s: %w", name, err)
		}
		if _, err := admin.Exec(ctx, testdb.WithoutJIT(name)); err != nil {
			return fmt.Errorf("turn JIT off in %s: %w", name, err)
		}
		if err := seedTemplate(ctx, testdb.DatabaseURL(server, name), seedBinary, dropped); err != nil {
			return fmt.Errorf("prepare %s: %w", name, err)
		}
		if _, err := admin.Exec(ctx, "alter database "+identifier+" allow_connections false"); err != nil {
			return fmt.Errorf("close the template %s to connections: %w", name, err)
		}
	}
	return nil
}

func seedTemplate(ctx context.Context, dsn, seedBinary string, dropped bool) error {
	database, err := store.Open(ctx, dsn)
	if err != nil {
		return err
	}
	defer database.Pool.Close()

	// The seed's first keyword cursor is part of the archive. Future cursors use the schema's default.
	var originalDefault string
	if err := database.Pool.QueryRow(ctx, `
		select pg_get_expr(d.adbin, d.adrelid)
		  from pg_attrdef d
		  join pg_attribute a on a.attrelid = d.adrelid and a.attnum = d.adnum
		 where d.adrelid = 'public.search_text_versions_fill'::regclass and a.attname = 'token'
	`).Scan(&originalDefault); err != nil {
		return fmt.Errorf("read the keyword cursor's default: %w", err)
	}
	const tokenDefault = `alter table public.search_text_versions_fill alter column token set default `
	if _, err := database.Pool.Exec(ctx, tokenDefault+`'00000000-0000-4000-8000-000000000001'::uuid`); err != nil {
		return fmt.Errorf("fix the seeded keyword cursor token: %w", err)
	}
	if err := Seed(ctx, database, seedBinary, dropped); err != nil {
		return err
	}
	if _, err := database.Pool.Exec(ctx, tokenDefault+originalDefault); err != nil {
		return fmt.Errorf("restore the keyword cursor's default: %w", err)
	}
	return nil
}
