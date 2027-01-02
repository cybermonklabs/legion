package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func (c *recordsCluster) command(args ...string) (int, string) {
	c.t.Helper()
	var out, stderr bytes.Buffer
	code, _ := runLoadgen(append([]string{"campaign-records", "-namespace", "example", "-campaign", recordsTestCampaign}, args...), &out, &stderr)
	return code, out.String() + stderr.String()
}

func (c *recordsCluster) attempts(names ...string) {
	c.t.Helper()
	state := filepath.Join(c.t.TempDir(), "state")
	r := c.campaign(state)
	st := campaignState{Schema: campaignSchema, ID: recordsTestCampaign}
	for _, name := range names {
		st.Jobs = append(st.Jobs, &campaignJob{Name: name, Role: campaignRoleRecall, State: jobSucceeded, Fetched: true, Args: []string{campaignRoleRecall, "--check-claim", name + "-evidence"}})
		recordsTestWrite(c.t, filepath.Join(c.dir, "pvc."+name+"-evidence.json"), "persistentvolumeclaim/"+name+"-evidence\n", 0o644)
	}
	b, err := json.Marshal(st)
	if err != nil {
		c.t.Fatal(err)
	}
	recordsTestWrite(c.t, filepath.Join(state, campaignStateFile), string(b), 0o644)
	if err := r.save(); err != nil {
		c.t.Fatal(err)
	}
}

func (c *recordsCluster) disposed(attempt, phase string) string {
	c.t.Helper()
	journal := recallDispositionJournal{Schema: "recall-disposition-journal-v1", Phase: phase, ConfirmedAt: time.Date(2026, 12, 27, 0, 0, 0, 0, time.UTC),
		Attestation: recallDispositionAttestation{Identity: recallDispositionIdentity{Campaign: recordsTestCampaign, Namespace: "example", Attempt: attempt, Claim: attempt + "-evidence"}}}
	if phase == "published" {
		journal.Publication = &recallDispositionPublication{WorkerVerifiedRecord: true}
	}
	dir := c.t.TempDir()
	if err := writeIndentedJSON(filepath.Join(dir, "journal.json"), journal); err != nil {
		c.t.Fatal(err)
	}
	return dir
}

func (c *recordsCluster) has(name string) bool {
	_, err := os.Stat(filepath.Join(c.dir, name))
	return err == nil
}

func TestCampaignRecordsCopyOutAndChangeNothing(t *testing.T) {
	c := newRecordsCluster(t)
	state := filepath.Join(t.TempDir(), "state")
	c.campaign(state)
	pod := filepath.Join(c.dir, "pod."+recordsTestCampaign+"-records.json")
	held, blobs := c.read("root/manifest.json"), strings.Join(c.blobs(), " ")
	for _, running := range []bool{true, false} {
		if !running {
			if err := os.Remove(pod); err != nil {
				t.Fatal(err)
			}
		}
		out := filepath.Join(t.TempDir(), "copy")
		if code, text := c.command("-out", out); code != 0 {
			t.Fatalf("the copy ended %d: %s", code, text)
		}
		got, err := os.ReadFile(filepath.Join(out, campaignStateFile))
		want, wantErr := os.ReadFile(filepath.Join(state, campaignStateFile))
		if err != nil || wantErr != nil || !bytes.Equal(got, want) {
			t.Errorf("the copy holds %q (%v), want %q (%v)", got, err, want, wantErr)
		}
		if _, err := os.Stat(pod); (err == nil) != running {
			t.Errorf("with the pod running %t before, the copy left it %t", running, err == nil)
		}
	}
	if c.read("root/manifest.json") != held || strings.Join(c.blobs(), " ") != blobs {
		t.Error("the copy changed the claim")
	}
	if code, text := c.command("-out", state); code == 0 || !strings.Contains(text, "not empty") {
		t.Errorf("a copy into a directory that holds files ended %d: %s", code, text)
	}
	for _, args := range [][]string{nil, {"-out", state, "-delete"}, {"-out", state, "-disposed", state}} {
		if code, text := c.command(args...); code == 0 || !strings.Contains(text, "-") {
			t.Errorf("%v ended %d: %s", args, code, text)
		}
	}
}

func TestCampaignRecordsDeleteRefusesWhileAnAttemptClaimRemains(t *testing.T) {
	records, one, two := "pvc."+recordsTestCampaign+"-records.json", recordsTestCampaign+"-rc1", recordsTestCampaign+"-rc2"
	gone := func(c *recordsCluster, attempts ...string) {
		for _, a := range attempts {
			if err := os.Remove(filepath.Join(c.dir, "pvc."+a+"-evidence.json")); err != nil {
				c.t.Fatal(err)
			}
		}
	}
	for _, tc := range []struct {
		name  string
		args  func(*recordsCluster) []string
		names []string
	}{
		{"both claims retained", func(*recordsCluster) []string { return nil }, []string{one + "-evidence", two + "-evidence"}},
		{"one disposed", func(c *recordsCluster) []string {
			gone(c, one)
			return []string{"-disposed", c.disposed(one, "published")}
		}, []string{two + "-evidence"}},
		{"one gone with no record", func(c *recordsCluster) []string {
			gone(c, one, two)
			return []string{"-disposed", c.disposed(one, "published")}
		}, []string{two + "-evidence"}},
		{"a deletion not yet published", func(c *recordsCluster) []string {
			gone(c, one, two)
			return []string{"-disposed", c.disposed(one, "published"), "-disposed", c.disposed(two, "confirmed")}
		}, []string{two + "-evidence"}},
		{"a recorded claim that is still there", func(c *recordsCluster) []string {
			gone(c, one)
			return []string{"-disposed", c.disposed(one, "published"), "-disposed", c.disposed(two, "published")}
		}, []string{two + "-evidence"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newRecordsCluster(t)
			c.attempts(one, two)
			code, text := c.command(append([]string{"-delete"}, tc.args(c)...)...)
			if code == 0 || !c.has(records) || !c.has("root/manifest.json") || strings.Contains(c.read("log"), "delete --raw") {
				t.Fatalf("the delete ended %d and kept the claim %t: %s", code, c.has(records), text)
			}
			for _, want := range tc.names {
				if !strings.Contains(text, want) {
					t.Errorf("the refusal names no %s: %s", want, text)
				}
			}
			if len(tc.names) == 1 && strings.Contains(text, one+"-evidence") {
				t.Errorf("the refusal names the disposed claim: %s", text)
			}
		})
	}
	t.Run("every attempt disposed", func(t *testing.T) {
		c := newRecordsCluster(t)
		c.attempts(one, two)
		gone(c, one, two)
		other := "pvc.cffff-rc1-evidence.json"
		recordsTestWrite(t, filepath.Join(c.dir, other), "persistentvolumeclaim/cffff-rc1-evidence\n", 0o644)
		before := len(strings.Split(c.read("log"), "\n"))
		if code, text := c.command("-delete", "-disposed", c.disposed(one, "published"), "-disposed", c.disposed(two, "published")); code != 0 {
			t.Fatalf("the delete ended %d: %s", code, text)
		}
		if c.has(records) || c.has("pod."+recordsTestCampaign+"-records.json") || !c.has(other) {
			t.Error("the delete left the records' claim or pod, or took another claim")
		}
		for _, line := range strings.Split(c.read("log"), "\n")[before-1:] {
			if strings.Contains(line, " delete ") && !strings.Contains(line, recordsTestCampaign+"-records") {
				t.Errorf("the delete touched more than the records' claim and pod: %s", line)
			}
		}
		if options := c.read("delete-options"); !strings.Contains(options, `"uid":"uid-1"`) {
			t.Errorf("the claim's delete is not fenced by its UID: %s", options)
		}
	})
}
