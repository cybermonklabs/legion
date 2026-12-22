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

// RepackCheckOptions bound the copy a repack check (RepackCheck) makes: the Documents with the
// most versions, as many of them as fit within MaxTextBytes of text, holding at least MinVersions
// versions. StopAfterCalls is the call of the pass after which the check stops it and starts it
// again.
type RepackCheckOptions struct {
	Documents, MinVersions int
	MaxTextBytes           int64
	StopAfterCalls         int
}

// RepackCheckReport is what a repack check found, with no version's text in it: the documents and
// versions it copied; the rows the pass owed before it ran and after (Left), and the rows it
// changed; the longest run of versions with equal text, and how long a read of that run's oldest
// version took, at the 95th percentile and at most, over 20 reads; the bytes of version text
// before and after the pass, the vectors excepted, and the live bytes of markdown and delta; the
// digests of the manifest before and after; and each version whose manifest entry differs or is
// missing, as "<artifact> <number>".
type RepackCheckReport struct {
	Documents, Versions, OldFormBefore, OldFormAfter, Changed, LongestEqualRun int
	TextBytesBefore, TextBytesAfter, LiveTextBytesBefore, LiveTextBytesAfter   int64
	LongestRunReadP95, LongestRunReadMax                                       time.Duration
	DigestBefore, DigestAfter                                                  string
	Differing                                                                  []string
}

// sourceSettings pin a read of production to the system's own objects: every name a statement
// reads is schema-qualified, a view or foreign table another login planted is refused, and a row
// a policy would hide fails the read rather than leaving the copy short.
var sourceSettings = []string{
	`set local search_path = pg_catalog, pg_temp`,
	`set local restrict_nonsystem_relation_kind = 'view, foreign-table'`,
	`set local row_security = off`,
}

// repackTables are the tables RepackCheck copies, each with the clause that selects the rows of
// document $1 of its alias t, in the order their rows go in: a version row names its artifact.
var repackTables = []struct{ name, rowsOf string }{
	{"artifacts", `where t.id = $1::uuid`},
	{"artifact_versions", `where t.artifact_id = $1::uuid`},
	{"artifact_version_forms", `join public.artifact_versions v on v.id = t.version_id where v.artifact_id = $1::uuid`},
}

// longestRunReads is how many times RepackCheck reads the oldest version of the longest run.
const longestRunReads = 20

// manifestChunk is how many versions one read of the manifest holds in memory at once.
const manifestChunk = 64

// RepackCheck runs the repack on a copy of source's documents in scratch, a database of the
// caller's that holds this build's schema and nothing else, and reports what it changed:
//
//  1. source, a read-only transaction of repeatable read or serializable isolation, under
//     sourceSettings, gives the documents with the most versions while their text stays within
//     MaxTextBytes; fewer than MinVersions versions, or a source without artifact_version_forms,
//     is refused;
//  2. scratch drops the foreign keys of artifacts, and takes every column of those documents'
//     rows of artifacts, artifact_versions and artifact_version_forms with its user triggers off;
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
func RepackCheck(ctx context.Context, source Querier, scratch *pgx.Conn, options RepackCheckOptions, pass func(context.Context) (PassReport, error)) (RepackCheckReport, error) {
	var report RepackCheckReport
	selected, err := selectRepackDocuments(ctx, source, options)
	if err != nil {
		return report, err
	}
	if err := copyRepackDocuments(ctx, source, scratch, selected); err != nil {
		return report, err
	}
	documents := make([]string, len(selected))
	for i, document := range selected {
		documents[i] = document.id
		report.Versions += document.versions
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

// selectRepackDocuments reads, in source's transaction under sourceSettings, the documents
// RepackCheck copies (RepackCheck's step 1).
func selectRepackDocuments(ctx context.Context, source Querier, options RepackCheckOptions) ([]repackDocument, error) {
	var readOnly, snapshot bool
	if err := source.QueryRow(ctx, `
		select pg_catalog.current_setting('transaction_read_only') = 'on',
		       pg_catalog.current_setting('transaction_isolation') in ('repeatable read', 'serializable')`).Scan(&readOnly, &snapshot); err != nil {
		return nil, fmt.Errorf("read the source's transaction: %w", err)
	}
	if !readOnly || !snapshot {
		return nil, errors.New("the source is no read-only transaction of repeatable read or serializable isolation, so its rows could change under the copy")
	}
	for _, setting := range sourceSettings {
		rows, err := source.Query(ctx, setting)
		if err != nil {
			return nil, fmt.Errorf("pin the source's read (%s): %w", setting, err)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, fmt.Errorf("pin the source's read (%s): %w", setting, err)
		}
	}
	var forms bool
	if err := source.QueryRow(ctx, `select pg_catalog.to_regclass('public.artifact_version_forms') is not null`).Scan(&forms); err != nil {
		return nil, fmt.Errorf("read whether the source has artifact_version_forms: %w", err)
	}
	if !forms {
		return nil, errors.New("the source has no table artifact_version_forms: run the check once the source has run migration 20261222010748_artifact_versions_text_form")
	}
	rows, err := source.Query(ctx, `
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
	candidates, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (repackDocument, error) {
		var document repackDocument
		err := row.Scan(&document.id, &document.versions, &document.bytes)
		return document, err
	})
	if err != nil {
		return nil, fmt.Errorf("read the source's documents with the most versions: %w", err)
	}
	var selected []repackDocument
	var bytes int64
	versions := 0
	for _, document := range candidates {
		if bytes+document.bytes > options.MaxTextBytes {
			break
		}
		selected = append(selected, document)
		bytes += document.bytes
		versions += document.versions
	}
	if versions < options.MinVersions {
		return nil, fmt.Errorf("the %d documents with the most versions whose text fits within %d bytes hold %d versions, fewer than the %d the check needs",
			len(selected), options.MaxTextBytes, versions, options.MinVersions)
	}
	return selected, nil
}

// copyRepackDocuments copies the rows of documents from source into scratch (RepackCheck's step
// 2). A foreign key of artifacts names an issue or a project the copy does not take, and a user
// trigger would write rows of other tables, or change ref_key, for rows the copy takes as stored.
func copyRepackDocuments(ctx context.Context, source Querier, scratch *pgx.Conn, documents []repackDocument) error {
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
	for _, table := range repackTables {
		if _, err := scratch.Exec(ctx, `alter table public.`+table.name+` disable trigger user`); err != nil {
			return fmt.Errorf("disable the triggers of the scratch database's %s: %w", table.name, err)
		}
	}
	for _, table := range repackTables {
		columns, selectList, err := copiedColumns(ctx, source, scratch, table.name)
		if err != nil {
			return err
		}
		statement := `select ` + selectList + ` from public.` + table.name + ` t ` + table.rowsOf
		for _, document := range documents {
			if err := copyRows(ctx, source, scratch, table.name, columns, statement, document.id); err != nil {
				return err
			}
		}
	}
	for _, table := range repackTables {
		if _, err := scratch.Exec(ctx, `alter table public.`+table.name+` enable trigger user`); err != nil {
			return fmt.Errorf("enable the triggers of the scratch database's %s: %w", table.name, err)
		}
	}
	return nil
}

// copiedColumns answers every column of the source's table and the select list that reads them,
// each json or jsonb column as its text, which a decoded value would not keep byte for byte. A
// column the scratch database's table lacks is an error: the copy would not hold the row whole.
func copiedColumns(ctx context.Context, source Querier, scratch *pgx.Conn, table string) ([]string, string, error) {
	const columnsOf = `
		select attname::text, pg_catalog.format_type(atttypid, null) in ('json', 'jsonb')
		  from pg_catalog.pg_attribute
		 where attrelid = pg_catalog.to_regclass($1) and attnum > 0 and not attisdropped
		 order by attnum`
	type column struct {
		name string
		json bool
	}
	read := func(q Querier, side string) ([]column, error) {
		rows, err := q.Query(ctx, columnsOf, "public."+table)
		if err != nil {
			return nil, fmt.Errorf("read the columns of the %s's %s: %w", side, table, err)
		}
		columns, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (column, error) {
			var c column
			err := row.Scan(&c.name, &c.json)
			return c, err
		})
		if err != nil {
			return nil, fmt.Errorf("read the columns of the %s's %s: %w", side, table, err)
		}
		return columns, nil
	}
	sourceColumns, err := read(source, "source")
	if err != nil {
		return nil, "", err
	}
	scratchColumns, err := read(scratch, "scratch database")
	if err != nil {
		return nil, "", err
	}
	names := make([]string, len(sourceColumns))
	selectList := make([]string, len(sourceColumns))
	for i, c := range sourceColumns {
		if !slices.ContainsFunc(scratchColumns, func(s column) bool { return s.name == c.name }) {
			return nil, "", fmt.Errorf("the scratch database's %s has no column %s, which the source's has: this build is older than the source's schema", table, c.name)
		}
		names[i] = c.name
		selectList[i] = "t." + pgx.Identifier{c.name}.Sanitize()
		if c.json {
			selectList[i] += "::pg_catalog.text"
		}
	}
	return names, strings.Join(selectList, ", "), nil
}

// copyRows copies the rows statement reads of document from source into scratch's table.
func copyRows(ctx context.Context, source Querier, scratch *pgx.Conn, table string, columns []string, statement, document string) error {
	rows, err := source.Query(ctx, statement, document)
	if err != nil {
		return fmt.Errorf("read the %s rows of document %s: %w", table, document, err)
	}
	defer rows.Close()
	if _, err := scratch.CopyFrom(ctx, pgx.Identifier{"public", table}, columns, rows); err != nil {
		return fmt.Errorf("copy the %s rows of document %s: %w", table, document, err)
	}
	return nil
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
