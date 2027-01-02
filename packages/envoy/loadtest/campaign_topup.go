package main

import (
	"fmt"
	"path/filepath"
)

func (c *campaign) checkRunTopUp(j *campaignJob) error {
	sum, found, err := readStepFile[summary](filepath.Join(j.Dir, summaryFileName), "summary", "a run summary", true)
	if err != nil || !found {
		return err
	}
	want := c.st.Config.MixTopUpSHA256
	got := ""
	if sum.Mix != nil && sum.Mix.TopUp != nil {
		got = sum.Mix.TopUp.SHA256
	}
	if got != want {
		return fmt.Errorf("the run %s records mix top-up SHA-256 %q, not the campaign's %q", j.Name, got, want)
	}
	return nil
}
