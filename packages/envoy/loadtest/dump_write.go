package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

const dumpArchivePart = "dispatch.pgdump"

var dumpMasks = map[string]string{
	"agent_read_tokens.token_hash":     `sha256(convert_to('dispatch-copy:' || id::text, 'UTF8'))`,
	"agent_tokens.token_hash":          `sha256(convert_to('dispatch-copy:' || id::text, 'UTF8'))`,
	"github_connections.access_token":  `case when state = 'connected' then 'gh1:dispatch-copy' end`,
	"github_connections.refresh_token": `case when state = 'connected' and refresh_expires_at is not null then 'gh1:dispatch-copy' end`,
	"people.refresh_token":             `case when confirmed_at is null then null else 'dispatch-copy' end`,
}

func maskedDumpTables() []string {
	var tables []string
	for _, column := range restoreMaskedColumns {
		table, _, _ := strings.Cut(column, ".")
		if !slices.Contains(tables, table) {
			tables = append(tables, table)
		}
	}
	return tables
}

type dumpQuerier interface {
	Query(context.Context, string, ...any) (pgx.Rows, error)
}

func maskedDumpSelect(ctx context.Context, q dumpQuerier, table string) (columns []string, sql string, err error) {
	rows, err := q.Query(ctx, `select column_name::text from information_schema.columns
		where table_schema = 'public' and table_name = $1 order by ordinal_position`, table)
	if err != nil {
		return nil, "", fmt.Errorf("read the columns of %s: %w", table, err)
	}
	if columns, err = pgx.CollectRows(rows, pgx.RowTo[string]); err != nil {
		return nil, "", fmt.Errorf("read the columns of %s: %w", table, err)
	}
	exprs := make([]string, len(columns))
	for i, column := range columns {
		exprs[i] = pgx.Identifier{column}.Sanitize()
		if mask, ok := dumpMasks[table+"."+column]; ok {
			exprs[i] = mask + " as " + exprs[i]
		}
	}
	return columns, "select " + strings.Join(exprs, ", ") + " from " + pgx.Identifier{"public", table}.Sanitize(), nil
}

func checkDumpMasksEveryValue(ctx context.Context, tx pgx.Tx) error {
	columns := slices.Clone(restoreMaskedColumns)
	for _, table := range sortedKeys(restoreTableMaskedColumns) {
		columns = append(columns, restoreTableMaskedColumns[table]...)
	}
	var held []string
	for _, column := range columns {
		if _, masked := dumpMasks[column]; masked {
			continue
		}
		table, name, _ := strings.Cut(column, ".")
		var inSchema, holds bool
		if err := tx.QueryRow(ctx, `select exists (select from pg_attribute
			where attrelid = to_regclass($1) and attname = $2 and not attisdropped)`, "public."+table, name).Scan(&inSchema); err != nil {
			return fmt.Errorf("read the column %s: %w", column, err)
		}
		if !inSchema {
			continue
		}
		if err := tx.QueryRow(ctx, fmt.Sprintf(`select exists (select from %s where %s is not null)`,
			pgx.Identifier{"public", table}.Sanitize(), pgx.Identifier{name}.Sanitize())).Scan(&holds); err != nil {
			return fmt.Errorf("read %s: %w", column, err)
		}
		if holds {
			held = append(held, column)
		}
	}
	if len(held) > 0 {
		return fmt.Errorf("the database holds a value in %s, which this dump would not mask: it dumps a database that dispatch-seed seeded, never production's", strings.Join(held, ", "))
	}
	return nil
}

func makeDumpDir(dir string) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	if len(entries) > 0 {
		return fmt.Errorf("-out %s is not empty (it holds %s): a dump takes a directory of its own", dir, entries[0].Name())
	}
	return nil
}

func writeDump(ctx context.Context, dsn, dir string, snapshot time.Time, logger *log.Logger) error {
	started := time.Now().UTC()
	if err := makeDumpDir(dir); err != nil {
		return err
	}
	source, err := newRestoreTarget(dsn)
	if err != nil {
		return err
	}
	source.env = append(source.env, "PGAPPNAME=loadgen dump")
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		return fmt.Errorf("connect to the database: %w", err)
	}
	defer func() { _ = conn.Close(context.WithoutCancel(ctx)) }()
	tx, err := conn.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return fmt.Errorf("begin the dump's transaction: %w", err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if err := checkDumpMasksEveryValue(ctx, tx); err != nil {
		return err
	}
	from := dumpSource{Instance: net.JoinHostPort(conn.Config().Host, strconv.Itoa(int(conn.Config().Port)))}
	release := dumpRelease{Image: "none: a seeded database"}
	var exported string
	if err := tx.QueryRow(ctx, `select pg_export_snapshot(), current_database(), current_setting('server_version'),
		(select max(version)::text from public.schema_migrations)`).Scan(&exported, &from.Database, &from.ServerVersion, &release.LastMigration); err != nil {
		return fmt.Errorf("export the dump's snapshot: %w", err)
	}

	var exclude, include []string
	for _, table := range maskedDumpTables() {
		exclude = append(exclude, "--exclude-table=public."+table)
		include = append(include, "--table=public."+table)
	}
	pgDump := func(part string, args ...string) error {
		if err := source.run(ctx, logger, "pg_dump", append(args, "--no-owner", "--no-privileges", "--snapshot="+exported, "--file="+filepath.Join(dir, part))...); err != nil {
			return err
		}
		logger.Printf("wrote part %s", part)
		return nil
	}
	if err := pgDump(dumpArchivePart, append(exclude, "--format=custom")...); err != nil {
		return err
	}
	for _, section := range []string{"pre-data", "post-data"} {
		if err := pgDump("masked-"+section+".sql", append(include, "--schema-only", "--section="+section)...); err != nil {
			return err
		}
	}
	load := []dumpLoadStep{{Part: "masked-pre-data.sql"}, {Part: dumpArchivePart, Section: "pre-data"}, {Part: dumpArchivePart, Section: "data"}}
	if err := os.Mkdir(filepath.Join(dir, "masked-rows"), 0o755); err != nil {
		return err
	}
	for _, table := range maskedDumpTables() {
		step, err := writeMaskedDumpRows(ctx, tx, dir, table)
		if err != nil {
			return err
		}
		logger.Printf("wrote part %s", step.Part)
		load = append(load, step)
	}
	load = append(load, dumpLoadStep{Part: "masked-post-data.sql"}, dumpLoadStep{Part: dumpArchivePart, Section: "post-data"})
	return writeDumpManifest(dir, snapshot, started, from, release, load)
}

func writeMaskedDumpRows(ctx context.Context, tx pgx.Tx, dir, table string) (dumpLoadStep, error) {
	columns, sql, err := maskedDumpSelect(ctx, tx, table)
	if err != nil {
		return dumpLoadStep{}, err
	}
	step := dumpLoadStep{Part: "masked-rows/" + table + ".copy", Table: table, Columns: columns}
	f, err := os.Create(filepath.Join(dir, filepath.FromSlash(step.Part)))
	if err != nil {
		return dumpLoadStep{}, err
	}
	_, err = tx.Conn().PgConn().CopyTo(ctx, f, "copy ("+sql+") to stdout")
	if err := errors.Join(err, f.Close()); err != nil {
		return dumpLoadStep{}, fmt.Errorf("write the masked rows of %s: %w", table, err)
	}
	return step, nil
}

func sumDumpPart(dir, name string) (string, int64, error) {
	f, err := os.Open(filepath.Join(dir, filepath.FromSlash(name)))
	if err != nil {
		return "", 0, fmt.Errorf("part %s: %w", name, err)
	}
	defer func() { _ = f.Close() }()
	h := sha256.New()
	n, err := io.Copy(h, f)
	if err != nil {
		return "", 0, fmt.Errorf("part %s: %w", name, err)
	}
	return hex.EncodeToString(h.Sum(nil)), n, nil
}

func writeDumpManifest(dir string, snapshot, started time.Time, source dumpSource, release dumpRelease, load []dumpLoadStep) error {
	m := dumpManifest{
		Format: new(restoreFormat), SnapshotTime: snapshot.UTC().Format(time.RFC3339Nano), StartedAt: started.UTC().Format(time.RFC3339Nano),
		Source: source, Release: release, MaskedColumns: restoreMaskedColumns, Load: load, parts: map[string]bool{},
	}
	for _, step := range load {
		if m.parts[step.Part] {
			continue
		}
		m.parts[step.Part] = true
		sum, n, err := sumDumpPart(dir, step.Part)
		if err != nil {
			return err
		}
		m.Parts = append(m.Parts, dumpPart{Name: step.Part, SHA256: sum, Bytes: &n})
	}
	m.FinishedAt = time.Now().UTC().Format(time.RFC3339Nano)
	return writeIndentedJSON(filepath.Join(dir, restoreManifestFile), m)
}

func runDump(args []string) error {
	flags := newCommandFlagSet("dump", "-dsn-file <file> -out <dir>",
		`Writes a dump of a database that dispatch-seed seeded, never production's, in the form loadgen
restore loads: dispatch.pgdump, the masked tables' structure and rows apart, and manifest.json,
which it writes last. Every part is of one snapshot of the database, whose time the manifest gives
as its snapshot_time, the manifest's source names the server and the database, and its release.image
says that the database was seeded. The restore records the copy's source as a dump.

It masks each column the restore wants masked in every dump. It refuses a directory that holds
anything, and a database that holds a value in another column the masking decision masks
(passkey_links, push_subscriptions and push_deliveries), naming the column.`)
	dsnFile := flags.String("dsn-file", "", "file holding the seeded database's DSN (required)")
	out := flags.String("out", "", "the directory the dump is written into, made if absent; it must hold nothing (required)")
	if err := parseCommandFlags(flags, args); err != nil {
		return err
	}
	switch {
	case flags.NArg() > 0:
		return fmt.Errorf("unexpected argument %q", flags.Arg(0))
	case *dsnFile == "":
		return errors.New("-dsn-file is required: the file holding the seeded database's DSN")
	case *out == "":
		return errors.New("-out is required: the directory the dump is written into")
	}
	raw, err := os.ReadFile(*dsnFile)
	if err != nil {
		return fmt.Errorf("read -dsn-file: %w", err)
	}
	dsn := strings.TrimSpace(string(raw))
	if dsn == "" {
		return fmt.Errorf("-dsn-file %s is empty", *dsnFile)
	}
	logger := newLogger("dump")
	snapshot := time.Now().UTC().Truncate(time.Second)
	if err := writeDump(context.Background(), dsn, *out, snapshot, logger); err != nil {
		return err
	}
	logger.Printf("wrote the dump of the snapshot at %s into %s", snapshot.Format(time.RFC3339), *out)
	return nil
}
