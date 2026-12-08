package pgmigratetest

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// SupersedeWitnessSchema names the form of a witness, SupersedeWitness's JSON.
const SupersedeWitnessSchema = "supersede-fixture-witness/v1"

// SupersedeDB is the database a fixture is prepared in and checked on, as a *pgx.Conn or a
// *pgxpool.Pool reaches it.
type SupersedeDB interface {
	Database
	BeginTx(ctx context.Context, options pgx.TxOptions) (pgx.Tx, error)
}

// SupersedeWitness is the evidence of one database's history, from its preparation to the final
// verdict. Prepare (PrepareSupersedeWitness) records the skip's rows, the case's assertions, the
// synthetic marker's absence and the consumer setup, each as a check that passed or failed, and
// every schema_migrations row before any application boots. Each release that boots on the
// database is then observed (Observe): its /healthz commit, the case's probes for the release
// holding L, and the rows again. A failed check stops none of this, so a broken skip still reaches
// the release holding L, whose boot and probes are its evidence; but Finalize, which the caller
// must call once the last release has booted, fails while any check of the witness failed, so no
// failed check ever ends in a pass.
type SupersedeWitness struct {
	Schema string `json:"schema"`
	// Fixture is the manifest's id, and Pair and History what was prepared.
	Fixture string `json:"fixture"`
	Pair    string `json:"pair"`
	History string `json:"history"`
	// Database and DatabaseOID are the database's name and oid, which every later step holds the
	// database it is given to.
	Database    string    `json:"database"`
	DatabaseOID uint32    `json:"database_oid"`
	PreparedAt  time.Time `json:"prepared_at"`
	// Snapshot is every schema_migrations row, every column, applied_at in UTC, in version order,
	// as the head left the database before any application booted (supersedeSnapshotQuery).
	Snapshot json.RawMessage `json:"snapshot"`
	// Observations are the releases that booted on the database, in the order they were observed.
	Observations []SupersedeObservation `json:"observations"`
	// Checks are every check of every step, in the order they ran.
	Checks []SupersedeCheck `json:"checks"`
	// Final is Finalize's verdict, absent until it ran.
	Final *SupersedeFinal `json:"final,omitempty"`
}

// SupersedeObservation is one release observed serving on the database: which (landed, plain or
// head), the commit its /healthz answered (null where it answered none or no commit), and when.
type SupersedeObservation struct {
	Release string    `json:"release"`
	Commit  *string   `json:"commit"`
	At      time.Time `json:"at"`
}

// SupersedeCheck is one check of one step: the step ("prepare", "<release> <n>" for the nth
// observation of that release, or "final"), what it checked, whether it passed, and what it found.
type SupersedeCheck struct {
	Step   string `json:"step"`
	Check  string `json:"check"`
	Passed bool   `json:"passed"`
	Detail string `json:"detail"`
}

// SupersedeFinal is the verdict: whether every check passed, when, and how many failed.
type SupersedeFinal struct {
	Passed   bool      `json:"passed"`
	At       time.Time `json:"at"`
	Failures int       `json:"failures"`
}

// Failures are the witness's checks that failed, in the order they ran.
func (w *SupersedeWitness) Failures() []SupersedeCheck {
	var failed []SupersedeCheck
	for _, check := range w.Checks {
		if !check.Passed {
			failed = append(failed, check)
		}
	}
	return failed
}

func (w *SupersedeWitness) record(step, check string, failure error, passed string) {
	if failure != nil {
		w.Checks = append(w.Checks, SupersedeCheck{Step: step, Check: check, Detail: failure.Error()})
		return
	}
	w.Checks = append(w.Checks, SupersedeCheck{Step: step, Check: check, Passed: true, Detail: passed})
}

// ReadSupersedeWitness reads a witness's JSON.
func ReadSupersedeWitness(text []byte) (*SupersedeWitness, error) {
	var w SupersedeWitness
	if err := json.Unmarshal(text, &w); err != nil {
		return nil, fmt.Errorf("the supersede witness is no witness: %w", err)
	}
	if w.Schema != SupersedeWitnessSchema {
		return nil, fmt.Errorf("the supersede witness is of the schema %q, want %q", w.Schema, SupersedeWitnessSchema)
	}
	return &w, nil
}

// PrepareSupersedeWitness prepares db, an empty database, in f's history history
// (SupersedeFixture.History) with steps (PrepareSuperseded: steps.Through the migration-only
// program the caller selects for the prefix an earlier release left, steps.Head the head's,
// steps.Exec SQL on db), then checks it and answers its witness. After steps.Through it
// requires the runner of the selected prefix program to have recorded the version before L and
// neither L nor N. It answers an error, and no witness, where the database cannot be prepared,
// since then N is not installed and no release may boot on it. Otherwise each check is evidence:
// L's row records L's recorded identity, a SQL NULL applied_checksum and superseded_by N; N's row
// its recorded identity and its own text's checksum; each of the case's assertions holds; for the
// synthetic pair, the marker only L makes is absent; then the snapshot of schema_migrations is
// taken; and last the case's consumer setup runs (supersedeConsumerSetup).
func PrepareSupersedeWitness(ctx context.Context, f SupersedeFixture, history string, steps SupersedeSteps, db SupersedeDB) (*SupersedeWitness, error) {
	h, err := f.History(history)
	if err != nil {
		return nil, err
	}
	database, oid, err := supersedeDatabase(ctx, db)
	if err != nil {
		return nil, err
	}
	through := steps.Through
	steps.Through = func(ctx context.Context, version int) error {
		if err := through(ctx, version); err != nil {
			return err
		}
		return supersedePrefixRecorded(ctx, db, f, version)
	}
	exec := steps.Exec
	steps.Exec = func(ctx context.Context, statement string) error {
		if strings.TrimSpace(statement) == "" {
			return nil
		}
		return exec(ctx, statement)
	}
	if err := PrepareSuperseded(ctx, h, steps); err != nil {
		return nil, fmt.Errorf("prepare %s's %s history: %w", f.Superseding.Name, history, err)
	}
	w := &SupersedeWitness{
		Schema: SupersedeWitnessSchema, Fixture: f.ID, Pair: f.Pair, History: history,
		Database: database, DatabaseOID: oid, PreparedAt: time.Now().UTC(),
		Observations: []SupersedeObservation{}, Checks: []SupersedeCheck{},
	}
	const step = "prepare"
	w.recordRows(ctx, f, db, step)
	c := f.Case()
	for _, assertion := range c.Assertions {
		w.record(step, "assertion "+assertion.Name, supersedeAssertion(ctx, db, assertion), "the query answers "+string(assertion.Expected))
	}
	snapshot, err := supersedeSnapshot(ctx, db)
	if err != nil {
		return nil, fmt.Errorf("prepare %s's %s history: snapshot every schema_migrations row: %w", f.Superseding.Name, history, err)
	}
	w.Snapshot = snapshot
	if c.ConsumerSetup != "" {
		w.record(step, "consumer setup", supersedeConsumerSetup(ctx, db, c.ConsumerSetup), "it ran, adding and taking away no schema, relation, column, function or standalone type, changing no column's type and no schema_migrations row")
	}
	return w, nil
}

// Observe records release, one of landed, plain (the synthetic pair's alone) and head, serving on
// db at address, its base URL, as a request with header reaches it through client: each request
// names header's Host where it has one, as a proxy's host:port a fence requires, else address's
// own. It checks the commit its /healthz answers: the base's for landed and plain, any other or
// none for the head. For landed, the release holding L, it then checks each of the case's probes
// (a health read alone is no consumer proof; the synthetic pair has none, its proof being its
// marker and its skip rows). Then, for every release, the skip's rows, the synthetic marker's
// absence and the snapshot taken at preparation, unchanged. A failed check is evidence, as at
// preparation; Observe answers an error only where it cannot observe, as for another fixture's or
// database's witness, a final one, or a release the pair has not.
func (w *SupersedeWitness) Observe(ctx context.Context, f SupersedeFixture, db SupersedeDB, release string, client *http.Client, address string, header http.Header) error {
	if err := w.belongs(ctx, f, db); err != nil {
		return err
	}
	if w.Final != nil {
		return fmt.Errorf("the witness of %s's %s history is final: observe each release before Finalize", f.Superseding.Name, w.History)
	}
	switch release {
	case SupersedeLanded, SupersedeHead:
	case SupersedePlain:
		if f.Pair != SupersedeSynthetic {
			return fmt.Errorf("a real pair has no %s release: its base holds L", SupersedePlain)
		}
	default:
		return fmt.Errorf("the release %q is none of %s, %s and %s", release, SupersedeLanded, SupersedePlain, SupersedeHead)
	}
	seen := 1
	for _, observation := range w.Observations {
		if observation.Release == release {
			seen++
		}
	}
	step := fmt.Sprintf("%s %d", release, seen)
	address = strings.TrimRight(address, "/")
	commit, err := supersedeHealthCommit(ctx, client, address, header)
	w.Observations = append(w.Observations, SupersedeObservation{Release: release, Commit: commit, At: time.Now().UTC()})
	answered := "null"
	if commit != nil {
		answered = *commit
	}
	switch {
	case err != nil:
	case release == SupersedeHead && commit != nil && *commit == f.Base.Commit:
		err = fmt.Errorf("/healthz answers the commit %s, the base's: the head's build is the candidate's code", answered)
	case release != SupersedeHead && (commit == nil || *commit != f.Base.Commit):
		err = fmt.Errorf("/healthz answers the commit %s, and the base is %s: the %s release is the base's code", answered, f.Base.Commit, release)
	}
	w.record(step, "health commit", err, "/healthz answers the commit "+answered)
	if release == SupersedeLanded {
		for _, probe := range f.Case().ConsumerProbes {
			w.record(step, "probe "+probe.Name, supersedeProbe(ctx, client, address, header, probe), "GET "+probe.Path+" answers 200 and matches "+string(probe.Expected))
		}
	}
	w.recordRows(ctx, f, db, step)
	w.recordSnapshot(ctx, db, step)
	return nil
}

// Finalize is the verdict, which the caller must reach once the last release has booted: it
// checks, as the step "final", that the release holding L was observed, that the history's first
// application was the one it boots first (the release holding L, landed, over before-l; the head
// over from-empty), and that the head was observed last, after every old release; then the skip's
// rows, the synthetic marker's absence and the snapshot, unchanged. It records Final and answers
// an error naming the fixture, the history and every failed check of every step, those of the
// preparation and the observations among them, or nil where none failed. It may run again: each
// run replaces the last one's own checks.
func (w *SupersedeWitness) Finalize(ctx context.Context, f SupersedeFixture, db SupersedeDB) error {
	if err := w.belongs(ctx, f, db); err != nil {
		return err
	}
	const step = "final"
	w.Checks = slices.DeleteFunc(w.Checks, func(check SupersedeCheck) bool { return check.Step == step })
	var order []string
	landed := false
	for _, observation := range w.Observations {
		order = append(order, observation.Release)
		landed = landed || observation.Release == SupersedeLanded
	}
	var err error
	if !landed {
		err = fmt.Errorf("the release holding L was never observed, so nothing shows it served on this history: observed %v", order)
	}
	w.record(step, "the release holding L served", err, fmt.Sprintf("observed %v", order))
	// Over before-l the release holding L boots first and writes the suites' rows, and the head
	// boots after it; over from-empty the head boots first.
	first := SupersedeLanded
	if w.History == SupersedeFromEmpty {
		first = SupersedeHead
	}
	err = nil
	if len(order) == 0 || order[0] != first {
		err = fmt.Errorf("the %s history boots %s first, and the releases observed are %v", w.History, first, order)
	}
	w.record(step, "the history's first application", err, "the first release observed is "+first)
	err = nil
	if len(order) == 0 || order[len(order)-1] != SupersedeHead {
		err = fmt.Errorf("the head must boot again after every old release, and the releases observed are %v", order)
	}
	w.record(step, "the head boots last", err, "the last release observed is the head")
	w.recordRows(ctx, f, db, step)
	w.recordSnapshot(ctx, db, step)
	failures := w.Failures()
	w.Final = &SupersedeFinal{Passed: len(failures) == 0, At: time.Now().UTC(), Failures: len(failures)}
	if len(failures) == 0 {
		return nil
	}
	lines := make([]string, len(failures))
	for i, failure := range failures {
		lines[i] = fmt.Sprintf("%s: %s: %s", failure.Step, failure.Check, failure.Detail)
	}
	return fmt.Errorf("the %s supersede fixture of %s, history %s: %d checks failed:\n%s",
		f.Pair, f.Superseding.Name, w.History, len(failures), strings.Join(lines, "\n"))
}

// belongs refuses a witness of another fixture or another database than f and db.
func (w *SupersedeWitness) belongs(ctx context.Context, f SupersedeFixture, db SupersedeDB) error {
	if w.Fixture != f.ID {
		return fmt.Errorf("the witness is of the fixture %s, not %s", w.Fixture, f.ID)
	}
	database, oid, err := supersedeDatabase(ctx, db)
	if err != nil {
		return err
	}
	if database != w.Database || oid != w.DatabaseOID {
		return fmt.Errorf("the witness of the %s history is of the database %s (oid %d), not %s (oid %d)", w.History, w.Database, w.DatabaseOID, database, oid)
	}
	return nil
}

// recordRows records the checks of the skip's rows and, for the synthetic pair, of the marker.
func (w *SupersedeWitness) recordRows(ctx context.Context, f SupersedeFixture, db SupersedeDB, step string) {
	for _, record := range []struct {
		role string
		file SupersedeFile
	}{{"skip record of L", f.Landed}, {"applied record of N", f.Superseding}} {
		detail, err := supersedeRecord(ctx, db, record.file, f.Landed, f.Superseding)
		w.record(step, record.role+" "+record.file.Name, err, detail)
	}
	if f.Pair == SupersedeSynthetic {
		var exists bool
		err := db.QueryRow(ctx, "select to_regclass($1) is not null", SupersedeRowsMarker).Scan(&exists)
		if err == nil && exists {
			err = fmt.Errorf("%s exists: a release ran L's text after the head skipped it", SupersedeRowsMarker)
		}
		w.record(step, "marker "+SupersedeRowsMarker+" absent", err, SupersedeRowsMarker+" does not exist")
	}
}

// recordSnapshot records whether every schema_migrations row is as the preparation left it.
func (w *SupersedeWitness) recordSnapshot(ctx context.Context, db SupersedeDB, step string) {
	snapshot, err := supersedeSnapshot(ctx, db)
	if err == nil {
		if differ := SupersedeJSONEqual(w.Snapshot, snapshot); differ != nil {
			err = fmt.Errorf("schema_migrations changed since the head prepared the database: %w", differ)
		}
	}
	w.record(step, "schema_migrations unchanged", err, "every schema_migrations row, applied_at included, is as the head left it before any application booted")
}

// supersedeDatabase is the name and oid of the database db reaches.
func supersedeDatabase(ctx context.Context, db pgmigrate.Querier) (string, uint32, error) {
	var name string
	var oid uint32
	if err := db.QueryRow(ctx, "select datname, oid from pg_database where datname = current_database()").Scan(&name, &oid); err != nil {
		return "", 0, fmt.Errorf("read the database's name: %w", err)
	}
	return name, oid, nil
}

// supersedePrefixRecorded holds the prefix program's runner, run through version, to the prefix
// it leaves: the version before L recorded, and neither L nor N.
func supersedePrefixRecorded(ctx context.Context, db SupersedeDB, f SupersedeFixture, version int) error {
	var recorded []int64
	if err := db.QueryRow(ctx, `select coalesce(array_agg(version order by version), '{}') from schema_migrations where version = any($1)`,
		[]int64{int64(version), int64(f.Landed.Version), int64(f.Superseding.Version)}).Scan(&recorded); err != nil {
		return fmt.Errorf("read what the prefix program's runner recorded: %w", err)
	}
	if !slices.Equal(recorded, []int64{int64(version)}) {
		return fmt.Errorf("after the prefix program's runner migrated through %d, schema_migrations records %v of %d, L %d and N %d; want %d alone",
			version, recorded, version, f.Landed.Version, f.Superseding.Version, version)
	}
	return nil
}

// supersedeRecord checks the row of file, L or N, and answers what it records.
func supersedeRecord(ctx context.Context, db SupersedeDB, file, landed, superseding SupersedeFile) (string, error) {
	var name, checksum, applied sql.NullString
	var by sql.NullInt64
	err := db.QueryRow(ctx, `select name, checksum, applied_checksum, superseded_by from schema_migrations where version = $1`, file.Version).
		Scan(&name, &checksum, &applied, &by)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", fmt.Errorf("schema_migrations has no row for version %d", file.Version)
	}
	if err != nil {
		return "", fmt.Errorf("read the row of version %d: %w", file.Version, err)
	}
	found := fmt.Sprintf("version %d records %s sha256:%s, applied_checksum %s, superseded_by %s",
		file.Version, nullText(name), nullText(checksum), nullText(applied), nullNumber(by))
	var problems []string
	if !name.Valid || !checksum.Valid || (pgmigrate.Identity{Name: name.String, Checksum: checksum.String}).String() != file.Recorded {
		problems = append(problems, "the recorded identity "+file.Recorded)
	}
	if file == landed {
		if applied.Valid {
			problems = append(problems, "a SQL NULL applied_checksum, since none of L's text ran")
		}
		if !by.Valid || by.Int64 != int64(superseding.Version) {
			problems = append(problems, fmt.Sprintf("superseded_by %d", superseding.Version))
		}
	} else {
		if !applied.Valid || applied.String != file.Checksum {
			problems = append(problems, "the applied_checksum "+file.Checksum+" of N's own text")
		}
		if by.Valid {
			problems = append(problems, "a SQL NULL superseded_by")
		}
	}
	if len(problems) > 0 {
		return "", fmt.Errorf("%s; want %s", found, strings.Join(problems, ", "))
	}
	return found, nil
}

func nullText(value sql.NullString) string {
	if !value.Valid {
		return "NULL"
	}
	return value.String
}

func nullNumber(value sql.NullInt64) string {
	if !value.Valid {
		return "NULL"
	}
	return fmt.Sprint(value.Int64)
}

// supersedeAssertion runs assertion's query in a read-only transaction of its own, so it changes
// nothing, and holds its answer to exactly one row of one json or jsonb value, equal to the
// assertion's expected value. A second row or column is a failure of the assertion, never a value
// passed over.
func supersedeAssertion(ctx context.Context, db SupersedeDB, assertion SupersedeAssertion) error {
	tx, err := db.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		return fmt.Errorf("begin the assertion's read-only transaction: %w", err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	rows, err := tx.Query(ctx, assertion.Query)
	if err != nil {
		return fmt.Errorf("the query: %w", err)
	}
	defer rows.Close()
	fields := rows.FieldDescriptions()
	if len(fields) != 1 {
		return fmt.Errorf("the query answers %d columns; want one json or jsonb column", len(fields))
	}
	if fields[0].DataTypeOID != pgtype.JSONOID && fields[0].DataTypeOID != pgtype.JSONBOID {
		return fmt.Errorf("the query answers its column %s of the type oid %d; want json or jsonb", fields[0].Name, fields[0].DataTypeOID)
	}
	if !rows.Next() {
		if err := rows.Err(); err != nil {
			return fmt.Errorf("the query: %w", err)
		}
		return fmt.Errorf("the query answers no row; want one")
	}
	var answer []byte
	if err := rows.Scan(&answer); err != nil {
		return fmt.Errorf("read the query's answer: %w", err)
	}
	// A second row is a failure whatever it holds, so it is never read.
	if rows.Next() {
		return fmt.Errorf("the query answers more than one row; want one")
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("the query: %w", err)
	}
	if answer == nil {
		return fmt.Errorf("the query answers SQL NULL, no JSON value; want %s", assertion.Expected)
	}
	if err := SupersedeJSONEqual(assertion.Expected, answer); err != nil {
		return fmt.Errorf("the query answers %s; want %s: %w", excerpt(answer), assertion.Expected, err)
	}
	return nil
}

// supersedeSnapshotQuery reads every schema_migrations row, each column, with applied_at as UTC
// microseconds whatever the session's time zone, in version order, as one jsonb array.
const supersedeSnapshotQuery = `select coalesce(jsonb_agg(to_jsonb(m) || jsonb_build_object('applied_at',
    to_char(m.applied_at at time zone 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS.US"Z"')) order by m.version), '[]'::jsonb)::text
from schema_migrations m`

func supersedeSnapshot(ctx context.Context, db pgmigrate.Querier) (json.RawMessage, error) {
	var snapshot string
	if err := db.QueryRow(ctx, supersedeSnapshotQuery).Scan(&snapshot); err != nil {
		return nil, err
	}
	return json.RawMessage(snapshot), nil
}

// supersedeSchemaObjects lists, one line each, outside Postgres's own schemas: every schema; every
// relation (a table, an index, a view, a sequence and the rest of pg_class) by its name and kind;
// every column by its name and type; every function by its name and identity arguments; and every
// standalone type (a domain, an enum, a range or a multirange) by its name. Composite types have
// relations and columns, listed above. It reads no definition: not a function's body, a constraint,
// a default, an index's expression, a trigger or a policy.
const supersedeSchemaObjects = `with spaces as (
    select oid, nspname from pg_namespace
    where nspname not in ('pg_catalog', 'information_schema') and nspname !~ '^pg_(toast|temp|toast_temp)'
)
select line from (
    select format('schema %I', s.nspname) as line from spaces s
    union all
    select format('relation %s %I.%I', c.relkind, s.nspname, c.relname) from pg_class c join spaces s on s.oid = c.relnamespace
    union all
    select format('column %I.%I.%I %s', s.nspname, c.relname, a.attname, format_type(a.atttypid, a.atttypmod))
    from pg_attribute a join pg_class c on c.oid = a.attrelid join spaces s on s.oid = c.relnamespace
    where a.attnum > 0 and not a.attisdropped
    union all
    select format('function %I.%I(%s)', s.nspname, p.proname, pg_get_function_identity_arguments(p.oid))
    from pg_proc p join spaces s on s.oid = p.pronamespace
    union all
    select format('type %I.%I', s.nspname, t.typname) from pg_type t join spaces s on s.oid = t.typnamespace
    where t.typtype in ('d', 'e', 'r', 'm')
) objects`

// supersedeConsumerSetup runs setup in one transaction and commits it only where the objects
// supersedeSchemaObjects lists and every schema_migrations row are the same after it as before it.
// So it refuses a setup that adds, drops or renames such an object or changes a column's type, as
// one that creates the table N did not keep would, and leaves every other change of a definition,
// such as a function's body, a constraint or a default, to the case's review: a setup must write
// rows alone (SupersedeCase.ConsumerSetup). A setup that fails, as over a table N did not keep, is
// rolled back and its error is the check's, beside the probes that then fail; the assertions ran
// before it, so no row it writes hides one the migrations lost.
func supersedeConsumerSetup(ctx context.Context, db SupersedeDB, setup string) error {
	tx, err := db.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return fmt.Errorf("begin the consumer setup's transaction: %w", err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	objects := func() ([]string, json.RawMessage, error) {
		rows, err := tx.Query(ctx, supersedeSchemaObjects)
		if err != nil {
			return nil, nil, fmt.Errorf("list the schema's objects: %w", err)
		}
		lines, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return nil, nil, fmt.Errorf("list the schema's objects: %w", err)
		}
		slices.Sort(lines)
		snapshot, err := supersedeSnapshot(ctx, tx)
		return lines, snapshot, err
	}
	before, migrations, err := objects()
	if err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, setup); err != nil {
		return fmt.Errorf("the consumer setup failed, and nothing it wrote is kept: %w", err)
	}
	after, migrationsAfter, err := objects()
	if err != nil {
		return err
	}
	if added, removed := lineDifference(before, after), lineDifference(after, before); len(added) > 0 || len(removed) > 0 {
		return fmt.Errorf("the consumer setup changed the schema objects the migrations alone make, and nothing it wrote is kept: it made %v and took away %v", added, removed)
	}
	if err := SupersedeJSONEqual(migrations, migrationsAfter); err != nil {
		return fmt.Errorf("the consumer setup changed schema_migrations, and nothing it wrote is kept: %w", err)
	}
	return tx.Commit(ctx)
}

// lineDifference is each line of b that a, sorted, does not hold.
func lineDifference(a, b []string) []string {
	var missing []string
	for _, line := range b {
		if _, found := slices.BinarySearch(a, line); !found {
			missing = append(missing, line)
		}
	}
	return missing
}

// supersedeHealthCommit reads the commit address's /healthz answers, null where it names none.
func supersedeHealthCommit(ctx context.Context, client *http.Client, address string, header http.Header) (*string, error) {
	body, err := supersedeGet(ctx, client, address+"/healthz", header)
	if err != nil {
		return nil, err
	}
	var health struct {
		Commit *string `json:"commit"`
	}
	if err := json.Unmarshal(body, &health); err != nil {
		return nil, fmt.Errorf("GET /healthz answers no health: %w: %s", err, excerpt(body))
	}
	return health.Commit, nil
}

// supersedeProbe asks probe's read of the release at address and matches its answer.
func supersedeProbe(ctx context.Context, client *http.Client, address string, header http.Header, probe SupersedeProbe) error {
	body, err := supersedeGet(ctx, client, address+probe.Path, header)
	if err != nil {
		return err
	}
	if err := SupersedeJSONMatch(probe.Expected, body); err != nil {
		return fmt.Errorf("GET %s answers %s, which does not match %s: %w", probe.Path, excerpt(body), probe.Expected, err)
	}
	return nil
}

// supersedeGet is the body of a GET of url that answers 200, at most 16 MiB of it. A Host entry of
// header becomes the request's Host: Go's client sends request.Host, never a Host entry of the
// header. Its error names the path and the status, never the request's header.
func supersedeGet(ctx context.Context, client *http.Client, url string, header http.Header) ([]byte, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, fmt.Errorf("make the request: %w", err)
	}
	maps.Copy(request.Header, header)
	if host := header.Get("Host"); host != "" {
		request.Host = host
	}
	request.Header.Set("Accept", "application/json")
	response, err := client.Do(request)
	if err != nil {
		return nil, fmt.Errorf("GET %s: %w", request.URL.RequestURI(), err)
	}
	defer response.Body.Close()
	const limit = 16 << 20
	body, err := io.ReadAll(io.LimitReader(response.Body, limit+1))
	if err != nil {
		return nil, fmt.Errorf("GET %s: read the answer: %w", request.URL.RequestURI(), err)
	}
	if len(body) > limit {
		return nil, fmt.Errorf("GET %s answers more than %d bytes", request.URL.RequestURI(), limit)
	}
	if response.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("GET %s answers %d: %s", request.URL.RequestURI(), response.StatusCode, excerpt(body))
	}
	return body, nil
}
