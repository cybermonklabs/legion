package main

// main-record publishes the flaky-test record the merge bot reads: main-record.json, version 1,
// the projection of the newest publishable main-confirmed.json of the daily reading on main.
//
// The bot's reader takes the publication of .github/workflows/ci-main-record.yaml on main with the
// highest read_through, an equal read_through going to the higher artifact id, and admits nothing
// from a record that is not complete. This program selects its evidence the same way, from the
// main-confirmed artifacts of .github/workflows/ci-test-daily.yaml on main, and publishes:
//   - confirmed_flaky: empty. A row there permits a retry, and a confirmation permits one only once
//     a private record names its owner and its issue, which no part of this program keeps yet. The
//     confirmations themselves are in the published main-confirmed.json.
//   - confirmed_cases: empty. No browser case is confirmed yet, so no case retry is admitted.
//   - failing_on_main: the evidence's failures at main's key, each with its earliest run.
// Evidence a record cannot be made from (a rehearsal's, a control's, one whose failures window is
// not the last 24 hours, one of a run that did not succeed) is passed over: only a dry run, from a
// local file, takes it.

import (
	"cmp"
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"time"

	gh "github.com/sjawhar/legion/tools/bazelci/github"
)

// The publisher's own workflow and artifact.
const (
	recordWorkflow = ".github/workflows/ci-main-record.yaml"
	recordMember   = "main-record.json"
)

type mainRecord struct {
	Version     int       `json:"version"`
	Repository  string    `json:"repository"`
	ReadFrom    time.Time `json:"read_from"`
	ReadThrough time.Time `json:"read_through"`
	Complete    bool      `json:"complete"`
	// Invocations counts the invocations the evidence's readings read, and Skipped, Unreadable and
	// Foreign the sources it names that complete does not wait for (evidence.Complete), so that a
	// week whose sources were mostly skipped or unreadable shows in the record.
	Invocations int `json:"invocations"`
	Skipped     int `json:"skipped"`
	Unreadable  int `json:"unreadable"`
	Foreign     int `json:"foreign"`
	// ConfirmedFlaky and ConfirmedCases stay empty: see the file's comment.
	ConfirmedFlaky []struct{}      `json:"confirmed_flaky"`
	ConfirmedCases []struct{}      `json:"confirmed_cases"`
	FailingOnMain  []recordFailure `json:"failing_on_main"`
	// Evidence names the main-confirmed artifact the record projects.
	Evidence recordSource `json:"evidence"`
}

type recordFailure struct {
	Target   string `json:"target"`
	InputKey string `json:"input_key"`
	SinceRun int64  `json:"since_run"`
}

// recordSource is the evidence artifact and its producer's run and attempt.
type recordSource struct {
	Artifact  int64     `json:"artifact"`
	CreatedAt time.Time `json:"created_at"`
	Run       int64     `json:"run"`
	Attempt   int       `json:"attempt"`
	// DryRun is set on a record made from a local file, which no workflow publishes.
	DryRun bool `json:"dry_run,omitempty"`
}

func mainRecordCommand(ctx context.Context, args []string) (int, error) {
	flags := flag.NewFlagSet("main-record", flag.ContinueOnError)
	repository := flags.String("repository", os.Getenv("GITHUB_REPOSITORY"), "owner/name of the repository")
	out := flags.String("out", "", "directory to write main-record.json and summary.md into")
	evidenceFile := flags.String("evidence", "", "a dry run: project this main-confirmed.json, which may be a rehearsal's or a control's, instead of the published evidence")
	createdAt := flags.String("evidence-created-at", "", "a dry run: the evidence's publication time, RFC 3339")
	run := flags.Int64("evidence-run", 0, "a dry run: the run that published the evidence")
	attempt := flags.Int("evidence-attempt", 0, "a dry run: that run's attempt")
	if err := flags.Parse(args); err != nil {
		return 2, err
	}
	if flags.NArg() != 0 || *out == "" || *repository == "" {
		return 2, fmt.Errorf("main-record takes --out, --repository and no arguments")
	}
	if err := os.MkdirAll(*out, 0o755); err != nil {
		return 1, err
	}
	var ev evidence
	var src recordSource
	if *evidenceFile != "" {
		at, err := time.Parse(time.RFC3339, *createdAt)
		if err != nil || *run <= 0 || *attempt < 1 {
			return 2, fmt.Errorf("a dry run takes --evidence-created-at (RFC 3339), --evidence-run and --evidence-attempt")
		}
		if err := readJSON(*evidenceFile, &ev); err != nil {
			return 1, err
		}
		src = recordSource{CreatedAt: at.UTC(), Run: *run, Attempt: *attempt, DryRun: true}
	} else {
		if ref, want := os.Getenv("GITHUB_WORKFLOW_REF"), *repository+"/"+recordWorkflow+"@refs/heads/main"; os.Getenv("GITHUB_REF") != "refs/heads/main" || ref != want {
			return 2, fmt.Errorf("main-record publishes from %s alone; this is %q", want, ref)
		}
		token := os.Getenv("GITHUB_TOKEN")
		if token == "" {
			return 2, fmt.Errorf("main-record reads with GITHUB_TOKEN, which is empty")
		}
		client := gh.NewClient(gh.DefaultAPI(), *repository, token)
		scratch, err := os.MkdirTemp("", "ci-test-results-main-record-")
		if err != nil {
			return 1, err
		}
		defer os.RemoveAll(scratch)
		found, err := newestEvidence(ctx, client, scratch)
		if err != nil {
			return 1, err
		}
		ev = *found.value
		src = recordSource{Artifact: found.artifact.ID, CreatedAt: found.artifact.CreatedAt, Run: found.producer.ID, Attempt: found.producer.RunAttempt}
	}
	if ev.Version != evidenceVersion || ev.Repository != *repository {
		return 1, fmt.Errorf("the evidence is version %d of %s, and the record projects version %d of %s", ev.Version, ev.Repository, evidenceVersion, *repository)
	}
	if !ev.ReadThrough.After(ev.ReadFrom) || ev.ReadThrough.After(src.CreatedAt) {
		return 1, fmt.Errorf("the evidence reads %s..%s and was published at %s: its cutoff must follow its start and precede its publication", ev.ReadFrom, ev.ReadThrough, src.CreatedAt)
	}
	record := project(&ev, src)
	if err := writeJSON(filepath.Join(*out, recordMember), record); err != nil {
		return 1, err
	}
	summary := fmt.Sprintf("## main-record\n\nFrom evidence artifact %d of run %d attempt %d (%s), reading %s to %s. Complete: %v, with %d invocations read, %d skipped, %d unreadable and %d foreign. %d failing on main. "+
		"The evidence confirms %d flaky targets at main's key; the record permits no retry until a confirmation names its owner.\n",
		src.Artifact, src.Run, src.Attempt, src.CreatedAt.Format(time.RFC3339), ev.ReadFrom.Format(time.RFC3339), ev.ReadThrough.Format(time.RFC3339),
		record.Complete, record.Invocations, record.Skipped, record.Unreadable, record.Foreign, len(record.FailingOnMain), len(ev.Entries))
	if err := writePrivate(filepath.Join(*out, "summary.md"), []byte(summary)); err != nil {
		return 1, err
	}
	fmt.Print(summary)
	return 0, nil
}

// project is the record of the evidence src published.
func project(ev *evidence, src recordSource) mainRecord {
	r := mainRecord{Version: 1, Repository: ev.Repository, ReadFrom: ev.ReadFrom, ReadThrough: ev.ReadThrough, Complete: ev.Complete,
		Skipped: len(ev.Skipped), Unreadable: len(ev.Unreadable), Foreign: len(ev.Foreign),
		ConfirmedFlaky: []struct{}{}, ConfirmedCases: []struct{}{}, FailingOnMain: []recordFailure{}, Evidence: src}
	for _, i := range ev.Intervals {
		r.Invocations += i.Invocations
	}
	for _, f := range ev.FailingOnMain {
		r.FailingOnMain = append(r.FailingOnMain, recordFailure{Target: f.Target, InputKey: f.InputKey, SinceRun: f.SinceRun})
	}
	return r
}

// publication is one decoded evidence artifact and the run that produced it.
type publication struct {
	artifact gh.Artifact
	producer *gh.Run
	value    *evidence
}

// publishable says why a record cannot be made from the evidence, or "".
func publishable(producer *gh.Run, ev *evidence) string {
	switch {
	case producer.Status != "completed" || producer.Conclusion != "success":
		return fmt.Sprintf("its run did not succeed (%s %s)", producer.Status, producer.Conclusion)
	case ev.Rehearsal != nil || ev.Control != "":
		return "it is a rehearsal's or a control's"
	case ev.ReadThrough.Sub(ev.FailuresFrom) != 24*time.Hour:
		return fmt.Sprintf("it confirms from the failures of %s, a diagnosis: a record confirms from the last 24 hours' alone", ev.ReadThrough.Sub(ev.FailuresFrom))
	}
	return ""
}

// newestEvidence selects, among the main-confirmed artifacts of the daily workflow on main of this
// repository that a record can be made from, the one whose read_through is highest, an equal
// cutoff going to the higher artifact id: the selection the merge bot's reader makes of records.
// It reads newest first and stops at an artifact made before the highest cutoff it read, which no
// later cutoff can come from. An artifact it cannot read that could hold a higher cutoff fails the
// selection.
func newestEvidence(ctx context.Context, client *gh.Client, scratch string) (publication, error) {
	artifacts, err := client.NamedArtifacts(ctx, evidenceArtifact)
	if err != nil {
		return publication{}, err
	}
	slices.SortFunc(artifacts, func(a, b gh.Artifact) int { return cmp.Or(b.CreatedAt.Compare(a.CreatedAt), cmp.Compare(b.ID, a.ID)) })
	var best publication
	runs := map[int64]*gh.Run{}
	for _, a := range artifacts {
		if best.value != nil && a.CreatedAt.Before(best.value.ReadThrough) {
			break
		}
		if a.WorkflowRun.HeadBranch != "main" || a.WorkflowRun.RepositoryID != a.WorkflowRun.HeadRepositoryID {
			continue
		}
		run, held := runs[a.WorkflowRun.ID]
		if !held {
			if run, err = client.Run(ctx, a.WorkflowRun.ID); err != nil {
				return publication{}, fmt.Errorf("the producer of %s artifact %d: %w", evidenceArtifact, a.ID, err)
			}
			runs[a.WorkflowRun.ID] = run
		}
		if run.Path != dailyWorkflow || run.HeadBranch != "main" || run.Fork() {
			continue
		}
		if a.Expired {
			return publication{}, fmt.Errorf("%s artifact %d, which could hold a later cutoff, is expired", evidenceArtifact, a.ID)
		}
		v := new(evidence)
		if err := readArtifactJSON(ctx, client, scratch, a, evidenceMember, v); err != nil {
			return publication{}, fmt.Errorf("%s artifact %d: %w", evidenceArtifact, a.ID, err)
		}
		if v.ReadThrough.IsZero() || v.ReadThrough.After(a.CreatedAt) {
			return publication{}, fmt.Errorf("%s artifact %d reads through %s, which is not before its upload at %s", evidenceArtifact, a.ID, v.ReadThrough, a.CreatedAt)
		}
		if reason := publishable(run, v); reason != "" {
			fmt.Printf("main-record: passing over %s artifact %d: %s\n", evidenceArtifact, a.ID, reason)
			continue
		}
		if best.value == nil || v.ReadThrough.After(best.value.ReadThrough) || v.ReadThrough.Equal(best.value.ReadThrough) && a.ID > best.artifact.ID {
			best = publication{artifact: a, producer: run, value: v}
		}
	}
	if best.value == nil {
		return publication{}, errors.New("no " + evidenceArtifact + " artifact of " + dailyWorkflow + " on main that a record can be made from")
	}
	return best, nil
}
