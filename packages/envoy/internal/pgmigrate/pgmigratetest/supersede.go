package pgmigratetest

import (
	"context"
	"log/slog"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testwait"
)

// SupersedeDatabase is the database RunSupersedeChecks's runner records its versions in, as a
// store's pool reaches it: a Database whose pool's configuration (Config) opens the second session
// that holds a row lock while the runner migrates.
type SupersedeDatabase interface {
	Database
	Config() *pgxpool.Config
}

// supersedeLockTimeout is the lock_timeout of every store RunSupersedeChecks opens. A runner that
// ran L's ALTER TABLE behind the row lock the second session holds would wait all of it and then
// fail, so a migrate that ends inside it waited for no such lock. It is short, so the control that
// applies L's text gives up within seconds, and long enough that the rest of a migrate, a few
// transactions of a few statements each, ends inside it on a loaded machine.
const supersedeLockTimeout = 2 * time.Second

// The files RunSupersedeChecks's sets share. 0001 creates t, supersede_held, with a seeded row.
// Each fixture's L, 0002, is the landed migration the set supersedes (supersedeFixture), and N,
// 0003 (supersedeFixture.superseding), supersedes L and touches nothing of t: it creates
// supersedingMade alone.
const (
	supersedeHeldName = "0001_held.up.sql"
	supersedeHeld     = "create table supersede_held (id integer primary key, note text);\ninsert into supersede_held (id, note) values (1, 'seeded');\n"
	supersedingName   = "0003_superseding.up.sql"
	supersedingMade   = "supersede_new"
)

// supersedeFixture is one mode's L in RunSupersedeChecks: its file's name and text, the identity
// a runner records of it (pgmigrate.Migration.RecordedIdentity), and made, the relation its text
// alone makes, by which the checks tell whether a runner ran that text.
type supersedeFixture struct {
	mode, name, text, made string
	nonTransactional       bool
	recorded               pgmigrate.Identity
}

// transactionalLanded is the transactional L: it creates the marker table supersede_marker and
// alters t, which takes ACCESS EXCLUSIVE on t. It keeps the text it first landed with in a replaces
// line, so the identity a runner records of it is that text's and not its own: a runner that
// recorded the file's own identity for the skip would show.
func transactionalLanded() supersedeFixture {
	const name = "0002_landed.up.sql"
	const first = "create table supersede_marker (id integer);\nalter table supersede_held add column landed text;\n"
	return supersedeFixture{
		mode: "transactional", name: name, made: "supersede_marker",
		text:     first + "-- replaces: " + identity(name, first).String() + "\n",
		recorded: identity(name, first),
	}
}

// nonTransactionalLanded is the non-transactional L: one CREATE INDEX CONCURRENTLY IF NOT EXISTS on
// t, the index supersede_held_note.
func nonTransactionalLanded() supersedeFixture {
	const name = "0002_landed_index.up.sql"
	const text = "-- pgmigrate:non-transactional\ncreate index concurrently if not exists supersede_held_note on supersede_held (note)\n"
	return supersedeFixture{mode: "non-transactional", name: name, text: text, made: "supersede_held_note", nonTransactional: true, recorded: identity(name, text)}
}

// superseding is the text of N, which supersedes l: its supersedes line, naming l's identity, and
// the one statement that creates supersedingMade.
func (l supersedeFixture) superseding() string {
	return "-- pgmigrate:supersedes " + identity(l.name, l.text).String() + "\ncreate table " + supersedingMade + " (id integer);\n"
}

// RunSupersedeChecks holds one store's runner to the skip of a migration its set supersedes
// (pgmigrate.SkipSuperseded), against the version table table of each empty database fresh opens,
// with the runner fresh answers for it under the lock_timeout it is given. Each set is 0001, which
// creates t with a seeded row, L and N, which supersedes L. Each fixture runs in a subtest named for
// its mode: the transactional L, which creates a marker table and alters t, and, where
// appliesNonTransactional says the runner applies non-transactional files, as Dispatch's does, the
// non-transactional L, one concurrent index build on t. For each:
//
//   - on a database migrated through 0001 alone, the version before L, as a database that has not
//     applied L is, migrate with the full set runs none of L's text (what L makes does not exist),
//     records L's version with the identity a runner records of L, no applied_checksum and N's
//     version as its superseded_by, applies N, and logs one skip line naming L and N;
//   - for the transactional L, the same while a second session holds a row lock on t in an open
//     transaction, which L's ALTER TABLE would wait behind: migrate ends within the runner's
//     lock_timeout;
//   - on a database that applied L, migrated first with the set without N, migrate with the full
//     set leaves L's row as it is, applied_at included and superseded_by null, applies N and logs
//     no skip. Its control is the set without N, under which the runner runs L's text: what L
//     makes exists, so its absence above says the text did not run.
//
// A runner that does not apply non-transactional files, as the broker's does not, is held instead
// to refusing a set that holds one before it applies anything, superseded or not, naming the file.
//
// The control of the whole is a runner that applies a superseded migration's text: with no second
// session, what L makes exists after migrate; with the second session holding its row lock, the
// transactional migrate waits out its lock_timeout behind it and fails. Each failure names the
// runner's table and the mode.
//
// It swaps the default logger (logtest.SetDefault) in each subtest to read the skip lines
// pgmigrate logs through it, so its caller is not parallel.
func RunSupersedeChecks(t *testing.T, table string, appliesNonTransactional bool, fresh func(t *testing.T, lockTimeout time.Duration) (SupersedeDatabase, Migrate)) {
	t.Helper()
	ctx := context.Background()
	held := identity(supersedeHeldName, supersedeHeld)
	heldRow := pgmigrate.Recorded{Version: 1, Identity: held, Applied: held.Checksum}
	before := identitySet(map[string]string{supersedeHeldName: supersedeHeld})
	migrated := func(t *testing.T, migrate Migrate, set map[string]string, what string) {
		t.Helper()
		if err := migrate(ctx, identitySet(set)); err != nil {
			t.Fatalf("the runner of %s, migrating %s: %v", table, what, err)
		}
	}
	want := func(t *testing.T, db SupersedeDatabase, rows ...pgmigrate.Recorded) {
		t.Helper()
		got, err := pgmigrate.ReadRecorded(ctx, db, table)
		if err != nil {
			t.Fatalf("read %s: %v", table, err)
		}
		if !reflect.DeepEqual(got, rows) {
			t.Errorf("%s records %+v, want %+v", table, got, rows)
		}
		// ReadRecorded represents both null and empty applied text as "", and both null and
		// zero superseded_by as 0. The stored nulls, not just those representations, are owed.
		for _, row := range rows {
			var appliedNull, supersededNull bool
			if err := db.QueryRow(ctx, "select applied_checksum is null, superseded_by is null from "+pgx.Identifier{table}.Sanitize()+" where version = $1", row.Version).Scan(&appliedNull, &supersededNull); err != nil {
				t.Fatalf("read the null history columns of %s version %d: %v", table, row.Version, err)
			}
			if appliedNull != (row.Applied == "") || supersededNull != (row.SupersededBy == 0) {
				t.Errorf("%s version %d: applied_checksum null = %v, superseded_by null = %v; want %v and %v",
					table, row.Version, appliedNull, supersededNull, row.Applied == "", row.SupersededBy == 0)
			}
		}
	}
	exists := func(t *testing.T, db SupersedeDatabase, relation string) bool {
		t.Helper()
		var found bool
		if err := db.QueryRow(ctx, "select to_regclass($1) is not null", relation).Scan(&found); err != nil {
			t.Fatalf("look for %s: %v", relation, err)
		}
		return found
	}

	fixtures := []supersedeFixture{transactionalLanded()}
	if appliesNonTransactional {
		fixtures = append(fixtures, nonTransactionalLanded())
	}
	for _, landed := range fixtures {
		superseding := landed.superseding()
		superseder := identity(supersedingName, superseding)
		withL := map[string]string{supersedeHeldName: supersedeHeld, landed.name: landed.text}
		full := map[string]string{supersedeHeldName: supersedeHeld, landed.name: landed.text, supersedingName: superseding}
		supersedingRow := pgmigrate.Recorded{Version: 3, Identity: superseder, Applied: superseder.Checksum}
		skipLine := map[string]string{"table": table, "version": "2", "name": landed.name, "superseded_by": "3", "superseded_by_name": supersedingName}

		// skipped migrates the full set over a database at the version before L, while a second
		// session holds a row lock on t where holding says so.
		skipped := func(t *testing.T, holding bool) {
			db, migrate := fresh(t, supersedeLockTimeout)
			if err := migrate(ctx, before); err != nil {
				t.Fatalf("the runner of %s, migrating through 0001, the version before L: %v", table, err)
			}
			if holding {
				holdRow(t, db)
			}
			records := &logtest.Recorder{}
			logtest.SetDefault(t, records)
			began := time.Now()
			err := migrate(testwait.Context(t), identitySet(full))
			took := time.Since(began)
			switch {
			case err != nil && holding:
				t.Fatalf("the runner of %s, migrating the %s fixture's full set while another session holds a row lock on supersede_held, failed after %s: %v; want L skipped, so nothing waits behind that lock",
					table, landed.mode, took, err)
			case err != nil:
				t.Fatalf("the runner of %s, migrating the %s fixture's full set over a database at the version before L: %v", table, landed.mode, err)
			case holding && took >= supersedeLockTimeout:
				t.Errorf("the runner of %s took %s to migrate the %s fixture's full set while another session holds a row lock on supersede_held, not within its %s lock_timeout: something waited behind that lock",
					table, took, landed.mode, supersedeLockTimeout)
			}
			if exists(t, db, landed.made) {
				t.Errorf("the runner of %s ran the %s L's text, which it supersedes: %s exists", table, landed.mode, landed.made)
			}
			want(t, db, heldRow, pgmigrate.Recorded{Version: 2, Identity: landed.recorded, SupersededBy: 3}, supersedingRow)
			if !exists(t, db, supersedingMade) {
				t.Errorf("the runner of %s did not run N's text: %s does not exist", table, supersedingMade)
			}
			if lines := skipLines(records); len(lines) != 1 || !reflect.DeepEqual(lines[0], skipLine) {
				t.Errorf("the runner of %s logged the skip lines %v; want one %q line with %v", table, lines, pgmigrate.SkipMessage, skipLine)
			}
		}

		t.Run(landed.mode, func(t *testing.T) {
			t.Run("a database at the version before L records L skipped and applies N", func(t *testing.T) {
				skipped(t, false)
			})
			if !landed.nonTransactional {
				t.Run("while another session holds a row lock on t, the skip ends within the runner's lock_timeout", func(t *testing.T) {
					skipped(t, true)
				})
			}
			t.Run("a database that applied L keeps L's row as it is and applies N", func(t *testing.T) {
				db, migrate := fresh(t, supersedeLockTimeout)
				migrated(t, migrate, withL, "the "+landed.mode+" fixture's set without N")
				if !exists(t, db, landed.made) {
					t.Fatalf("control: the runner of %s applied the %s fixture's set without N, and %s does not exist: its absence cannot tell whether a runner ran L's text",
						table, landed.mode, landed.made)
				}
				applied := pgmigrate.Recorded{Version: 2, Identity: landed.recorded, Applied: sum(landed.text)}
				want(t, db, heldRow, applied)
				at := landedRowHistory(t, db, table)
				records := &logtest.Recorder{}
				logtest.SetDefault(t, records)
				migrated(t, migrate, full, "the "+landed.mode+" fixture's full set over a database that applied L")
				want(t, db, heldRow, applied, supersedingRow)
				if again := landedRowHistory(t, db, table); again != at {
					t.Errorf("the runner of %s changed L's row of the %s fixture from %s to %s; want it left as it is", table, landed.mode, at, again)
				}
				if !exists(t, db, supersedingMade) {
					t.Errorf("the runner of %s did not run N's text: %s does not exist", table, supersedingMade)
				}
				if lines := skipLines(records); len(lines) != 0 {
					t.Errorf("the runner of %s logged the skip lines %v over a database that applied L; want none", table, lines)
				}
			})
		})
	}

	if appliesNonTransactional {
		return
	}
	landed := nonTransactionalLanded()
	t.Run("non-transactional: the runner refuses a set that holds a non-transactional file before it applies anything, superseded or not", func(t *testing.T) {
		for _, set := range []struct {
			name  string
			files map[string]string
		}{
			{"superseded", map[string]string{supersedeHeldName: supersedeHeld, landed.name: landed.text, supersedingName: landed.superseding()}},
			{"not superseded", map[string]string{supersedeHeldName: supersedeHeld, landed.name: landed.text}},
		} {
			t.Run(set.name, func(t *testing.T) {
				db, migrate := fresh(t, supersedeLockTimeout)
				migrated(t, migrate, map[string]string{supersedeHeldName: supersedeHeld}, "through 0001, the version before L")
				err := migrate(ctx, identitySet(set.files))
				if err == nil || !strings.HasPrefix(err.Error(), "migrations refused, none applied") || !strings.Contains(err.Error(), landed.name+" is non-transactional") {
					t.Fatalf("the runner of %s, migrating a set whose %s non-transactional L is %s = %v; want its refusal before it applies anything, naming %s",
						table, landed.name, set.name, err, landed.name)
				}
				want(t, db, heldRow)
				for _, relation := range []string{landed.made, supersedingMade} {
					if exists(t, db, relation) {
						t.Errorf("the runner of %s refused the set and %s exists; want nothing applied", table, relation)
					}
				}
			})
		}
	})
}

// holdRow opens a second session on db's database and leaves a transaction open that holds t's
// seeded row, as a request that read the row to change it and has not committed does
// (select ... for update): its ROW SHARE lock on t blocks the transactional fixture's ADD COLUMN,
// while a skip takes no lock on t. The transaction is rolled back and the session closed when t
// ends.
func holdRow(t *testing.T, db SupersedeDatabase) {
	t.Helper()
	ctx := context.Background()
	holder, err := pgx.ConnectConfig(ctx, db.Config().ConnConfig)
	if err != nil {
		t.Fatalf("connect the session that holds supersede_held's row: %v", err)
	}
	t.Cleanup(func() { _ = holder.Close(context.Background()) })
	tx, err := holder.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the transaction that holds supersede_held's row: %v", err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	var id int
	if err := tx.QueryRow(ctx, "select id from supersede_held where id = 1 for update").Scan(&id); err != nil {
		t.Fatalf("hold supersede_held's row: %v", err)
	}
}

// landedRowHistory is when table on db records L's version as applied, which a later boot must
// leave unchanged along with the row's identity and applied checksum.
func landedRowHistory(t *testing.T, db SupersedeDatabase, table string) time.Time {
	t.Helper()
	var at time.Time
	if err := db.QueryRow(context.Background(), "select applied_at from "+pgx.Identifier{table}.Sanitize()+" where version = 2").Scan(&at); err != nil {
		t.Fatalf("read what %s records of L's version: %v", table, err)
	}
	return at
}

// skipLines are the attributes of each line records holds whose message is pgmigrate.SkipMessage.
func skipLines(records *logtest.Recorder) []map[string]string {
	var lines []map[string]string
	for _, record := range records.Records() {
		if record.Message != pgmigrate.SkipMessage {
			continue
		}
		attrs := map[string]string{}
		record.Attrs(func(attr slog.Attr) bool {
			attrs[attr.Key] = attr.Value.String()
			return true
		})
		lines = append(lines, attrs)
	}
	return lines
}
