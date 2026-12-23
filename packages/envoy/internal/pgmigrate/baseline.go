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

// baselineMarker is the first line, exactly, of a baseline: a file that holds the schema and rows
// a prefix of its set builds, for a database whose version table records no version. Its next two
// lines name its two commits (baselineFromForm, baselineReleaseForm), and each line after them,
// until the first line that is not one, names one file it covers (coversForm). All are directive
// lines (directivePrefix), so the statement rule holds them byte for byte once the file lands.
const baselineMarker = directivePrefix + "baseline"

var (
	baselineFromForm    = regexp.MustCompile(`^-- pgmigrate:from ([0-9a-f]{40})$`)
	baselineReleaseForm = regexp.MustCompile(`^-- pgmigrate:release ([0-9a-f]{40})$`)
	coversForm          = regexp.MustCompile(`^-- pgmigrate:covers ([^\s/]+\.up\.sql) sha256:([0-9a-f]{64}) applied sha256:([0-9a-f]{64})$`)
)

var baselineDirectives = []string{baselineMarker, directivePrefix + "from", directivePrefix + "release", directivePrefix + "covers"}

const coversFirstLine = 4

// Baseline is what a baseline's header names. From is the commit of main whose files the cut read,
// and Release the release the proof of an upgrade migrates first, each 40 lower-case hex digits: the
// pinned inputs of the cut's proof (internal/dispatch/store/cmd/baseline), so it reads no variable
// at any head. Covers is each file the baseline covers, in version order, with what a runner records
// of it.
type Baseline struct {
	From, Release string
	Covers        []Covered
}

// Covered is one file a baseline covers, pinned as a runner records it (CoveredRecord): its version,
// the identity it records and the text it records as applied. A database that the baseline builds
// records exactly these, so they mean what a row a runner writes when it applies the file means.
type Covered struct {
	Version  int
	Identity Identity
	Applied  string
}

// CoveredRecord is what a runner records of m when it applies it (Record): its version, its
// RecordedIdentity and its AppliedChecksum. A baseline pins it for each file it covers when it is
// cut. A later edit of the file that the edit rule permits keeps both values accepted (Load), though
// the edited file's own CoveredRecord can then differ: a baseline keeps the value it was cut with.
func CoveredRecord(m Migration) Covered {
	return Covered{Version: m.Version, Identity: m.RecordedIdentity(), Applied: m.AppliedChecksum()}
}

// Line is c's covers line, which Load reads back to c.
func (c Covered) Line() string {
	return directivePrefix + "covers " + c.Identity.String() + " applied sha256:" + c.Applied
}

// Header is b's header, which Load reads back to b: the marker, the from and release lines, then
// each of Covers' lines, each line ending in a newline. A baseline's statements follow it.
func (b Baseline) Header() string {
	var text strings.Builder
	text.WriteString(baselineMarker + "\n" + directivePrefix + "from " + b.From + "\n" + directivePrefix + "release " + b.Release + "\n")
	for _, c := range b.Covers {
		text.WriteString(c.Line() + "\n")
	}
	return text.String()
}

// IsBaselineText says whether sql is a baseline's text: its first line, without a trailing carriage
// return, is the baseline marker. It is for a reader of a set's bytes that loads nothing.
func IsBaselineText(sql string) bool {
	line, _, _ := strings.Cut(sql, "\n")
	return strings.TrimSuffix(line, "\r") == baselineMarker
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

// checkBaselines refuses each baseline of migrations, a whole set in version order, whose covers
// lines the set refuses: a covered version the set holds no file of, or whose file is a baseline
// itself; a pinned identity the file neither is nor names in a replaces line, or a pinned applied text
// the file does not accept (acceptsText), since a runner would record what no build of the version
// accepts; a covered version at or above the baseline's own; and a newer baseline that does not cover
// each file an older one covers with the same pinned record, since an empty database runs only the
// newest and records the older ones. Each refusal names the baseline and its line.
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
				problems = append(problems, fmt.Errorf("baseline %s line %d covers %s, and the set holds no file of version %d: the files a baseline covers stay in the set", baseline.Name, line, covered.Identity.Name, covered.Version))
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

// WithoutBaselines is fsys with each file of dir whose text IsBaselineText names left out: out of
// dir's listing, and refused by Open with fs.ErrNotExist. Every other file is as fsys gives it. A
// copy of a set that drops or changes a file a baseline covers takes it, since Load refuses a
// baseline whose covered file is missing or refuses its pinned record; so does a test whose subject
// is the file-by-file order, so that its empty database applies every file, and the calibration of
// dispatch's cmd/coldmigration, which times and counts a cold migration of the whole set without
// its baselines.
func WithoutBaselines(fsys fs.FS, dir string) fs.FS {
	return withoutBaselines{fsys: fsys, dir: path.Clean(dir)}
}

type withoutBaselines struct {
	fsys fs.FS
	dir  string
}

// baseline says whether name is a forward migration of w's dir whose first line is the marker. It
// reads the first bytes of the file alone, since a baseline is large.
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

// Plan is what a run does over a version table (PlanRun): run Baseline, where it is not nil, then
// apply each of Steps in order. A step that is a baseline records it and runs none of its statements.
type Plan struct {
	Baseline *Migration
	Steps    []Migration
}

// Len is how many migrations the run applies: one for a baseline it runs, and one for each step.
func (p Plan) Len() int {
	if p.Baseline != nil {
		return 1 + len(p.Steps)
	}
	return len(p.Steps)
}

// PlanRun decides what a run of migrations, a whole set in version order, does over a version table
// that records the versions recorded holds, for the versions selected admits.
//
// Where recorded is empty and a baseline is one selected admits with every file it covers and each
// older baseline, the run starts from the newest such baseline: it runs its statements and records
// every file it covers, each older baseline and itself (RecordBaseline), so it records only versions
// selected admits, then applies, in version order, each migration selected admits that it neither
// covers nor is and that is no baseline. A file merged after the cut with a version below it is
// among them, since a baseline covers the files it names and no range.
//
// Otherwise no baseline runs: the steps are the migrations selected admits that recorded lacks, in
// version order, each baseline among them as a step that records it once the files it covers are
// recorded. In a run through a target the files below it in the same run see to that; a selection
// that leaves out a file it covers leaves it unrecorded, and Dispatch's runner fails at that step.
// A table that records any version, one a later release wrote and this set has no file of among
// them, never runs a baseline, since the version table decides and a look at the schema never does.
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
		covered = make(map[int]bool, len(plan.Baseline.Baseline.Covers))
		for _, c := range plan.Baseline.Baseline.Covers {
			covered[c.Version] = true
		}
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

// selectsAllOf says whether selected admits every version a run of baseline records: its own, each
// file it covers and each older baseline of migrations.
func selectsAllOf(migrations []Migration, baseline *Migration, selected func(version int) bool) bool {
	if !selected(baseline.Version) {
		return false
	}
	for _, c := range baseline.Baseline.Covers {
		if !selected(c.Version) {
			return false
		}
	}
	for _, m := range migrations {
		if m.Baseline != nil && m.Version < baseline.Version && !selected(m.Version) {
			return false
		}
	}
	return true
}

// Through is PlanRun's selector of a run through target: every version at most target, and
// math.MaxInt for the whole set.
func Through(target int) func(version int) bool {
	return func(version int) bool { return version <= target }
}

// ExecBaseline is Exec for a baseline's statements: it pins tx (Pin), runs them while the lock watch
// reads what tx's backend waits for, and pins tx again, all under l's Timeout and
// MigrationStatementTimeout as Exec does, but takes no first lock (takeFirstLocks). Every table the
// baseline touches is one it creates, which the first lock skips, and a runner runs it only on a
// database whose version table it reads empty again under its advisory lock; where an object it
// creates already exists, the first such CREATE fails (a function's or a type's before any table's,
// since pg_dump writes those first) and the baseline's one transaction rolls back; an extension
// already installed stays at its version, since the baseline creates each with IF NOT EXISTS. The
// first lock's scan of a baseline's text would cost about a second at each empty boot under -race
// and protect nothing. It refuses an ordinary file before it sends a statement.
func (l Locking) ExecBaseline(ctx context.Context, tx pgx.Tx, migration Migration, signIn func(context.Context, *pgx.ConnConfig) error) error {
	if migration.Baseline == nil {
		return fmt.Errorf("migration %s is no baseline; ExecBaseline runs a baseline alone", migration.Name)
	}
	if err := l.Pin(ctx, tx); err != nil {
		return fmt.Errorf("migration %s: %w", migration.Name, err)
	}
	if err := l.execWatched(ctx, tx.Conn(), migration, signIn, nil); err != nil {
		return err
	}
	if err := l.Pin(ctx, tx); err != nil {
		return fmt.Errorf("migration %s: after its statements: %w", migration.Name, err)
	}
	return nil
}

// RecordBaseline records, in table on q, the transaction that ran baseline's statements, every file
// baseline covers with its pinned record, in one statement, then each older baseline of migrations
// and baseline itself as Record records them. Each statement is sent as Record sends its insert.
func RecordBaseline(ctx context.Context, q versionTable, table string, migrations []Migration, baseline Migration) error {
	if baseline.Baseline == nil {
		return fmt.Errorf("migration %s is no baseline", baseline.Name)
	}
	covers := baseline.Baseline.Covers
	versions, names, checksums, applied := make([]int64, len(covers)), make([]string, len(covers)), make([]string, len(covers)), make([]string, len(covers))
	for i, c := range covers {
		versions[i], names[i], checksums[i], applied[i] = int64(c.Version), c.Identity.Name, c.Identity.Checksum, c.Applied
	}
	insert := "insert into " + pgx.Identifier{table}.Sanitize() + " (version, name, checksum, applied_checksum) select * from unnest($1::bigint[], $2::text[], $3::text[], $4::text[])"
	if _, err := q.Exec(ctx, insert, pgx.QueryExecModeExec, versions, names, checksums, applied); err != nil {
		return fmt.Errorf("record the files baseline %s covers: %w", baseline.Name, err)
	}
	for _, m := range migrations {
		if m.Baseline != nil && m.Version < baseline.Version {
			if err := Record(ctx, q, table, m); err != nil {
				return err
			}
		}
	}
	return Record(ctx, q, table, baseline)
}

// UnrecordedCovers answers each version baseline covers that table on q records no row of, in
// version order, in one statement sent as Record sends its insert. A run records a baseline only
// where it answers none.
func UnrecordedCovers(ctx context.Context, q versionTable, table string, baseline Migration) ([]int, error) {
	if baseline.Baseline == nil {
		return nil, fmt.Errorf("migration %s is no baseline", baseline.Name)
	}
	versions := make([]int64, len(baseline.Baseline.Covers))
	for i, c := range baseline.Baseline.Covers {
		versions[i] = int64(c.Version)
	}
	rows, err := q.Query(ctx, "select v from unnest($1::bigint[]) v where not exists (select from "+pgx.Identifier{table}.Sanitize()+" t where t.version = v) order by v",
		pgx.QueryExecModeExec, versions)
	if err != nil {
		return nil, fmt.Errorf("read which files baseline %s covers %s records: %w", baseline.Name, table, err)
	}
	missing, err := pgx.CollectRows(rows, pgx.RowTo[int])
	if err != nil {
		return nil, fmt.Errorf("read which files baseline %s covers %s records: %w", baseline.Name, table, err)
	}
	return missing, nil
}

func baselineDirectiveAt(text string) (string, bool) {
	for _, directive := range baselineDirectives {
		if rest, ok := strings.CutPrefix(text, directive); ok && (rest == "" || rest[0] == ' ') {
			return directive, true
		}
	}
	return "", false
}
