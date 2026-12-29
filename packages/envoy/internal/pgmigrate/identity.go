package pgmigrate

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"log/slog"
	"regexp"
	"slices"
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

func (m Migration) acceptsIdentity(id Identity) bool {
	return id == m.Identity() || slices.Contains(m.Replaces, id)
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

// EarlierTexts takes FirstText only for a store that StatementRule holds: under ReplacesRule an edit
// can change a statement, so a file's first text need not hold the file's statements.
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
	for _, row := range recorded {
		migration, ok := byVersion[row.Version]
		switch {
		case !ok:
			check.NoFile = append(check.NoFile, row.Version)
		case row.Unnamed:
			check.Backfills = append(check.Backfills, Fix{Version: row.Version, To: migration.RecordedIdentity()})
		case !migration.acceptsIdentity(row.Identity):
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
	return readRecorded(ctx, q, table, selected, nil)
}

func readRecorded(ctx context.Context, q Querier, table string, selected []string, raw *[]storedVersionRow) ([]Recorded, error) {
	rows, err := q.Query(ctx, "select version, "+strings.Join(selected, ", ")+" from "+pgx.Identifier{table}.Sanitize()+" order by version", pgx.QueryExecModeExec)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", table, err)
	}
	recorded, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (Recorded, error) {
		stored, err := scanStoredVersion(row)
		if err != nil {
			return Recorded{}, err
		}
		if raw != nil {
			*raw = append(*raw, stored)
		}
		return stored.recorded(), nil
	})
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", table, err)
	}
	return recorded, nil
}

func ReconcileRecorded(ctx context.Context, q versionTable, table string, migrations []Migration) ([]Recorded, []Fix, error) {
	recorded, err := readRecorded(ctx, q, table, IdentityColumnNames, nil)
	if err != nil {
		return nil, nil, err
	}
	fixes, err := reconcileRows(ctx, q, table, migrations, recorded, nil)
	if err != nil {
		return nil, nil, err
	}
	return recorded, fixes, nil
}

func reconcileRows(ctx context.Context, q versionTable, table string, migrations []Migration, recorded []Recorded, raw *[]storedVersionRow) ([]Fix, error) {
	fixes, err := Reconcile(migrations, recorded)
	if err != nil {
		return nil, err
	}
	return fixes, writeFixes(ctx, q, table, fixes, raw)
}

func RecheckRecorded(ctx context.Context, q versionTable, table string, migrations []Migration, migration Migration) (bool, []Fix, error) {
	return (*RecordedStep)(nil).RecheckRecorded(ctx, q, table, migrations, migration)
}

// RecheckRecorded compares the table with the last accepted digest before judging every row.
// After a full check, it retains the values PostgreSQL returned from any backfill only when a
// later full check would accept them as they are.
func (step *RecordedStep) RecheckRecorded(ctx context.Context, q versionTable, table string, migrations []Migration, migration Migration) (applied bool, fixes []Fix, err error) {
	var name, checksum, text *string
	err = q.QueryRow(ctx, "select name, checksum, applied_checksum from "+pgx.Identifier{table}.Sanitize()+" where version = $1::bigint", pgx.QueryExecModeExec, migration.Version).Scan(&name, &checksum, &text)
	if errors.Is(err, pgx.ErrNoRows) {
		fixes, err = step.recheckAll(ctx, q, table, migrations)
		return false, fixes, err
	}
	if err != nil {
		return false, nil, fmt.Errorf("read what %s records of migration %s: %w", table, migration.Name, err)
	}
	if step != nil {
		step.expected = nil
	}
	fixes, err = reconcileRows(ctx, q, table, []Migration{migration}, []Recorded{recordedRow(migration.Version, name, checksum, text)}, nil)
	return true, fixes, err
}

func writeFixes(ctx context.Context, q versionTable, table string, fixes []Fix, raw *[]storedVersionRow) error {
	if len(fixes) == 0 {
		return nil
	}
	update := "update " + pgx.Identifier{table}.Sanitize() + " set name = $2, checksum = $3 where version = $1::bigint"
	for _, fix := range fixes {
		args := []any{pgx.QueryExecModeExec, fix.Version, fix.To.Name, fix.To.Checksum}
		if raw == nil || *raw == nil {
			if _, err := q.Exec(ctx, update, args...); err != nil {
				return fmt.Errorf("record the identity of version %d in %s: %w", fix.Version, table, err)
			}
			continue
		}
		stored, written, err := writeStoredVersion(ctx, q, update, args...)
		if err != nil {
			return fmt.Errorf("record the identity of version %d in %s: %w", fix.Version, table, err)
		}
		index, found := slices.BinarySearchFunc(*raw, fix.Version, func(r storedVersionRow, version int) int {
			return cmp.Compare(r.version, version)
		})
		if written != 1 || stored == nil || stored.version != fix.Version || !found {
			*raw = nil
			continue
		}
		(*raw)[index] = *stored
	}
	return nil
}

func Record(ctx context.Context, q versionTable, table string, migration Migration) error {
	return (*RecordedStep)(nil).Record(ctx, q, table, migration)
}

func (step *RecordedStep) Record(ctx context.Context, q versionTable, table string, migration Migration) error {
	recorded := migration.RecordedIdentity()
	insert := "insert into " + pgx.Identifier{table}.Sanitize() + " (version, name, checksum, applied_checksum) values ($1::bigint, $2, $3, $4)"
	args := []any{pgx.QueryExecModeExec, migration.Version, recorded.Name, recorded.Checksum, migration.AppliedChecksum()}
	var written int64
	var err error
	if step == nil || step.expected == nil {
		tag, execErr := q.Exec(ctx, insert, args...)
		written, err = tag.RowsAffected(), execErr
	} else {
		var stored *storedVersionRow
		stored, written, err = writeStoredVersion(ctx, q, insert, args...)
		if err == nil && written == 1 && stored != nil && stored.acceptedBy(migration) {
			step.inserted = stored
		} else {
			step.expected = nil
		}
	}
	if err != nil {
		return fmt.Errorf("record migration %s: %w", migration.Name, err)
	}
	if written != 1 {
		return fmt.Errorf("record migration %s: the insert into %s wrote %d rows, want 1: a trigger or rule on that table kept the row out", migration.Name, table, written)
	}
	return nil
}

type storedVersionRow struct {
	version                 int
	name, checksum, applied *string
}

func (r storedVersionRow) recorded() Recorded {
	return recordedRow(r.version, r.name, r.checksum, r.applied)
}

func (r storedVersionRow) acceptedBy(m Migration) bool {
	row := r.recorded()
	return row.Version == m.Version && !row.Unnamed && m.acceptsIdentity(row.Identity) &&
		(row.Applied == "" || m.acceptsText(row.Applied))
}

func scanStoredVersion(row pgx.CollectableRow) (storedVersionRow, error) {
	var stored storedVersionRow
	err := row.Scan(&stored.version, &stored.name, &stored.checksum, &stored.applied)
	return stored, err
}

func writeStoredVersion(ctx context.Context, q Querier, statement string, args ...any) (*storedVersionRow, int64, error) {
	rows, err := q.Query(ctx, statement+" returning version, name, checksum, applied_checksum", args...)
	if err != nil {
		return nil, 0, err
	}
	row, err := pgx.CollectExactlyOneRow(rows, scanStoredVersion)
	written := rows.CommandTag().RowsAffected()
	if errors.Is(err, pgx.ErrNoRows) || errors.Is(err, pgx.ErrTooManyRows) {
		return nil, written, rows.Err()
	}
	return &row, written, err
}

// A RecordedFingerprint belongs to one run over a single migration set. The zero value starts
// with a full check and keeps its digest only after a successful attempt.
type RecordedFingerprint struct {
	expected   *recordedDigest
	fast, full int64
}

// RecordedStep keeps the digest and the returned insert separate until the attempt commits.
// A nil step uses the version table without keeping a digest.
type RecordedStep struct {
	run      *RecordedFingerprint
	expected *recordedDigest
	inserted *storedVersionRow
}

// BeginStep transfers the previous digest to the attempt so a retry after any failed or
// interrupted attempt starts without one.
func (run *RecordedFingerprint) BeginStep() *RecordedStep {
	if run == nil {
		return nil
	}
	step := &RecordedStep{run: run, expected: run.expected}
	run.expected = nil
	return step
}

// Commit publishes the step's digest after its writes commit.
func (step *RecordedStep) Commit(ctx context.Context) {
	if step == nil || step.expected == nil || ctx.Err() != nil {
		return
	}
	if step.inserted != nil && !step.expected.append(*step.inserted) {
		return
	}
	step.run.expected = step.expected
}

// Rechecks counts the full checks and the ones a matching fingerprint replaced.
func (run *RecordedFingerprint) Rechecks() (fast, full int64) {
	return run.fast, run.full
}

func (step *RecordedStep) recheckAll(ctx context.Context, q versionTable, table string, migrations []Migration) ([]Fix, error) {
	var raw []storedVersionRow
	var capture *[]storedVersionRow
	if step != nil {
		if expected := step.expected; expected != nil {
			count, sum, err := readRecordedDigest(ctx, q, table)
			if err != nil {
				return nil, err
			}
			if count == expected.count && sum == expected.sum() {
				step.run.fast++
				return nil, nil
			}
		}
		step.expected = nil
		step.run.full++
		raw = []storedVersionRow{}
		capture = &raw
	}
	recorded, err := readRecorded(ctx, q, table, IdentityColumnNames, capture)
	if err != nil {
		return nil, err
	}
	fixes, err := reconcileRows(ctx, q, table, migrations, recorded, capture)
	if step != nil && err == nil && raw != nil {
		if len(fixes) > 0 {
			for i, row := range raw {
				recorded[i] = row.recorded()
			}
			owed, err := Reconcile(migrations, recorded)
			if err != nil || len(owed) != 0 {
				return fixes, nil
			}
		}
		step.expected = newRecordedDigest(raw)
	}
	return fixes, err
}

const recordedTextFrame = `case when %[1]s is null then '\x00'::bytea else
	'\x01'::bytea operator(pg_catalog.||) pg_catalog.int4send(pg_catalog.octet_length(%[1]s))
	operator(pg_catalog.||) %[1]s end`

var recordedDigestQuery = fmt.Sprintf(`select pg_catalog.count(*),
	pg_catalog.sha256(coalesce(pg_catalog.string_agg(pg_catalog.int8send(version)
		operator(pg_catalog.||) %[1]s operator(pg_catalog.||) %[2]s operator(pg_catalog.||) %[3]s,
		''::bytea order by version), ''::bytea))
	from (select version::bigint, pg_catalog.convert_to(name, 'UTF8') as name,
		pg_catalog.convert_to(checksum, 'UTF8') as checksum,
		pg_catalog.convert_to(applied_checksum, 'UTF8') as applied_checksum from `,
	fmt.Sprintf(recordedTextFrame, "name"), fmt.Sprintf(recordedTextFrame, "checksum"), fmt.Sprintf(recordedTextFrame, "applied_checksum"))

func readRecordedDigest(ctx context.Context, q Querier, table string) (int64, [sha256.Size]byte, error) {
	var count int64
	var sum []byte
	err := q.QueryRow(ctx, recordedDigestQuery+pgx.Identifier{table}.Sanitize()+") as versions", pgx.QueryExecModeExec).Scan(&count, &sum)
	if err != nil {
		return 0, [sha256.Size]byte{}, fmt.Errorf("read the fingerprint of %s: %w", table, err)
	}
	if len(sum) != sha256.Size {
		return 0, [sha256.Size]byte{}, fmt.Errorf("read the fingerprint of %s: got %d bytes, want %d", table, len(sum), sha256.Size)
	}
	return count, [sha256.Size]byte(sum), nil
}

type recordedDigest struct {
	hash        hash.Hash
	count       int64
	lastVersion int
}

func newRecordedDigest(rows []storedVersionRow) *recordedDigest {
	digest := &recordedDigest{hash: sha256.New()}
	for _, row := range rows {
		if !digest.append(row) {
			return nil
		}
	}
	return digest
}

func (d *recordedDigest) append(row storedVersionRow) bool {
	if d.count != 0 && row.version <= d.lastVersion {
		return false
	}
	var buf [256]byte
	encoded := binary.BigEndian.AppendUint64(buf[:0], uint64(row.version))
	for _, field := range []*string{row.name, row.checksum, row.applied} {
		if field == nil {
			encoded = append(encoded, 0)
			continue
		}
		encoded = append(encoded, 1)
		encoded = binary.BigEndian.AppendUint32(encoded, uint32(len(*field)))
		encoded = append(encoded, *field...)
	}
	d.hash.Write(encoded)
	d.count++
	d.lastVersion = row.version
	return true
}

func (d *recordedDigest) sum() [sha256.Size]byte {
	var sum [sha256.Size]byte
	d.hash.Sum(sum[:0])
	return sum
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
