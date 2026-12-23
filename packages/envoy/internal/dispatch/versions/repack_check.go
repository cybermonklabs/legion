package versions

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// RepackCheckOptions bound the copy a repack check (RepackCheck) makes: of the Documents with the
// most versions, each one whose text fits within MaxTextBytes beside the ones taken before it, the
// others left out for their own size, holding at least MinVersions versions, read in batches of
// version rows whose stored bytes stay within BatchBytes (one row larger than that is a batch of its
// own). StopAfterCalls is the call of the pass after which the check stops it and starts it again.
type RepackCheckOptions struct {
	Documents, MinVersions   int
	MaxTextBytes, BatchBytes int64
	StopAfterCalls           int
}

// RepackCheckReport is what a repack check found, with no version's text in it: the documents and
// versions it copied, of the Candidates it read, the documents with the most versions, and how
// many of those it left out because their text would pass MaxTextBytes (LeftOutForSize); the rows
// the pass owed before it ran and after (Left), and the rows it changed; the longest run of
// versions with equal text, and how long a read of that run's oldest version took, at the 95th
// percentile and at most, over 20 reads; the bytes of version text before and after the pass, the
// vectors excepted, and the live bytes of markdown and delta; the digests of the manifest before
// and after; each version whose manifest entry differs or is missing, as "<artifact> <number>";
// and the copy's statements on the source, the longest of them, each timed from its send until its
// last row was read, and the time its writes to scratch took.
type RepackCheckReport struct {
	Documents, Versions, OldFormBefore, OldFormAfter, Changed, LongestEqualRun int
	Candidates, LeftOutForSize                                                 int
	TextBytesBefore, TextBytesAfter, LiveTextBytesBefore, LiveTextBytesAfter   int64
	LongestRunReadP95, LongestRunReadMax                                       time.Duration
	DigestBefore, DigestAfter                                                  string
	Differing                                                                  []string
	SourceStatements                                                           int
	LongestSourceStatement, ScratchWrites                                      time.Duration
}

// repackSourceTables are the source's tables the copy reads. Each must be a table, not a view or a
// foreign table another login could plant, with row security off, so no policy can leave the
// copy short; every name a statement reads is schema-qualified.
var repackSourceTables = []string{"artifacts", "artifact_versions", "artifact_version_forms"}

// longestRunReads is how many times RepackCheck reads the oldest version of the longest run.
const longestRunReads = 20

// manifestChunk is how many versions one read of the manifest holds in memory at once.
const manifestChunk = 64

// RepackCheck runs the repack on a copy of the source's documents in scratch, a database of the
// caller's that holds this build's schema and nothing else, and reports what it changed:
//
//  1. connect opens the source's connection, which reads outside any transaction, so each
//     statement is short and none leaves its session idle in a transaction; repackSourceTables
//     must be tables with row security off, and of the documents with the most versions each one
//     whose text fits within MaxTextBytes beside those taken before it is chosen, the others left
//     out for size; fewer than MinVersions versions, or a source without artifact_version_forms,
//     is refused;
//  2. scratch drops the foreign keys of artifacts, and takes every column of those documents'
//     rows of artifacts, artifact_versions and artifact_version_forms with its user triggers off
//     (copyRepackDocuments); the source's connection closes once the copy ends;
//  3. the manifest records each version as every route reads it (manifestOf);
//  4. Left is the rows the pass owes, and the longest run of equal versions is found;
//  5. pass runs StopAfterCalls times and then again until the sweep has finished and no mark is
//     owed; a call that changes, claims and marks nothing before then ends the loop with an error
//     naming each document a call counted as failed, and Left is read again either way;
//  6. the manifest is recorded again and compared;
//  7. the oldest version of the longest run is read longestRunReads times;
//  8. each reading of the text's bytes follows a VACUUM FULL of the three tables.
//
// It answers the loop's error after the report of every step, and any other error at once.
func RepackCheck(ctx context.Context, connect func(context.Context) (*pgx.Conn, error), scratch *pgx.Conn, options RepackCheckOptions, pass func(context.Context) (PassReport, error)) (RepackCheckReport, error) {
	var report RepackCheckReport
	selected, err := copyFromSource(ctx, connect, scratch, options, &report)
	if err != nil {
		return report, err
	}
	documents := make([]string, len(selected))
	for i, document := range selected {
		documents[i] = document.id
	}
	slices.Sort(documents)
	report.Documents = len(documents)

	if report.TextBytesBefore, report.LiveTextBytesBefore, err = repackTextBytes(ctx, scratch); err != nil {
		return report, err
	}
	before, err := manifestOf(ctx, scratch, documents)
	if err != nil {
		return report, err
	}
	report.DigestBefore = before.digest()
	if report.OldFormBefore, err = Left(ctx, scratch); err != nil {
		return report, err
	}
	run, err := longestEqualRun(ctx, scratch, documents)
	if err != nil {
		return report, err
	}
	report.LongestEqualRun = run.length

	changed, loopErr := runRepackPass(ctx, scratch, options.StopAfterCalls, pass)
	report.Changed = changed
	if report.OldFormAfter, err = Left(ctx, scratch); err != nil {
		return report, errors.Join(loopErr, err)
	}

	after, err := manifestOf(ctx, scratch, documents)
	if err != nil {
		return report, errors.Join(loopErr, err)
	}
	report.DigestAfter = after.digest()
	report.Differing = before.differing(after)
	if report.TextBytesAfter, report.LiveTextBytesAfter, err = repackTextBytes(ctx, scratch); err != nil {
		return report, errors.Join(loopErr, err)
	}
	if run.length > 0 {
		if report.LongestRunReadP95, report.LongestRunReadMax, err = timeReads(ctx, scratch, run); err != nil {
			return report, errors.Join(loopErr, err)
		}
	}
	return report, loopErr
}

// repackDocument is a document RepackCheck copies: its id, its versions and their bytes of text.
type repackDocument struct {
	id       string
	versions int
	bytes    int64
}

// repackSource is the source's connection, beside the report that counts and times its
// statements.
type repackSource struct {
	conn   *pgx.Conn
	report *RepackCheckReport
}

// repackStoredBytes is what a version row of alias v, with its form row of alias f, holds in its
// large columns: its markdown and file content as their lengths, its search vector and its delta
// as stored. A batch of the copy is bounded by its sum.
const repackStoredBytes = `coalesce(pg_catalog.octet_length(v.markdown)::bigint, 0) + coalesce(pg_catalog.octet_length(v.content)::bigint, 0)
	+ coalesce(pg_catalog.pg_column_size(v.search)::bigint, 0) + coalesce(pg_catalog.pg_column_size(f.delta)::bigint, 0)`

// sourceRows runs one statement on source and reads every row it answers through scan before it
// returns, so no statement stays open while scratch is written; the statement is timed from its
// send until its last row was read.
func sourceRows[T any](ctx context.Context, source *repackSource, scan pgx.RowToFunc[T], sql string, args ...any) ([]T, error) {
	began := time.Now()
	rows, err := source.conn.Query(ctx, sql, args...)
	var out []T
	if err == nil {
		out, err = pgx.CollectRows(rows, scan)
	}
	took := time.Since(began)
	source.report.SourceStatements++
	source.report.LongestSourceStatement = max(source.report.LongestSourceStatement, took)
	return out, err
}

// rowValues is a row as the values it holds, for a COPY into scratch.
func rowValues(row pgx.CollectableRow) ([]any, error) {
	return row.Values()
}

// copyFromSource opens the source's connection, chooses the documents and copies them into
// scratch (RepackCheck's steps 1 and 2), and closes the connection.
func copyFromSource(ctx context.Context, connect func(context.Context) (*pgx.Conn, error), scratch *pgx.Conn, options RepackCheckOptions, report *RepackCheckReport) ([]repackDocument, error) {
	conn, err := connect(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = conn.Close(context.WithoutCancel(ctx)) }()
	source := &repackSource{conn: conn, report: report}
	selected, err := selectRepackDocuments(ctx, source, options)
	if err != nil {
		return nil, err
	}
	if err := copyRepackDocuments(ctx, source, scratch, selected, options.BatchBytes); err != nil {
		return nil, err
	}
	return selected, nil
}

// selectRepackDocuments checks the source's tables and reads the documents RepackCheck copies
// (RepackCheck's step 1).
func selectRepackDocuments(ctx context.Context, source *repackSource, options RepackCheckOptions) ([]repackDocument, error) {
	type table struct {
		name        string
		kind        *string
		rowSecurity bool
	}
	tables, err := sourceRows(ctx, source, func(row pgx.CollectableRow) (table, error) {
		var t table
		err := row.Scan(&t.name, &t.kind, &t.rowSecurity)
		return t, err
	}, `
		select t.name, c.relkind::text, coalesce(c.relrowsecurity, false)
		  from pg_catalog.unnest($1::text[]) with ordinality as t(name, n)
		  left join pg_catalog.pg_class c on c.oid = pg_catalog.to_regclass('public.' || t.name)
		 order by t.n`, repackSourceTables)
	if err != nil {
		return nil, fmt.Errorf("read the source's tables: %w", err)
	}
	for _, t := range tables {
		switch {
		case t.kind == nil && t.name == "artifact_version_forms":
			return nil, errors.New("the source has no table artifact_version_forms: run the check once the source has run migration 20261222010748_artifact_versions_text_form")
		case t.kind == nil:
			return nil, fmt.Errorf("the source has no table public.%s", t.name)
		case *t.kind != "r" && *t.kind != "p":
			return nil, fmt.Errorf("the source's public.%s is no table (relkind %s), so another login could have planted it", t.name, *t.kind)
		case t.rowSecurity:
			return nil, fmt.Errorf("row security is on for the source's public.%s, so a policy could leave the copy short", t.name)
		}
	}
	candidates, err := sourceRows(ctx, source, func(row pgx.CollectableRow) (repackDocument, error) {
		var document repackDocument
		err := row.Scan(&document.id, &document.versions, &document.bytes)
		return document, err
	}, `
		with top as (
			select v.artifact_id, pg_catalog.count(*) as versions
			  from public.artifact_versions v
			  join public.artifacts a on a.id = v.artifact_id
			 where a.kind = 'doc'
			 group by v.artifact_id
			 order by pg_catalog.count(*) desc, v.artifact_id
			 limit $1
		)
		select top.artifact_id::text, top.versions,
		       (select coalesce(pg_catalog.sum(`+DocumentSizeOf("v")+`), 0)::bigint
		          from public.artifact_versions v where v.artifact_id = top.artifact_id)
		  from top
		 order by top.versions desc, top.artifact_id`, options.Documents)
	if err != nil {
		return nil, fmt.Errorf("read the source's documents with the most versions: %w", err)
	}
	source.report.Candidates = len(candidates)
	var selected []repackDocument
	var bytes int64
	versions := 0
	for _, document := range candidates {
		if bytes+document.bytes > options.MaxTextBytes {
			source.report.LeftOutForSize++
			continue
		}
		selected = append(selected, document)
		bytes += document.bytes
		versions += document.versions
	}
	if versions < options.MinVersions {
		return nil, fmt.Errorf("the %d of the %d documents with the most versions whose text fits within %d bytes hold %d versions, fewer than the %d the check needs",
			len(selected), len(candidates), options.MaxTextBytes, versions, options.MinVersions)
	}
	return selected, nil
}

// copyRepackDocuments copies the rows of documents from source into scratch (RepackCheck's step
// 2). A foreign key of artifacts names an issue or a project the copy does not take, and a user
// trigger would write rows of other tables, or change ref_key, for rows the copy takes as stored.
//
// Each document's artifacts row goes first, then its versions in ascending number, in batches of
// at most batchBytes of repackStoredBytes, each version read with its form row in one statement.
// The last batch reads every version above the one before it, so the copy holds each base a
// delta it took names: no version is deleted, and a delta's base is a later version. Each batch is
// read whole before scratch is written.
func copyRepackDocuments(ctx context.Context, source *repackSource, scratch *pgx.Conn, documents []repackDocument, batchBytes int64) error {
	rows, err := scratch.Query(ctx, `select conname::text from pg_constraint where conrelid = 'public.artifacts'::regclass and contype = 'f'`)
	if err != nil {
		return fmt.Errorf("read the foreign keys of the scratch database's artifacts: %w", err)
	}
	keys, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return fmt.Errorf("read the foreign keys of the scratch database's artifacts: %w", err)
	}
	for _, key := range keys {
		if _, err := scratch.Exec(ctx, `alter table public.artifacts drop constraint `+pgx.Identifier{key}.Sanitize()); err != nil {
			return fmt.Errorf("drop the foreign key %s of the scratch database's artifacts: %w", key, err)
		}
	}
	for _, table := range repackSourceTables {
		if _, err := scratch.Exec(ctx, `alter table public.`+table+` disable trigger user`); err != nil {
			return fmt.Errorf("disable the triggers of the scratch database's %s: %w", table, err)
		}
	}
	artifactColumns, artifactList, err := copiedColumns(ctx, source, scratch, "artifacts", "t")
	if err != nil {
		return err
	}
	versionColumns, versionList, err := copiedColumns(ctx, source, scratch, "artifact_versions", "t")
	if err != nil {
		return err
	}
	formColumns, formList, err := copiedColumns(ctx, source, scratch, "artifact_version_forms", "f")
	if err != nil {
		return err
	}
	artifactStatement := `select ` + artifactList + ` from public.artifacts t where t.id = $1::uuid`
	sizesStatement := `select v.number, ` + repackStoredBytes + `
		  from public.artifact_versions v left join public.artifact_version_forms f on f.version_id = v.id
		 where v.artifact_id = $1::uuid order by v.number`
	batchStatement := `select ` + versionList + `, f.version_id is not null, ` + formList + `
		  from public.artifact_versions t left join public.artifact_version_forms f on f.version_id = t.id
		 where t.artifact_id = $1::uuid and t.number >= $2 and ($3::integer is null or t.number <= $3)
		 order by t.number`
	for _, document := range documents {
		artifact, err := sourceRows(ctx, source, rowValues, artifactStatement, document.id)
		if err != nil {
			return fmt.Errorf("read the artifacts row of document %s: %w", document.id, err)
		}
		if err := writeScratch(ctx, scratch, source.report, "artifacts", artifactColumns, artifact); err != nil {
			return fmt.Errorf("copy the artifacts row of document %s: %w", document.id, err)
		}
		type size struct {
			number int
			bytes  int64
		}
		sizes, err := sourceRows(ctx, source, func(row pgx.CollectableRow) (size, error) {
			var s size
			err := row.Scan(&s.number, &s.bytes)
			return s, err
		}, sizesStatement, document.id)
		if err != nil {
			return fmt.Errorf("read the sizes of the versions of document %s: %w", document.id, err)
		}
		var starts []int
		var batch int64
		for i, s := range sizes {
			if i == 0 || batchBytes > 0 && batch+s.bytes > batchBytes {
				starts = append(starts, s.number)
				batch = 0
			}
			batch += s.bytes
		}
		for i, start := range starts {
			var end *int
			if i+1 < len(starts) {
				last := starts[i+1] - 1
				end = &last
			}
			read, err := sourceRows(ctx, source, rowValues, batchStatement, document.id, start, end)
			if err != nil {
				return fmt.Errorf("read the artifact_versions rows of document %s from version %d: %w", document.id, start, err)
			}
			versionRows := make([][]any, 0, len(read))
			formRows := make([][]any, 0, len(read))
			for _, values := range read {
				versionRows = append(versionRows, values[:len(versionColumns)])
				if hasForm, _ := values[len(versionColumns)].(bool); hasForm {
					formRows = append(formRows, values[len(versionColumns)+1:])
				}
			}
			if err := writeScratch(ctx, scratch, source.report, "artifact_versions", versionColumns, versionRows); err != nil {
				return fmt.Errorf("copy the artifact_versions rows of document %s from version %d: %w", document.id, start, err)
			}
			if err := writeScratch(ctx, scratch, source.report, "artifact_version_forms", formColumns, formRows); err != nil {
				return fmt.Errorf("copy the artifact_version_forms rows of document %s from version %d: %w", document.id, start, err)
			}
			source.report.Versions += len(versionRows)
		}
	}
	for _, table := range repackSourceTables {
		if _, err := scratch.Exec(ctx, `alter table public.`+table+` enable trigger user`); err != nil {
			return fmt.Errorf("enable the triggers of the scratch database's %s: %w", table, err)
		}
	}
	return nil
}

// writeScratch copies rows into scratch's table, adding the time it took to report's.
func writeScratch(ctx context.Context, scratch *pgx.Conn, report *RepackCheckReport, table string, columns []string, rows [][]any) error {
	began := time.Now()
	_, err := scratch.CopyFrom(ctx, pgx.Identifier{"public", table}, columns, pgx.CopyFromRows(rows))
	report.ScratchWrites += time.Since(began)
	return err
}

// copiedColumns answers every column of the source's table and the select list that reads them
// from alias, each json or jsonb column as its text, which a decoded value would not keep byte for
// byte. A column the scratch database's table lacks is an error: the copy would not hold the row
// whole.
func copiedColumns(ctx context.Context, source *repackSource, scratch *pgx.Conn, table, alias string) ([]string, string, error) {
	const columnsOf = `
		select attname::text, pg_catalog.format_type(atttypid, null) in ('json', 'jsonb')
		  from pg_catalog.pg_attribute
		 where attrelid = pg_catalog.to_regclass($1) and attnum > 0 and not attisdropped
		 order by attnum`
	type column struct {
		name string
		json bool
	}
	scan := func(row pgx.CollectableRow) (column, error) {
		var c column
		err := row.Scan(&c.name, &c.json)
		return c, err
	}
	sourceColumns, err := sourceRows(ctx, source, scan, columnsOf, "public."+table)
	if err != nil {
		return nil, "", fmt.Errorf("read the columns of the source's %s: %w", table, err)
	}
	rows, err := scratch.Query(ctx, columnsOf, "public."+table)
	if err != nil {
		return nil, "", fmt.Errorf("read the columns of the scratch database's %s: %w", table, err)
	}
	scratchColumns, err := pgx.CollectRows(rows, scan)
	if err != nil {
		return nil, "", fmt.Errorf("read the columns of the scratch database's %s: %w", table, err)
	}
	names := make([]string, len(sourceColumns))
	selectList := make([]string, len(sourceColumns))
	for i, c := range sourceColumns {
		if !slices.ContainsFunc(scratchColumns, func(s column) bool { return s.name == c.name }) {
			return nil, "", fmt.Errorf("the scratch database's %s has no column %s, which the source's has: this build is older than the source's schema", table, c.name)
		}
		names[i] = c.name
		selectList[i] = alias + "." + pgx.Identifier{c.name}.Sanitize()
		if c.json {
			selectList[i] += "::pg_catalog.text"
		}
	}
	return names, strings.Join(selectList, ", "), nil
}

// versionKey names a version: its artifact and its number.
type versionKey struct {
	artifact string
	number   int
}

// manifest is each version's entry: the values every route composes its answer from, in one line
// that holds digests and numbers, never text.
type manifest map[versionKey]string

// manifestStatement reads the manifest's SQL values of the versions of document $1: DocumentSizeOf,
// artifact_version_text_sha256 (the approval content hash), the md5 of SearchOf, SchemaVersionOf,
// and the sha256 and size columns.
var manifestStatement = `
	select v.number, ` + DocumentSizeOf("v") + `, artifact_version_text_sha256(v.artifact_id, v.number),
	       md5((` + SearchOf("v") + `)::text), ` + SchemaVersionOf("v") + `, v.sha256, v.size
	  from artifact_versions v
	 where v.artifact_id = $1::uuid
	 order by v.number`

// manifestOf records the manifest of documents (RepackCheck's steps 3 and 6): for each version,
// the SHA-256 of its text read through Texts and whether it is a file, beside manifestStatement's
// values. A version whose chain is corrupt reads as unreadable, so the comparison names it.
func manifestOf(ctx context.Context, q Querier, documents []string) (manifest, error) {
	out := manifest{}
	for _, document := range documents {
		rows, err := q.Query(ctx, manifestStatement, document)
		if err != nil {
			return nil, fmt.Errorf("read the manifest of document %s: %w", document, err)
		}
		type values struct {
			number                         int
			size, sizeColumn               *int64
			approval, search, sha256Column *string
			schemaVersion                  *int
		}
		read, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (values, error) {
			var v values
			err := row.Scan(&v.number, &v.size, &v.approval, &v.search, &v.schemaVersion, &v.sha256Column, &v.sizeColumn)
			return v, err
		})
		if err != nil {
			return nil, fmt.Errorf("read the manifest of document %s: %w", document, err)
		}
		for chunk := range slices.Chunk(read, manifestChunk) {
			numbers := make([]int, len(chunk))
			for i, v := range chunk {
				numbers[i] = v.number
			}
			texts, err := manifestTexts(ctx, q, document, numbers)
			if err != nil {
				return nil, err
			}
			for _, v := range chunk {
				out[versionKey{document, v.number}] = fmt.Sprintf("text=%s size=%s approval=%s search=%s schema_version=%s sha256=%s size_column=%s",
					texts[v.number], orNull(v.size), orNull(v.approval), orNull(v.search), orNull(v.schemaVersion), orNull(v.sha256Column), orNull(v.sizeColumn))
			}
		}
	}
	return out, nil
}

// manifestTexts reads the versions numbers of document through Texts and answers, for each, the
// SHA-256 of its text and whether it is a file, "missing" where Texts holds no row of it, and
// "unreadable" where its read is corrupt (ErrCorruptVersion), each read alone once their read
// together is.
func manifestTexts(ctx context.Context, q Querier, document string, numbers []int) (map[int]string, error) {
	entry := func(stored Stored) string {
		return fmt.Sprintf("%x file=%t", sha256.Sum256([]byte(stored.Text)), stored.File)
	}
	out := make(map[int]string, len(numbers))
	stored, err := Texts(ctx, q, document, numbers)
	switch {
	case err == nil:
		for _, number := range numbers {
			out[number] = "missing"
			if s, ok := stored[number]; ok {
				out[number] = entry(s)
			}
		}
	case errors.Is(err, ErrCorruptVersion):
		for _, number := range numbers {
			s, err := Text(ctx, q, document, number)
			switch {
			case errors.Is(err, ErrCorruptVersion):
				out[number] = "unreadable"
			case errors.Is(err, pgx.ErrNoRows):
				out[number] = "missing"
			case err != nil:
				return nil, fmt.Errorf("read version %d of document %s: %w", number, document, err)
			default:
				out[number] = entry(s)
			}
		}
	default:
		return nil, fmt.Errorf("read the versions of document %s: %w", document, err)
	}
	return out, nil
}

// orNull is what p points to, or "null".
func orNull[T any](p *T) string {
	if p == nil {
		return "null"
	}
	return fmt.Sprint(*p)
}

// sortedKeys is m's keys in artifact and then number order.
func (m manifest) sortedKeys() []versionKey {
	keys := make([]versionKey, 0, len(m))
	for key := range m {
		keys = append(keys, key)
	}
	slices.SortFunc(keys, func(a, b versionKey) int {
		if c := strings.Compare(a.artifact, b.artifact); c != 0 {
			return c
		}
		return a.number - b.number
	})
	return keys
}

// digest is the SHA-256 of m's entries in key order, in hex.
func (m manifest) digest() string {
	h := sha256.New()
	for _, key := range m.sortedKeys() {
		_, _ = fmt.Fprintf(h, "%s %d %s\n", key.artifact, key.number, m[key])
	}
	return hex.EncodeToString(h.Sum(nil))
}

// differing names each version whose entry in after is not its entry in m, or that only one of
// them holds, as "<artifact> <number>", in artifact and then number order.
func (m manifest) differing(after manifest) []string {
	union := manifest{}
	for key := range m {
		union[key] = ""
	}
	for key := range after {
		union[key] = ""
	}
	var out []string
	for _, key := range union.sortedKeys() {
		was, before := m[key]
		is, now := after[key]
		if before != now || was != is {
			out = append(out, key.artifact+" "+strconv.Itoa(key.number))
		}
	}
	return out
}

// equalRun is a run of versions with equal text: its length, its document and its oldest version.
type equalRun struct {
	length   int
	artifact string
	oldest   int
}

// longestEqualRun is the longest run of document versions with equal text among documents, the
// first found where two are as long (RepackCheck's step 4).
func longestEqualRun(ctx context.Context, q Querier, documents []string) (equalRun, error) {
	var longest equalRun
	for _, document := range documents {
		rows, err := readPlanRows(ctx, q, document)
		if err != nil {
			return equalRun{}, err
		}
		oldest := 0
		for i, row := range rows {
			if row.form == formFile {
				continue
			}
			if i == 0 || !rows[i-1].equalsNext {
				oldest = row.number
			}
			if length := row.number - oldest + 1; !row.equalsNext && length > longest.length {
				longest = equalRun{length: length, artifact: document, oldest: oldest}
			}
		}
	}
	return longest, nil
}

// runRepackPass calls pass stopAfter times, then again until the pass owes nothing (RepackCheck's
// step 5), and answers the rows its calls changed.
func runRepackPass(ctx context.Context, scratch *pgx.Conn, stopAfter int, pass func(context.Context) (PassReport, error)) (int, error) {
	changed := 0
	failed := map[string]bool{}
	call := func(n int) (done bool, err error) {
		report, err := pass(ctx)
		changed += report.Changed
		for _, artifact := range report.FailedArtifacts {
			failed[artifact] = true
		}
		if err != nil {
			return false, fmt.Errorf("call %d of the version pass: %w", n, err)
		}
		var owed int
		var finished bool
		if err := scratch.QueryRow(ctx, `
			select (select count(*) from artifact_version_pass_owed),
			       (select finished_at is not null from artifact_version_pass_sweep)`).Scan(&owed, &finished); err != nil {
			return false, fmt.Errorf("read what the version pass owes: %w", err)
		}
		if owed == 0 && finished {
			return true, nil
		}
		if report.Changed == 0 && report.Documents == 0 && report.SweepMarked == 0 {
			return false, stalledPass(ctx, scratch, n, owed, finished, failed)
		}
		return false, nil
	}
	n := 0
	for ; n < stopAfter; n++ {
		if _, err := call(n + 1); err != nil {
			return changed, err
		}
	}
	for {
		n++
		if done, err := call(n); done || err != nil {
			return changed, err
		}
	}
}

// stalledPass is the error of call n of the pass, which changed, claimed and marked nothing while
// owed documents are owed or the sweep has not finished: it names each document a call counted as
// failed, with the count of its versions.
func stalledPass(ctx context.Context, scratch *pgx.Conn, n, owed int, finished bool, failed map[string]bool) error {
	sweep := "has not finished"
	if finished {
		sweep = "has finished"
	}
	named := "none"
	if len(failed) > 0 {
		var each []string
		for _, artifact := range slices.Sorted(maps.Keys(failed)) {
			var versions int
			if err := scratch.QueryRow(ctx, `select count(*) from artifact_versions where artifact_id = $1::uuid`, artifact).Scan(&versions); err != nil {
				return fmt.Errorf("count the versions of document %s, which the version pass failed: %w", artifact, err)
			}
			each = append(each, fmt.Sprintf("%s (%d versions)", artifact, versions))
		}
		named = strings.Join(each, ", ")
	}
	return fmt.Errorf("call %d of the version pass changed, claimed and marked nothing while %d documents are owed and its sweep %s; the documents its calls counted as failed: %s",
		n, owed, sweep, named)
}

// repackTextBytes runs VACUUM FULL on the copied tables and reads the bytes of version text
// (RepackCheck's step 8): artifact_versions less its vectors, and artifact_version_forms, and the
// live bytes of markdown and delta.
func repackTextBytes(ctx context.Context, scratch *pgx.Conn) (text, live int64, err error) {
	if _, err := scratch.Exec(ctx, `vacuum full public.artifacts, public.artifact_versions, public.artifact_version_forms`); err != nil {
		return 0, 0, fmt.Errorf("vacuum the scratch database's version tables: %w", err)
	}
	if err := scratch.QueryRow(ctx, `
		select pg_total_relation_size('public.artifact_versions')
		         - coalesce((select sum(`+SearchSizeOf("")+`) from public.artifact_versions), 0)
		         + pg_total_relation_size('public.artifact_version_forms'),
		       coalesce((select sum(pg_column_size(markdown)) from public.artifact_versions), 0)
		         + coalesce((select sum(pg_column_size(delta)) from public.artifact_version_forms), 0)`).Scan(&text, &live); err != nil {
		return 0, 0, fmt.Errorf("read the bytes of the scratch database's version text: %w", err)
	}
	return text, live, nil
}

// timeReads reads run's oldest version through Texts longestRunReads times and answers the 95th
// percentile, by nearest rank, and the largest of those times (RepackCheck's step 7).
func timeReads(ctx context.Context, q Querier, run equalRun) (p95, largest time.Duration, err error) {
	took := make([]time.Duration, longestRunReads)
	for i := range took {
		began := time.Now()
		if _, err := Texts(ctx, q, run.artifact, []int{run.oldest}); err != nil {
			return 0, 0, fmt.Errorf("read version %d of document %s: %w", run.oldest, run.artifact, err)
		}
		took[i] = time.Since(began)
	}
	slices.Sort(took)
	return took[int(math.Ceil(0.95*longestRunReads))-1], took[len(took)-1], nil
}
