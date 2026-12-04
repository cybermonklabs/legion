// Package versions is the single Go accessor for artifact_versions text, search vector,
// size, delta and schema-version columns (INFRA-7476).
//
// No other non-test Go package in the module may name artifact_versions.markdown, search,
// text_form, delta, delta_base, text_sha256, text_length or schema_version in SQL. Callers
// either compose the SQL fragments this package returns or use its typed read and write helpers.
//
// This package does not import store, docs, api or model so store's own fills can compose its
// SQL fragments without an import cycle; its database helpers accept a minimal Querier interface
// satisfied by *store.Pool and pgx.Tx alike.
package versions

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// Querier is the minimal pgx query interface that *store.Pool and pgx.Tx both implement.
type Querier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// ErrCorruptVersion is returned when PostgreSQL refuses a stored delta version for integrity or
// chain corruption (SQLSTATE XX001, data_corrupted). The returned error wraps both
// ErrCorruptVersion and the underlying *pgconn.PgError, whose message names the artifact, the
// version and the cause.
var ErrCorruptVersion = errors.New("corrupt stored document version")

// ErrInvalidSchemaVersion is returned when a document version write supplies a schema_version
// below 1 (such as pmdoc.DocumentSince(nil), which is 0).
var ErrInvalidSchemaVersion = errors.New("document version schema_version must be at least 1")

// Form describes whether a database carries the version-form columns (text_form, text_length,
// schema_version) and SQL functions (artifact_version_text, artifact_version_search).
//
// Callers that may run against either the head schema or the previous release's schema (such as
// dispatch-seed --no-migrate and the store fills it invokes) call ReadForm once and emit SQL
// through its methods; callers targeting the head schema alone use the package-level fragments or
// HeadForm directly.
type Form struct {
	hasTextForm bool
}

// HeadForm is the Form of a database carrying the version-form migrations. It requires no
// database read.
var HeadForm = Form{hasTextForm: true}

// BaseForm is the Form of a database before the version-form migrations, where every document
// version is stored whole in markdown and no text_form or schema_version column exists.
var BaseForm = Form{hasTextForm: false}

// HasTextForm reports whether the database holds the version-form columns and SQL functions.
func (f Form) HasTextForm() bool { return f.hasTextForm }

// ReadForm inspects PostgreSQL's catalog to determine whether artifact_versions, as the
// session's search_path resolves the name, has the text_form column.
func ReadForm(ctx context.Context, q Querier) (Form, error) {
	return readForm(ctx, q, "artifact_versions")
}

// ReadFormIn is ReadForm for the artifact_versions of the schema named, whatever the session's
// search_path resolves first. The load test reads the form of public's, the schema it names on
// every Dispatch table it reads (loadtest/README.md).
func ReadFormIn(ctx context.Context, q Querier, schema string) (Form, error) {
	return readForm(ctx, q, pgx.Identifier{schema, "artifact_versions"}.Sanitize())
}

// readForm is the form of the table relation names, BaseForm where no such table is.
func readForm(ctx context.Context, q Querier, relation string) (Form, error) {
	var has bool
	err := q.QueryRow(ctx, `
		select exists (
			select 1
			  from pg_attribute
			 where attrelid = to_regclass($1)
			   and attname = 'text_form'
			   and attnum > 0
			   and not attisdropped
		)`, relation).Scan(&has)
	if err != nil {
		return Form{}, fmt.Errorf("read artifact_versions form from catalog: %w", err)
	}
	return Form{hasTextForm: has}, nil
}

func colPrefix(alias string) string {
	if alias == "" {
		return ""
	}
	return alias + "."
}

// TextOf returns a SQL expression reading the UTF-8 document text of the artifact_versions
// relation aliased as alias (or unqualified when alias is empty), returning null for file rows
// and reconstructing delta chains through artifact_version_text.
func TextOf(alias string) string {
	p := colPrefix(alias)
	return "case when " + p + "text_form is null then " + p + "markdown else artifact_version_text(" +
		p + "markdown, " + p + "text_form, " + p + "artifact_id, " + p + "number) end"
}

// SizeOf returns a SQL expression for the byte size of any version (file or document) without
// reading or reconstructing the version's body.
func SizeOf(alias string) string {
	p := colPrefix(alias)
	return "coalesce(" + p + "size, " + p + "text_length, octet_length(" + p + "markdown))"
}

// DocumentSizeOf returns a SQL expression for the UTF-8 byte length of a document version's text,
// or null for a file version, without reading or reconstructing the body.
func DocumentSizeOf(alias string) string {
	p := colPrefix(alias)
	return "coalesce(" + p + "text_length, octet_length(" + p + "markdown))"
}

// SearchOf returns a SQL expression reading the stored search tsvector of the artifact_versions
// relation aliased as alias through artifact_version_search.
func SearchOf(alias string) string {
	return "artifact_version_search(" + colPrefix(alias) + "search)"
}

// SearchSizeOf returns a SQL expression for the stored byte size of a version's search vector.
func SearchSizeOf(alias string) string {
	return "pg_column_size(" + colPrefix(alias) + "search)"
}

// IsDocument returns a SQL boolean predicate true for document version rows (whole or delta) and
// false for file version rows.
func IsDocument(alias string) string {
	p := colPrefix(alias)
	return "(" + p + "markdown is not null or " + p + "text_form is not null)"
}

// IsFile returns a SQL boolean predicate true only for file version rows (neither markdown nor
// delta).
func IsFile(alias string) string {
	p := colPrefix(alias)
	return "(" + p + "markdown is null and " + p + "text_form is null)"
}

// SchemaVersionOf returns a SQL expression for the row's declared schema_version column.
func SchemaVersionOf(alias string) string {
	return colPrefix(alias) + "schema_version"
}

// TextOf returns the text expression matching f's schema.
func (f Form) TextOf(alias string) string {
	if f.hasTextForm {
		return TextOf(alias)
	}
	return colPrefix(alias) + "markdown"
}

// SizeOf returns the size expression matching f's schema.
func (f Form) SizeOf(alias string) string {
	if f.hasTextForm {
		return SizeOf(alias)
	}
	p := colPrefix(alias)
	return "coalesce(" + p + "size, octet_length(" + p + "markdown))"
}

// DocumentSizeOf returns the document byte-length expression matching f's schema.
func (f Form) DocumentSizeOf(alias string) string {
	if f.hasTextForm {
		return DocumentSizeOf(alias)
	}
	return "octet_length(" + colPrefix(alias) + "markdown)"
}

// SearchOf returns the search-vector expression matching f's schema.
func (f Form) SearchOf(alias string) string {
	if f.hasTextForm {
		return SearchOf(alias)
	}
	return colPrefix(alias) + "search"
}

// SearchSizeOf returns the search-vector stored size expression matching f's schema.
func (f Form) SearchSizeOf(alias string) string {
	return SearchSizeOf(alias)
}

// SchemaVersionOf returns the expression of the row's declared schema version matching f's
// schema: the schema_version column, or null on a schema that has none, where no row declares one.
func (f Form) SchemaVersionOf(alias string) string {
	if f.hasTextForm {
		return SchemaVersionOf(alias)
	}
	return "null::integer"
}

// IsDocument returns the document-row predicate matching f's schema.
func (f Form) IsDocument(alias string) string {
	if f.hasTextForm {
		return IsDocument(alias)
	}
	return "(" + colPrefix(alias) + "markdown is not null)"
}

// IsFile returns the file-row predicate matching f's schema.
func (f Form) IsFile(alias string) string {
	if f.hasTextForm {
		return IsFile(alias)
	}
	return "(" + colPrefix(alias) + "markdown is null)"
}

// CopyColumns returns the artifact_versions column list for bulk COPY of whole document versions
// on f's schema (used by dispatch-seed).
func (f Form) CopyColumns() []string {
	if f.hasTextForm {
		return []string{"id", "artifact_id", "number", "markdown", "authors", "named", "created_at", "schema_version"}
	}
	return []string{"id", "artifact_id", "number", "markdown", "authors", "named", "created_at"}
}

// CopyRow builds one bulk COPY row matching f.CopyColumns(). On a schema holding schema_version,
// schemaVersion must be at least 1.
func (f Form) CopyRow(id, artifactID string, number int, markdown, authors string, named bool, createdAt time.Time, schemaVersion int) ([]any, error) {
	if f.hasTextForm {
		if schemaVersion < 1 {
			return nil, fmt.Errorf("%w: got %d", ErrInvalidSchemaVersion, schemaVersion)
		}
		return []any{id, artifactID, number, markdown, authors, named, createdAt, schemaVersion}, nil
	}
	return []any{id, artifactID, number, markdown, authors, named, createdAt}, nil
}

// CopyColumns returns the head schema's bulk COPY column list.
func CopyColumns() []string { return HeadForm.CopyColumns() }

// CopyRow builds one bulk COPY row for the head schema.
func CopyRow(id, artifactID string, number int, markdown, authors string, named bool, createdAt time.Time, schemaVersion int) ([]any, error) {
	return HeadForm.CopyRow(id, artifactID, number, markdown, authors, named, createdAt, schemaVersion)
}

// Stored is one version row read through the accessor.
// File is true when the row holds a file version rather than document text.
// SchemaVersion is 0 when the row records no schema version.
type Stored struct {
	Number          int
	Text            string
	File            bool
	SchemaVersion   int
	RendererVersion *int
}

// Admit admits the version by the schema version it declares (pmdoc.AdmitDeclared), which every
// branch that parses stored version text with a parse that can refuse calls first: a version that
// declares one this build does not read is refused as an element it does not know, before any
// parse, and a version that declares none is left to its parse.
func (s Stored) Admit() error {
	return pmdoc.AdmitDeclared(s.SchemaVersion)
}

// NewestRow is the newest version row of an artifact, holding both its Stored fields and the
// metadata, size, doc_update_version and render stamp that docs.latestVersion and docs.storedText
// read.
type NewestRow struct {
	Stored
	Named            bool
	Summary          *string
	Authors          []byte
	CreatedAt        time.Time
	Size             *int
	DocUpdateVersion int64
	HeadVersion      *int64
	DocUpdateRow     *string
	DocumentToken    *string
}

func wrapReadError(err error) error {
	if err == nil {
		return nil
	}
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "XX001" {
		return fmt.Errorf("%w: %w", ErrCorruptVersion, err)
	}
	return err
}

// Text reads version number of artifactID. It returns pgx.ErrNoRows when no such row exists, and
// wraps SQLSTATE XX001 in ErrCorruptVersion.
func Text(ctx context.Context, q Querier, artifactID string, number int) (Stored, error) {
	var row Stored
	var text *string
	err := q.QueryRow(ctx, `
		select v.number,
		       `+TextOf("v")+`,
		       `+IsFile("v")+`,
		       coalesce(`+SchemaVersionOf("v")+`, 0),
		       v.renderer_version
		  from artifact_versions v
		 where v.artifact_id = $1::uuid and v.number = $2
	`, artifactID, number).Scan(&row.Number, &text, &row.File, &row.SchemaVersion, &row.RendererVersion)
	if err != nil {
		return Stored{}, wrapReadError(err)
	}
	if text != nil {
		row.Text = *text
	}
	return row, nil
}

// Texts reads the requested version numbers of artifactID in one query, keyed by version number.
// Missing version numbers are omitted from the returned map.
func Texts(ctx context.Context, q Querier, artifactID string, numbers []int) (map[int]Stored, error) {
	if len(numbers) == 0 {
		return map[int]Stored{}, nil
	}
	rows, err := q.Query(ctx, `
		select v.number,
		       `+TextOf("v")+`,
		       `+IsFile("v")+`,
		       coalesce(`+SchemaVersionOf("v")+`, 0),
		       v.renderer_version
		  from artifact_versions v
		 where v.artifact_id = $1::uuid and v.number = any($2::int[])
	`, artifactID, numbers)
	if err != nil {
		return nil, wrapReadError(err)
	}
	defer rows.Close()
	out := make(map[int]Stored, len(numbers))
	for rows.Next() {
		var row Stored
		var text *string
		if err := rows.Scan(&row.Number, &text, &row.File, &row.SchemaVersion, &row.RendererVersion); err != nil {
			return nil, wrapReadError(err)
		}
		if text != nil {
			row.Text = *text
		}
		out[row.Number] = row
	}
	if err := rows.Err(); err != nil {
		return nil, wrapReadError(err)
	}
	return out, nil
}

// TextsByID reads stored versions across artifacts by their artifact_versions.id UUIDs, keyed by
// id string. Missing ids are omitted from the returned map.
func TextsByID(ctx context.Context, q Querier, ids []string) (map[string]Stored, error) {
	if len(ids) == 0 {
		return map[string]Stored{}, nil
	}
	rows, err := q.Query(ctx, `
		select v.id::text,
		       v.number,
		       `+TextOf("v")+`,
		       `+IsFile("v")+`,
		       coalesce(`+SchemaVersionOf("v")+`, 0),
		       v.renderer_version
		  from artifact_versions v
		 where v.id = any($1::uuid[])
	`, ids)
	if err != nil {
		return nil, wrapReadError(err)
	}
	defer rows.Close()
	out := make(map[string]Stored, len(ids))
	for rows.Next() {
		var id string
		var row Stored
		var text *string
		if err := rows.Scan(&id, &row.Number, &text, &row.File, &row.SchemaVersion, &row.RendererVersion); err != nil {
			return nil, wrapReadError(err)
		}
		if text != nil {
			row.Text = *text
		}
		out[id] = row
	}
	if err := rows.Err(); err != nil {
		return nil, wrapReadError(err)
	}
	return out, nil
}

// Newest reads the highest-numbered version row of artifactID with its text, size, metadata,
// doc_update_version, render stamp and schema version.
func Newest(ctx context.Context, q Querier, artifactID string) (NewestRow, error) {
	var row NewestRow
	var text *string
	err := q.QueryRow(ctx, `
		select v.number,
		       `+TextOf("v")+`,
		       `+IsFile("v")+`,
		       coalesce(`+SchemaVersionOf("v")+`, 0),
		       v.renderer_version,
		       v.named,
		       v.summary,
		       v.authors,
		       v.created_at,
		       `+SizeOf("v")+`,
		       v.doc_update_version,
		       v.head_version,
		       v.doc_update_row,
		       v.document_token
		  from artifact_versions v
		 where v.artifact_id = $1::uuid
		 order by v.number desc
		 limit 1
	`, artifactID).Scan(
		&row.Number, &text, &row.File, &row.SchemaVersion, &row.RendererVersion,
		&row.Named, &row.Summary, &row.Authors, &row.CreatedAt,
		&row.Size, &row.DocUpdateVersion, &row.HeadVersion, &row.DocUpdateRow, &row.DocumentToken,
	)
	if err != nil {
		return NewestRow{}, wrapReadError(err)
	}
	if text != nil {
		row.Text = *text
	}
	return row, nil
}

// Match returns the highest version number of artifactID whose document text equals text:
// whole rows are compared by markdown = text, and delta rows by text_length and text_sha256
// without reconstructing the delta chain. File rows never match.
func Match(ctx context.Context, q Querier, artifactID, text string) (number int, found bool, err error) {
	sum := sha256.Sum256([]byte(text))
	err = q.QueryRow(ctx, `
		select v.number
		  from artifact_versions v
		 where v.artifact_id = $1::uuid
		   and ((v.text_form is null and v.markdown = $2)
		     or (v.text_form = 2 and v.text_length = $3 and v.text_sha256 = $4))
		 order by v.number desc
		 limit 1
	`, artifactID, text, len(text), sum[:]).Scan(&number)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, wrapReadError(err)
	}
	return number, true, nil
}

// InsertParams describes the insert of one document version stored whole. The caller names the
// columns it writes and the SQL of each one's value, which reads the caller's own arguments as $1
// to $n (Args). Insert adds the two columns only this package names, the version's text
// (markdown) and the schema version that reads it (schema_version), as the two parameters after
// the caller's, so a caller's statement is the one it wrote before this package existed with one
// more column.
type InsertParams struct {
	// With is the `with` clause the statement opens with, "" for none.
	With string
	// Columns are the columns the caller writes, comma separated, and Values the SQL of each one's
	// value, in the same order.
	Columns string
	Values  string
	// From makes the statement an `insert ... select`: Values is its select list and From what
	// follows `from`. "" writes `values (...)`.
	From string
	// Returning is the statement's `returning` list, "" for none.
	Returning string
	// Args are the caller's arguments, $1 to $n.
	Args []any
	// Markdown is the version's whole text.
	Markdown string
	// SchemaVersion is pmdoc.DocumentSince of the tree Markdown is the rendering of.
	SchemaVersion int
}

// Insert builds the SQL statement and argument slice for inserting one whole-text document
// version row into artifact_versions. It refuses a SchemaVersion below 1 so an unparsed or nil
// tree's DocumentSince (0) is never stored.
func Insert(p InsertParams) (string, []any, error) {
	if p.SchemaVersion < 1 {
		return "", nil, fmt.Errorf("%w: got %d", ErrInvalidSchemaVersion, p.SchemaVersion)
	}
	args := make([]any, 0, len(p.Args)+2)
	args = append(append(args, p.Args...), p.Markdown, p.SchemaVersion)
	text := ", $" + strconv.Itoa(len(p.Args)+1) + ", $" + strconv.Itoa(len(p.Args)+2)

	var statement strings.Builder
	if p.With != "" {
		statement.WriteString(p.With)
		statement.WriteString("\n")
	}
	statement.WriteString("insert into artifact_versions (")
	statement.WriteString(p.Columns)
	statement.WriteString(", markdown, schema_version)\n")
	if p.From == "" {
		statement.WriteString("values (")
		statement.WriteString(p.Values)
		statement.WriteString(text)
		statement.WriteString(")")
	} else {
		statement.WriteString("select ")
		statement.WriteString(p.Values)
		statement.WriteString(text)
		statement.WriteString(" from ")
		statement.WriteString(p.From)
	}
	if p.Returning != "" {
		statement.WriteString("\nreturning ")
		statement.WriteString(p.Returning)
	}
	return statement.String(), args, nil
}
