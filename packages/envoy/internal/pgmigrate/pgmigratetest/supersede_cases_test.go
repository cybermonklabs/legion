package pgmigratetest

import (
	"reflect"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// The sets of the real-pair tests. L, 0005, copies each widget's label into a table of its own,
// with a count and an index, and N, 0007, supersedes L and keeps that table. 0003 is a migration
// only the candidate holds, below L, so the migration before L differs between the two sets.
const (
	widgetsName    = "0001_widgets.up.sql"
	widgets        = "create table widgets (id text primary key, label text);\n"
	colorsName     = "0003_widget_colors.up.sql"
	colors         = "alter table widgets add column color text;\n"
	labelsName     = "0005_widget_labels.up.sql"
	labelsTable    = "create table if not exists widget_labels (id text primary key references widgets (id), label text not null, uses bigint not null default 0);\n"
	labels         = labelsTable + "create index widget_labels_label on widget_labels (label);\ninsert into widget_labels (id, label) select id, label from widgets where label is not null;\n"
	labelsKeptName = "0007_widget_labels_kept.up.sql"
)

// labelsKept is N's text: it keeps L's table and copies any labels still in the pre-L form,
// without replacing rows already written in L's form.
func labelsKept() string {
	return "-- pgmigrate:supersedes " + identity(labelsName, labels).String() + "\n" + labelsTable +
		"insert into widget_labels (id, label) select id, label from widgets where label is not null on conflict (id) do nothing;\n"
}

// widgetProbe is the one probe widgetCase's effects cite. The count it expects is above 2^53,
// where a float64 holds no odd number.
const widgetProbe = `{"name": "widget w1", "path": "/api/v1/widgets/w1", "expected": {"label": "first", "uses": 9007199254740993}}`

// widgetCase is a registered case of N in its JSON form, listing L's three effects: the table and
// the copied labels, which the release holding L reads, and the index, which it does not.
const widgetCase = `{
  "seeds": {
    "before": "insert into widgets (id, label) values ('w1', 'first')",
    "landed": "with w as (insert into widgets (id) values ('w1') returning id) insert into widget_labels (id, label) select id, 'first' from w",
    "new": "with w as (insert into widgets (id) values ('w1') returning id) insert into widget_labels (id, label) select id, 'first' from w"
  },
  "assertions": [
    {
      "name": "each widget keeps its label",
      "query": "select jsonb_agg(jsonb_build_object('id', id, 'label', label) order by id) from widget_labels",
      "expected": [{"id": "w1", "label": "first"}]
    }
  ],
  "effects": [
    {"effect": "creates table widget_labels", "readers": ["internal/widgets/read.go readWidget"], "probe": "widget w1"},
    {"effect": "creates index widget_labels_label", "readers": [], "probe": "widget w1"},
    {"effect": "copies each widget's label into widget_labels", "readers": ["internal/widgets/read.go readWidget"], "probe": "widget w1"}
  ],
  "consumer_setup": "update widget_labels set uses = 9007199254740993 where id = 'w1'",
  "consumer_probes": [` + widgetProbe + `]
}
`

// loadSet is the set pgmigrate.Load reads from a migrations directory holding files.
func loadSet(t *testing.T, files map[string]string) []pgmigrate.Migration {
	t.Helper()
	set, err := pgmigrate.Load(identitySet(files), "migrations")
	if err != nil {
		t.Fatalf("load %v: %v", files, err)
	}
	return set
}

// N is found in the candidate by its version and L by N's supersedes line in the base, and the
// version before L is the base's: the candidate holds 0003 below L and the base does not. A number
// of the case keeps the digits a float64 would round away.
func TestTheRealSupersedePairIsTheCandidatesNWithTheBasesL(t *testing.T) {
	t.Parallel()
	base := loadSet(t, map[string]string{widgetsName: widgets, labelsName: labels})
	candidate := loadSet(t, map[string]string{widgetsName: widgets, colorsName: colors, labelsName: labels, labelsKeptName: labelsKept()})
	pair, err := SelectSupersedePair(base, candidate, 7, fstest.MapFS{"7.json": {Data: []byte(widgetCase)}})
	if err != nil {
		t.Fatalf("SelectSupersedePair = %v, want the pair of %s and %s", err, labelsKeptName, labelsName)
	}
	if got, want := pair.Landed.Identity(), identity(labelsName, labels); got != want {
		t.Errorf("L = %s, want the base's %s, which %s supersedes", got, want, labelsKeptName)
	}
	if pair.Before != 1 {
		t.Errorf("Before = %d, want 1, the base's migration before L, not 3, the candidate's", pair.Before)
	}
	probes := pair.Case.ConsumerProbes
	if len(probes) == 0 {
		t.Fatal("the selected case has no consumer probe")
	}
	if err := SupersedeJSONMatch(probes[0].Expected, []byte(`{"label": "first", "uses": 9007199254740993, "written_at": "2026-12-07T00:00:00Z"}`)); err != nil {
		t.Errorf("the probe expects %s, which does not match an answer of uses 9007199254740993: %v", probes[0].Expected, err)
	}
	if err := SupersedeJSONMatch(probes[0].Expected, []byte(`{"label": "first", "uses": 9007199254740992}`)); err == nil {
		t.Errorf("the probe expects %s, which matches uses 9007199254740992, the float64 rounding of 9007199254740993: want every digit of the case file's", probes[0].Expected)
	}
	checkCaseHistories(t, base, candidate, pair)
}

// L may be the base's first migration. No migration of the base comes before it, and its L-pending
// history, over that empty prefix, is still not the empty history, which the head migrates first.
func TestTheRealSupersedePairOfAFirstMigrationKeepsItsEmptyPrefix(t *testing.T) {
	t.Parallel()
	const keptName = "0002_widgets_kept.up.sql"
	kept := "-- pgmigrate:supersedes " + identity(widgetsName, widgets).String() + "\ncreate table if not exists widgets (id text primary key, label text);\n"
	const firstCase = `{
  "seeds": {"before": "", "landed": "", "new": ""},
  "assertions": [{"name": "the first table starts empty", "query": "select coalesce(jsonb_agg(id order by id), '[]'::jsonb) from widgets", "expected": []}],
  "effects": [{"effect": "creates table widgets", "readers": ["internal/widgets/read.go readWidget"], "probe": "widget w1"}],
  "consumer_setup": "insert into widgets (id, label) values ('w1', 'first')",
  "consumer_probes": [{"name": "widget w1", "path": "/api/v1/widgets/w1", "expected": {"label": "first"}}]
}`
	base := loadSet(t, map[string]string{widgetsName: widgets})
	candidate := loadSet(t, map[string]string{widgetsName: widgets, keptName: kept})
	pair, err := SelectSupersedePair(base, candidate, 2, fstest.MapFS{"2.json": {Data: []byte(firstCase)}})
	if err != nil {
		t.Fatalf("SelectSupersedePair = %v, want the pair of %s and the first migration %s", err, keptName, widgetsName)
	}
	if pair.Before != 0 {
		t.Errorf("Before = %d, want 0: no migration of the base comes before L", pair.Before)
	}
	if _, pending, empty := pair.Histories(); pending.HeadFirst() || !empty.HeadFirst() {
		t.Errorf("HeadFirst is %t for the L-pending history and %t for the empty one, want false and true: an empty prefix is not the empty history", pending.HeadFirst(), empty.HeadFirst())
	}
	checkCaseHistories(t, base, candidate, pair)
}

// Each selection that is no real pair is refused with no pair beside it, its error naming the
// inputs only its cause names. Every selected version has a case registered, but where the case's
// absence is the cause, so no other row is refused for the want of one.
func TestTheRealSupersedePairRefusesEachSelectionThatIsNoRealPair(t *testing.T) {
	t.Parallel()
	candidate := loadSet(t, map[string]string{widgetsName: widgets, colorsName: colors, labelsName: labels, labelsKeptName: labelsKept()})
	registered := fstest.MapFS{}
	for _, version := range []int{3, 7, 42} {
		registered[strconv.Itoa(version)+".json"] = &fstest.MapFile{Data: []byte(widgetCase)}
	}
	const otherName = "0007_widget_other.up.sql"
	edited := labels + "-- edited after it landed\n"
	for _, tc := range []struct {
		name     string
		base     map[string]string
		version  int
		cases    fstest.MapFS
		evidence []string
	}{
		{
			name: "N is not in the candidate", base: map[string]string{widgetsName: widgets, labelsName: labels}, version: 42, cases: registered,
			evidence: []string{"42"},
		},
		{
			name: "N supersedes nothing", base: map[string]string{widgetsName: widgets, labelsName: labels}, version: 3, cases: registered,
			evidence: []string{colorsName},
		},
		{
			name: "the base holds L under other text", base: map[string]string{widgetsName: widgets, labelsName: edited}, version: 7, cases: registered,
			evidence: []string{identity(labelsName, labels).String(), sum(edited)},
		},
		{
			name: "the base holds no file of L's name", base: map[string]string{widgetsName: widgets}, version: 7, cases: registered,
			evidence: []string{identity(labelsName, labels).String()},
		},
		{
			name: "the base already holds N's version", base: map[string]string{widgetsName: widgets, labelsName: labels, otherName: "create table widget_other (id integer);\n"}, version: 7, cases: registered,
			evidence: []string{otherName},
		},
		{
			name: "no case is registered for N", base: map[string]string{widgetsName: widgets, labelsName: labels}, version: 7,
			cases:    fstest.MapFS{"5.json": {Data: []byte(widgetCase)}},
			evidence: []string{"7.json"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pair, err := SelectSupersedePair(loadSet(t, tc.base), candidate, tc.version, tc.cases)
			if err == nil {
				t.Fatalf("SelectSupersedePair selected %s superseding %s, want a refusal naming %q", pair.Superseding.Name, pair.Landed.Name, tc.evidence)
			}
			t.Logf("refused: %v", err)
			for _, evidence := range tc.evidence {
				if !strings.Contains(err.Error(), evidence) {
					t.Errorf("the refusal does not name %q", evidence)
				}
			}
			if !reflect.ValueOf(pair).IsZero() {
				t.Errorf("SelectSupersedePair returned %+v beside its refusal; a refused selection holds no pair, synthetic or other", pair)
			}
		})
	}
}

// A registered file that is no case is refused, naming the file, N and what in it is wrong: a
// misspelt member, which would otherwise be dropped unread; an effect that leaves out its readers;
// an effect naming a probe the case does not declare; a probe declared twice; and a second JSON
// value after the case.
func TestTheRealSupersedePairRefusesCaseDataThatIsNoCase(t *testing.T) {
	t.Parallel()
	base := loadSet(t, map[string]string{widgetsName: widgets, labelsName: labels})
	candidate := loadSet(t, map[string]string{widgetsName: widgets, labelsName: labels, labelsKeptName: labelsKept()})
	const index = `{"effect": "creates index widget_labels_label", `
	for _, tc := range []struct {
		name, text string
		evidence   []string
	}{
		{"a misspelt member", strings.Replace(widgetCase, `"consumer_setup"`, `"consumer_set_up"`, 1), []string{"consumer_set_up"}},
		{"an effect without its readers", strings.Replace(widgetCase, index+`"readers": [], `, index, 1), []string{"creates index widget_labels_label", `"readers"`}},
		{"an effect naming an undeclared probe", strings.Replace(widgetCase, index+`"readers": [], "probe": "widget w1"`, index+`"readers": [], "probe": "widget w2"`, 1), []string{"widget w2"}},
		{"a probe declared twice", strings.Replace(widgetCase, widgetProbe, widgetProbe+", "+widgetProbe, 1), []string{"widget w1"}},
		{"a second value", widgetCase + "{}", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pair, err := SelectSupersedePair(base, candidate, 7, fstest.MapFS{"7.json": {Data: []byte(tc.text)}})
			if err == nil {
				t.Fatalf("SelectSupersedePair selected the case, want a refusal of 7.json naming %q", tc.evidence)
			}
			t.Logf("refused: %v", err)
			for _, evidence := range append([]string{"7.json", labelsKeptName}, tc.evidence...) {
				if !strings.Contains(err.Error(), evidence) {
					t.Errorf("the refusal does not name %q", evidence)
				}
			}
			if !reflect.ValueOf(pair).IsZero() {
				t.Errorf("SelectSupersedePair returned %+v beside its refusal", pair)
			}
		})
	}
}

// supersedeStore is a store package's one file, holding what both migration-only programs call.
const supersedeStore = "package store\n\ntype Store struct{}\n\nfunc Open() {}\n\nfunc (s *Store) Migrate() {}\n\nfunc (s *Store) MigrateThrough() {}\n"

// supersedeTree is one side of a selection at commit, its migrations files.
func supersedeTree(commit string, files map[string]string) SupersedeTree {
	migrations := map[string][]byte{}
	for name, text := range files {
		migrations[name] = []byte(text)
	}
	return SupersedeTree{
		Source:     SupersedeSource{Commit: commit, Module: "example.com/envoy"},
		Migrations: migrations, Store: map[string][]byte{"store.go": []byte(supersedeStore)},
	}
}

// The manifest carries its case's checksum, the identity a prepared database or a probe's answer is
// cached under, beside the case's text, and holds the text to it on every read: the case read back
// from a manifest has its file's checksum, and a manifest whose case text changed after select is
// refused, even with its id made again. A supplied version 0 selects no pair, never the synthetic
// one.
func TestTheRealSupersedePairKeepsItsCaseIdentityInItsManifest(t *testing.T) {
	t.Parallel()
	base := supersedeTree("base", map[string]string{widgetsName: widgets, labelsName: labels})
	candidate := supersedeTree("candidate", map[string]string{widgetsName: widgets, labelsName: labels, labelsKeptName: labelsKept()})
	cases := fstest.MapFS{"7.json": {Data: []byte(widgetCase)}}
	version := 7
	f, err := NewSupersedeFixture(base, candidate, &version, cases)
	if err != nil {
		t.Fatalf("NewSupersedeFixture = %v, want the pair of %s and %s", err, labelsKeptName, labelsName)
	}
	text, err := f.Encode()
	if err != nil {
		t.Fatal(err)
	}
	read, err := ReadSupersedeFixture(text)
	if err != nil {
		t.Fatalf("ReadSupersedeFixture of the manifest NewSupersedeFixture encoded = %v", err)
	}
	if got, want := read.Case().Checksum(), pgmigrate.Checksum([]byte(widgetCase)); got != want || read.ID != f.ID {
		t.Errorf("the manifest read back holds the case sha256:%s under the id %s, want sha256:%s, its file's, under %s", got, read.ID, want, f.ID)
	}
	if err := SupersedeJSONMatch(read.Case().ConsumerProbes[0].Expected, []byte(`{"label": "first", "uses": 9007199254740993}`)); err != nil {
		t.Errorf("the probe read back from the manifest lost a digit of the case file's: %v", err)
	}
	forged := read
	forged.CaseFile.Text = strings.Replace(forged.CaseFile.Text, `'first'`, `'forged'`, 1)
	if forged.ID, err = forged.identity(); err != nil {
		t.Fatal(err)
	}
	forgedText, err := forged.Encode()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ReadSupersedeFixture(forgedText); err == nil || !strings.Contains(err.Error(), f.CaseFile.Checksum) {
		t.Errorf("ReadSupersedeFixture of a manifest whose case text changed = %v, want a refusal naming the checksum %s", err, f.CaseFile.Checksum)
	}
	zero := 0
	if pair, err := NewSupersedeFixture(base, candidate, &zero, cases); err == nil || !strings.Contains(err.Error(), "version 0") {
		t.Errorf("NewSupersedeFixture of version 0 = %s pair, %v; want a refusal naming version 0", pair.Pair, err)
	}
}
