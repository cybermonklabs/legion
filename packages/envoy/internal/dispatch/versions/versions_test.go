package versions_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"math"
	"math/rand/v2"
	"os"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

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

func storedAuthors(t *testing.T, db *store.Store, artifactID string, number int) string {
	t.Helper()
	var authors string
	if err := db.Pool.QueryRow(context.Background(), `select authors::text from artifact_versions where artifact_id = $1::uuid and number = $2`, artifactID, number).Scan(&authors); err != nil {
		t.Fatalf("read the authors of version %d: %v", number, err)
	}
	return authors
}

const plantDeltaSQL = `
	with form as (
	  insert into artifact_version_forms as f (version_id, text_form, delta_base, delta, text_sha256, text_length)
	  select v.id, 2, $6, $3::jsonb, $4, $5
	    from artifact_versions v
	   where v.artifact_id = $1::uuid and v.number = $2 and v.markdown is not null
	  on conflict (version_id) do update
	     set text_form = excluded.text_form, delta_base = excluded.delta_base, delta = excluded.delta,
	         text_sha256 = excluded.text_sha256, text_length = excluded.text_length
	  returning f.version_id
	)
	update artifact_versions v
	   set markdown = null, content = null
	  from form
	 where v.id = form.version_id`

func plantDelta(t *testing.T, db *store.Store, artifactID string, number, deltaBase int, delta string, sum []byte, length int) {
	t.Helper()
	tag, err := db.Pool.Exec(context.Background(), plantDeltaSQL, artifactID, number, delta, sum, length, deltaBase)
	if err != nil {
		t.Fatalf("turn version %d into a delta: %v", number, err)
	}
	if tag.RowsAffected() != 1 {
		t.Fatalf("turning version %d into a delta updated %d rows, want 1", number, tag.RowsAffected())
	}
}

func convertToDelta(t *testing.T, db *store.Store, artifactID string, number int, base, text string) {
	t.Helper()
	sum := sha256.Sum256([]byte(text))
	plantDelta(t, db, artifactID, number, number+1, string(versions.Encode(base, text)), sum[:], len(text))
}

type formRow struct {
	textForm      *int16
	deltaBase     *int
	delta         *string
	textSHA256    []byte
	textLength    *int
	schemaVersion *int
}

func formRowsOf(t *testing.T, db *store.Store, artifactID string, number int) []formRow {
	t.Helper()
	rows, err := db.Pool.Query(context.Background(), `
		select f.text_form, f.delta_base, f.delta::text, f.text_sha256, f.text_length, f.schema_version
		  from artifact_version_forms f join artifact_versions v on v.id = f.version_id
		 where v.artifact_id = $1::uuid and v.number = $2`, artifactID, number)
	if err != nil {
		t.Fatalf("read the form rows of version %d: %v", number, err)
	}
	read, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (formRow, error) {
		var form formRow
		err := row.Scan(&form.textForm, &form.deltaBase, &form.delta, &form.textSHA256, &form.textLength, &form.schemaVersion)
		return form, err
	})
	if err != nil {
		t.Fatalf("read the form rows of version %d: %v", number, err)
	}
	return read
}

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
			case 0:
				pos := rng.IntN(len(next) + 1)
				line := palette[rng.IntN(len(palette))]
				next = append(next[:pos], append([]string{line}, next[pos:]...)...)
			case 1:
				if len(next) > 0 {
					pos := rng.IntN(len(next))
					next = append(next[:pos], next[pos+1:]...)
				}
			case 2:
				if len(next) > 0 {
					pos := rng.IntN(len(next))
					next[pos] = palette[rng.IntN(len(palette))]
				}
			}
		}
		return next
	}

	texts := make([]string, 16)
	cur := randomLines(12)
	texts[0] = ""
	texts[1] = "no trailing newline 日本語 🚀"
	texts[2] = texts[1]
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

	if got := string(versions.Encode(texts[2], texts[1])); got != fmt.Sprintf("[[0,%d]]", len(texts[2])) {
		t.Errorf("Encode(equal) = %s, want [[0,%d]]", got, len(texts[2]))
	}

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

	form, err := versions.ReadForm(ctx, db.Pool)
	if err != nil {
		t.Fatalf("ReadForm: %v", err)
	}
	if !form.HasTextForm() {
		t.Errorf("ReadForm().HasTextForm() = false on migrated database, want true")
	}
	if form, err := versions.ReadFormIn(ctx, db.Pool, "public"); err != nil || !form.HasTextForm() {
		t.Errorf("ReadFormIn(public) = (%+v, %v), want the head form on a migrated database", form, err)
	}
	if form, err := versions.ReadFormIn(ctx, db.Pool, "no such schema"); err != nil || form.HasTextForm() {
		t.Errorf("ReadFormIn of a schema that does not exist = (%+v, %v), want the base form", form, err)
	}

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

	if _, err := db.Pool.Exec(ctx, `
		insert into artifact_versions (artifact_id, number, content, mime, size, sha256)
		values ($1::uuid, 1, '\x0102'::bytea, 'application/octet-stream', 2, 'abcd')
	`, artifactID); err != nil {
		t.Fatalf("insert file version: %v", err)
	}

	insertWholeVersion(t, db, artifactID, 2, textA, 1)
	insertWholeVersion(t, db, artifactID, 3, textB, 1)
	insertWholeVersion(t, db, artifactID, 4, textA, 1)
	insertWholeVersion(t, db, artifactID, 5, textC, 1)

	convertToDelta(t, db, artifactID, 4, textC, textA)
	convertToDelta(t, db, artifactID, 3, textA, textB)
	convertToDelta(t, db, artifactID, 2, textB, textA)

	matched, newest, err := versions.Match(ctx, db.Pool, artifactID, textA)
	if err != nil || pointed(matched) != "4" || pointed(newest) != "5" {
		t.Errorf("Match(A) = (%s, %s, %v), want (4, 5, nil)", pointed(matched), pointed(newest), err)
	}
	matched, newest, err = versions.Match(ctx, db.Pool, artifactID, textB)
	if err != nil || pointed(matched) != "3" || pointed(newest) != "5" {
		t.Errorf("Match(B) = (%s, %s, %v), want (3, 5, nil)", pointed(matched), pointed(newest), err)
	}
	matched, newest, err = versions.Match(ctx, db.Pool, artifactID, textC)
	if err != nil || pointed(matched) != "5" || pointed(newest) != "5" {
		t.Errorf("Match(C) = (%s, %s, %v), want (5, 5, nil)", pointed(matched), pointed(newest), err)
	}
	matched, newest, err = versions.Match(ctx, db.Pool, artifactID, "")
	if err != nil || matched != nil || pointed(newest) != "5" {
		t.Errorf("Match(\"\") = (%s, %s, %v), want (null, 5, nil)", pointed(matched), pointed(newest), err)
	}
	matched, newest, err = versions.Match(ctx, db.Pool, artifactID, "never stored\n")
	if err != nil || matched != nil || pointed(newest) != "5" {
		t.Errorf("Match(unknown) = (%s, %s, %v), want (null, 5, nil)", pointed(matched), pointed(newest), err)
	}
	matched, newest, err = versions.Match(ctx, db.Pool, seedDocument(t, db, "MAT", "MAT-1", 1, "empty"), textA)
	if err != nil || matched != nil || newest != nil {
		t.Errorf("Match of a document with no version = (%s, %s, %v), want (null, null, nil)", pointed(matched), pointed(newest), err)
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
			1, "hi\n", "[]", false, time.Now(), bad, nil,
		); !errors.Is(err, versions.ErrInvalidSchemaVersion) {
			t.Errorf("HeadForm.CopyRow(schemaVersion=%d): err = %v, want ErrInvalidSchemaVersion", bad, err)
		}
	}
	const versionID = "00000000-0000-4000-8000-000000000002"
	const artifactID = "00000000-0000-4000-8000-000000000001"
	at := time.Now()
	row, err := versions.BaseForm.CopyRow(versionID, artifactID, 1, "hi\n", "[]", false, at, 0, nil)
	want := []any{versionID, artifactID, 1, "hi\n", "[]", false, at}
	if err != nil || !slices.Equal(row, want) {
		t.Errorf("BaseForm.CopyRow = (%v, %v), want (%v, nil)", row, err, want)
	}
}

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

type countingCopier struct {
	statements int
}

func (c *countingCopier) Exec(context.Context, string, ...any) (pgconn.CommandTag, error) {
	c.statements++
	return pgconn.CommandTag{}, nil
}

func (c *countingCopier) CopyFrom(context.Context, pgx.Identifier, []string, pgx.CopyFromSource) (int64, error) {
	c.statements++
	return 0, nil
}

func panicked(operation func()) (did bool) {
	defer func() { did = recover() != nil }()
	operation()
	return false
}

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
		1, "hi\n", "[]", false, time.Now(), 1, nil,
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
	copier := &countingCopier{}
	if err := unset.CopyVersions(ctx, copier, [][]any{{"00000000-0000-4000-8000-000000000002"}}); err == nil {
		t.Error("the zero Form's CopyVersions answered no error, want one")
	}
	if copier.statements != 0 {
		t.Errorf("the zero Form's CopyVersions sent %d statements, want none", copier.statements)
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
	sum := sha256.Sum256([]byte("hello\n"))
	badSHA := sha256.Sum256([]byte("wrong\n"))
	for index, corrupt := range []struct {
		name  string
		plant func(artifactID string)
	}{
		{"a SHA-256 other than its text's, for the same length", func(artifactID string) {
			insertWholeVersion(t, db, artifactID, 2, "world\n", 1)
			plantDelta(t, db, artifactID, 1, 2, `["hello\n"]`, badSHA[:], 6)
		}},
		{"a recorded base other than the version after it", func(artifactID string) {
			insertWholeVersion(t, db, artifactID, 2, "world\n", 1)
			insertWholeVersion(t, db, artifactID, 3, "again\n", 1)
			plantDelta(t, db, artifactID, 1, 3, `["hello\n"]`, sum[:], 6)
		}},
		{"a successor that is a file version", func(artifactID string) {
			if _, err := db.Pool.Exec(ctx, `
				insert into artifact_versions (artifact_id, number, content, mime, size, sha256, authors)
				values ($1::uuid, 2, '\x0102'::bytea, 'application/octet-stream', 2, 'abcd', '[]')
			`, artifactID); err != nil {
				t.Fatalf("store a file version: %v", err)
			}
			plantDelta(t, db, artifactID, 1, 2, `["hello\n"]`, sum[:], 6)
		}},
		{"a missing successor", func(artifactID string) {
			plantDelta(t, db, artifactID, 1, 2, `["hello\n"]`, sum[:], 6)
		}},
	} {
		artifactID := seedDocument(t, db, "COR", "COR-1", 1, fmt.Sprintf("spec-%d", index))
		insertWholeVersion(t, db, artifactID, 1, "hello\n", 1)
		corrupt.plant(artifactID)

		stored, err := versions.Text(ctx, db.Pool, artifactID, 1)
		if !errors.Is(err, versions.ErrCorruptVersion) {
			t.Errorf("%s: versions.Text = (%+v, %v), want ErrCorruptVersion", corrupt.name, stored, err)
			continue
		}
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || pgErr.Code != "XX001" {
			t.Errorf("%s: versions.Text pgErr = %v, want SQLSTATE XX001", corrupt.name, pgErr)
		}
	}
	t.Run("task run refill isolates unreadable text", func(t *testing.T) {
		db := storetest.Open(t)
		earlier := seedDocument(t, db, "COR", "COR-1", 1, "first-plan")
		later := seedDocument(t, db, "COR", "COR-1", 1, "second-plan")
		if later < earlier {
			earlier, later = later, earlier
		}
		const task = ":::plan_task{#review steps=\"tester\"}\nReview the change.\n:::\n"
		for number := 1; number <= 4; number++ {
			insertWholeVersion(t, db, earlier, number, task, 1)
		}
		insertWholeVersion(t, db, earlier, 5, "é\n\n"+task, 1)
		insertWholeVersion(t, db, later, 1, task, 1)
		insertWholeVersion(t, db, later, 2, task, 1)
		convertToDelta(t, db, later, 1, task, task)
		shapeSum := sha256.Sum256([]byte(task))
		plantDelta(t, db, earlier, 2, 3, `{}`, shapeSum[:], len(task))
		invalidUTF8 := []byte{0xc3}
		encodingSum := sha256.Sum256(invalidUTF8)
		plantDelta(t, db, earlier, 4, 5, `[[0,1]]`, encodingSum[:], len(invalidUTF8))
		for _, corrupt := range []struct {
			version int
			code    string
		}{{2, "XX001"}, {4, "22021"}} {
			if _, err := versions.Text(ctx, db.Pool, earlier, corrupt.version); !store.ReadSQLState(err).Is(corrupt.code) {
				t.Fatalf("read corrupt version %d: %v, want SQLSTATE %s", corrupt.version, err, corrupt.code)
			}
		}
		if written, err := store.FillTaskRunStarts(ctx, db.Pool); written != 0 || !store.ReadSQLState(err).Is("XX001", "22021") {
			t.Fatalf("strict fill wrote %d versions and returned %v, want no writes and a reconstruction error", written, err)
		}
		if written, err := store.FillReadableTaskRunStarts(ctx, db.Pool); written != 5 || err != nil {
			t.Fatalf("tolerant fill wrote %d versions and returned %v, want five readable versions", written, err)
		}
		for _, document := range []struct {
			id, want string
		}{
			{earlier, `[{"review": 1}, null, {"review": 3}, null, {"review": 5}]`},
			{later, `[{"review": 1}, {"review": 1}]`},
		} {
			var got string
			if err := db.Pool.QueryRow(ctx, `
				select jsonb_agg(f.task_run_starts order by v.number)::text
				from artifact_versions v left join artifact_version_forms f on f.version_id = v.id
				where v.artifact_id = $1`, document.id).Scan(&got); err != nil || got != document.want {
				t.Errorf("document %s starts = %s, want %s: %v", document.id, got, document.want, err)
			}
		}
		if _, err := db.Pool.Exec(ctx, `alter table artifact_version_forms drop column task_run_starts`); err != nil {
			t.Fatalf("remove the column to test an unrelated database error: %v", err)
		}
		if written, err := store.FillReadableTaskRunStarts(ctx, db.Pool); written != 0 || !store.ReadSQLState(err).Is("42703") {
			t.Fatalf("fill without the column wrote %d versions and returned %v, want undefined column", written, err)
		}
	})
}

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
	metadata, stored, err := versions.Version(ctx, db.Pool, artifactID, 1)
	if err != nil {
		t.Fatalf("Version 1: %v", err)
	}
	if metadata.Number != 1 || !metadata.Named || metadata.Summary == nil || *metadata.Summary != summary ||
		string(metadata.Authors) != storedAuthors(t, db, artifactID, 1) ||
		metadata.Size == nil || *metadata.Size != len(text) || metadata.MIME != nil || metadata.SHA256 != nil ||
		stored.Number != 1 || stored.Text != text || stored.File || stored.SchemaVersion != 2 {
		t.Errorf("Version 1 = %+v (authors %s), %+v, want the named version by alice holding %q", metadata, metadata.Authors, stored, text)
	}

	if _, err := db.Pool.Exec(ctx, `
		insert into artifact_versions (artifact_id, number, content, mime, size, sha256, authors)
		values ($1::uuid, 2, '\x89504e47'::bytea, 'image/png', 4, repeat('0', 64), '[]')
	`, artifactID); err != nil {
		t.Fatalf("store a file version: %v", err)
	}
	metadata, stored, err = versions.Version(ctx, db.Pool, artifactID, 2)
	if err != nil {
		t.Fatalf("Version 2: %v", err)
	}
	if metadata.Number != 2 || metadata.Size != nil || metadata.MIME == nil || *metadata.MIME != "image/png" ||
		string(metadata.Authors) != "[]" || !stored.File || stored.Text != "" {
		t.Errorf("Version 2 = %+v (authors %s), %+v, want a file version of no size and no text", metadata, metadata.Authors, stored)
	}

	insertWholeVersion(t, db, artifactID, 3, "third\n", 1)
	if _, err := db.Pool.Exec(ctx, `update artifact_versions set authors = '{"kind":"user"}' where artifact_id = $1::uuid and number = 3`, artifactID); err != nil {
		t.Fatalf("store authors that are no list: %v", err)
	}
	if metadata, _, err := versions.Version(ctx, db.Pool, artifactID, 3); err != nil || string(metadata.Authors) != storedAuthors(t, db, artifactID, 3) {
		t.Errorf("Version 3 = authors %s, %v, want the authors that are no list as the row stores them", metadata.Authors, err)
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
		string(got.Authors) != storedAuthors(t, db, artifactID, 1) ||
		got.Size == nil || *got.Size != len("first body\n") ||
		docUpdateVersion != 7 ||
		stored.RendererVersion == nil || *stored.RendererVersion != renderer {
		t.Errorf("Newest = %+v, %+v, doc update version %d, unexpected fields", got, stored, docUpdateVersion)
	}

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

func TestInsertWritesTheFormRowInItsOneStatement(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := storetest.Open(t)
	artifactID := seedDocument(t, db, "FRM", "FRM-1", 1, "spec")
	for index, shape := range []struct {
		name   string
		params versions.InsertParams
	}{
		{"values alone", versions.InsertParams{
			Columns: `artifact_id, number, authors`, Values: `$1::uuid, 1, '[]'`}},
		{"a with clause", versions.InsertParams{
			With:    `with slot as (select 2 as number)`,
			Columns: `artifact_id, number, authors`, Values: `$1::uuid, (select number from slot), '[]'`}},
		{"a returning list", versions.InsertParams{
			Columns: `artifact_id, number, authors`, Values: `$1::uuid, 3, '[]'`, Returning: `number`}},
		{"a with clause, a select and a returning list", versions.InsertParams{
			With:    `with slot as (select 4 as number)`,
			Columns: `artifact_id, number, authors`, Values: `$1::uuid, slot.number, '[]'`, From: `slot`, Returning: `number`}},
	} {
		number, schemaVersion := index+1, index+2
		text := fmt.Sprintf("version %d 日本語\n", number)
		params := shape.params
		params.Args, params.Markdown, params.SchemaVersion = []any{artifactID}, text, schemaVersion
		stmt, args, err := versions.Insert(params)
		if err != nil {
			t.Fatalf("%s: Insert: %v", shape.name, err)
		}
		if strings.Contains(stmt, ";") {
			t.Errorf("%s: the statement is more than one: %s", shape.name, stmt)
		}
		if params.Returning != "" {
			var returned int
			if err := db.Pool.QueryRow(ctx, stmt, args...).Scan(&returned); err != nil || returned != number {
				t.Errorf("%s: the statement answered (%d, %v), want the version's number %d", shape.name, returned, err, number)
			}
		} else {
			tag, err := db.Pool.Exec(ctx, stmt, args...)
			if err != nil || tag.RowsAffected() != 1 {
				t.Errorf("%s: the statement answered (%v, %v), want one row written", shape.name, tag, err)
			}
		}
		forms := formRowsOf(t, db, artifactID, number)
		if len(forms) != 1 {
			t.Errorf("%s: version %d has %d form rows, want one", shape.name, number, len(forms))
			continue
		}
		form := forms[0]
		if form.schemaVersion == nil || *form.schemaVersion != schemaVersion || form.textForm != nil || form.deltaBase != nil ||
			form.delta != nil || form.textSHA256 != nil || form.textLength != nil {
			t.Errorf("%s: version %d's form row is %+v, want schema version %d and no delta", shape.name, number, form, schemaVersion)
		}
		stored, err := versions.Text(ctx, db.Pool, artifactID, number)
		if err != nil || stored.Text != text || stored.File || stored.SchemaVersion != schemaVersion {
			t.Errorf("%s: versions.Text = (%+v, %v), want %q at schema version %d", shape.name, stored, err, text, schemaVersion)
		}
	}
}

func TestInsertWritesASpliceOfAnEarlierRowsText(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := storetest.Open(t)
	artifactID := seedDocument(t, db, "SPL", "SPL-1", 1, "spec")
	first, second := "first 日本語 line\nkept\n", "second 日本語 line\nkept\n"
	insertWholeVersion(t, db, artifactID, 1, first, 1)
	insertWholeVersion(t, db, artifactID, 2, second, 1)
	convertToDelta(t, db, artifactID, 1, second, first)
	splice := func(number, previous int, at, cut int, with string) (string, []any, error) {
		return versions.Insert(versions.InsertParams{
			Columns:       "artifact_id, number, authors",
			Values:        "$1::uuid, $2::integer, '[]'::jsonb",
			From:          "artifact_versions previous where previous.artifact_id = $1::uuid and previous.number = $3::integer",
			Args:          []any{artifactID, number, previous},
			Splice:        &versions.Splice{Previous: "previous", At: at, Cut: cut, With: with},
			SchemaVersion: 4,
			TaskRunStarts: map[string]int{"review": 1},
		})
	}
	for _, row := range []struct {
		number, previous int
		at, cut          int
		with, want       string
	}{
		{3, 2, 0, len("second"), "third", "third 日本語 line\nkept\n"},
		{4, 1, len("first "), len("日本語"), "ελληνικά", "first ελληνικά line\nkept\n"},
	} {
		stmt, args, err := splice(row.number, row.previous, row.at, row.cut, row.with)
		if err != nil {
			t.Fatalf("version %d: Insert: %v", row.number, err)
		}
		tag, err := db.Pool.Exec(ctx, stmt, args...)
		if err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("version %d: the splice answered (%v, %v), want one row written", row.number, tag, err)
		}
		stored, err := versions.Text(ctx, db.Pool, artifactID, row.number)
		if err != nil || stored.Text != row.want || stored.File || stored.SchemaVersion != 4 {
			t.Errorf("version %d reads (%+v, %v), want %q at schema version 4", row.number, stored, err, row.want)
		}
		forms := formRowsOf(t, db, artifactID, row.number)
		if len(forms) != 1 || forms[0].schemaVersion == nil || *forms[0].schemaVersion != 4 || forms[0].textForm != nil || forms[0].delta != nil {
			t.Errorf("version %d's form rows are %+v, want one with schema version 4 and no delta", row.number, forms)
		}
		starts, legacy, err := versions.ReadTaskRunStarts(ctx, db.Pool, artifactID, row.number)
		if err != nil || legacy || !maps.Equal(starts, map[string]int{"review": 1}) {
			t.Errorf("version %d's spliced task run starts = %v, legacy %t, error %v; want review starting at 1", row.number, starts, legacy, err)
		}
		var size int
		var hash string
		if err := db.Pool.QueryRow(ctx, `
			select `+versions.DocumentSizeOf("v")+`, `+versions.TextSHA256Of("v")+`
			  from artifact_versions v where v.artifact_id = $1::uuid and v.number = $2
		`, artifactID, row.number).Scan(&size, &hash); err != nil {
			t.Fatalf("version %d: read its size and hash: %v", row.number, err)
		}
		if sum := sha256.Sum256([]byte(row.want)); size != len(row.want) || hash != fmt.Sprintf("%x", sum) {
			t.Errorf("version %d measures %d bytes hashing to %s, want those of %q", row.number, size, hash, row.want)
		}
	}
	stmt, args, err := splice(5, 9, 0, 0, "x")
	if err != nil {
		t.Fatalf("Insert of a splice of a missing version: %v", err)
	}
	if tag, err := db.Pool.Exec(ctx, stmt, args...); err != nil || tag.RowsAffected() != 0 {
		t.Errorf("a splice of a version the document does not hold answered (%v, %v), want no row written", tag, err)
	}
	for name, params := range map[string]versions.InsertParams{
		"a whole text beside a splice": {Columns: "artifact_id, number, authors", Values: "$1::uuid, 6, '[]'", From: "artifact_versions previous",
			Args: []any{artifactID}, Markdown: "whole", Splice: &versions.Splice{Previous: "previous"}, SchemaVersion: 1},
		"a splice with no From": {Columns: "artifact_id, number, authors", Values: "$1::uuid, 6, '[]'",
			Args: []any{artifactID}, Splice: &versions.Splice{Previous: "previous"}, SchemaVersion: 1},
	} {
		if _, _, err := versions.Insert(params); err == nil {
			t.Errorf("Insert of %s was taken, want it refused", name)
		}
	}
}

func TestAVersionRowReadsItsMarkdownWhateverItsFormRowHolds(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := storetest.Open(t)
	artifactID := seedDocument(t, db, "WHL", "WHL-1", 1, "spec")
	insertWholeVersion(t, db, artifactID, 1, "first\n", 1)
	insertWholeVersion(t, db, artifactID, 2, "second\n", 2)
	other := sha256.Sum256([]byte("other\n"))
	if tag, err := db.Pool.Exec(ctx, `
		update artifact_version_forms f
		   set text_form = 2, delta_base = 3, delta = '["other\n"]'::jsonb, text_sha256 = $2, text_length = 6
		  from artifact_versions v
		 where f.version_id = v.id and v.artifact_id = $1::uuid and v.number = 2
	`, artifactID, other[:]); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("record a delta in version 2's form row: (%v, %v)", tag, err)
	}
	convertToDelta(t, db, artifactID, 1, "second\n", "first\n")
	third := "third 日本語\n"
	if _, err := db.Pool.Exec(ctx, `
		insert into artifact_versions (artifact_id, number, markdown, authors) values ($1::uuid, 3, $2, '[]')
	`, artifactID, third); err != nil {
		t.Fatalf("write version 3 with no form row: %v", err)
	}

	stored, err := versions.Texts(ctx, db.Pool, artifactID, []int{1, 2, 3})
	if err != nil {
		t.Fatalf("versions.Texts: %v", err)
	}
	for number, want := range map[int]versions.Stored{
		1: {Number: 1, Text: "first\n", SchemaVersion: 1},
		2: {Number: 2, Text: "second\n", SchemaVersion: 2},
		3: {Number: 3, Text: third},
	} {
		if got := stored[number]; got.Number != want.Number || got.Text != want.Text || got.File || got.SchemaVersion != want.SchemaVersion {
			t.Errorf("version %d reads %+v, want %+v", number, got, want)
		}
	}
	for _, match := range []struct {
		text, matched string
	}{{"second\n", "2"}, {"first\n", "1"}, {third, "3"}, {"other\n", "null"}} {
		matched, newest, err := versions.Match(ctx, db.Pool, artifactID, match.text)
		if err != nil || pointed(matched) != match.matched || pointed(newest) != "3" {
			t.Errorf("Match(%q) = (%s, %s, %v), want (%s, 3, nil)", match.text, pointed(matched), pointed(newest), err, match.matched)
		}
	}
	for number, text := range map[int]string{1: "first\n", 2: "second\n", 3: third} {
		var size, documentSize int
		var document, file bool
		var schemaVersion *int
		var hash string
		if err := db.Pool.QueryRow(ctx, `
			select `+versions.SizeOf("v")+`, `+versions.DocumentSizeOf("v")+`, `+versions.IsDocument("v")+`,
			       `+versions.IsFile("v")+`, `+versions.SchemaVersionOf("v")+`, artifact_version_text_sha256(v.artifact_id, v.number)
			  from artifact_versions v where v.artifact_id = $1::uuid and v.number = $2
		`, artifactID, number).Scan(&size, &documentSize, &document, &file, &schemaVersion, &hash); err != nil {
			t.Fatalf("read version %d through the fragments: %v", number, err)
		}
		sum := sha256.Sum256([]byte(text))
		if size != len(text) || documentSize != len(text) || !document || file || hash != fmt.Sprintf("%x", sum) ||
			(number == 3) != (schemaVersion == nil) {
			t.Errorf("version %d reads through the fragments as size %d, document size %d, document %v, file %v, schema version %s, hash %s; want %q",
				number, size, documentSize, document, file, pointed(schemaVersion), hash, text)
		}
	}
}

func TestIsWholeIsTrueOfTheRowsThatHoldTheirMarkdown(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := storetest.Open(t)
	artifactID := seedDocument(t, db, "WHO", "WHO-1", 1, "spec")
	insertWholeVersion(t, db, artifactID, 1, "first\n", 1)
	insertWholeVersion(t, db, artifactID, 2, "second\n", 1)
	convertToDelta(t, db, artifactID, 1, "second\n", "first\n")
	other := sha256.Sum256([]byte("other\n"))
	if tag, err := db.Pool.Exec(ctx, `
		update artifact_version_forms f
		   set text_form = 2, delta_base = 3, delta = '["other\n"]'::jsonb, text_sha256 = $2, text_length = 6
		  from artifact_versions v
		 where f.version_id = v.id and v.artifact_id = $1::uuid and v.number = 2
	`, artifactID, other[:]); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("record a delta in version 2's form row: (%v, %v)", tag, err)
	}
	if _, err := db.Pool.Exec(ctx, `
		insert into artifact_versions (artifact_id, number, content, mime, size, sha256, authors)
		values ($1::uuid, 3, '\x0102'::bytea, 'application/octet-stream', 2, 'abcd', '[]')
	`, artifactID); err != nil {
		t.Fatalf("store a file version: %v", err)
	}

	for number, want := range map[int]bool{1: false, 2: true, 3: false} {
		var whole bool
		if err := db.Pool.QueryRow(ctx, `
			select `+versions.IsWhole("v")+` from artifact_versions v where v.artifact_id = $1::uuid and v.number = $2
		`, artifactID, number).Scan(&whole); err != nil {
			t.Fatalf("read whether version %d is whole: %v", number, err)
		}
		if whole != want {
			t.Errorf("IsWhole of version %d = %v, want %v", number, whole, want)
		}
	}
	var newestWhole, newestDocument *int
	if err := db.Pool.QueryRow(ctx, `
		select (select v.number from artifact_versions v
		         where v.artifact_id = $1::uuid and `+versions.IsWhole("v")+` order by v.number desc limit 1),
		       (select v.number from artifact_versions v
		         where v.artifact_id = $1::uuid and `+versions.IsDocument("v")+` order by v.number desc limit 1)
	`, artifactID).Scan(&newestWhole, &newestDocument); err != nil {
		t.Fatalf("read the newest whole and the newest document version: %v", err)
	}
	if pointed(newestWhole) != "2" || pointed(newestDocument) != "2" {
		t.Errorf("the newest whole version is %s and the newest document version %s, want 2 and 2", pointed(newestWhole), pointed(newestDocument))
	}
}

func TestDeleteVersionsOfDeletesOneDocumentsVersionsWithTheirFormRows(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := storetest.Open(t)
	gone := seedDocument(t, db, "DEL", "DEL-1", 1, "gone")
	kept := seedDocument(t, db, "DEL", "DEL-1", 1, "kept")
	for _, artifactID := range []string{gone, kept} {
		insertWholeVersion(t, db, artifactID, 1, "one\n", 1)
		insertWholeVersion(t, db, artifactID, 2, "two\n", 1)
		convertToDelta(t, db, artifactID, 1, "two\n", "one\n")
	}
	var goneIDs []string
	rows, err := db.Pool.Query(ctx, `select id::text from artifact_versions where artifact_id = $1::uuid`, gone)
	if err == nil {
		goneIDs, err = pgx.CollectRows(rows, pgx.RowTo[string])
	}
	if err != nil || len(goneIDs) != 2 {
		t.Fatalf("read the ids of the versions to delete: (%v, %v)", goneIDs, err)
	}

	if _, err := db.Pool.Exec(ctx, versions.DeleteVersionsOf, gone); err != nil {
		t.Fatalf("run DeleteVersionsOf: %v", err)
	}

	var goneVersions, goneForms, keptVersions, keptForms int
	if err := db.Pool.QueryRow(ctx, `
		select (select count(*) from artifact_versions where artifact_id = $1::uuid),
		       (select count(*) from artifact_version_forms where version_id = any($2::uuid[])),
		       (select count(*) from artifact_versions where artifact_id = $3::uuid),
		       (select count(*) from artifact_version_forms f join artifact_versions v on v.id = f.version_id where v.artifact_id = $3::uuid)
	`, gone, goneIDs, kept).Scan(&goneVersions, &goneForms, &keptVersions, &keptForms); err != nil {
		t.Fatalf("count what is left: %v", err)
	}
	if goneVersions != 0 || goneForms != 0 || keptVersions != 2 || keptForms != 2 {
		t.Errorf("after the delete the deleted document holds %d versions and %d form rows, the other %d versions and %d form rows; want 0, 0, 2 and 2",
			goneVersions, goneForms, keptVersions, keptForms)
	}
	if stored, err := versions.Text(ctx, db.Pool, kept, 1); err != nil || stored.Text != "one\n" {
		t.Errorf("the other document's delta reads (%+v, %v), want %q", stored, err, "one\n")
	}
}

func TestTaskRunStartsFillPassesAnAlreadyStoredPrefix(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	db := storetest.Open(t)
	document := seedDocument(t, db, "FILL", "FILL-1", 1, "plan")
	const task = ":::plan_task{#review steps=\"tester\"}\nReview the change.\n:::\n"
	if _, err := db.Pool.Exec(ctx, `
		insert into artifact_versions (artifact_id, number, markdown)
		select $1, n, case when n = 1026 then 'No tasks.' else $2 end
		from generate_series(1, 1027) n`, document, task); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Pool.Exec(ctx, `
		insert into artifact_version_forms (version_id, task_run_starts)
		select id, '{"review": 1}' from artifact_versions where artifact_id = $1 and number <= 1024`, document); err != nil {
		t.Fatal(err)
	}
	if filled, err := store.FillTaskRunStarts(ctx, db.Pool); err != nil || filled != 3 {
		t.Fatalf("filled %d versions after the prefix, want three: %v", filled, err)
	}
	var tail string
	if err := db.Pool.QueryRow(ctx, `
		select jsonb_agg(f.task_run_starts order by v.number)::text
		from artifact_versions v join artifact_version_forms f on f.version_id = v.id
		where v.artifact_id = $1 and v.number > 1024`, document).Scan(&tail); err != nil {
		t.Fatal(err)
	}
	if want := `[{"review": 1}, {}, {"review": 1027}]`; tail != want {
		t.Errorf("backfill after the stored prefix = %s, want %s", tail, want)
	}
	if filled, err := store.FillTaskRunStarts(ctx, db.Pool); err != nil || filled != 0 {
		t.Errorf("filled %d already stored versions on the second call, want zero: %v", filled, err)
	}

	if _, err := db.Pool.Exec(ctx, `
		with damaged as (
			update artifact_versions set markdown = ':::unknown'
			where artifact_id = $1 and number = 1024
		)
		update artifact_version_forms f set task_run_starts = null
		from artifact_versions v where v.artifact_id = $1 and v.number = 1025 and v.id = f.version_id`, document); err != nil {
		t.Fatal(err)
	}
	if filled, err := store.FillReadableTaskRunStarts(ctx, db.Pool); err != nil || filled != 1 {
		t.Fatalf("refill after unreadable history wrote %d versions, want one: %v", filled, err)
	}
	if err := db.Pool.QueryRow(ctx, `
		select jsonb_agg(f.task_run_starts order by v.number)::text
		from artifact_versions v join artifact_version_forms f on f.version_id = v.id
		where v.artifact_id = $1 and v.number in (1024, 1025)`, document).Scan(&tail); err != nil {
		t.Fatal(err)
	}
	if want := `[{"review": 1}, {"review": 1025}]`; tail != want {
		t.Errorf("prefilled unreadable version and its refilled successor = %s, want %s", tail, want)
	}
}

func TestTaskRunStartsFillRecomputesPrefilledContinuityAfterUnreadableVersion(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	db := storetest.Open(t)
	document := seedDocument(t, db, "FILL", "FILL-1", 1, "plan")
	const task = ":::plan_task{#review steps=\"tester\"}\nReview the change.\n:::\n"
	if _, err := db.Pool.Exec(ctx, `
		insert into artifact_versions (artifact_id, number, markdown)
		select $1, n, case when n = 128 then ':::unknown' else $2 end
		from generate_series(1, 257) n`, document, task); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Pool.Exec(ctx, `
		insert into artifact_version_forms (version_id, task_run_starts)
		select id, '{"review": 1}' from artifact_versions
		where artifact_id = $1 and number not in (130, 257)`, document); err != nil {
		t.Fatal(err)
	}
	if filled, err := store.FillReadableTaskRunStarts(ctx, db.Pool); err != nil || filled != 2 {
		t.Fatalf("refill after unreadable history wrote %d versions, want two: %v", filled, err)
	}
	var starts string
	if err := db.Pool.QueryRow(ctx, `
		select jsonb_object_agg(v.number, f.task_run_starts -> 'review')::text
		from artifact_versions v left join artifact_version_forms f on f.version_id = v.id
		where v.artifact_id = $1 and v.number in (128, 129, 130, 256, 257)`, document).Scan(&starts); err != nil {
		t.Fatal(err)
	}
	const want = `{"128": 1, "129": 1, "130": 129, "256": 1, "257": 129}`
	if starts != want {
		t.Errorf("starts after a prefilled unreadable version = %s, want %s", starts, want)
	}
}

func TestReadableTaskRunStartsFillNamesAnUnreadableVersionWithoutQuotingIt(t *testing.T) {
	ctx := t.Context()
	db := storetest.Open(t)
	document := seedDocument(t, db, "FILL", "FILL-1", 1, "plan")
	const task = ":::plan_task{#review steps=\"tester\"}\nReview the change.\n:::\n"
	const quoted = "PRIVATE-LINE-CANARY"
	insertWholeVersion(t, db, document, 1, task, 1)
	insertWholeVersion(t, db, document, 2, "<div\tclass=\"note\">"+quoted+"</div>\n\n:::unknown\nHistorical content.\n:::\n", 1)

	var logged bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logged, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })
	if filled, err := store.FillReadableTaskRunStarts(ctx, db.Pool); err != nil || filled != 1 {
		t.Fatalf("the fill wrote %d versions, want the readable one alone: %v", filled, err)
	}
	if !strings.Contains(logged.String(), "artifact="+document+" version=2") {
		t.Errorf("no log line names version 2 of document %s:\n%s", document, logged.String())
	}
	if strings.Contains(logged.String(), quoted) {
		t.Errorf("a log line quotes the unreadable version:\n%s", logged.String())
	}
}

func TestReadableTaskRunStartsRepeatSkipsPrefilledText(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	db := storetest.Open(t)
	document := seedDocument(t, db, "FILL", "FILL-1", 1, "plan")
	const task = ":::plan_task{#review steps=\"tester\"}\nReview the change.\n:::\n"
	insertWholeVersion(t, db, document, 1, task, 1)
	insertWholeVersion(t, db, document, 2, task, 1)
	convertToDelta(t, db, document, 1, task, task)
	insertWholeVersion(t, db, document, 3, "", 1)
	if _, err := db.Pool.Exec(ctx, `
		insert into artifact_versions (artifact_id, number, content, mime, size, sha256, authors)
		values ($1, 4, '\x0102', 'application/octet-stream', 2, 'abcd', '[]')`, document); err != nil {
		t.Fatal(err)
	}

	trace := &storetest.StatementRecorder{}
	traced := storetest.TracedStore(t, db, trace)
	readsBodies := func(statements []string) bool {
		return slices.ContainsFunc(statements, func(sql string) bool {
			return strings.Contains(sql, "artifact_version_text(")
		})
	}
	if filled, err := store.FillReadableTaskRunStarts(ctx, traced.Pool); err != nil || filled != 2 {
		t.Fatalf("first fill wrote %d versions, want two nonempty text versions: %v", filled, err)
	}
	first := trace.Statements()
	if !readsBodies(first) {
		t.Fatal("trace did not observe the first fill reading stored text")
	}

	started := time.Now()
	filled, err := store.FillReadableTaskRunStarts(ctx, traced.Pool)
	t.Logf("repeat fill took %s", time.Since(started))
	if err != nil || filled != 0 {
		t.Fatalf("repeat fill wrote %d versions, want zero: %v", filled, err)
	}
	repeat := trace.Statements()[len(first):]
	if len(repeat) == 0 {
		t.Fatal("trace did not observe the repeat fill checking the database")
	}
	if readsBodies(repeat) {
		t.Error("repeat fill queried stored text with every nonempty text version already filled")
	}
	if filled, err := store.FillTaskRunStarts(ctx, traced.Pool); err != nil || filled != 0 {
		t.Fatalf("strict fill wrote %d versions, want zero: %v", filled, err)
	}
	strict := trace.Statements()[len(first)+len(repeat):]
	if !readsBodies(strict) {
		t.Error("strict fill did not read prefilled stored text before cutover")
	}
}

func TestATaskRunStartsWriteAfterAVersionWithNoStartsStoresNoneAndReadsNoEarlierVersion(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	db := storetest.Open(t)
	document := seedDocument(t, db, "SAVE", "SAVE-1", 1, "plan")
	const task = ":::plan_task{#review steps=\"tester\"}\nReview the change.\n:::\n"
	for number := 1; number <= 3; number++ {
		insertWholeVersion(t, db, document, number, task, 1)
	}
	trace := &storetest.StatementRecorder{}
	traced := storetest.TracedStore(t, db, trace)
	requireOneVersionRead := func(after string) {
		t.Helper()
		var read []string
		for _, sql := range trace.Statements() {
			if strings.Contains(sql, "artifact_versions") {
				read = append(read, sql)
			}
		}
		if len(read) != 1 || strings.Contains(read[0], "artifact_version_text") {
			t.Fatalf("after %s, %d statements ran on artifact_versions, want only the read of version 3's stored starts, which loads no text: %q", after, len(read), read)
		}
	}

	starts, err := versions.TaskRunStartsForWrite(ctx, traced.Pool, document, 4, task, nil)
	if err != nil || starts != nil {
		t.Fatalf("version 4 after version 3, which stores no starts, answers %v and %v, want no starts", starts, err)
	}
	requireOneVersionRead("version 4")

	if empty, err := versions.TaskRunStartsForWrite(ctx, traced.Pool, document, 4, "No tasks.\n", nil); err != nil || empty == nil || len(empty) != 0 {
		t.Fatalf("version 4 with no plan task answers %v and %v, want an empty map", empty, err)
	}
	requireOneVersionRead("version 4 with no plan task")
}

func TestCopyVersionsWritesEachVersionWithItsFormRow(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	created := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	copied := func(t *testing.T, db *store.Store, form versions.Form, artifactID string, numbers ...[]int) {
		t.Helper()
		tx, err := db.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin: %v", err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		for _, batch := range numbers {
			rows := make([][]any, 0, len(batch))
			for _, number := range batch {
				starts := map[string]int{}
				if number == 2 {
					starts["review"] = 1
				}
				row, err := form.CopyRow(fmt.Sprintf("00000000-0000-4000-8000-%012d", number), artifactID, number,
					fmt.Sprintf("version %d\n", number), "[]", false, created.Add(time.Duration(number)*time.Hour), number+1, starts)
				if err != nil {
					t.Fatalf("CopyRow %d: %v", number, err)
				}
				rows = append(rows, row)
			}
			if err := form.CopyVersions(ctx, tx, rows); err != nil {
				t.Fatalf("CopyVersions %v: %v", batch, err)
			}
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatalf("commit: %v", err)
		}
	}

	t.Run("on the head schema", func(t *testing.T) {
		db := storetest.Open(t)
		artifactID := seedDocument(t, db, "CPY", "CPY-1", 1, "spec")
		if _, err := db.Pool.Exec(ctx, `
			create table copied_search_writes (number integer not null);
			create function record_copied_search_write() returns trigger language plpgsql as $$
			begin
				insert into copied_search_writes values (new.number);
				return null;
			end $$;
			create trigger copied_search_write after insert or update on document_search
				for each row execute function record_copied_search_write()
		`); err != nil {
			t.Fatalf("observe copied search writes: %v", err)
		}
		copied(t, db, versions.HeadForm, artifactID, []int{1, 2}, []int{3})
		var writes []int
		if err := db.Pool.QueryRow(ctx, `select array_agg(number order by number) from copied_search_writes`).Scan(&writes); err != nil {
			t.Fatalf("read copied search writes: %v", err)
		}
		if len(writes) != 2 || writes[0] != 2 || writes[1] != 3 {
			t.Errorf("copied versions wrote latest search numbers %v, want [2 3] from the two batches", writes)
		}
		stored, err := versions.Texts(ctx, db.Pool, artifactID, []int{1, 2, 3})
		if err != nil {
			t.Fatalf("versions.Texts: %v", err)
		}
		for number := 1; number <= 3; number++ {
			if got := stored[number]; got.Text != fmt.Sprintf("version %d\n", number) || got.File || got.SchemaVersion != number+1 {
				t.Errorf("version %d reads %+v, want version %d at schema version %d", number, got, number, number+1)
			}
			if forms := formRowsOf(t, db, artifactID, number); len(forms) != 1 || forms[0].schemaVersion == nil ||
				*forms[0].schemaVersion != number+1 || forms[0].textForm != nil {
				t.Errorf("version %d has the form rows %+v, want one at schema version %d with no delta", number, forms, number+1)
			}
		}
		var starts string
		if err := db.Pool.QueryRow(ctx, `
			select f.task_run_starts::text from artifact_version_forms f join artifact_versions v on v.id = f.version_id
			where v.artifact_id = $1 and v.number = 2`, artifactID).Scan(&starts); err != nil || starts != `{"review": 1}` {
			t.Errorf("copied task run starts = %q, %v; want review starting at 1", starts, err)
		}
	})

	t.Run("on the form schema before task run starts", func(t *testing.T) {
		db := storetest.Open(t)
		if _, err := db.Pool.Exec(ctx, `alter table artifact_version_forms drop column if exists task_run_starts`); err != nil {
			t.Fatal(err)
		}
		form, err := versions.ReadForm(ctx, db.Pool)
		if err != nil {
			t.Fatal(err)
		}
		artifactID := seedDocument(t, db, "CPY", "CPY-1", 1, "spec")
		copied(t, db, form, artifactID, []int{1, 2})
		stored, err := form.Texts(ctx, db.Pool, artifactID, []int{1, 2})
		if got := stored[2]; err != nil || got.Text != "version 2\n" || got.SchemaVersion != 3 {
			t.Fatalf("version 2 reads %+v (%v), want the copied text and schema version", got, err)
		}
	})

	t.Run("on the schema before the version form", func(t *testing.T) {
		db := storetest.OpenBeforeVersionForm(t)
		if form, err := versions.ReadForm(ctx, db.Pool); err != nil || form != versions.BaseForm {
			t.Fatalf("ReadForm before the version form = (%+v, %v), want BaseForm", form, err)
		}
		artifactID := seedDocument(t, db, "CPY", "CPY-1", 1, "spec")
		copied(t, db, versions.BaseForm, artifactID, []int{1, 2})
		stored, err := versions.BaseForm.Texts(ctx, db.Pool, artifactID, []int{1, 2})
		if err != nil {
			t.Fatalf("BaseForm.Texts: %v", err)
		}
		for number := 1; number <= 2; number++ {
			if got := stored[number]; got.Text != fmt.Sprintf("version %d\n", number) || got.File || got.SchemaVersion != 0 {
				t.Errorf("version %d reads %+v, want version %d declaring no schema version", number, got, number)
			}
		}
		var forms bool
		if err := db.Pool.QueryRow(ctx, `select to_regclass('artifact_version_forms') is not null`).Scan(&forms); err != nil || forms {
			t.Errorf("the schema before the version form holds artifact_version_forms: (%v, %v)", forms, err)
		}
	})
}
