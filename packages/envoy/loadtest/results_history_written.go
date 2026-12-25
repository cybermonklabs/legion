package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/rank"
)

const (
	historyWrittenActor    = `{"kind":"user","id":"loadgen-results-history"}`
	historyWrittenCreated  = 90 * 24 * time.Hour
	historyWrittenMerged   = 60 * 24 * time.Hour
	historyWrittenClosed   = 45 * 24 * time.Hour
	historyWrittenDocument = 80 * 24 * time.Hour
)

func historyWrittenRepository(seeded seededHeads) (repo, template string) {
	heads := map[string]int{}
	for _, h := range seeded.Heads {
		heads[h.Repo]++
	}
	for _, r := range slices.Sorted(maps.Keys(heads)) {
		if repo == "" || heads[r] > heads[repo] {
			repo = r
		}
	}
	number := 0
	for _, h := range seeded.Heads {
		if h.Repo == repo && h.IssueKey != "" && h.Number > number {
			template, number = h.IssueKey, h.Number
		}
	}
	return repo, template
}

func writeHistoryIssue(ctx context.Context, tx pgx.Tx, seeded seededHeads) (historyWrittenRecord, error) {
	rec := historyWrittenRecord{Schema: resultsHistorySchema}
	repo, template := historyWrittenRepository(seeded)
	if template == "" {
		return rec, fmt.Errorf("no seeded head of %s names an issue, whose project the written issue would join", cmp.Or(repo, "any repository"))
	}
	var now time.Time
	if err := tx.QueryRow(ctx, `select now()`).Scan(&now); err != nil {
		return rec, fmt.Errorf("read the copy's clock: %w", err)
	}
	now = now.UTC()
	rec.WrittenAt = now
	var project string
	var issueRepo *string
	if err := tx.QueryRow(ctx, `select project_key, repo from issues where key = $1`, template).Scan(&project, &issueRepo); err != nil {
		return rec, fmt.Errorf("read the project of %s: %w", template, err)
	}
	var next, largest int
	var last string
	if err := tx.QueryRow(ctx, `select next_number from projects where key = $1 for update`, project).Scan(&next); err != nil {
		return rec, fmt.Errorf("read the next issue number of %s: %w", project, err)
	}
	if err := tx.QueryRow(ctx, `select coalesce(max(number), 0), coalesce(max(rank collate "C"), '') from issues where project_key = $1`, project).Scan(&largest, &last); err != nil {
		return rec, fmt.Errorf("read the issues of %s: %w", project, err)
	}
	number := max(next, largest+1)
	if _, err := tx.Exec(ctx, `update projects set next_number = $2 where key = $1`, project, number+1); err != nil {
		return rec, fmt.Errorf("take issue number %d of %s: %w", number, project, err)
	}
	key := project + "-" + strconv.Itoa(number)
	pull := 0
	for _, h := range seeded.Heads {
		if h.Repo == repo {
			pull = max(pull, h.Number)
		}
	}
	var stored int
	if err := tx.QueryRow(ctx, `select coalesce(max(number), 0) from pull_request_heads where repo = $1`, repo).Scan(&stored); err != nil {
		return rec, fmt.Errorf("read the pull requests of %s: %w", repo, err)
	}
	pull = max(pull, stored) + 1
	w := historyWritten{Key: key, Repo: repo, Number: pull, Title: key + ": a change merged long ago", HeadRef: "loadgen-written-" + strconv.Itoa(pull),
		BaseRef: historyDefaultBranch, SHA: historyPlanSHA(repo, "written head of "+key), MergeCommit: historyPlanSHA(repo, "written merge of "+key),
		MergedAt: now.Add(-historyWrittenMerged), ClosedAt: now.Add(-historyWrittenClosed), CheckedAt: now, AttributionRule: delivery.AttributionRuleVersion}
	var named bool
	if err := tx.QueryRow(ctx, `select exists (select 1 from pull_request_heads where head_sha = any($1::text[]) or merge_commit_sha = any($1::text[]))
		or exists (select 1 from check_results where commit_sha = any($1::text[]))`, []string{w.SHA, w.MergeCommit}).Scan(&named); err != nil {
		return rec, fmt.Errorf("read whether the copy names %s or %s: %w", w.SHA, w.MergeCommit, err)
	}
	if named {
		return rec, fmt.Errorf("the copy already names the written head %s or its merge %s", w.SHA, w.MergeCommit)
	}
	created := now.Add(-historyWrittenCreated)
	if _, err := tx.Exec(ctx, `
		insert into issues (key, project_key, number, title, status, created_by, created_at, updated_at, closed_at, rank, repo)
		values ($1, $2, $3, $4, 'done', $5::jsonb, $6, $7, $7, $8, $9)`,
		key, project, number, "loadgen results-history: a closed issue with an old merged head", historyWrittenActor, created, w.ClosedAt,
		rank.Between(last, ""), issueRepo); err != nil {
		return rec, fmt.Errorf("write the issue %s: %w", key, err)
	}
	document := now.Add(-historyWrittenDocument)
	if err := tx.QueryRow(ctx, `
		insert into artifacts (issue_key, project_key, slug, name, kind, role, created_by, created_at)
		values ($1, $2, 'verification-md', 'verification.md', 'doc', 'verification', $3::jsonb, $4)
		returning id::text`, key, project, historyWrittenActor, document).Scan(&rec.ArtifactID); err != nil {
		return rec, fmt.Errorf("write the Verification document of %s: %w", key, err)
	}
	if _, err := tx.Exec(ctx, `
		insert into artifact_versions (artifact_id, number, markdown, mime, size, named, created_at)
		values ($1::uuid, 1, $2, 'text/markdown', octet_length($2), true, $3)`,
		rec.ArtifactID, historyVerificationOf(historyCheckIDs, true), document); err != nil {
		return rec, fmt.Errorf("write the version of %s's Verification document: %w", key, err)
	}
	if _, err := tx.Exec(ctx, `
		insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key, attribution_source, title, url,
			event_at, checked_at, attribution_rule, merge_commit_sha, merged_at)
		values ($1, $2, $3, $4, $5, 'merged', $6, 'title', $7, $8, $9, $10, $11, $12, $9)`,
		repo, pull, w.SHA, w.HeadRef, w.BaseRef, key, w.Title, historyPullURL(repo, pull), w.MergedAt, w.CheckedAt, w.AttributionRule, w.MergeCommit); err != nil {
		return rec, fmt.Errorf("write the head of %s#%d: %w", repo, pull, err)
	}
	rec.Project, rec.Checks, rec.historyWritten = project, []string{historyCheckIDs.CI, historyCheckIDs.BeforeMerge, historyCheckIDs.AfterMerge}, w
	return rec, nil
}

func runResultsHistoryWritten(args []string) error {
	fs := newCommandFlagSet("results-history-written", "-pg-file <path> -heads seeded-heads.json -out results-history-written.json",
		"Writes, in one transaction of the copy's database, after the copy is restored and before Dispatch starts for the run, the\n"+
			"issue a results-history run leaves out as production holds one: a new issue of the project of the repository with the most\n"+
			"seeded heads, closed 45 days before the copy's clock, with no explicit link; a Verification document whose checks are a\n"+
			"before_merge check carrying ci_check, a before_merge check and an after_merge check; and one merged pull_request_heads row\n"+
			"numbered above every head of that repository, merged 60 days before the clock, with checked_at at the clock and the build's\n"+
			"attribution rule, so the delivery reconcile does not read it, and no CI, check or unread row. Its head and merge are new\n"+
			"commits loadgen results-history-plan -written places in the history. Writes the record to -out: the issue, or, where it\n"+
			"wrote none, the error; exits 1 then, and 2 for a bad flag.")
	pgFile := fs.String("pg-file", "", "file holding the copy's Postgres URL (required)")
	headsPath := fs.String("heads", "", "seeded-heads.json of loadgen pr-heads for the copy (required)")
	out := fs.String("out", "", "where the record is written (required)")
	if err := parseCommandFlags(fs, args); err != nil {
		return err
	}
	switch {
	case fs.NArg() > 0:
		return exitStatusError{2, fmt.Errorf("unexpected argument %q", fs.Arg(0))}
	case *pgFile == "" || *headsPath == "" || *out == "":
		return exitStatusError{2, errors.New("-pg-file, -heads and -out are required: the copy's database, its seeded heads and where the record is written")}
	}
	fail := func(err error) error {
		rec := historyWrittenRecord{Schema: resultsHistorySchema, WrittenAt: time.Now().UTC(), Error: err.Error()}
		if werr := writeIndentedJSON(*out, rec); werr != nil {
			return errors.Join(err, werr)
		}
		return err
	}
	var pg string
	if err := readCredentials(credentialFile{"-pg", "-pg-file", *pgFile, &pg}); err != nil {
		return fail(err)
	}
	if _, ok := parsePG(pg); !ok {
		return fail(fmt.Errorf("-pg-file holds %s, which is not a Postgres URL", redactPG(pg)))
	}
	seeded, err := readSeededHeadsFile("-heads", *headsPath)
	if err != nil {
		return fail(err)
	}
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, pg)
	if err != nil {
		return fail(fmt.Errorf("connect to the copy's database: %w", err))
	}
	defer func() { _ = conn.Close(ctx) }()
	tx, err := conn.Begin(ctx)
	if err != nil {
		return fail(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	rec, err := writeHistoryIssue(ctx, tx, seeded)
	if err != nil {
		return fail(err)
	}
	if err := tx.Commit(ctx); err != nil {
		return fail(fmt.Errorf("commit the written issue %s: %w", rec.Key, err))
	}
	if err := writeIndentedJSON(*out, rec); err != nil {
		return err
	}
	newLogger("results-history-written").Printf("wrote %s, closed at %s, with its Verification document and the merged head %s#%d at %s; %s holds the record",
		rec.Key, rec.ClosedAt.Format(time.RFC3339), rec.Repo, rec.Number, rec.SHA, *out)
	return nil
}
