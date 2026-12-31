package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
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

const (
	dumpArchivePart = "dispatch.pgdump"
	dumpSourcePart  = "restore-source.sql"
)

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
		return fmt.Errorf("the database holds a value in %s, which this dump would not mask: loadgen dump takes a database that dispatch-seed seeded or, with -of-copy, a copy whose scrub emptied these columns, never production's", strings.Join(held, ", "))
	}
	return nil
}

func checkSeedToDump(ctx context.Context, tx pgx.Tx) error {
	src, restored, err := readRestoreSource(ctx, tx)
	if err != nil {
		return err
	}
	if restored && src.Kind == copySourceDump {
		return errors.New("a restore loaded this database from a dump of production (" + restoreSourceSchema + ".source), and without -of-copy the dump would call it a seed: scrub it with loadgen copy -scrub-only, and dump it with -of-copy")
	}
	return nil
}

// checkCopyToDump wants the title check's row beside the finished scrub: a scrubbed copy without one
// can still hold production's session titles.
func checkCopyToDump(ctx context.Context, tx pgx.Tx) (copySource, dumpCopy, error) {
	refuse := func(err error) (copySource, dumpCopy, error) { return copySource{}, dumpCopy{}, err }
	src, restored, err := readRestoreSource(ctx, tx)
	switch {
	case err != nil:
		return refuse(err)
	case !restored:
		return refuse(errors.New("no restore recorded its source in this database (" + restoreSourceSchema + ".source), so -of-copy does not take it: restore a dump of production with loadgen restore, scrub it with loadgen copy -scrub-only, and dump that database"))
	case src.Kind != copySourceDump:
		return refuse(fmt.Errorf("the source of this database is of kind %s, and -of-copy takes only a copy of a dump of production: dump a seeded database without -of-copy", src.Kind))
	}
	id, held, err := readDumpCopy(ctx, tx)
	if err != nil {
		return refuse(err)
	}
	var scrubbed, multiplied bool
	var title []byte
	if err := tx.QueryRow(ctx, `select
		coalesce(bool_or(step = $1 and table_name = '' and replica = 0), false),
		coalesce(bool_or(step = any($2) or step = $3 and (record ->> 'multiple')::int > 0), false),
		(select record from public.loadtest_copy_progress where step = $4 and table_name = '' and replica = 0)
		from public.loadtest_copy_progress`, copyStepScrubStatistics, []string{copyStepShift, copyStepReplicate}, copyStepCensus, copyStepTitleCheck).Scan(&scrubbed, &multiplied, &title); err != nil {
		return refuse(fmt.Errorf("read the progress of copy %s: %w", id, err))
	}
	var check copyTitleCheckResult
	if title != nil {
		if err := json.Unmarshal(title, &check); err != nil {
			return refuse(fmt.Errorf("decode the title check's record of copy %s: %w", id, err))
		}
	}
	switch {
	case multiplied:
		return refuse(fmt.Errorf("copy %s already has its multiple, and a dump takes a copy before that: restore the dump of production afresh, scrub it with loadgen copy -scrub-only, and dump that database", id))
	case !scrubbed:
		return refuse(fmt.Errorf("the scrub of copy %s is not finished: run loadgen copy -scrub-only -copy-id %s until it ends, then dump the database again", id, id))
	}
	if title == nil {
		return refuse(fmt.Errorf("the title check of copy %s is not recorded, so the database can still hold production's session titles, session group names and token names, which its dump would carry: end the scrub with a build whose loadgen copy -scrub-only replaces them and records the title check, then dump the database again", id))
	}
	if titles := unacceptedTitles(check); len(titles) > 0 {
		return refuse(fmt.Errorf("the title check of copy %s found production's titles in %s, and nobody accepted them: repair the scrub of these columns, restore the dump of production afresh and scrub it again, then dump that database", id, strings.Join(titles, ", ")))
	}
	if empty := held.emptyFields(); len(empty) > 0 {
		return refuse(fmt.Errorf("the records of copy %s lack %s, so a restore of its dump could not tell which rules scrubbed it or how to go on with it: restore the dump of production afresh, scrub it with loadgen copy -scrub-only, and dump that database", id, strings.Join(empty, ", ")))
	}
	return src, held, nil
}

func unacceptedTitles(check copyTitleCheckResult) []string {
	var held []string
	for _, h := range check.Held {
		if !slices.ContainsFunc(check.Accepted, func(a copyTitleHeld) bool { return a.Column == h.Column }) {
			held = append(held, h.Column)
		}
	}
	return held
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

type dumpOptions struct {
	Dir       string
	Snapshot  time.Time
	OfCopy    bool
	OutputDir string
}

func writeDump(ctx context.Context, dsn string, opts dumpOptions, logger *log.Logger) error {
	started := time.Now().UTC()
	if err := makeDumpDir(opts.Dir); err != nil {
		return err
	}
	source, err := newRestoreTarget(dsn)
	if err != nil {
		return err
	}
	source.env = append(source.env, "PGAPPNAME=loadgen dump")
	source.outputDir = opts.OutputDir
	conn, err := pgx.Connect(ctx, dsnWithSetting(dsn, copySessionSetting))
	if err != nil {
		return fmt.Errorf("connect to the database: %w", err)
	}
	defer func() { _ = conn.Close(context.WithoutCancel(ctx)) }()
	tx, err := conn.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return fmt.Errorf("begin the dump's transaction: %w", err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	snapshot := opts.Snapshot
	from := dumpSource{Instance: net.JoinHostPort(conn.Config().Host, strconv.Itoa(int(conn.Config().Port))), Seed: !opts.OfCopy}
	release := dumpRelease{Image: "none: a seeded database"}
	if opts.OfCopy {
		src, held, err := checkCopyToDump(ctx, tx)
		if err != nil {
			return err
		}
		if err := held.checkTimes(started); err != nil {
			return err
		}
		snapshot, from.Copy, release.Image = src.SnapshotTime, &held, "none: a scrubbed copy"
	} else if err := checkSeedToDump(ctx, tx); err != nil {
		return err
	}
	if err := checkDumpMasksEveryValue(ctx, tx); err != nil {
		return err
	}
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
		if err := source.run(ctx, logger, "pg_dump", append(args, "--no-owner", "--no-privileges", "--snapshot="+exported, "--file="+filepath.Join(opts.Dir, part))...); err != nil {
			return err
		}
		logger.Printf("wrote part %s", part)
		return nil
	}
	if opts.OfCopy {
		exclude = append(exclude, "--exclude-table-data="+restoreSourceSchema+".source")
	}
	if err := pgDump(dumpArchivePart, append(exclude, "--format=custom", "--compress=zstd:1")...); err != nil {
		return err
	}
	for _, section := range []string{"pre-data", "post-data"} {
		if err := pgDump("masked-"+section+".sql", append(include, "--schema-only", "--section="+section)...); err != nil {
			return err
		}
	}
	load := []dumpLoadStep{{Part: "masked-pre-data.sql"}, {Part: dumpArchivePart, Section: "pre-data"}, {Part: dumpArchivePart, Section: "data"}}
	if opts.OfCopy {
		if err := writeDumpSource(ctx, tx, opts.Dir); err != nil {
			return err
		}
		logger.Printf("wrote part %s", dumpSourcePart)
		load = append(load, dumpLoadStep{Part: dumpSourcePart})
	}
	if err := os.Mkdir(filepath.Join(opts.Dir, "masked-rows"), 0o755); err != nil {
		return err
	}
	for _, table := range maskedDumpTables() {
		step, err := writeMaskedDumpRows(ctx, tx, opts.Dir, table)
		if err != nil {
			return err
		}
		logger.Printf("wrote part %s", step.Part)
		load = append(load, step)
	}
	load = append(load, dumpLoadStep{Part: "masked-post-data.sql"}, dumpLoadStep{Part: dumpArchivePart, Section: "post-data"})
	if err := writeDumpManifest(opts.Dir, snapshot, started, from, release, load); err != nil {
		return err
	}
	logger.Printf("wrote the dump of the snapshot at %s into %s", snapshot.UTC().Format(time.RFC3339Nano), opts.Dir)
	return nil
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

// writeDumpSource writes the record of the copy's source without the column projects beside it, which
// names every project of production's dump, those too that the scrub renamed everywhere else.
func writeDumpSource(ctx context.Context, tx pgx.Tx, dir string) error {
	f, err := os.Create(filepath.Join(dir, dumpSourcePart))
	if err != nil {
		return err
	}
	const table = restoreSourceSchema + ".source (record)"
	_, err = f.WriteString("copy " + table + " from stdin;\n")
	if err == nil {
		_, err = tx.Conn().PgConn().CopyTo(ctx, f, "copy "+table+" to stdout")
	}
	if err == nil {
		_, err = f.WriteString("\\.\n")
	}
	if err := errors.Join(err, f.Close()); err != nil {
		return fmt.Errorf("write the record of the copy's source: %w", err)
	}
	return nil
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
	flags := newCommandFlagSet("dump", "[-of-copy] -dsn-file <file> -out <dir>",
		`Writes a dump of a database that dispatch-seed seeded or, with -of-copy, of a scrubbed copy of
production's, never of production's own, in the form loadgen restore loads: dispatch.pgdump, the
masked tables' structure and rows apart, and manifest.json, which it writes last. Every part is of
one snapshot of the database, whose time the manifest gives as its snapshot_time, and the
manifest's source names the server and the database, and says that it is a seed (source.seed), so
that the restore records the copy's source as one.

With -of-copy it dumps a copy that loadgen copy -scrub-only scrubbed, so that each database restored
from the dump is only multiplied. The dump holds the whole database, with the source that the first
restore recorded and the copy's progress. It leaves out the column projects beside that source, which
names every project of production's dump, private ones too; the restore of this dump writes it anew
from the scrubbed projects. The manifest names the copy (source.copy): its id, the
digests of the rules, the seed and the private projects of its scrub, its image_migrated,
write_display_trees and file_search, and when its scrub and its title check ended. Its snapshot_time
is that of the dump of production the copy was restored from, not the time of this dump. Before it
writes a part, it refuses a database that no restore loaded from a dump of production, one whose
scrub is not finished, one that has its multiple already, one whose title check is not recorded or
found titles nobody accepted, since until that check the database can still hold production's
session titles, group names and token names, and one whose records lack a value that source.copy
names.

Without -of-copy it refuses a database that a restore loaded from a dump of production. With and
without it, it masks each column the restore wants masked in every dump, and refuses a directory
that holds anything, a login from which row security would hide rows, and a database that holds a
value in another column the masking decision masks (passkey_links, push_subscriptions and
push_deliveries), naming the column. What pg_dump prints goes into a file beside -dsn-file that only
its owner may read, and the log names the file.`)
	ofCopy := flags.Bool("of-copy", false, "dump a copy that loadgen copy -scrub-only scrubbed and whose multiply has not begun, in place of a seeded database")
	dsnFile := flags.String("dsn-file", "", "file holding the DSN of the database to dump (required)")
	out := flags.String("out", "", "the directory the dump is written into, made if absent; it must hold nothing (required)")
	if err := parseCommandFlags(flags, args); err != nil {
		return err
	}
	switch {
	case flags.NArg() > 0:
		return fmt.Errorf("unexpected argument %q", flags.Arg(0))
	case *dsnFile == "":
		return errors.New("-dsn-file is required: the file holding the DSN of the database to dump")
	case *out == "":
		return errors.New("-out is required: the directory the dump is written into")
	}
	dsn, err := readDSNFile(*dsnFile)
	if err != nil {
		return err
	}
	snapshot := time.Now().UTC().Truncate(time.Second)
	return writeDump(context.Background(), dsn, dumpOptions{Dir: *out, Snapshot: snapshot, OfCopy: *ofCopy, OutputDir: filepath.Dir(*dsnFile)}, newLogger("dump"))
}
