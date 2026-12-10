package refstest

import (
	"context"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/testcheckout"
)

// Database is what the block-text helpers below need of a test's database: the store's pool
// (store.Pool) has it, and so do a pgx pool and a pgx transaction. It is an interface since this
// package imports nothing of Dispatch.
type Database interface {
	Begin(ctx context.Context) (pgx.Tx, error)
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

// AsMainLeavesThem turns the block-text history of db into the shape main's build leaves it in, as
// this release finds it when it is deployed: every text whole in document_block_texts and no row of
// document_block_spans, no document owed a copy, since main's history was written before the
// trigger that owes one existed, and the copy's row as migration 20261202155453 writes it over such
// a table, its sweep to run. The writer of this build chooses which rows to write exactly as main's
// does and only stores them otherwise, so a history this build wrote, with its spans removed, is
// main's history of the same versions.
func AsMainLeavesThem(t testing.TB, db Database) {
	t.Helper()
	ctx := context.Background()
	tx, err := db.Begin(ctx)
	if err != nil {
		t.Fatalf("begin turning the block texts into main's shape: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	for _, statement := range []string{
		`delete from document_block_spans`,
		`delete from document_block_spans_owed`,
		`update document_block_spans_copy c set
			sweeping = e.held, cursor = null,
			copied_at = case when e.held then null else now() end,
			verifying = false, verify_artifact = null, verify_block = null, verify_version = null,
			verified_at = case when e.held then null else now() end,
			mismatches = 0
		from (select exists (select 1 from document_block_texts) as held) e`,
	} {
		if _, err := tx.Exec(ctx, statement); err != nil {
			t.Fatalf("turn the block texts into main's shape (%s): %v", strings.Fields(statement)[0], err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the block texts in main's shape: %v", err)
	}
}

// ContractFile is the text of the contract migration file name of store's testdata: C1,
// block_texts_contract_1_drained.sql, its census query block_texts_contract_1_drained.census.sql,
// or C2, block_texts_contract_2_drop.sql. The files are found beside this source file, so a test
// of any package reads the same ones. A file that does not read fails t, naming it.
func ContractFile(t testing.TB, name string) string {
	t.Helper()
	_, source, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("find the source of refstest to read the contract migrations beside it")
	}
	contract, err := os.ReadFile(filepath.Join(filepath.Dir(testcheckout.Runfile(source)), "..", "..", "store", "testdata", name))
	if err != nil {
		t.Fatalf("read the contract migration %s: %v", name, err)
	}
	return string(contract)
}

// ApplyContractFile runs the contract migration name (ContractFile) on db in a transaction of its
// own, as a migration runs, and answers its error.
func ApplyContractFile(t testing.TB, db Database, name string) error {
	t.Helper()
	contract := ContractFile(t, name)
	ctx := context.Background()
	tx, err := db.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, contract); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// ApplyContract runs the two contract migrations of the block texts on db, each in a transaction of
// its own as a migration runs (ApplyContractFile): C1, block_texts_contract_1_drained.sql, and then
// C2, block_texts_contract_2_drop.sql. Either one failing fails t, naming the file.
func ApplyContract(t testing.TB, db Database) {
	t.Helper()
	for _, name := range []string{"block_texts_contract_1_drained.sql", "block_texts_contract_2_drop.sql"} {
		if err := ApplyContractFile(t, db, name); err != nil {
			t.Fatalf("apply the contract migration %s: %v", name, err)
		}
	}
}

// Hold gives each row of one version of a document its stored form, as refs.HoldTexts does:
// beside each row, ids[i] with texts[i] (nil for a deletion), the id of the row whose text holds
// it, empty where it is stored as its own text, and its start and length there in characters.
// It is a plain func type, which a caller fills from refs.HoldTexts (blocktexttest.Hold), since
// this package imports nothing of refs.
type Hold func(ids []string, texts []*string) (heldIn []string, starts, lengths []int)

// RequireSpansConsistent fails t for each row of document_block_spans that breaks the rule of the
// block texts, read in one transaction, which a test runs where no batch of the writer or of the
// copy is part way:
//
//   - a held row whose holder is absent, held itself or records its block deleted;
//   - a held row whose start and length pass the end of its holder's text;
//   - a row of a version that no owed entry's rehold names that is not stored as the version's
//     stored form stores it: hold over every row of the version, each with the text it reads as.
//
// It reads the spans alone: a row of a version that only document_block_texts holds, which the
// copy has not reached, takes no part. A version holding a row of the first two kinds is not held
// to its stored form, since that row reads as no text.
func RequireSpansConsistent(t testing.TB, db Database, hold Hold) {
	t.Helper()
	ctx := context.Background()
	tx, err := db.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the check of the block spans: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	versions, broken := storedSpans(t, tx)
	var owed bool
	if err := tx.QueryRow(ctx, `select to_regclass('public.document_block_spans_owed') is not null`).Scan(&owed); err != nil {
		t.Fatalf("read whether the copy's owed entries are there: %v", err)
	}
	reheld := map[versionKey]bool{}
	if owed {
		rows, err := tx.Query(ctx, `select artifact_id::text, rehold from document_block_spans_owed where rehold is not null`)
		if err != nil {
			t.Fatalf("read the versions the copy names in rehold: %v", err)
		}
		keys, err := pgx.CollectRows(rows, pgx.RowToStructByPos[versionKey])
		if err != nil {
			t.Fatalf("read the versions the copy names in rehold: %v", err)
		}
		for _, key := range keys {
			reheld[key] = true
		}
	}
	for _, key := range slices.SortedFunc(maps.Keys(versions), compareVersionKeys) {
		rows := versions[key]
		if reheld[key] || slices.ContainsFunc(rows, func(row spanRow) bool { return row.heldIn != "" && row.reads == nil }) {
			continue
		}
		ids, texts := make([]string, len(rows)), make([]*string, len(rows))
		for index, row := range rows {
			ids[index], texts[index] = row.block, row.reads
		}
		heldIn, starts, lengths := hold(ids, texts)
		for index, row := range rows {
			if row.heldIn == heldIn[index] && (row.heldIn == "" || row.start == starts[index] && row.length == lengths[index]) {
				continue
			}
			broken = append(broken, fmt.Sprintf("%s %s@v%d is stored %s, its version's stored form stores it %s",
				key.Artifact, row.block, key.Version, storage(row.heldIn, row.start, row.length), storage(heldIn[index], starts[index], lengths[index])))
		}
	}
	if len(broken) > 0 {
		t.Errorf("document_block_spans breaks the rule of the block texts in %d rows:\n%s", len(broken), strings.Join(first(broken, 20), "\n"))
	}
}

// storage says how a row is stored: in its holder at its span, or as its own text.
func storage(heldIn string, start, length int) string {
	if heldIn == "" {
		return "as its own text"
	}
	return fmt.Sprintf("in %s at %d+%d", heldIn, start, length)
}

// versionKey is one version of one document.
type versionKey struct {
	Artifact string
	Version  int
}

// compareVersionKeys orders versions by document and then by number.
func compareVersionKeys(a, b versionKey) int {
	if byArtifact := strings.Compare(a.Artifact, b.Artifact); byArtifact != 0 {
		return byArtifact
	}
	return a.Version - b.Version
}

// spanRow is one row of document_block_spans as storedSpans reads it: its block, its own text
// (text) or its holder and span, and the text it reads as (reads): its own, or the characters of
// its holder's text it spans, as the contract view's substr reads them. reads is nil for a
// deletion, and for a held row whose holder is absent, held or a deletion or whose span passes the
// holder's end.
type spanRow struct {
	block         string
	text          *string
	heldIn        string
	start, length int
	reads         *string
}

// storedSpans is every row of document_block_spans in tx, by document version, each with the text
// it reads as, and a line for each held row that reads as none.
func storedSpans(t testing.TB, tx pgx.Tx) (map[versionKey][]spanRow, []string) {
	t.Helper()
	rows, err := tx.Query(context.Background(), `
		select artifact_id::text, version, block_id, text, coalesce(held_in, ''), coalesce(start, 0), coalesce(length, 0)
		from document_block_spans order by artifact_id, version, block_id`)
	if err != nil {
		t.Fatalf("read document_block_spans: %v", err)
	}
	versions := map[versionKey][]spanRow{}
	for rows.Next() {
		var key versionKey
		var row spanRow
		if err := rows.Scan(&key.Artifact, &key.Version, &row.block, &row.text, &row.heldIn, &row.start, &row.length); err != nil {
			t.Fatalf("read document_block_spans: %v", err)
		}
		versions[key] = append(versions[key], row)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read document_block_spans: %v", err)
	}
	var broken []string
	for _, key := range slices.SortedFunc(maps.Keys(versions), compareVersionKeys) {
		version := versions[key]
		byID := make(map[string]int, len(version))
		for index, row := range version {
			byID[row.block] = index
		}
		// runeStarts is, by holder, the byte offset of each rune of its text, and its length last.
		runeStarts := map[string][]int{}
		for index := range version {
			row := &version[index]
			if row.heldIn == "" {
				row.reads = row.text
				continue
			}
			at, found := byID[row.heldIn]
			switch {
			case !found:
				broken = append(broken, fmt.Sprintf("%s %s@v%d is held in %s, which is absent", key.Artifact, row.block, key.Version, row.heldIn))
				continue
			case version[at].heldIn != "":
				broken = append(broken, fmt.Sprintf("%s %s@v%d is held in %s, which is held in %s", key.Artifact, row.block, key.Version, row.heldIn, version[at].heldIn))
				continue
			case version[at].text == nil:
				broken = append(broken, fmt.Sprintf("%s %s@v%d is held in %s, which records its block deleted", key.Artifact, row.block, key.Version, row.heldIn))
				continue
			}
			holder := *version[at].text
			starts, counted := runeStarts[row.heldIn]
			if !counted {
				for offset := range holder {
					starts = append(starts, offset)
				}
				starts = append(starts, len(holder))
				runeStarts[row.heldIn] = starts
			}
			if row.start+row.length > len(starts)-1 {
				broken = append(broken, fmt.Sprintf("%s %s@v%d spans characters %d to %d of %s, whose text holds %d",
					key.Artifact, row.block, key.Version, row.start, row.start+row.length, row.heldIn, len(starts)-1))
				continue
			}
			row.reads = new(holder[starts[row.start]:starts[row.start+row.length]])
		}
	}
	return versions, broken
}

// RequireEverySpanReadsAsTheOldTable fails t for each key of document_block_spans that
// document_block_texts does not hold with the same text: the text the spans read the key as, as
// the contract view's substr reads it, against the old table's text, byte for byte, and a deletion
// against a deletion. It holds every key this build wrote to both tables, as it writes each key to
// both, and it does not read the old table's keys the spans lack, which the copy has not reached.
// It runs before the contract migration, which drops document_block_texts.
func RequireEverySpanReadsAsTheOldTable(t testing.TB, db Database) {
	t.Helper()
	ctx := context.Background()
	tx, err := db.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the comparison of the two tables: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	versions, differ := storedSpans(t, tx)
	type oldKey struct {
		versionKey
		block string
	}
	rows, err := tx.Query(ctx, `select artifact_id::text, version, block_id, text from document_block_texts`)
	if err != nil {
		t.Fatalf("read document_block_texts: %v", err)
	}
	old := map[oldKey]*string{}
	for rows.Next() {
		var key oldKey
		var text *string
		if err := rows.Scan(&key.Artifact, &key.Version, &key.block, &text); err != nil {
			t.Fatalf("read document_block_texts: %v", err)
		}
		old[key] = text
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read document_block_texts: %v", err)
	}
	for _, key := range slices.SortedFunc(maps.Keys(versions), compareVersionKeys) {
		for _, row := range versions[key] {
			if row.heldIn != "" && row.reads == nil {
				continue
			}
			text, held := old[oldKey{key, row.block}]
			switch {
			case !held:
				differ = append(differ, fmt.Sprintf("%s %s@v%d: the spans read %s, document_block_texts holds no row", key.Artifact, row.block, key.Version, quoted(row.reads)))
			case (text == nil) != (row.reads == nil) || text != nil && *text != *row.reads:
				differ = append(differ, fmt.Sprintf("%s %s@v%d: the spans read %s, document_block_texts holds %s", key.Artifact, row.block, key.Version, quoted(row.reads), quoted(text)))
			}
		}
	}
	if len(differ) > 0 {
		t.Errorf("%d keys of document_block_spans read otherwise than document_block_texts:\n%s", len(differ), strings.Join(first(differ, 20), "\n"))
	}
}

// quoted is text quoted, or "a deletion" for none.
func quoted(text *string) string {
	if text == nil {
		return "a deletion"
	}
	return strconv.Quote(*text)
}

// RequireEveryOldTextHasItsSpan fails t for each key of document_block_texts that
// document_block_spans lacks: where this build wrote the whole history, or the copy has run to its
// end, the spans hold every key the old table does.
func RequireEveryOldTextHasItsSpan(t testing.TB, db Database) {
	t.Helper()
	ctx := context.Background()
	tx, err := db.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the comparison of the two tables: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	rows, err := tx.Query(ctx, `
		select o.artifact_id::text || ' ' || o.block_id || '@v' || o.version
		from document_block_texts o
		where not exists (
			select 1 from document_block_spans s
			where s.artifact_id = o.artifact_id and s.block_id = o.block_id and s.version = o.version
		)
		order by 1`)
	if err != nil {
		t.Fatalf("read the old texts the spans lack: %v", err)
	}
	missing, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the old texts the spans lack: %v", err)
	}
	if len(missing) > 0 {
		t.Errorf("document_block_spans lacks %d keys of document_block_texts:\n%s", len(missing), strings.Join(first(missing, 20), "\n"))
	}
}

// first is at most n of lines, and a line counting the rest where there are more.
func first(lines []string, n int) []string {
	if len(lines) <= n {
		return lines
	}
	return append(lines[:n:n], fmt.Sprintf("… and %d more", len(lines)-n))
}
