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
	"time"

	"github.com/sjawhar/envoy/migrationid"
)

type Migration struct {
	Version          int
	Name             string
	SQL              string
	Checksum         string
	Replaces         []Identity
	AppliedAs        string
	NonTransactional bool
	StatementTimeout time.Duration
	Baseline         *Baseline
	Down             string
	DownName         string
}

func Load(fsys fs.FS, dir string) ([]Migration, error) {
	return load(fsys, dir, true)
}

func LoadBuilt(fsys fs.FS, dir string) ([]Migration, error) {
	return load(fsys, dir, false)
}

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
	downs := make(map[string]string)
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() {
			problems = append(problems, fmt.Errorf("%s is a directory, not a migration named <version>_<name>.up.sql", name))
			continue
		}
		if strings.HasSuffix(name, ".census.sql") {
			problems = append(problems, fmt.Errorf("%s: the pre-deploy migration census was removed; delete this file", name))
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
				"%s is not named <version>_<name>.up.sql or <version>_<name>.down.sql, so no runner would apply it", name))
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
		header := 0
		if IsBaselineText(migration.SQL) {
			if migration.Baseline, header, err = readBaseline(name, migration.SQL); err != nil {
				problems = append(problems, err)
				continue
			}
		}
		if err := misplacedMarker(name, migration.SQL, header); err != nil {
			problems = append(problems, err)
			continue
		}
		migration.NonTransactional = nonTransactionalHeader(migration.SQL)
		var declaredLine int
		if migration.StatementTimeout, declaredLine, err = statementTimeoutDeclaration(name, migration.SQL); err != nil {
			problems = append(problems, err)
			continue
		}
		if migration.Baseline != nil && migration.StatementTimeout > 0 {
			problems = append(problems, fmt.Errorf(
				"baseline %s line %d declares a statement timeout, which ExecBaseline does not apply: a baseline's statements run under MigrationStatementTimeout, so remove the declaration",
				name, declaredLine))
			continue
		}
		if migration.NonTransactional && parse {
			statement, err := concurrentIndex(migration.SQL)
			if err == nil {
				err = statement.declarationRefusal(migration.StatementTimeout)
			}
			if err != nil {
				problems = append(problems, fmt.Errorf("migration %s: %w", name, err))
				continue
			}
		}
		migrations = append(migrations, migration)
	}
	for i := range migrations {
		stem := strings.TrimSuffix(migrations[i].Name, ".up.sql")
		if text, ok := downs[stem]; ok {
			if migrations[i].Baseline != nil {
				problems = append(problems, fmt.Errorf("rollback script %s.down.sql belongs to a baseline, which no runner applies to a database that records a version, so no rollback script takes it back", stem))
				continue
			}
			migrations[i].Down = text
			migrations[i].DownName = stem + ".down.sql"
		}
	}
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
	problems = append(problems, checkBaselines(migrations)...)
	if len(problems) > 0 {
		return nil, errors.Join(problems...)
	}
	return migrations, nil
}

func collisionRemedy(migrations []Migration) string {
	const timestamp = "the UTC moment it was created, 14 digits YYYYMMDDHHMMSS (date -u +%Y%m%d%H%M%S)"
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

func joinNames(migrations []Migration) string {
	names := make([]string, len(migrations))
	for i, migration := range migrations {
		names[i] = migration.Name
	}
	last := len(names) - 1
	return strings.Join(names[:last], ", ") + " and " + names[last]
}

func Thousands(n int64) string {
	s := strconv.FormatInt(n, 10)
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	return s
}
