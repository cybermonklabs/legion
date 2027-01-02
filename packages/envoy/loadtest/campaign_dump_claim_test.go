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

// The next dump of a campaign can be a scrubbed copy's, with its own claim, SHA-256 and reason.
func TestCampaignTakesAScrubbedDumpAsItsNextDump(t *testing.T) {
	t.Parallel()
	tc := newTestCampaign(t, nil)
	if err := tc.run(tc.start...); err != nil {
		t.Fatalf("the campaign ended with %v; it printed:\n%s", err, &tc.out)
	}
	sum, snapshot := strings.Repeat("cd", 32), stampUTC(tc.clock.now().Truncate(time.Second))
	next := []string{"-state", tc.state, "-resume", "-taken", "ep-32-cache", "-dump-claim", "next-dump", "-dump-prefix", "scrubbed-2", "-dump-snapshot", snapshot, "-title-check-accept", testTitleColumns}
	if err := tc.run(next...); err == nil || !strings.Contains(err.Error(), "-dump-claim and -dump-manifest-sha256 go together") {
		t.Errorf("a next dump on a claim with no SHA-256 ended with %v, want a refusal", err)
	}
	if err := tc.run(append(next, "-dump-manifest-sha256", sum, "-accept-dump-reason", testDumpClaimReason)...); err != nil {
		t.Fatalf("the campaign taken up on a claim's dump ended with %v; it printed:\n%s", err, &tc.out)
	}
	st := tc.stateNow()
	last := st.Dumps[len(st.Dumps)-1]
	if last.Claim != "next-dump" || last.ManifestSHA != sum || last.AcceptReason != testDumpClaimReason || last.Bucket != "" || len(last.Copies) == 0 {
		t.Fatalf("the campaign records its next dump as %+v, want the claim, its SHA-256, the reason, no bucket and a copy", last)
	}
	for _, j := range st.Jobs {
		if j.Role != campaignRolePrepare || j.Dump != last.Index {
			continue
		}
		if args := tc.cluster.jobs[j.Name].args; argAfter(args, "--dump-claim") != "next-dump" || argAfter(args, "--accept-dump") != snapshot || argAfter(args, "--dump-manifest-sha256") != sum {
			t.Errorf("the copy %s of the next dump takes %v, want the claim, its SHA-256 and the snapshot accepted", j.Copy, args)
		}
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

// A copy whose Job was made before the campaign is the campaign's own: its runs clone it, its life and its
// log begin where that Job's did, and no second one is paid for.
func TestCampaignTakesOverACopyMadeBeforeIt(t *testing.T) {
	t.Parallel()
	before := newTestCampaign(t, nil)
	if err := before.run(before.start...); err != nil {
		t.Fatalf("the campaign that made the copy ended with %v; it printed:\n%s", err, &before.out)
	}
	made := copyOfState(before.stateNow(), 1, tableCopyPrepared)
	tc := newTestCampaign(t, nil)
	job := &fakeCampaignJob{args: append(slices.Clone(before.cluster.jobs[made.Job].args), "--log-run", "i0002-77"), role: campaignRolePrepare, copy: made.Key,
		outcome: "pass", createdAt: tc.clock.now().Add(-20 * time.Hour).Truncate(time.Second), snapshot: testCampaignSnapshot}
	tc.cluster.jobs[made.Job] = job
	if err := tc.run(append(tc.start, "-copy-job", made.Job)...); err != nil {
		t.Fatalf("the campaign on a copy made before it ended with %v; it printed:\n%s", err, &tc.out)
	}
	st := tc.stateNow()
	took := jobOfName(st, made.Job)
	if took == nil || !took.CreatedAt.Equal(job.createdAt) || took.LogRun != "i0002-77" || argAfter(took.Args, "--delete-after") != argAfter(job.args, "--delete-after") {
		t.Fatalf("the campaign %s holds the copy's Job as %+v, want %s with its own making at %s, its number and its end", st.ID, took, made.Job, job.createdAt)
	}
	if slices.Contains(tc.cluster.creates, made.Job) {
		t.Errorf("the campaign made the Job %s again", made.Job)
	}
	if clones := testClonesOf(tc, copyOfState(st, 1, tableCopyPrepared).Instance); len(clones) == 0 {
		t.Errorf("no run cloned the copy that was taken over; the campaign made %v", tc.cluster.creates)
	}
}
