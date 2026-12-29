package main

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestSearchPoolFileIsPrivateAndCopyBound(t *testing.T) {
	p := &searchPools{Items: 19, Source: "kept counts", Bytes: 300, Projects: []searchProjectPool{{Key: "EX", Items: 19}}}
	p.Terms[2] = []string{"queue"}
	p.Projects[0].Keys[2] = []searchKey{{Text: "EX-1", Class: 3, Lexemes: []string{"ex", "-1"}}}
	p.Projects[0].KeyCounts[2] = 19
	path := filepath.Join(t.TempDir(), "private", "pools.json")
	if err := writeSearchPoolFile(path, p, "copy-a", "profile-a"); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0600 {
		t.Fatalf("pool file permission is %o", info.Mode().Perm())
	}
	got, err := readSearchPoolFile(path, "copy-a", "profile-a")
	if err != nil {
		t.Fatal(err)
	}
	if got.Items != p.Items || !reflect.DeepEqual(got.Terms, p.Terms) || !reflect.DeepEqual(got.Projects, p.Projects) {
		t.Fatal("cached pool lost copy words or keys")
	}
	for _, identity := range [][2]string{{"other-copy", "profile-a"}, {"copy-a", "other-profile"}} {
		if _, err := readSearchPoolFile(path, identity[0], identity[1]); err == nil {
			t.Fatal("pool file accepted another copy/profile")
		}
	}
}

func TestSearchPrepareReusesOnlyTheSameCopyAndProfile(t *testing.T) {
	_, copySHA, err := readCopyRecordPath(copyFixtureFile)
	if err != nil {
		t.Fatal(err)
	}
	input, err := readSearchProfile("testdata/mix/search-profile.json")
	if err != nil {
		t.Fatal(err)
	}
	pools := &searchPools{Items: 19, Source: "kept counts", Projects: []searchProjectPool{{Key: "EX", Items: 19}}}
	path, plan := filepath.Join(t.TempDir(), "pools.json"), t.TempDir()
	if err := writeSearchPoolFile(path, pools, copySHA, input.SHA256); err != nil {
		t.Fatal(err)
	}
	args := []string{"-profile", "testdata/mix/search-profile.json", "-copy", copyFixtureFile, "-pg-file", filepath.Join(t.TempDir(), "absent-dsn"), "-out", path, "-plan-dir", plan}
	if err := runSearchPrepare(args); err != nil {
		t.Fatalf("the same copy and profile were scanned again: %v", err)
	}
	bytes, err := os.ReadFile(filepath.Join(plan, searchPreparedPlanFile))
	if err != nil {
		t.Fatal(err)
	}
	var record searchRecord
	if err := json.Unmarshal(bytes, &record); err != nil {
		t.Fatal(err)
	}
	if len(record.Availability) != 2 || len(record.Availability[0].Shortfalls) == 0 {
		t.Fatalf("prepared plan hides unavailable classes: %s", bytes)
	}
	if err := writeSearchPoolFile(path, pools, "different-copy", input.SHA256); err != nil {
		t.Fatal(err)
	}
	if err := runSearchPrepare(args); err == nil || !strings.Contains(err.Error(), "absent-dsn") {
		t.Fatalf("another copy reused the prepared pools: %v", err)
	}
	if err := runSearchPrepare(nil); err == nil || !strings.Contains(err.Error(), "required") {
		t.Fatalf("search-prepare without inputs: %v", err)
	}
}

func TestExportSearchLoadgenForPrivateInput(t *testing.T) {
	path, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	in, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer in.Close()
	out, err := os.OpenFile(filepath.Join(os.Getenv("TEST_UNDECLARED_OUTPUTS_DIR"), "search-loadgen"), os.O_CREATE|os.O_WRONLY, 0755)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.Copy(out, in); err != nil {
		t.Fatal(err)
	}
	if err := out.Close(); err != nil {
		t.Fatal(err)
	}
}
