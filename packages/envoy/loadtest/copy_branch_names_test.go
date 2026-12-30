package main

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const (
	copyBranchLogin   = "quillwort"
	copyBranchSession = "5a0c3e9b-1d2f-4e6a-8b7c-9d0e1f2a3b4c"
	copyBranchStaging = "automation/merge-bot/0190a5d2-7c1e-7b3a-9f4d-2e6b8c0d1f35/3"
)

type copyBranchCase struct {
	name   string
	owners []string
	want   string
}

func copyBranchCases() []copyBranchCase {
	return []copyBranchCase{
		{"main", []string{"BNPUB-1"}, "main"},
		{"harbour/calibration", []string{"BNPUB-1"}, "harbour/calibration"},
		{"topic/glacier", []string{"BNPUB-1", "BNPRIV-1"}, "topic/glacier"},
		{"calibration/harbour", []string{"BNPRIV-1"}, "calibration/harbour"},
		{"glacier/topic", []string{"BNPRIV-1"}, "glacier/topic"},
		{"calibration/topic", []string{"BNPRIV-1"}, "calibration/topic"},
		{"quokkaline/topic", []string{"BNPRIV-1"}, "quokkaline/topic"},
		{"quokka7line/harbour", []string{"BNPRIV-1"}, "quokka7line/harbour"},
		{"glacier/quokkaline", []string{"BNPRIV-1"}, `[a-z]{7}/[a-z]{10}`},
		{"topic/harbour", []string{"BNPRIV-1"}, `[a-z]{5}/[a-z]{7}`},
		{"harbour/topic", []string{"BNPUB-2"}, `[a-z]{7}/[a-z]{5}`},
		{"glacier/calibration", []string{"BNPRIV-1", ""}, `[a-z]{7}/[a-z]{11}`},
		{"calibration.topic_harbour", []string{""}, `[a-z]{11}\.[a-z]{5}_[a-z]{7}`},
		{"glacier/harbour", nil, `[a-z]{7}/[a-z]{7}`},
		{"harbour/BNPRIV-1-glacier", []string{"BNPRIV-1"}, `[a-z]{7}/KEY-1-[a-z]{7}`},
		{"glacier/BNPUB-1-topic", []string{"BNPRIV-1"}, `[a-z]{7}/BNPUB-1-[a-z]{5}`},
		{"glacier/UTF-8-topic", []string{"BNPRIV-1"}, `[a-z]{7}/[a-z]{3}-[a-z]-[a-z]{5}`},
		{copyBranchLogin + "/harbour", []string{"BNPRIV-1"}, `LOGIN/[a-z]{7}`},
		{"topic/" + copyBranchSession, []string{"BNPRIV-1"}, `[a-z]{5}/` + copyBranchSession},
		{copyBranchStaging, nil, copyBranchStaging},
	}
}

var copyBranchCarriers = []string{
	`insert into branch_commits (repo, branch, sha, on_branch) select 'octo/app', name, lpad(n::text, 40, '0'), true`,
	`insert into delivery_runs (repo, run_id, kind, head_sha, head_commit_at, started_at, url, head_branch)
		select 'octo/app', n, 'pr_checks', lpad(n::text, 40, '0'), now(), now(), 'https://github.com/octo/app/actions/runs/' || n, name`,
	`insert into pull_request_window_facts (repo, number, head_sha, stack_base, stack_base_ref, conflicting_head, conflicting_base_ref, mergeable_head, mergeable_base_ref, github_readiness)
		select 'octo/app', n, lpad(n::text, 40, '0'), name, name, lpad(n::text, 40, '0'), name, lpad(n::text, 40, '0'), name,
			jsonb_build_object('head', lpad(n::text, 40, '0'), 'base_ref', name, 'rules', jsonb_build_object('ref', name))`,
	`insert into merge_window_merge_groups (repo, head_sha, head_ref, base_sha)
		select 'octo/app', lpad(n::text, 40, '0'), 'refs/heads/gh-readonly-queue/' || name || '/pr-' || n || '-' || lpad(n::text, 40, '0'), lpad(n::text, 40, '0')`,
	`insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at) select 'octo/app-' || n, name, lpad(n::text, 40, '0'), '{}', now()`,
	`insert into pull_request_window_files (repo, number, head_sha, base_ref, files, unread, read_at) select 'octo/app', n, lpad(n::text, 40, '0'), name, '{}', '', now()`,
	`insert into merge_window_file_failures (repo, number, head_sha, base_ref, failed_at) select 'octo/app', n, lpad(n::text, 40, '0'), name, now()`,
	`insert into merge_window_base_force_pushes (repo, base_ref, pushed_at, invalidated_at) select 'octo/app', name, to_timestamp(n), to_timestamp(n)`,
	`insert into merge_window_base_moves_owed (repo, base_ref, owed_at) select 'octo/app', name, to_timestamp(n)`,
	`insert into merge_window_stack_lending (repo, lower_pr, lower_issue, lender_pr, lender_issue, stack_number, stack_trunk, pass_at)
		select 'octo/app', n, 'BNPUB-1', 1000 + n, 'BNPRIV-1', n, name, now()`,
	`insert into merge_bot_tree_checks (repo, id, kind, head_sha, head_ref, base_sha, state, ci_run)
		select 'octo/app', gen_random_uuid(), 'head', lpad(n::text, 40, '0'), name, lpad(n::text, 40, '0'), 'done', n`,
	`insert into merge_bot_staging_pushes (repo, staging, n, ref, reason) select 'octo/app', gen_random_uuid(), n, name, 'first'`,
	`insert into merge_bot_groups (repo, id, pass_at, judgement, base_sha, members, size, left_out, mode, verdicts)
		select 'octo/app', gen_random_uuid(), now(), n, lpad(n::text, 40, '0'), '[]', 0, '[]', 'off',
			jsonb_build_array(jsonb_build_object('number', n, 'head', lpad(n::text, 40, '0'), 'fact', 'other_trunk', 'trunk', name, 'default_branch', name))`,
	copyBranchAttestations("BNPRIV"),
}

func copyBranchAttestations(project string) string {
	return `insert into spec_check_results (project_key, repository, check_id, commit_sha, procedure_digest, job, leg, check_run_id, run_id, attempt, verdict, attestation, session)
		select '` + project + `', 'octo/app', 'held', lpad(n::text, 40, '0'), repeat('0', 64), 'test', '', n, n, 1, 'pass', jsonb_build_object('predicate', jsonb_build_object('run', jsonb_build_object(
			'repository', 'octo/app', 'ref', 'refs/heads/' || name, 'workflow_ref', 'octo/app/.github/workflows/quarry@refs/heads/' || name, 'event_name', 'push'))), 'ci'`
}

var copyBranchPlaces = map[string]string{
	"branch_commits.branch":                          `select ltrim(sha, '0')::int, branch from branch_commits`,
	"delivery_runs.head_branch":                      `select run_id::int, head_branch from delivery_runs`,
	"pull_request_window_facts.stack_base":           `select number, stack_base from pull_request_window_facts`,
	"pull_request_window_facts.stack_base_ref":       `select number, stack_base_ref from pull_request_window_facts`,
	"pull_request_window_facts.conflicting_base_ref": `select number, conflicting_base_ref from pull_request_window_facts`,
	"pull_request_window_facts.mergeable_base_ref":   `select number, mergeable_base_ref from pull_request_window_facts`,
	"the base of github_readiness":                   `select number, github_readiness->>'base_ref' from pull_request_window_facts`,
	"the rules of github_readiness":                  `select number, github_readiness->'rules'->>'ref' from pull_request_window_facts`,
	"the base in a merge group's head_ref":           `select ltrim(head_sha, '0')::int, substring(head_ref from '^refs/heads/gh-readonly-queue/(.+)/pr-[0-9]+-[0-9]{40}$') from merge_window_merge_groups`,
	"merge_window_repositories.default_branch":       `select split_part(repo, '-', 2)::int, default_branch from merge_window_repositories`,
	"pull_request_window_files.base_ref":             `select number::int, base_ref from pull_request_window_files`,
	"merge_window_file_failures.base_ref":            `select number, base_ref from merge_window_file_failures`,
	"merge_window_base_force_pushes.base_ref":        `select extract(epoch from pushed_at)::int, base_ref from merge_window_base_force_pushes`,
	"merge_window_base_moves_owed.base_ref":          `select extract(epoch from owed_at)::int, base_ref from merge_window_base_moves_owed`,
	"merge_window_stack_lending.stack_trunk":         `select lower_pr, stack_trunk from merge_window_stack_lending`,
	"merge_bot_tree_checks.head_ref":                 `select ci_run::int, head_ref from merge_bot_tree_checks`,
	"merge_bot_staging_pushes.ref":                   `select n::int, ref from merge_bot_staging_pushes`,
	"the trunk of a verdict":                         `select judgement::int, verdicts->0->>'trunk' from merge_bot_groups`,
	"the default branch of a verdict":                `select judgement::int, verdicts->0->>'default_branch' from merge_bot_groups`,
	"the ref of an attestation":                      `select run_id::int, substring(attestation #>> '{predicate,run,ref}' from '^refs/heads/(.+)$') from spec_check_results where run_id < 900`,
	"the workflow's ref of an attestation":           `select run_id::int, substring(attestation #>> '{predicate,run,workflow_ref}' from '^[a-z]{4}/[a-z]{3}/\.github/workflows/[a-z]{6}@refs/heads/(.+)$') from spec_check_results where run_id < 900`,
	"pull_request_heads.head_ref":                    `select number % 100, head_ref from pull_request_heads where number < 200`,
	"pull_request_texts.head_ref":                    `select number % 100, head_ref from pull_request_texts where number < 200`,
	"pull_request_heads.base_ref":                    `select number - 200, base_ref from pull_request_heads where number > 200`,
	"pull_request_heads.commit_keys_base":            `select number - 200, commit_keys_base from pull_request_heads where number > 200`,
	"pull_request_texts.base_ref":                    `select number - 200, base_ref from pull_request_texts where number > 200`,
	"spec_sources.branch":                            `select extract(epoch from created_at)::int, branch from spec_sources`,
	"architecture_sources.branch":                    `select id::int, branch from architecture_sources`,
}

func readCopyBranchPlace(t *testing.T, database *store.Store, query string) map[int][]string {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), query)
	if err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	held := map[int][]string{}
	var place int
	var branch *string
	if _, err := pgx.ForEachRow(rows, []any{&place, &branch}, func() error {
		if branch == nil {
			held[place] = append(held[place], "<null>")
			return nil
		}
		held[place] = append(held[place], *branch)
		return nil
	}); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	return held
}

func readCopyBranchAgreements(t *testing.T, database *store.Store) []int64 {
	t.Helper()
	var held []int64
	if err := database.Pool.QueryRow(context.Background(), `select array[
		(select count(*) from pull_request_heads h join merge_window_repositories w on w.default_branch = h.base_ref),
		(select count(*) from merge_window_merge_groups g join merge_window_repositories w on starts_with(g.head_ref, 'refs/heads/gh-readonly-queue/' || w.default_branch || '/pr-')),
		(select count(*) from pull_request_window_facts f join pull_request_heads h on h.base_ref = f.stack_base),
		(select count(*) from pull_request_window_files f join merge_window_base_force_pushes p on p.repo = f.repo and p.base_ref = f.base_ref),
		(select count(*) from pull_request_heads h join branch_commits b on b.repo = h.repo and b.branch = h.base_ref),
		(select count(*) from pull_request_heads h join pull_request_heads l on l.repo = h.repo and l.head_ref = h.base_ref),
		(select count(*) from delivery_runs r join pull_request_heads h on h.repo = r.repo and h.head_ref = r.head_branch)]`).Scan(&held); err != nil {
		t.Fatal(err)
	}
	return held
}

func writeCopyBranchSource(t *testing.T, database *store.Store, reversed bool) (private, public string, entries []string) {
	t.Helper()
	ctx := context.Background()
	cases := copyBranchCases()
	names := make([]string, len(cases))
	order := "order by n"
	var owned []string
	for i, c := range cases {
		names[i] = c.name
		if len(c.owners) > 0 && c.owners[0] != "" {
			owned = append(owned, c.name)
		}
		if slices.Contains(c.owners, "BNPRIV-1") {
			entries = append(entries, c.name)
		}
	}
	if reversed {
		order = "order by n desc"
		slices.Reverse(entries)
	}
	t.Run("write", func(t *testing.T) {
		writeSmallCopySource(t, database, "BNPUB", 2)
		writeSmallCopySource(t, database, "BNPRIV", 1)
		handler := newCopyTestServer(t, database)
		private = postCopyTestDocument(t, handler, "BNPRIV-1", "verification.md",
			":::check{#held surface=\"cli\" run=\"go test ./held\" branches=\""+strings.Join(entries, " ")+"\"}\nThe held check.\n:::\n")
		public = postCopyTestDocument(t, handler, "BNPUB-1", "verification.md",
			":::check{#open surface=\"cli\" run=\"go test ./open\" branches=\"octo/app:calibration/harbour octo/app:quokka7line/harbour\"}\nThe open check.\n:::\n")
	})
	if t.Failed() {
		t.FailNow()
	}
	exec := func(statement string, args ...any) {
		t.Helper()
		if _, err := database.Pool.Exec(ctx, statement, args...); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	for _, statement := range copyBranchCarriers {
		exec(statement+` from unnest($1::text[]) with ordinality as b(name, n) `+order, names)
	}
	exec(`insert into spec_sources (project_key, repo, branch, created_by, created_at) select 'BNPRIV', 'octo/spec-' || n, name, '{"kind":"user","id":"alice"}', to_timestamp(n)
		from unnest($1::text[]) with ordinality as b(name, n) where name = any($2) `+order, names, owned)
	exec(`insert into architecture_sources (id, project_key, repo, branch, installation_id, created_by) select n, 'BNPRIV', 'octo/notes-' || n, name, 1, '{"kind":"user","id":"alice"}'
		from unnest($1::text[]) with ordinality as b(name, n) where name = any($2) `+order, names, owned)
	var branches, issues []string
	var numbers []int
	for i, c := range cases {
		for held, owner := range c.owners {
			branches, issues, numbers = append(branches, c.name), append(issues, owner), append(numbers, i+1+100*held)
		}
	}
	exec(`insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key)
		select 'octo/app', n, lpad(n::text, 40, '0'), name, 'main', 'open', nullif(issue, '') from unnest($1::text[], $2::text[], $3::int[]) as h(name, issue, n) `+order, branches, issues, numbers)
	exec(`insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key, commit_keys_head, commit_keys_base, commit_keys, commit_trailer_keys, commit_keys_version)
		select 'octo/app', 200 + n, lpad((200 + n)::text, 40, '0'), 'main', name, 'open', nullif(issue, ''), lpad((200 + n)::text, 40, '0'), name, '{}', '{}', 1
		from unnest($1::text[], $2::text[], $3::int[]) as h(name, issue, n) where n < 100 `+order, branches, issues, numbers)
	exec(`insert into pull_request_texts (repo, number, head_sha, head_ref, head_repo, base_ref, title, body)
		select repo, number, head_sha, head_ref, repo, base_ref, '', '' from pull_request_heads`)
	exec(`insert into user_issue_state (login, issue_key) values ($1, 'BNPRIV-1')`, copyBranchLogin)
	exec(copyBranchAttestations("BNPUB") + ` from (values ('calibration/topic', 900)) as b(name, n)`)
	exec(`insert into events (project_key, seq, type, actor, payload, notify)
		values ('BNPUB', 900001, 'architecture.synced', '{"kind":"system","id":"architecture"}', '{"repo":"octo/app","branch":"glacier/topic","commit":"","components":0}', false),
			('BNPUB', 900002, 'architecture.synced', '{"kind":"system","id":"architecture"}', '{"repo":"octo/app","branch":"quokkaline/topic","commit":"","components":0}', false)`)
	exec(`insert into comments (issue_key, author, body) values ('BNPRIV-1', '{"kind":"user","id":"quokkaline"}', 'private')`)
	exec(`update graph_nodes set visibility = 'author' where kind = 'issue' and id = 'BNPUB-2'`)
	exec(`update projects set visibility = 'private' where key = 'BNPRIV'`)
	return private, public, entries
}

// stopCopyBranches runs the scrub of a copy, which fails at its first update of table where when
// holds, and gives the checkpoint that the copy resumes with.
func stopCopyBranches(t *testing.T, database *store.Store, table, when string) *copyScrubCheckpoint {
	t.Helper()
	ctx := context.Background()
	progress := copyProgress{pool: database.Pool, copyID: "branches"}
	if err := progress.ensure(ctx); err != nil {
		t.Fatal(err)
	}
	exec := func(statement string) {
		t.Helper()
		if _, err := database.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	exec(`create function public.loadtest_stop_branches() returns trigger language plpgsql as $$ begin raise exception 'the branches stop here'; end $$`)
	exec(`create trigger loadtest_stop_branches before update on ` + quoteIdent(table) + ` for each row when (` + when + `) execute function public.loadtest_stop_branches()`)
	checkpoint := &copyScrubCheckpoint{progress: progress, record: &copyRecord{}}
	if _, _, err := scrubPrivateData(ctx, database, nil, 9502, checkpoint); err == nil || !strings.Contains(err.Error(), "the branches stop here") {
		t.Fatalf("the copy = %v, want its stop at an update of %s where %s", err, table, when)
	}
	exec(`drop trigger loadtest_stop_branches on ` + quoteIdent(table))
	return checkpoint
}

func copyBranchNames(t *testing.T, reversed, stopped bool) map[string]string {
	database := storetest.Open(t)
	ctx := context.Background()
	cases := copyBranchCases()
	private, public, entries := writeCopyBranchSource(t, database, reversed)
	agreed := readCopyBranchAgreements(t, database)
	var checkpoint *copyScrubCheckpoint
	if stopped {
		checkpoint = stopCopyBranches(t, database, "pull_request_window_facts",
			"new.github_readiness->>'base_ref' = 'quokkaline/topic' and old.github_readiness->>'base_ref' <> 'quokkaline/topic'")
	}
	_, ids, err := scrubPrivateData(ctx, database, nil, 9502, checkpoint)
	if err != nil {
		t.Fatalf("scrubPrivateData: %v", err)
	}
	key := ids.key("BNPRIV")
	var login string
	if err := database.Pool.QueryRow(ctx, `select login from user_issue_state where issue_key = $1`, key+"-1").Scan(&login); err != nil {
		t.Fatal(err)
	}
	var workflows int
	if err := database.Pool.QueryRow(ctx, `select count(*) from spec_check_results where attestation #>> '{predicate,run,workflow_ref}' like 'octo/app/.github/workflows/quarry@%'`).Scan(&workflows); err != nil || workflows != 1 {
		t.Errorf("%d attestations name the source's workflow after the copy (%v), want the public project's alone", workflows, err)
	}
	if key == "BNPRIV" || login == copyBranchLogin {
		t.Fatalf("the copy names the private project %s and its reader %s, want both made up", key, login)
	}

	var authors int
	if err := database.Pool.QueryRow(ctx, `select count(*) from comments where author->>'id' = 'quokkaline'`).Scan(&authors); err != nil || authors != 0 {
		t.Errorf("%d private comments still name their author quokkaline (%v), a word that a public branch holds and no public row names", authors, err)
	}

	read := readCopyBranchPlace(t, database, copyBranchPlaces["branch_commits.branch"])
	images := map[string]string{}
	for i, c := range cases {
		if len(read[i+1]) != 1 {
			t.Fatalf("the copy holds the branches %q for %q, want one", read[i+1], c.name)
		}
		image := read[i+1][0]
		images[c.name] = image
		if form := regexp.MustCompile("^" + strings.NewReplacer("KEY", key, "LOGIN", login).Replace(c.want) + "$"); !form.MatchString(image) {
			t.Errorf("the branch %q is copied as %q, want the form %s", c.name, image, form)
		}
		for _, part := range regexp.MustCompile(`[A-Za-z0-9]+`).FindAllString(c.name, -1) {
			if !strings.Contains(c.want, part) && slices.Contains(regexp.MustCompile(`[A-Za-z0-9]+`).FindAllString(image, -1), part) {
				t.Errorf("the branch %q is copied as %q, which keeps its part %s", c.name, image, part)
			}
		}
		if len(docs.CheckBranchScope([]string{image})) != 1 {
			t.Errorf("the branch %q is copied as %q, which names no branch", c.name, image)
		}
	}
	if distinct := len(slices.Compact(slices.Sorted(maps.Values(images)))); distinct != len(cases) {
		t.Errorf("%d branches are copied as %d names: %q", len(cases), distinct, images)
	}
	for where, query := range copyBranchPlaces {
		held := readCopyBranchPlace(t, database, query)
		if len(held) == 0 {
			t.Errorf("%s holds no branch", where)
		}
		for i, c := range cases {
			for _, image := range held[i+1] {
				if image != images[c.name] {
					t.Errorf("%s names the branch %q as %q, where branch_commits names it %q", where, c.name, image, images[c.name])
				}
			}
		}
	}
	checked := readCopyChecks(t, database, private, 1)
	if len(checked) != 1 || len(checked[0].Branches) != len(entries) {
		t.Fatalf("the private document's checks read %v, want one of %d branches", checked, len(entries))
	}
	for i, entry := range checked[0].Branches {
		if entry != images[entries[i]] {
			t.Errorf("the private document names the branch %q as %q, where branch_commits names it %q", entries[i], entry, images[entries[i]])
		}
	}
	if open := fmt.Sprint(readCopyChecks(t, database, public, 1)[0].Branches); open != "[octo/app:calibration/harbour octo/app:quokka7line/harbour]" {
		t.Errorf("the public document names the branches %s, want its own", open)
	}
	if after := readCopyBranchAgreements(t, database); !slices.Equal(after, agreed) || slices.Contains(agreed, 0) {
		t.Errorf("the rows whose branches the server finds equal are %v after the copy, want the source's %v, none of them 0", after, agreed)
	}
	return images
}

// TestEveryRegisteredBranchColumnIsReplacedByTheMap plants in every column that copyBranchColumns
// registers a branch of no public row, that branch as a full ref and inside a merge group's name, a
// sentence and an empty text, and the same texts at every path of copyBranchPaths and
// copyEventBranches. The general scrub leaves the columns to the map, so the map alone must take every
// word out, and each place names the branch alike. It leaves out a column that this server lacks, and
// an event whose type is no word of this server's.
func TestEveryRegisteredBranchColumnIsReplacedByTheMap(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	writeCopyBranchSource(t, database, false)
	if _, err := database.Pool.Exec(ctx, `update projects set visibility = 'private'`); err != nil {
		t.Fatal(err)
	}
	const planted = "harbour/topic/glacier"
	values := []string{planted, "refs/heads/" + planted, "refs/heads/gh-readonly-queue/" + planted + "/pr-77-" + strings.Repeat("0", 38) + "77", "Acquire BNPRIV-1 by topic 7", ""}
	forms := []*regexp.Regexp{
		regexp.MustCompile(`^([a-z]{7}/[a-z]{5}/[a-z]{7})$`),
		regexp.MustCompile(`^refs/heads/([a-z]{7}/[a-z]{5}/[a-z]{7})$`),
		regexp.MustCompile(`^refs/heads/gh-readonly-queue/([a-z]{7}/[a-z]{5}/[a-z]{7})/pr-77-0{38}77$`),
		regexp.MustCompile(`^([a-z]{7} [a-z]{6}-[a-z] [a-z]{2} [a-z]{5} [a-z])$`),
	}
	const inColumn = `select %s::text from %s where %[1]s is not null`
	lacks := func(table, column string) bool {
		t.Helper()
		var held bool
		if err := database.Pool.QueryRow(ctx, `select exists (select 1 from information_schema.columns where table_schema = 'public' and table_name = $1 and column_name = $2)`, table, column).Scan(&held); err != nil {
			t.Fatal(err)
		}
		return !held
	}
	places := map[string]string{}
	for table, registered := range copyBranchColumns {
		for _, column := range registered {
			if lacks(table, column) {
				continue
			}
			places[table+"."+column] = fmt.Sprintf(inColumn, quoteIdent(column), quoteIdent(table))
			for _, value := range values {
				tag, err := database.Pool.Exec(ctx, fmt.Sprintf(`update %[1]s set %[2]s = $1 where ctid = (select ctid from %[1]s where %[2]s is null or %[2]s <> all($2::text[]) order by ctid limit 1)`,
					quoteIdent(table), quoteIdent(column)), value, values)
				if value == "" && err != nil && strings.Contains(err.Error(), "violates check constraint") {
					continue
				}
				if err != nil || tag.RowsAffected() != 1 {
					t.Fatalf("plant %q in %s.%s: %d rows (%v)", value, table, column, tag.RowsAffected(), err)
				}
			}
		}
	}
	document := func(paths []string) string {
		t.Helper()
		whole := map[string]any{}
		for _, path := range paths {
			at, steps := whole, strings.Split(path, ".")
			for _, step := range steps[:len(steps)-1] {
				if at[step] == nil {
					at[step] = map[string]any{}
				}
				at = at[step].(map[string]any)
			}
			at[steps[len(steps)-1]] = values
		}
		encoded, err := json.Marshal(whole)
		if err != nil {
			t.Fatal(err)
		}
		return string(encoded)
	}
	const atPath = `select v #>> '{}' from %s t cross join lateral jsonb_path_query(t.%s, '$.%s[*]') v where jsonb_typeof(v) = 'string'`
	for table, held := range copyBranchPaths {
		for column, paths := range held {
			if lacks(table, column) {
				continue
			}
			tag, err := database.Pool.Exec(ctx, fmt.Sprintf(`update %[1]s set %[2]s = $1 where ctid = (select ctid from %[1]s order by ctid limit 1)`, quoteIdent(table), quoteIdent(column)), document(paths))
			if err != nil || tag.RowsAffected() != 1 {
				t.Fatalf("plant the branch in %s.%s: %d rows (%v)", table, column, tag.RowsAffected(), err)
			}
			for _, path := range paths {
				places[table+"."+column+" at "+path] = fmt.Sprintf(atPath, quoteIdent(table), quoteIdent(column), path)
			}
		}
	}
	for _, event := range copyEventBranches {
		for _, eventType := range event.types {
			if slices.ContainsFunc(copyWords(eventType), func(word string) bool { return !copyServerVocabulary[word] }) {
				continue
			}
			if _, err := database.Pool.Exec(ctx, `insert into events (project_key, seq, type, actor, payload, notify)
				select 'BNPRIV', 950000 + count(*), $1::text, '{"kind":"system","id":"architecture"}', $2::jsonb, false from events`, eventType, document(event.paths)); err != nil {
				t.Fatalf("plant the branch in the event %s: %v", eventType, err)
			}
			for _, path := range event.paths {
				places[eventType+" at "+path] = fmt.Sprintf(atPath, "events", "payload", path) + " and t.type = " + sqlLiteral(eventType)
			}
		}
	}
	if _, _, err := scrubPrivateData(ctx, database, nil, 9502, nil); err != nil {
		t.Fatalf("scrubPrivateData: %v", err)
	}
	read := func(place, query string) []string {
		t.Helper()
		rows, err := database.Pool.Query(ctx, query)
		if err != nil {
			t.Fatal(err)
		}
		held, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil || len(held) == 0 {
			t.Fatalf("read %s after the copy: %d values (%v)", place, len(held), err)
		}
		for _, value := range held {
			if word := regexp.MustCompile(`(?i)harbour|calibration|topic|glacier|quokka|quillwort|acquire|BNPRIV|BNPUB`).FindString(value); word != "" {
				t.Errorf("%s holds %q after the copy, which keeps %s", place, value, word)
			}
		}
		return held
	}
	names, sentences := map[string]bool{}, map[string]bool{}
	for place, query := range places {
		held := read(place, query)
		for i, form := range forms {
			copied := names
			if i == len(forms)-1 {
				copied = sentences
			}
			found := 0
			for _, value := range held {
				if image := form.FindStringSubmatch(value); image != nil {
					found++
					copied[image[1]] = true
				}
			}
			if found != 1 {
				t.Errorf("%s holds %d values of the form %s after the copy, want the one of %q: %q", place, found, form, values[i], held)
			}
		}
	}
	if len(names) != 1 || len(sentences) != 1 {
		t.Errorf("the places name the planted branch %v and the sentence %v, want one name for each", names, sentences)
	}
	for table, held := range copyBranchPaths {
		for column := range held {
			if lacks(table, column) {
				continue
			}
			read(table+"."+column, fmt.Sprintf(inColumn, quoteIdent(column), quoteIdent(table)))
		}
	}
}

// TestThePrivateBranchesOfACopyAreMadeUpWhole gives each part of a branch that no row shows to
// everyone a made-up text, though each of its words stands in a public branch, and keeps what has a
// mapping of its own: an issue key, a login, a session. A branch is public where a head of an issue
// everyone reads, a public project's event or its document names it whole; an author's own issue, a
// head of no issue and a table without an owner show nothing. Every place names a branch alike, and
// neither the order in which rows are written and read nor a stop and a resume changes a name.
func TestThePrivateBranchesOfACopyAreMadeUpWhole(t *testing.T) {
	t.Parallel()
	var forward, backward, resumed map[string]string
	t.Run("copies", func(t *testing.T) {
		t.Run("forward", func(t *testing.T) {
			t.Parallel()
			forward = copyBranchNames(t, false, false)
		})
		t.Run("backward", func(t *testing.T) {
			t.Parallel()
			backward = copyBranchNames(t, true, false)
		})
		t.Run("resumed", func(t *testing.T) {
			t.Parallel()
			resumed = copyBranchNames(t, false, true)
		})
	})
	if !maps.Equal(forward, backward) || !maps.Equal(forward, resumed) {
		t.Errorf("the copies name the branches %q in one order, %q in the other and %q after a resume", forward, backward, resumed)
	}
}

// TestABranchThatCanHaveNoNameOfItsOwnIsRefused maps branches that end at one name: two public
// spellings of a private repository, a private key whose made-up key a branch already names, and one
// letter each where every letter is taken. Whichever is met first, the copy refuses both and names
// neither. Ten one-letter branches have letters left, and get the same ten in either order, none of
// them a letter that the source held.
func TestABranchThatCanHaveNoNameOfItsOwnIsRefused(t *testing.T) {
	t.Parallel()
	renamed := copyVersionMaps{
		ids:   &copyPrivateIDs{},
		repos: []copyRename{{old: "acme/quokka", new: "kqzwx/plmnrt"}},
		keys:  []copyRename{{old: "BNPRIV", new: "QZXKWJ"}},
		seed:  9502,
	}
	letters := strings.Split("abcdefghijklmnopqrstuvwxyz", "")
	named := regexp.MustCompile(`(?i)quokka|BNPRIV|QZXKWJ|topic|"[a-z]"`)
	for _, c := range []struct {
		name, refusal string
		branches      []string
		public        bool
	}{
		{"two public spellings of one repository", "would both be copied as", []string{"sync/acme/quokka", "sync/Acme/Quokka"}, true},
		{"a made-up key that a branch names", "the name of another branch", []string{"BNPRIV/topic", "QZXKWJ/topic"}, true},
		{"no letter left", "the name of another branch", letters, false},
		{"letters left", "", letters[:10], false},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			var images []map[string]string
			for _, reversed := range []bool{false, true} {
				held := &copyBranches{public: map[string]bool{}, places: map[string]copyBranchPlace{}}
				met := slices.Clone(c.branches)
				if reversed {
					slices.Reverse(met)
				}
				for _, branch := range met {
					held.add("branch_commits.branch", branch, c.public)
				}
				branches, copied := newCopyBranchMap(held), map[string]string{}
				for _, branch := range met {
					image, err := branches.image(renamed, branch)
					if c.refusal != "" {
						if err == nil || !strings.Contains(err.Error(), c.refusal) || named.MatchString(err.Error()) {
							t.Errorf("the branch %q is copied as %q (%v), want a refusal that says %q and names none of the branches", branch, image, err, c.refusal)
						}
						continue
					}
					if err != nil || slices.Contains(c.branches, image) {
						t.Errorf("the branch %q is copied as %q (%v), want a name that no branch had", branch, image, err)
					}
					copied[branch] = image
				}
				images = append(images, copied)
			}
			if !maps.Equal(images[0], images[1]) || len(slices.Compact(slices.Sorted(maps.Values(images[0])))) != len(images[0]) {
				t.Errorf("the branches are copied as %q in one order and %q in the other, want one name each, the same in both", images[0], images[1])
			}
		})
	}
}

// TestAPrivateEventNamesABranchAsEveryRowDoes writes the branches that rows hold, and some that no row
// holds, into the payloads of a private project's architecture and stack lending events, beside the
// project's attestations, and stops the copy after the scrub of the payloads, where it writes the
// branch map. Until the map exists each branch has a mark in its place and neither a payload nor an
// attestation holds a word of it. The resumed copy names each branch as every row does, and one that
// only events name by the same rule, with its key and its login mapped. A field named branch
// elsewhere stays prose, a text that looks like a mark is none, and a public row stays as it was.
func TestAPrivateEventNamesABranchAsEveryRowDoes(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	const seed = 9502
	writeCopyBranchSource(t, database, false)
	lookAlike := "branch:00ff:" + strings.Repeat("ab", 32)
	cases := slices.DeleteFunc(copyBranchCases(), func(c copyBranchCase) bool { return len(c.owners) == 0 || c.owners[0] == "" })
	rows := len(cases)
	cases = append(cases,
		copyBranchCase{"crane/harbour", nil, `[a-z]{5}/[a-z]{7}`},
		copyBranchCase{"crane/BNPRIV-1-harbour", nil, `[a-z]{5}/KEY-1-[a-z]{7}`},
		copyBranchCase{copyBranchLogin + "/BNPUB-1", nil, `LOGIN/BNPUB-1`},
		copyBranchCase{lookAlike, nil, `[a-z]{6}:[a-z]{4}:[a-z]{64}`},
	)
	names := make([]string, len(cases))
	for i, c := range cases {
		names[i] = c.name
	}
	exec := func(statement string, args ...any) {
		t.Helper()
		if _, err := database.Pool.Exec(ctx, statement, args...); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	for _, statement := range []string{
		`select 'BNPRIV', 910000 + n, 'architecture.synced', '{"kind":"system","id":"architecture"}', jsonb_build_object('repo', 'octo/app', 'branch', name, 'commit', '', 'components', 3), false`,
		`select 'BNPRIV', 920000 + n, 'architecture.sync_failed', '{"kind":"system","id":"architecture"}', jsonb_build_object('repo', 'octo/app', 'branch', name, 'error', 'no harbour on ' || name), false`,
		`select 'BNPRIV', 930000 + n, 'merge_window.stack_lending_changed', '{"kind":"system","id":"merge-window"}', jsonb_build_object('repo', 'octo/app', 'pass', n, 'pass_at', '2026-12-01T10:20:30Z',
			'lending', jsonb_build_array(jsonb_build_object('lower', 1, 'lender', 2, 'stack', 3, 'trunk', 'main'), jsonb_build_object('lower', 4, 'lender', 5, 'stack', 6, 'trunk', name))), false`,
	} {
		exec(`insert into events (project_key, seq, type, actor, payload, notify) `+statement+` from unnest($1::text[]) with ordinality as b(name, n)`, names)
	}
	exec(`insert into events (project_key, seq, type, actor, payload, notify) values
		('BNPRIV', 940001, 'project.updated', '{"kind":"user","id":"alice"}', '{"branch":"topic/harbour"}', false),
		('BNPRIV', 940002, 'architecture.synced', '{"kind":"system","id":"architecture"}', '{"components":0,"detail":{"branch":"topic/harbour"}}', false),
		('BNPUB', 940003, 'architecture.synced', '{"kind":"system","id":"architecture"}', jsonb_build_object('branch', $1::text, 'components', 7), false)`, "branch:00fe:"+strings.Repeat("cd", 32))
	texts := func(query, project string) []string {
		t.Helper()
		held, err := database.Pool.Query(ctx, query, project)
		if err != nil {
			t.Fatal(err)
		}
		out, err := pgx.CollectRows(held, pgx.RowTo[string])
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	payloads := func(project string) []string {
		t.Helper()
		return texts(`select payload::text from events where project_key = $1 and seq > 900000 order by seq`, project)
	}
	contents := func(project string) []string {
		t.Helper()
		return append(payloads(project), texts(`select attestation::text from spec_check_results where project_key = $1 order by run_id`, project)...)
	}
	marksOf := func(project string) []string {
		t.Helper()
		var marks []string
		for _, payload := range payloads(project) {
			for _, mark := range copyBranchMarkRE.FindAllString(payload, -1) {
				if _, marked := readCopyBranchMark(seed, mark); marked {
					marks = append(marks, mark)
				}
			}
		}
		return marks
	}
	open := contents("BNPUB")
	checkpoint := stopCopyBranches(t, database, "branch_commits", "old.branch <> new.branch")

	words := regexp.MustCompile(`(?i)harbour|calibration|topic|glacier|quokka|crane|quarry|quillwort|BNPRIV`)
	for _, payload := range contents("BNPRIV") {
		if word := words.FindString(payload); word != "" {
			t.Errorf("a private row holds %s between the scrub and the branch map, which keeps %s", payload, word)
		}
	}
	marks := marksOf("BNPRIV")
	if len(marks) != 4*len(cases) {
		t.Errorf("the private events hold %d marks between the scrub and the branch map, want the %d branches they name", len(marks), 4*len(cases))
	}
	for _, mark := range marks {
		form, err := hex.DecodeString(strings.Split(mark, ":")[1])
		if word := words.Find(form); err != nil || word != nil {
			t.Errorf("the mark %s holds %s (%v), which keeps %s", mark, form, err, word)
		}
	}
	types, err := loadColumnTypes(ctx, database.Pool)
	if err != nil {
		t.Fatal(err)
	}
	if err := scrubTableTextCols(ctx, database.Pool, "events", copyRules["events"], types["events"], []string{"BNPRIV"}, seed, nil); err != nil {
		t.Fatal(err)
	}
	if again := marksOf("BNPRIV"); !slices.Equal(again, marks) {
		t.Errorf("a second scrub of the payloads changes their marks from %q to %q", marks, again)
	}
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	marked := newCopyBranchMap(&copyBranches{tables: []copyBranchTable{{name: "events", rows: "true", json: map[string][]string{"payload": {"branch"}}}}})
	if err := (copyVersionMaps{seed: seed, branches: marked}).checkBranchMarks(ctx, tx); err == nil || !strings.Contains(err.Error(), "still hold the mark of a branch") {
		t.Errorf("the check of the events before the branch map = %v, want a refusal of their marks", err)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}

	_, ids, err := scrubPrivateData(ctx, database, nil, seed, checkpoint)
	if err != nil {
		t.Fatalf("the resumed copy: %v", err)
	}
	key := ids.key("BNPRIV")
	var login string
	if err := database.Pool.QueryRow(ctx, `select login from user_issue_state where issue_key = $1`, key+"-1").Scan(&login); err != nil {
		t.Fatal(err)
	}
	held := map[string]map[int][]string{
		"architecture.synced":      readCopyBranchPlace(t, database, `select seq - 910000, payload->>'branch' from events where type = 'architecture.synced' and seq between 910001 and 919999`),
		"architecture.sync_failed": readCopyBranchPlace(t, database, `select seq - 920000, payload->>'branch' from events where type = 'architecture.sync_failed'`),
		"stack_lending_changed":    readCopyBranchPlace(t, database, `select seq - 930000, payload->'lending'->1->>'trunk' from events where type = 'merge_window.stack_lending_changed'`),
	}
	sources := map[string]string{}
	for i, c := range cases {
		form := regexp.MustCompile("^" + strings.NewReplacer("KEY", key, "LOGIN", login).Replace(c.want) + "$")
		for event, images := range held {
			if len(images[i+1]) != 1 || !form.MatchString(images[i+1][0]) {
				t.Errorf("the private %s names the branch %q as %q, want one name of the form %s", event, c.name, images[i+1], form)
				continue
			}
			if first, named := sources[c.name]; named && first != images[i+1][0] {
				t.Errorf("the private events name the branch %q as %q and as %q", c.name, first, images[i+1][0])
			}
			sources[c.name] = images[i+1][0]
		}
	}
	rowsOf := readCopyBranchPlace(t, database, copyBranchPlaces["architecture_sources.branch"])
	all := copyBranchCases()
	for _, c := range cases[:rows] {
		place := slices.IndexFunc(all, func(o copyBranchCase) bool { return o.name == c.name }) + 1
		if len(rowsOf[place]) != 1 || rowsOf[place][0] != sources[c.name] {
			t.Errorf("the private events name the branch %q as %q, where its architecture source names it %q", c.name, sources[c.name], rowsOf[place])
		}
	}
	if left := append(marksOf(key), marksOf("BNPUB")...); len(left) != 0 {
		t.Errorf("the copy's events still hold the marks %q", left)
	}
	var shown []string
	for _, c := range cases {
		if c.want == c.name {
			shown = append(shown, c.name, "")
		}
	}
	copied := contents(key)
	for _, payload := range copied {
		if word := words.FindString(strings.NewReplacer(shown...).Replace(payload)); word != "" {
			t.Errorf("a private row holds %s after the copy, which keeps %s outside a public branch", payload, word)
		}
	}
	for _, seq := range []int{940001, 940002} {
		var prose string
		if err := database.Pool.QueryRow(ctx, `select coalesce(payload->>'branch', payload->'detail'->>'branch') from events where seq = $1`, seq).Scan(&prose); err != nil {
			t.Fatal(err)
		}
		if prose == sources["topic/harbour"] || strings.HasPrefix(prose, copyBranchMarkLead) {
			t.Errorf("event %d, which names no branch of the server's, holds %q in its field named branch, want prose", seq, prose)
		}
	}
	if after := contents("BNPUB"); !slices.Equal(after, open) {
		t.Errorf("the public rows are %q after the copy, want them as they were, %q", after, open)
	}
	if _, _, err := scrubPrivateData(ctx, database, nil, seed, checkpoint); err != nil {
		t.Fatalf("a second run of the finished scrub: %v", err)
	}
	if again := contents(key); !slices.Equal(again, copied) {
		t.Errorf("a second run of the finished scrub changes the private rows from %q to %q", copied, again)
	}
}

// TestARefusedPrivateBranchIsFoundByItsPlaceAndDigest gives a private project 27 branches that
// differ in one letter, one more than their form has names. The refusal goes to a Job's log, so it
// holds no word of them, and the place and the digest it gives instead lead to the row of each.
func TestARefusedPrivateBranchIsFoundByItsPlaceAndDigest(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	for _, statement := range []string{
		`insert into projects (key, name, default_assignee, visibility) values ('BNPRIV', 'Private', 'alice', 'private')`,
		`insert into issues (key, project_key, number, title, status, created_by, rank) values ('BNPRIV-1', 'BNPRIV', 1, 'Private', 'todo', '{"kind":"user","id":"alice"}', 'a')`,
		`insert into user_issue_state (login, issue_key) values ('` + copyBranchLogin + `', 'BNPRIV-1')`,
		`insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key)
			select 'octo/app', n, lpad(n::text, 40, '0'), '` + copyBranchLogin + `/BNPRIV-1/' || case n when 27 then 'A' else chr(96 + n) end, 'main', 'open', 'BNPRIV-1' from generate_series(1, 27) n`,
	} {
		if _, err := database.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	_, _, err := scrubPrivateData(ctx, database, nil, 9502, nil)
	if err == nil || !strings.Contains(err.Error(), "would both be copied as") {
		t.Fatalf("the copy of 27 branches of a form with 26 names = %v, want a refusal of two of them", err)
	}
	if word := regexp.MustCompile(`(?i)` + copyBranchLogin + `|BNPRIV`).FindString(err.Error()); word != "" {
		t.Errorf("the refusal %q holds the private word %s", err, word)
	}
	places := regexp.MustCompile(`the branch in pull_request_heads\.head_ref, digest ([0-9a-f]{12}),`).FindAllStringSubmatch(err.Error(), -1)
	if len(places) != 2 || places[0][1] == places[1][1] {
		t.Fatalf("the refusal %q names the places %q, want those of two branches", err, places)
	}
	for _, place := range places {
		var found []string
		if err := database.Pool.QueryRow(ctx, `select array_agg(head_ref) from pull_request_heads
			where left(encode(sha256(convert_to('9502:' || head_ref, 'UTF8')), 'hex'), 12) = $1`, place[1]).Scan(&found); err != nil {
			t.Fatal(err)
		}
		if len(found) != 1 || !strings.HasPrefix(found[0], copyBranchLogin+"/BNPRIV-1/") {
			t.Errorf("the digest %s finds the branches %q, want one of the private branches", place[1], found)
		}
	}
}

// TestARefusedPrivateDocumentIsNotQuoted reads a check that continues a paragraph, whose line the
// parser quotes in its refusal, with the private branch that the check names.
func TestARefusedPrivateDocumentIsNotQuoted(t *testing.T) {
	t.Parallel()
	markdown := "The notes.\n    :::check{#held surface=\"cli\" run=\"go test ./held\" branches=\"topic/harbour\"}\nThe held check.\n"
	if _, err := pmdoc.VersionSourceSpans(markdown); err == nil || !strings.Contains(err.Error(), "topic/harbour") {
		t.Fatalf("the parser's refusal = %v, want one that quotes the branch, or this test holds nothing back", err)
	}
	if _, err := privateDocumentSpans(markdown); err == nil || strings.Contains(err.Error(), "harbour") {
		t.Errorf("the refusal of the private document = %v, want one that quotes none of it", err)
	}
}

// TestTwoNamesThatWouldReadAlikeInAJSONPlaceAreRefused gives one public branch the word that the id
// rule made up for a word of another. No text of the place tells the two apart, so the copy refuses
// them, and it names neither.
func TestTwoNamesThatWouldReadAlikeInAJSONPlaceAreRefused(t *testing.T) {
	t.Parallel()
	ids := &copyPrivateIDs{words: map[string]string{"quokkaline": "wvxqzjkpyb"}}
	held := &copyBranches{public: map[string]bool{}, values: map[string]bool{}, places: map[string]copyBranchPlace{}}
	for _, branch := range []string{"quokkaline/topic", "wvxqzjkpyb/topic"} {
		held.values[branch] = true
		held.add("branch_commits.branch", branch, true)
	}
	restored, err := copyVersionMaps{ids: ids, seed: 9502, branches: newCopyBranchMap(held)}.restoredBranches()
	if err == nil || !strings.Contains(err.Error(), "would read alike in a JSON place") {
		t.Fatalf("the names to write = %v (%v), want a refusal", restored, err)
	}
	if word := regexp.MustCompile(`quokkaline|wvxqzjkpyb|topic`).FindString(err.Error()); word != "" {
		t.Errorf("the refusal %q holds the word %s of a branch", err, word)
	}
}
