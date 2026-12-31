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

func conversationFileLockSQL() string {
	return fmt.Sprintf(`  if exists (select from public.artifacts held where held.id = new.artifact_id and held.project_key is null) then
    perform pg_advisory_xact_lock(%d, 0);
  end if;
`, ConversationFileLockNamespace)
}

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
		repository := "lower(" + table.repository() + ")"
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
