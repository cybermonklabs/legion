package store

import (
	"fmt"
	"slices"
	"strings"
)

// AgentRootLockNamespace is the first key of the advisory lock on the root of an Agent thread. A dismissal takes it alone, and
// the trigger user_agent_thread_dismissed_clear takes it shared for a session's reply.
const AgentRootLockNamespace int32 = 0x44534D53

func itemLockKey(repository, number string) string {
	return ValueLockKey("pull_request_items", repository+" || '#' || "+number)
}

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
		commits = append(commits, ValueLockKey(l.valueLockOf(edge.Table), edge.Value))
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
	locks := sharedValueLocks("select distinct place, key from (" + strings.Join(looked, " union all ") + ") looked where key is not null order by place, key")
	if table.Commits != "" {
		held, err := columnsRead(table.Commits, "t")
		if err != nil {
			return "", err
		}
		read = append(read, held...)
		locks = fmt.Sprintf("perform case when named.alone then pg_advisory_xact_lock(%[1]d, named.key) else pg_advisory_xact_lock_shared(%[1]d, named.key) end"+
			" from (select place, key, bool_or(alone) as alone from (select looked.*, false as alone from (%[2]s) looked"+
			" union all select 1, %[3]s, true from (%[4]s) held(commit) where tg_op = 'INSERT' or %[5]s) looked where key is not null group by place, key order by place, key) named;",
			ValueLockNamespace, strings.Join(looked, " union all "), ValueLockKey(itemHeadsOf.Table, "held.commit"), table.Commits, changedColumns(held))
	}
	slices.Sort(read)
	return "if was_unfilled or tg_op = 'INSERT' or " + changedColumns(slices.Compact(read)) + " then\n  " + locks + "\nend if;\n", nil
}

func (l RowSecurityList) valueLockOf(table string) string {
	if l[table].Commits != "" {
		return itemHeadsOf.Table
	}
	return table
}

const itemValueLocks = "20261230220011_item_value_locks"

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
