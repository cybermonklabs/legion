// Package versions is the single Go accessor for a document version's text: the markdown, search
// vector and size columns of artifact_versions, and the version's form row in
// artifact_version_forms, keyed by the version row's id, which holds its delta, the byte length
// and SHA-256 of its text, and the schema version that reads it.
//
// A version row whose markdown is not null is a whole row: its text is its markdown, whatever its
// form row holds. One whose markdown is null and whose form row holds text_form 2 is a delta row:
// its text is its delta applied, along the chain of the versions after it, to the next whole row.
// One whose markdown is null with no form row, or with a form row whose text_form is null, is a
// file version. A version row with no form row records no schema version.
//
// No other non-test Go package in the module may name artifact_versions.markdown or search, or the
// table artifact_version_forms, in SQL. Callers either compose the SQL fragments this package
// returns or use its typed read and write helpers.
//
// This package does not import store, docs, api or model, so store's own fills can compose its
// SQL fragments with no import cycle, and a read of a version answers Metadata, from which its
// caller builds the model's version. Its database helpers accept a minimal Querier interface
// satisfied by *store.Pool and pgx.Tx alike.
package versions

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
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

// ErrInvalidSchemaVersion is returned when a document version write supplies a schema version
// below 1 (such as pmdoc.DocumentSince(nil), which is 0).
var ErrInvalidSchemaVersion = errors.New("document version schema_version must be at least 1")

// CheckSchemaVersion refuses a schema version below 1 (ErrInvalidSchemaVersion), so an unparsed
// or nil tree's DocumentSince (0) is never stored. It is the one bound of both writers of a
// version's form row, Insert and Form.CopyRow, and the bound the CHECK
// artifact_version_forms_shape holds.
func CheckSchemaVersion(schemaVersion int) error {
	if schemaVersion < 1 {
		return fmt.Errorf("%w: got %d", ErrInvalidSchemaVersion, schemaVersion)
	}
	return nil
}

// CheckTransactionInserts refuses tx unless its only writes of the version tables are inserts calls
// of Insert: each call inserts one row in artifact_versions and one in artifact_version_forms, so in
// the transaction's counts (pg_stat_xact_user_tables) each table holds exactly inserts inserted
// rows and no updated or deleted one. The view counts nothing while track_counts is off, so it
// refuses tx then too. Its precondition is that tx ran no TRUNCATE of either table, which resets
// those counts, and no ALTER that rewrites one, which they do not count. The view also holds what an
// earlier transaction on tx's connection left unsent to the statistics, which can only refuse a
// transaction, never pass one. It guards a caller's own statements, not SQL written to evade it,
// such as a set_config of track_counts inside an insert.
func CheckTransactionInserts(ctx context.Context, tx pgx.Tx, inserts int) error {
	var counting string
	if err := tx.QueryRow(ctx, `select current_setting('track_counts')`).Scan(&counting); err != nil {
		return fmt.Errorf("read whether the server counts the transaction's writes (track_counts): %w", err)
	}
	if counting != "on" {
		return fmt.Errorf("the version tables' writes cannot be checked: track_counts is %s, so the server counts no writes", counting)
	}
	rows, err := tx.Query(ctx, `
		select c.relname::text, coalesce(s.n_tup_ins, 0), coalesce(s.n_tup_upd, 0), coalesce(s.n_tup_del, 0)
		  from pg_class c
		  left join pg_stat_xact_user_tables s on s.relid = c.oid
		 where c.oid in ('public.artifact_versions'::regclass, 'public.artifact_version_forms'::regclass)
		 order by c.relname`)
	if err != nil {
		return fmt.Errorf("read the transaction's writes of the version tables: %w", err)
	}
	type writes struct {
		table                      string
		inserted, updated, deleted int64
	}
	tables, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (writes, error) {
		var w writes
		err := row.Scan(&w.table, &w.inserted, &w.updated, &w.deleted)
		return w, err
	})
	if err != nil {
		return fmt.Errorf("read the transaction's writes of the version tables: %w", err)
	}
	for _, w := range tables {
		if w.inserted != int64(inserts) || w.updated != 0 || w.deleted != 0 {
			return fmt.Errorf("%s was written outside Insert: the transaction's counts there are %d inserted, %d updated and %d deleted, where %d versions written through Insert make %d inserts and nothing else",
				w.table, w.inserted, w.updated, w.deleted, inserts, inserts)
		}
	}
	return nil
}

// Form describes whether a database carries the version-form migrations: the table
// artifact_version_forms and the SQL functions artifact_version_text and artifact_version_search.
//
// Callers that may run against either the head schema or the previous release's schema (such as
// dispatch-seed --no-migrate and the store fills it invokes) call ReadForm once and emit SQL
// through its methods; callers targeting the head schema alone use the package-level fragments or
// HeadForm directly.
//
// The zero Form names neither schema, so a caller that leaves a Form unset is refused rather than
// read as either: Texts, CopyRow and CopyVersions answer an error, and every other method panics
// with it.
type Form struct {
	schema formSchema
}

// formSchema is the schema a Form names. Its zero value, noSchema, is the zero Form's, which names
// none.
type formSchema uint8

const (
	noSchema formSchema = iota
	baseSchema
	headSchema
)

// errUnsetForm is how every operation of the zero Form refuses it.
var errUnsetForm = errors.New("versions: the zero Form names no schema. Use HeadForm, BaseForm or the Form ReadForm answers")

// HeadForm is the Form of a database carrying the version-form migrations. It requires no
// database read.
var HeadForm = Form{schema: headSchema}

// BaseForm is the Form of a database before the version-form migrations, where every document
// version is stored whole in markdown and no artifact_version_forms table exists.
var BaseForm = Form{schema: baseSchema}

// head reports whether f is HeadForm rather than BaseForm, and panics with errUnsetForm for the
// zero Form.
func (f Form) head() bool {
	switch f.schema {
	case headSchema:
		return true
	case baseSchema:
		return false
	}
	panic(errUnsetForm)
}

// HasTextForm reports whether the database holds the version-form table and SQL functions.
func (f Form) HasTextForm() bool { return f.head() }

// ReadForm inspects PostgreSQL's catalog to determine whether the table artifact_version_forms,
// as the session's search_path resolves the name, exists. Beside an error it answers the zero
// Form.
func ReadForm(ctx context.Context, q Querier) (Form, error) {
	return readForm(ctx, q, "artifact_version_forms")
}

// ReadFormIn is ReadForm for the artifact_version_forms of the schema named, whatever the
// session's search_path resolves first. The load test reads the form of public's, the schema it
// names on every Dispatch table it reads (loadtest/README.md).
func ReadFormIn(ctx context.Context, q Querier, schema string) (Form, error) {
	return readForm(ctx, q, pgx.Identifier{schema, "artifact_version_forms"}.Sanitize())
}

// readForm is HeadForm where relation names a table, BaseForm where no such table is.
func readForm(ctx context.Context, q Querier, relation string) (Form, error) {
	var has bool
	err := q.QueryRow(ctx, `
		select exists (
			select 1
			  from pg_class
			 where oid = to_regclass($1)
			   and relkind in ('r', 'p')
		)`, relation).Scan(&has)
	if err != nil {
		return Form{}, fmt.Errorf("read artifact_version_forms from catalog: %w", err)
	}
	if has {
		return HeadForm, nil
	}
	return BaseForm, nil
}

func colPrefix(alias string) string {
	if alias == "" {
		return ""
	}
	return alias + "."
}

// formRowOf is the from and where of a correlated subquery that reads the form row of the
// artifact_versions row aliased alias (or unqualified when alias is empty), aliased version_form,
// by the version row's id. It names public's table, so a read at a past time, whose WITH list
// binds each shadowed table's name (asof.Shadows), still reads the present table.
func formRowOf(alias string) string {
	return "from public.artifact_version_forms version_form where version_form.version_id = " + colPrefix(alias) + "id"
}

// TextOf returns a SQL expression reading the UTF-8 document text of the artifact_versions
// relation aliased as alias (or unqualified when alias is empty): the row's markdown where it holds
// one, else artifact_version_text, which reconstructs a delta row's chain and answers null for a
// file row.
func TextOf(alias string) string {
	p := colPrefix(alias)
	return "case when " + p + "markdown is not null then " + p + "markdown else artifact_version_text(" +
		p + "artifact_id, " + p + "number) end"
}

// SizeOf returns a SQL expression for the byte size of any version (file or document) without
// reading or reconstructing the version's body: the row's size, else its markdown's length, else
// the text length its form row records.
func SizeOf(alias string) string {
	p := colPrefix(alias)
	return "coalesce(" + p + "size, octet_length(" + p + "markdown), (select version_form.text_length " + formRowOf(alias) + "))"
}

// DocumentSizeOf returns a SQL expression for the UTF-8 byte length of a document version's text,
// or null for a file version, without reading or reconstructing the body.
func DocumentSizeOf(alias string) string {
	p := colPrefix(alias)
	return "coalesce(octet_length(" + p + "markdown), (select version_form.text_length " + formRowOf(alias) + "))"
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

// SetSearch returns the assignment, for the set list of an update of artifact_versions, that
// stores value, a SQL expression, as the row's search vector. The artifact_versions_search trigger
// runs on inserts and updates of markdown, so a search-only update keeps the supplied vector.
func SetSearch(value string) string {
	return "search = " + value
}

// IsDocument returns a SQL boolean predicate true for document version rows (whole or delta) and
// false for file version rows: the row holds markdown, or its form row records a text form.
func IsDocument(alias string) string {
	return "(" + colPrefix(alias) + "markdown is not null or exists (select " + formRowOf(alias) +
		" and version_form.text_form is not null))"
}

// IsFile returns a SQL boolean predicate true only for file version rows: the row holds no
// markdown, and no form row of it records a text form.
func IsFile(alias string) string {
	return "(" + colPrefix(alias) + "markdown is null and not exists (select " + formRowOf(alias) +
		" and version_form.text_form is not null))"
}

// IsWhole returns a SQL boolean predicate true only for whole version rows, those whose markdown
// holds their text, and false for delta and file version rows. It reads the version row alone and
// no form row. A document's newest document version is always whole: a delta row's text is its
// delta applied to the version after it, so every chain ends at a whole row of a higher number.
// So a read of a document's newest document version may select the newest whole row in place of
// the newest IsDocument row, and its text through TextOf is then the row's markdown, so the read
// reads no form row: the question map (refs.documentQuestions), whose cached answers move only on
// writes to the tables its triggers watch, and artifact_version_forms is not one, reads it so.
func IsWhole(alias string) string {
	return "(" + colPrefix(alias) + "markdown is not null)"
}

// SchemaVersionOf returns a SQL expression for the schema version the row's form row records,
// null where the row has no form row or its form row records none.
func SchemaVersionOf(alias string) string {
	return "(select version_form.schema_version " + formRowOf(alias) + ")"
}

// TextOf returns the text expression matching f's schema.
func (f Form) TextOf(alias string) string {
	if f.head() {
		return TextOf(alias)
	}
	return colPrefix(alias) + "markdown"
}

// SizeOf returns the size expression matching f's schema.
func (f Form) SizeOf(alias string) string {
	if f.head() {
		return SizeOf(alias)
	}
	p := colPrefix(alias)
	return "coalesce(" + p + "size, octet_length(" + p + "markdown))"
}

// DocumentSizeOf returns the document byte-length expression matching f's schema.
func (f Form) DocumentSizeOf(alias string) string {
	if f.head() {
		return DocumentSizeOf(alias)
	}
	return "octet_length(" + colPrefix(alias) + "markdown)"
}

// SearchOf returns the search-vector expression matching f's schema.
func (f Form) SearchOf(alias string) string {
	if f.head() {
		return SearchOf(alias)
	}
	return colPrefix(alias) + "search"
}

// SchemaVersionOf returns the expression of the row's declared schema version matching f's
// schema: the schema version its form row records, or null on a schema that has no form rows,
// where no row declares one.
func (f Form) SchemaVersionOf(alias string) string {
	if f.head() {
		return SchemaVersionOf(alias)
	}
	return "null::integer"
}

// IsDocument returns the document-row predicate matching f's schema.
func (f Form) IsDocument(alias string) string {
	if f.head() {
		return IsDocument(alias)
	}
	return "(" + colPrefix(alias) + "markdown is not null)"
}

// CopyColumns returns the column list of the rows of a bulk write of whole document versions on
// f's schema (CopyRow, CopyVersions; used by dispatch-seed): the version row's columns, and on the
// head schema the schema version its form row records.
func (f Form) CopyColumns() []string {
	if f.head() {
		return []string{"id", "artifact_id", "number", "markdown", "authors", "named", "created_at", "schema_version"}
	}
	return []string{"id", "artifact_id", "number", "markdown", "authors", "named", "created_at"}
}

// CopyRow builds one row of a bulk write matching f.CopyColumns().
func (f Form) CopyRow(id, artifactID string, number int, markdown, authors string, named bool, createdAt time.Time, schemaVersion int) ([]any, error) {
	if f.schema == noSchema {
		return nil, errUnsetForm
	}
	if f.head() {
		if err := CheckSchemaVersion(schemaVersion); err != nil {
			return nil, err
		}
		return []any{id, artifactID, number, markdown, authors, named, createdAt, schemaVersion}, nil
	}
	return []any{id, artifactID, number, markdown, authors, named, createdAt}, nil
}

// Copier is what a bulk write of versions (Form.CopyVersions) runs its statements on: a
// transaction, which pgx.Tx is.
type Copier interface {
	Exec(ctx context.Context, sql string, arguments ...any) (pgconn.CommandTag, error)
	CopyFrom(ctx context.Context, tableName pgx.Identifier, columnNames []string, rowSrc pgx.CopyFromSource) (int64, error)
}

// makeCopiedVersions makes the temporary table artifact_versions_copied, which a bulk write on the
// head schema copies its rows into, with CopyColumns' columns. The table is dropped at the commit
// of the transaction that made it, and each bulk write empties it as it writes its rows
// (writeCopiedVersions), so one transaction runs as many bulk writes as it needs.
const makeCopiedVersions = `
	create temporary table if not exists artifact_versions_copied (
		id uuid, artifact_id uuid, number integer, markdown text, authors jsonb, named boolean,
		created_at timestamptz, schema_version integer
	) on commit drop`

// writeCopiedVersions moves the rows of artifact_versions_copied into artifact_versions with the
// form row of each, in one statement: the version rows' insert and their form rows' insert, which
// reads the version rows the first wrote.
const writeCopiedVersions = `
	with copied as (
		delete from pg_temp.artifact_versions_copied returning *
	), written as (
		insert into artifact_versions (id, artifact_id, number, markdown, authors, named, created_at)
		select id, artifact_id, number, markdown, authors, named, created_at from copied
		returning id
	)
	insert into public.artifact_version_forms (version_id, schema_version)
	select copied.id, copied.schema_version from copied join written on written.id = copied.id`

// CopyVersions writes rows, each built by CopyRow, as whole document versions in tx. On the head
// schema each version row and its form row are written in one statement: the rows are copied into
// a temporary table (makeCopiedVersions), and one statement inserts the version rows and the
// form rows that depend on them (writeCopiedVersions). On the schema before the version form,
// which has no form table, the rows are copied into artifact_versions alone. The zero Form is
// refused before any write.
func (f Form) CopyVersions(ctx context.Context, tx Copier, rows [][]any) error {
	if f.schema == noSchema {
		return errUnsetForm
	}
	if !f.head() {
		if _, err := tx.CopyFrom(ctx, pgx.Identifier{"artifact_versions"}, f.CopyColumns(), pgx.CopyFromRows(rows)); err != nil {
			return fmt.Errorf("copy the version rows: %w", err)
		}
		return nil
	}
	if _, err := tx.Exec(ctx, makeCopiedVersions); err != nil {
		return fmt.Errorf("make the table the version rows are copied into: %w", err)
	}
	if _, err := tx.CopyFrom(ctx, pgx.Identifier{"pg_temp", "artifact_versions_copied"}, f.CopyColumns(), pgx.CopyFromRows(rows)); err != nil {
		return fmt.Errorf("copy the version rows: %w", err)
	}
	if _, err := tx.Exec(ctx, writeCopiedVersions); err != nil {
		return fmt.Errorf("write the copied version rows with their form rows: %w", err)
	}
	return nil
}

// DeleteVersionsOf is the statement that deletes every version of document $1 with the form row
// of each, in one statement: no foreign key ties a form row to its version row
// (20261222010748_artifact_versions_text_form), so a delete of the version rows alone would leave
// their form rows.
const DeleteVersionsOf = `
	with gone as (delete from artifact_versions where artifact_id = $1 returning id)
	delete from public.artifact_version_forms version_form using gone where version_form.version_id = gone.id`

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

// Tree is the version's text read back into a tree as every parse of a stored version reads it:
// admitted first by the schema version it declares (Admit), so a declaration this build does not
// read is refused before any parse, then parsed as a rendering (pmdoc.ParseRendering). Its error is
// pmdoc's. A file version's Text is empty, so a caller tells a file version apart before it asks.
func (s Stored) Tree() (*pmdoc.Node, error) {
	if err := s.Admit(); err != nil {
		return nil, err
	}
	return pmdoc.ParseRendering(s.Text)
}

// storedColumns is the select list of a Stored row of artifact_versions aliased v on the head
// schema (HeadForm.storedColumns), in the order scanStored reads it.
var storedColumns = HeadForm.storedColumns()

// storedColumns is the select list of a Stored row of artifact_versions aliased v on f's schema, in
// the order scanStored reads it: the number, the text (Form.TextOf), whether the row holds a file,
// which is a row that holds no document text (not Form.IsDocument), the schema version it
// declares, 0 for none (Form.SchemaVersionOf), and the renderer version.
func (f Form) storedColumns() string {
	return `v.number, ` + f.TextOf("v") + `, not ` + f.IsDocument("v") + `, coalesce(` + f.SchemaVersionOf("v") + `, 0), v.renderer_version`
}

// versionColumns is the select list of a version row: storedColumns and then the metadata a read
// of the version answers beside its text, in the order scanVersion reads it.
var versionColumns = storedColumns + `, v.named, v.summary, v.authors, v.created_at, v.mime, v.sha256`

// Metadata is what a read of a version row answers beside its text: its number, whether it is
// named, its summary, its authors as the JSON the row stores, undecoded, when it was written, and
// its MIME type, SHA-256 and size. A caller decodes Authors into its own type of actor.
type Metadata struct {
	Number    int
	Named     bool
	Summary   *string
	Authors   json.RawMessage
	CreatedAt time.Time
	MIME      *string
	SHA256    *string
	Size      *int
}

// scanStored reads storedColumns from row; extra receives the columns after them.
func scanStored(row pgx.Row, extra ...any) (Stored, error) {
	var stored Stored
	var text *string
	targets := make([]any, 0, 5+len(extra))
	targets = append(targets, &stored.Number, &text, &stored.File, &stored.SchemaVersion, &stored.RendererVersion)
	targets = append(targets, extra...)
	if err := row.Scan(targets...); err != nil {
		return Stored{}, WrapReadError(err)
	}
	if text != nil {
		stored.Text = *text
	}
	return stored, nil
}

// scanVersion reads versionColumns from row: the version's Metadata, its authors undecoded and its
// Size left nil, and its Stored. extra receives the columns after them.
func scanVersion(row pgx.Row, extra ...any) (Metadata, Stored, error) {
	var metadata Metadata
	targets := make([]any, 0, 6+len(extra))
	targets = append(targets, &metadata.Named, &metadata.Summary, (*[]byte)(&metadata.Authors), &metadata.CreatedAt, &metadata.MIME, &metadata.SHA256)
	targets = append(targets, extra...)
	stored, err := scanStored(row, targets...)
	if err != nil {
		return Metadata{}, Stored{}, err
	}
	metadata.Number = stored.Number
	return metadata, stored, nil
}

// WrapReadError is err from a read of a version's text, with SQLSTATE XX001 wrapped in
// ErrCorruptVersion, for a caller that reads a version's text through this package's SQL
// fragments (TextOf) in a statement of its own rather than through a read of this package's.
func WrapReadError(err error) error {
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
	return scanStored(q.QueryRow(ctx, `
		select `+storedColumns+`
		  from artifact_versions v
		 where v.artifact_id = $1::uuid and v.number = $2
	`, artifactID, number))
}

// Version reads version number of artifactID in one statement: the version's Metadata and its
// Stored. The Metadata's Size is the length of the text read, which is what a document version
// stores, and nil for a file version, whose bytes this read does not answer. It returns
// pgx.ErrNoRows when no such row exists, and wraps SQLSTATE XX001 in ErrCorruptVersion.
func Version(ctx context.Context, q Querier, artifactID string, number int) (Metadata, Stored, error) {
	metadata, stored, err := scanVersion(q.QueryRow(ctx, `
		select `+versionColumns+`
		  from artifact_versions v
		 where v.artifact_id = $1::uuid and v.number = $2
	`, artifactID, number))
	if err != nil {
		return Metadata{}, Stored{}, err
	}
	if !stored.File {
		size := len(stored.Text)
		metadata.Size = &size
	}
	return metadata, stored, nil
}

// headTextsQuery and baseTextsQuery are the statement of Form.Texts on the head schema and on the
// schema before the version-form migrations (Form.textsQuery), each built once at package
// initialization, so a read builds no SQL.
var (
	headTextsQuery = HeadForm.textsQuery()
	baseTextsQuery = BaseForm.textsQuery()
)

// textsQuery is the statement of Form.Texts on f's schema: the select list of f's schema
// (Form.storedColumns) of the requested version numbers ($2) of one artifact ($1).
func (f Form) textsQuery() string {
	return `
		select ` + f.storedColumns() + `
		  from artifact_versions v
		 where v.artifact_id = $1::uuid and v.number = any($2::int[])
	`
}

// Texts reads the requested version numbers of artifactID in one query, keyed by version number,
// on the head schema (HeadForm.Texts). Missing version numbers are omitted from the returned map.
func Texts(ctx context.Context, q Querier, artifactID string, numbers []int) (map[int]Stored, error) {
	return HeadForm.Texts(ctx, q, artifactID, numbers)
}

// Texts reads the requested version numbers of artifactID in one query, keyed by version number,
// with the statement of f's schema (headTextsQuery or baseTextsQuery), so it reads a database of
// either schema. Missing version numbers are omitted from the returned map. The zero Form is
// refused before any read, even of no version number.
func (f Form) Texts(ctx context.Context, q Querier, artifactID string, numbers []int) (map[int]Stored, error) {
	if f.schema == noSchema {
		return nil, errUnsetForm
	}
	if len(numbers) == 0 {
		return map[int]Stored{}, nil
	}
	query := baseTextsQuery
	if f.head() {
		query = headTextsQuery
	}
	rows, err := q.Query(ctx, query, artifactID, numbers)
	if err != nil {
		return nil, WrapReadError(err)
	}
	defer rows.Close()
	out := make(map[int]Stored, len(numbers))
	for rows.Next() {
		row, err := scanStored(rows)
		if err != nil {
			return nil, err
		}
		out[row.Number] = row
	}
	if err := rows.Err(); err != nil {
		return nil, WrapReadError(err)
	}
	return out, nil
}

// Newest reads the highest-numbered version row of artifactID in one statement: the version's
// Metadata, with its stored size (SizeOf), its Stored, and its doc_update_version.
func Newest(ctx context.Context, q Querier, artifactID string) (metadata Metadata, stored Stored, docUpdateVersion int64, err error) {
	var size *int
	metadata, stored, err = scanVersion(q.QueryRow(ctx, `
		select `+versionColumns+`, `+SizeOf("v")+`, v.doc_update_version
		  from artifact_versions v
		 where v.artifact_id = $1::uuid
		 order by v.number desc
		 limit 1
	`, artifactID), &size, &docUpdateVersion)
	if err != nil {
		return Metadata{}, Stored{}, 0, err
	}
	metadata.Size = size
	return metadata, stored, docUpdateVersion, nil
}

// Cut is one run of a document version's text, on its UTF-8 bytes: Length bytes from byte From.
type Cut struct {
	From, Length int
}

// TextCuts reads, in one statement, the bytes of each run cuts names of the text of version number
// of artifactID, in the order of cuts. The text is cut on its bytes, not its characters, so a run
// may start or end inside a character, and it is read once for all of them: a delta row's chain is
// rebuilt once. It answers nil where no document version number exists, and wraps SQLSTATE XX001
// in ErrCorruptVersion.
func TextCuts(ctx context.Context, q Querier, artifactID string, number int, cuts []Cut) ([][]byte, error) {
	if len(cuts) == 0 {
		return nil, nil
	}
	froms, lengths := make([]int32, len(cuts)), make([]int32, len(cuts))
	for at, cut := range cuts {
		froms[at], lengths[at] = int32(cut.From), int32(cut.Length)
	}
	rows, err := q.Query(ctx, `
		with version as materialized (
			select convert_to(`+TextOf("v")+`, 'UTF8') as text
			  from artifact_versions v
			 where v.artifact_id = $1::uuid and v.number = $2
		)
		select substring(version.text from cut.from_byte + 1 for cut.length)
		  from version, unnest($3::integer[], $4::integer[]) with ordinality as cut(from_byte, length, at)
		 where version.text is not null
		 order by cut.at
	`, artifactID, number, froms, lengths)
	if err != nil {
		return nil, WrapReadError(err)
	}
	defer rows.Close()
	out := make([][]byte, 0, len(cuts))
	for rows.Next() {
		var cut []byte
		if err := rows.Scan(&cut); err != nil {
			return nil, WrapReadError(err)
		}
		out = append(out, cut)
	}
	if err := rows.Err(); err != nil {
		return nil, WrapReadError(err)
	}
	if len(out) == 0 {
		return nil, nil
	}
	if len(out) != len(cuts) {
		return nil, fmt.Errorf("versions: version %d of %s answered %d of %d cuts", number, artifactID, len(out), len(cuts))
	}
	return out, nil
}

// Match reads, in one statement and so of one snapshot, the highest version number of artifactID
// whose document text equals text (matched) and the highest version number of artifactID (newest),
// each nil where there is none. A whole row is compared by markdown = text, and a delta row by the
// text_length and then the text_sha256 its form row records, so Postgres hashes text only for a
// delta row of text's length and reconstructs no delta chain. File rows never match.
func Match(ctx context.Context, q Querier, artifactID, text string) (matched, newest *int, err error) {
	err = q.QueryRow(ctx, MatchStatement, artifactID, text).Scan(&matched, &newest)
	if err != nil {
		return nil, nil, WrapReadError(err)
	}
	return matched, newest, nil
}

// MatchStatement is Match's statement, of document $1 and text $2, for a caller that sends it in a
// batch: it answers matched and then newest, as Match does.
const MatchStatement = `
		select (select v.number
		          from artifact_versions v
		          left join public.artifact_version_forms f on f.version_id = v.id
		         where v.artifact_id = $1
		           and case when v.markdown is not null then v.markdown = $2
		                    when f.text_form = 2 and f.text_length = octet_length($2) then f.text_sha256 = sha256(convert_to($2, 'UTF8'))
		                    else false end
		         order by v.number desc
		         limit 1),
		       (select max(number) from artifact_versions where artifact_id = $1)
	`

// InsertParams describes the insert of one document version stored whole. The caller names the
// columns it writes and the SQL of each one's value, which reads the caller's own arguments as $1
// to $n (Args). Insert adds what only this package names, the schema version that reads the
// version's text (the form row's schema_version, $n+1) and that text (markdown): the text itself
// ($n+2), or a splice's inserted text, offset and length ($n+2 to $n+4). The text goes last: pgx
// encodes the arguments one after another into one buffer, each grown to hold what it has taken,
// so an argument encoded after a whole document's text would copy that text again.
type InsertParams struct {
	// With is the `with` clause the statement opens with, which starts `with `, "" for none.
	With string
	// Columns are the columns the caller writes, comma separated, and Values the SQL of each one's
	// value, in the same order.
	Columns string
	Values  string
	// From makes the version row's insert an `insert ... select`: Values is its select list and
	// From what follows `from`. "" writes `values (...)`.
	From string
	// Returning is the select list the statement answers of the inserted version row, "" for none.
	// Where it is "", the version row's insert returns its id alone, which the form row's insert
	// reads; else it returns the whole row, which Returning is written over.
	Returning string
	// Args are the caller's arguments, $1 to $n.
	Args []any
	// Markdown is the version's whole text, sent as an argument. It is "" where Splice is set.
	Markdown string
	// Splice, where set, writes the version's text as an earlier version's text with one run of
	// its bytes replaced, so the statement carries the bytes the version changed rather than the
	// whole text. The earlier version is the artifact_versions row From binds under
	// Splice.Previous; where From binds no such row the statement inserts nothing.
	Splice *Splice
	// SchemaVersion is pmdoc.DocumentSince of the tree Markdown is the rendering of.
	SchemaVersion int
}

// Splice is the text of the artifact_versions row bound as Previous with the bytes [At, At+Cut)
// replaced by With (InsertParams.Splice). The text of Previous is read as TextOf reads it, so a
// delta row rewrites the text its delta stands for. At and At+Cut must fall where a character of
// that text starts or the text ends, so the result is UTF-8.
type Splice struct {
	Previous string
	At, Cut  int
	With     string
}

// errSpliceAndMarkdown refuses an InsertParams that names the version's text twice, or splices a
// row its statement binds none of.
var errSpliceAndMarkdown = errors.New("versions: an insert writes its text either whole (Markdown) or as a splice of a row From binds (Splice), not both")

// insertedVersion is the name Insert's statement gives the query that inserts the version row, and
// insertedVersionForm the one that inserts its form row where the statement answers Returning.
const (
	insertedVersion     = "inserted_version"
	insertedVersionForm = "inserted_version_form"
)

// Insert builds the SQL statement and argument slice for inserting one whole-text document
// version row into artifact_versions with its form row in artifact_version_forms, in one
// statement: the caller's With, then a query that inserts the version row with the caller's
// columns and its markdown - the text ($n+2), or the splice of the earlier row's text with the
// inserted text, the 1-based offset and the length replaced ($n+2 to $n+4) - then the insert of
// its form row, which reads the version row's id and records the schema version ($n+1) and no
// delta. Where the caller gave no Returning, the version row's query returns its id alone and the
// form row's insert is the statement itself, which answers no row; where it gave Returning, the
// version row's query returns the whole row and the statement answers that select list of it. A
// splice needs the row From binds, so it is refused without a From, and beside a non-empty
// Markdown (errSpliceAndMarkdown).
func Insert(p InsertParams) (string, []any, error) {
	if err := CheckSchemaVersion(p.SchemaVersion); err != nil {
		return "", nil, err
	}
	schemaVersion := "$" + strconv.Itoa(len(p.Args)+1)
	var args []any
	var markdown string
	if p.Splice == nil {
		args = slices.Concat(p.Args, []any{p.SchemaVersion, p.Markdown})
		markdown = ", $" + strconv.Itoa(len(p.Args)+2)
	} else {
		if p.Markdown != "" || p.From == "" || p.Splice.Previous == "" {
			return "", nil, errSpliceAndMarkdown
		}
		args = slices.Concat(p.Args, []any{p.SchemaVersion, p.Splice.With, p.Splice.At + 1, p.Splice.Cut})
		with, at, cut := "$"+strconv.Itoa(len(p.Args)+2), "$"+strconv.Itoa(len(p.Args)+3), "$"+strconv.Itoa(len(p.Args)+4)
		markdown = ", convert_from(overlay(convert_to(" + TextOf(p.Splice.Previous) + ", 'UTF8') placing convert_to(" + with +
			"::text, 'UTF8') from " + at + "::integer for " + cut + "::integer), 'UTF8')"
	}

	var statement strings.Builder
	if p.With != "" {
		statement.WriteString(p.With)
		statement.WriteString(",\n")
	} else {
		statement.WriteString("with ")
	}
	statement.WriteString(insertedVersion + " as (\ninsert into artifact_versions (")
	statement.WriteString(p.Columns)
	statement.WriteString(", markdown)\n")
	if p.From == "" {
		statement.WriteString("values (")
		statement.WriteString(p.Values)
		statement.WriteString(markdown)
		statement.WriteString(")")
	} else {
		statement.WriteString("select ")
		statement.WriteString(p.Values)
		statement.WriteString(markdown)
		statement.WriteString(" from ")
		statement.WriteString(p.From)
	}
	form := "insert into public.artifact_version_forms (version_id, schema_version)\nselect id, " + schemaVersion + " from " + insertedVersion
	if p.Returning == "" {
		statement.WriteString("\nreturning id\n)\n")
		statement.WriteString(form)
		return statement.String(), args, nil
	}
	statement.WriteString("\nreturning *\n), " + insertedVersionForm + " as (\n")
	statement.WriteString(form)
	statement.WriteString("\n)\nselect ")
	statement.WriteString(p.Returning)
	statement.WriteString(" from " + insertedVersion)
	return statement.String(), args, nil
}

// TextSHA256Of returns a SQL expression for the hex SHA-256 of the UTF-8 text of the
// artifact_versions row aliased alias: a whole row's markdown hashed where it stands, and a delta
// row's recorded hash, so no delta chain is rebuilt. It is null for a file row.
func TextSHA256Of(alias string) string {
	p := colPrefix(alias)
	return "artifact_version_text_sha256(" + p + "artifact_id, " + p + "number)"
}
