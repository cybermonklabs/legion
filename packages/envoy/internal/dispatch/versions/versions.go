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

type Querier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

var ErrCorruptVersion = errors.New("corrupt stored document version")

var ErrInvalidSchemaVersion = errors.New("document version schema_version must be at least 1")

func CheckSchemaVersion(schemaVersion int) error {
	if schemaVersion < 1 {
		return fmt.Errorf("%w: got %d", ErrInvalidSchemaVersion, schemaVersion)
	}
	return nil
}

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

type Form struct {
	schema        formSchema
	taskRunStarts bool
}

type formSchema uint8

const (
	noSchema formSchema = iota
	baseSchema
	headSchema
)

var errUnsetForm = errors.New("versions: the zero Form names no schema. Use HeadForm, BaseForm or the Form ReadForm answers")

var HeadForm = Form{schema: headSchema, taskRunStarts: true}

var BaseForm = Form{schema: baseSchema}

func (f Form) head() bool {
	switch f.schema {
	case headSchema:
		return true
	case baseSchema:
		return false
	}
	panic(errUnsetForm)
}

func (f Form) HasTextForm() bool { return f.head() }

func (f Form) HasTaskRunStarts() bool { return f.taskRunStarts }

func ReadForm(ctx context.Context, q Querier) (Form, error) {
	return readForm(ctx, q, "artifact_version_forms")
}

func ReadFormIn(ctx context.Context, q Querier, schema string) (Form, error) {
	return readForm(ctx, q, pgx.Identifier{schema, "artifact_version_forms"}.Sanitize())
}

func readForm(ctx context.Context, q Querier, relation string) (Form, error) {
	var has, taskRunStarts bool
	err := q.QueryRow(ctx, `
		select exists (
			select 1
			  from pg_class
			 where oid = to_regclass($1)
			   and relkind in ('r', 'p')
		), exists (
			select 1
			  from pg_attribute
			 where attrelid = to_regclass($1)
			   and attname = 'task_run_starts' and attnum > 0 and not attisdropped
		)`, relation).Scan(&has, &taskRunStarts)
	if err != nil {
		return Form{}, fmt.Errorf("read artifact_version_forms from catalog: %w", err)
	}
	if has {
		return Form{schema: headSchema, taskRunStarts: taskRunStarts}, nil
	}
	return BaseForm, nil
}

func colPrefix(alias string) string {
	if alias == "" {
		return ""
	}
	return alias + "."
}

func formRowOf(alias string) string {
	return "from public.artifact_version_forms version_form where version_form.version_id = " + colPrefix(alias) + "id"
}

func TextOf(alias string) string {
	p := colPrefix(alias)
	return "case when " + p + "markdown is not null then " + p + "markdown else artifact_version_text(" +
		p + "artifact_id, " + p + "number) end"
}

func SizeOf(alias string) string {
	p := colPrefix(alias)
	return "coalesce(" + p + "size, octet_length(" + p + "markdown), (select version_form.text_length " + formRowOf(alias) + "))"
}

func DocumentSizeOf(alias string) string {
	p := colPrefix(alias)
	return "coalesce(octet_length(" + p + "markdown), (select version_form.text_length " + formRowOf(alias) + "))"
}

func SearchOf(alias string) string {
	return "artifact_version_search(" + colPrefix(alias) + "search)"
}

func SearchSizeOf(alias string) string {
	return "pg_column_size(" + colPrefix(alias) + "search)"
}

func SetSearch(value string) string {
	return "search = " + value
}

func IsDocument(alias string) string {
	return "(" + colPrefix(alias) + "markdown is not null or exists (select " + formRowOf(alias) +
		" and version_form.text_form is not null))"
}

func IsFile(alias string) string {
	return "(" + colPrefix(alias) + "markdown is null and not exists (select " + formRowOf(alias) +
		" and version_form.text_form is not null))"
}

func IsWhole(alias string) string {
	return "(" + colPrefix(alias) + "markdown is not null)"
}

func SchemaVersionOf(alias string) string {
	return "(select version_form.schema_version " + formRowOf(alias) + ")"
}

func (f Form) TextOf(alias string) string {
	if f.head() {
		return TextOf(alias)
	}
	return colPrefix(alias) + "markdown"
}

func (f Form) SizeOf(alias string) string {
	if f.head() {
		return SizeOf(alias)
	}
	p := colPrefix(alias)
	return "coalesce(" + p + "size, octet_length(" + p + "markdown))"
}

func (f Form) DocumentSizeOf(alias string) string {
	if f.head() {
		return DocumentSizeOf(alias)
	}
	return "octet_length(" + colPrefix(alias) + "markdown)"
}

func (f Form) SearchOf(alias string) string {
	if f.head() {
		return SearchOf(alias)
	}
	return colPrefix(alias) + "search"
}

func (f Form) SchemaVersionOf(alias string) string {
	if f.head() {
		return SchemaVersionOf(alias)
	}
	return "null::integer"
}

func (f Form) IsDocument(alias string) string {
	if f.head() {
		return IsDocument(alias)
	}
	return "(" + colPrefix(alias) + "markdown is not null)"
}

func (f Form) CopyColumns() []string {
	columns := [...]string{"id", "artifact_id", "number", "markdown", "authors", "named", "created_at", "schema_version", "task_run_starts"}
	if !f.head() {
		return columns[:7]
	}
	if !f.taskRunStarts {
		return columns[:8]
	}
	return columns[:]
}

func (f Form) CopyRow(id, artifactID string, number int, markdown, authors string, named bool, createdAt time.Time, schemaVersion int, taskRunStarts map[string]int) ([]any, error) {
	if f.schema == noSchema {
		return nil, errUnsetForm
	}
	if f.head() {
		if err := CheckSchemaVersion(schemaVersion); err != nil {
			return nil, err
		}
		if f.taskRunStarts {
			return []any{id, artifactID, number, markdown, authors, named, createdAt, schemaVersion, taskRunStarts}, nil
		}
		return []any{id, artifactID, number, markdown, authors, named, createdAt, schemaVersion}, nil
	}
	return []any{id, artifactID, number, markdown, authors, named, createdAt}, nil
}

type Copier interface {
	Exec(ctx context.Context, sql string, arguments ...any) (pgconn.CommandTag, error)
	CopyFrom(ctx context.Context, tableName pgx.Identifier, columnNames []string, rowSrc pgx.CopyFromSource) (int64, error)
}

const makeCopiedVersions = `
	create temporary table if not exists artifact_versions_copied (
		id uuid, artifact_id uuid, number integer, markdown text, authors jsonb, named boolean,
		created_at timestamptz, schema_version integer, task_run_starts jsonb
	) on commit drop`

const writeCopiedVersionsPrefix = `
	with copied as (
		delete from pg_temp.artifact_versions_copied returning *
	), written as (
		insert into artifact_versions (id, artifact_id, number, markdown, authors, named, created_at)
		select id, artifact_id, number, markdown, authors, named, created_at from copied order by number desc
		returning id
	)`

const writeCopiedVersions = writeCopiedVersionsPrefix + `
	insert into public.artifact_version_forms (version_id, schema_version)
	select copied.id, copied.schema_version from copied join written on written.id = copied.id`

const writeCopiedVersionsWithTaskRuns = writeCopiedVersionsPrefix + `
	insert into public.artifact_version_forms (version_id, schema_version, task_run_starts)
	select copied.id, copied.schema_version, copied.task_run_starts from copied join written on written.id = copied.id`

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
	statement := writeCopiedVersions
	if f.taskRunStarts {
		statement = writeCopiedVersionsWithTaskRuns
	}
	if _, err := tx.Exec(ctx, statement); err != nil {
		return fmt.Errorf("write the copied version rows with their form rows: %w", err)
	}
	return nil
}

const DeleteVersionsOf = `
	with gone as (delete from artifact_versions where artifact_id = $1 returning id)
	delete from public.artifact_version_forms version_form using gone where version_form.version_id = gone.id`

type Stored struct {
	Number          int
	Text            string
	File            bool
	SchemaVersion   int
	RendererVersion *int
}

func (s Stored) Admit() error {
	return pmdoc.AdmitDeclared(s.SchemaVersion)
}

func (s Stored) Tree() (*pmdoc.Node, error) {
	if err := s.Admit(); err != nil {
		return nil, err
	}
	return pmdoc.ParseRendering(s.Text)
}

var storedColumns = HeadForm.storedColumns()

func (f Form) storedColumns() string {
	return `v.number, ` + f.TextOf("v") + `, not ` + f.IsDocument("v") + `, coalesce(` + f.SchemaVersionOf("v") + `, 0), v.renderer_version`
}

var versionColumns = storedColumns + `, v.named, v.summary, v.authors, v.created_at, v.mime, v.sha256`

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

func Text(ctx context.Context, q Querier, artifactID string, number int) (Stored, error) {
	return scanStored(q.QueryRow(ctx, `
		select `+storedColumns+`
		  from artifact_versions v
		 where v.artifact_id = $1::uuid and v.number = $2
	`, artifactID, number))
}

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

var (
	headTextsQuery = HeadForm.textsQuery()
	baseTextsQuery = BaseForm.textsQuery()
)

func (f Form) textsQuery() string {
	return `
		select ` + f.storedColumns() + `
		  from artifact_versions v
		 where v.artifact_id = $1::uuid and v.number = any($2::int[])
	`
}

func Texts(ctx context.Context, q Querier, artifactID string, numbers []int) (map[int]Stored, error) {
	return HeadForm.Texts(ctx, q, artifactID, numbers)
}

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

type Cut struct {
	From, Length int
}

// Byte cuts may split a UTF-8 character, so the SQL slices bytea rather than text.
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

func Match(ctx context.Context, q Querier, artifactID, text string) (matched, newest *int, err error) {
	err = q.QueryRow(ctx, MatchStatement, artifactID, text).Scan(&matched, &newest)
	if err != nil {
		return nil, nil, WrapReadError(err)
	}
	return matched, newest, nil
}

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

// pgx encodes arguments into one growing buffer. Put whole document text last
// so a later argument does not cause that text to be copied again.
type InsertParams struct {
	With          string
	Columns       string
	Values        string
	From          string
	Returning     string
	Args          []any
	Markdown      string
	Splice        *Splice
	SchemaVersion int
	TaskRunStarts map[string]int
}

type Splice struct {
	Previous string
	At, Cut  int
	With     string
}

var errSpliceAndMarkdown = errors.New("versions: an insert writes its text either whole (Markdown) or as a splice of a row From binds (Splice), not both")

const (
	insertedVersion     = "inserted_version"
	insertedVersionForm = "inserted_version_form"
)

func Insert(p InsertParams) (string, []any, error) {
	if err := CheckSchemaVersion(p.SchemaVersion); err != nil {
		return "", nil, err
	}
	schemaVersion := "$" + strconv.Itoa(len(p.Args)+1)
	taskRunStarts := "$" + strconv.Itoa(len(p.Args)+2)
	var starts any
	if p.TaskRunStarts != nil {
		starts = p.TaskRunStarts
	}
	var args []any
	var markdown string
	if p.Splice == nil {
		args = slices.Concat(p.Args, []any{p.SchemaVersion, starts, p.Markdown})
		markdown = ", $" + strconv.Itoa(len(p.Args)+3)
	} else {
		if p.Markdown != "" || p.From == "" || p.Splice.Previous == "" {
			return "", nil, errSpliceAndMarkdown
		}
		args = slices.Concat(p.Args, []any{p.SchemaVersion, starts, p.Splice.With, p.Splice.At + 1, p.Splice.Cut})
		with, at, cut := "$"+strconv.Itoa(len(p.Args)+3), "$"+strconv.Itoa(len(p.Args)+4), "$"+strconv.Itoa(len(p.Args)+5)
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
	form := "insert into public.artifact_version_forms (version_id, schema_version, task_run_starts)\nselect id, " +
		schemaVersion + ", " + taskRunStarts + "::jsonb from " + insertedVersion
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

func TextSHA256Of(alias string) string {
	p := colPrefix(alias)
	return "artifact_version_text_sha256(" + p + "artifact_id, " + p + "number)"
}
