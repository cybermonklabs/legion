package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const aStart = `{"id":{"started":{}},"started":{"uuid":"u","startTimeMillis":"1798864708033","startTime":"2027-01-02T04:38:28.033Z"}}` + "\n"

func noteIn(t *testing.T, events, built string) (string, error) {
	t.Helper()
	dir := t.TempDir()
	at := func(name, text string) string {
		name = filepath.Join(dir, name)
		if err := os.WriteFile(name, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
		return name
	}
	name := filepath.Join(dir, "built")
	if built != "" {
		at("built", built)
	}
	err := run(at("events", events), []string{at("targets", `{"//a:test":{"built":"new"},"//a:failed":{"built":"new"}}`)}, name)
	text, _ := os.ReadFile(name)
	return string(text), err
}

// Half a file of the ways, or one of an older form, counts as empty: the run is noted in a new file, and nothing of the old one stays.
func TestAFileOfWaysThatCannotBeReadStartsEmpty(t *testing.T) {
	for name, built := range map[string]string{"half a file": `{"//a:old":{"built":"old","st`, "an older form": `{"//a:old":"old"}`} {
		got, err := noteIn(t, aStart+summary("//a:test", "PASSED")+end, built)
		if err != nil || !json.Valid([]byte(got)) || !strings.Contains(got, `"new"`) || strings.Contains(got, "//a:old") {
			t.Errorf("with %s the error is %v and the file %s", name, err, got)
		}
	}
}

// A target that Bazel saw fail keeps that, and no way, so that a merge with an older pass of it leaves it no way either.
func TestATargetThatBazelSawFailKeepsItsStatusAndNoWay(t *testing.T) {
	got, err := noteIn(t, aStart+summary("//a:failed", "FAILED")+end, "")
	if err != nil || !strings.Contains(got, `"//a:failed"`) || !strings.Contains(got, "FAILED") || strings.Contains(got, `"new"`) {
		t.Errorf("the error is %v and the file %s", err, got)
	}
}
