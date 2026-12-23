package main

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// testSeedStart is the dry run's start of tc on a seed: -seed-manifest, a replay manifest whose
// seed's snapshot, the end of its replay window, is weeks before the campaign's clock, and
// -seed-bucket, in place of the dump's flags.
func testSeedStart(t *testing.T, tc *testCampaign) (string, []string) {
	t.Helper()
	seed := writeRestoreTestSeedParts(t, []byte("a seed's dump"))
	start := dropFlags(testDryRunStart(tc.start), "-dump-bucket", "-dump-prefix", "-dump-snapshot")
	return seed.manifest, append(start, "-seed-manifest", seed.manifest, "-seed-bucket", restoreTestSeedBucket)
}

// The dry run on a seed makes both copies, the prepared copy and the A' copy, each by prepare's
// restore of the seed from the manifest the campaign keeps under its own name and the file store's
// bucket, and neither from a dump's prefix; no copy is void for the seed's snapshot, weeks before the
// restores, since no snapshot bounds a seed's copies.
func TestCampaignDryRunMakesBothCopiesFromTheSeed(t *testing.T) {
	tc := newTestCampaign(t, nil)
	manifest, start := testSeedStart(t, tc)
	if err := tc.run(start...); err != nil {
		t.Fatalf("the dry run on the seed ended with %v; it printed:\n%s", err, &tc.out)
	}
	want, err := os.ReadFile(manifest)
	if err != nil {
		t.Fatal(err)
	}
	st := tc.stateNow()
	var copies []string
	for _, j := range st.Jobs {
		if j.Role != campaignRolePrepare {
			continue
		}
		copies = append(copies, j.Copy)
		args := tc.cluster.jobs[j.Name].args
		kept := argAfter(args, "--seed-manifest")
		got, err := os.ReadFile(kept)
		if err != nil || !bytes.Equal(got, want) || filepath.Base(kept) != filepath.Base(manifest) ||
			argAfter(args, "--seed-bucket") != restoreTestSeedBucket || slices.Contains(args, "--dump-bucket") || slices.Contains(args, "--dump-prefix") {
			t.Errorf("the copy %s's prepare takes %v (its manifest read %v); want the seed's manifest under its own name and the bucket, and no dump's bucket or prefix", j.Copy, args, err)
		}
	}
	slices.Sort(copies)
	if !slices.Equal(copies, []string{tableCopyAPrime, tableCopyPrepared}) {
		t.Errorf("the dry run on the seed made the copies %v; want the prepared copy and the A' copy", copies)
	}
	if d := st.Dumps[0]; slices.ContainsFunc(d.Copies, func(cp *campaignCopy) bool { return cp.Dead != "" }) {
		t.Errorf("a copy of the seed died: %+v", d.Copies)
	}
}

// -seed-manifest is the dry run's alone, in place of the dump's flags, and needs its bucket: the
// counted campaign refuses it, and so does a start that gives it beside a dump's flag or without
// -seed-bucket, each before anything is made.
func TestCampaignRefusesTheSeedOutsideTheDryRun(t *testing.T) {
	for _, c := range []struct {
		name  string
		start func(tc *testCampaign, seedStart []string) []string
		names string
	}{
		{"the counted campaign", func(tc *testCampaign, seedStart []string) []string {
			return append(dropFlags(tc.start, "-dump-bucket", "-dump-prefix", "-dump-snapshot"), seedStart[len(seedStart)-4:]...)
		}, "-dry-run"},
		{"a dump's bucket beside it", func(tc *testCampaign, seedStart []string) []string {
			return append(seedStart, "-dump-bucket", "example-dumps", "-dump-prefix", "dumps/2026-12-20T06:00:00Z/", "-dump-snapshot", "2026-12-20T06:00:00Z")
		}, "-dump-bucket"},
		{"no bucket", func(_ *testCampaign, seedStart []string) []string { return dropFlags(seedStart, "-seed-bucket") }, "-seed-bucket"},
	} {
		t.Run(c.name, func(t *testing.T) {
			tc := newTestCampaign(t, nil)
			_, seedStart := testSeedStart(t, tc)
			err := tc.run(c.start(tc, seedStart)...)
			if err == nil || !strings.Contains(err.Error(), c.names) {
				t.Errorf("%s: the campaign answered %v; want a refusal naming %s", c.name, err, c.names)
			}
			if len(tc.cluster.creates) != 0 {
				t.Errorf("%s: the refused campaign made %v", c.name, tc.cluster.creates)
			}
		})
	}
}
