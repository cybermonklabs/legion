package cireports

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/citarget"
)

// oweHeads marks the check states owed of every open pull request whose head or former head is the
// commit $2 of the repository $1, named in lower case: a report or an overflow mark there can
// change a state the settler computes at that head. It runs in the transaction of the rows or the
// marks, so the settler, which the mark wakes at commit, reads them.
const oweHeads = `select check_states_owe_pull_request(h.repo, h.number) from (
	select repo, number from pull_request_heads where lower(repo) = $1 and head_sha = $2 and state = 'open'
	union
	select repo, number from pull_request_former_heads where lower(repo) = $1 and head_sha = $2) h`

// AppendTarget stores one atomic target batch and answers its report's id. It takes the commit's
// target-capacity lock (lockCapacity), then the invocation's lock: every target writer takes both
// in that order, and the selection writer takes only a capacity lock of its own, so no two writers
// wait on each other in a cycle. Under them it refuses a contradiction of the invocation's
// immutable identity (*ContradictionError), then a batch that would store any target's row past
// citarget.MaxTargetRows at the commit under the run's repository name. That refusal
// (*BoundError) stores none of the batch's rows and commits a permanent overflow mark, under the
// same name, for every target the batch carried. It stores the run's configuration as
// citarget.ConfigurationKey spells it: the reads compare that spelling, and the contradiction check
// and the invocation's lock compare it too, so a batch in another spelling of it is the same
// invocation.
func AppendTarget(ctx context.Context, db Beginner, project string, report citarget.Report) (string, error) {
	report.Configuration = citarget.ConfigurationKey(report.Configuration)
	header, err := json.Marshal(report.Header)
	if err != nil {
		return "", fmt.Errorf("encode the report header: %w", err)
	}
	byTarget := map[string]*citarget.Report{}
	get := func(label string) *citarget.Report {
		if byTarget[label] == nil {
			byTarget[label] = &citarget.Report{Records: []citarget.Record{}, Summaries: []citarget.Summary{}}
		}
		return byTarget[label]
	}
	// The canonical spelling is what the contradiction check below compares, as validation and
	// derivation compare it.
	for _, record := range report.Records {
		record = record.Canonical()
		target := get(record.ID.Label)
		target.Records = append(target.Records, record)
	}
	for _, summary := range report.Summaries {
		summary = summary.Canonical()
		target := get(summary.Label)
		target.Summaries = append(target.Summaries, summary)
	}
	labels := make([]string, 0, len(byTarget))
	for label := range byTarget {
		labels = append(labels, label)
	}
	slices.Sort(labels)
	records, summaries := make([]string, 0, len(labels)), make([]string, 0, len(labels))
	for _, label := range labels {
		target := byTarget[label]
		encodedRecords, err := json.Marshal(target.Records)
		if err != nil {
			return "", fmt.Errorf("encode the records of %s: %w", label, err)
		}
		encodedSummaries, err := json.Marshal(target.Summaries)
		if err != nil {
			return "", fmt.Errorf("encode the summaries of %s: %w", label, err)
		}
		records = append(records, string(encodedRecords))
		summaries = append(summaries, string(encodedSummaries))
	}

	tx, err := db.Begin(ctx)
	if err != nil {
		return "", err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := lockCapacity(ctx, tx, "ci-target-capacity", report.Repository, report.Commit); err != nil {
		return "", err
	}
	lock := fmt.Sprintf("ci-target:%s:%d:%d:%d:%s:%s:%s", report.Repository, report.RunID, report.RunAttempt, report.CheckRunID, report.Unit, report.Configuration, report.Invocation)
	if _, err := tx.Exec(ctx, `select pg_advisory_xact_lock(hashtextextended($1,0))`, lock); err != nil {
		return "", err
	}
	var contradiction string
	err = tx.QueryRow(ctx, `select r.target from ci_target_reports h
		join ci_target_rows r on r.report_id=h.id
		join unnest($8::text[],$9::jsonb[],$10::jsonb[]) as n(target,records,summaries) on n.target=r.target
		where h.repository=$1 and h.run_id=$2 and h.run_attempt=$3 and h.check_run_id=$4
			and h.unit=$5 and h.bazel_configuration=$6 and h.invocation=$7
			and (r.records<>n.records or r.summaries<>n.summaries)
		order by r.target limit 1`, report.Repository, report.RunID, report.RunAttempt, report.CheckRunID, report.Unit, report.Configuration, report.Invocation, labels, records, summaries).Scan(&contradiction)
	if err == nil {
		return "", &ContradictionError{Target: contradiction}
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return "", err
	}
	// Each batch adds one row for each target it carries, identical retries included.
	var full string
	var held int
	err = tx.QueryRow(ctx, `select r.target,count(*) from ci_target_reports h
		join ci_target_rows r on r.report_id=h.id and r.target=any($3::text[])
		where h.commit_sha=$2 and lower(h.repository)=lower($1)
		group by r.target having count(*)>=$4
		order by r.target limit 1`, report.Repository, report.Commit, labels, citarget.MaxTargetRows).Scan(&full, &held)
	if err == nil {
		if _, err := tx.Exec(ctx, `insert into ci_report_overflow(kind,repository,commit_sha,target)
			select 'target',$1,$2,n.target from unnest($3::text[]) as n(target)
			on conflict do nothing`, report.Repository, report.Commit, labels); err != nil {
			return "", err
		}
		if err := owe(ctx, tx, report.Repository, report.Commit); err != nil {
			return "", err
		}
		if err := tx.Commit(ctx); err != nil {
			return "", err
		}
		return "", &BoundError{Kind: "target", Bound: citarget.MaxTargetRows, Commit: report.Commit, Targets: labels, full: full, held: held}
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return "", err
	}
	var id string
	err = tx.QueryRow(ctx, `insert into ci_target_reports(project_key,repository,commit_sha,job,unit,bazel_configuration,run_id,run_attempt,check_run_id,invocation,header) values($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11) returning id::text`, project, report.Repository, report.Commit, report.Job, report.Unit, report.Configuration, report.RunID, report.RunAttempt, report.CheckRunID, report.Invocation, header).Scan(&id)
	if err != nil {
		return "", err
	}
	if _, err = tx.Exec(ctx, `insert into ci_target_rows(report_id,target,records,summaries)
		select $1::uuid,n.target,n.records,n.summaries from unnest($2::text[],$3::jsonb[],$4::jsonb[]) as n(target,records,summaries)`, id, labels, records, summaries); err != nil {
		return "", err
	}
	if err := owe(ctx, tx, report.Repository, report.Commit); err != nil {
		return "", err
	}
	return id, tx.Commit(ctx)
}

// AppendSelection stores one complete selection snapshot at header's commit, which names base,
// and answers its report's id. Under the commit's selection-capacity lock (lockCapacity) it refuses
// a report that would store the commit's selection report past citarget.MaxSelectionReports under
// the run's repository name. That refusal (*BoundError) stores nothing of the report and commits
// the commit's permanent overflow mark under the same name. It stores each target's label in
// Bazel's main-repository spelling (citarget.NormalizeLabel) and the run's configuration as
// citarget.ConfigurationKey spells it, the spellings the reads compare.
func AppendSelection(ctx context.Context, db Beginner, project string, header citarget.Header, base string, targets []citarget.SelectedTarget) (string, error) {
	header.Configuration = citarget.ConfigurationKey(header.Configuration)
	encoded, err := json.Marshal(header)
	if err != nil {
		return "", fmt.Errorf("encode the selection header: %w", err)
	}
	labels, selected, tags := make([]string, 0, len(targets)), make([]bool, 0, len(targets)), make([]string, 0, len(targets))
	for _, target := range targets {
		encodedTags, err := json.Marshal(target.Tags)
		if err != nil {
			return "", fmt.Errorf("encode the tags of %s: %w", target.Label, err)
		}
		labels, selected, tags = append(labels, citarget.NormalizeLabel(target.Label)), append(selected, target.Selected), append(tags, string(encodedTags))
	}

	tx, err := db.Begin(ctx)
	if err != nil {
		return "", err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := lockCapacity(ctx, tx, "ci-selection-capacity", header.Repository, header.Commit); err != nil {
		return "", err
	}
	var held int
	if err := tx.QueryRow(ctx, `select count(*) from ci_selection_reports h
		where h.commit_sha=$2 and lower(h.repository)=lower($1)`, header.Repository, header.Commit).Scan(&held); err != nil {
		return "", err
	}
	if held >= citarget.MaxSelectionReports {
		if _, err := tx.Exec(ctx, `insert into ci_report_overflow(kind,repository,commit_sha,target)
			values('selection',$1,$2,'') on conflict do nothing`, header.Repository, header.Commit); err != nil {
			return "", err
		}
		if err := owe(ctx, tx, header.Repository, header.Commit); err != nil {
			return "", err
		}
		if err := tx.Commit(ctx); err != nil {
			return "", err
		}
		return "", &BoundError{Kind: "selection", Bound: citarget.MaxSelectionReports, Commit: header.Commit, held: held}
	}
	var id string
	if err := tx.QueryRow(ctx, `insert into ci_selection_reports(project_key,repository,commit_sha,base_sha,bazel_configuration,header) values($1,$2,$3,$4,$5,$6) returning id::text`, project, header.Repository, header.Commit, base, header.Configuration, encoded).Scan(&id); err != nil {
		return "", err
	}
	if _, err := tx.Exec(ctx, `insert into ci_selection_rows(report_id,target,selected,tags)
		select $1::uuid,n.target,n.selected,n.tags from unnest($2::text[],$3::bool[],$4::jsonb[]) as n(target,selected,tags)`, id, labels, selected, tags); err != nil {
		return "", err
	}
	if err := owe(ctx, tx, header.Repository, header.Commit); err != nil {
		return "", err
	}
	return id, tx.Commit(ctx)
}

// lockCapacity takes the transaction's advisory lock on one stored bound at one commit. kind names
// the bound, and repository is the name GitHub gave the verified run, taken in lower case, so every
// writer of that name, in any case, takes this one lock for it and counts the rows stored under
// that name alone.
func lockCapacity(ctx context.Context, tx pgx.Tx, kind, repository, commit string) error {
	_, err := tx.Exec(ctx, `select pg_advisory_xact_lock(hashtextextended($1,0))`, kind+":"+strings.ToLower(repository)+":"+commit)
	return err
}

func owe(ctx context.Context, tx pgx.Tx, repository, commit string) error {
	if _, err := tx.Exec(ctx, oweHeads, strings.ToLower(repository), commit); err != nil {
		return fmt.Errorf("mark the check states owed at %s: %w", commit, err)
	}
	return nil
}
