package main

import (
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
)

const one, two, other = "//app:one_test", "//app:two_test", "//app:lib"

// known has two targets of two tests each, of which every test holds and which are built and started as they were.
func known() (map[string]target, records) {
	targets := map[string]target{
		one: {Tests: []string{"app TestA", "app TestB"}, Built: "as before"},
		two: {Tests: []string{"app TestB", "app TestC"}, Built: "as before"},
	}
	return targets, records{
		Tests: map[string]held{"app TestA": {From: "c1"}, "app TestB": {From: "c2"}, "app TestC": {From: "c1"}},
		Built: map[string]string{one: "as before", two: "as before"},
		Ended: map[string]string{},
	}
}

func TestATargetIsLeftOutOnlyWhereAllThatItRestsOnHolds(t *testing.T) {
	for _, c := range []struct {
		name   string
		change func(map[string]target, records)
		left   []string
		says   string
	}{
		{"nothing changed", func(map[string]target, records) {}, []string{one, two}, ""},
		{"no record of a test of one of them", func(_ map[string]target, r records) { delete(r.Tests, "app TestC") }, []string{one}, "no record holds of app TestC"},
		{"no record of a test of both", func(_ map[string]target, r records) { delete(r.Tests, "app TestB") }, nil, "no record holds of app TestB"},
		{"another way to build or start it", func(m map[string]target, _ records) { m[two] = target{Tests: m[two].Tests, Built: "other"} }, []string{one}, "Bazel builds or starts it in another way"},
		{"nobody recorded how it was built", func(_ map[string]target, r records) { delete(r.Built, two) }, []string{one}, "nobody noted how Bazel built and started it"},
		{"Bazel saw it fail last", func(_ map[string]target, r records) {
			delete(r.Built, two)
			r.Ended[two] = "FAILED"
		}, []string{one}, "Bazel's last run of it ended FAILED"},
		{"nobody knows how it is built now", func(m map[string]target, r records) {
			m[two] = target{Tests: m[two].Tests}
			r.Built[two] = ""
		}, []string{one}, "nobody knows how Bazel builds and starts it"},
		{"a target whose tests nobody could list", func(m map[string]target, _ records) { m[two] = target{Built: "as before"} }, []string{one}, "nobody could say which tests it runs"},
		{"a target that says why it is not known", func(m map[string]target, _ records) {
			m[two] = target{Tests: m[two].Tests, Built: "as before", Unknown: "its arguments hold a pattern that nobody can read"}
		}, []string{one}, "its arguments hold a pattern that nobody can read"},
	} {
		t.Run(c.name, func(t *testing.T) {
			targets, recorded := known()
			c.change(targets, recorded)
			d := decide([]string{one, other, two}, targets, recorded)
			var left []string
			for _, v := range d.out {
				left = append(left, v.label)
			}
			if !slices.Equal(left, c.left) {
				t.Errorf("left out %q, want %q", left, c.left)
			}
			var stay []string
			for _, label := range []string{one, other, two} {
				if !slices.Contains(c.left, label) {
					stay = append(stay, label)
				}
			}
			if !slices.Equal(d.list, stay) {
				t.Errorf("the list is %q, want %q", d.list, stay)
			}
			if said := d.report(); !strings.Contains(said, c.says) {
				t.Errorf("the report does not say %q:\n%s", c.says, said)
			}
		})
	}
}

// Only a word with which the engine starts nothing makes a test hold, whatever the plug-in says of its unit.
func TestATestHoldsOnlyWhereTheEngineSaysSo(t *testing.T) {
	const status = `holds     program app[tags=x]: nothing that it used changed
holds     app[tags=x] TestA: nothing that it used changed; the engine saw its run
restores  app/kv TestC (from a run before): its outputs are back
runs      app/kv TestD: app/kv/kv.go changed
waits     app/kv TestE: for the maker
unknown   app/kv TestF: its program
holds     web:src/a b.test.ts: nothing that it used changed
holds the store since 03:00
open      src/holds.ts: it changed
`
	units := map[string]said{"program app[tags=x]": {Commit: "c0"}, "app/kv TestC": {Tests: []string{"TestC"}, Unknown: "no run of it left a note here"}}
	units["app[tags=x] TestA"] = said{Tests: []string{"TestA", "TestB"}, Commit: "c1", Gap: []string{"app.Other"}}
	for _, name := range []string{"D", "E", "F"} {
		units["app/kv Test"+name] = said{Tests: []string{"Test" + name}, Commit: "c1"}
	}
	a := held{From: "c1", Gap: []string{"app.Other"}}
	want := map[string]held{
		"app[tags=x] TestA": a, "app[tags=x] TestB": a,
		"app/kv TestC":        {From: "a commit that nobody noted", GapUnknown: true},
		"web:src/a b.test.ts": {From: "a commit that nobody noted", GapUnknown: true},
	}
	if got := heldIn(status, units); !reflect.DeepEqual(got, want) {
		t.Errorf("these hold:\n%+v\nwant\n%+v", got, want)
	}
}

func TestTheListIsWrittenAnewOnlyWhereAllCouldBeRead(t *testing.T) {
	dir := t.TempDir()
	at := func(name string) string { return filepath.Join(dir, name) }
	f := files{list: at("list"), targets: at("targets"), built: at("built"), status: []string{at("status")}, says: []string{at("says")}, report: at("report")}
	whole := one + "\n" + other + "\n" + two + "\n"
	texts := map[string]string{
		f.targets:   `{"` + one + `": {"tests": ["app TestA"], "built": "b"}, "` + two + `": {"tests": ["app TestB"], "built": "b"}}`,
		f.built:     `{"` + one + `": {"built": "b", "status": "PASSED", "at": 1}, "` + two + `": {"built": "b", "status": "PASSED", "at": 1}}`,
		f.status[0]: "holds app TestA: as it was\nruns app TestB: app.go changed\n",
		f.says[0]:   `{"app TestA": {"tests": ["TestA"], "commit": "c1"}, "app TestB": {"tests": ["TestB"], "commit": "c1"}}`,
	}
	for _, without := range []string{"", f.targets, f.built, f.status[0], f.says[0]} {
		for name, text := range texts {
			if name == without {
				text = "{"
			}
			if name == without && name == f.status[0] {
				if err := os.Remove(name); err != nil {
					t.Fatal(err)
				}
				continue
			}
			if err := os.WriteFile(name, []byte(text), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.WriteFile(f.list, []byte(whole), 0o644); err != nil {
			t.Fatal(err)
		}
		err, want := run(f), whole
		if without == "" {
			want = other + "\n" + two + "\n"
		}
		got, readErr := os.ReadFile(f.list)
		if readErr != nil {
			t.Fatal(readErr)
		}
		if (err != nil) != (without != "" && without != f.built) || string(got) != want {
			t.Errorf("without %q the error is %v and the list\n%s\nwant\n%s", filepath.Base(without), err, got, want)
		}
	}
}

func TestARunOfEverythingLeavesNothingOut(t *testing.T) {
	targets, recorded := known()
	for _, all := range []string{"//...", "//app/...", "//app:all", "//app:*", "-//app:two_test", "@other//..."} {
		list := []string{one, all}
		d := decide(list, targets, recorded)
		if len(d.out) != 0 || !slices.Equal(d.list, list) {
			t.Errorf("with %s in the list it leaves out %d targets, and the list is %q", all, len(d.out), d.list)
		}
		if said := d.report(); !strings.Contains(said, all) {
			t.Errorf("the report does not say that %s is why:\n%s", all, said)
		}
	}
}

func TestTheReportNamesWhatWasLeftOutAndWhatNoRecordShows(t *testing.T) {
	targets, recorded := known()
	recorded.Tests["app TestA"] = held{From: "c1", Gap: []string{"app.Other", "app.Third"}}
	recorded.Tests["app TestC"] = held{From: "c1", GapUnknown: true}
	said := decide([]string{one, two}, targets, recorded).report()
	for _, want := range []string{
		"2 of 2 targets with known tests are left out",
		one + ": 2 tests, recorded at c1, c2",
		"app TestA (recorded at c1) can reach app.Other, app.Third, which changed and which its run did not run",
		"app TestC (recorded at c1): nobody knows whether it can reach changed code that its run did not run",
		"of the left-out tests 1 can reach changed code that their run did not run, and of 1 nobody knows",
	} {
		if !strings.Contains(said, want) {
			t.Errorf("the report does not say %q:\n%s", want, said)
		}
	}
}

func TestWithNoKnownTargetTheReportSaysSo(t *testing.T) {
	_, recorded := known()
	d := decide([]string{one}, nil, recorded)
	if said := d.report(); len(d.out) != 0 || !strings.Contains(said, "nobody listed the tests of any target") {
		t.Errorf("it leaves out %d, and says:\n%s", len(d.out), said)
	}
}

// parts decides as decide does, with runs in part allowed.
func parts(list []string, targets map[string]target, recorded records) *decision {
	return decideIn(list, targets, recorded, true)
}

func TestATargetRunsInPartOnlyWhereItCouldBeLeftOutButForSomeTests(t *testing.T) {
	for _, c := range []struct {
		name   string
		change func(map[string]target, records)
		held   map[string][]string
	}{
		{"nothing changed", func(map[string]target, records) {}, nil},
		{"no record of one test", func(_ map[string]target, r records) { delete(r.Tests, "app TestC") }, map[string][]string{two: {"app TestB"}}},
		{"no record of any test of it", func(_ map[string]target, r records) {
			delete(r.Tests, "app TestB")
			delete(r.Tests, "app TestC")
		}, map[string][]string{one: {"app TestA"}}},
		{"another way to build or start it", func(m map[string]target, r records) {
			m[two] = target{Tests: m[two].Tests, Built: "other"}
			delete(r.Tests, "app TestC")
		}, nil},
		{"Bazel saw it fail last", func(_ map[string]target, r records) {
			delete(r.Built, two)
			r.Ended[two] = "FAILED"
			delete(r.Tests, "app TestC")
		}, nil},
		{"a target that says why it is not known", func(m map[string]target, r records) {
			m[two] = target{Tests: m[two].Tests, Built: "as before", Unknown: "its arguments hold a pattern that nobody can read"}
			delete(r.Tests, "app TestC")
		}, nil},
		{"a name that the program has twice", func(m map[string]target, r records) {
			m[two] = target{Tests: []string{"app TestB", "app TestB", "app TestC"}, Built: "as before"}
			delete(r.Tests, "app TestC")
		}, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			targets, recorded := known()
			c.change(targets, recorded)
			d := parts([]string{one, other, two}, targets, recorded)
			held := map[string][]string{}
			for _, v := range d.part {
				held[v.label] = v.held
			}
			if len(held) == 0 {
				held = nil
			}
			if !reflect.DeepEqual(held, c.held) {
				t.Errorf("runs in part %v, want %v", held, c.held)
			}
			for label := range c.held {
				if !slices.Contains(d.list, label) {
					t.Errorf("%s runs in part and is not in the list %q", label, d.list)
				}
			}
		})
	}
}

func TestWithoutPartsATargetRunsWhole(t *testing.T) {
	targets, recorded := known()
	delete(recorded.Tests, "app TestC")
	if d := decide([]string{one, two}, targets, recorded); len(d.part) != 0 {
		t.Errorf("without parts %d targets run in part", len(d.part))
	}
}

func TestARunOfEverythingRunsNothingInPart(t *testing.T) {
	targets, recorded := known()
	delete(recorded.Tests, "app TestC")
	if d := parts([]string{two, "//..."}, targets, recorded); len(d.part) != 0 || d.lists() != "" {
		t.Errorf("a run of everything runs %d targets in part, and the lists say %q", len(d.part), d.lists())
	}
}

func TestTheReportNamesEachLeftOutTestOfATargetThatRunsInPart(t *testing.T) {
	targets, recorded := known()
	targets[two] = target{Tests: []string{"app TestB", "app TestC", "app TestD"}, Built: "as before"}
	recorded.Tests["app TestB"] = held{From: "c2", Gap: []string{"app.Other"}}
	recorded.Tests["app TestD"] = held{From: "c3", GapUnknown: true}
	delete(recorded.Tests, "app TestC")
	said := parts([]string{one, two}, targets, recorded).report()
	for _, want := range []string{
		"1 of 2 targets with known tests are left out",
		"1 runs in part: 2 of its 3 tests are left out",
		"runs part " + two + ": leaves out 2 of 3 tests",
		"left out  app TestB (recorded at c2) can reach app.Other, which changed and which its run did not run",
		"left out  app TestD (recorded at c3): nobody knows whether it can reach changed code that its run did not run",
		"runs      app TestC: no record holds",
	} {
		if !strings.Contains(said, want) {
			t.Errorf("the report does not say %q:\n%s", want, said)
		}
	}
}

func TestTheListsNameEachLeftOutTestOfATargetThatRunsInPartWithWhy(t *testing.T) {
	targets, recorded := known()
	targets[two] = target{Tests: []string{"app TestC", "app TestB", "app TestD"}, Built: "as before"}
	recorded.Tests["app TestB"] = held{From: "c2", Gap: []string{"app.Other"}}
	recorded.Tests["app TestD"] = held{From: "c3", GapUnknown: true}
	delete(recorded.Tests, "app TestC")
	want := two + "\tTestB\tstored pass recorded at c2; it can reach app.Other, which changed and which its run did not run\n" +
		two + "\tTestD\tstored pass recorded at c3; nobody knows whether it can reach changed code that its run did not run\n"
	if got := parts([]string{one, two}, targets, recorded).lists(); got != want {
		t.Errorf("the lists are\n%s\nwant\n%s", got, want)
	}
}

func TestTheListsAreWrittenWhereAllCouldBeRead(t *testing.T) {
	dir := t.TempDir()
	at := func(name string) string { return filepath.Join(dir, name) }
	f := files{list: at("list"), targets: at("targets"), built: at("built"), status: []string{at("status")}, says: []string{at("says")}, parts: at("lists")}
	for name, text := range map[string]string{
		f.list:      one + "\n" + two + "\n",
		f.targets:   `{"` + one + `": {"tests": ["app TestA"], "built": "b"}, "` + two + `": {"tests": ["app TestB", "app TestC"], "built": "b"}}`,
		f.built:     `{"` + one + `": {"built": "b", "status": "PASSED", "at": 1}, "` + two + `": {"built": "b", "status": "PASSED", "at": 1}}`,
		f.status[0]: "holds app TestA: as it was\nholds app TestB: as it was\nruns app TestC: app.go changed\n",
		f.says[0]:   `{"app TestA": {"tests": ["TestA"], "commit": "c1"}, "app TestB": {"tests": ["TestB"], "commit": "c1"}, "app TestC": {"tests": ["TestC"], "commit": "c1"}}`,
	} {
		if err := os.WriteFile(name, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := run(f); err != nil {
		t.Fatal(err)
	}
	list, err := os.ReadFile(f.list)
	if err != nil || string(list) != two+"\n" {
		t.Errorf("the list is %q (%v), want %q", list, err, two+"\n")
	}
	lists, err := os.ReadFile(f.parts)
	if want := two + "\tTestB\tstored pass recorded at c1\n"; err != nil || string(lists) != want {
		t.Errorf("the lists are %q (%v), want %q", lists, err, want)
	}
}

func TestATargetThatCannotRunInPartRunsWholeAndSaysWhy(t *testing.T) {
	targets, recorded := known()
	targets[two] = target{Tests: targets[two].Tests, Built: "as before", Whole: "its check reads the tests that ran"}
	d := parts([]string{one, two}, targets, recorded)
	if len(d.out) != 2 {
		t.Errorf("with every test held %d targets are left out, want 2", len(d.out))
	}
	delete(recorded.Tests, "app TestC")
	d = parts([]string{one, two}, targets, recorded)
	if len(d.part) != 0 || !slices.Contains(d.list, two) {
		t.Errorf("it runs %d targets in part, and the list is %q", len(d.part), d.list)
	}
	if said := d.report(); !strings.Contains(said, "runs      "+two+": no record holds of app TestC; it runs whole, since its check reads the tests that ran") {
		t.Errorf("the report does not say why it runs whole:\n%s", said)
	}
}
