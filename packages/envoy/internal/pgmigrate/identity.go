package pgmigrate

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"regexp"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
)

type Identity struct {
	Name     string
	Checksum string
}

func (i Identity) String() string { return i.Name + " sha256:" + i.Checksum }

func (m Migration) Identity() Identity { return Identity{Name: m.Name, Checksum: m.Checksum} }

func (m Migration) RecordedIdentity() Identity {
	if len(m.Replaces) > 0 {
		return m.Replaces[0]
	}
	return m.Identity()
}

func (m Migration) acceptsText(checksum string) bool {
	return checksum == m.Checksum || slices.ContainsFunc(m.Replaces, func(replaced Identity) bool { return replaced.Checksum == checksum })
}

func (m Migration) AppliedChecksum() string {
	if m.AppliedAs != "" {
		return m.AppliedAs
	}
	return m.Checksum
}

// EarlierTexts with FirstText records an edited file's first text as applied whichever text ran, also
// where the edit changed a statement, so that a release that holds only the first text still starts.
type EarlierTexts struct {
	FirstText bool
	Versions  map[int]string
}

func RecordEarlierTexts(set []Migration, texts EarlierTexts) error {
	var problems []error
	listed := make(map[int]bool, len(texts.Versions))
	for i := range set {
		m := &set[i]
		checksum, ok := texts.Versions[m.Version]
		switch {
		case ok && !m.acceptsText(checksum):
			problems = append(problems, fmt.Errorf("version %d is to record the applied text sha256:%s, which %s neither is nor names in a replaces line", m.Version, checksum, m.Identity()))
		case ok:
			m.AppliedAs = checksum
		case texts.FirstText && len(m.Replaces) > 0:
			m.AppliedAs = m.Replaces[0].Checksum
		}
		listed[m.Version] = ok
	}
	for version := range texts.Versions {
		if !listed[version] {
			problems = append(problems, fmt.Errorf("version %d is to record an earlier applied text, and the set holds no file of it", version))
		}
	}
	return errors.Join(problems...)
}

func Checksum(text []byte) string {
	sum := sha256.Sum256(text)
	return hex.EncodeToString(sum[:])
}

const replacesMarker = "replaces:"

var replacesForm = regexp.MustCompile(`^-- replaces: ([^\s/]+\.up\.sql) sha256:([0-9a-f]{64})$`)

func isReplacesComment(text string) bool {
	return isMarkerComment(text, replacesMarker)
}

func isMarkerComment(text, marker string) bool {
	return strings.HasPrefix(text, "--") && hasPrefixFold(strings.TrimLeft(text[2:], " \t\f\v"), marker)
}

func replacesLineFor(id Identity, version int) (string, bool) {
	line := "-- replaces: " + id.String()
	match := replacesForm.FindStringSubmatch(line)
	if match == nil {
		return "", false
	}
	named, err := parseVersion(strings.TrimSuffix(match[1], ".up.sql"))
	return line, err == nil && named == version
}

func readReplaces(name string, version int, sql string) ([]Identity, error) {
	if !containsMarkerFold(sql, replacesMarker) {
		return nil, nil
	}
	var replaces []Identity
	var problems []error
	replacesCommentStarts := map[int]bool{}
	_ = scanSQL(sql, func(token sqlToken) error {
		text := strings.TrimSuffix(sql[token.start:token.end], "\r")
		if token.kind != sqlComment || !isReplacesComment(text) {
			return nil
		}
		replacesCommentStarts[token.start] = true
		line := func() int { return lineOf(sql, token.start) }
		match := replacesForm.FindStringSubmatch(text)
		if match == nil || token.start > 0 && sql[token.start-1] != '\n' {
			problems = append(problems, fmt.Errorf(
				"migration %s line %d: %q is not a replaces line: write it alone on its line, as -- replaces: <version>_<name>.up.sql sha256:<64 lower-case hex digits>, naming the file and checksum the database records",
				name, line(), text))
			return nil
		}
		replaced, err := parseVersion(strings.TrimSuffix(match[1], ".up.sql"))
		if err != nil || replaced != version {
			problems = append(problems, fmt.Errorf(
				"migration %s line %d replaces %s, which is not a file of version %d: a runner judges what a database records under version %d against this file alone, so the line could never match; name the file the database records under that version",
				name, line(), match[1], version, version))
			return nil
		}
		replaces = append(replaces, Identity{Name: match[1], Checksum: match[2]})
		return nil
	})
	for start, line := 0, 1; start < len(sql); line++ {
		end := len(sql)
		if newline := strings.IndexByte(sql[start:], '\n'); newline >= 0 {
			end = start + newline
		}
		text := strings.TrimLeft(sql[start:end], " \t\f\v")
		if at := end - len(text); isReplacesComment(text) && !replacesCommentStarts[at] {
			problems = append(problems, fmt.Errorf(
				"migration %s line %d reads as a replaces line, but Postgres reads it as part of a string literal, a dollar-quoted body or a continued string, where it declares nothing: put it on a line of its own outside every literal",
				name, line))
		}
		start = end + 1
	}
	if len(problems) > 0 {
		return nil, errors.Join(problems...)
	}
	return replaces, nil
}

func containsMarkerFold(sql, marker string) bool {
	colon := strings.IndexByte(marker, ':')
	for at := colon; at < len(sql); at++ {
		next := strings.IndexByte(sql[at:], ':')
		if next < 0 {
			return false
		}
		at += next
		if hasPrefixFold(sql[at-colon:], marker) {
			return true
		}
	}
	return false
}

func hasPrefixFold(s, prefix string) bool {
	return len(s) >= len(prefix) && strings.EqualFold(s[:len(prefix)], prefix)
}

var IdentityColumnNames = []string{"name", "checksum", "applied_checksum"}

var IdentityColumns = strings.Join(IdentityColumnNames, " text, ") + " text"

func VersionTableColumns(ctx context.Context, q Querier, table string) (map[string]string, error) {
	rows, err := q.Query(ctx, `select column_name::text, data_type::text from information_schema.columns
		where table_schema = current_schema() and table_name = $1`, table)
	if err != nil {
		return nil, fmt.Errorf("read the columns of %s: %w", table, err)
	}
	columns := map[string]string{}
	var name, dataType string
	if _, err := pgx.ForEachRow(rows, []any{&name, &dataType}, func() error {
		columns[name] = dataType
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read the columns of %s: %w", table, err)
	}
	return columns, nil
}

func EnsureIdentityColumns(ctx context.Context, q versionTable, table string, extra func(columns map[string]string) []string) error {
	columns, err := VersionTableColumns(ctx, q, table)
	if err != nil || len(columns) == 0 {
		return err
	}
	var clauses []string
	for _, column := range IdentityColumnNames {
		if _, ok := columns[column]; !ok {
			clauses = append(clauses, "add column "+column+" text")
		}
	}
	if extra != nil {
		clauses = append(clauses, extra(columns)...)
	}
	if len(clauses) == 0 {
		return nil
	}
	if _, err := q.Exec(ctx, "alter table "+pgx.Identifier{table}.Sanitize()+" "+strings.Join(clauses, ", ")); err != nil {
		return fmt.Errorf("alter %s (%s): %w", table, strings.Join(clauses, ", "), err)
	}
	return nil
}

type Recorded struct {
	Version  int
	Identity Identity
	Unnamed  bool
	Applied  string
}

func recordedRow(version int, name, checksum, applied *string) Recorded {
	row := Recorded{Version: version, Unnamed: name == nil}
	if name != nil {
		row.Identity.Name = *name
	}
	if checksum != nil {
		row.Identity.Checksum = *checksum
	}
	if applied != nil {
		row.Applied = *applied
	}
	return row
}

type Fix struct {
	Version int
	To      Identity
}

func Reconcile(migrations []Migration, recorded []Recorded) ([]Fix, error) {
	check := judge(migrations, recorded)
	if len(check.Refusals) > 0 {
		return nil, errors.Join(check.Refusals...)
	}
	return check.Backfills, nil
}

func judge(migrations []Migration, recorded []Recorded) *VersionCheck {
	byVersion := migrationsByVersion(migrations)
	check := &VersionCheck{Recorded: len(recorded)}
	for _, row := range recorded {
		check.judgeRow(byVersion, row)
	}
	return check
}

func migrationsByVersion(migrations []Migration) map[int]*Migration {
	byVersion := make(map[int]*Migration, len(migrations))
	for i := range migrations {
		byVersion[migrations[i].Version] = &migrations[i]
	}
	return byVersion
}

func (check *VersionCheck) judgeRow(byVersion map[int]*Migration, row Recorded) {
	migration, ok := byVersion[row.Version]
	switch {
	case !ok:
		check.NoFile = append(check.NoFile, row.Version)
	case row.Unnamed:
		check.Backfills = append(check.Backfills, Fix{Version: row.Version, To: migration.RecordedIdentity()})
	case row.Identity != migration.Identity() && !slices.Contains(migration.Replaces, row.Identity):
		check.Refusals = append(check.Refusals, &Refusal{Recorded: row, File: *migration})
	case row.Applied != "" && !migration.acceptsText(row.Applied):
		check.Refusals = append(check.Refusals, &Refusal{Recorded: row, File: *migration, Text: true})
	case row.Identity == migration.RecordedIdentity():
		check.Matching++
	default:
		check.Replaced = append(check.Replaced, row)
	}
}

func recheckAll(ctx context.Context, q versionTable, table string, migrations []Migration) ([]Fix, error) {
	rows, err := q.Query(ctx, "select version, "+strings.Join(IdentityColumnNames, ", ")+" from "+pgx.Identifier{table}.Sanitize()+" order by version", pgx.QueryExecModeExec)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", table, err)
	}
	defer rows.Close()
	judgeRaw := len(rows.FieldDescriptions()) == 1+len(IdentityColumnNames)
	for i, field := range rows.FieldDescriptions() {
		types := rawIdentityTypes
		if i == 0 {
			types = rawVersionTypes
		}
		judgeRaw = judgeRaw && field.Format == pgx.TextFormatCode && slices.Contains(types, field.DataTypeOID)
	}
	byVersion := migrationsByVersion(migrations)
	check := &VersionCheck{}
	for rows.Next() {
		check.Recorded++
		if raw := rows.RawValues(); judgeRaw && len(raw) == 1+len(IdentityColumnNames) && raw[1] != nil {
			if version, ok := rawVersion(raw[0]); ok {
				if migration, ok := byVersion[version]; ok && matchesRecorded(migration, raw[1], raw[2], raw[3]) {
					check.Matching++
					continue
				}
			}
		}
		var version int
		var name, checksum, applied *string
		if err := rows.Scan(&version, &name, &checksum, &applied); err != nil {
			return nil, fmt.Errorf("read %s: %w", table, err)
		}
		check.judgeRow(byVersion, recordedRow(version, name, checksum, applied))
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read %s: %w", table, err)
	}
	rows.Close()
	if len(check.Refusals) > 0 {
		return nil, errors.Join(check.Refusals...)
	}
	return check.Backfills, writeFixes(ctx, q, table, check.Backfills)
}

var (
	rawVersionTypes  = []uint32{pgtype.Int2OID, pgtype.Int4OID, pgtype.Int8OID}
	rawIdentityTypes = []uint32{pgtype.TextOID, pgtype.VarcharOID}
)

func rawVersion(raw []byte) (int, bool) {
	if len(raw) == 0 {
		return 0, false
	}
	version := 0
	for _, c := range raw {
		if c < '0' || c > '9' || version > (math.MaxInt-int(c-'0'))/10 {
			return 0, false
		}
		version = version*10 + int(c-'0')
	}
	return version, true
}

func matchesRecorded(migration *Migration, name, checksum, applied []byte) bool {
	recorded := migration.RecordedIdentity()
	if string(name) != recorded.Name || string(checksum) != recorded.Checksum {
		return false
	}
	if len(applied) == 0 || string(applied) == migration.Checksum {
		return true
	}
	for _, replaced := range migration.Replaces {
		if string(applied) == replaced.Checksum {
			return true
		}
	}
	return false
}

type Refusal struct {
	Recorded Recorded
	File     Migration
	Text     bool
}

func (r *Refusal) Error() string {
	version, file := r.Recorded.Version, r.File
	declared := ""
	if len(file.Replaces) > 0 {
		names := make([]string, len(file.Replaces))
		for i, replaced := range file.Replaces {
			names[i] = replaced.String()
		}
		declared = ", whose replaces lines name only " + strings.Join(names, ", ")
	}
	reset := "if this database ran another branch's or an earlier commit's migration, or an edited schema migration, and need not keep its data, reset it (drop it, create it empty and let the server migrate it); otherwise start again the release that last ran on it, unless a migration was applied since"
	const replacesSafe = "a replaces line is safe only when the edit changes no schema (a comment, say) or every later release supports both schema histories, as the edited file's tests show; otherwise put the landed file back, or reset a database that need not keep its data"
	if r.Text {
		line, ok := replacesLineFor(Identity{Name: file.Name, Checksum: r.Recorded.Applied}, version)
		head := fmt.Sprintf("version %d is recorded as %s, which this build's file of version %d, %s%s, accepts, but the text applied under it has sha256 %s, which neither that file nor its replaces lines name: %s",
			version, r.Recorded.Identity, version, file.Identity(), declared, r.Recorded.Applied, reset)
		if !ok {
			return head + "; no replaces line can name that text"
		}
		if first := file.RecordedIdentity(); first == file.Identity() {
			firstLine, _ := replacesLineFor(first, version)
			return fmt.Sprintf("%s; if this build's file is meant to accept that text (%s), add these two lines to %s, in this order: %s and %s", head, replacesSafe, file.Name, firstLine, line)
		}
		return fmt.Sprintf("%s; if this build's file is meant to accept that text (%s), add this line to %s, after its replaces lines: %s", head, replacesSafe, file.Name, line)
	}
	line, ok := replacesLineFor(r.Recorded.Identity, version)
	if !ok {
		return fmt.Sprintf("version %d is recorded as %q sha256 %q, and this build's file of version %d is %s%s: %s; no replaces line can name what this row records",
			version, r.Recorded.Identity.Name, r.Recorded.Identity.Checksum, version, file.Identity(), declared, reset)
	}
	return fmt.Sprintf("version %d is recorded as %s, and this build's file of version %d is %s%s: %s; if the edit is intended (%s), add this line to %s, after the replaces lines it has (its first replaces line names the identity version %d first shipped with): %s",
		version, r.Recorded.Identity, version, file.Identity(), declared, reset, replacesSafe, file.Name, version, line)
}

func IsRefusal(err error) bool {
	var refusal *Refusal
	return errors.As(err, &refusal)
}

func Labelled(table string, err error) error {
	if IsRefusal(err) {
		return fmt.Errorf("migrations refused, none applied: %w", err)
	}
	return fmt.Errorf("read or record what %s records, none applied: %w", table, err)
}

type versionTable interface {
	Querier
	execer
}

func ReadRecorded(ctx context.Context, q Querier, table string) ([]Recorded, error) {
	columns, err := VersionTableColumns(ctx, q, table)
	if err != nil || len(columns) == 0 {
		return nil, err
	}
	selected := make([]string, len(IdentityColumnNames))
	for i, column := range IdentityColumnNames {
		selected[i] = "null::text"
		if _, ok := columns[column]; ok {
			selected[i] = column
		}
	}
	return readRecorded(ctx, q, table, selected)
}

func readRecorded(ctx context.Context, q Querier, table string, selected []string) ([]Recorded, error) {
	rows, err := q.Query(ctx, "select version, "+strings.Join(selected, ", ")+" from "+pgx.Identifier{table}.Sanitize()+" order by version", pgx.QueryExecModeExec)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", table, err)
	}
	recorded, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (Recorded, error) {
		var version int
		var name, checksum, applied *string
		if err := row.Scan(&version, &name, &checksum, &applied); err != nil {
			return Recorded{}, err
		}
		return recordedRow(version, name, checksum, applied), nil
	})
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", table, err)
	}
	return recorded, nil
}

func ReconcileRecorded(ctx context.Context, q versionTable, table string, migrations []Migration) ([]Recorded, []Fix, error) {
	recorded, err := readRecorded(ctx, q, table, IdentityColumnNames)
	if err != nil {
		return nil, nil, err
	}
	fixes, err := reconcileRows(ctx, q, table, migrations, recorded)
	if err != nil {
		return nil, nil, err
	}
	return recorded, fixes, nil
}

func reconcileRows(ctx context.Context, q versionTable, table string, migrations []Migration, recorded []Recorded) ([]Fix, error) {
	fixes, err := Reconcile(migrations, recorded)
	if err != nil {
		return nil, err
	}
	return fixes, writeFixes(ctx, q, table, fixes)
}

func RecheckRecorded(ctx context.Context, q versionTable, table string, migrations []Migration, migration Migration) (applied bool, fixes []Fix, err error) {
	var name, checksum, text *string
	err = q.QueryRow(ctx, "select name, checksum, applied_checksum from "+pgx.Identifier{table}.Sanitize()+" where version = $1::bigint", pgx.QueryExecModeExec, migration.Version).Scan(&name, &checksum, &text)
	if errors.Is(err, pgx.ErrNoRows) {
		fixes, err = recheckAll(ctx, q, table, migrations)
		return false, fixes, err
	}
	if err != nil {
		return false, nil, fmt.Errorf("read what %s records of migration %s: %w", table, migration.Name, err)
	}
	fixes, err = reconcileRows(ctx, q, table, []Migration{migration}, []Recorded{recordedRow(migration.Version, name, checksum, text)})
	return true, fixes, err
}

func writeFixes(ctx context.Context, q versionTable, table string, fixes []Fix) error {
	if len(fixes) == 0 {
		return nil
	}
	update := "update " + pgx.Identifier{table}.Sanitize() + " set name = $2, checksum = $3 where version = $1::bigint"
	for _, fix := range fixes {
		if _, err := q.Exec(ctx, update, pgx.QueryExecModeExec, fix.Version, fix.To.Name, fix.To.Checksum); err != nil {
			return fmt.Errorf("record the identity of version %d in %s: %w", fix.Version, table, err)
		}
	}
	return nil
}

func Record(ctx context.Context, q versionTable, table string, migration Migration) error {
	recorded := migration.RecordedIdentity()
	tag, err := q.Exec(ctx, "insert into "+pgx.Identifier{table}.Sanitize()+" (version, name, checksum, applied_checksum) values ($1::bigint, $2, $3, $4)",
		pgx.QueryExecModeExec, migration.Version, recorded.Name, recorded.Checksum, migration.AppliedChecksum())
	if err != nil {
		return fmt.Errorf("record migration %s: %w", migration.Name, err)
	}
	if tag.RowsAffected() != 1 {
		return fmt.Errorf("record migration %s: the insert into %s wrote %d rows, want 1: a trigger or rule on that table kept the row out", migration.Name, table, tag.RowsAffected())
	}
	return nil
}

func LogFixes(table string, fixes []Fix) {
	for _, fix := range fixes {
		slog.Info("pgmigrate: recorded the identity of a migration applied before the runners recorded identities",
			"table", table, "version", fix.Version, "name", fix.To.Name, "checksum", fix.To.Checksum)
	}
}

type VersionCheck struct {
	Table     string
	Recorded  int
	Matching  int
	Backfills []Fix
	Replaced  []Recorded
	NoFile    []int
	Pending   []string
	Refusals  []error
}

func (c *VersionCheck) OK() bool {
	return c.Recorded > 0 && len(c.Refusals) == 0 && len(c.NoFile) == 0
}

func (c *VersionCheck) Write(w io.Writer) {
	if c.Recorded == 0 {
		fmt.Fprintf(w, "versions: NOTHING CHECKED: %s records no version or does not exist on this connection's search_path, so no row was compared with a file; the next boot would apply every migration\n", c.Table)
		fmt.Fprintln(w, "versions: NOT OK")
		return
	}
	fmt.Fprintf(w, "versions: %s records %d versions: %d record what this build records of their file, %d record no name and are filled from this build's file at the next boot, %d record another identity their file accepts and are left as they are, %d have no file, %d refuse\n",
		c.Table, c.Recorded, c.Matching, len(c.Backfills), len(c.Replaced), len(c.NoFile), len(c.Refusals))
	for _, row := range c.Replaced {
		fmt.Fprintf(w, "versions: version %d records %s, which its file accepts\n", row.Version, row.Identity)
	}
	for _, version := range c.NoFile {
		fmt.Fprintf(w, "versions: NO FILE version %d: this build has no migration of that version; the database ran one this build does not hold\n", version)
	}
	for _, refusal := range c.Refusals {
		fmt.Fprintf(w, "versions: REFUSED %v\n", refusal)
	}
	if len(c.Pending) > 0 {
		fmt.Fprintf(w, "versions: pending, applied at the next boot: %s\n", strings.Join(c.Pending, ", "))
	}
	if c.OK() {
		fmt.Fprintln(w, "versions: ok")
		return
	}
	fmt.Fprintln(w, "versions: NOT OK")
}

func CheckVersions(ctx context.Context, conn *pgx.Conn, migrations []Migration, table string) (*VersionCheck, error) {
	tx, err := conn.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, fmt.Errorf("begin a read-only transaction: %w", err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	var schema *string
	if err := tx.QueryRow(ctx, "select current_schema()").Scan(&schema); err != nil {
		return nil, fmt.Errorf("read the connection's schema: %w", err)
	}
	if schema == nil {
		return nil, fmt.Errorf("the connection's search_path names no schema that exists, so current_schema() is null: neither %s nor any table resolves, and the runner can create neither; name an existing schema in the search_path", table)
	}
	recorded, err := ReadRecorded(ctx, tx, table)
	if err != nil {
		return nil, err
	}
	check := CheckRecorded(migrations, recorded)
	check.Table = table
	return check, nil
}

func CheckRecorded(migrations []Migration, recorded []Recorded) *VersionCheck {
	check := judge(migrations, recorded)
	versions := make(map[int]bool, len(recorded))
	for _, row := range recorded {
		versions[row.Version] = true
	}
	for _, migration := range migrations {
		if !versions[migration.Version] {
			check.Pending = append(check.Pending, migration.Name)
		}
	}
	return check
}

func RecordedVersions(ctx context.Context, tx pgx.Tx, versionTable string) (map[int]bool, error) {
	recorded := map[int]bool{}
	var exists bool
	if err := tx.QueryRow(ctx, "select to_regclass($1) is not null", versionTable).Scan(&exists); err != nil {
		return nil, fmt.Errorf("look for %s: %w", versionTable, err)
	}
	if !exists {
		return recorded, nil
	}
	rows, err := tx.Query(ctx, "select version from "+pgx.Identifier{versionTable}.Sanitize())
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", versionTable, err)
	}
	versions, err := pgx.CollectRows(rows, pgx.RowTo[int])
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", versionTable, err)
	}
	for _, version := range versions {
		recorded[version] = true
	}
	return recorded, nil
}
