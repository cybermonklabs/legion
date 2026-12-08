// Package pgmigrate holds what Envoy's two Postgres migration runners share: Dispatch's
// (internal/dispatch/store) and the secrets broker's (internal/cipher/store). Both record an
// applied migration by its version and its file's identity, its name and the sha256 of its text
// (Identity), and apply every version they have not recorded, so both trust the set they embed to
// give each version one file, and both run a migration's statements under locks that production's
// reads and writes queue behind. Load refuses a set either runner would apply other than as
// written, before the runner opens a transaction, and LoadBuilt, which Dispatch's runner reads its
// embedded set with, makes every check of Load's but the libpg_query parse of a non-transactional
// statement, whose head ExecNonTransactional reads with this package's scanner before it runs one
// (scanConcurrentIndex); Reconcile refuses, before the runner applies anything, a database whose
// version table records a version under an identity other than the file's own and other than one
// the file replaces; Exec applies each migration with its lock waits bounded by LockTimeout, and
// names the lock a migration gave up on and the sessions that held it; Census reads, before a
// deployment applies the migrations a database has not, what they would lock and the rows their
// own censuses count, and writes nothing. A migration may supersede one landed migration of a lower
// version, naming its identity in a -- pgmigrate:supersedes line (Migration.Supersedes): a runner
// then applies none of the superseded text on a database that has not applied it (SupersededBy),
// and Load refuses every such line that names anything but one such migration.
package pgmigrate

import (
	"cmp"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/migrationid"
)

// Migration is one forward migration, identified by the version its file name carries, with its
// census and its rollback script where the set holds them.
type Migration struct {
	Version int
	Name    string
	SQL     string
	// Checksum is the sha256 of the file's whole text in lower-case hex. With Name it is the
	// identity a runner records of the file (Identity), and judges what its version table records
	// of the version against (Reconcile).
	Checksum string
	// Replaces is each identity the file declares, in a -- replaces: <name> sha256:<hex> line, as
	// one an earlier text or name of this version had: a database that records one of them is
	// accepted, and its row left as it is, so the release that recorded it still boots (Reconcile).
	Replaces []Identity
	// Supersedes is the identity the file names in its -- pgmigrate:supersedes <name> sha256:<hex>
	// line, nil where it holds none: that of a landed migration of the set with a lower version,
	// whose text a runner runs none of on a database that has not applied it (SupersededBy). This
	// file's text makes the new schema on a database of either kind, and moves that migration's
	// data into it where a database applied it. The superseded file stays as it landed, since a
	// database that applied it records its text.
	Supersedes *Identity
	// supersedesLine is the line of the file that its supersedes line stands on, for Load's
	// refusals of what the line names; 0 where Supersedes is nil.
	supersedesLine int
	// NonTransactional says the file's first line is -- pgmigrate:non-transactional, which selects
	// execution outside a transaction. Load checks that the statement is a single idempotent
	// concurrent index statement, a non-unique CREATE INDEX CONCURRENTLY IF NOT EXISTS or a DROP
	// INDEX CONCURRENTLY IF EXISTS of one index (concurrentIndex); ExecNonTransactional reads it
	// with scanConcurrentIndex, and LoadBuilt
	// reads the marker alone. Runners without that execution mode must refuse it before applying
	// anything.
	NonTransactional bool
	// Census is the text of <version>_<name>.census.sql when the migration declares one: one
	// select answering one integer, the number of existing rows the migration would refuse or
	// rewrite, which a deployment reads with Census before it applies the migration. Empty when
	// the migration declares none. No runner runs it.
	Census string
	// CensusName is the census file's name, for messages; empty when Census is.
	CensusName string
	// Down is the text of <version>_<name>.down.sql when the set holds one: the rollback script an
	// operator runs by hand to take the migration back. Empty when the set holds none. No runner
	// applies it; the store's down-file test applies it right after its migration and compares the
	// schema with the one before the migration.
	Down string
	// DownName is the rollback script's file name, for messages; empty when the set holds none. A
	// script whose text is empty still carries its name here, so this, not Down, says whether the
	// migration has one. The store's down-file test holds the scripts it ran to the directory's
	// *.down.sql files, not to these names, so a script this loader drops fails that test.
	DownName string
}

// Load reads every entry of dir in fsys and returns the forward migrations in version order.
//
// An entry is <version>_<name>.up.sql, a forward migration, <version>_<name>.down.sql, a
// rollback script an operator runs by hand and no runner applies, which Load reads onto its
// forward migration (Migration.Down), or <version>_<name>.census.sql, the migration's census
// (Migration.Census), which a deployment reads with Census and no runner runs. <version> is
// decimal digits naming a positive number the runners' bigint version column
// holds: a number throughout the broker's set; in Dispatch's set, one of the numbers it grew up
// with or, for every migration added since its numbered series closed, the UTC moment its author
// created it, 14 digits YYYYMMDDHHMMSS. Load refuses the whole set, naming the files, when:
//
//   - two forward migrations share a version: a runner records a migration by its version, so it
//     would apply the first, pass over the rest as already applied, and report success;
//   - an entry is named any other way: a runner reading only *.up.sql would never see it, while
//     whoever wrote it believes it runs;
//   - a -- pgmigrate:non-transactional first-line marker does not hold exactly one statement,
//     a non-unique CREATE INDEX CONCURRENTLY IF NOT EXISTS or a DROP INDEX CONCURRENTLY IF EXISTS
//     of one index with RESTRICT (concurrentIndex), or the marker stands, as a comment of its
//     own, on any other line (misplacedMarker);
//   - a rollback script or a census has no forward migration of its name;
//   - a census is not one select, holds a Unicode escape, or names pg_terminate_backend,
//     pg_cancel_backend, pg_sleep, an advisory-lock function or a function that runs a query
//     given as text (checkCensus);
//   - a -- replaces: line is not written as `-- replaces: <version>_<name>.up.sql sha256:<hex>`,
//     alone on its line with 64 lower-case hex digits, names a file of another version, or stands
//     where Postgres reads it as part of a literal rather than as a comment (readReplaces);
//   - a -- pgmigrate:supersedes line is not written as
//     `-- pgmigrate:supersedes <version>_<name>.up.sql sha256:<hex>`, alone on its line with 64
//     lower-case hex digits, is a file's second, or stands where Postgres reads it as part of a
//     literal rather than as a comment, or a -- supersedes: comment lacks the directive prefix and
//     would read as prose that a landed file may change (readSupersedes);
//   - a supersedes line names no file of the set, a file of the same or a higher version, or a text
//     other than its file's; two files supersede one migration; or a superseded migration
//     supersedes another (checkSupersedes);
//   - a forward migration, a rollback script or a census cannot be read.
//
// It reports every problem it finds and returns no migration when it finds one, so a runner that
// calls it before opening a transaction applies nothing from a set it refuses. The order is the
// versions', never the file names': 9_a.up.sql runs before 0010_b.up.sql, and every timestamp
// after every number. Load judges no version past its digits; that a set's numbered versions run
// 1 to the file its series closed at (recorded once in migrationid), each taken once,
// and that every version above them is a real UTC instant is the repository's rule about handing
// identifiers out, which migrationid.Check holds Dispatch's set to and
// pgmigratetest.CheckNumberedOneToN the broker's, which is numbered throughout.
//
// A runner reads its set with LoadBuilt rather than this, and reads a marked migration's
// statement when it applies it with this package's own scanner (ExecNonTransactional,
// scanConcurrentIndex), not with the libpg_query parse this makes: LoadBuilt says why.
func Load(fsys fs.FS, dir string) ([]Migration, error) {
	return load(fsys, dir, true)
}

// LoadBuilt is Load for the set a runner's binary embeds, which is fixed when the binary is built
// and which a test of the runner's package holds to Load at every change. It makes every check
// Load makes but one: it does not parse each non-transactional migration's statement with
// libpg_query (concurrentIndex), which runs as WebAssembly in this process and compiles that
// module on its first parse, about 1.7 s of CPU and 220 MiB of heap at a boot, and about ten
// times that time under -race, which Load would pay at every start of the runner, whether or not
// the database owes a migration. Nor does the runner parse the statement when it applies it:
// ExecNonTransactional reads it then with this package's own scanner (scanConcurrentIndex), which
// compiles nothing and reads a build's head or a concurrent drop of one index. Before the
// statement runs, the scanner refuses a text that holds no statement, a statement whose head is
// neither CREATE INDEX CONCURRENTLY IF NOT EXISTS <name> ON [ONLY] <table> nor DROP INDEX
// CONCURRENTLY IF EXISTS <one index> [RESTRICT], and every second statement; Postgres refuses the
// rest of what Load refuses when it runs the statement, after a build's leftover check.
// TestTheScannerReadsEachMarkedMigrationAsConcurrentIndexDoes holds the scanner's reading of each
// marked migration of Dispatch's set to libpg_query's. What a runner gives up is Load's refusal of
// the whole set before it applies anything: a bad marked migration is refused at its turn, after
// the pending migrations before it have been applied. The runner's package test makes the whole
// check of the embedded set instead, so such a set does not ship.
func LoadBuilt(fsys fs.FS, dir string) ([]Migration, error) {
	return load(fsys, dir, false)
}

// load is Load, and LoadBuilt where parse is false.
func load(fsys fs.FS, dir string, parse bool) ([]Migration, error) {
	entries, err := fs.ReadDir(fsys, dir)
	if err != nil {
		return nil, fmt.Errorf("list migrations in %s: %w", dir, err)
	}
	present := make(map[string]bool, len(entries))
	for _, entry := range entries {
		present[entry.Name()] = true
	}
	var problems []error
	migrations := make([]Migration, 0, len(entries))
	// A census or a rollback script can be listed before its migration, so the texts are kept by
	// stem and attached once every migration is read.
	censuses := make(map[string]string)
	downs := make(map[string]string)
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() {
			problems = append(problems, fmt.Errorf("%s is a directory, not a migration named <version>_<name>.up.sql", name))
			continue
		}
		if stem, ok := strings.CutSuffix(name, ".census.sql"); ok {
			if !present[stem+".up.sql"] {
				problems = append(problems, fmt.Errorf("census %s has no forward migration %s.up.sql", name, stem))
				continue
			}
			text, err := fs.ReadFile(fsys, path.Join(dir, name))
			if err != nil {
				problems = append(problems, fmt.Errorf("read census %s: %w", name, err))
				continue
			}
			if err := checkCensus(string(text)); err != nil {
				problems = append(problems, fmt.Errorf("census %s: %w", name, err))
				continue
			}
			censuses[stem] = string(text)
			continue
		}
		if stem, ok := strings.CutSuffix(name, ".down.sql"); ok {
			if !present[stem+".up.sql"] {
				problems = append(problems, fmt.Errorf("rollback script %s has no forward migration %s.up.sql", name, stem))
				continue
			}
			text, err := fs.ReadFile(fsys, path.Join(dir, name))
			if err != nil {
				problems = append(problems, fmt.Errorf("read rollback script %s: %w", name, err))
				continue
			}
			downs[stem] = string(text)
			continue
		}
		stem, ok := strings.CutSuffix(name, ".up.sql")
		if !ok {
			problems = append(problems, fmt.Errorf(
				"%s is not named <version>_<name>.up.sql, <version>_<name>.down.sql or <version>_<name>.census.sql, so no runner would apply it", name))
			continue
		}
		version, err := parseVersion(stem)
		if err != nil {
			problems = append(problems, fmt.Errorf("migration %s: %w", name, err))
			continue
		}
		sql, err := fs.ReadFile(fsys, path.Join(dir, name))
		if err != nil {
			problems = append(problems, fmt.Errorf("read migration %s: %w", name, err))
			continue
		}
		migration := Migration{Version: version, Name: name, SQL: string(sql), Checksum: Checksum(sql)}
		if migration.Replaces, err = readReplaces(name, version, migration.SQL); err != nil {
			problems = append(problems, err)
			continue
		}
		if migration.Supersedes, migration.supersedesLine, err = readSupersedes(name, migration.SQL); err != nil {
			problems = append(problems, err)
			continue
		}
		if err := misplacedMarker(name, migration.SQL); err != nil {
			problems = append(problems, err)
			continue
		}
		migration.NonTransactional = nonTransactionalHeader(migration.SQL)
		if migration.NonTransactional && parse {
			if _, err := concurrentIndex(migration.SQL); err != nil {
				problems = append(problems, fmt.Errorf("migration %s: %w", name, err))
				continue
			}
		}
		migrations = append(migrations, migration)
	}
	for i := range migrations {
		stem := strings.TrimSuffix(migrations[i].Name, ".up.sql")
		if text, ok := censuses[stem]; ok {
			migrations[i].Census = text
			migrations[i].CensusName = stem + ".census.sql"
		}
		if text, ok := downs[stem]; ok {
			migrations[i].Down = text
			migrations[i].DownName = stem + ".down.sql"
		}
	}
	// Stable, so files that share a version stay in name order for the refusal that names them.
	slices.SortStableFunc(migrations, func(a, b Migration) int { return cmp.Compare(a.Version, b.Version) })
	var remedy string
	for start := 0; start < len(migrations); {
		end := start + 1
		for end < len(migrations) && migrations[end].Version == migrations[start].Version {
			end++
		}
		if end-start > 1 {
			if remedy == "" {
				remedy = collisionRemedy(migrations)
			}
			problems = append(problems, fmt.Errorf(
				"migrations %s share version %d: a runner records a migration by its version, so it would apply the first and skip the rest as already applied; keep the version on the file that merged to main first, since a database may already have applied it, and give each of the rest %s",
				joinNames(migrations[start:end]), migrations[start].Version, remedy))
		}
		start = end
	}
	problems = append(problems, checkSupersedes(migrations, present)...)
	if len(problems) > 0 {
		return nil, errors.Join(problems...)
	}
	return migrations, nil
}

// collisionRemedy reads the naming rule from the sorted set rather than a caller's directory or
// a second list of runners. A recorded closing file is authoritative even before that set has a
// timestamp; check each file alone so another name for its version cannot hide it. Otherwise a
// timestamp identifies a mixed set, and consecutive numbers from 1 identify a numbered set. A gap
// with neither kind of evidence leaves the rule uncertain, so name both guards instead of giving
// advice that one of them refuses. This changes no caller and enforces neither guard in Load.
// It runs only for a collision, once for the whole set.
func collisionRemedy(migrations []Migration) string {
	const timestamp = "the UTC moment it was created, 14 digits YYYYMMDDHHMMSS (date -u +%Y%m%d%H%M%S)"
	// A timestamp has 14 digits, as migrationid's identifier rule requires
	// (migrationid.NarrowerThanATimestamp is where that rule writes the threshold).
	if migrations[len(migrations)-1].Version >= migrationid.NarrowerThanATimestamp {
		return timestamp
	}
	version := make(map[int]string, 1)
	previous, next := 0, 1
	numbered := true
	for _, migration := range migrations {
		clear(version)
		version[migration.Version] = migration.Name
		if _, err := migrationid.ClosedAt(version); err == nil {
			return timestamp
		}
		if migration.Version != previous {
			if migration.Version != next {
				numbered = false
			}
			previous, next = migration.Version, migration.Version+1
		}
	}
	if numbered {
		return fmt.Sprintf("the next number in this set, starting at %d, so the versions stay numbered 1 to N with no gap (pgmigratetest.CheckNumberedOneToN)", next)
	}
	return "a version under this set's naming guard: pgmigratetest.CheckNumberedOneToN requires the next free number on main, keeping 1 to N with no gap; migrationid.Check requires " + timestamp
}

// parseVersion reads the version a forward migration's stem begins with: a number, or a 14-digit
// UTC timestamp in a set whose numbered series closed, which is why it reads 64 bits and the
// version columns are bigint.
func parseVersion(stem string) (int, error) {
	digits, _, ok := strings.Cut(stem, "_")
	if !ok || digits == "" || strings.Trim(digits, "0123456789") != "" {
		return 0, errors.New("its name does not begin with a version: <version>_<name>.up.sql, <version> decimal digits")
	}
	version, err := strconv.ParseInt(digits, 10, 64)
	if err != nil || version < 1 {
		return 0, fmt.Errorf("version %s is not a number from 1 that the runners' bigint version column holds", digits)
	}
	return int(version), nil
}

// joinNames lists the migrations' file names for a sentence: a and b, or a, b and c.
func joinNames(migrations []Migration) string {
	names := make([]string, len(migrations))
	for i, migration := range migrations {
		names[i] = migration.Name
	}
	return joinList(names)
}

// joinList lists items for a sentence: a and b, or a, b and c.
func joinList(items []string) string {
	last := len(items) - 1
	return strings.Join(items[:last], ", ") + " and " + items[last]
}
