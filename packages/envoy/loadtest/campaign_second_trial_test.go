package main

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

const trialLater = 12 * 24 * time.Hour

type trialSecond struct {
	*testCampaign
	root string
	args []string
}

// newTrialSecond is the first campaign's start changed as the page says: the table holds shared-64 alone, twelve days after the snapshot.
func newTrialSecond(t *testing.T) *trialSecond {
	t.Helper()
	tc := newTestCampaign(t, nil)
	s := &trialSecond{testCampaign: tc, root: t.TempDir()}
	at := testCampaignSnapshot.Add(trialLater + time.Hour)
	tc.clock.at = at
	table := testShapeTable()
	table["shapes"] = slices.DeleteFunc(slices.Clone(table["shapes"].([]any)), func(v any) bool { return v.(map[string]any)["name"] != "shared-64" })
	table["ladders"] = map[string]any{"shared": []any{"db-custom-96-638976"}}
	limits := table["ladder_disk_limits"].(map[string]any)
	table["ladder_disk_limits"] = map[string]any{"db-custom-96-638976": limits["db-custom-96-638976"]}
	pairDir := writeCatalogTestSnapshots(t, "", testCatalogSnapshotAt(testCatalogNewer.Add(trialLater), 40), testCatalogSnapshotAt(testCatalogOlder.Add(trialLater), 10))
	pair, err := chooseCatalogPair(pairDir, at)
	if err != nil {
		t.Fatal(err)
	}
	s.args = append(dropFlags(tc.start, "-table", "-catalog-snapshots", "-neighbour-profile"),
		"-table", writeShapeTable(t, s.root, table), "-catalog-snapshots", pairDir,
		"-neighbour-profile", writeTestNeighbourProfile(t, filepath.Join(s.root, "profile.json"), testNeighbourProfile(neighbourSnapshotRefOf(pair.older), neighbourSnapshotRefOf(pair.newer))),
		"-accept-dump-reason", testDumpClaimReason, "-first-wave-waits", "shared-64")
	return s
}

func (s *trialSecond) report(t *testing.T, what string, err error) {
	t.Helper()
	t.Errorf("TRIAL %s: ended with %v", what, err)
}

func TestTrialSecondCampaignStarts(t *testing.T) {
	t.Parallel()
	s := newTrialSecond(t)
	err := s.run(s.args...)
	s.report(t, "the page's start", err)
	for _, j := range s.stateNow().Jobs {
		t.Errorf("TRIAL Job %s: role %s, copy %s, shape %s, kind %s, wave %d, state %s, created %s", j.Name, j.Role, j.Copy, j.Shape, j.Kind, j.Wave, j.State, stampUTC(j.CreatedAt))
		if j.Role == campaignRolePrepare {
			t.Errorf("TRIAL its arguments: %s", strings.Join(s.cluster.jobs[j.Name].args, " "))
		}
	}
	out := s.out.String()
	if len(out) > 30000 {
		out = out[:22000] + "\n[...]\n" + out[len(out)-8000:]
	}
	t.Errorf("TRIAL it printed:\n%s", out)
}

func TestTrialSecondCampaignRefuses(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		what string
		args func(s *trialSecond) []string
	}{
		{"no -accept-dump-reason", func(s *trialSecond) []string { return dropFlags(s.args, "-accept-dump-reason") }},
		{"no -first-wave-waits", func(s *trialSecond) []string { return dropFlags(s.args, "-first-wave-waits") }},
		{"the first's whole table", func(s *trialSecond) []string {
			return append(dropFlags(s.args, "-table"), "-table", argAfter(s.start, "-table"))
		}},
		{"the first's catalog snapshots and profile", func(s *trialSecond) []string {
			return append(dropFlags(s.args, "-catalog-snapshots", "-neighbour-profile"), "-catalog-snapshots", argAfter(s.start, "-catalog-snapshots"), "-neighbour-profile", argAfter(s.start, "-neighbour-profile"))
		}},
		{"new snapshots and the first's profile", func(s *trialSecond) []string {
			return append(dropFlags(s.args, "-neighbour-profile"), "-neighbour-profile", argAfter(s.start, "-neighbour-profile"))
		}},
		{"-first-alone of a shape that the table lacks", func(s *trialSecond) []string { return append(slices.Clone(s.args), "-first-alone", "prod-32") }},
		{"-first-alone shared-64", func(s *trialSecond) []string { return append(slices.Clone(s.args), "-first-alone", "shared-64") }},
		{"one calibration half", func(s *trialSecond) []string { return dropFlags(s.args, "-dry-run-alone") }},
		{"-keep-copy d1-c1", func(s *trialSecond) []string { return append(slices.Clone(s.args), "-keep-copy", "d1-c1") }},
		{"-keep-copy d1-cprepared", func(s *trialSecond) []string { return append(slices.Clone(s.args), "-keep-copy", "d1-cprepared") }},
		{"the ladder alone kept", func(s *trialSecond) []string {
			table := testShapeTable()
			table["shapes"] = slices.DeleteFunc(slices.Clone(table["shapes"].([]any)), func(v any) bool { return v.(map[string]any)["name"] != "shared-64" })
			return append(dropFlags(s.args, "-table"), "-table", writeShapeTable(t, t.TempDir(), table))
		}},
	} {
		s := newTrialSecond(t)
		err := s.run(c.args(s)...)
		jobs := 0
		if st, readErr := readCampaignState(s.state); readErr == nil {
			jobs = len(st.Jobs)
		}
		t.Errorf("TRIAL %s: %d Jobs, ended with %v", c.what, jobs, err)
	}
	s := newTrialSecond(t)
	first := s.run(s.args...)
	again := s.run(s.args...)
	t.Errorf("TRIAL the state folder of an earlier campaign: first %v, again %v", first, again)
}
