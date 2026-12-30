package main

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestCampaignRefusesARunWhoseFilesOneConfigMapCannotHold(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		mix     int
		refused bool
	}{
		{name: "files that fit", mix: 700 << 10},
		{name: "files that do not fit", mix: 1000 << 10, refused: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := newTestCampaign(t, nil)
			mix := filepath.Join(t.TempDir(), "mix.json")
			if err := os.WriteFile(mix, bytes.Repeat([]byte(" "), tc.mix), 0o600); err != nil {
				t.Fatal(err)
			}
			args, err := json.Marshal([]string{"--mix", mix, "--rate-multiple", "10", "--session-multiple", "10", "--mix-hour", "peak"})
			if err != nil {
				t.Fatal(err)
			}
			replay := filepath.Join(t.TempDir(), "replay-args.json")
			if err := os.WriteFile(replay, args, 0o600); err != nil {
				t.Fatal(err)
			}
			err = c.run(append(dropFlags(c.start, "-replay-args"), "-replay-args", replay)...)
			if !tc.refused {
				if err != nil || len(c.cluster.creates) == 0 {
					t.Fatalf("a campaign whose runs' files fit ended with %v and made %v", err, c.cluster.creates)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), "mix.json 1024000 bytes") || !strings.Contains(err.Error(), "ConfigMap") || len(c.cluster.creates) != 0 {
				t.Errorf("a campaign whose run's files do not fit ended with %v and made %v, want it refused naming the mix before any create", err, c.cluster.creates)
			}
		})
	}
}

const (
	testHandedOver = "steps/prewarm-stop/prewarm-rate-stop.json"
	testOwnFile    = "search-records.csv"
)

// handedOverCluster gives the log of prod-32's first run once it ended as Cloud Logging does: a file of
// its steps' own and the files that it handed over beside them, framed under its Job's name, of which the
// file lacks misses a chunk at the first short reads.
type handedOverCluster struct {
	*fakeCampaignCluster
	run    string
	record []byte
	lacks  string
	short  int
	reads  int
}

func (h *handedOverCluster) Fetch(ctx context.Context, name string, from, to time.Time, dir string) error {
	if err := h.fakeCampaignCluster.Fetch(ctx, name, from, to, dir); err != nil {
		return err
	}
	j := h.jobs[name]
	if j.role != campaignRoleShape || j.shape != "prod-32" || j.kind != shapeKindFirst || !j.ended {
		return nil
	}
	if h.run = cmp.Or(h.run, name); h.run != name {
		return nil
	}
	h.reads++
	tree := h.t.TempDir()
	var framed bytes.Buffer
	for file, b := range map[string][]byte{testHandedOver: h.record, testOwnFile: h.record, "steps/files.json": []byte("{}\n")} {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(tree, file)), 0o700); err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(tree, file), b, 0o600); err != nil {
			return err
		}
		if err := frameStepFile(&framed, tree, name, file); err != nil {
			return err
		}
	}
	lines := strings.Split(strings.TrimRight(framed.String(), "\n"), "\n")
	if h.reads <= h.short {
		lines = slices.DeleteFunc(lines, func(line string) bool { return strings.Contains(line, " "+h.lacks+" 2/") })
	}
	srv := httptest.NewServer(&fakeJobLogging{lines: lines, at: from})
	defer srv.Close()
	return jobFilesFetchCommand(ctx, []string{"-project", cloudsqlTestProject, "-namespace", "example-namespace", "-job", name, "-run", name,
		"-from", stampUTC(from), "-to", stampUTC(to), "-out", dir, "-logging-api", srv.URL}, cloudsqlTestTokens, loggingPacing{})
}

// TestCampaignStoresWhatARunHandedOver: the files that a run handed over reach the campaign's records
// volume byte for byte, below the run's directory. The campaign reads a failed run's log again while a file
// of it is not whole, and a good run's while a file of its steps' own is not; at the bound of its reads it
// goes on with what came of a failed run, whose failure names what did not. A good run waits for no file
// that it handed over beside its steps' own, and a judged run keeps its record through each read.
//
//nolint:paralleltest // it sends on http.DefaultTransport (fetchJobFiles in job_files.go), whose idle connections another test's httptest.Server.Close closes.
func TestCampaignStoresWhatARunHandedOver(t *testing.T) {
	for _, tc := range []struct {
		name, outcome, lacks string
		short, reads         int
		stored               bool
	}{
		{name: "a failed run's log that is whole late", outcome: "job-fails", lacks: testHandedOver, short: 2, reads: 3, stored: true},
		{name: "a failed run's log that is never whole", outcome: "job-fails", lacks: testHandedOver, short: campaignFetchReads, reads: campaignFetchReads},
		{name: "a good run's log that lacks a file handed over", lacks: testHandedOver, short: campaignFetchReads, reads: 1},
		{name: "a good run's log that is whole late", lacks: testOwnFile, short: 2, reads: 3, stored: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newTestCampaign(t, map[string][]string{"prod-32/first": {tc.outcome}})
			kube := &handedOverCluster{fakeCampaignCluster: c.cluster, record: bytes.Repeat([]byte("one session's reads\n"), 9000), lacks: tc.lacks, short: tc.short}
			err := c.runOn(kube, c.tools, c.start...)
			jobs := c.stateNow().Jobs
			run := jobs[slices.IndexFunc(jobs, func(j *campaignJob) bool { return j.Name == kube.run })]
			if kube.reads != tc.reads || !run.Fetched || tc.outcome == "" && err != nil {
				t.Fatalf("the run's log was read %d times and taken as read %v, want %d reads; the campaign ended with %v:\n%s", kube.reads, run.Fetched, tc.reads, err, &c.out)
			}
			rel, err := filepath.Rel(c.state, run.Dir)
			if err != nil {
				t.Fatal(err)
			}
			stored := c.records.files(t)
			if got, ok := stored[filepath.ToSlash(filepath.Join(rel, tc.lacks))]; ok != tc.stored || tc.stored && !bytes.Equal(got, kube.record) {
				t.Errorf("the records volume holds %d bytes of %s (%v), want the %d of the run's log: %v", len(got), tc.lacks, ok, len(kube.record), tc.stored)
			}
			if _, ok := stored[filepath.ToSlash(filepath.Join(rel, "steps/files.json"))]; !ok {
				t.Errorf("the records volume lacks the list of the files that the run handed over: its failure is %q", run.Failure)
			}
			said := map[string]string{"job-fails": run.Failure, "": c.out.String()}[tc.outcome]
			if named := strings.Contains(said, tc.lacks+": chunk 2"); named == tc.stored {
				t.Errorf("the campaign says %q of the run, want the file that is not whole named there: %v", said, !tc.stored)
			}
		})
	}
}

// TestCampaignDryRunFailsWhereARunLacksARestartsEvidence: a dry run needs of each shape one run that
// holds the record of every restart step, whatever its measured hour's verdict; its result names each file
// that a run did not keep as missing, or as not applicable and why.
func TestCampaignDryRunFailsWhereARunLacksARestartsEvidence(t *testing.T) {
	t.Parallel()
	const skipped = "the hub's store left cannot hold the step prewarm-restart-2"
	for _, tc := range []struct {
		name, shape, outcome string
		fetched              func(t *testing.T, dir string)
		fails, posts, lacks  []string
	}{
		{name: "its Job ended after the measured step", shape: "alone-32", outcome: "ends-after-measured",
			fails: []string{"missing verbs.json, shape.json, related-checks.json,", "prewarm-restart.json", "BackoffLimitExceeded"},
			posts: []string{"missing verbs.json, shape.json, related-checks.json, round-trip-after.json, server-speed.json, network-limit.json, kept-lines.json, kept-lines.jsonl.gz, prewarm-restart.json"},
			lacks: []string{shapeRecordFile, afterHourFile, "prewarm-restart.json"}},
		{name: "a restart step was skipped", shape: "ep-32-cache", outcome: "swap-first",
			fetched: func(t *testing.T, dir string) {
				if err := os.Remove(filepath.Join(dir, "prewarm-restart-2.json")); err != nil {
					t.Error(err)
				}
				rec, _, err := readStepFile[map[string]any](filepath.Join(dir, shapeRecordFile), "record", "a record", false)
				if err != nil {
					t.Error(err)
					return
				}
				rec["prewarm_steps"] = []any{map[string]any{"step": "prewarm-stop"}, map[string]any{"step": "prewarm-restart"},
					map[string]any{"step": "prewarm-restart-2", "skipped": true, "skip_reason": skipped}}
				if err := writeIndentedJSON(filepath.Join(dir, shapeRecordFile), rec); err != nil {
					t.Error(err)
				}
			},
			fails: []string{"prewarm-restart-2.json (" + skipped + ")"},
			posts: []string{"missing round-trip-after.json, server-speed.json, network-limit.json, kept-lines.jsonl.gz; not applicable prewarm-restart-2.json (" + skipped + ")"},
			lacks: []string{"prewarm-restart-2.json"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := newTestCampaign(t, map[string][]string{"n4-48-inrow/first": {"swap-first"}, tc.shape + "/first": {tc.outcome}})
			kube := &hookedCampaignCluster{fakeCampaignCluster: c.cluster, fetched: func(name, dir string) {
				if j := c.cluster.jobs[name]; tc.fetched != nil && j.shape == tc.shape && j.role == campaignRoleShape && j.ended {
					tc.fetched(t, dir)
				}
			}}
			err := c.runOn(kube, c.tools, testDryRunStart(c.start)...)
			run := jobOfState(c.stateNow(), tc.shape, shapeKindFirst)
			for _, want := range append(tc.fails, "the dry run fails", run.Name) {
				if err == nil || !strings.Contains(err.Error(), want) {
					t.Errorf("the dry run ended with %v, want it to fail naming %q; it printed:\n%s", err, want, &c.out)
				}
			}
			reports := c.stateNow().Reports
			decision := reportDecision(t, reports[len(reports)-1])
			for _, want := range append(tc.lacks, "not complete", tc.shape) {
				if !strings.Contains(decision, want) {
					t.Errorf("the last report's decision is %q, want it to name %q", decision, want)
				}
			}
			if strings.Contains(decision, "not run yet") {
				t.Errorf("the last report's decision is %q, though every Job has ended", decision)
			}
			result, err := os.ReadFile(filepath.Join(c.state, campaignResultFile))
			if err != nil {
				t.Fatal(err)
			}
			for _, want := range tc.posts {
				if !strings.Contains(string(result), "- "+run.Name+" ("+run.what()+"): "+want) {
					t.Errorf("%s does not say of the run %s %q:\n%s", campaignResultFile, run.Name, want, result)
				}
			}
		})
	}
}
