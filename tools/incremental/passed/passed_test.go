package main

import (
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const end = `{"id":{"buildFinished":{}},"finished":{"exitCode":{"name":"SUCCESS"}}}` + "\n"

func summary(label, status string) string {
	return `{"id":{"testSummary":{"label":"` + label + `","configuration":{"id":"c"}}},"testSummary":{"overallStatus":"` + status + `","totalRunCount":1}}` + "\n"
}

func began(at int64) string {
	return fmt.Sprintf(`{"id":{"started":{}},"started":{"uuid":"u","startTimeMillis":"%d","startTime":"%s"}}`+"\n", at, time.UnixMilli(at).UTC().Format(time.RFC3339Nano))
}

func inDir(t *testing.T) func(name, text string) string {
	dir := t.TempDir()
	return func(name, text string) string {
		name = filepath.Join(dir, name)
		if err := os.WriteFile(name, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
		return name
	}
}

func TestOnlyATargetThatBazelSawPassHasItsNewWay(t *testing.T) {
	ended, at, err := ends(strings.NewReader(began(7) + summary("//a:passed", "PASSED") + summary("//a:failed", "FAILED") +
		summary("//a:flaky", "FLAKY") + summary("//a:unknown", "PASSED") + summary("//a:both", "PASSED") + summary("//a:both", "FAILED") + end))
	if err != nil || at != 7 {
		t.Fatal(at, err)
	}
	old := seen{Built: "old", Status: "PASSED", At: 1}
	was := map[string]seen{"//a:passed": old, "//a:failed": old, "//a:flaky": old, "//a:unknown": old, "//a:both": old, "//a:other": old}
	targets := map[string]target{"//a:passed": {"new"}, "//a:failed": {"new"}, "//a:flaky": {"new"}, "//a:both": {"new"}, "//a:other": {"new"}}
	want := map[string]seen{
		"//a:passed": {Built: "new", Status: "PASSED", At: 7}, "//a:failed": {Status: "FAILED", At: 7}, "//a:flaky": {Status: "FLAKY", At: 7},
		"//a:unknown": {Status: "PASSED", At: 7}, "//a:both": {Status: "PASSED and FAILED", At: 7}, "//a:other": old,
	}
	if got := note(was, ended, targets, nil, at); !maps.Equal(got, want) {
		t.Errorf("the file is\n%v\nwant\n%v", got, want)
	}
}

// A pass in part shows nothing of the tests that it left out, so the target keeps what it had. A failure in part is a failure.
func TestATargetThatPassedInPartKeepsWhatItHad(t *testing.T) {
	at := inDir(t)
	events := at("events", began(7)+summary("//a:part", "PASSED")+summary("//a:failed", "FAILED")+summary("//a:whole", "PASSED")+end)
	built := at("built", `{"//a:part":{"built":"old","status":"PASSED","at":1},"//a:failed":{"built":"old","status":"PASSED","at":1},"//a:whole":{"built":"old","status":"PASSED","at":1}}`)
	targets := at("targets", `{"//a:part":{"built":"new"},"//a:failed":{"built":"new"},"//a:whole":{"built":"new"}}`)
	lists := at("lists", "//a:part\tTestA\tstored pass recorded at c1\n//a:failed\tTestA\tstored pass recorded at c1\n")
	if err := runIn(events, []string{targets}, built, lists); err != nil {
		t.Fatal(err)
	}
	now, err := readBuilt(built)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]seen{"//a:part": {Built: "old", Status: "PASSED", At: 1}, "//a:failed": {Status: "FAILED", At: 7}, "//a:whole": {Built: "new", Status: "PASSED", At: 7}}
	if !maps.Equal(now, want) {
		t.Errorf("the file is\n%v\nwant\n%v", now, want)
	}
}

func TestEventsWithoutTheirStartOrEndChangeNothing(t *testing.T) {
	at := inDir(t)
	const old = `{"//a:test":{"built":"old","status":"PASSED","at":1}}`
	targets, built := at("targets", `{"//a:test":{"built":"new"}}`), at("built", old)
	for _, c := range []struct{ name, events, want string }{
		{"no end", began(2) + summary("//a:test", "PASSED"), old},
		{"half a line", began(2) + summary("//a:test", "PASSED") + `{"id":`, old},
		{"no start", summary("//a:test", "PASSED") + end, old},
		{"all", began(2) + summary("//a:test", "PASSED") + end, "new"},
	} {
		err := run(at("events", c.events), []string{targets}, built)
		got, readErr := os.ReadFile(built)
		if readErr != nil || !strings.Contains(string(got), c.want) || (err == nil) != (c.want == "new") {
			t.Errorf("%s: the error is %v and the file %s, want %s", c.name, err, got, c.want)
		}
	}
}

func TestTheTargetsOfEachModuleAreNoted(t *testing.T) {
	at := inDir(t)
	events := at("events", began(2)+summary("//a:test", "PASSED")+summary("//b:test", "PASSED")+end)
	built := at("built", `{"//a:test":{"built":"old","at":1},"//b:test":{"built":"old","at":1}}`)
	if err := run(events, []string{at("a", `{"//a:test":{"built":"new a"}}`), at("b", `{"//b:test":{"built":"new b"}}`)}, built); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(built)
	if err != nil || !strings.Contains(string(got), "new a") || !strings.Contains(string(got), "new b") {
		t.Errorf("the file is %s (%v), want the new way of both", got, err)
	}
}

// Of two runs of a target the one that began later counts, in whichever order they are noted or merged.
func TestTheRunThatBeganLaterCounts(t *testing.T) {
	passedLate, failedEarly := seen{Built: "w", Status: "PASSED", At: 20}, seen{Status: "FAILED", At: 10}
	failedLate, passedEarly := seen{Status: "FAILED", At: 20}, seen{Built: "w", Status: "PASSED", At: 10}
	for _, c := range []struct {
		name string
		a, b seen
		want seen
	}{
		{"a later pass", passedLate, failedEarly, passedLate},
		{"a later failure", failedLate, passedEarly, failedLate},
		{"the same run", passedLate, passedLate, passedLate},
		{"two runs of one moment that disagree", passedLate, failedLate, seen{Status: "two runs that began at the same moment disagree", At: 20}},
		{"nothing before", seen{}, passedEarly, passedEarly},
	} {
		for _, pair := range [][2]seen{{c.a, c.b}, {c.b, c.a}} {
			got := merge(map[string]seen{"//a:test": pair[0]}, map[string]seen{"//a:test": pair[1]})["//a:test"]
			noted := note(map[string]seen{"//a:test": pair[0]}, map[string]string{"//a:test": pair[1].Status}, map[string]target{"//a:test": {pair[1].Built}}, nil, pair[1].At)["//a:test"]
			if pair[1] == (seen{}) {
				noted = got
			}
			if got != c.want || noted != c.want {
				t.Errorf("%s: %v with %v merges to %v and is noted as %v, want %v", c.name, pair[0], pair[1], got, noted, c.want)
			}
		}
	}
}

// Two runs at once: each merges the file of the other into its own, and then both files are the same.
func TestTwoFilesMergeToOneInEitherOrder(t *testing.T) {
	at := inDir(t)
	a := `{"//a:one":{"built":"w","status":"PASSED","at":10},"//a:two":{"built":"w","status":"PASSED","at":30},"//a:three":{"built":"w","status":"PASSED","at":5}}`
	b := `{"//a:one":{"status":"FAILED","at":20},"//a:two":{"built":"v","status":"PASSED","at":25},"//a:four":{"built":"v","status":"PASSED","at":5}}`
	first, second := at("first", a), at("second", b)
	if err := mergeFiles(at("b", b), first); err != nil {
		t.Fatal(err)
	}
	if err := mergeFiles(at("a", a), second); err != nil {
		t.Fatal(err)
	}
	one, errOne := readBuilt(first)
	two, errTwo := readBuilt(second)
	want := map[string]seen{
		"//a:one": {Status: "FAILED", At: 20}, "//a:two": {Built: "w", Status: "PASSED", At: 30},
		"//a:three": {Built: "w", Status: "PASSED", At: 5}, "//a:four": {Built: "v", Status: "PASSED", At: 5},
	}
	if errOne != nil || errTwo != nil || !maps.Equal(one, want) || !maps.Equal(two, want) {
		t.Errorf("the files are\n%v (%v)\n%v (%v)\nwant\n%v", one, errOne, two, errTwo, want)
	}
}

// Where the file of the other run cannot be read, nobody knows what it saw: no target has a way after the merge.
func TestAMergeWithAFileThatCannotBeReadLeavesNoWay(t *testing.T) {
	at := inDir(t)
	const good = `{"//a:one":{"built":"w","status":"PASSED","at":10}}`
	for name, other := range map[string]string{"half a file": `{"//a:one":{"built":"w","st`, "an older form": `{"//a:one":"w"}`} {
		built := at("built", good)
		if err := mergeFiles(at("other", other), built); err != nil {
			t.Fatal(err)
		}
		if got, err := readBuilt(built); err != nil || ways(got) != 0 {
			t.Errorf("with %s the file is %v (%v), want no way", name, got, err)
		}
	}
	built := at("built", good)
	if err := mergeFiles(filepath.Join(filepath.Dir(built), "missing"), built); err != nil {
		t.Fatal(err)
	}
	if got, err := readBuilt(built); err != nil || ways(got) != 1 {
		t.Errorf("with no file of the other run the file is %v (%v), want it as it was", got, err)
	}
}
