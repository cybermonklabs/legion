package store

import (
	"fmt"
	"strings"
	"time"
)

// ValueLockNamespace is the first key of the advisory locks on the values by which rows find a parent.
const ValueLockNamespace = 1397052244

// SaveLockWait is how long one statement of a person's save waits for the locks on the values that it stores.
const SaveLockWait = 2 * time.Second

const valueLockLimit = "dispatch.value_lock_limit"

// LimitSaveLocks is the statement that holds each later statement of its transaction to SaveLockWait. A transaction that
// does not send it waits for those locks as it does for every other lock.
var LimitSaveLocks = fmt.Sprintf("select set_config('%s', '%d', true)", valueLockLimit, SaveLockWait.Milliseconds())

// ValueLocks is how many locks all values of one parent share. A row can name any number of values, and PostgreSQL keeps
// the locks of every session of the server in one table of a fixed size.
const ValueLocks = 1024

// ValueLockKey renders the second key of the lock on value, by which rows find a row of parent. Whoever takes several
// takes them in the order of this key.
func ValueLockKey(parent, value string) string {
	return fmt.Sprintf("((hashtext('%s') & %d) | (hashtext(nullif(%s, '')) & %d))", parent, -ValueLocks, value, ValueLocks-1)
}

func sharedValueLocks(keys string) string {
	return fmt.Sprintf("perform pg_advisory_xact_lock_shared(%d, named.key) from (%s) named;", ValueLockNamespace, keys)
}

// SharedValueLocksSQL renders the PL/pgSQL statement that takes a shared lock on each of values, a text array by which
// a row finds rows of parent. The statement after it sees what an insert of parent left.
func SharedValueLocksSQL(parent, values string) string {
	return sharedValueLocks("select distinct " + ValueLockKey(parent, "value") + " as key from unnest(" + values + ") value order by key")
}

// SaveValueLocksSQL renders the PL/pgSQL block that takes the lock on each of values alone, a text array by which rows
// find the rows of parent that a statement stores. The save then waits for each row that looked for one, and it passes its
// rows on to them in the statements after the block. The locks of one statement wait together for as long as
// LimitSaveLocks allows, and the lock_timeout of the transaction holds again after them.
func SaveValueLocksSQL(parent, values string) string {
	return fmt.Sprintf(`declare
    v_limit constant integer := nullif(current_setting('%[1]s', true), '');
    v_before constant text := current_setting('lock_timeout');
    v_key integer;
begin
    for v_key in select distinct %[2]s as key from unnest(%[3]s) value order by key loop
        if v_limit is not null then
            perform set_config('lock_timeout', greatest(1, v_limit - 1000 * extract(epoch from clock_timestamp() - statement_timestamp()))::integer::text, true);
        end if;
        perform pg_advisory_xact_lock(%[4]d, v_key);
    end loop;
    if v_limit is not null then
        perform set_config('lock_timeout', v_before, true);
    end if;
end;`, valueLockLimit, ValueLockKey(parent, "value"), values, ValueLockNamespace)
}

// ValueLockTriggerSQL renders the trigger by which a new row of parent takes the lock on value, SQL over new, before it is
// stored (SaveValueLocksSQL). It fits a statement that stores one row: the rows of a longer one take their locks in the order
// in which they come. A row that parent holds under key takes no lock.
func ValueLockTriggerSQL(parent, value string, key ...string) string {
	same := make([]string, len(key))
	for index, name := range key {
		same[index] = "held." + name + " = new." + name
	}
	return fmt.Sprintf(`create or replace function public.%[1]s() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
begin
    if not exists (select from public.%[2]s held where %[3]s) then
        %[4]s
    end if;
    return new;
end $$;
revoke all on function public.%[1]s() from public, dispatch_app, dispatch_row_limited;
create trigger %[1]s before insert on public.%[2]s for each row execute function public.%[1]s();
`, parent+"_value_lock", parent, strings.Join(same, " and "), strings.ReplaceAll(SaveValueLocksSQL(parent, "array["+value+"]"), "\n", "\n        "))
}
