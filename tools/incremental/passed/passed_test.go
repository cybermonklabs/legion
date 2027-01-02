package main

import (
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const end = `{"id":{"buildFinished":{}},"finished":{"exitCode":{"name":"SUCCESS"}}}` + "\n"

func summary(label, status string) string {
	return `{"id":{"testSummary":{"label":"` + label + `","configuration":{"id":"c"}}},"testSummary":{"overallStatus":"` + status + `","totalRunCount":1}}` + "\n"
}

func TestOnlyATargetThatBazelSawPassHasItsNewWay(t *testing.T) {
	ended, err := ends(strings.NewReader(`{"id":{"started":{}},"started":{"uuid":"u"}}` + "\n" + summary("//a:passed", "PASSED") + summary("//a:failed", "FAILED") +
		summary("//a:flaky", "FLAKY") + summary("//a:unknown", "PASSED") + summary("//a:both", "PASSED") + summary("//a:both", "FAILED") + end))
	if err != nil {
		t.Fatal(err)
	}
	was := map[string]string{"//a:passed": "old", "//a:failed": "old", "//a:flaky": "old", "//a:unknown": "old", "//a:both": "old", "//a:other": "old"}
	targets := map[string]target{"//a:passed": {"new"}, "//a:failed": {"new"}, "//a:flaky": {"new"}, "//a:both": {"new"}, "//a:other": {"new"}}
	got, passed := note(was, ended, targets)
	if want := map[string]string{"//a:passed": "new", "//a:other": "old"}; !maps.Equal(got, want) || passed != 1 {
		t.Errorf("%d passed and the ways are %v, want 1 and %v", passed, got, want)
	}
}

func TestEventsWithoutTheirEndChangeNothing(t *testing.T) {
	dir := t.TempDir()
	at := func(name, text string) string {
		name = filepath.Join(dir, name)
		if err := os.WriteFile(name, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
		return name
	}
	const old = `{"//a:test":"old"}`
	targets, built := at("targets", `{"//a:test":{"built":"new"}}`), at("built", old)
	for _, c := range []struct{ name, events, want string }{
		{"no end", summary("//a:test", "PASSED"), old},
		{"half a line", summary("//a:test", "PASSED") + `{"id":`, old},
		{"all", summary("//a:test", "PASSED") + end, "new"},
	} {
		err := run(at("events", c.events), []string{targets}, built)
		got, readErr := os.ReadFile(built)
		if readErr != nil || !strings.Contains(string(got), c.want) || (err == nil) != (c.want == "new") {
			t.Errorf("%s: the error is %v and the file %s, want %s", c.name, err, got, c.want)
		}
	}
}

func TestTheTargetsOfEachModuleAreNoted(t *testing.T) {
	dir := t.TempDir()
	at := func(name, text string) string {
		name = filepath.Join(dir, name)
		if err := os.WriteFile(name, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
		return name
	}
	events := at("events", summary("//a:test", "PASSED")+summary("//b:test", "PASSED")+end)
	built := at("built", `{"//a:test":"old","//b:test":"old"}`)
	if err := run(events, []string{at("a", `{"//a:test":{"built":"new a"}}`), at("b", `{"//b:test":{"built":"new b"}}`)}, built); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(built)
	if err != nil || !strings.Contains(string(got), "new a") || !strings.Contains(string(got), "new b") {
		t.Errorf("the file is %s (%v), want the new way of both", got, err)
	}
}
