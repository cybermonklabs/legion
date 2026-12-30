-- 20261230031032_asks_approval_decodes.up.sql — the database refuses an approval ask whose approval
-- docs.ScanAsk cannot decode, under the name asks_approval_kind_check.
--
-- Why it exists. asks_approval_kind_check (20261102110100) tests the approval's keys by their exact
-- names, and encoding/json puts a key on a field without regard to case or Unicode folding, and fails
-- on any value nested past 10,000 levels. So "Version": 1.5, "Name": 5 or "verſion": 1.5 beside the
-- exact key, or a key holding arrays 10,001 deep, passes the check and then fails every read of the
-- ask: the ask, its issue, the Inbox, the answer, and each new version of its document, which
-- docs.OpenApprovalAsk reads it for. 0053's comment names this fix and gives it to
-- dispatch://LEGION-429, which does not exist; it is dispatch://INFRA-10391.
--
-- The rule. asks_approval_decodes is true when, beside what the check tests, every key of the approval
-- is a JSON name of the Go type at its level (model.AskApproval, model.AskApprovalDocument,
-- model.AskApprovalApproved, model.Actor, model.ActorOrigin, model.ActorAct), exactly; each value of
-- such a key has a JSON type its field decodes, or is null; each document is an object; each scope is
-- a string or null; and each int is written as an integer within int64 (jsonb keeps 1.0 as written,
-- and an int does not decode it). The lead's four values and each document's values other than the
-- fraction are the check's own test, so a non-object approval or documents is left to it. With keys
-- and types both tested, no value nests deeper than these levels.
--
-- Why a trigger, not the check redefined. A check added to asks takes ACCESS EXCLUSIVE on it, which the
-- migration-lock test refuses on asks, a table of its held list (store/README.md, Rolling releases).
-- So, as 20261225135946 does for issues, a row trigger judges each insert, and each update that names
-- kind or approval, of an approval ask after every BEFORE trigger has filled it, and raises
-- check_violation naming asks_approval_kind_check: a reader of the error sees one constraint. The
-- trigger is ENABLE ALWAYS, so a write under session_replication_role = replica is judged too; only
-- `alter table asks disable trigger` turns it off. Its function names its schema, since a trigger runs
-- under the caller's search_path.
--
-- What it locks. create trigger and enable always trigger take SHARE ROW EXCLUSIVE on asks and hold
-- it to the commit: a read of asks waits for nothing, and a write of an ask waits for the migration to
-- commit, under a 500 ms lock_timeout. The check below then reads every approval ask under that lock
-- and refuses to finish where one does not decode, so no database records this version while it holds
-- such an ask. Production held none: dispatch://INFRA-10391/artifact/0053-count-prod-out, read at
-- 2026-12-30T01:54:31Z, found 0 of 5,161 approval asks that this rule refuses.
set local lock_timeout = '500ms';

create function public.asks_approval_decodes(approval jsonb) returns boolean
  language sql immutable parallel safe as $$
select case when jsonb_typeof(approval) = 'object' then coalesce(
    -- The lead's keys.
    (approval - '{artifact_id,name,version,requested_version,approved,documents}'::text[]) = '{}'::jsonb
    and case when jsonb_typeof(approval -> 'documents') = 'array' then
        -- Each document is an object, of model.AskApprovalDocument's keys, ...
        not jsonb_path_exists(approval -> 'documents', 'strict $[*] ? (@.type() != "object")')
        and not jsonb_path_exists(approval -> 'documents', 'strict $[*] ? (@.type() == "object").keyvalue() ? (@.key != "artifact_id" && @.key != "name" && @.key != "version" && @.key != "requested_version")')
        -- ... whose version and requested_version have no fraction, which the check admits.
        and strpos(jsonb_path_query_array(approval -> 'documents', 'strict $[*] ? (@.type() == "object").keyvalue() ? (@.key == "version" || @.key == "requested_version").value ? (@.type() == "number")')::text, '.') = 0
    else true end
    and case coalesce(jsonb_typeof(approval -> 'approved'), 'null')
        when 'null' then true
        when 'object' then
            ((approval -> 'approved') - '{version,carries_version,at,by}'::text[]) = '{}'::jsonb
            and case coalesce(jsonb_typeof(approval #> '{approved,version}'), 'null')
                when 'null' then true
                when 'number' then (approval #>> '{approved,version}') ~ '^-?[0-9]{1,19}$'
                    and (approval #>> '{approved,version}')::numeric between -9223372036854775808 and 9223372036854775807
                else false
            end
            and case coalesce(jsonb_typeof(approval #> '{approved,carries_version}'), 'null')
                when 'null' then true
                when 'number' then (approval #>> '{approved,carries_version}') ~ '^-?[0-9]{1,19}$'
                    and (approval #>> '{approved,carries_version}')::numeric between -9223372036854775808 and 9223372036854775807
                else false
            end
            and coalesce(jsonb_typeof(approval #> '{approved,at}'), 'null') in ('string', 'null')
            and case coalesce(jsonb_typeof(approval #> '{approved,by}'), 'null')
                when 'null' then true
                -- model.Actor; credential and viewer are json:"-", so neither is a key.
                when 'object' then
                    ((approval #> '{approved,by}') - '{kind,id,origin,owner,service,project,act,proven}'::text[]) = '{}'::jsonb
                    and not jsonb_path_exists(approval #> '{approved,by}', 'strict $.keyvalue() ? ((@.key == "kind" || @.key == "id" || @.key == "owner" || @.key == "service" || @.key == "project") && @.value.type() != "string" && @.value.type() != "null")')
                    and coalesce(jsonb_typeof(approval #> '{approved,by,proven}'), 'null') in ('boolean', 'null')
                    and case coalesce(jsonb_typeof(approval #> '{approved,by,origin}'), 'null')
                        when 'null' then true
                        when 'object' then
                            ((approval #> '{approved,by,origin}') - '{host,machine,cwd,tmux,pane,session_title}'::text[]) = '{}'::jsonb
                            and not jsonb_path_exists(approval #> '{approved,by,origin}', 'strict $.* ? (@.type() != "string" && @.type() != "null")')
                        else false
                    end
                    and case coalesce(jsonb_typeof(approval #> '{approved,by,act}'), 'null')
                        when 'null' then true
                        when 'object' then
                            ((approval #> '{approved,by,act}') - '{session,session_proven,token_id,token_name,scopes,agent,run}'::text[]) = '{}'::jsonb
                            and not jsonb_path_exists(approval #> '{approved,by,act}', 'strict $.keyvalue() ? ((@.key == "session" || @.key == "token_id" || @.key == "token_name" || @.key == "agent" || @.key == "run") && @.value.type() != "string" && @.value.type() != "null")')
                            and coalesce(jsonb_typeof(approval #> '{approved,by,act,session_proven}'), 'null') in ('boolean', 'null')
                            and case coalesce(jsonb_typeof(approval #> '{approved,by,act,scopes}'), 'null')
                                when 'null' then true
                                when 'array' then not jsonb_path_exists(approval #> '{approved,by,act,scopes}', 'strict $[*] ? (@.type() != "string" && @.type() != "null")')
                                else false
                            end
                        else false
                    end
                else false
            end
        else false
    end,
    false)
else true end
$$;

create function public.asks_refuse_undecodable_approval() returns trigger
  language plpgsql as $$
begin
  if not public.asks_approval_decodes(new.approval) then
    raise exception 'the approval of ask % holds a key its Go type does not name exactly, or a value its Go field does not decode', new.id
      using errcode = 'check_violation', constraint = 'asks_approval_kind_check';
  end if;
  return null;
end
$$;

create trigger asks_refuse_undecodable_approval after insert or update of kind, approval on public.asks
  for each row when (new.kind = 'approval') execute function public.asks_refuse_undecodable_approval();
alter table public.asks enable always trigger asks_refuse_undecodable_approval;

do $$
declare
  checked bigint;
  refused bigint;
  first_refused uuid;
begin
  select count(*), count(*) filter (where not public.asks_approval_decodes(approval)),
         (array_agg(id order by id) filter (where not public.asks_approval_decodes(approval)))[1]
    into checked, refused, first_refused
    from public.asks where kind = 'approval';
  if refused > 0 then
    raise exception '% of the % stored approval asks hold an approval docs.ScanAsk does not decode, % first by id: repair each before this migration', refused, checked, first_refused
      using errcode = 'check_violation', constraint = 'asks_approval_kind_check';
  end if;
  raise notice 'asks_approval_decodes holds for each of the % stored approval asks', checked;
end
$$;
