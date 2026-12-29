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
