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

func valueLockKey(parent, value string) string {
	return "hashtext('" + parent + " ' || nullif(" + value + ", ''))"
}

// stampValueSteps takes a shared lock on each value by which row t finds a parent (RowSecurityParent.Value). It is a
// statement of its own, so under read committed the reads after it see what the parent's insert left.
func (l RowSecurityList) stampValueSteps(name string) (string, error) {
	var keys, columns []string
	for _, edge := range l[name].edges() {
		if edge.Value == "" {
			continue
		}
		read, err := columnsRead(edge.Value, "t")
		if err != nil {
			return "", err
		}
		keys = append(keys, valueLockKey(edge.Table, edge.Value))
		columns = append(columns, read...)
	}
	if len(keys) == 0 {
		return "", nil
	}
	slices.Sort(columns)
	return fmt.Sprintf("if tg_op = 'INSERT' or %s then\n  perform pg_advisory_xact_lock_shared(%d, named.key) from (select distinct key from unnest(array[%s]) key where key is not null order by key) named;\nend if;\n",
		changedColumns(slices.Compact(columns)), ValueLockNamespace, strings.Join(keys, ", ")), nil
}

// ValueLockTriggerSQL renders the trigger by which a new row of parent takes the lock on its value column alone, so that it
// waits for each row that looked for it, and passes its keys on to them. A row that parent holds under key takes no lock.
func ValueLockTriggerSQL(parent, column string, key ...string) string {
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
`, function, parent, strings.Join(same, " and "), ValueLockNamespace, valueLockKey(parent, "new."+column))
}
