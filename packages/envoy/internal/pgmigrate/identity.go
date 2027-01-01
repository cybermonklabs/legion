package pgmigrate

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"log/slog"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"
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
	byVersion := make(map[int]*Migration, len(migrations))
	for i := range migrations {
		byVersion[migrations[i].Version] = &migrations[i]
	}
	check := &VersionCheck{Recorded: len(recorded)}
	newest, _ := NewestBaseline(migrations)
	gone := CoveredWithoutFile(migrations)
	for _, row := range recorded {
		migration, ok := byVersion[row.Version]
		switch {
		case !ok && (slices.Contains(gone, row.Version) || row.Version < newest.Version && strings.HasSuffix(row.Identity.Name, baselineFileEnd)):
			check.Covered++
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
	return check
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
	reset := "if this database ran another branch's or an earlier commit's migration, or an edited schema migration, and need not keep its data, reset it (drop it, create it empty and run the migrations again); otherwise start again the release that last ran on it, unless a migration was applied since"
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
	rows, err := readRows(ctx, q, table, selected)
	if err != nil {
		return nil, err
	}
	return recordedRows(rows), nil
}

func readRows(ctx context.Context, q Querier, table string, selected []string) ([]judgedRow, error) {
	rows, err := q.Query(ctx, "select version, "+strings.Join(selected, ", ")+" from "+pgx.Identifier{table}.Sanitize()+" order by version", pgx.QueryExecModeExec)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", table, err)
	}
	read, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (judgedRow, error) {
		var read judgedRow
		err := row.Scan(&read.version, &read.name, &read.checksum, &read.applied)
		return read, err
	})
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", table, err)
	}
	return read, nil
}

func recordedRows(rows []judgedRow) []Recorded {
	recorded := make([]Recorded, len(rows))
	for i, row := range rows {
		recorded[i] = recordedRow(row.version, row.name, row.checksum, row.applied)
	}
	return recorded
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
	return RecheckRecordedSince(ctx, q, table, migrations, migration, nil)
}

// Judged is what a run that frees its key between migrations last judged of its version table
// (RecheckRecordedSince): every row as the table held it once the fixes of that judgment were
// written, and each row the run recorded since (Recorded), all of them rows the set judges clean.
// Its zero value has judged nothing. It belongs to one run and the one set that run judges every
// row against; a recheck against another set judges every row again.
type Judged struct {
	against []Migration
	rows    []judgedRow
	known   bool
	sum     hash.Hash
}

type judgedRow struct {
	version                 int
	name, checksum, applied *string
}

// Recorded adds the row Record wrote for migration, once the transaction or statement that wrote
// it has committed. A row the set does not judge clean, or a version it already holds, makes it
// forget, so the next recheck reads and judges every row.
func (j *Judged) Recorded(migration Migration) {
	if j == nil || !j.known {
		return
	}
	identity, applied := migration.RecordedIdentity(), migration.AppliedChecksum()
	row := judgedRow{version: migration.Version, name: &identity.Name, checksum: &identity.Checksum, applied: &applied}
	at, found := slices.BinarySearchFunc(j.rows, row.version, judgedRowOrder)
	fixes, err := Reconcile(j.against, recordedRows([]judgedRow{row}))
	if found || err != nil || len(fixes) > 0 {
		j.forget()
		return
	}
	j.rows = slices.Insert(j.rows, at, row)
	if at == len(j.rows)-1 {
		writeJudgedRow(j.sum, row)
	} else {
		j.sum = judgedSum(j.rows)
	}
}

func judgedRowOrder(held judgedRow, version int) int { return cmp.Compare(held.version, version) }

func (j *Judged) holds(migrations []Migration) bool {
	return j != nil && j.known && len(j.against) == len(migrations) && (len(migrations) == 0 || &j.against[0] == &migrations[0])
}

func (j *Judged) forget() {
	if j != nil {
		*j = Judged{}
	}
}

func (j *Judged) judge(migrations []Migration, rows []judgedRow, fixes []Fix, err error) {
	if j == nil {
		return
	}
	j.forget()
	if err != nil {
		return
	}
	for _, fix := range fixes {
		at, found := slices.BinarySearchFunc(rows, fix.Version, judgedRowOrder)
		if !found {
			return
		}
		name, checksum := fix.To.Name, fix.To.Checksum
		rows[at].name, rows[at].checksum = &name, &checksum
	}
	if fixes, err := Reconcile(migrations, recordedRows(rows)); err != nil || len(fixes) > 0 {
		return
	}
	*j = Judged{against: migrations, rows: rows, known: true, sum: judgedSum(rows)}
}

func (j *Judged) digest() string {
	return hex.EncodeToString(j.sum.Sum(nil))
}

func judgedSum(rows []judgedRow) hash.Hash {
	sum := sha256.New()
	for _, row := range rows {
		writeJudgedRow(sum, row)
	}
	return sum
}

func writeJudgedRow(sum hash.Hash, row judgedRow) {
	text := strconv.AppendInt(nil, int64(row.version), 10)
	for _, value := range []*string{row.name, row.checksum, row.applied} {
		text = append(text, ',')
		if value == nil {
			text = append(text, '-')
			continue
		}
		text = strconv.AppendInt(text, int64(len(*value)), 10)
		text = append(text, ':')
		text = append(text, *value...)
	}
	sum.Write(append(text, ';'))
}

func judgedDigest(table string) string {
	field := func(column string) string {
		return "coalesce(pg_catalog.octet_length(" + column + ")::text || ':' || " + column + ", '-')"
	}
	row := "version::text || ',' || " + field("name") + " || ',' || " + field("checksum") + " || ',' || " + field("applied_checksum") + " || ';'"
	return "select pg_catalog.encode(pg_catalog.sha256(pg_catalog.convert_to(coalesce(pg_catalog.string_agg(" + row + ", '' order by version), ''), 'UTF8')), 'hex') = $1::text from " + pgx.Identifier{table}.Sanitize()
}

// RecheckRecordedSince is RecheckRecorded for a run that keeps what it last judged in judged.
// Where the table does not record migration's version, every row must be judged again, as
// RecheckRecorded judges them. Where the table holds exactly the rows judged holds, that judgment
// stands, since the same rows judged against the same set give the same answer: one statement
// compares the table with judged on the server, and nothing else is read. Both sides take the
// sha256 of every row in version order, each row written as its version, then each identity
// column as its length in bytes, a colon and its text, or a dash for null, with a comma before
// each column and a semicolon after the row. Any other table, or a judged that knows nothing, is
// read and judged in full, and judged then holds what that judgment read and fixed. A nil judged
// is RecheckRecorded.
func RecheckRecordedSince(ctx context.Context, q versionTable, table string, migrations []Migration, migration Migration, judged *Judged) (applied bool, fixes []Fix, err error) {
	var name, checksum, text *string
	err = q.QueryRow(ctx, "select name, checksum, applied_checksum from "+pgx.Identifier{table}.Sanitize()+" where version = $1::bigint", pgx.QueryExecModeExec, migration.Version).Scan(&name, &checksum, &text)
	if errors.Is(err, pgx.ErrNoRows) {
		if judged.holds(migrations) {
			var same bool
			if err := q.QueryRow(ctx, judgedDigest(table), pgx.QueryExecModeExec, judged.digest()).Scan(&same); err != nil {
				judged.forget()
				return false, nil, fmt.Errorf("compare %s with the rows this run last judged: %w", table, err)
			}
			if same {
				return false, nil, nil
			}
		}
		rows, err := readRows(ctx, q, table, IdentityColumnNames)
		if err != nil {
			judged.forget()
			return false, nil, err
		}
		fixes, err = reconcileRows(ctx, q, table, migrations, recordedRows(rows))
		judged.judge(migrations, rows, fixes, err)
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
	Covered   int
	Missing   []int
	NoFile    []int
	Pending   []string
	Refusals  []error
}

func (c *VersionCheck) OK() bool {
	return c.Recorded > 0 && len(c.Refusals) == 0 && len(c.NoFile) == 0 && len(c.Missing) == 0
}

func (c *VersionCheck) Write(w io.Writer) {
	if c.Recorded == 0 {
		fmt.Fprintf(w, "versions: NOTHING CHECKED: %s records no version or does not exist on this connection's search_path, so no row was compared with a file; the next run of the migrations would apply each one\n", c.Table)
		fmt.Fprintln(w, "versions: NOT OK")
		return
	}
	fmt.Fprintf(w, "versions: %s records %d versions: %d record what this build records of their file, %d record no name and are filled from this build's file at the next run of the migrations, %d record another identity their file accepts and are left as they are, %d have no file because this build's baseline covers them, %d have no file, %d refuse\n",
		c.Table, c.Recorded, c.Matching, len(c.Backfills), len(c.Replaced), c.Covered, len(c.NoFile), len(c.Refusals))
	for _, row := range c.Replaced {
		fmt.Fprintf(w, "versions: version %d records %s, which its file accepts\n", row.Version, row.Identity)
	}
	for _, version := range c.NoFile {
		fmt.Fprintf(w, "versions: NO FILE version %d: this build has no migration of that version; the database ran one this build does not hold\n", version)
	}
	if len(c.Missing) > 0 {
		fmt.Fprintf(w, "versions: MISSING %v: this build's baseline covers these versions, and this build holds no file of them, so it refuses this database\n", c.Missing)
	}
	for _, refusal := range c.Refusals {
		fmt.Fprintf(w, "versions: REFUSED %v\n", refusal)
	}
	if len(c.Pending) > 0 {
		fmt.Fprintf(w, "versions: pending, applied at the next run of the migrations: %s\n", strings.Join(c.Pending, ", "))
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
	check.Missing = MissingCovers(migrations, versions)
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
