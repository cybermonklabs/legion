package main

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// The open checks the copy counts are the issues the deploy fan-out announces a deploy on, over
// every repository and program. The fixture's results cover open and closed issues, production,
// graph and other subjects, retracted results, and an issue as the recording issue and as the
// check's owner, each issue in a repository of its own; an issue that resolves to no repository;
// and a chain of issues below one repository's issue, whose issue refs.IssueDepthCap links down
// resolves to that repository and whose issue one link further resolves to none. One deploy of
// each repository and program is recorded and fanned out (delivery.FanOutDeploys), and the issues
// of its deploy.recorded events are the issues sqlOpenCheckIssues selects; each issue on one side
// alone fails by name.
func TestTheOpenChecksAreTheIssuesTheDeployFanOutAnnouncesTo(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	pool := database.Pool
	const actor = `{"kind":"system","id":"open-checks-test"}`
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("%s: %v", strings.Join(strings.Fields(sql), " "), err)
		}
	}
	// Each issue, whether it is closed, and whether the fan-out announces a deploy on it, which
	// says which case of the results below it stands for; an issue of no repository holds none
	// of its own, and one with a parent resolves its repository through it.
	type openCheckIssue struct {
		key               string
		closed, announced bool
		noRepo            bool
		parent            string
	}
	issues := []openCheckIssue{
		{key: "OPEN-1", announced: true},  // a live production result of no program
		{key: "OPEN-2", announced: true},  // a live graph result of one program
		{key: "OPEN-3", closed: true},     // closed
		{key: "OPEN-4"},                   // a result of another subject
		{key: "OPEN-5"},                   // a result of no subject
		{key: "OPEN-6"},                   // a retracted result alone
		{key: "OPEN-7", announced: true},  // records a result OPEN-8 owns
		{key: "OPEN-8", announced: true},  // owns a result OPEN-7 records
		{key: "OPEN-9", closed: true},     // closed, records a result OPEN-10 owns
		{key: "OPEN-10", announced: true}, // owns a result a closed issue records
		{key: "OPEN-11", announced: true}, // records a result a closed issue owns
		{key: "OPEN-12", closed: true},    // closed, owns a result OPEN-11 records
		{key: "OPEN-13", announced: true}, // a retracted result beside a live one
		{key: "OPEN-14"},                  // no result
		{key: "OPEN-15", noRepo: true},    // a live production result, and no repository
		{key: "OPEN-16"},                  // the repository's issue the chain below it resolves to
	}
	chainEnd := 17 + refs.IssueDepthCap
	for n := 17; n <= chainEnd; n++ {
		issues = append(issues, openCheckIssue{key: fmt.Sprintf("OPEN-%d", n), announced: n == chainEnd-1, noRepo: true, parent: fmt.Sprintf("OPEN-%d", n-1)})
	}
	atCap, pastCap := fmt.Sprintf("OPEN-%d", chainEnd-1), fmt.Sprintf("OPEN-%d", chainEnd)
	results := []struct {
		recorder, owner, subject, program string
		retracted                         bool
	}{
		{"OPEN-1", "OPEN-1", "production", "", false},
		{"OPEN-2", "OPEN-2", "graph", "renderer", false},
		{"OPEN-3", "OPEN-3", "production", "worker", false},
		{"OPEN-4", "OPEN-4", "code", "", false},
		{"OPEN-5", "OPEN-5", "", "", false},
		{"OPEN-6", "OPEN-6", "production", "", true},
		{"OPEN-7", "OPEN-8", "graph", "worker", false},
		{"OPEN-9", "OPEN-10", "production", "", false},
		{"OPEN-11", "OPEN-12", "production", "renderer", false},
		{"OPEN-13", "OPEN-13", "graph", "", true},
		{"OPEN-13", "OPEN-13", "production", "worker", false},
		{"OPEN-15", "OPEN-15", "production", "", false},
		{atCap, atCap, "production", "", false},
		{pastCap, pastCap, "graph", "worker", false},
	}
	programs := []string{"renderer", "worker", "api"}

	exec(`insert into projects (key, name, default_assignee) values ('OPEN', 'Open checks', 'alice')`)
	var repos []string
	for number, issue := range issues {
		var repo, parent *string
		if !issue.noRepo {
			r := "acme/" + strings.ToLower(issue.key)
			repo = &r
			repos = append(repos, r)
		}
		if issue.parent != "" {
			parent = &issue.parent
		}
		exec(`insert into issues (key, project_key, number, title, status, created_by, rank, repo, parent_key)
			values ($1, 'OPEN', $2, $1, 'todo', $3::jsonb, $1, $4, $5)`, issue.key, number+1, actor, repo, parent)
		if issue.closed {
			exec(`update issues set closed_at = now(), status = 'done' where key = $1`, issue.key)
		}
	}
	var artifact string
	if err := pool.QueryRow(ctx, `insert into artifacts (issue_key, project_key, slug, name, kind, created_by)
		values ('OPEN-1', 'OPEN', 'deploy-check', 'deploy.md', 'doc', $1::jsonb) returning id::text`, actor).Scan(&artifact); err != nil {
		t.Fatal(err)
	}
	for number, result := range results {
		var id string
		if err := pool.QueryRow(ctx, `insert into check_results (issue_key, check_issue_key, check_artifact_id, check_block_id,
			check_version, check_sha256, role, commit_sha, verdict, actor, check_subject, check_program)
			values ($1, $2, $3::uuid, 'live', 1, 'digest', 'tester', $4, 'pass', $5::jsonb, $6, $7) returning id::text`,
			result.recorder, result.owner, artifact, fmt.Sprintf("%040d", number), actor, result.subject, result.program).Scan(&id); err != nil {
			t.Fatalf("record the result %s of %s: %v", result.subject, result.recorder, err)
		}
		if result.retracted {
			exec(`insert into check_result_retractions (result_id, reason, actor) values ($1::uuid, 'withdrawn', $2::jsonb)`, id, actor)
		}
	}
	base := time.Date(2026, 12, 3, 0, 0, 0, 0, time.UTC)
	for r, repo := range repos {
		for p, program := range programs {
			order := r*len(programs) + p
			if _, created, err := delivery.RecordDeploy(ctx, pool, events.NewBroker(), displaymodel.Deploy{
				Repo: repo, Program: program, Commit: fmt.Sprintf("%040d", order),
				DeployedAt: base.Add(time.Duration(order) * time.Minute), Source: "route",
				RecordedBy: model.Actor{Kind: "system", ID: "open-checks-test"},
			}); err != nil || !created {
				t.Fatalf("record the deploy of %s %s: created %v, %v", repo, program, created, err)
			}
		}
	}
	if _, err := delivery.FanOutDeploys(ctx, pool, events.NewBroker()); err != nil {
		t.Fatalf("fan out the deploys: %v", err)
	}

	announced := issueKeys(t, ctx, pool, `select distinct issue_key from events where type = 'deploy.recorded'`)
	selected := issueKeys(t, ctx, pool, sqlOpenCheckIssues)
	for _, issue := range issues {
		if announced[issue.key] != issue.announced {
			t.Errorf("UNKNOWN: the fan-out announces a deploy on %s: %v, and the fixture says %v, so it holds no case it names", issue.key, announced[issue.key], issue.announced)
		}
	}
	keys := maps.Clone(announced)
	maps.Copy(keys, selected)
	for _, key := range slices.Sorted(maps.Keys(keys)) {
		switch {
		case announced[key] && !selected[key]:
			t.Errorf("%s: the deploy fan-out announces a deploy on it, and sqlOpenCheckIssues does not select it", key)
		case selected[key] && !announced[key]:
			t.Errorf("%s: sqlOpenCheckIssues selects it, and the deploy fan-out announces no deploy on it", key)
		}
	}
	if n, err := countOpenChecks(ctx, pool); err != nil || n != int64(len(selected)) {
		t.Errorf("countOpenChecks answers %d, %v: want %d, the issues sqlOpenCheckIssues selects", n, err, len(selected))
	}
}

// issueKeys is the set of the one text column the query selects.
func issueKeys(t *testing.T, ctx context.Context, pool store.Queryer, query string) map[string]bool {
	t.Helper()
	rows, err := pool.Query(ctx, query)
	if err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	keys, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	set := map[string]bool{}
	for _, key := range keys {
		set[key] = true
	}
	return set
}
