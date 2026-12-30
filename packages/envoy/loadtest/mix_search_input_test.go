package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSearchProfileFlagReadsAndPinsItsInput(t *testing.T) {
	args := []string{"-source", "mix", "-mix", mixFixtureFile, "-copy", copyFixtureFile, "-search-profile", "testdata/mix/search-profile.json", "-duration", "1s"}
	p, err := mixReplayPlanOf(args)
	if err != nil {
		t.Fatalf("a production search profile was refused: %v", err)
	}
	b, err := os.ReadFile("testdata/mix/search-profile.json")
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(encoded), sha256Hex(b)) || !strings.Contains(string(encoded), "population") || !strings.Contains(string(encoded), "not_in_it") {
		t.Fatalf("plan does not pin the search input and population: %s", encoded)
	}
	replacementArgs := append(append([]string{}, args...), "-search-replace-missing")
	if _, err := mixReplayPlanOf(replacementArgs); err != nil {
		t.Fatalf("explicit seed-only replacement plan refused: %v", err)
	}
	bad := filepath.Join(t.TempDir(), "bad-profile.json")
	if err := os.WriteFile(bad, []byte(`{"version":3,"mix":[{"scope":"every","form":"unknown form","heaviest_word_class":7,"searches":1}]}`), 0600); err != nil {
		t.Fatal(err)
	}
	args[7] = bad
	if _, err := mixReplayPlanOf(args); err == nil {
		t.Fatal("unknown form and class were accepted")
	}
	c := &campaign{st: &campaignState{Config: campaignConfig{SearchProfileSHA256: "wanted"}}}
	j := &campaignJob{Name: "profile-control", Dir: t.TempDir()}
	for _, sha := range []string{"wanted", "different", ""} {
		b, err := json.Marshal(summary{Mix: &mixRecord{Search: &searchRecord{Input: &searchProfileInput{SHA256: sha}}}})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(j.Dir, summaryFileName), b, 0600); err != nil {
			t.Fatal(err)
		}
		if err := c.checkRunSearchProfile(j); (err == nil) != (sha == "wanted") {
			t.Fatalf("campaign profile %q: %v", sha, err)
		}
	}
	args = []string{"-source", "mix", "-mix", mixFixtureFile, "-copy", copyFixtureFile, "-duration", "1s"}
	diagnostic, err := mixReplayPlanOf(args)
	if err != nil {
		t.Fatal(err)
	}
	if diagnostic.Search == nil || !strings.Contains(diagnostic.Search.Qualification, "not production") {
		t.Fatalf("unprofiled plan hides its diagnostic workload: %+v", diagnostic.Search)
	}
}
