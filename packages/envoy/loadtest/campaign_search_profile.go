package main

import (
	"fmt"
	"path/filepath"
)

func (c *campaign) checkRunSearchProfile(j *campaignJob) error {
	sum, found, err := readStepFile[summary](filepath.Join(j.Dir, summaryFileName), "summary", "a run summary", true)
	if err != nil || !found {
		return err
	}
	want, got := c.st.Config.SearchProfileSHA256, ""
	if sum.Mix != nil && sum.Mix.Search != nil && sum.Mix.Search.Input != nil {
		got = sum.Mix.Search.Input.SHA256
	}
	if got != want {
		return fmt.Errorf("the run %s records search profile SHA-256 %q, not the campaign's %q", j.Name, got, want)
	}
	return nil
}

func configureCampaignSearchReplacement(cfg *campaignConfig) error {
	enabled := false
	for _, arg := range cfg.ReplayArgs {
		if arg == "--search-replace-missing" || arg == "--search-replace-missing=true" {
			enabled = true
		}
	}
	if enabled && !cfg.DryRun {
		return fmt.Errorf("--search-replace-missing is refused for a counted campaign; only -dry-run may replace unavailable search classes or project groups")
	}
	if cfg.DryRun && !enabled && argAfterFlag(cfg.ReplayArgs, "--search-profile") != "" {
		cfg.ReplayArgs = append(cfg.ReplayArgs, "--search-replace-missing")
	}
	return nil
}
