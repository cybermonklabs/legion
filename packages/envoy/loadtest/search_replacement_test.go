package main

import (
	"encoding/json"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestSearchReplacementIsExplicitAndStaysOnWantedClass(t *testing.T) {
	input, err := readSearchProfile("testdata/mix/search-profile.json")
	if err != nil {
		t.Fatal(err)
	}
	pools := &searchPools{Items: 10000, Projects: []searchProjectPool{{Key: "ONLY", Items: 10000}}}
	for i := range 100 {
		pools.Terms[4] = append(pools.Terms[4], "term"+string(rune('a'+i/26))+string(rune('a'+i%26)))
	}
	pools.Projects[0].Keys[4] = []searchKey{{Text: "ONLY-1", Class: 5, Lexemes: []string{"onli", "-1"}}}
	pools.Projects[0].KeyCounts[4] = 1
	sampler := &searchSampler{input: input, pools: pools, replaceMissing: true}
	ledger := newSearchLedger(input)
	r := rand.New(rand.NewPCG(11, 13))
	replaced := 0
	for range 1000 {
		d := sampler.draw(r, "one")
		if d.Missing != "" {
			t.Fatalf("explicit replacement left a drawable seed query unsent: %+v", d)
		}
		if d.Replaced != "" {
			replaced++
		}
		ledger.observe(&d, false)
		ledger.observe(&d, true)
	}
	rec := ledger.record(pools)
	if replaced == 0 || len(rec.Replacements) == 0 {
		t.Fatal("replacement was not separately recorded")
	}
	var classFiveSent int64
	for _, row := range rec.Counts {
		if row.Dimension == "class" && row.Value == "5" {
			classFiveSent = row.Sent
		}
	}
	if classFiveSent == 1000 {
		t.Fatal("replacement counts were folded into actual class 5")
	}
	sampler.replaceMissing = false
	missing := 0
	for range 1000 {
		if sampler.draw(r, "one").Missing != "" {
			missing++
		}
	}
	if missing == 0 {
		t.Fatal("default silently replaces missing seed classes")
	}
	sampler.replaceMissing = true
	prepared, err := sampler.writePreparedPlan(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if len(prepared.Availability) != 2 {
		t.Fatalf("pre-send plan lacks scope availability: %+v", prepared.Availability)
	}
	for _, row := range prepared.Availability {
		if row.ReplacedShare <= 0 || row.UnsentShare != 0 {
			t.Fatalf("pre-send availability does not name replacements/unsent: %+v", row)
		}
	}
	dir := t.TempDir()
	if _, err := sampler.writePreparedPlan(dir); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(dir, searchPreparedPlanFile))
	if err != nil {
		t.Fatal(err)
	}
	if !json.Valid(raw) {
		t.Fatal("prepared search plan is not JSON")
	}
}

func TestSearchReplacementCampaignFence(t *testing.T) {
	for _, dry := range []bool{false, true} {
		cfg := campaignConfig{DryRun: dry, ReplayArgs: []string{"--search-profile", "profile.json", "--search-replace-missing"}}
		err := configureCampaignSearchReplacement(&cfg)
		if (err == nil) != dry {
			t.Fatalf("dry %t replacement: %v", dry, err)
		}
		if err != nil && !strings.Contains(err.Error(), "--search-replace-missing") {
			t.Fatal(err)
		}
	}
	cfg := campaignConfig{DryRun: true, ReplayArgs: []string{"--search-profile", "profile.json"}}
	if err := configureCampaignSearchReplacement(&cfg); err != nil || !slices.Contains(cfg.ReplayArgs, "--search-replace-missing") {
		t.Fatalf("dry-run did not pass replacement switch: %v %v", cfg.ReplayArgs, err)
	}
	cfg = campaignConfig{ReplayArgs: []string{"--search-profile", "profile.json"}}
	if err := configureCampaignSearchReplacement(&cfg); err != nil || slices.Contains(cfg.ReplayArgs, "--search-replace-missing") {
		t.Fatalf("counted campaign added replacement switch: %v %v", cfg.ReplayArgs, err)
	}
}

func TestSearchProjectSizesTheCopyLacksAreNamed(t *testing.T) {
	input, err := readSearchProfile("testdata/mix/search-profile.json")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name  string
		items []int64
		want  [][]int
	}{
		{"every size of the profile", []int64{4784, 1907, 1178, 914, 622, 150, 0}, [][]int{{0}, {1}, {2}, {3}, {4}, {5}, {6}}},
		{"one project and an empty one", []int64{10000, 0}, [][]int{{0}, {0}, {0}, {0}, {0}, nil, {1}}},
	} {
		pools := &searchPools{Items: 10000}
		for i, items := range tc.items {
			pools.Projects = append(pools.Projects, searchProjectPool{Key: string(rune('A' + i)), Items: items})
		}
		for i, size := range input.Profile.Projects {
			if got := pools.projectMatch(size); !slices.Equal(got, tc.want[i]) {
				t.Errorf("%s: the size %s is met by the projects %v, want %v", tc.name, size.Size, got, tc.want[i])
			}
			if tc.want[i] == nil {
				if got := pools.nearestProject(size); !slices.Equal(got, []int{0}) {
					t.Errorf("%s: the absent size %s is replaced by the projects %v, want the one that holds items", tc.name, size.Size, got)
				}
			}
		}
	}
	pools := &searchPools{Items: 10000, Projects: []searchProjectPool{{Key: "ONLY", Items: 10000}}}
	for class := range 5 {
		for i := range 40 {
			pools.Terms[class] = append(pools.Terms[class], "lex"+strings.Repeat(string(rune('a'+class)), i+1))
		}
		pools.Projects[0].Keys[class] = []searchKey{{Text: "ONLY-" + string(rune('1'+class)), Class: class + 1}}
		pools.Projects[0].KeyCounts[class] = 1
	}
	sampler := &searchSampler{input: input, pools: pools, replaceMissing: true}
	ledger := newSearchLedger(input)
	r := rand.New(rand.NewPCG(37, 41))
	for range 10000 {
		d := sampler.draw(r, "one")
		ledger.observe(&d, false)
		ledger.observe(&d, true)
	}
	record := ledger.record(pools)
	var intended, offered, sent int64
	for _, row := range record.Projects {
		intended += row.Intended
		offered += row.Offered
		sent += row.Sent
		if !row.Mapped || row.CopyShare != 1 || row.ProductionShare <= 0 {
			t.Errorf("one-project size mapping is not disclosed: %+v", row)
		}
	}
	if intended != 10000 || offered != 10000 || sent != 10000 || len(record.Projects) != len(input.Profile.Projects) {
		t.Errorf("project size rows count %d/%d/%d across %d groups", intended, offered, sent, len(record.Projects))
	}
	if !strings.Contains(record.Qualification, "Every size group used the only project.") {
		t.Fatal("a one-project copy hides that every size group used the only project")
	}
}

func TestSearchPlanWithNoCopyCountsWhatTheProfileAsks(t *testing.T) {
	p, err := mixReplayPlanOf([]string{"-source", "mix", "-mix", mixFixtureFile, "-copy", copyFixtureFile, "-search-profile", "testdata/mix/search-profile.json", "-duration", "10m"})
	if err != nil {
		t.Fatal(err)
	}
	var searches int64
	for _, row := range p.Search.Counts {
		if row.Dimension == "form" {
			searches += row.Intended
		}
	}
	if searches == 0 || len(p.Search.Missing) != 0 {
		t.Errorf("a plan that reads no copy counts %d searches and names %d cells as missing from the copy, want some and none", searches, len(p.Search.Missing))
	}
}

func TestSearchRecordSaysWhenItsPoolsWereMade(t *testing.T) {
	input, err := readSearchProfile("testdata/mix/search-profile.json")
	if err != nil {
		t.Fatal(err)
	}
	made := &searchPools{Items: 10, Source: "a count", Projects: []searchProjectPool{{Key: "A", Items: 10}}}
	path := filepath.Join(t.TempDir(), "pools.json")
	if err := writeSearchPoolFile(path, made, "copy", "profile"); err != nil {
		t.Fatal(err)
	}
	read, err := readSearchPoolFile(path, "copy", "profile")
	if err != nil {
		t.Fatal(err)
	}
	const before = "before neighbour load and warm-up"
	if got := newSearchLedger(input).record(made).Qualification; strings.Contains(got, before) {
		t.Errorf("pools the driver counted itself are said to be made %s: %s", before, got)
	}
	if got := newSearchLedger(input).record(read).Qualification; !strings.Contains(got, before) {
		t.Errorf("pools of a prepared file are not said to be made %s: %s", before, got)
	}
}
