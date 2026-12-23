-- 20261223091219_user_issue_state_copy.up.sql
--
-- The copy of each person's pins of moved posts within user_issue_state.dismissed: each
-- pinned_items:message:<id> takes pinned_items:comment:<id> beside it, appended after the person's
-- other entries, so release 1 shows the post pinned as the base does; a pinned_items:comment:<id>
-- of a moved post whose message pin is gone is dropped. Every other entry keeps its place. A row
-- whose entries already agree is not written.
--
-- It runs under the mirroring guard, so the pins' mirror (20261223091125) fires nothing back. The
-- update takes ROW EXCLUSIVE on user_issue_state and the row lock of each row it writes, and reads
-- each row as it stands once locked, so a person's pin or dismissal that commits meanwhile is kept.
-- Half a second, shorter than deadlock_timeout, makes a lock cycle with a base transaction end as a
-- lock timeout (55P03), which the runner retries within its budget (internal/pgmigrate/doc.go). The
-- release before this one ignores an entry it does not know.
set local lock_timeout = '500ms';
select set_config('dispatch.mirroring', 'on', true);

update user_issue_state u
set dismissed =
  (select coalesce(jsonb_agg(e.v order by e.o), '[]'::jsonb)
   from jsonb_array_elements(u.dismissed) with ordinality as e(v, o)
   where not (e.v #>> '{}' like 'pinned_items:comment:%'
              and not u.dismissed ? ('pinned_items:message:' || substring(e.v #>> '{}' from 22))
              and exists (select from messages m where m.id::text = substring(e.v #>> '{}' from 22))))
  ||
  (select coalesce(jsonb_agg(to_jsonb('pinned_items:comment:' || substring(e.v #>> '{}' from 22)) order by e.o), '[]'::jsonb)
   from jsonb_array_elements(u.dismissed) with ordinality as e(v, o)
   where e.v #>> '{}' like 'pinned_items:message:%'
     and not u.dismissed ? ('pinned_items:comment:' || substring(e.v #>> '{}' from 22)))
where u.dismissed::text like '%pinned_items:%'
  and (exists (select from jsonb_array_elements_text(u.dismissed) p
               where p like 'pinned_items:message:%' and not u.dismissed ? ('pinned_items:comment:' || substring(p from 22)))
       or exists (select from jsonb_array_elements_text(u.dismissed) p
                  where p like 'pinned_items:comment:%'
                    and not u.dismissed ? ('pinned_items:message:' || substring(p from 22))
                    and exists (select from messages m where m.id::text = substring(p from 22))));
