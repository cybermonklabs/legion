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
	pools := &searchPools{total: 10000, projects: []searchProjectPool{{key: "ONLY", items: 10000}}}
	for i := range 100 {
		pools.terms[4] = append(pools.terms[4], "term"+strings.Repeat("a", i+1))
	}
	pools.projects[0].keys[4] = []searchKey{{text: "ONLY-1", class: 5, lexemes: []string{"onli", "-1"}}}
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
