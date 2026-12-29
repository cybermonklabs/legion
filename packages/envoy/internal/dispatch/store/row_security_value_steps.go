package store

import (
	"fmt"
	"slices"
	"strings"
)

// AgentRootLockNamespace is the first key of the advisory lock on the root of an Agent thread. A dismissal takes it alone, and
// the trigger user_agent_thread_dismissed_clear takes it shared for a session's reply.
const AgentRootLockNamespace int32 = 0x44534D53

// ConversationFileLockNamespace is the first key of the advisory lock that the new versions of all conversation files share.
const ConversationFileLockNamespace int32 = 0x434F4E56

// conversationFileLockSQL lets one new version of a conversation's file at a time pass its keys on. Two such files whose
// comments link to each other would otherwise each hold a comment that the other's link needs.
func conversationFileLockSQL() string {
	return fmt.Sprintf(`  if exists (select from public.artifacts held where held.id = new.artifact_id and held.project_key is null) then
    perform pg_advisory_xact_lock(%d, 0);
  end if;
`, ConversationFileLockNamespace)
}

func itemLockKey(repository, number string) string {
	return ValueLockKey("pull_request_items", repository+" || '#' || "+number)
}

// stampValueSteps takes a shared lock on each value by which row t finds a parent that another transaction can be
// storing: every commit (RowSecurityParent.Value), since a further pull request can bring it, and each number whose
// item is missing. It is a statement of its own, so under read committed the reads after it see what the parent's
// insert left. The numbers come first, as an item is stored before its commits.
func (l RowSecurityList) stampValueSteps(name string) (string, error) {
	table := l[name]
	var looked, commits []string
	read := []string{}
	take := func(sql string) error {
		columns, err := columnsRead(sql, "t")
		read = append(read, columns...)
		return err
	}
	finds := func(edge RowSecurityParent) bool { return edge.Table == "pull_request_items" && edge.Late }
	// Before the stage of the source rule no table says which numbers it holds, and that stage replaces every stamp of these.
	if table.SourceRule && slices.ContainsFunc(table.edges(), finds) {
		if table.PullRequests == "" {
			return "", fmt.Errorf("row security: %s finds an item by its number and does not say in PullRequests which numbers it holds, so its stamp cannot take their locks", name)
		}
		repository := ItemRepositorySQL(table.repository())
		looked = append(looked, "select 0 as place, "+itemLockKey(repository, "named.number")+" as key from (select "+listedPullRequestNumber+
			" as number from jsonb_array_elements("+table.PullRequests+") listed(number)) named where named.number > 0 and not exists (select from public.pull_request_items item where item.repo = "+
			repository+" and item.number = named.number)")
		if err := take(repository + " " + table.PullRequests); err != nil {
			return "", err
		}
	}
	for _, edge := range table.edges() {
		if edge.Value == "" {
			continue
		}
		commits = append(commits, ValueLockKey(edge.Table, edge.Value))
		if err := take(edge.Value); err != nil {
			return "", err
		}
	}
	if len(commits) != 0 {
		looked = append(looked, "select 1 as place, unnest(array["+strings.Join(commits, ", ")+"]) as key")
	}
	if len(looked) == 0 {
		return "", nil
	}
	slices.Sort(read)
	return "if tg_op = 'INSERT' or " + changedColumns(slices.Compact(read)) + " then\n  " +
		sharedValueLocks("select distinct place, key from ("+strings.Join(looked, " union all ")+") looked where key is not null order by place, key") + "\nend if;\n", nil
}

const itemValueLocks = "20261229080711_item_value_locks"

// ItemValueLockMigration renders the triggers by which a new item, and a new commit of one, waits for each row that looked for
// it (stampValueSteps).
func ItemValueLockMigration() RowSecurityMigration {
	return RowSecurityMigration{
		Name: itemValueLocks,
		Up: `-- A row that finds no item of its pull request, or none with its commit, takes a shared lock on that number or commit. A new
-- item or commit takes the lock alone, so it waits for such a row and then gives it its keys. The table lock lets every open
-- insert end first: one from before these triggers would take no lock.
set local lock_timeout = '500ms';
lock table public.pull_request_item_heads, public.pull_request_items in share row exclusive mode nowait;
` + ValueLockTriggerSQL("pull_request_items", "new.repo || '#' || new.number", 0, "repo", "number") +
			ValueLockTriggerSQL("pull_request_item_heads", "new.head_sha", 0, "repo", "number", "head_sha", "head_ref", "read_via"),
		Down: `set local lock_timeout = '500ms';
drop trigger pull_request_item_heads_value_lock on public.pull_request_item_heads;
drop trigger pull_request_items_value_lock on public.pull_request_items;
drop function public.pull_request_item_heads_value_lock();
drop function public.pull_request_items_value_lock();
`,
	}
}
