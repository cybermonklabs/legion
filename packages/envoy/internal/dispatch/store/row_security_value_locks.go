package store

import (
	"fmt"
	"slices"
	"strings"
)

// ValueLockNamespace is the first key of the advisory locks on the values by which rows find a parent.
const ValueLockNamespace = 1397052244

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

// ValueLockKey renders the second key of the lock on value, by which rows find a row of parent.
func ValueLockKey(parent, value string) string {
	return "hashtext('" + parent + " ' || nullif(" + value + ", ''))"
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

func sharedValueLocks(keys string) string {
	return fmt.Sprintf("perform pg_advisory_xact_lock_shared(%d, named.key) from (%s) named;", ValueLockNamespace, keys)
}

// SharedValueLocksSQL renders the PL/pgSQL statement that takes a shared lock on each of values, a text array by which
// a row finds rows of parent. The statement after it sees what an insert of parent left.
func SharedValueLocksSQL(parent, values string) string {
	return sharedValueLocks("select distinct " + ValueLockKey(parent, "value") + " as key from unnest(" + values + ") value order by key")
}

// ValueLockTriggerSQL renders the trigger by which a new row of parent takes the lock on value, SQL over new, alone, so
// that it waits for each row that looked for it, and passes its keys on to them. A row that parent holds under key takes
// no lock.
func ValueLockTriggerSQL(parent, value string, key ...string) string {
	same := make([]string, len(key))
	for index, name := range key {
		same[index] = "held." + name + " = new." + name
	}
	function := parent + "_value_lock"
	return fmt.Sprintf(`create or replace function public.%[1]s() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
begin
    if not exists (select from public.%[2]s held where %[3]s) then
        perform pg_advisory_xact_lock(%[4]d, %[5]s);
    end if;
    return new;
end $$;
revoke all on function public.%[1]s() from public, dispatch_app, dispatch_row_limited;
create trigger %[1]s before insert on public.%[2]s for each row execute function public.%[1]s();
`, function, parent, strings.Join(same, " and "), ValueLockNamespace, ValueLockKey(parent, value))
}
