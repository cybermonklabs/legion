//go:build testhooks

package store

import (
	"regexp"
	"slices"
	"strings"
)

const (
	joinedFunctions   = "20270102000006_joined_row_security_functions"
	joinedRowSecurity = "20270102000007_joined_row_security"
)

var joinedOnePlanTables = []string{
	"ask_block_refs",
	"block_refs",
	"branch_commits",
	"ci_check_map_heads",
	"ci_check_maps",
	"ci_check_runs",
	"ci_check_suites",
	"ci_commit_statuses",
	"ci_merged_head_runs",
	"ci_workflow_jobs",
	"ci_workflow_runs",
	"comment_block_refs",
	"commit_holds",
	"commit_pull_reads",
	"delivery_changes",
	"delivery_pull_requests",
	"delivery_run_jobs",
	"delivery_run_warnings",
	"delivery_runs",
	"deploys",
	"graph_nodes",
	"graph_tuples",
	"issue_resolved",
	"merge_bot_merges",
	"merge_bot_outcomes",
	"merge_bot_pull_request_claims",
	"merge_bot_run_causes",
	"merge_bot_staging_cancels",
	"merge_bot_staging_left",
	"merge_bot_staging_pushes",
	"merge_bot_stagings",
	"merge_bot_tells",
	"merge_bot_tree_checks",
	"merge_window_code_owners",
	"merge_window_events",
	"merge_window_label_writes",
	"merge_window_merge_groups",
	"merge_window_repositories",
	"merge_window_stack_lending",
	"message_block_refs",
	"priority_members",
	"priority_nodes",
	"priority_tuples",
	"pull_request_event_window_checks",
	"pull_request_former_heads",
	"pull_request_heads",
	"pull_request_item_heads",
	"pull_request_items",
	"pull_request_reviews",
	"pull_request_window_check_first_reads",
	"pull_request_window_checks",
	"pull_request_window_facts",
	"pull_request_window_files",
	"refs",
	"workflow_nodes",
	"workflow_tuples",
}

const joinedRowSecurityHeader = `-- The stamps, the propagation and the owner-run readers of every surface, from one registry. The content stages installed
-- those that their own registry knew, and this replaces each one that differs. A row that was written to a table without a
-- stamp holds no keys until the key fill, whose last walk gives the suggestions that a content stage stamped the keys of
-- their graph nodes.
set local lock_timeout = '500ms';
`

var (
	createdObject  = regexp.MustCompile(`(?m)^create (?:or replace )?(?:function public\.(\w+)\(|trigger (zz_row_security_\w+) [^;]*? on public\.(\w+)\b)`)
	functionBody   = regexp.MustCompile(`\bas (\$\w*\$)`)
	droppedTrigger = regexp.MustCompile(`(?m)^drop trigger [^;]*;\n`)
)

func createdObjects(sql string) (around string, names []string, texts map[string]string) {
	texts = map[string]string{}
	var kept strings.Builder
	for {
		at := createdObject.FindStringSubmatchIndex(sql)
		if at == nil {
			kept.WriteString(sql)
			return kept.String(), names, texts
		}
		kept.WriteString(sql[:at[0]])
		sql = sql[at[0]:]
		name, end := "", 0
		if at[2] < 0 {
			name = "trigger " + sql[at[4]-at[0]:at[5]-at[0]] + " on public." + sql[at[6]-at[0]:at[7]-at[0]]
			end = strings.Index(sql, ";\n") + len(";\n")
		} else if tag := functionBody.FindStringSubmatchIndex(sql); tag != nil {
			quote := sql[tag[2]:tag[3]] + ";\n"
			if closed := strings.Index(sql[tag[3]:], quote); closed >= 0 {
				end = tag[3] + closed + len(quote)
				called := "function public." + sql[at[2]-at[0]:at[3]-at[0]] + "("
				if rest := sql[end:]; strings.HasPrefix(rest, "revoke all on "+called) {
					name, _, _ = strings.Cut(strings.TrimPrefix(rest, "revoke all on "), " from ")
					end += strings.Index(rest, ";\n") + len(";\n")
				}
				if rest := sql[end:]; name != "" && strings.HasPrefix(rest, "grant execute on "+called) {
					end += strings.Index(rest, ";\n") + len(";\n")
				}
			}
		}
		if name == "" {
			line := strings.Index(sql, "\n") + 1
			kept.WriteString(sql[:line])
			sql = sql[line:]
			continue
		}
		if _, found := texts[name]; !found {
			names = append(names, name)
		}
		texts[name] = strings.Replace(sql[:end], "create function ", "create or replace function ", 1)
		sql = sql[end:]
	}
}

func joinedObjects(classes, lockedByGoing RowSecurityList) ([]string, map[string]string, error) {
	keys, err := writerKeysSQL(classes)
	if err != nil {
		return nil, nil, err
	}
	statements, err := rowSecuritySQL(classes, stampedRelations(classes))
	if err != nil {
		return nil, nil, err
	}
	goingLocks, err := rowSecurityGoingLocks(lockedByGoing)
	if err != nil {
		return nil, nil, err
	}
	_, names, texts := createdObjects(keys + statements.Stamps + goingLocks +
		classes.commentSideTableWatermarkSQL(commentSideTables, map[string][]string{"comment_deliveries": {"error_author"}}))
	return names, texts, nil
}

func joinedStage(classes RowSecurityList) ([]string, map[string]string, error) {
	if err := classes.refuseMissingSources(); err != nil {
		return nil, nil, err
	}
	return joinedObjects(classes, classes)
}

func changedObjects(names []string, texts, before map[string]string) (up, down string) {
	var changed strings.Builder
	var restored []string
	for _, name := range names {
		held, found := before[name]
		if held == texts[name] {
			continue
		}
		changed.WriteString(texts[name])
		if !found {
			held = "drop " + name + ";\n"
		}
		restored = append(restored, held)
	}
	slices.Reverse(restored)
	return changed.String(), strings.Join(restored, "")
}

func forgetsVersion(migration string) string {
	return "delete from public.schema_migrations where version = " + migration[:len(migrationVersion)] + ";\n"
}

func apartFromTriggers(sql string) (functions, triggers string) {
	for _, statement := range []*regexp.Regexp{droppedTrigger, installedTrigger} {
		sql = statement.ReplaceAllStringFunc(sql, func(trigger string) string {
			triggers += trigger
			return ""
		})
	}
	return sql, triggers
}

const windowCheckVersionsSQL = `create or replace trigger pull_request_window_checks_version
  before insert or update of repo, number, head_sha, settlement, failed_checks, unread, updated_at, version on public.pull_request_window_checks
  for each row execute function public.pull_request_window_checks_version();
create or replace trigger pull_request_event_window_checks_version
  before insert or update of repo, number, head_sha, settlement, failed_checks, unread, updated_at, version on public.pull_request_event_window_checks
  for each row execute function public.pull_request_window_checks_version();
`

const windowCheckVersionsDownSQL = `create or replace trigger pull_request_window_checks_version
  before insert or update on public.pull_request_window_checks
  for each row execute function public.pull_request_window_checks_version();
create or replace trigger pull_request_event_window_checks_version
  before insert or update on public.pull_request_event_window_checks
  for each row execute function public.pull_request_window_checks_version();
`

var propagatedFirstHere = []string{"delivery_runs", "issues"}

// RowSecurityJoinedMigrations renders each function and trigger of the registry that the migrations before them make in
// another form, or not at all. Each Down restores that form. Those migrations render from releasedRegistry, in which no graph
// or delivery relation has a stamp and no row takes the lock on a name that it holds. It gives delivery_runs and issues a
// propagation, and no migration before these installs one, so it counts as absent. The lock function of the going requests
// stands as the content stage installed it.
func RowSecurityJoinedMigrations() ([]RowSecurityMigration, error) {
	_, before, err := joinedObjects(releasedRegistry, contentSQLRegistry())
	if err != nil {
		return nil, err
	}
	for _, name := range propagatedFirstHere {
		delete(before, "function public."+name+"_row_security_propagate()")
		delete(before, "trigger zz_row_security_propagate on public."+name)
	}
	names, texts, err := joinedStage(RowSecurityClasses)
	if err != nil {
		return nil, err
	}
	changed, restored := changedObjects(names, texts, before)
	functions, triggers := apartFromTriggers(changed + windowCheckVersionsSQL)
	functionsBefore, triggersBefore := apartFromTriggers(windowCheckVersionsDownSQL + restored)
	return []RowSecurityMigration{
		{
			Name: joinedFunctions,
			Up:   "-- The functions of the next file's triggers. They lock no table, so a refused try of its locks makes none of them again.\n" + functions,
			Down: "set local lock_timeout = '500ms';\n" + functionsBefore + forgetsVersion(joinedFunctions),
		},
		{
			Name: joinedRowSecurity,
			Up:   triggersAtOnce(joinedRowSecurityHeader+triggers) + "insert into public.backlink_pending (kind, key) values ('everything', '');\n",
			Down: "set local lock_timeout = '500ms';\n" + triggersBefore + forgetsVersion(joinedRowSecurity),
		},
	}, nil
}
