package store

import (
	"context"
	"maps"
	"slices"
	"strings"
	"testing"
)

// repoColumnsThePassNeverWrites are the columns of the migrated schema whose name says they hold
// a repository and that the pass leaves as they are, each with its reason, which the package
// comment of repo_rename_pass.go gives where it names the column.
var repoColumnsThePassNeverWrites = map[string]string{
	"repo_projects.repo": "the rename pairs themselves",
	"spec_check_results.repository": "the record of one CI run, with its repository as the run's results " +
		"token named it: nothing updates or deletes such a row, and no read selects or compares by it",
	"check_states.repo": "the settler's published states, which a reader keys by repository: the pass's " +
		"write of a pull request's row marks its issue owed (check_states_owe_head), and the settle " +
		"publishes each state under the new name with an event and deletes the state under the old one",
	"check_state_sets.repo": "the settler's published set of checks at each head, which a reader keys by " +
		"repository: the settle the pass's write owes publishes each head's set under the new name and " +
		"deletes the set under the old one, as it does each state",
	"pull_request_former_heads.repo": "follows its pull_request_heads row's new name through its foreign " +
		"key (on update cascade), as pull_request_texts.repo does, and goes with a head row the pass deletes " +
		"(on delete cascade)",
	"pull_request_texts.repo": "follows its pull_request_heads row's new name through its foreign key " +
		"(on update cascade), and goes with a head row the pass deletes (on delete cascade)",
	"pull_request_texts.head_repo": "the head repository of one read of GitHub: no statement of the server " +
		"writes a texts row after the read stored it",
	"issue_resolved.repo": "the stored answer of each issue's repository walk, which the trigger " +
		"issues_issue_resolved_update recomputes when the pass writes issues.repo (20261205103100)",
	"delivery_changes_pending.repo": "its writers, the issue_facts and issue_filings change triggers " +
		"(20261117100002, 20261117100019), store a project's key there, not a repository",
	"spec_sources.repo": "a project's spec source, spelled as its repository mapping (repo_projects.repo) " +
		"spells it, which the pass never writes either; only the project's spec-source routes read it",
	"merge_group_cancel_calls.repo":   mergeGroupCancelRepository,
	"merge_group_cancel_events.repo":  mergeGroupCancelRepository,
	"merge_window_merge_groups.repo":  mergeWindowRepository,
	"merge_window_passes.repo":        mergeWindowRepository,
	"merge_window_post_attempts.repo": mergeWindowRepository,
	"merge_window_queues.repo":        mergeWindowRepository,
	"merge_window_repositories.repo":  mergeWindowRepository,
	"merge_window_verdicts.repo":      mergeWindowRepository,
	"pull_request_reviews.repo":       mergeWindowRepository,
	"pull_request_window_checks.repo": mergeWindowRepository,
	"pull_request_window_facts.repo":  mergeWindowRepository,
}

// mergeWindowRepository is the reason of the merge window's own tables: each names a repository
// as DISPATCH_MERGE_WINDOW_REPOS names it, and the window reads and writes it by that name.
const mergeWindowRepository = "the merge window's record of a repository, under the name " +
	"DISPATCH_MERGE_WINDOW_REPOS gives it, which the window reads and writes by that name alone: a rename " +
	"is a change of that setting, and no statement reads a row under a name the setting no longer gives"

// mergeGroupCancelRepository is the reason of the merge-group cancel's two tables
// (20261206044103_merge_group_cancel): each names a repository as an entry of
// DISPATCH_MERGE_GROUP_CANCELS names it, and the cancel reads and writes it by that name.
const mergeGroupCancelRepository = "the merge-group cancel's record of a repository, under the name " +
	"DISPATCH_MERGE_GROUP_CANCELS gives it: the intake records each event under its entry's name, the worker " +
	"acts on an event only while an entry names its repository and workflow and hands off any other, and " +
	"each force-cancel's row is read by its event's repository. A rename is a change of that setting, and " +
	"the record is kept 72 hours (cancel.Retention)"

// TestEveryRepositoryColumnIsAFieldOfThePass reads the migrated schema, not a list: each text or
// text[] column of a table of the public schema whose name is repo, or ends in _repo, _repos or
// _repository, is a column a line of repoRenameLines writes, or one the pass never writes, for a
// reason named above. So a migration that adds a repository column fails here until it gives the
// column a line or a reason, rather than leaving rows under an old name that a reader keyed by the
// new one never finds. An entry above that the schema does not hold fails too, so no reason
// outlives its column.
func TestEveryRepositoryColumnIsAFieldOfThePass(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openTestStore(t)
	rows, err := store.Pool.Query(ctx, `
		select c.table_name || '.' || c.column_name
		from information_schema.columns c
		join information_schema.tables t on t.table_schema = c.table_schema and t.table_name = c.table_name
		where c.table_schema = 'public' and t.table_type = 'BASE TABLE'
		  and c.column_name ~ '^(.*_)?repo(s|sitory)?$'
		  and c.udt_name in ('text', 'varchar', '_text', '_varchar')
		order by 1`)
	if err != nil {
		t.Fatalf("read the repository columns: %v", err)
	}
	defer rows.Close()
	var columns []string
	for rows.Next() {
		var column string
		if err := rows.Scan(&column); err != nil {
			t.Fatalf("read a repository column: %v", err)
		}
		columns = append(columns, column)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the repository columns: %v", err)
	}
	if len(columns) == 0 {
		t.Fatal("the migrated schema has no repository column the reading finds: it cannot tell a column the pass misses")
	}
	pair := RepoRename{From: "sjawhar/legion", To: "cybermonklabs/legion"}
	r := repoRename{RepoRename: pair, url: NewRepoURLRule(pair.From, pair.To)}
	var written []string
	for _, line := range repoRenameLines {
		for _, step := range line.steps(r) {
			if step.write != "" {
				written = append(written, step.table+"."+step.write)
			}
		}
	}
	for _, column := range columns {
		if slices.Contains(written, column) {
			continue
		}
		if _, never := repoColumnsThePassNeverWrites[column]; never {
			continue
		}
		t.Errorf("%s holds a repository and no line of repoRenameLines writes it (the lines write %s)",
			column, strings.Join(written, ", "))
	}
	for _, column := range slices.Sorted(maps.Keys(repoColumnsThePassNeverWrites)) {
		if !slices.Contains(columns, column) {
			t.Errorf("%s is listed as a column the pass never writes, and the schema has no such column", column)
		}
		if slices.Contains(written, column) {
			t.Errorf("%s is listed as a column the pass never writes, and a line of repoRenameLines writes it", column)
		}
	}
}
