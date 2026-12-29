package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCampaignRefusesDifferentTopUpWithMatchingControl(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	c := &campaign{st: &campaignState{Config: campaignConfig{MixTopUpSHA256: "wanted"}}}
	j := &campaignJob{Name: "test-run", Dir: dir}
	for _, sha := range []string{"different", "wanted", ""} {
		var top *mixTopUpRecord
		if sha != "" {
			top = &mixTopUpRecord{SHA256: sha}
		}
		b, err := json.Marshal(summary{Mix: &mixRecord{TopUp: top}})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, summaryFileName), b, 0o600); err != nil {
			t.Fatal(err)
		}
		err = c.checkRunTopUp(j)
		if (err == nil) != (sha == "wanted") {
			t.Fatalf("recorded %q: %v", sha, err)
		}
		if err != nil && !strings.Contains(err.Error(), "test-run") {
			t.Fatal(err)
		}
	}
	c.st.Config.MixTopUpSHA256 = ""
	if err := c.checkRunTopUp(j); err != nil {
		t.Fatal(err)
	}
}
