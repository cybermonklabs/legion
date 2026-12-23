-- 0064_asks_approval_requested_version.up.sql
-- replaces: 0064_asks_approval_requested_version.up.sql sha256:7db64afc252c3e21ecc32c2a9ab827ea0fa541bc636d68564ab0a95999899528
-- replaces: 0064_asks_approval_requested_version.up.sql sha256:0caeb5c03c23612147ba611a7e4e22459ad1beed80baa5f5d400489bfe34a8f9
-- replaces: 0064_asks_approval_requested_version.up.sql sha256:edf8d0278aac8816d061f87244fd372d9e65603148821d611ff10f41af3fd8b7
-- An approval request follows a document's current version while requested_version records the
-- version the agent last handed to a human. Every pre-0064 approval ask was shown at its stored
-- version, so the backfill preserves that fact before the stricter shape takes effect.
--
-- 0053 already guarantees the remaining fields on every approval row. Rebuilding the check after
-- the backfill makes every approval ask hold requested_version in the shape 0053's check holds
-- version to, and adds the ordering invariant that a request can never name a version after the
-- document's current one (requested_version <= version). Like 0053's, the check tests the exact
-- keys, so it guarantees neither a decode by model.AskApproval nor that the versions decoded are
-- the ones it tested, for the reasons 0053 gives.
--
-- handed_back_reply_id is the thread reply that was newest when the agent last handed the request
-- back, read under the owner lock every reply also takes. The request waits on the human until a
-- newer reply decides its turn. No pre-0064 request was ever handed back, so it starts null, which
-- leaves every existing thread's turn where its newest reply put it.
--
-- This migration locks asks alone. The column's foreign key to comments is 0066's: a key added
-- here would hold asks ACCESS EXCLUSIVE while it waited for comments, and a comment write that
-- then read asks would deadlock with it.
--
-- The rebuilt `asks_approval_kind_check` requires `requested_version`. The compatibility insert
-- trigger sets that field from `version` in an older binary's approval insert that omits it.
--
-- `0053`'s check guarantees every approval ask a `version` to backfill from; the other two
-- migrations in `0064`–`0066` change no row.
alter table asks drop constraint asks_approval_kind_check;

update asks
set approval = jsonb_set(approval, '{requested_version}', approval -> 'version')
where kind = 'approval';

alter table asks add constraint asks_approval_kind_check check (
    case
        when kind = 'approval' then coalesce(
            approval ->> 'artifact_id' ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$'
                and jsonb_typeof(approval -> 'name') = 'string'
                and case
                    when jsonb_typeof(approval -> 'version') = 'number'
                        and approval ->> 'version' ~ '^[1-9][0-9]{0,9}$'
                        and jsonb_typeof(approval -> 'requested_version') = 'number'
                        and approval ->> 'requested_version' ~ '^[1-9][0-9]{0,9}$'
                    then (approval ->> 'requested_version')::bigint <= (approval ->> 'version')::bigint
                    else false
                end,
            false
        )
        else approval is null
    end
);

alter table asks
    add column handed_back_reply_id uuid,
    add constraint asks_handed_back_reply_approval check (handed_back_reply_id is null or kind = 'approval');

-- A rolling deploy can have an older binary insert the three-field approval JSON after this
-- migration committed. Normalize that row before the check runs, preserving the version it showed.
create function asks_default_approval_requested_version() returns trigger language plpgsql as $$
begin
    if new.kind = 'approval' and not (new.approval ? 'requested_version') then
        new.approval := jsonb_set(new.approval, '{requested_version}', new.approval -> 'version');
    end if;
    return new;
end;
$$;

create trigger asks_default_approval_requested_version
before insert on asks
for each row execute function asks_default_approval_requested_version();
