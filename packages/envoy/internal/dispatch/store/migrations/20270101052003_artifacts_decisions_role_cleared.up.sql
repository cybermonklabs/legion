-- 20270101052003_artifacts_decisions_role_cleared.up.sql
--
-- A document of the role decisions at the slug decisions-md loses the role, which artifacts_role_check (20270101052004) no
-- longer admits. Each read that looks for an issue's decisions document takes one at that slug with no role
-- (decisions_documents, refs.DecisionsDocumentShape), so the document stays what it was. Production held no such document
-- of 519,702 on 1 January 2027, and no build that can serve beside this one writes the role.
--
-- A document of the role at another slug stops this migration, which then applies nothing. The release before keeps
-- serving, and the check of 20270101052004 would refuse its next update of that document, a rename for one. In one update,
-- set that document's role to null and, where it is its issue's decisions document, its slug to decisions-md. Where the
-- issue has another document at decisions-md, set the role to null and keep the slug. Then migrate again.
--
-- Its own migration, since an update of artifacts leaves deferred triggers to its commit, and no ALTER TABLE runs on a
-- table with those pending.
--
-- Locks: ROW EXCLUSIVE on artifacts, which no read and no write waits on, and each row it changes.
--
-- A rollback is an image rollback.
set local lock_timeout = '3s';

update public.artifacts set role = null where role = 'decisions' and slug = 'decisions-md';

do $$
declare
  v_left text;
begin
  select string_agg(a.id::text, ', ') into v_left
    from (select id from public.artifacts where role = 'decisions' order by id limit 10) a;
  if v_left is not null then
    raise exception 'documents of the role decisions at a slug other than decisions-md, the first 10 by id: %', v_left
      using hint = 'The head of 20270101052003_artifacts_decisions_role_cleared.up.sql says how to change each one.';
  end if;
end
$$;
