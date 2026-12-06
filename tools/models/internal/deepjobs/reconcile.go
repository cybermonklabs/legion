package deepjobs

import (
	"context"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/legion/tools/models/internal/buildjob"
	"github.com/sjawhar/legion/tools/models/internal/manifest"
)

// LoadRows reads the model and its rows at the exact target commit, not the submitter's HEAD.
// The caller owns any temporary checkout and can substitute an offline loader in tests.
type LoadRows func(context.Context, string, string) (manifest.Model, []manifest.Row, error)

type Options struct {
	Mode, Commit, Row string
	Models            []string
	DryRun            bool
	Job               buildjob.Options
}

type Result struct {
	Model, Commit, Row, State, Detail string
}

func (r Result) Failed() bool {
	return r.State != "pass" && r.State != "active" && r.State != "submitted" && r.State != "would-submit"
}

type Reconciler struct {
	Kubernetes *Kubernetes
	Store      *Store
	Load       LoadRows
}

// Run inspects all independent rows even when an API or a row fails. It discovers commits
// from both Kubernetes and durable GCS records, so Job TTL cleanup cannot lose unfinished rows.
// Every discovered commit is reconciled, newest first per model, with SHA order breaking ties.
func (r *Reconciler) Run(ctx context.Context, options Options) []Result {
	var results []Result
	for _, id := range options.Models {
		jobs, err := r.Kubernetes.ListJobs(ctx, id)
		if err != nil {
			results = append(results, Result{id, options.Commit, "", "error", err.Error()})
			continue
		}
		records, err := r.Store.ListRecords(ctx, id)
		if err != nil {
			results = append(results, Result{id, options.Commit, "", "error", err.Error()})
			continue
		}
		startedRows := make(map[string]bool, len(records))
		for _, record := range records {
			startedRows[record.Commit+"/"+record.Slug] = true
		}
		commits := []string{options.Commit}
		if options.Commit == "" {
			commits, err = discoveredCommits(jobs, records)
			if err != nil {
				results = append(results, Result{id, "", "", "error", err.Error()})
			}
		}
		for _, commit := range commits {
			model, rows, err := r.Load(ctx, commit, id)
			if err != nil {
				results = append(results, Result{id, commit, "", "error", err.Error()})
				continue
			}
			if options.Row != "" {
				index := slices.IndexFunc(rows, func(row manifest.Row) bool { return row.Name == options.Row })
				if index < 0 {
					results = append(results, Result{id, commit, options.Row, "error", "row is absent from this commit's deep manifest"})
					continue
				}
				rows = rows[index : index+1]
			}
			for _, row := range rows {
				matching := rowJobs(jobs, commit, row.Name)
				started := startedRows[commit+"/"+buildjob.Slug(row.Name)]
				results = append(results, r.reconcileRow(ctx, model, row, commit, matching, started, options))
			}
		}
	}
	return results
}

func discoveredCommits(jobs []Job, records []Record) ([]string, error) {
	newest := map[string]time.Time{}
	var invalid bool
	for _, job := range jobs {
		commit := job.Commit()
		if !commitSHA.MatchString(commit) {
			invalid = true
			continue
		}
		if previous, ok := newest[commit]; !ok || job.Metadata.CreationTimestamp.After(previous) {
			newest[commit] = job.Metadata.CreationTimestamp
		}
	}
	// Use object update time only for commits no longer represented by Jobs. While Jobs exist,
	// discovery retains their newest creationTimestamp ordering, independent of outcome writes.
	durableNewest := map[string]time.Time{}
	for _, record := range records {
		if previous, ok := durableNewest[record.Commit]; !ok || record.Updated.After(previous) {
			durableNewest[record.Commit] = record.Updated
		}
	}
	for commit, updated := range durableNewest {
		if _, ok := newest[commit]; !ok {
			newest[commit] = updated
		}
	}
	commits := make([]string, 0, len(newest))
	for commit := range newest {
		commits = append(commits, commit)
	}
	slices.SortFunc(commits, func(a, b string) int {
		if order := newest[b].Compare(newest[a]); order != 0 {
			return order
		}
		return strings.Compare(a, b)
	})
	if invalid {
		return commits, fmt.Errorf("a discovered Job has no full commit SHA in its commit annotation or label")
	}
	return commits, nil
}

func (r *Reconciler) reconcileRow(ctx context.Context, model manifest.Model, row manifest.Row, commit string, jobs []Job, started bool, options Options) Result {
	result := Result{Model: model.ID, Commit: commit, Row: row.Name}
	set := func(state, detail string) Result {
		result.State, result.Detail = state, detail
		return result
	}
	// Do not interpret an old outcome while a queued, suspended or running Job owns the row.
	if slices.ContainsFunc(jobs, Job.Active) {
		return set("active", "queued or running Job exists")
	}
	start, err := r.Store.ReadStart(ctx, model.ID, commit, row.Name)
	if err != nil {
		return set("error", err.Error())
	}
	outcome, err := r.Store.ReadOutcome(ctx, model.ID, commit, row.Name)
	if err != nil {
		return set("error", err.Error())
	}
	if start != nil && (outcome == nil || start.Written.After(outcome.Written)) {
		return set("error", "started.json has no outcome.json at or after its Written time; operator action is required")
	}
	retirement := ""
	if outcome != nil {
		// Retain every ended Job until the outcome covers the newest invocation.
		if len(jobs) != 0 && jobs[len(jobs)-1].Metadata.CreationTimestamp.After(outcome.Written) {
			return set("error", "newer Job ended without updating outcome.json")
		}
		switch outcome.Status {
		case "pass", "fail", "notrun", "noresult", "continues":
		default:
			return set("error", "outcome.json has an unknown Status")
		}
		if options.DryRun && len(jobs) != 0 {
			retirement = fmt.Sprintf("would delete %d ended Jobs; ", len(jobs))
		} else {
			for _, job := range jobs {
				if err := r.Kubernetes.DeleteJob(ctx, job.Metadata.Name); err != nil {
					return set("error", err.Error())
				}
			}
		}
		if outcome.Status != "continues" {
			detail := "durable outcome.json"
			if retirement != "" {
				detail = retirement + detail + " (dry run)"
			}
			return set(outcome.Status, detail)
		}
		// Only the runner's checkpoint store governs the remaining proof budget.
	} else if started || len(jobs) != 0 {
		return set("error", "started row has no outcome.json; operator action is required")
	}
	jobOptions := options.Job
	jobOptions.Depth, jobOptions.Commit = "deep", commit
	jobOptions.RecordStart = true
	list, err := buildjob.List(model, []manifest.Row{row}, jobOptions)
	if err != nil {
		return set("error", err.Error())
	}
	kind := "initial Job"
	if outcome != nil {
		kind = "continuation Job"
	}
	if options.DryRun {
		return set("would-submit", retirement+"would submit "+kind+" (dry run)")
	}
	job := list["items"].([]any)[0].(map[string]any)
	if err := r.Kubernetes.CreateJob(ctx, job); err != nil {
		return set("error", err.Error())
	}
	return set("submitted", kind)
}

// WriteResults produces deterministic text and, optionally, a Markdown step summary.
func WriteResults(stdout, summary io.Writer, results []Result) (bool, error) {
	if len(results) == 0 {
		message := "deep-jobs: no discovered commits or selected rows; nothing to reconcile\n"
		if _, err := io.WriteString(stdout, message); err != nil {
			return false, err
		}
		if summary != nil {
			_, err := io.WriteString(summary, message)
			return false, err
		}
		return false, nil
	}
	if summary != nil {
		if _, err := io.WriteString(summary, "## Deep proof Jobs\n\n| Model | Commit | Row | State | Detail |\n| --- | --- | --- | --- | --- |\n"); err != nil {
			return false, err
		}
	}
	failed := false
	cell := strings.NewReplacer("|", "\\|", "\r", " ", "\n", " ")
	for _, result := range results {
		failed = failed || result.Failed()
		if _, err := fmt.Fprintf(stdout, "%s\t%s\t%s\t%s\t%s\n", result.Model, result.Commit, result.Row, result.State, result.Detail); err != nil {
			return failed, err
		}
		if summary != nil {
			if _, err := fmt.Fprintf(summary, "| %s | %s | %s | %s | %s |\n", cell.Replace(result.Model), cell.Replace(result.Commit), cell.Replace(result.Row), cell.Replace(result.State), cell.Replace(result.Detail)); err != nil {
				return failed, err
			}
		}
	}
	return failed, nil
}
