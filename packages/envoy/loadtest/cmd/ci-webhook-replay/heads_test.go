package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAHeadOfTheWindowWithOnlyAJobStopsTheRun(t *testing.T) {
	t.Parallel()
	usual := []sentLine{
		{Event: "workflow_job", Repo: "org/window", HeadSHA: "a"}, {Event: "check_run", Repo: "org/window", HeadSHA: "a"},
		{Event: "workflow_job", Repo: "org/other", HeadSHA: "a"}, {Event: "status"},
	}
	for name, row := range map[string]struct {
		sent   []sentLine
		counts jobsOnlyHeads
		want   string
	}{
		"one outside the window": {usual, jobsOnlyHeads{Heads: 2, OnlyJobs: 1, OutsideWindow: 1}, ""},
		"one in the window": {append([]sentLine{{Event: "workflow_job", Repo: "org/window", HeadSHA: "b"}}, usual...),
			jobsOnlyHeads{Heads: 3, OnlyJobs: 2, InWindow: 1, OutsideWindow: 1}, "1 heads of the merge window got only a job"},
		"one whose only other event was refused": {append([]sentLine{{Event: "workflow_job", Repo: "org/window", HeadSHA: "b"}, {Event: "check_run", Repo: "org/window", HeadSHA: "b", BadSignature: true}}, usual...),
			jobsOnlyHeads{Heads: 3, OnlyJobs: 2, InWindow: 1, OutsideWindow: 1}, "1 heads of the merge window got only a job"},
		"nothing sent": {[]sentLine{{Event: "status"}}, jobsOnlyHeads{}, "the sent files name no head"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			args := []string{"-window", filepath.Join(dir, "repositories.txt")}
			if err := os.WriteFile(args[1], []byte("org/window\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			for i, part := range [][]sentLine{row.sent[:1], row.sent[1:]} {
				var lines strings.Builder
				for _, line := range part {
					if err := json.NewEncoder(&lines).Encode(line); err != nil {
						t.Fatal(err)
					}
				}
				path := filepath.Join(dir, []string{"first.jsonl", "second.jsonl"}[i])
				if err := os.WriteFile(path, []byte(lines.String()), 0o644); err != nil {
					t.Fatal(err)
				}
				args = append(args, path)
			}
			var printed strings.Builder
			err := countJobsOnlyHeads(args, &printed)
			if (err == nil) != (row.want == "") || err != nil && !strings.Contains(err.Error(), row.want) {
				t.Fatalf("heads returns %v, want an error with %q", err, row.want)
			}
			var got jobsOnlyHeads
			if err := json.Unmarshal([]byte(printed.String()), &got); err != nil {
				t.Fatal(err)
			}
			got.Why = ""
			if got != row.counts {
				t.Errorf("heads counts %+v, want %+v", got, row.counts)
			}
		})
	}
}

func TestASentDeliveryNamesItsRepositoryAndHead(t *testing.T) {
	t.Parallel()
	for _, event := range []string{"check_run", "check_suite", "workflow_job"} {
		d, err := headsFrom(4, 0).vary(delivery{Event: event, Body: []byte(`{"repository":{"full_name":"Org/Window"},"` + event + `":{"id":1,"head_sha":"old"}}`)})
		if err != nil {
			t.Fatal(err)
		}
		if sha := jsonField(t, d.Body, event, "head_sha"); d.Repo != "org/window" || d.HeadSHA != sha || sha == "old" {
			t.Errorf("a %s names the repository %q and the head %q, want org/window and the %q of its body", event, d.Repo, d.HeadSHA, sha)
		}
	}
}
