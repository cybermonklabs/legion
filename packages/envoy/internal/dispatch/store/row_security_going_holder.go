package store

import "strings"

const goingHolderUnnamedHeader = `-- The source of an issue says that the server read who holds the issue and gave the model no agent's name.
--
-- An answer about an issue that an agent holds can name that agent, so its keys stay unfinished until it stores the agent
-- as a source. Where the asker may not see the agent, the model reads no name, and holder_unnamed says so in place of a
-- source. The column holds nothing of the agent.
--
-- It has no default: an earlier build writes without it, and its answers wait as before.
--
-- The function comes first, because it locks no table. The rest locks going_request_sources alone, which each answer
-- writes and reads, so they wait no longer than the lock_timeout.
set local lock_timeout = '1500ms';
`

const goingHolderUnnamedColumn = `alter table public.going_request_sources add column holder_unnamed boolean;

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (holder_unnamed) on public.going_request_sources to dispatch_reader;
  end if;
end
$$;
`

func beforeHolderUnnamed(source RowSecurityList) RowSecurityList {
	classes := cloneRowSecurityClasses(source)
	sources := classes["going_request_sources"]
	sources.holderUnnamedLater = true
	classes["going_request_sources"] = sources
	return classes
}

// RowSecurityHolderUnnamedSQL adds the mark of an answer that names no holder of its issue, and the stamp that reads it.
func RowSecurityHolderUnnamedSQL() (string, error) {
	stamp, err := contentFinalRegistry().stampSQL("going_request_sources")
	if err != nil {
		return "", err
	}
	const trigger = "create or replace trigger "
	function, triggers, _ := strings.Cut(stamp, trigger)
	return goingHolderUnnamedHeader + function + goingHolderUnnamedColumn + trigger + triggers, nil
}
