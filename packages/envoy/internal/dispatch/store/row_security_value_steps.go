package store

import (
	"fmt"
	"maps"
	"slices"
	"strings"
)

// AgentRootLockNamespace is the first key of the advisory lock on the root of an Agent thread. A dismissal takes it alone, and
// the trigger user_agent_thread_dismissed_clear takes it shared for a session's reply.
const AgentRootLockNamespace int32 = 0x44534D53

func itemLockKey(repository, number string) string {
	return ValueLockKey("pull_request_items", repository+" || '#' || "+number)
}

type namedParent struct {
	stored, created string
	key             []string
}

var parentsNamedInText = map[string]namedParent{
	"artifacts":  {"held.ref_key", "coalesce(new.issue_key, new.project_key) || '/' || new.slug", []string{"id"}},
	"components": {"held.project_key || '/' || held.id", "new.project_key || '/' || new.id", []string{"project_key", "id"}},
	"issues":     {"held.key", "new.key", []string{"key"}},
	"projects":   {"held.key", "new.key", []string{"key"}},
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
		if err := take(edge.Value); err != nil {
			return "", err
		}
		if parent, named := parentsNamedInText[edge.Table]; named {
			missing := "select 1 as place, " + ValueLockKey(edge.Table, "named.value") + " as key from (select " + edge.Value +
				" as value) named where not exists (select from public." + edge.Table + " held where " + parent.stored + " = named.value)"
			if !slices.Contains(looked, missing) {
				looked = append(looked, missing)
			}
			continue
		}
		commits = append(commits, ValueLockKey(l.valueLockOf(edge.Table), edge.Value))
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

// ItemValueLockMigration renders the triggers by which a new item, a new commit of one, and a new document, component or
// project wait for each row that looked for it (stampValueSteps). The trigger of a new issue comes with the item claims.
func ItemValueLockMigration() RowSecurityMigration {
	triggers := ValueLockTriggerSQL("pull_request_items", "new.repo || '#' || new.number", 0, "repo", "number") +
		ValueLockTriggerSQL("pull_request_item_heads", "new.head_sha", 0, "repo", "number", "head_sha", "head_ref", "read_via")
	parents := []string{"pull_request_item_heads", "pull_request_items"}
	for _, parent := range slices.Sorted(maps.Keys(parentsNamedInText)) {
		if parent == "issues" {
			continue
		}
		triggers += ValueLockTriggerSQL(parent, parentsNamedInText[parent].created, 0, parentsNamedInText[parent].key...)
		parents = append(parents, parent)
	}
	var down strings.Builder
	for _, parent := range parents {
		fmt.Fprintf(&down, "drop trigger %[1]s_value_lock on public.%[1]s;\ndrop function public.%[1]s_value_lock();\n", parent)
	}
	return RowSecurityMigration{
		Name: itemValueLocks,
		Up: `-- A row that names an item, a commit, a document, a component or a project that is not stored takes a shared lock on that name.
-- The insert of it takes the lock alone, so it waits for such a row and then gives it its keys. The table lock lets every open
-- insert end first: one from before these triggers would take no lock.
set local lock_timeout = '500ms';
lock table public.` + strings.Join(parents, ", public.") + ` in share row exclusive mode nowait;
` + triggers,
		Down: "set local lock_timeout = '500ms';\n" + down.String() + forgetsVersion(itemValueLocks),
	}
}
