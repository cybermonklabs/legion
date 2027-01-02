package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

const (
	openDocsListsDocs     = "docs.txt"
	openDocsListsFallback = "fallback.txt"
	openDocsListsPerRow   = 4
	sharedTokenCredential = `{"person": null, "session": null, "broker": false, "agent": true, "listed": null}`
)

func openDocsReadDocuments(viewerParam string) string {
	return `from artifacts a where ` + liveDocumentSQL("a") + ` and ` + access.DocumentClause("a", viewerParam) + ` and ` + outsideProbeProjects("a.project_key")
}

func openDocsNearSizes(form versions.Form) string {
	return `with newest as (
		select distinct on (v.artifact_id) v.artifact_id, ` + form.DocumentSizeOf("v") + ` as bytes
		from artifact_versions v where ` + form.IsDocument("v") + ` and v.artifact_id in (select a.id ` + openDocsReadDocuments("$3") + `)
		order by v.artifact_id, v.number desc
	), r as (
		select bytes, i from unnest($1::bigint[]) with ordinality u (bytes, i)
	), band as (
		select r.i, r.bytes, (select count(*) from r o where o.bytes between r.bytes * 0.9 - 64 and r.bytes * 1.1 + 64) as sharing from r
	), near as (
		select n.artifact_id, b.sharing, row_number() over (partition by b.i order by abs(n.bytes - b.bytes), n.artifact_id) as k
		from band b join newest n on n.bytes between b.bytes * 0.9 - 64 and b.bytes * 1.1 + 64
	)
	select distinct artifact_id::text from near where k <= $2 * sharing order by 1`
}

var openDocsMentionsOrAsks = `select a.id::text ` + openDocsReadDocuments("$2") + `
	and (exists (select 1 from refs m where m.from_kind = 'artifact' and m.from_id = a.id::text)
	  or exists (select 1 from document_blocks b where b.artifact_id = a.id and b.type = 'ask'))
	order by a.id limit $1`

func openDocsListsRun(args []string) error {
	fs := newCommandFlagSet("open-docs-lists", "(-pg <postgres url> | -pg-file <file>) -multiple <M> [-mix <file>] -out <dir>",
		`Writes the two lists of a copy's documents that loadgen open-docs takes as -docs and -fallback, read
from the copy's database: `+openDocsListsDocs+`, the live documents whose newest version's stored markdown
is within 10% and 64 bytes of a row of the reading, for each row the nearest `+fmt.Sprint(openDocsListsPerRow)+` × M × the rows
within its band (so rows of one size share no short list), whose stored size the drive reads and picks
within max(64 B, 2%); and `+openDocsListsFallback+`, the live documents that hold a mention (refs from the
document) or an ask block, M × the reading's rows of them in order of their id, which take the
documents the size match leaves short. A document is in either only when Dispatch serves it live,
neither deleted nor retired (a restored document is live), and the drive's agent bearer, the
deployment's shared token, reads it: that token reads no private project's document, and the drive
stops at the first size it cannot read. No document of the probe projects is in either, since the
drive edits what it opens. Each is one artifact id a line.`)
	var pg, pgFile string
	var pgGiven argvFlag
	pgGiven.register(fs, "pg", &pg, pgValueRefusal, "direct Postgres URL of the copy's dispatch database, with no password in it (required, or -pg-file)")
	fs.StringVar(&pgFile, "pg-file", "", "file holding the -pg value, so no password reaches the command line")
	multiple := fs.Int("multiple", 0, "the drive's -multiple, a whole number from 1 to 100 (required)")
	mixPath := fs.String("mix", "", "the reading file the drive holds (its -mix); empty: the committed "+openDocsDefaultMixName+", which the binary carries")
	out := fs.String("out", "", "directory to write "+openDocsListsDocs+" and "+openDocsListsFallback+" in (required)")
	if err := parseCommandFlags(fs, args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}
	if err := readCredentials(credentialFile{"-pg", "-pg-file", pgFile, &pg}); err != nil {
		return err
	}
	switch {
	case pg == "":
		return errors.New("-pg or -pg-file is required: the copy's dispatch database")
	case *multiple < 1 || *multiple > 100:
		return fmt.Errorf("-multiple must be a whole number from 1 to 100, not %d", *multiple)
	case *out == "":
		return errors.New("-out is required: the directory to write the two lists in")
	}
	if _, ok := parsePG(pg); !ok {
		return fmt.Errorf("-pg %s is not a Postgres URL", redactPG(pg))
	}
	mixName, mixBytes := openDocsDefaultMixName+" (embedded)", openDocsDefaultMix
	if *mixPath != "" {
		b, err := os.ReadFile(*mixPath)
		if err != nil {
			return fmt.Errorf("read -mix: %w", err)
		}
		mixName, mixBytes = *mixPath, b
	}
	mix, err := openDocsParseMix(mixName, mixBytes)
	if err != nil {
		return err
	}
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, pg)
	if err != nil {
		return fmt.Errorf("connect to %s: %w", redactPG(pg), err)
	}
	defer func() { _ = conn.Close(context.Background()) }()
	sizes := make([]int64, len(mix.Rows))
	for i, row := range mix.Rows {
		sizes[i] = row.Bytes
	}
	var bearer []byte
	if err := conn.QueryRow(ctx, `select `+access.ResolveArgumentSQL("$1"), sharedTokenCredential).Scan(&bearer); err != nil {
		return fmt.Errorf("read which projects the drive's agent bearer sees: %w", err)
	}
	form, err := versionForm(ctx, conn)
	if err != nil {
		return fmt.Errorf("read the copy's version form: %w", err)
	}
	near, err := openDocsListIDs(ctx, conn, openDocsNearSizes(form), sizes, openDocsListsPerRow**multiple, bearer)
	if err != nil {
		return fmt.Errorf("list the copy's documents near the reading's sizes: %w", err)
	}
	fallback, err := openDocsListIDs(ctx, conn, openDocsMentionsOrAsks, len(mix.Rows)**multiple, bearer)
	if err != nil {
		return fmt.Errorf("list the copy's documents that hold a mention or an ask block: %w", err)
	}
	if err := os.MkdirAll(*out, 0o755); err != nil {
		return fmt.Errorf("create -out: %w", err)
	}
	for name, ids := range map[string][]string{openDocsListsDocs: near, openDocsListsFallback: fallback} {
		if err := os.WriteFile(filepath.Join(*out, name), []byte(strings.Join(append(ids, ""), "\n")), 0o644); err != nil {
			return err
		}
	}
	_, _ = fmt.Fprintf(fs.Output(), "open-docs-lists: %d documents near the %d rows of %s and %d that hold a mention or an ask block, in %s\n",
		len(near), len(mix.Rows), mixName, len(fallback), *out)
	return nil
}

func openDocsListIDs(ctx context.Context, conn *pgx.Conn, query string, args ...any) ([]string, error) {
	rows, err := conn.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}
