package main

import (
	"slices"
	"strings"
	"testing"
	"time"
)

const testDumpClaimReason = "the month's one dump; this is the dump of its scrubbed copy"

// Each copy of a campaign on the dump of a scrubbed copy takes the claim, the dump's folder, its manifest's
// SHA-256 and the exception for the first dump's snapshot, whole to its fraction of a second, and no bucket.
func TestCampaignCopiesTakeTheClaimOfAScrubbedDump(t *testing.T) {
	t.Parallel()
	tc := newTestCampaign(t, nil)
	sum := strings.Repeat("ab", 32)
	at := testCampaignSnapshot.Add(475791 * time.Microsecond)
	start := append(dropFlags(tc.start, "-dump-bucket", "-dump-prefix", "-dump-snapshot"), "-dump-claim", "one-dump", "-dump-prefix", "scrubbed-1",
		"-dump-manifest-sha256", sum, "-dump-snapshot", at.Format(time.RFC3339Nano), "-accept-dump-reason", testDumpClaimReason)
	if err := tc.run(start...); err != nil {
		t.Fatalf("the campaign on a claim's dump ended with %v; it printed:\n%s", err, &tc.out)
	}
	prepared := 0
	for _, j := range tc.stateNow().Jobs {
		if j.Role != campaignRolePrepare {
			continue
		}
		prepared++
		args := tc.cluster.jobs[j.Name].args
		for flag, want := range map[string]string{"--dump-claim": "one-dump", "--dump-prefix": "scrubbed-1", "--dump-manifest-sha256": sum,
			"--accept-dump": at.UTC().Format(time.RFC3339Nano), "--accept-dump-reason": testDumpClaimReason} {
			if got := argAfter(args, flag); got != want {
				t.Errorf("the copy %s's prepare takes %s %q, want %q", j.Copy, flag, got, want)
			}
		}
		if slices.Contains(args, "--dump-bucket") {
			t.Errorf("the copy %s's prepare takes a bucket beside the claim: %v", j.Copy, args)
		}
	}
	if prepared == 0 {
		t.Error("the campaign made no copy")
	}
}

func TestCampaignRefusesAHalfNamedDump(t *testing.T) {
	t.Parallel()
	sum := strings.Repeat("ab", 32)
	for _, c := range []struct {
		name  string
		extra []string
		drop  []string
		names string
	}{
		{"two places", []string{"-dump-claim", "one-dump", "-dump-manifest-sha256", sum}, nil, "-dump-bucket and -dump-claim are two places of one dump"},
		{"a claim with no SHA-256", []string{"-dump-claim", "one-dump"}, []string{"-dump-bucket"}, "-dump-claim and -dump-manifest-sha256 go together"},
		{"a SHA-256 with no claim", []string{"-dump-manifest-sha256", sum}, nil, "-dump-claim and -dump-manifest-sha256 go together"},
		{"a short SHA-256", []string{"-dump-claim", "one-dump", "-dump-manifest-sha256", sum[1:]}, []string{"-dump-bucket"}, "is not 64 lower-case hex digits"},
		{"a claim with no folder", []string{"-dump-claim", "one-dump", "-dump-manifest-sha256", sum}, []string{"-dump-bucket", "-dump-prefix"}, "go together: the dump's bucket or claim, prefix and snapshot"},
		{"an empty reason", []string{"-accept-dump-reason", " "}, nil, "-accept-dump-reason is one line of text"},
		{"a reason of two lines", []string{"-accept-dump-reason", "a\nb"}, nil, "-accept-dump-reason is one line of text"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			tc := newTestCampaign(t, nil)
			err := tc.run(append(dropFlags(tc.start, c.drop...), c.extra...)...)
			if err == nil || !strings.Contains(err.Error(), c.names) {
				t.Errorf("the campaign answered %v, want a refusal naming %q", err, c.names)
			}
			if len(tc.cluster.creates) != 0 {
				t.Errorf("the refused campaign made %v", tc.cluster.creates)
			}
		})
	}
}
