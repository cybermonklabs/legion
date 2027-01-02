package pgmigrate

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"path"
	"regexp"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
)

const (
	baselineMarker  = directivePrefix + "baseline"
	baselineFileEnd = "_baseline.up.sql"
)

var (
	baselineFromForm    = regexp.MustCompile(`^-- pgmigrate:from ([0-9a-f]{40})$`)
	baselineReleaseForm = regexp.MustCompile(`^-- pgmigrate:release ([0-9a-f]{40})$`)
	coversForm          = regexp.MustCompile(`^-- pgmigrate:covers ([^\s/]+\.up\.sql) sha256:([0-9a-f]{64}) applied sha256:([0-9a-f]{64})$`)
)

var baselineDirectives = []string{baselineMarker, directivePrefix + "from", directivePrefix + "release", directivePrefix + "covers"}

const coversFirstLine = 4

type Baseline struct {
	From, Release string
	Covers        []Covered
}

type Covered struct {
	Version  int
	Identity Identity
	Applied  string
}

func CoveredRecord(m Migration) Covered {
	return Covered{Version: m.Version, Identity: m.RecordedIdentity(), Applied: m.AppliedChecksum()}
}

func (b Baseline) versions() map[int]bool {
	versions := make(map[int]bool, len(b.Covers))
	for _, c := range b.Covers {
		versions[c.Version] = true
	}
	return versions
}

func (c Covered) Line() string {
	return directivePrefix + "covers " + c.Identity.String() + " applied sha256:" + c.Applied
}

func (b Baseline) Header() string {
	var text strings.Builder
	text.WriteString(baselineMarker + "\n" + directivePrefix + "from " + b.From + "\n" + directivePrefix + "release " + b.Release + "\n")
	for _, c := range b.Covers {
		text.WriteString(c.Line() + "\n")
	}
	return text.String()
}

func IsBaselineText(sql string) bool {
	line, _, _ := strings.Cut(sql, "\n")
	return strings.TrimSuffix(line, "\r") == baselineMarker
}

// ReadBaseline reads the header of the baseline name from its text sql. It answers nil where sql is the text of an
// ordinary migration.
func ReadBaseline(name, sql string) (*Baseline, error) {
	if !IsBaselineText(sql) {
		return nil, nil
	}
	baseline, _, err := readBaseline(name, sql)
	return baseline, err
}

func readBaseline(name, sql string) (*Baseline, int, error) {
	lines := strings.SplitN(sql, "\n", coversFirstLine)
	line := func(n int) string {
		if n > len(lines) {
			return ""
		}
		return strings.TrimSuffix(lines[n-1], "\r")
	}
	var problems []error
	baseline := &Baseline{}
	if m := baselineFromForm.FindStringSubmatch(line(2)); m != nil {
		baseline.From = m[1]
	} else {
		problems = append(problems, fmt.Errorf("baseline %s line 2: want `-- pgmigrate:from <40 lower-case hex digits>`, the commit of main whose files the cut read", name))
	}
	if m := baselineReleaseForm.FindStringSubmatch(line(3)); m != nil {
		baseline.Release = m[1]
	} else {
		problems = append(problems, fmt.Errorf("baseline %s line 3: want `-- pgmigrate:release <40 lower-case hex digits>`, the release the proof of an upgrade migrates first", name))
	}
	rest := ""
	if len(lines) == coversFirstLine {
		rest = lines[coversFirstLine-1]
	}
	header := coversFirstLine - 1
	for n := coversFirstLine; rest != ""; n++ {
		text, after, _ := strings.Cut(rest, "\n")
		text = strings.TrimSuffix(text, "\r")
		if !strings.HasPrefix(text, directivePrefix+"covers") {
			break
		}
		header, rest = n, after
		m := coversForm.FindStringSubmatch(text)
		if m == nil {
			problems = append(problems, fmt.Errorf("baseline %s line %d: want `-- pgmigrate:covers <version>_<name>.up.sql sha256:<64 lower-case hex digits> applied sha256:<64 lower-case hex digits>`", name, n))
			continue
		}
		version, err := parseVersion(strings.TrimSuffix(m[1], ".up.sql"))
		if err != nil {
			problems = append(problems, fmt.Errorf("baseline %s line %d: %s: %w", name, n, m[1], err))
			continue
		}
		if covers := baseline.Covers; len(covers) > 0 && version <= covers[len(covers)-1].Version {
			problems = append(problems, fmt.Errorf("baseline %s line %d covers version %d, which is not above version %d of the line before it: each version is covered once, in version order", name, n, version, covers[len(covers)-1].Version))
			continue
		}
		baseline.Covers = append(baseline.Covers, Covered{Version: version, Identity: Identity{Name: m[1], Checksum: m[2]}, Applied: m[3]})
	}
	if header < coversFirstLine && len(problems) == 0 {
		problems = append(problems, fmt.Errorf("baseline %s line %d: want a covers line: a baseline covers at least one file of its set", name, coversFirstLine))
	}
	if len(problems) > 0 {
		return nil, 0, errors.Join(problems...)
	}
	return baseline, header, nil
}

func checkBaselines(migrations []Migration) []error {
	byVersion := make(map[int]*Migration, len(migrations))
	for i := range migrations {
		byVersion[migrations[i].Version] = &migrations[i]
	}
	var problems []error
	var older *Migration
	for i := range migrations {
		baseline := &migrations[i]
		if baseline.Baseline == nil {
			continue
		}
		for j, covered := range baseline.Baseline.Covers {
			line := coversFirstLine + j
			file, ok := byVersion[covered.Version]
			switch {
			case covered.Version >= baseline.Version:
				problems = append(problems, fmt.Errorf("baseline %s line %d covers version %d, at or above the baseline's own version %d: a baseline's version is above every version it covers", baseline.Name, line, covered.Version, baseline.Version))
			case !ok:
			case file.Baseline != nil:
				problems = append(problems, fmt.Errorf("baseline %s line %d covers %s, which is a baseline itself: a baseline covers ordinary files alone", baseline.Name, line, file.Name))
			case covered.Identity != file.Identity() && !slices.Contains(file.Replaces, covered.Identity):
				problems = append(problems, fmt.Errorf("baseline %s line %d pins the identity %s, which %s neither is nor names in a replaces line", baseline.Name, line, covered.Identity, file.Identity()))
			case !file.acceptsText(covered.Applied):
				problems = append(problems, fmt.Errorf("baseline %s line %d pins the applied text sha256:%s, which %s neither is nor names in a replaces line", baseline.Name, line, covered.Applied, file.Identity()))
			}
		}
		if older != nil {
			for _, covered := range older.Baseline.Covers {
				if !slices.Contains(baseline.Baseline.Covers, covered) {
					problems = append(problems, fmt.Errorf("baseline %s does not cover %s as the older baseline %s does: a newer baseline names every file an older one names, with the same pinned record", baseline.Name, covered.Line(), older.Name))
				}
			}
		}
		older = baseline
	}
	return problems
}

func BaselinesCovering(migrations []Migration, versions ...int) []string {
	var names []string
	for _, m := range migrations {
		if m.Baseline != nil && slices.ContainsFunc(m.Baseline.Covers, func(c Covered) bool { return slices.Contains(versions, c.Version) }) {
			names = append(names, m.Name)
		}
	}
	return names
}

// NewestBaseline is the baseline of set, which is in version order, that an empty database starts
// from.
func NewestBaseline(set []Migration) (Migration, bool) {
	for _, m := range slices.Backward(set) {
		if m.Baseline != nil {
			return m, true
		}
	}
	return Migration{}, false
}

func WithoutBaselines(fsys fs.FS, dir string) fs.FS {
	return withoutBaselines{fsys: fsys, dir: path.Clean(dir)}
}

type withoutBaselines struct {
	fsys fs.FS
	dir  string
}

func (w withoutBaselines) baseline(name string) bool {
	if path.Dir(name) != w.dir || !strings.HasSuffix(name, ".up.sql") {
		return false
	}
	file, err := w.fsys.Open(name)
	if err != nil {
		return false
	}
	defer file.Close()
	head := make([]byte, len(baselineMarker)+2)
	n, _ := io.ReadFull(file, head)
	return IsBaselineText(string(head[:n]))
}

func (w withoutBaselines) Open(name string) (fs.File, error) {
	if w.baseline(name) {
		return nil, &fs.PathError{Op: "open", Path: name, Err: fs.ErrNotExist}
	}
	file, err := w.fsys.Open(name)
	if err != nil || path.Clean(name) != w.dir {
		return file, err
	}
	directory, ok := file.(fs.ReadDirFile)
	if !ok {
		return file, nil
	}
	return withoutBaselinesDir{ReadDirFile: directory, w: w}, nil
}

func (w withoutBaselines) ReadDir(name string) ([]fs.DirEntry, error) {
	entries, err := fs.ReadDir(w.fsys, name)
	if err != nil || path.Clean(name) != w.dir {
		return entries, err
	}
	return w.filter(entries), nil
}

func (w withoutBaselines) ReadFile(name string) ([]byte, error) {
	if w.baseline(name) {
		return nil, &fs.PathError{Op: "readfile", Path: name, Err: fs.ErrNotExist}
	}
	return fs.ReadFile(w.fsys, name)
}

func (w withoutBaselines) filter(entries []fs.DirEntry) []fs.DirEntry {
	return slices.DeleteFunc(entries, func(entry fs.DirEntry) bool { return w.baseline(path.Join(w.dir, entry.Name())) })
}

type withoutBaselinesDir struct {
	fs.ReadDirFile
	w withoutBaselines
}

func (d withoutBaselinesDir) ReadDir(n int) ([]fs.DirEntry, error) {
	for {
		entries, err := d.ReadDirFile.ReadDir(n)
		kept := d.w.filter(entries)
		if len(kept) > 0 || err != nil || n <= 0 {
			return kept, err
		}
	}
}

type Plan struct {
	Baseline *Migration
	Steps    []Migration
}

func (p Plan) Len() int {
	if p.Baseline != nil {
		return 1 + len(p.Steps)
	}
	return len(p.Steps)
}

func PlanRun(migrations []Migration, recorded map[int]bool, selected func(version int) bool) Plan {
	var plan Plan
	if len(recorded) == 0 {
		for i := range migrations {
			if m := &migrations[i]; m.Baseline != nil && selectsAllOf(migrations, m, selected) {
				plan.Baseline = m
			}
		}
	}
	var covered map[int]bool
	if plan.Baseline != nil {
		covered = plan.Baseline.Baseline.versions()
	}
	for _, m := range migrations {
		switch {
		case !selected(m.Version):
		case plan.Baseline != nil && (m.Baseline != nil || covered[m.Version]):
		case recorded[m.Version]:
		default:
			plan.Steps = append(plan.Steps, m)
		}
	}
	return plan
}

func selectsAllOf(migrations []Migration, baseline *Migration, selected func(version int) bool) bool {
	if !selected(baseline.Version) {
		return false
	}
	covered := baseline.Baseline.versions()
	for _, m := range migrations {
		if (covered[m.Version] || m.Baseline != nil && m.Version < baseline.Version) && !selected(m.Version) {
			return false
		}
	}
	return true
}

func Through(target int) func(version int) bool {
	return func(version int) bool { return version <= target }
}

// ExecBaseline is Exec for a baseline's statements: it pins tx (Pin), runs them while the lock watch
// reads what tx's backend waits for, and pins tx again, all under l's Timeout and
// StatementTimeout, as Exec runs a migration that declares no bound of its own (Load
// refuses a baseline that declares one), but takes no first lock (takeFirstLocks). Every table the
// baseline touches is one it creates, which the first lock skips, and a runner runs it only on a
// database whose version table it reads empty again under its advisory lock; where an object it
// creates already exists, the first such CREATE fails (a function's or a type's before any table's,
// since pg_dump writes those first) and the baseline's one transaction rolls back; an extension
// already installed stays at its version, since the baseline creates each with IF NOT EXISTS, unless
// the text its caller passes also updates it. The first lock's scan of a baseline's text would cost
// about a second at each empty boot under -race and protect nothing. It refuses an ordinary file
// before it sends a statement.
func (l Locking) ExecBaseline(ctx context.Context, tx pgx.Tx, migration Migration, signIn func(context.Context, *pgx.ConnConfig) error) error {
	if migration.Baseline == nil {
		return fmt.Errorf("migration %s is no baseline; ExecBaseline runs a baseline alone", migration.Name)
	}
	if err := l.Pin(ctx, tx); err != nil {
		return fmt.Errorf("migration %s: %w", migration.Name, err)
	}
	if err := l.execWatched(ctx, tx.Conn(), migration, signIn, nil, nil); err != nil {
		return err
	}
	if err := l.Pin(ctx, tx); err != nil {
		return fmt.Errorf("migration %s: after its statements: %w", migration.Name, err)
	}
	return nil
}

// RecordBaseline records, in tx, the files baseline covers, each earlier baseline of migrations and
// baseline itself, and answers their versions in that order. On an error the caller rolls tx back,
// which takes back any row an earlier insert of this call wrote.
func RecordBaseline(ctx context.Context, tx pgx.Tx, table string, migrations []Migration, baseline Migration) ([]int, error) {
	if baseline.Baseline == nil {
		return nil, fmt.Errorf("migration %s is no baseline", baseline.Name)
	}
	covers := baseline.Baseline.Covers
	versions, names, checksums, applied := make([]int64, len(covers)), make([]string, len(covers)), make([]string, len(covers)), make([]string, len(covers))
	recorded := make([]int, 0, len(covers)+1)
	for i, c := range covers {
		versions[i], names[i], checksums[i], applied[i] = int64(c.Version), c.Identity.Name, c.Identity.Checksum, c.Applied
		recorded = append(recorded, c.Version)
	}
	insert := "insert into " + pgx.Identifier{table}.Sanitize() + " (version, name, checksum, applied_checksum) select * from unnest($1::bigint[], $2::text[], $3::text[], $4::text[])"
	tag, err := tx.Exec(ctx, insert, pgx.QueryExecModeExec, versions, names, checksums, applied)
	if err != nil {
		return nil, fmt.Errorf("record the files baseline %s covers: %w", baseline.Name, err)
	}
	if tag.RowsAffected() != int64(len(covers)) {
		return nil, fmt.Errorf("record the files baseline %s covers: the insert into %s wrote %d rows, want %d: a trigger or rule on that table kept rows out", baseline.Name, table, tag.RowsAffected(), len(covers))
	}
	for _, m := range migrations {
		if m.Baseline != nil && m.Version < baseline.Version {
			if err := Record(ctx, tx, table, m); err != nil {
				return nil, err
			}
			recorded = append(recorded, m.Version)
		}
	}
	if err := Record(ctx, tx, table, baseline); err != nil {
		return nil, err
	}
	return append(recorded, baseline.Version), nil
}

// CoveredWithoutFile is the versions that the newest baseline of migrations covers and that
// migrations holds no file of, in version order.
func CoveredWithoutFile(migrations []Migration) []int {
	newest, ok := NewestBaseline(migrations)
	if !ok {
		return nil
	}
	held := make(map[int]bool, len(migrations))
	for _, m := range migrations {
		held[m.Version] = true
	}
	var versions []int
	for _, c := range newest.Baseline.Covers {
		if !held[c.Version] {
			versions = append(versions, c.Version)
		}
	}
	return versions
}

// MissingCovers is the versions of CoveredWithoutFile that a database which records versions lacks:
// this set can never apply them. A database that records none starts from the baseline and misses none.
func MissingCovers(migrations []Migration, recorded map[int]bool) []int {
	if len(recorded) == 0 {
		return nil
	}
	return slices.DeleteFunc(CoveredWithoutFile(migrations), func(version int) bool { return recorded[version] })
}

// Unrecorded is the migrations whose versions recorded does not hold, in their order.
func Unrecorded(migrations []Migration, recorded map[int]bool) []Migration {
	return slices.DeleteFunc(slices.Clone(migrations), func(m Migration) bool { return recorded[m.Version] })
}

func baselineDirectiveAt(text string) (string, bool) {
	for _, directive := range baselineDirectives {
		if rest, ok := strings.CutPrefix(text, directive); ok && (rest == "" || rest[0] == ' ') {
			return directive, true
		}
	}
	return "", false
}
