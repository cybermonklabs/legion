package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSearchProfileFlagReadsAndPinsItsInput(t *testing.T) {
	args := []string{"-source", "mix", "-mix", mixFixtureFile, "-copy", copyFixtureFile, "-search-profile", "testdata/mix/search-mix-v2.json", "-duration", "1s"}
	p, err := mixReplayPlanOf(args)
	if err != nil {
		t.Fatalf("a production search profile was refused: %v", err)
	}
	b, err := os.ReadFile("testdata/mix/search-mix-v2.json")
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
	bad := filepath.Join(t.TempDir(), "bad-profile.json")
	if err := os.WriteFile(bad, []byte(`{"version":3,"mix":[{"scope":"every","form":"unknown form","heaviest_word_class":7,"searches":1}]}`), 0600); err != nil {
		t.Fatal(err)
	}
	args[7] = bad
	if _, err := mixReplayPlanOf(args); err == nil {
		t.Fatal("unknown form and class were accepted")
	}
}
