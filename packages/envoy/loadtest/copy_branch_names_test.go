package main

import (
	"context"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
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
			":::check{#open surface=\"cli\" run=\"go test ./open\" branches=\"octo/app:calibration/harbour\"}\nThe open check.\n:::\n")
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
		values ('BNPUB', 900001, 'architecture.synced', '{"kind":"system","id":"architecture"}', '{"repo":"octo/app","branch":"glacier/topic","commit":"","components":0}', false)`)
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
		checkpoint = stopCopyBranches(t, database, "branch_commits", "old.branch <> new.branch")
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
	if open := fmt.Sprint(readCopyChecks(t, database, public, 1)[0].Branches); open != "[octo/app:calibration/harbour]" {
		t.Errorf("the public document names the branches %s, want its own", open)
	}
	if after := readCopyBranchAgreements(t, database); !slices.Equal(after, agreed) || slices.Contains(agreed, 0) {
		t.Errorf("the rows whose branches the server finds equal are %v after the copy, want the source's %v, none of them 0", after, agreed)
	}
	return images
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
