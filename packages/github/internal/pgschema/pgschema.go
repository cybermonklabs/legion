// Package pgschema applies a component's migrations to the Postgres schema the component owns. Each
// component of the module (the facts store, the gateway) owns one schema of one database and applies
// its own files at boot, so no component's release waits on another's, and replicas that boot at once
// apply each file once.
package pgschema

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// migration is one file NNNN_name.up.sql: its version NNNN and its name, the file's name without
// .up.sql, which the schema's schema_migrations table records with the version.
type migration struct {
	version int
	name    string
	sql     string
}

var (
	schemaShape = regexp.MustCompile(`^[a-z_][a-z0-9_]*$`)
	fileShape   = regexp.MustCompile(`^([0-9]+)_[a-z0-9_]+\.up\.sql$`)
)

// Apply creates schema if it is missing and applies, in version order, each file of migrations its
// schema_migrations table does not hold. Each file runs in a transaction of its own that first takes
// a transaction-level advisory lock on the schema, so concurrent boots serialize file by file and a
// boot that waited finds the file applied.
//
// It refuses, before it touches the database, a set of files whose versions do not run 1, 2, 3 and
// on, two files of one version and a .sql file not named NNNN_name.up.sql; and, applying nothing
// further, a version the schema holds under another name. Versions the schema holds past the last
// file are a newer release's, beside which this one runs.
func Apply(ctx context.Context, pool *pgxpool.Pool, schema string, migrations fs.FS) error {
	if !schemaShape.MatchString(schema) || strings.HasPrefix(schema, "pg_") {
		return fmt.Errorf("pgschema: %q is no schema name of lowercase letters, digits and underscores outside pg_", schema)
	}
	files, err := read(migrations)
	if err != nil {
		return fmt.Errorf("pgschema %s: %w", schema, err)
	}
	for _, file := range files {
		if err := apply(ctx, pool, schema, file); err != nil {
			return fmt.Errorf("pgschema %s: %s: %w", schema, file.name, err)
		}
	}
	return nil
}

func read(migrations fs.FS) ([]migration, error) {
	var files []migration
	err := fs.WalkDir(migrations, ".", func(name string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() || path.Ext(name) != ".sql" {
			return err
		}
		base := path.Base(name)
		match := fileShape.FindStringSubmatch(base)
		if match == nil {
			return fmt.Errorf("%s is not named NNNN_name.up.sql", name)
		}
		version, err := strconv.Atoi(match[1])
		if err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
		text, err := fs.ReadFile(migrations, name)
		if err != nil {
			return err
		}
		files = append(files, migration{version: version, name: strings.TrimSuffix(base, ".up.sql"), sql: string(text)})
		return nil
	})
	if err != nil {
		return nil, err
	}
	if len(files) == 0 {
		return nil, errors.New("no migration file")
	}
	slices.SortFunc(files, func(a, b migration) int { return a.version - b.version })
	for i, file := range files {
		if file.version != i+1 {
			return nil, fmt.Errorf("%s has version %d where version %d belongs: versions run 1, 2, 3 and on, once each", file.name, file.version, i+1)
		}
	}
	return files, nil
}

func apply(ctx context.Context, pool *pgxpool.Pool, schema string, file migration) error {
	return pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		quoted := pgx.Identifier{schema}.Sanitize()
		if _, err := tx.Exec(ctx, "select pg_advisory_xact_lock(hashtextextended($1, 0))", schema+".schema_migrations"); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, "create schema if not exists "+quoted); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, "create table if not exists "+quoted+".schema_migrations (version int primary key, name text not null, applied_at timestamptz not null)"); err != nil {
			return err
		}
		var held string
		err := tx.QueryRow(ctx, "select name from "+quoted+".schema_migrations where version = $1", file.version).Scan(&held)
		switch {
		case err == nil && held == file.name:
			return nil
		case err == nil:
			return fmt.Errorf("the schema holds version %d as %s", file.version, held)
		case !errors.Is(err, pgx.ErrNoRows):
			return err
		}
		if _, err := tx.Exec(ctx, "select set_config('search_path', $1, true)", quoted); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, file.sql); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, "insert into "+quoted+".schema_migrations (version, name, applied_at) values ($1, $2, now())", file.version, file.name)
		return err
	})
}
