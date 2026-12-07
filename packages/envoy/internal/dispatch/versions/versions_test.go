package versions_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"math/rand/v2"
	"os"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

// Compile-time assertions that both *store.Pool and pgx.Tx satisfy versions.Querier.
var (
	_ versions.Querier = (*store.Pool)(nil)
	_ versions.Querier = (pgx.Tx)(nil)
)

func TestMain(m *testing.M) {
	storetest.SetDefaultParallel()
	os.Exit(storetest.Main(m))
}

func seedDocument(t *testing.T, db *store.Store, projectKey, issueKey string, issueNum int, slug string) string {
	t.Helper()
	ctx := context.Background()
	var artifactID string
	if _, err := db.Pool.Exec(ctx, `
		insert into projects (key, name, default_assignee) values ($1, $1, 'alice@d.example')
		on conflict (key) do nothing
	`, projectKey); err != nil {
		t.Fatalf("seed project %s: %v", projectKey, err)
	}
	if _, err := db.Pool.Exec(ctx, `
		insert into issues (key, project_key, number, title, created_by, rank)
		values ($1, $2, $3, 'Doc', '{"kind":"user","id":"alice"}', 'U')
		on conflict (key) do nothing
	`, issueKey, projectKey, issueNum); err != nil {
		t.Fatalf("seed issue %s: %v", issueKey, err)
	}
	err := db.Pool.QueryRow(ctx, `
		insert into artifacts (issue_key, project_key, slug, name, kind, is_primary, created_by)
		values ($1, $2, $3, $3 || '.md', 'doc', false, '{"kind":"user","id":"alice"}')
		returning id::text
	`, issueKey, projectKey, slug).Scan(&artifactID)
	if err != nil {
		t.Fatalf("seed document %s/%s: %v", issueKey, slug, err)
	}
	return artifactID
}

func insertWholeVersion(t *testing.T, db *store.Store, artifactID string, number int, markdown string, schemaVersion int) string {
	t.Helper()
	ctx := context.Background()
	stmt, args, err := versions.Insert(versions.InsertParams{
		Columns:       "artifact_id, number, authors",
		Values:        "$1::uuid, $2, '[]'",
		Returning:     "id::text",
		Args:          []any{artifactID, number},
		Markdown:      markdown,
		SchemaVersion: schemaVersion,
	})
	if err != nil {
		t.Fatalf("versions.Insert: %v", err)
	}
	var id string
	if err := db.Pool.QueryRow(ctx, stmt, args...).Scan(&id); err != nil {
		t.Fatalf("insert whole version %d: %v", number, err)
	}
	return id
}

func convertToDelta(t *testing.T, db *store.Store, artifactID string, number int, base, text string) {
	t.Helper()
	ctx := context.Background()
	delta := versions.Encode(base, text)
	sum := sha256.Sum256([]byte(text))
	tag, err := db.Pool.Exec(ctx, `
		update artifact_versions
		   set markdown = null,
		       text_form = 2,
		       delta_base = $3,
		       delta = $4::jsonb,
		       text_sha256 = $5,
		       text_length = $6
		 where artifact_id = $1::uuid and number = $2
	`, artifactID, number, number+1, string(delta), sum[:], len(text))
	if err != nil {
		t.Fatalf("convert version %d to delta: %v", number, err)
	}
	if tag.RowsAffected() != 1 {
		t.Fatalf("convert version %d to delta updated %d rows, want 1", number, tag.RowsAffected())
	}
}

// applyDelta is the test's oracle of artifact_version_text: it applies a JSON delta produced by
// versions.Encode to base and returns the reconstructed UTF-8 text, validating every operation,
// copy range and UTF-8 result by the rules of the SQL function.
func applyDelta(base string, delta []byte) (string, error) {
	dec := json.NewDecoder(bytes.NewReader(delta))
	dec.UseNumber()
	var raw []json.RawMessage
	if err := dec.Decode(&raw); err != nil {
		return "", fmt.Errorf("decode delta array: %w", err)
	}
	if raw == nil {
		return "", errors.New("delta must be a JSON array, got null")
	}

	var out bytes.Buffer
	for i, elem := range raw {
		trimmed := bytes.TrimSpace(elem)
		if len(trimmed) == 0 {
			return "", fmt.Errorf("delta op %d is empty", i)
		}
		switch trimmed[0] {
		case '"':
			var s string
			if err := json.Unmarshal(trimmed, &s); err != nil {
				return "", fmt.Errorf("delta op %d string: %w", i, err)
			}
			out.WriteString(s)
		case '[':
			var pair []json.Number
			d := json.NewDecoder(bytes.NewReader(trimmed))
			d.UseNumber()
			if err := d.Decode(&pair); err != nil || len(pair) != 2 {
				return "", fmt.Errorf("delta op %d must be [offset, length]", i)
			}
			off, err := parseNonNegInt(pair[0])
			if err != nil {
				return "", fmt.Errorf("delta op %d offset: %w", i, err)
			}
			length, err := parseNonNegInt(pair[1])
			if err != nil {
				return "", fmt.Errorf("delta op %d length: %w", i, err)
			}
			if off > len(base) || length > len(base)-off {
				return "", fmt.Errorf("delta op %d copy [%d, %d] out of bounds for base length %d", i, off, length, len(base))
			}
			out.WriteString(base[off : off+length])
		default:
			return "", fmt.Errorf("delta op %d has unsupported JSON value", i)
		}
	}
	if !utf8.Valid(out.Bytes()) {
		return "", errors.New("delta produced invalid UTF-8")
	}
	return out.String(), nil
}

func parseNonNegInt(n json.Number) (int, error) {
	v, err := n.Int64()
	if err != nil {
		return 0, err
	}
	if v < 0 || v > math.MaxInt {
		return 0, fmt.Errorf("value %d out of range", v)
	}
	return int(v), nil
}

// pointed is what p points to as a failure prints it, and "null" for nil.
func pointed(p *int) string {
	if p == nil {
		return "null"
	}
	return fmt.Sprint(*p)
}

func TestEncodeAndTheSQLApplyAgree(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := storetest.Open(t)
	artifactID := seedDocument(t, db, "ENC", "ENC-1", 1, "spec")

	// Fixed pool of multibyte lines (CJK, emoji, combining marks, accented Latin, HTML/JSON chars,
	// blank lines, and lines with/without trailing newline).
	palette := []string{
		"Hello, world!\n",
		"日本語のテキスト行です。\n",
		"Café résumé naïve — «guillemets»\n",
		"🚀✨🧪 multibyte emoji boundary 🎉\n",
		"line with <angle> & \"quotes\" and \\backslashes\\\n",
		"\n",
		"e\u0301 combining acute accent\n",
		"Ελληνικά και Кириллица\n",
	}

	rng := rand.New(rand.NewPCG(7476, 42))
	randomLines := func(n int) []string {
		out := make([]string, n)
		for i := range out {
			out[i] = palette[rng.IntN(len(palette))]
		}
		return out
	}
	mutate := func(lines []string) []string {
		next := append([]string(nil), lines...)
		edits := 1 + rng.IntN(4)
		for range edits {
			switch rng.IntN(3) {
			case 0: // insert
				pos := rng.IntN(len(next) + 1)
				line := palette[rng.IntN(len(palette))]
				next = append(next[:pos], append([]string{line}, next[pos:]...)...)
			case 1: // delete
				if len(next) > 0 {
					pos := rng.IntN(len(next))
					next = append(next[:pos], next[pos+1:]...)
				}
			case 2: // replace
				if len(next) > 0 {
					pos := rng.IntN(len(next))
					next[pos] = palette[rng.IntN(len(palette))]
				}
			}
		}
		return next
	}

	// Build a chain of 16 versions (v1..v15 deltas -> v16 whole: 15 hops) plus edge cases
	// (empty text, identical text, no trailing newline, single-byte edits around multibyte chars).
	texts := make([]string, 16)
	cur := randomLines(12)
	texts[0] = ""
	texts[1] = "no trailing newline 日本語 🚀"
	texts[2] = texts[1] // identical to successor: one copy
	for i := 3; i < 16; i++ {
		cur = mutate(cur)
		texts[i] = strings.Join(cur, "")
		if i == 15 {
			texts[i] += "final-without-newline-Ω"
		}
	}

	for i, text := range texts {
		insertWholeVersion(t, db, artifactID, i+1, text, 1)
	}
	// Convert v1..v15 into deltas (leaving v16 whole) so v1 requires 15 hops.
	for i := range 15 {
		delta := versions.Encode(texts[i+1], texts[i])
		gotGo, err := applyDelta(texts[i+1], delta)
		if err != nil {
			t.Fatalf("applyDelta v%d: %v", i+1, err)
		}
		if gotGo != texts[i] {
			t.Fatalf("applyDelta v%d mismatch:\n got %q\nwant %q", i+1, gotGo, texts[i])
		}
		convertToDelta(t, db, artifactID, i+1, texts[i+1], texts[i])
	}

	// Verify identical version encoded as one copy.
	if got := string(versions.Encode(texts[2], texts[1])); got != fmt.Sprintf("[[0,%d]]", len(texts[2])) {
		t.Errorf("Encode(equal) = %s, want [[0,%d]]", got, len(texts[2]))
	}

	// Read every version back through SQL (versions.Text and versions.Texts) and check byte equality.
	allNums := make([]int, len(texts))
	for i := range texts {
		allNums[i] = i + 1
		got, err := versions.Text(ctx, db.Pool, artifactID, i+1)
		if err != nil {
			t.Fatalf("versions.Text v%d: %v", i+1, err)
		}
		if got.File {
			t.Errorf("v%d: File = true, want false", i+1)
		}
		if got.Text != texts[i] {
			t.Errorf("versions.Text v%d mismatch:\n got %q\nwant %q", i+1, got.Text, texts[i])
		}
		if got.SchemaVersion != 1 {
			t.Errorf("v%d: SchemaVersion = %d, want 1", i+1, got.SchemaVersion)
		}
	}
	batch, err := versions.Texts(ctx, db.Pool, artifactID, allNums)
	if err != nil {
		t.Fatalf("versions.Texts: %v", err)
	}
	if len(batch) != len(texts) {
		t.Fatalf("versions.Texts returned %d entries, want %d", len(batch), len(texts))
	}
	for i, want := range texts {
		if batch[i+1].Text != want {
			t.Errorf("versions.Texts[%d] mismatch", i+1)
		}
	}

	// Also verify ReadForm returns HasTextForm() == true on the migrated database.
	form, err := versions.ReadForm(ctx, db.Pool)
	if err != nil {
		t.Fatalf("ReadForm: %v", err)
	}
	if !form.HasTextForm() {
		t.Errorf("ReadForm().HasTextForm() = false on migrated database, want true")
	}
	// ReadFormIn reads the form of the schema it is given: public's holds the columns, and a
	// schema with no such table reads as the base form.
	if form, err := versions.ReadFormIn(ctx, db.Pool, "public"); err != nil || !form.HasTextForm() {
		t.Errorf("ReadFormIn(public) = (%+v, %v), want the head form on a migrated database", form, err)
	}
	if form, err := versions.ReadFormIn(ctx, db.Pool, "no such schema"); err != nil || form.HasTextForm() {
		t.Errorf("ReadFormIn of a schema that does not exist = (%+v, %v), want the base form", form, err)
	}

	// Verify 25 additional random pair round-trips directly through SQL.
	pairArtifact := seedDocument(t, db, "ENC", "ENC-1", 1, "pairs")
	for trial := range 25 {
		baseLines := randomLines(rng.IntN(15))
		textLines := mutate(baseLines)
		base := strings.Join(baseLines, "")
		text := strings.Join(textLines, "")
		vNum := trial*2 + 1
		insertWholeVersion(t, db, pairArtifact, vNum, text, 2)
		insertWholeVersion(t, db, pairArtifact, vNum+1, base, 2)
		convertToDelta(t, db, pairArtifact, vNum, base, text)
		got, err := versions.Text(ctx, db.Pool, pairArtifact, vNum)
		if err != nil {
			t.Fatalf("trial %d versions.Text: %v", trial, err)
		}
		if got.Text != text {
			t.Fatalf("trial %d mismatch:\n got %q\nwant %q", trial, got.Text, text)
		}
	}
}

func TestMatchFindsTheNewestVersionHoldingTheText(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := storetest.Open(t)
	artifactID := seedDocument(t, db, "MAT", "MAT-1", 1, "spec")

	textA := "alpha line\nsecond line\n"
	textB := "beta line\nsecond line\n"
	textC := "gamma line\n"

	// File version at v1 (must never match "").
	if _, err := db.Pool.Exec(ctx, `
		insert into artifact_versions (artifact_id, number, content, mime, size, sha256)
		values ($1::uuid, 1, '\x0102'::bytea, 'application/octet-stream', 2, 'abcd')
	`, artifactID); err != nil {
		t.Fatalf("insert file version: %v", err)
	}

	// Rows A (v2), B (v3), A (v4), C (v5).
	insertWholeVersion(t, db, artifactID, 2, textA, 1)
	insertWholeVersion(t, db, artifactID, 3, textB, 1)
	insertWholeVersion(t, db, artifactID, 4, textA, 1)
	insertWholeVersion(t, db, artifactID, 5, textC, 1)

	// Convert v2, v3, v4 to deltas while keeping v5 whole.
	convertToDelta(t, db, artifactID, 4, textC, textA)
	convertToDelta(t, db, artifactID, 3, textA, textB)
	convertToDelta(t, db, artifactID, 2, textB, textA)

	// Match A -> must find newest (v4, a delta row), not v2; v5 is the newest version.
	matched, newest, err := versions.Match(ctx, db.Pool, artifactID, textA)
	if err != nil || pointed(matched) != "4" || pointed(newest) != "5" {
		t.Errorf("Match(A) = (%s, %s, %v), want (4, 5, nil)", pointed(matched), pointed(newest), err)
	}
	// Match B -> v3 (delta row).
	matched, newest, err = versions.Match(ctx, db.Pool, artifactID, textB)
	if err != nil || pointed(matched) != "3" || pointed(newest) != "5" {
		t.Errorf("Match(B) = (%s, %s, %v), want (3, 5, nil)", pointed(matched), pointed(newest), err)
	}
	// Match C -> v5 (whole row).
	matched, newest, err = versions.Match(ctx, db.Pool, artifactID, textC)
	if err != nil || pointed(matched) != "5" || pointed(newest) != "5" {
		t.Errorf("Match(C) = (%s, %s, %v), want (5, 5, nil)", pointed(matched), pointed(newest), err)
	}
	// Match "" -> must NOT match the file row at v1.
	matched, newest, err = versions.Match(ctx, db.Pool, artifactID, "")
	if err != nil || matched != nil || pointed(newest) != "5" {
		t.Errorf("Match(\"\") = (%s, %s, %v), want (null, 5, nil)", pointed(matched), pointed(newest), err)
	}
	// Match unknown text -> not found.
	matched, newest, err = versions.Match(ctx, db.Pool, artifactID, "never stored\n")
	if err != nil || matched != nil || pointed(newest) != "5" {
		t.Errorf("Match(unknown) = (%s, %s, %v), want (null, 5, nil)", pointed(matched), pointed(newest), err)
	}
	// A document with no version matches nothing and has no newest version.
	matched, newest, err = versions.Match(ctx, db.Pool, seedDocument(t, db, "MAT", "MAT-1", 1, "empty"), textA)
	if err != nil || matched != nil || newest != nil {
		t.Errorf("Match of a document with no version = (%s, %s, %v), want (null, null, nil)", pointed(matched), pointed(newest), err)
	}
}

func TestTextsByIDReadsAcrossArtifacts(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := storetest.Open(t)

	art1 := seedDocument(t, db, "BID", "BID-1", 1, "one")
	art2 := seedDocument(t, db, "BID", "BID-2", 2, "two")

	id1v1 := insertWholeVersion(t, db, art1, 1, "doc1 v1\n", 1)
	id1v2 := insertWholeVersion(t, db, art1, 2, "doc1 v2\n", 2)
	id2v1 := insertWholeVersion(t, db, art2, 1, "doc2 v1 日本語\n", 3)
	id2v2 := insertWholeVersion(t, db, art2, 2, "doc2 v2 日本語\n", 3)

	convertToDelta(t, db, art1, 1, "doc1 v2\n", "doc1 v1\n")
	convertToDelta(t, db, art2, 1, "doc2 v2 日本語\n", "doc2 v1 日本語\n")

	missingID := "00000000-0000-4000-8000-000000000099"
	got, err := versions.TextsByID(ctx, db.Pool, []string{id1v1, id2v1, id1v2, id2v2, missingID})
	if err != nil {
		t.Fatalf("TextsByID: %v", err)
	}
	if len(got) != 4 {
		t.Fatalf("TextsByID returned %d rows, want 4", len(got))
	}
	want := map[string]struct {
		num    int
		text   string
		schema int
	}{
		id1v1: {1, "doc1 v1\n", 1},
		id1v2: {2, "doc1 v2\n", 2},
		id2v1: {1, "doc2 v1 日本語\n", 3},
		id2v2: {2, "doc2 v2 日本語\n", 3},
	}
	for id, w := range want {
		s, ok := got[id]
		if !ok {
			t.Errorf("missing id %s", id)
			continue
		}
		if s.Number != w.num || s.Text != w.text || s.SchemaVersion != w.schema || s.File {
			t.Errorf("id %s: got %+v, want number=%d text=%q schema=%d file=false", id, s, w.num, w.text, w.schema)
		}
	}
	if _, ok := got[missingID]; ok {
		t.Errorf("missing id %s should not be present", missingID)
	}
}

func TestInsertAndCopyRowRefuseSchemaVersionBelowOne(t *testing.T) {
	t.Parallel()
	for _, bad := range []int{0, -1} {
		if _, _, err := versions.Insert(versions.InsertParams{
			Columns:       "artifact_id, number",
			Values:        "$1::uuid, $2",
			Args:          []any{"00000000-0000-4000-8000-000000000001", 1},
			Markdown:      "hi\n",
			SchemaVersion: bad,
		}); !errors.Is(err, versions.ErrInvalidSchemaVersion) {
			t.Errorf("Insert(schemaVersion=%d): err = %v, want ErrInvalidSchemaVersion", bad, err)
		}
		if _, err := versions.HeadForm.CopyRow(
			"00000000-0000-4000-8000-000000000002",
			"00000000-0000-4000-8000-000000000001",
			1, "hi\n", "[]", false, time.Now(), bad,
		); !errors.Is(err, versions.ErrInvalidSchemaVersion) {
			t.Errorf("HeadForm.CopyRow(schemaVersion=%d): err = %v, want ErrInvalidSchemaVersion", bad, err)
		}
	}
	// BaseForm CopyRow omits schema_version and succeeds even with 0.
	row, err := versions.BaseForm.CopyRow(
		"00000000-0000-4000-8000-000000000002",
		"00000000-0000-4000-8000-000000000001",
		1, "hi\n", "[]", false, time.Now(), 0,
	)
	if err != nil || len(row) != len(versions.BaseForm.CopyColumns()) {
		t.Errorf("BaseForm.CopyRow = (len %d, %v), want len %d and nil err", len(row), err, len(versions.BaseForm.CopyColumns()))
	}
}

// countingQuerier is a Querier that counts the statements sent through it.
type countingQuerier struct {
	versions.Querier
	statements int
}

func (q *countingQuerier) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	q.statements++
	return q.Querier.Query(ctx, sql, args...)
}

func (q *countingQuerier) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	q.statements++
	return q.Querier.QueryRow(ctx, sql, args...)
}

// panicked reports whether operation panicked.
func panicked(operation func()) (did bool) {
	defer func() { did = recover() != nil }()
	operation()
	return false
}

// The zero Form names no schema, so every operation of it is refused rather than read as the
// schema before the version form, which reads a delta row, whose markdown is null, as a file
// version with no text: each SQL fragment, HasTextForm and CopyColumns panic, and Texts, of no
// version number and of some, and CopyRow answer an error, Texts sending no statement. The same
// read in HeadForm answers both versions' text, so the refusal is the form's, and ReadForm and
// ReadFormIn answer HeadForm and BaseForm themselves.
func TestTheZeroFormRefusesEveryOperation(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := storetest.Open(t)
	artifactID := seedDocument(t, db, "ZER", "ZER-1", 1, "spec")
	insertWholeVersion(t, db, artifactID, 1, "first\n", 1)
	insertWholeVersion(t, db, artifactID, 2, "second\n", 1)
	convertToDelta(t, db, artifactID, 1, "second\n", "first\n")

	var unset versions.Form
	for name, operation := range map[string]func(){
		"HasTextForm":     func() { unset.HasTextForm() },
		"TextOf":          func() { unset.TextOf("v") },
		"SizeOf":          func() { unset.SizeOf("v") },
		"DocumentSizeOf":  func() { unset.DocumentSizeOf("v") },
		"SearchOf":        func() { unset.SearchOf("v") },
		"SchemaVersionOf": func() { unset.SchemaVersionOf("v") },
		"IsDocument":      func() { unset.IsDocument("v") },
		"CopyColumns":     func() { unset.CopyColumns() },
	} {
		if !panicked(operation) {
			t.Errorf("the zero Form's %s answered, want a panic", name)
		}
	}
	if row, err := unset.CopyRow(
		"00000000-0000-4000-8000-000000000002",
		"00000000-0000-4000-8000-000000000001",
		1, "hi\n", "[]", false, time.Now(), 1,
	); err == nil {
		t.Errorf("the zero Form's CopyRow = %v, want an error", row)
	}
	counted := &countingQuerier{Querier: db.Pool}
	for _, numbers := range [][]int{nil, {1, 2}} {
		if stored, err := unset.Texts(ctx, counted, artifactID, numbers); err == nil {
			t.Errorf("the zero Form's Texts of versions %v = %+v, want an error", numbers, stored)
		}
	}
	if counted.statements != 0 {
		t.Errorf("the zero Form's Texts sent %d statements, want none", counted.statements)
	}

	stored, err := versions.HeadForm.Texts(ctx, db.Pool, artifactID, []int{1, 2})
	if err != nil || stored[1].Text != "first\n" || stored[1].File || stored[2].Text != "second\n" || stored[2].File {
		t.Errorf("HeadForm.Texts = (%+v, %v), want the delta's text first and the whole version's second", stored, err)
	}
	if form, err := versions.ReadForm(ctx, db.Pool); err != nil || form != versions.HeadForm {
		t.Errorf("ReadForm on a migrated database = (%+v, %v), want HeadForm", form, err)
	}
	if form, err := versions.ReadFormIn(ctx, db.Pool, "no such schema"); err != nil || form != versions.BaseForm {
		t.Errorf("ReadFormIn of a schema that does not exist = (%+v, %v), want BaseForm", form, err)
	}
}

func TestCorruptDeltaWrapsErrCorruptVersion(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := storetest.Open(t)
	artifactID := seedDocument(t, db, "COR", "COR-1", 1, "spec")

	insertWholeVersion(t, db, artifactID, 1, "hello\n", 1)
	insertWholeVersion(t, db, artifactID, 2, "world\n", 1)
	// Corrupt delta: wrong SHA-256 for the same length.
	badSHA := sha256.Sum256([]byte("wrong\n"))
	if _, err := db.Pool.Exec(ctx, `
		update artifact_versions
		   set markdown = null, text_form = 2, delta_base = 2, delta = '["hello\n"]'::jsonb,
		       text_sha256 = $2, text_length = 6
		 where artifact_id = $1::uuid and number = 1
	`, artifactID, badSHA[:]); err != nil {
		t.Fatalf("plant corrupt delta: %v", err)
	}

	_, err := versions.Text(ctx, db.Pool, artifactID, 1)
	if !errors.Is(err, versions.ErrCorruptVersion) {
		t.Fatalf("versions.Text err = %v, want ErrCorruptVersion", err)
	}
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "XX001" {
		t.Errorf("versions.Text pgErr = %v, want SQLSTATE XX001", pgErr)
	}
}

// Version answers the version as a read of it answers, its authors decoded and its size the length
// of the text read, beside its Stored. A file version's size is no part of that read, and authors
// that decode to no list of actors are an error.
func TestVersionAnswersTheVersionBesideItsStoredRow(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := storetest.Open(t)
	artifactID := seedDocument(t, db, "VER", "VER-1", 1, "spec")

	summary := "the first"
	text := "first 日本語\n"
	stmt, args, err := versions.Insert(versions.InsertParams{
		Columns:       `artifact_id, number, authors, named, summary`,
		Values:        `$1::uuid, 1, '[{"kind":"user","id":"alice"}]', true, $2`,
		Args:          []any{artifactID, &summary},
		Markdown:      text,
		SchemaVersion: 2,
	})
	if err != nil {
		t.Fatalf("Insert: %v", err)
	}
	if _, err := db.Pool.Exec(ctx, stmt, args...); err != nil {
		t.Fatalf("exec Insert: %v", err)
	}
	version, stored, err := versions.Version(ctx, db.Pool, artifactID, 1)
	if err != nil {
		t.Fatalf("Version 1: %v", err)
	}
	if version.Number != 1 || !version.Named || version.Summary == nil || *version.Summary != summary ||
		len(version.Authors) != 1 || version.Authors[0].Kind != "user" || version.Authors[0].ID != "alice" ||
		version.Size == nil || *version.Size != len(text) || version.MIME != nil || version.SHA256 != nil ||
		stored.Number != 1 || stored.Text != text || stored.File || stored.SchemaVersion != 2 {
		t.Errorf("Version 1 = %+v, %+v, want the named version by alice holding %q", version, stored, text)
	}

	if _, err := db.Pool.Exec(ctx, `
		insert into artifact_versions (artifact_id, number, content, mime, size, sha256, authors)
		values ($1::uuid, 2, '\x89504e47'::bytea, 'image/png', 4, repeat('0', 64), '[]')
	`, artifactID); err != nil {
		t.Fatalf("store a file version: %v", err)
	}
	version, stored, err = versions.Version(ctx, db.Pool, artifactID, 2)
	if err != nil {
		t.Fatalf("Version 2: %v", err)
	}
	if version.Number != 2 || version.Size != nil || version.MIME == nil || *version.MIME != "image/png" ||
		version.Authors == nil || !stored.File || stored.Text != "" {
		t.Errorf("Version 2 = %+v, %+v, want a file version of no size and no text", version, stored)
	}

	insertWholeVersion(t, db, artifactID, 3, "third\n", 1)
	if _, err := db.Pool.Exec(ctx, `update artifact_versions set authors = '{"kind":"user"}' where artifact_id = $1::uuid and number = 3`, artifactID); err != nil {
		t.Fatalf("store authors that are no list: %v", err)
	}
	if _, _, err := versions.Version(ctx, db.Pool, artifactID, 3); err == nil || !strings.Contains(err.Error(), "decode version authors: ") {
		t.Errorf("Version 3 err = %v, want the authors' decode error", err)
	}

	if _, _, err := versions.Version(ctx, db.Pool, artifactID, 4); !errors.Is(err, pgx.ErrNoRows) {
		t.Errorf("Version 4 err = %v, want pgx.ErrNoRows", err)
	}
}

func TestNewestAndSQLFragments(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := storetest.Open(t)
	artifactID := seedDocument(t, db, "NEW", "NEW-1", 1, "spec")

	summary := "v2 summary"
	token := "tok-123"
	renderer := 4
	createdAt := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	stmt, args, err := versions.Insert(versions.InsertParams{
		With:          `with head as (select 0::bigint as version)`,
		Columns:       `artifact_id, number, authors, named, summary, doc_update_version, created_at, head_version, doc_update_row, document_token, renderer_version`,
		Values:        `$1::uuid, $2, '[{"kind":"user","id":"alice"}]', $3, $4, $5, $6, (select version from head), null, $7, $8`,
		Args:          []any{artifactID, 1, true, &summary, int64(7), createdAt, &token, &renderer},
		Markdown:      "first body\n",
		SchemaVersion: 5,
	})
	if err != nil {
		t.Fatalf("Insert: %v", err)
	}
	if _, err := db.Pool.Exec(ctx, stmt, args...); err != nil {
		t.Fatalf("exec Insert: %v", err)
	}

	got, stored, docUpdateVersion, err := versions.Newest(ctx, db.Pool, artifactID)
	if err != nil {
		t.Fatalf("Newest: %v", err)
	}
	if got.Number != 1 || stored.Number != 1 || stored.Text != "first body\n" || stored.File || stored.SchemaVersion != 5 ||
		!got.Named || got.Summary == nil || *got.Summary != summary || !got.CreatedAt.Equal(createdAt) ||
		len(got.Authors) != 1 || got.Authors[0] != (model.Actor{Kind: "user", ID: "alice"}) ||
		got.Size == nil || *got.Size != len("first body\n") ||
		docUpdateVersion != 7 ||
		stored.RendererVersion == nil || *stored.RendererVersion != renderer {
		t.Errorf("Newest = %+v, %+v, doc update version %d, unexpected fields", got, stored, docUpdateVersion)
	}

	// Verify SQL fragments work together on artifact_versions.
	var text string
	var size, docSize, searchSize, schemaVer int
	var isDoc, isFile bool
	var searchText string
	err = db.Pool.QueryRow(ctx, `
		select `+versions.TextOf("v")+`,
		       `+versions.SizeOf("v")+`,
		       `+versions.DocumentSizeOf("v")+`,
		       `+versions.SearchOf("v")+`::text,
		       `+versions.SearchSizeOf("v")+`,
		       `+versions.IsDocument("v")+`,
		       `+versions.IsFile("v")+`,
		       `+versions.SchemaVersionOf("v")+`
		  from artifact_versions v
		 where v.artifact_id = $1::uuid and v.number = 1
	`, artifactID).Scan(&text, &size, &docSize, &searchText, &searchSize, &isDoc, &isFile, &schemaVer)
	if err != nil {
		t.Fatalf("SQL fragments query: %v", err)
	}
	if text != "first body\n" || size != 11 || docSize != 11 || searchText == "" || searchSize <= 0 || !isDoc || isFile || schemaVer != 5 {
		t.Errorf("fragments = (%q, %d, %d, %q, %d, %v, %v, %d)", text, size, docSize, searchText, searchSize, isDoc, isFile, schemaVer)
	}
}

// Insert writes the caller's own statement - its `with` clause, its columns and their values, a
// select in place of values, its returning list - with the text and the schema version as the two
// parameters after the caller's.
func TestInsertWritesTheCallersStatementBesideTheTextAndTheSchemaVersion(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := storetest.Open(t)
	artifactID := seedDocument(t, db, "INS", "INS-1", 1, "spec")
	insertWholeVersion(t, db, artifactID, 1, "first\n", 1)

	stmt, args, err := versions.Insert(versions.InsertParams{
		With:          `with slot as (select coalesce(max(number), 0) + 1 as number from artifact_versions where artifact_id = $1::uuid)`,
		Columns:       `artifact_id, number, authors, summary`,
		Values:        `$1::uuid, slot.number, '[]', $2`,
		From:          `slot`,
		Returning:     `number`,
		Args:          []any{artifactID, "the second"},
		Markdown:      "second 日本語\n",
		SchemaVersion: 3,
	})
	if err != nil {
		t.Fatalf("Insert: %v", err)
	}
	var number int
	if err := db.Pool.QueryRow(ctx, stmt, args...).Scan(&number); err != nil {
		t.Fatalf("run %q: %v", stmt, err)
	}
	if number != 2 {
		t.Fatalf("the insert returned number %d, want 2, one past the version the document held", number)
	}
	got, stored, _, err := versions.Newest(ctx, db.Pool, artifactID)
	if err != nil {
		t.Fatalf("Newest: %v", err)
	}
	if got.Number != 2 || stored.Text != "second 日本語\n" || stored.File || stored.SchemaVersion != 3 || got.Summary == nil || *got.Summary != "the second" {
		t.Errorf("Newest = %+v, %+v, want version 2 holding the inserted text, schema version 3 and the caller's summary", got, stored)
	}
}
