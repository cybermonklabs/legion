package main

// main-record publishes the flaky-test record the merge bot reads: main-record.json, version 1,
// the projection of the newest main-confirmed.json of the daily reading on main.
//
// The bot's reader takes the publication of .github/workflows/ci-main-record.yaml on main with the
// highest read_through, an equal read_through going to the higher artifact id, and admits nothing
// from a record that is not complete. This program selects its evidence the same way, from the
// main-confirmed artifacts of .github/workflows/ci-test-daily.yaml on main, and publishes:
//   - confirmed_flaky: one row for each target and key the evidence confirms, with its witnesses'
//     runs and attempts, and excluded_runs holding both witness runs and the key row's run. Its
//     confirmation is the publication of the evidence: the evidence artifact's created_at, and its
//     producer's run and attempt; a row the previous record held at the same target and key keeps
//     that record's earlier confirmation, so repeated publication keeps one identity.
//   - confirmed_cases: empty. No browser case is confirmed yet, so no case retry is admitted.
//   - failing_on_main: the evidence's failures at main's key, each with its earliest run.
// A rehearsal's or a control's evidence is refused: only a dry run, from a local file, takes it.

import (
	"cmp"
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	gh "github.com/sjawhar/legion/tools/bazelci/github"
)

// The publisher's own workflow and artifact.
const (
	recordWorkflow = ".github/workflows/ci-main-record.yaml"
	recordArtifact = "main-record"
	recordMember   = "main-record.json"
)

type mainRecord struct {
	Version        int             `json:"version"`
	Repository     string          `json:"repository"`
	ReadFrom       time.Time       `json:"read_from"`
	ReadThrough    time.Time       `json:"read_through"`
	Complete       bool            `json:"complete"`
	ConfirmedFlaky []flakyTarget   `json:"confirmed_flaky"`
	ConfirmedCases []struct{}      `json:"confirmed_cases"`
	FailingOnMain  []recordFailure `json:"failing_on_main"`
	// Evidence names the main-confirmed artifact the record projects.
	Evidence recordSource `json:"evidence"`
}

type recordWitness struct {
	Run     int64 `json:"run"`
	Attempt int   `json:"attempt"`
}

type recordConfirmation struct {
	At      time.Time `json:"at"`
	Run     int64     `json:"run"`
	Attempt int       `json:"attempt"`
}

type flakyTarget struct {
	Target       string             `json:"target"`
	InputKey     string             `json:"input_key"`
	MainCommit   string             `json:"main_commit"`
	ExcludedRuns []int64            `json:"excluded_runs"`
	Confirmation recordConfirmation `json:"confirmation"`
	Failed       recordWitness      `json:"failed"`
	Passed       recordWitness      `json:"passed"`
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
	var previous *mainRecord
	var notes []string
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
		var found publication[evidence]
		if found, err = newestPublication[evidence](ctx, client, scratch, evidenceArtifact, dailyWorkflow, evidenceMember, func(e *evidence) time.Time { return e.ReadThrough }); err != nil {
			return 1, err
		}
		if found.producer.Status != "completed" || found.producer.Conclusion != "success" {
			return 1, fmt.Errorf("the newest evidence, artifact %d, comes from run %d, which did not succeed (%s %s)", found.artifact.ID, found.producer.ID, found.producer.Status, found.producer.Conclusion)
		}
		ev = *found.value
		if ev.Rehearsal != nil || ev.Control != "" {
			return 1, fmt.Errorf("the newest evidence, artifact %d, is a rehearsal's or a control's, which no record publishes", found.artifact.ID)
		}
		if w := ev.ReadThrough.Sub(ev.FailuresFrom); w != 24*time.Hour {
			return 1, fmt.Errorf("the newest evidence, artifact %d, confirms from the failures of %s, a diagnosis: a record confirms from the last 24 hours' alone", found.artifact.ID, w)
		}
		src = recordSource{Artifact: found.artifact.ID, CreatedAt: found.artifact.CreatedAt, Run: found.producer.ID, Attempt: found.producer.RunAttempt}
		last, err := newestPublication[mainRecord](ctx, client, scratch, recordArtifact, recordWorkflow, recordMember, func(r *mainRecord) time.Time { return r.ReadThrough })
		switch {
		case err != nil:
			notes = append(notes, "Each confirmation is new: the previous record could not be read ("+err.Error()+").")
		case last.producer.Conclusion != "success" || !last.value.Complete:
			notes = append(notes, fmt.Sprintf("Each confirmation is new: the previous record, artifact %d, is not a complete record of a run that succeeded.", last.artifact.ID))
		default:
			previous = last.value
		}
	}
	if ev.Version != evidenceVersion || ev.Repository != *repository {
		return 1, fmt.Errorf("the evidence is version %d of %s, and the record projects version %d of %s", ev.Version, ev.Repository, evidenceVersion, *repository)
	}
	if !ev.ReadThrough.After(ev.ReadFrom) || ev.ReadThrough.After(src.CreatedAt) {
		return 1, fmt.Errorf("the evidence reads %s..%s and was published at %s: its cutoff must follow its start and precede its publication", ev.ReadFrom, ev.ReadThrough, src.CreatedAt)
	}
	record := project(&ev, src, previous)
	if err := writeJSON(filepath.Join(*out, recordMember), record); err != nil {
		return 1, err
	}
	summary := fmt.Sprintf("## main-record\n\nFrom evidence artifact %d of run %d attempt %d (%s), reading %s to %s. Complete: %v. %d confirmed flaky, %d failing on main, no browser case.\n",
		src.Artifact, src.Run, src.Attempt, src.CreatedAt.Format(time.RFC3339), ev.ReadFrom.Format(time.RFC3339), ev.ReadThrough.Format(time.RFC3339),
		record.Complete, len(record.ConfirmedFlaky), len(record.FailingOnMain))
	if len(notes) > 0 {
		summary += "\n" + strings.Join(notes, "\n") + "\n"
	}
	if err := writePrivate(filepath.Join(*out, "summary.md"), []byte(summary)); err != nil {
		return 1, err
	}
	fmt.Print(summary)
	return 0, nil
}

// project is the record of the evidence src published. A row previous held at the same target and
// key keeps previous's confirmation.
func project(ev *evidence, src recordSource, previous *mainRecord) mainRecord {
	r := mainRecord{Version: 1, Repository: ev.Repository, ReadFrom: ev.ReadFrom, ReadThrough: ev.ReadThrough, Complete: ev.Complete,
		ConfirmedFlaky: []flakyTarget{}, ConfirmedCases: []struct{}{}, FailingOnMain: []recordFailure{}, Evidence: src}
	earlier := map[targetKey]flakyTarget{}
	if previous != nil {
		for _, row := range previous.ConfirmedFlaky {
			earlier[targetKey{row.Target, row.InputKey}] = row
		}
	}
	for _, e := range ev.Entries {
		row := flakyTarget{Target: e.Target, InputKey: e.InputKey, MainCommit: e.MainCommit, ExcludedRuns: slices.Clone(e.ExcludedRuns),
			Confirmation: recordConfirmation{At: src.CreatedAt, Run: src.Run, Attempt: src.Attempt},
			Failed:       recordWitness{Run: e.Failed.Run, Attempt: e.Failed.RunAttempt}, Passed: recordWitness{Run: e.Passed.Run, Attempt: e.Passed.RunAttempt}}
		// A confirmation kept from the earlier record keeps the runs it excluded too: they hold its
		// witnesses.
		if old, ok := earlier[targetKey{e.Target, e.InputKey}]; ok && old.Confirmation.At.Before(row.Confirmation.At) {
			row.Confirmation = old.Confirmation
			row.ExcludedRuns = slices.Compact(slices.Sorted(slices.Values(append(row.ExcludedRuns, old.ExcludedRuns...))))
		}
		r.ConfirmedFlaky = append(r.ConfirmedFlaky, row)
	}
	for _, f := range ev.FailingOnMain {
		r.FailingOnMain = append(r.FailingOnMain, recordFailure{Target: f.Target, InputKey: f.InputKey, SinceRun: f.SinceRun})
	}
	return r
}

// publication is one decoded artifact and the run that produced it.
type publication[T any] struct {
	artifact gh.Artifact
	producer *gh.Run
	value    *T
}

// newestPublication selects, among the artifacts called name that workflow produced on main of
// this repository, the one whose cutoff is highest, an equal cutoff going to the higher artifact
// id: the selection the merge bot's reader makes. It reads newest first and stops at an artifact
// made before the highest cutoff it read, which no later cutoff can come from. An artifact it
// cannot read that could hold a higher cutoff fails the selection.
func newestPublication[T any](ctx context.Context, client *gh.Client, scratch, name, workflow, member string, cutoff func(*T) time.Time) (publication[T], error) {
	artifacts, err := client.NamedArtifacts(ctx, name)
	if err != nil {
		return publication[T]{}, err
	}
	slices.SortFunc(artifacts, func(a, b gh.Artifact) int { return cmp.Or(b.CreatedAt.Compare(a.CreatedAt), cmp.Compare(b.ID, a.ID)) })
	var best publication[T]
	runs := map[int64]*gh.Run{}
	for _, a := range artifacts {
		if best.value != nil && a.CreatedAt.Before(cutoff(best.value)) {
			break
		}
		if a.WorkflowRun.HeadBranch != "main" || a.WorkflowRun.RepositoryID != a.WorkflowRun.HeadRepositoryID {
			continue
		}
		run, held := runs[a.WorkflowRun.ID]
		if !held {
			if run, err = client.Run(ctx, a.WorkflowRun.ID); err != nil {
				return publication[T]{}, fmt.Errorf("the producer of %s artifact %d: %w", name, a.ID, err)
			}
			runs[a.WorkflowRun.ID] = run
		}
		if run.Path != workflow || run.HeadBranch != "main" || run.Fork() {
			continue
		}
		if a.Expired {
			return publication[T]{}, fmt.Errorf("%s artifact %d, which could hold a later cutoff, is expired", name, a.ID)
		}
		v := new(T)
		if err := readArtifactJSON(ctx, client, scratch, a, member, v); err != nil {
			return publication[T]{}, fmt.Errorf("%s artifact %d: %w", name, a.ID, err)
		}
		c := cutoff(v)
		if c.IsZero() || c.After(a.CreatedAt) {
			return publication[T]{}, fmt.Errorf("%s artifact %d reads through %s, which is not before its upload at %s", name, a.ID, c, a.CreatedAt)
		}
		if best.value == nil || c.After(cutoff(best.value)) || c.Equal(cutoff(best.value)) && a.ID > best.artifact.ID {
			best = publication[T]{artifact: a, producer: run, value: v}
		}
	}
	if best.value == nil {
		return publication[T]{}, errors.New("no " + name + " artifact of " + workflow + " on main")
	}
	return best, nil
}
