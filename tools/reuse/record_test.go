package reuse

import (
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

type recordArgs struct {
	unit     Unit
	result   Result
	run      string
	commit   string
	writer   string
	reads    []Read
	complete bool
}

func baseArgs() recordArgs {
	return recordArgs{
		unit:   Unit{Kind: UnitTest, Name: []string{"//packages/envoy:cistore_test", "cistore", "TestMerge", "two runs"}},
		result: Result{Kind: ResultPass, Hash: "sha256:pass"},
		run:    "run-1",
		commit: "0123456789abcdef",
		writer: "full-suite",
		reads: []Read{
			{Question: Question{Kind: "declaration", Name: "cistore.Merge"}, Answer: Answer{Hash: "d1"}},
			{Question: Question{Kind: "file", Name: "testdata/runs.json"}, Answer: Answer{Hash: "f1"}},
			{Question: Question{Kind: "env", Name: "LEGION_TEST_PG_DSN"}, Answer: Answer{Absent: true}},
		},
		complete: true,
	}
}

func (a recordArgs) record() Record {
	return NewRecord(a.unit, a.result, a.run, a.commit, a.writer, a.reads, a.complete)
}

func TestNewRecordGivesOneIdentityToOneContent(t *testing.T) {
	t.Parallel()
	first := baseArgs().record()
	second := baseArgs().record()
	if first.ID != second.ID {
		t.Fatalf("two records of the same content have identities %q and %q", first.ID, second.ID)
	}
	if len(first.ID) != 64 || strings.Trim(string(first.ID), "0123456789abcdef") != "" {
		t.Fatalf("identity %q is not a hex SHA-256", first.ID)
	}
	if err := first.Valid(); err != nil {
		t.Fatalf("Valid of a record NewRecord made: %v", err)
	}
}

func TestNewRecordTellsRecordsApart(t *testing.T) {
	t.Parallel()
	base := baseArgs().record()
	for name, change := range map[string]func(*recordArgs){
		"another kind":            func(a *recordArgs) { a.unit.Kind = UnitModuleBuild },
		"another name part":       func(a *recordArgs) { a.unit.Name[2] = "TestMerged" },
		"another first name part": func(a *recordArgs) { a.unit.Name[0] = "//packages/envoy:other_test" },
		"the name parts regrouped": func(a *recordArgs) {
			a.unit.Name = []string{"//packages/envoy:cistore_testcistore", "TestMerge", "two runs"}
		},
		"one name part fewer": func(a *recordArgs) { a.unit.Name = a.unit.Name[:3] },
		"another result kind": func(a *recordArgs) { a.result.Kind = ResultValue },
		"another result hash": func(a *recordArgs) { a.result.Hash = "sha256:other" },
		"another run":         func(a *recordArgs) { a.run = "run-2" },
		"another commit":      func(a *recordArgs) { a.commit = "fedcba9876543210" },
		"another writer":      func(a *recordArgs) { a.writer = "pull-request" },
		"not complete":        func(a *recordArgs) { a.complete = false },
		"one read fewer":      func(a *recordArgs) { a.reads = a.reads[:2] },
		"the reads in another order": func(a *recordArgs) {
			a.reads = []Read{a.reads[1], a.reads[0], a.reads[2]}
		},
		"a question split in another place": func(a *recordArgs) {
			a.reads[0].Question = Question{Kind: "declaratio", Name: "ncistore.Merge"}
		},
		"an absent answer rather than an empty hash": func(a *recordArgs) {
			a.reads[0].Answer = Answer{Absent: true}
		},
	} {
		t.Run(name, func(t *testing.T) {
			args := baseArgs()
			change(&args)
			if got := args.record(); got.ID == base.ID {
				t.Fatalf("a record with %s has the identity of the base record, %q", name, got.ID)
			}
		})
	}
}

func TestUnitStringRoundTripsEveryNamePart(t *testing.T) {
	t.Parallel()
	for name, unit := range map[string]Unit{
		"a part that holds the separator": {Kind: UnitTest, Name: []string{"//pkg:target", "pkg", "TestX|sub"}},
		"a part that holds a slash":       {Kind: UnitTest, Name: []string{"//pkg:target", "pkg", "TestX/sub"}},
		"a part that holds the escape":    {Kind: UnitModuleBuild, Name: []string{`a\b`, `\`}},
		"an empty part":                   {Kind: UnitAnalysisStep, Name: []string{"target", "", "step"}},
		"one part":                        {Kind: UnitPipelineStage, Name: []string{"stage"}},
	} {
		t.Run(name, func(t *testing.T) {
			text := unit.String()
			got, err := ParseUnit(text)
			if err != nil {
				t.Fatalf("ParseUnit(%q): %v", text, err)
			}
			if got.Kind != unit.Kind || !slices.Equal(got.Name, unit.Name) {
				t.Fatalf("ParseUnit(%q) = %+v, want %+v", text, got, unit)
			}
		})
	}
}

func TestUnitStringTellsApartNamesThatSplitInAnotherPlace(t *testing.T) {
	t.Parallel()
	one := Unit{Kind: UnitTest, Name: []string{"a|b", "c"}}
	other := Unit{Kind: UnitTest, Name: []string{"a", "b", "c"}}
	if one.String() == other.String() {
		t.Fatalf("%+v and %+v both render as %q", one, other, one.String())
	}
}

func TestParseUnitRefusesANameItCannotHold(t *testing.T) {
	t.Parallel()
	for name, text := range map[string]string{
		"an unknown kind":   "fixture|target",
		"no kind":           "|target",
		"no name part":      "test",
		"a dangling escape": `test|target\`,
	} {
		t.Run(name, func(t *testing.T) {
			if got, err := ParseUnit(text); err == nil {
				t.Fatalf("ParseUnit(%q) = %+v, want an error", text, got)
			}
		})
	}
}

func TestUnitValidRefusesAUnitWithNoKindOrNoName(t *testing.T) {
	t.Parallel()
	for name, unit := range map[string]Unit{
		"no kind":      {Name: []string{"target"}},
		"unknown kind": {Kind: "fixture", Name: []string{"target"}},
		"no name":      {Kind: UnitTest},
		"a first name part that is not valid UTF-8": {Kind: UnitTest, Name: []string{"\xff", "target"}},
		"a later name part that is not valid UTF-8": {Kind: UnitTest, Name: []string{"target", "\xff"}},
	} {
		t.Run(name, func(t *testing.T) {
			if err := unit.Valid(); err == nil {
				t.Fatalf("Valid of a unit with %s is nil", name)
			}
		})
	}
}

func TestRecordValidRefusesAQuestionAnsweredTwiceDifferently(t *testing.T) {
	t.Parallel()
	args := baseArgs()
	args.reads = append(args.reads, Read{Question: args.reads[0].Question, Answer: Answer{Hash: "d2"}})
	if err := args.record().Valid(); err == nil {
		t.Fatal("Valid of a record whose reads answer one question twice differently is nil")
	}
	same := baseArgs()
	same.reads = append(same.reads, same.reads[0])
	if err := same.record().Valid(); err != nil {
		t.Fatalf("Valid of a record whose reads answer one question twice alike: %v", err)
	}
}

func TestRecordValidRefusesAnIdentityThatIsNotTheContent(t *testing.T) {
	t.Parallel()
	rec := baseArgs().record()
	rec.Run = "run-2"
	if err := rec.Valid(); err == nil {
		t.Fatal("Valid of a record whose content moved away from its identity is nil")
	}
}

func TestRecordValidRefusesARecordThatNamesNoRun(t *testing.T) {
	t.Parallel()
	for name, change := range map[string]func(*recordArgs){
		"no run":    func(a *recordArgs) { a.run = "" },
		"no commit": func(a *recordArgs) { a.commit = "" },
		"no writer": func(a *recordArgs) { a.writer = "" },
	} {
		t.Run(name, func(t *testing.T) {
			args := baseArgs()
			change(&args)
			if err := args.record().Valid(); err == nil {
				t.Fatalf("Valid of a complete record with %s is nil", name)
			}
		})
	}
}

func TestRecordValidRefusesAnAbsentAnswerThatCarriesAHash(t *testing.T) {
	t.Parallel()
	args := baseArgs()
	args.reads[0].Answer = Answer{Absent: true, Hash: "h"}
	if err := args.record().Valid(); err == nil {
		t.Fatal("Valid of a record whose absent answer carries a hash is nil")
	}
}

func TestUnitNamesThatDifferOnlyInInvalidBytesAreRefusedAndRenderApart(t *testing.T) {
	t.Parallel()
	raw := Unit{Kind: UnitTest, Name: []string{"\xff"}}
	replacement := Unit{Kind: UnitTest, Name: []string{"\ufffd"}}
	if raw.String() == replacement.String() {
		t.Fatalf("%q and %q both render as %q", raw.Name[0], replacement.Name[0], raw.String())
	}
	if err := raw.Valid(); err == nil {
		t.Fatalf("Valid of the unit named %q is nil, and its stored form reads back as %q", raw.Name[0], replacement.Name[0])
	}
	if err := replacement.Valid(); err != nil {
		t.Fatalf("Valid of the unit named %q: %v", replacement.Name[0], err)
	}
	for _, unit := range []Unit{replacement, {Kind: UnitTest, Name: []string{"a|b", `c\d`, "é"}}} {
		got, err := ParseUnit(unit.String())
		if err != nil {
			t.Fatalf("ParseUnit(%q): %v", unit.String(), err)
		}
		if !slices.Equal(got.Name, unit.Name) {
			t.Fatalf("ParseUnit(%q) gave the name %q, want %q", unit.String(), got.Name, unit.Name)
		}
	}
}

func TestRecordValidRefusesAnUnknownResultKind(t *testing.T) {
	t.Parallel()
	args := baseArgs()
	args.result.Kind = "skipped"
	if err := args.record().Valid(); err == nil {
		t.Fatal("Valid of a record with an unknown result kind is nil")
	}
}

func TestEncodeRecordRoundTripsWithTheMomentItWasAdded(t *testing.T) {
	t.Parallel()
	rec := baseArgs().record()
	added := time.Date(2026, 12, 26, 10, 30, 0, 0, time.UTC)
	data, err := EncodeRecord(rec, added)
	if err != nil {
		t.Fatalf("EncodeRecord: %v", err)
	}
	got, gotAdded, err := DecodeRecord(data)
	if err != nil {
		t.Fatalf("DecodeRecord: %v", err)
	}
	if got.ID != rec.ID || !slices.Equal(got.Reads, rec.Reads) || got.Result != rec.Result {
		t.Fatalf("DecodeRecord gave %+v, want %+v", got, rec)
	}
	if !gotAdded.Equal(added) {
		t.Fatalf("DecodeRecord gave the moment %s, want %s", gotAdded, added)
	}
	var head struct {
		Version int `json:"version"`
	}
	if err := json.Unmarshal(data, &head); err != nil {
		t.Fatalf("the stored form does not parse: %v", err)
	}
	if head.Version != RecordFormat {
		t.Fatalf("the stored form says version %d, want %d", head.Version, RecordFormat)
	}
}

// TestDecodeRecordReadsAWholeFormOrNothing cuts the stored form of a record at every length, puts
// each character that JSON gives a meaning, and a letter, at every place of it and behind it, and
// takes each byte of it out, and holds the reader to refusing the damaged form or giving back the
// very record; what stands behind a whole form always refuses it.
func TestDecodeRecordReadsAWholeFormOrNothing(t *testing.T) {
	t.Parallel()
	rec := baseArgs().record()
	form, err := EncodeRecord(rec, time.Now())
	if err != nil {
		t.Fatalf("EncodeRecord: %v", err)
	}
	reads := func(damaged string) bool {
		got, _, err := DecodeRecord([]byte(damaged))
		if err == nil && !reflect.DeepEqual(got, rec) {
			t.Errorf("the damaged form %s reads as another record, %+v", damaged, got)
		}
		return err == nil
	}
	for at := range form {
		if reads(string(form[:at])) {
			t.Errorf("the form cut to %d of %d bytes reads as a record", at, len(form))
		}
		reads(string(form[:at]) + string(form[at+1:]))
		for _, extra := range `{}[]:,"\0x` {
			reads(string(form[:at]) + string(extra) + string(form[at:]))
		}
	}
	for _, extra := range []string{"{", "}", "[", "]", ":", ",", `"`, "0", "x", "null", "{}", string(form)} {
		if reads(string(form) + extra) {
			t.Errorf("the form with %q behind it reads as a record", extra)
		}
	}
	if !reads(string(form)) {
		t.Error("the whole form does not read")
	}
}

func TestDecodeRecordRefusesWhatTheStoreCannotRead(t *testing.T) {
	t.Parallel()
	good, err := EncodeRecord(baseArgs().record(), time.Now())
	if err != nil {
		t.Fatalf("EncodeRecord: %v", err)
	}
	other := strings.Replace(string(good), `"version":1`, `"version":2`, 1)
	if other == string(good) {
		t.Fatalf("the stored form holds no version field: %s", good)
	}
	for name, data := range map[string]string{
		"another format version": other,
		"text that is not JSON":  "{not json",
		"a record cut in half":   string(good[:len(good)/2]),
		"a forged identity":      strings.Replace(string(good), `"run":"run-1"`, `"run":"run-2"`, 1),
	} {
		t.Run(name, func(t *testing.T) {
			if _, _, err := DecodeRecord([]byte(data)); err == nil {
				t.Fatalf("DecodeRecord of %s is nil", name)
			}
		})
	}
}

func TestAnswerEqualComparesAbsenceAndHash(t *testing.T) {
	t.Parallel()
	for name, pair := range map[string]struct {
		a, b Answer
		want bool
	}{
		"the same hash":            {Answer{Hash: "h"}, Answer{Hash: "h"}, true},
		"another hash":             {Answer{Hash: "h"}, Answer{Hash: "i"}, false},
		"both absent":              {Answer{Absent: true}, Answer{Absent: true}, true},
		"absent against a hash":    {Answer{Absent: true}, Answer{Hash: "h"}, false},
		"absent against no answer": {Answer{Absent: true}, Answer{}, false},
	} {
		t.Run(name, func(t *testing.T) {
			if got := pair.a.Equal(pair.b); got != pair.want {
				t.Fatalf("%+v.Equal(%+v) = %t, want %t", pair.a, pair.b, got, pair.want)
			}
		})
	}
}

func TestNewRecordKeepsItsOwnCopyOfTheSlicesItWasGiven(t *testing.T) {
	t.Parallel()
	name := []string{"//pkg:target", "pkg", "TestX"}
	reads := []Read{{Question: qFile, Answer: Answer{Hash: "f1"}}}
	rec := NewRecord(Unit{Kind: UnitTest, Name: name}, Result{Kind: ResultPass, Hash: "p"}, "r1", "c1", "full-suite", reads, true)
	name[len(name)-1] = "TestOther"
	reads[0].Answer = Answer{Hash: "moved"}
	if err := rec.Valid(); err != nil {
		t.Fatalf("after its caller edited the slices it gave, the record is refused: %v", err)
	}
	if got := rec.Unit.Name[len(rec.Unit.Name)-1]; got != "TestX" {
		t.Fatalf("the record is of the unit part %q, want TestX", got)
	}
	if got := rec.Reads[0].Answer; got != (Answer{Hash: "f1"}) {
		t.Fatalf("the record's read answers %v, want f1", got)
	}
}
