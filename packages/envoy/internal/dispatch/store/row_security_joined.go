//go:build testhooks

package store

import (
	"regexp"
	"slices"
	"strings"
)

const (
	joinedFunctions   = "20270102150006_joined_row_security_functions"
	joinedRowSecurity = "20270102150007_joined_row_security"
)

var joinedOnePlanTables = []string{
	"graph_nodes", "graph_tuples", "issue_resolved", "merge_window_stack_lending", "message_block_refs", "priority_members",
	"priority_nodes", "priority_tuples", "pull_request_heads", "pull_request_items", "workflow_nodes", "workflow_tuples",
}

const joinedRowSecurityHeader = `-- The stamps, the propagation and the owner-run readers of every surface, from one registry. The content stages installed
-- those that their own registry knew, and this replaces each one that differs. A row that was written to a table without a
-- stamp holds no keys until the key fill, whose last walk gives the suggestions that a content stage stamped the keys of
-- their graph nodes.
-- A suggestion follows its graph node from here on, and a row that names an issue that is not there yet follows that issue when
-- it comes, so a step of the key fill that has begun over one of these tables begins again. A fill that has begun and has not
-- ended pauses, wherever it stands: the server of the release before, which runs until this one has taken its place, could
-- otherwise end such a step under the rule that it knows, and nobody would begin it again. And a batch of that server that
-- changes the keys of a row changes those of its graph node too from here on, which that server does not expect, so it would stop
-- the fill.
set local lock_timeout = '500ms';
`

var (
	createdObject = regexp.MustCompile(`(?m)^create (?:or replace )?(?:function public\.(\w+)\(|trigger (zz_row_security_\w+) [^;]*? on public\.(\w+)\b)`)
	functionBody  = regexp.MustCompile(`\bas (\$\w*\$)`)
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

func stampedRelations(classes RowSecurityList) []string {
	var names []string
	for name, table := range classes {
		if table.installed() && len(table.CustomKeyColumns) == 0 {
			names = append(names, name)
		}
	}
	return names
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

type stageChange struct{ up, down []string }

func (change *stageChange) take(up, down string) {
	change.up, change.down = append(change.up, up), append(change.down, down)
}

func (change stageChange) sql() (up, down string) {
	slices.Reverse(change.down)
	return strings.Join(change.up, ""), strings.Join(change.down, "")
}

func changedObjects(names []string, texts, before map[string]string) (added, replaced stageChange) {
	for _, name := range names {
		held, found := before[name]
		switch {
		case held == texts[name]:
		case found:
			replaced.take(texts[name], held)
		case strings.HasPrefix(name, "trigger "):
			replaced.take(texts[name], "drop "+name+";\n")
		default:
			added.take(texts[name], "drop "+name+";\n")
		}
	}
	return added, replaced
}

func forgetsVersion(migration string) string {
	return "delete from public.schema_migrations where version = " + migration[:len(migrationVersion)] + ";\n"
}

var propagatedFirstHere = []string{"issues"}

var judgedAnewHere = []string{
	"issue_facts", "issue_filings", "issue_sessions", "issue_task_progress_rules", "question_owner_revisions", "write_suggestions",
}

func pausesFillAndWalksAgain(steps []string) string {
	return `do $$
begin
  update key_fills set next_block = 0, stale = 0, done_at = null
  where started_at is not null and table_name in (` + QuoteLiterals(steps) + `);
  if exists (select from key_fills where started_at is not null and started_at is distinct from done_at)
    and exists (select from key_fills where done_at is null) then
    update key_fill_control set paused = true, stopped_because = case
      when stopped_because like 'The key fill ran until %_messages_left stopped it.%' or stopped_because ~ ': SQLSTATE 42(P01|703): ' then null
      else stopped_because end;
  end if;
end
$$;
`
}

// RowSecurityJoinedMigrations renders each function and trigger of the registry that the migrations before them make in
// another form, or not at all. Each Down restores that form. Those migrations render from releasedRegistry, in which no graph
// relation and no table about a pull request has a stamp, and no row takes the lock on a name that it holds. It gives issues a
// propagation, and no migration before these installs one, so it counts as absent. The lock function of the going requests
// stands as the content stage installed it. The first file holds the new functions alone. A function that a stored trigger
// calls already is replaced in the second file, together with the triggers.
func RowSecurityJoinedMigrations() ([]RowSecurityMigration, error) {
	_, before, err := joinedObjects(releasedRegistry, contentFinalRegistry())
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
	added, replaced := changedObjects(names, texts, before)
	functions, functionsDown := added.sql()
	changes, changesDown := replaced.sql()
	return []RowSecurityMigration{
		{
			Name: joinedFunctions,
			Up:   "-- The functions of the next file's triggers. They lock no table, so a refused try of its locks makes none of them again.\n" + functions,
			Down: "set local lock_timeout = '500ms';\n" + functionsDown + forgetsVersion(joinedFunctions),
		},
		{
			Name: joinedRowSecurity,
			Up:   triggersAtOnce(joinedRowSecurityHeader+changes) + pausesFillAndWalksAgain(judgedAnewHere),
			Down: "set local lock_timeout = '500ms';\n" + changesDown + forgetsVersion(joinedRowSecurity),
		},
	}, nil
}
