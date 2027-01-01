package main

import (
	"fmt"
	"path/filepath"
)

func (c *campaign) checkRunEditDocuments(j *campaignJob) error {
	sum, found, err := readStepFile[summary](filepath.Join(j.Dir, summaryFileName), "summary", "a run summary", true)
	if err != nil || !found {
		return err
	}
	want, got := c.st.Config.EditDocumentsSHA256, ""
	if sum.Mix != nil && sum.Mix.EditDocuments != nil {
		got = sum.Mix.EditDocuments.SHA256
	}
	if got != want {
		return fmt.Errorf("the run %s records edited documents of SHA-256 %q, not the campaign's %q", j.Name, got, want)
	}
	return nil
}
