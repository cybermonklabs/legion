package pgmigrate

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"math"
	"reflect"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/sjawhar/envoy/internal/testpg"
)

var (
	craftedFrom    = strings.Repeat("a", 40)
	craftedRelease = strings.Repeat("b", 40)
)

func baselineText(covers []Covered, body string) string {
	return Baseline{From: craftedFrom, Release: craftedRelease, Covers: covers}.Header() + body
}

func coveredRecords(migrations []Migration, versions ...int) []Covered {
	var covers []Covered
	for _, m := range migrations {
		if slices.Contains(versions, m.Version) {
			covers = append(covers, CoveredRecord(m))
		}
	}
	return covers
}

const (
	craftedA      = "create table a ();"
	craftedBFirst = "create table b ();"
	craftedC      = "create table c ();"
)

var craftedB = "-- replaces: 0002_b.up.sql sha256:" + sha256Hex(craftedBFirst) + "\n" + craftedBFirst + " -- an edit of a comment\n"

func craftedOrdinary() map[string]string {
	return map[string]string{"0001_a.up.sql": craftedA, "0002_b.up.sql": craftedB, "0003_c.up.sql": craftedC}
}

func withFile(files map[string]string, name, text string) map[string]string {
	out := make(map[string]string, len(files)+1)
	for n, t := range files {
		out[n] = t
	}
	if text == "" {
		delete(out, name)
	} else {
		out[name] = text
	}
	return out
}

func mapFS(files map[string]string) fstest.MapFS {
	set := fstest.MapFS{}
	for name, text := range files {
		set["migrations/"+name] = file(text)
	}
	return set
}

func TestABaselineLoadsWithItsPinnedRecords(t *testing.T) {
	t.Parallel()
	ordinary := loadSet(t, craftedOrdinary())
	covers := coveredRecords(ordinary, 1, 2, 3)
	if covers[1].Identity.Checksum != sha256Hex(craftedBFirst) || covers[1].Applied != sha256Hex(craftedB) {
		t.Fatalf("CoveredRecord of 0002_b = %+v, want its first text's identity and its own text", covers[1])
	}
	set := mapFS(withFile(craftedOrdinary(), "0004_baseline.up.sql", baselineText(covers, "create table a (); create table b (); create table c ();\n")))
	for name, load := range map[string]func(fs.FS, string) ([]Migration, error){"Load": Load, "LoadBuilt": LoadBuilt} {
		got, err := load(set, "migrations")
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		baseline := got[len(got)-1]
		want := &Baseline{From: craftedFrom, Release: craftedRelease, Covers: covers}
		if baseline.Version != 4 || !reflect.DeepEqual(baseline.Baseline, want) {
			t.Errorf("%s: the baseline = version %d, %+v; want version 4, %+v", name, baseline.Version, baseline.Baseline, want)
		}
		for _, m := range got[:len(got)-1] {
			if m.Baseline != nil {
				t.Errorf("%s: ordinary file %s loaded as a baseline", name, m.Name)
			}
		}
	}
}

// What Header writes, Load reads back: the writer and the reader of a baseline's header agree on
// every line, so the cut's header and a test's are the header Load reads.
func TestABaselineHeaderReadsBackAsItself(t *testing.T) {
	t.Parallel()
	ordinary := loadSet(t, craftedOrdinary())
	written := Baseline{From: strings.Repeat("c", 40), Release: strings.Repeat("d", 40), Covers: coveredRecords(ordinary, 1, 2)}
	got, err := Load(mapFS(withFile(craftedOrdinary(), "0004_baseline.up.sql", written.Header()+"select 1;\n")), "migrations")
	if err != nil {
		t.Fatal(err)
	}
	if baseline := got[len(got)-1]; baseline.Version != 4 || !reflect.DeepEqual(baseline.Baseline, &written) {
		t.Errorf("the baseline = version %d, %+v; want version 4, %+v", baseline.Version, baseline.Baseline, written)
	}
}

func TestTheLoaderRefusesABaselineItsFilesRefuse(t *testing.T) {
	t.Parallel()
	ordinary := loadSet(t, craftedOrdinary())
	covers := coveredRecords(ordinary, 1, 2, 3)
	good := baselineText(covers, "select 1;\n")
	header := Baseline{From: craftedFrom, Release: craftedRelease}.Header()
	replace := func(text, old, new string) string {
		if !strings.Contains(text, old) {
			t.Fatalf("%q holds no %q", text, old)
		}
		return strings.Replace(text, old, new, 1)
	}
	otherIdentity := covers[0]
	otherIdentity.Identity.Checksum = sha256Hex("another text")
	otherApplied := covers[2]
	otherApplied.Applied = sha256Hex("another text")
	olderBaseline := baselineText(covers[:2], "select 1;\n")
	for name, tc := range map[string]struct {
		files map[string]string
		want  []string
	}{
		"control": {files: withFile(craftedOrdinary(), "0004_baseline.up.sql", good)},
		"a covered file the set lacks": {files: withFile(withFile(craftedOrdinary(), "0004_baseline.up.sql", good), "0003_c.up.sql", ""),
			want: []string{"baseline 0004_baseline.up.sql line 6 covers 0003_c.up.sql, and the set holds no file of version 3"}},
		"a covered identity the file is not and does not replace": {files: withFile(craftedOrdinary(), "0004_baseline.up.sql", replace(good, covers[0].Line(), otherIdentity.Line())),
			want: []string{"baseline 0004_baseline.up.sql line 4 pins the identity 0001_a.up.sql sha256:" + otherIdentity.Identity.Checksum}},
		"a covered applied text the file does not accept": {files: withFile(craftedOrdinary(), "0004_baseline.up.sql", replace(good, covers[2].Line(), otherApplied.Line())),
			want: []string{"baseline 0004_baseline.up.sql line 6 pins the applied text sha256:" + otherApplied.Applied}},
		"a baseline version at or below a covered version": {files: withFile(withFile(craftedOrdinary(), "0002_b.up.sql", ""), "0002_baseline.up.sql", baselineText([]Covered{covers[0], covers[2]}, "select 1;\n")),
			want: []string{"baseline 0002_baseline.up.sql line 5 covers version 3, at or above the baseline's own version 2"}},
		"a covered file that is a baseline itself": {files: withFile(withFile(craftedOrdinary(), "0004_baseline.up.sql", olderBaseline), "0005_baseline.up.sql",
			baselineText(append(slices.Clone(covers), Covered{Version: 4, Identity: Identity{Name: "0004_baseline.up.sql", Checksum: sha256Hex(olderBaseline)}, Applied: sha256Hex(olderBaseline)}), "select 1;\n")),
			want: []string{"baseline 0005_baseline.up.sql line 7 covers 0004_baseline.up.sql, which is a baseline itself"}},
		"a covers line out of version order": {files: withFile(craftedOrdinary(), "0004_baseline.up.sql", header+covers[1].Line()+"\n"+covers[0].Line()+"\nselect 1;\n"),
			want: []string{"baseline 0004_baseline.up.sql line 5 covers version 1, which is not above version 2 of the line before it"}},
		"a covers line repeated": {files: withFile(craftedOrdinary(), "0004_baseline.up.sql", header+covers[0].Line()+"\n"+covers[0].Line()+"\nselect 1;\n"),
			want: []string{"baseline 0004_baseline.up.sql line 5 covers version 1, which is not above version 1"}},
		"a malformed covers line": {files: withFile(craftedOrdinary(), "0004_baseline.up.sql", header+strings.Replace(covers[0].Line(), covers[0].Identity.Checksum, strings.ToUpper(covers[0].Identity.Checksum), 1)+"\nselect 1;\n"),
			want: []string{"baseline 0004_baseline.up.sql line 4: want `-- pgmigrate:covers"}},
		"a covers line below the first SQL line": {files: withFile(craftedOrdinary(), "0004_baseline.up.sql", good+covers[2].Line()+"\n"),
			want: []string{"migration 0004_baseline.up.sql line 8: -- pgmigrate:covers is read only in a baseline's header"}},
		"a missing from line": {files: withFile(craftedOrdinary(), "0004_baseline.up.sql", replace(good, directivePrefix+"from "+craftedFrom+"\n", "")),
			want: []string{"baseline 0004_baseline.up.sql line 2: want `-- pgmigrate:from"}},
		"a malformed from line": {files: withFile(craftedOrdinary(), "0004_baseline.up.sql", replace(good, craftedFrom, strings.ToUpper(craftedFrom))),
			want: []string{"baseline 0004_baseline.up.sql line 2: want `-- pgmigrate:from"}},
		"a repeated from line": {files: withFile(craftedOrdinary(), "0004_baseline.up.sql", good+directivePrefix+"from "+craftedFrom+"\n"),
			want: []string{"migration 0004_baseline.up.sql line 8: -- pgmigrate:from is read only in a baseline's header"}},
		"a missing release line": {files: withFile(craftedOrdinary(), "0004_baseline.up.sql", replace(good, directivePrefix+"release "+craftedRelease+"\n", "")),
			want: []string{"baseline 0004_baseline.up.sql line 3: want `-- pgmigrate:release"}},
		"a malformed release line": {files: withFile(craftedOrdinary(), "0004_baseline.up.sql", replace(good, craftedRelease, craftedRelease[:39])),
			want: []string{"baseline 0004_baseline.up.sql line 3: want `-- pgmigrate:release"}},
		"a repeated release line": {files: withFile(craftedOrdinary(), "0004_baseline.up.sql", good+directivePrefix+"release "+craftedRelease+"\n"),
			want: []string{"migration 0004_baseline.up.sql line 8: -- pgmigrate:release is read only in a baseline's header"}},
		"a rollback script of a baseline": {files: withFile(withFile(craftedOrdinary(), "0004_baseline.up.sql", good), "0004_baseline.down.sql", "select 1;"),
			want: []string{"rollback script 0004_baseline.down.sql belongs to a baseline"}},
		"the marker on another line of the baseline": {files: withFile(craftedOrdinary(), "0004_baseline.up.sql", good+baselineMarker+"\n"),
			want: []string{"migration 0004_baseline.up.sql line 8: -- pgmigrate:baseline is read only in a baseline's header"}},
		"the marker on another line of an ordinary file": {files: withFile(craftedOrdinary(), "0001_a.up.sql", "-- a header\n"+baselineMarker+"\n"+craftedA),
			want: []string{"migration 0001_a.up.sql line 2: -- pgmigrate:baseline is read only in a baseline's header"}},
		"a covers line in an ordinary file": {files: withFile(craftedOrdinary(), "0003_c.up.sql", covers[0].Line()+"\n"+craftedC),
			want: []string{"migration 0003_c.up.sql line 1: -- pgmigrate:covers is read only in a baseline's header"}},
		"a from line in an ordinary file": {files: withFile(craftedOrdinary(), "0003_c.up.sql", craftedC+"\n"+directivePrefix+"from "+craftedFrom+"\n"),
			want: []string{"migration 0003_c.up.sql line 2: -- pgmigrate:from is read only in a baseline's header"}},
		"a release line in an ordinary file": {files: withFile(craftedOrdinary(), "0003_c.up.sql", craftedC+"\n"+directivePrefix+"release "+craftedRelease+"\n"),
			want: []string{"migration 0003_c.up.sql line 2: -- pgmigrate:release is read only in a baseline's header"}},
		"a baseline with no covers line": {files: withFile(craftedOrdinary(), "0004_baseline.up.sql", header+"select 1;\n"),
			want: []string{"baseline 0004_baseline.up.sql line 4: want a covers line"}},
		"a statement timeout declaration, which ExecBaseline does not apply": {files: withFile(craftedOrdinary(), "0004_baseline.up.sql", baselineText(covers, "-- pgmigrate:statement-timeout 20m\nselect 1;\n")),
			want: []string{"baseline 0004_baseline.up.sql line 7 declares a statement timeout, which ExecBaseline does not apply"}},
		"a newer baseline that does not cover what an older one covers": {files: withFile(withFile(craftedOrdinary(), "0004_baseline.up.sql", good), "0005_baseline.up.sql", baselineText(covers[1:], "select 1;\n")),
			want: []string{"baseline 0005_baseline.up.sql does not cover " + covers[0].Line() + " as the older baseline 0004_baseline.up.sql does"}},
		"a newer baseline that pins another record of a file an older one covers": {files: withFile(withFile(craftedOrdinary(), "0004_baseline.up.sql", good), "0005_baseline.up.sql",
			baselineText([]Covered{covers[0], {Version: 2, Identity: CoveredRecord(ordinary[1]).Identity, Applied: sha256Hex(craftedBFirst)}, covers[2]}, "select 1;\n")),
			want: []string{"baseline 0005_baseline.up.sql does not cover " + covers[1].Line() + " as the older baseline 0004_baseline.up.sql does"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, err := Load(mapFS(tc.files), "migrations")
			if len(tc.want) == 0 {
				if err != nil {
					t.Fatalf("Load: %v", err)
				}
				return
			}
			if err == nil {
				t.Fatalf("Load accepted the set; want a refusal saying %q", tc.want)
			}
			for _, want := range tc.want {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("Load = %v\nwant it to say %q", err, want)
				}
			}
		})
	}
}

func TestExecRefusesABaseline(t *testing.T) {
	t.Parallel()
	ordinary := loadSet(t, craftedOrdinary())
	set := loadSet(t, withFile(craftedOrdinary(), "0004_baseline.up.sql", baselineText(coveredRecords(ordinary, 1, 2, 3), "select 1;\n")))
	baseline := set[len(set)-1]
	if err := (Locking{}).Exec(context.Background(), nil, baseline, nil); err == nil || !strings.Contains(err.Error(), "migration 0004_baseline.up.sql is a baseline") {
		t.Errorf("Exec of a baseline = %v, want a refusal naming it a baseline", err)
	}
	unmarked := baseline
	unmarked.Baseline = nil
	if err := (Locking{}).Exec(context.Background(), nil, unmarked, nil); err == nil || !strings.Contains(err.Error(), "is a baseline") {
		t.Errorf("Exec of a baseline's text with no Baseline field = %v, want a refusal naming it a baseline", err)
	}
	if err := (Locking{}).ExecBaseline(context.Background(), nil, set[0], nil); err == nil || !strings.Contains(err.Error(), "migration 0001_a.up.sql is no baseline") {
		t.Errorf("ExecBaseline of an ordinary file = %v, want a refusal naming it no baseline", err)
	}
}

func TestABaselineManifestSurvivesAPermittedEditOfACoveredFile(t *testing.T) {
	t.Parallel()
	ordinary := loadSet(t, craftedOrdinary())
	covers := coveredRecords(ordinary, 1, 2, 3)
	baseline := baselineText(covers, "select 1;\n")
	edited := craftedC + "\n-- a comment\n-- replaces: 0003_c.up.sql sha256:" + sha256Hex(craftedC) + "\n"
	checkEdits(t, StatementRule, withFile(craftedOrdinary(), "0004_baseline.up.sql", baseline), withFile(withFile(craftedOrdinary(), "0004_baseline.up.sql", baseline), "0003_c.up.sql", edited), 3, 1)
	set := loadSet(t, withFile(withFile(craftedOrdinary(), "0004_baseline.up.sql", baseline), "0003_c.up.sql", edited))
	if got := set[len(set)-1].Baseline.Covers[2]; got != covers[2] {
		t.Errorf("the baseline's record of 0003_c = %+v, want the pinned %+v", got, covers[2])
	}
	if now := CoveredRecord(set[2]); now == covers[2] {
		t.Errorf("CoveredRecord of the edited file = %+v, the pinned record; want another applied text", now)
	}
}

func planSet() []Migration {
	var set []Migration
	for _, v := range []int{10, 20, 25, 30, 50, 60, 80} {
		set = append(set, Migration{Version: v, Name: fmt.Sprintf("%04d_f.up.sql", v)})
	}
	covers := func(versions ...int) *Baseline {
		b := &Baseline{}
		for _, v := range versions {
			b.Covers = append(b.Covers, Covered{Version: v})
		}
		return b
	}
	set = append(set, Migration{Version: 40, Name: "0040_baseline.up.sql", Baseline: covers(10, 20, 30)}, Migration{Version: 70, Name: "0070_baseline.up.sql", Baseline: covers(10, 20, 30, 50, 60)})
	slices.SortFunc(set, func(a, b Migration) int { return a.Version - b.Version })
	return set
}

func versionsOf(migrations []Migration) []int {
	versions := []int{}
	for _, m := range migrations {
		versions = append(versions, m.Version)
	}
	return versions
}

func TestABaselinePlanRunsOnlyOnAnEmptyTable(t *testing.T) {
	t.Parallel()
	set := planSet()
	recordedOf := func(versions ...int) map[int]bool {
		recorded := map[int]bool{}
		for _, v := range versions {
			recorded[v] = true
		}
		return recorded
	}
	for name, tc := range map[string]struct {
		recorded map[int]bool
		target   int
		baseline int
		steps    []int
	}{
		"an empty table, the whole set":       {target: math.MaxInt, baseline: 70, steps: []int{25, 80}},
		"an empty table at 60":                {target: 60, baseline: 40, steps: []int{25, 50, 60}},
		"an empty table at 30":                {target: 30, steps: []int{10, 20, 25, 30}},
		"an empty table at 70":                {target: 70, baseline: 70, steps: []int{25}},
		"a table that records 10":             {recorded: recordedOf(10), target: math.MaxInt, steps: []int{20, 25, 30, 40, 50, 60, 70, 80}},
		"a table that records 10, at 60":      {recorded: recordedOf(10), target: 60, steps: []int{20, 25, 30, 40, 50, 60}},
		"a table that records only 9999":      {recorded: recordedOf(9999), target: math.MaxInt, steps: []int{10, 20, 25, 30, 40, 50, 60, 70, 80}},
		"a table that records the prefix":     {recorded: recordedOf(10, 20, 25, 30), target: math.MaxInt, steps: []int{40, 50, 60, 70, 80}},
		"a table that records every version":  {recorded: recordedOf(10, 20, 25, 30, 40, 50, 60, 70, 80), target: math.MaxInt},
		"a table that records the files only": {recorded: recordedOf(10, 20, 25, 30, 50, 60, 80), target: math.MaxInt, steps: []int{40, 70}},
	} {
		t.Run(name, func(t *testing.T) {
			plan := PlanRun(set, tc.recorded, Through(tc.target))
			baseline := 0
			if plan.Baseline != nil {
				baseline = plan.Baseline.Version
			}
			steps := versionsOf(plan.Steps)
			if baseline != tc.baseline || !slices.Equal(steps, append([]int{}, tc.steps...)) {
				t.Errorf("PlanRun = baseline %d, steps %v; want baseline %d, steps %v", baseline, steps, tc.baseline, tc.steps)
			}
			if want := len(tc.steps) + map[bool]int{true: 1}[tc.baseline != 0]; plan.Len() != want {
				t.Errorf("Len = %d, want %d", plan.Len(), want)
			}
			for _, v := range append(steps, baseline) {
				if v > tc.target {
					t.Errorf("version %d is above the target %d", v, tc.target)
				}
			}
		})
	}
	t.Run("a set with no baseline", func(t *testing.T) {
		var ordinary []Migration
		for _, m := range set {
			if m.Baseline == nil {
				ordinary = append(ordinary, m)
			}
		}
		if plan := PlanRun(ordinary, nil, Through(math.MaxInt)); plan.Baseline != nil || plan.Len() != len(ordinary) {
			t.Errorf("PlanRun of a set with no baseline = %+v, Len %d; want every file, %d", plan, plan.Len(), len(ordinary))
		}
	})
}

func TestABaselinePlanAppliesALateLowerFile(t *testing.T) {
	t.Parallel()
	plan := PlanRun(planSet(), map[int]bool{}, Through(math.MaxInt))
	if plan.Baseline == nil || plan.Baseline.Version != 70 {
		t.Fatalf("PlanRun's baseline = %+v, want 70", plan.Baseline)
	}
	if n := slices.Index(versionsOf(plan.Steps), 25); n < 0 || slices.Index(versionsOf(plan.Steps)[n+1:], 25) >= 0 {
		t.Errorf("steps %v, want 25 once", versionsOf(plan.Steps))
	}
}

func TestAnExactSelectionPlansABaselineOnlyWhereItHoldsEverythingTheBaselineRecords(t *testing.T) {
	t.Parallel()
	set := planSet()
	for name, tc := range map[string]struct {
		listed   []int
		baseline int
		steps    []int
	}{
		"the newest baseline with all it records":   {listed: []int{10, 20, 25, 30, 40, 50, 60, 70}, baseline: 70, steps: []int{25}},
		"the older baseline with all it records":    {listed: []int{10, 20, 25, 30, 40, 50}, baseline: 40, steps: []int{25, 50}},
		"no baseline":                               {listed: []int{10, 20, 30, 50}, steps: []int{10, 20, 30, 50}},
		"a baseline without a file it covers":       {listed: []int{10, 20, 40}, steps: []int{10, 20, 40}},
		"the newest baseline without the older one": {listed: []int{10, 20, 30, 50, 60, 70}, steps: []int{10, 20, 30, 50, 60, 70}},
	} {
		t.Run(name, func(t *testing.T) {
			plan := PlanRun(set, nil, func(v int) bool { return slices.Contains(tc.listed, v) })
			baseline := 0
			if plan.Baseline != nil {
				baseline = plan.Baseline.Version
			}
			if steps := versionsOf(plan.Steps); baseline != tc.baseline || !slices.Equal(steps, tc.steps) {
				t.Errorf("PlanRun = baseline %d, steps %v; want baseline %d, steps %v", baseline, steps, tc.baseline, tc.steps)
			}
		})
	}
}

func TestWithoutBaselinesLeavesOutOnlyTheBaseline(t *testing.T) {
	t.Parallel()
	set := fstest.MapFS{
		"migrations/0001_a.up.sql":        file(craftedA),
		"migrations/0001_a.down.sql":      file("drop table a;"),
		"migrations/0002_b.up.sql":        file(craftedB),
		"migrations/0004_baseline.up.sql": file(baselineText(nil, "select 1;")),
		"other/0004_baseline.up.sql":      file(baselineText(nil, "select 1;")),
	}
	without := WithoutBaselines(set, "migrations")
	entries, err := fs.ReadDir(without, "migrations")
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	if want := []string{"0001_a.down.sql", "0001_a.up.sql", "0002_b.up.sql"}; !slices.Equal(names, want) {
		t.Errorf("ReadDir = %v, want %v", names, want)
	}
	dir, err := without.Open("migrations")
	if err != nil {
		t.Fatal(err)
	}
	listed, err := dir.(fs.ReadDirFile).ReadDir(-1)
	if err != nil || len(listed) != 3 {
		t.Errorf("the opened directory lists %d entries (%v), want 3", len(listed), err)
	}
	for name, want := range map[string]string{"migrations/0001_a.up.sql": craftedA, "migrations/0001_a.down.sql": "drop table a;", "migrations/0002_b.up.sql": craftedB, "other/0004_baseline.up.sql": baselineText(nil, "select 1;")} {
		if got, err := fs.ReadFile(without, name); err != nil || string(got) != want {
			t.Errorf("ReadFile(%s) = %q, %v; want %q", name, got, err, want)
		}
	}
	if _, err := without.Open("migrations/0004_baseline.up.sql"); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("Open of the baseline = %v, want fs.ErrNotExist", err)
	}
	if _, err := fs.ReadFile(without, "migrations/0004_baseline.up.sql"); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("ReadFile of the baseline = %v, want fs.ErrNotExist", err)
	}
	if _, err := LoadBuilt(without, "migrations"); err != nil {
		t.Errorf("LoadBuilt of the set without its baseline: %v", err)
	}
}

func TestRecordBaselineWritesThePinnedRecords(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	ordinary := loadSet(t, craftedOrdinary())
	covers := coveredRecords(ordinary, 1, 2, 3)
	set := loadSet(t, withFile(withFile(craftedOrdinary(), "0004_baseline.up.sql", baselineText(covers[:2], "select 1;\n")), "0005_baseline.up.sql", baselineText(covers, "select 1;\n")))
	conn := connect(t, ctx, testpg.URL(t))
	const table = "schema_migrations"
	if _, err := conn.Exec(ctx, "create table "+table+" (version bigint primary key, applied_at timestamptz not null default now(), "+IdentityColumns+")"); err != nil {
		t.Fatal(err)
	}
	newest := set[len(set)-1]
	tx, err := conn.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	recorded, err := RecordBaseline(ctx, tx, table, set, newest)
	if err != nil {
		t.Fatalf("RecordBaseline: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	rows, err := ReadRecorded(ctx, conn, table)
	if err != nil {
		t.Fatal(err)
	}
	var want []Recorded
	for _, c := range covers {
		want = append(want, Recorded{Version: c.Version, Identity: c.Identity, Applied: c.Applied})
	}
	for _, b := range set[3:] {
		want = append(want, Recorded{Version: b.Version, Identity: b.RecordedIdentity(), Applied: b.AppliedChecksum()})
	}
	if !reflect.DeepEqual(rows, want) {
		t.Errorf("rows = %+v\nwant %+v", rows, want)
	}
	wantVersions := make([]int, len(want))
	for i, row := range want {
		wantVersions[i] = row.Version
	}
	if !reflect.DeepEqual(recorded, wantVersions) {
		t.Errorf("RecordBaseline answered %v, want the versions it recorded, %v", recorded, wantVersions)
	}
	if missing, err := UnrecordedCovers(ctx, conn, table, newest); err != nil || len(missing) != 0 {
		t.Errorf("UnrecordedCovers = %v, %v; want none", missing, err)
	}
	if _, err := conn.Exec(ctx, "delete from "+table+" where version = 2"); err != nil {
		t.Fatal(err)
	}
	if missing, err := UnrecordedCovers(ctx, conn, table, newest); err != nil || !slices.Equal(missing, []int{2}) {
		t.Errorf("UnrecordedCovers after the delete = %v, %v; want [2]", missing, err)
	}
}

// A ledger insert that a trigger turns into no row is refused, so no runner reports a version it
// did not record.
func TestALedgerInsertThatRecordsNoRowIsRefused(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	ordinary := loadSet(t, craftedOrdinary())
	covers := coveredRecords(ordinary, 1, 2, 3)
	set := loadSet(t, withFile(craftedOrdinary(), "0004_baseline.up.sql", baselineText(covers, "select 1;\n")))
	conn := connect(t, ctx, testpg.URL(t))
	const table = "schema_migrations"
	for _, statement := range []string{
		"create table " + table + " (version bigint primary key, applied_at timestamptz not null default now(), " + IdentityColumns + ")",
		`create function suppress_version_two() returns trigger language plpgsql as $$
		begin
			if new.version = 2 then
				return null;
			end if;
			return new;
		end $$`,
		"create trigger suppress_version_two before insert on " + table + " for each row execute function suppress_version_two()",
	} {
		if _, err := conn.Exec(ctx, statement); err != nil {
			t.Fatal(err)
		}
	}
	if err := Record(ctx, conn, table, ordinary[0]); err != nil {
		t.Fatalf("Record of version 1, which the trigger lets through: %v", err)
	}
	if err := Record(ctx, conn, table, ordinary[1]); err == nil {
		t.Error("Record of version 2, which the trigger turns into no row, answered no error")
	}
	if _, err := conn.Exec(ctx, "delete from "+table); err != nil {
		t.Fatal(err)
	}
	tx, err := conn.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if recorded, err := RecordBaseline(ctx, tx, table, set, set[len(set)-1]); err == nil {
		t.Errorf("RecordBaseline, whose covered version 2 the trigger turns into no row, answered %v and no error", recorded)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	var left int
	if err := conn.QueryRow(ctx, "select count(*) from "+table).Scan(&left); err != nil || left != 0 {
		t.Errorf("after the caller rolled back, %s holds %d rows (%v), want none of the baseline's", table, left, err)
	}
}
