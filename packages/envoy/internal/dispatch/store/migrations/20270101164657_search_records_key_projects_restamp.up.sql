-- 20270101164657_search_records_key_projects_restamp.up.sql — the stored records of searches that read an issue key directly get the stamp of 20270101164656.
--
-- The key fill stamps only a record without keys, so a record that the stamp before 20270101164656 wrote keeps its keys. This
-- migration stamps again each record with the shape issue-key whose keys the new stamp changes: one with
-- filter_projects_truncated that the new stamp takes off, or one whose filter_project_keys lack a project that its key names
-- and that exists. It does so with an update that writes no column of its own, as the key fill does, and the stamp passes the
-- new keys on to the record's opened hits (dispatch_search_record_changes). It writes no other record, and leaves a record
-- without filter_project_keys or filter_projects_truncated to the key fill; a record that has those and no maker_key gets
-- all its keys here. The subquery of the key's projects is the one of 20270101164656 with r.words for new.words.
--
-- It first locks each such record for update, so that an opened hit of it that is stored meanwhile waits for this migration
-- and takes the new keys: the update alone changes no key of the record, which such a hit would not wait for. A deletion
-- of such a record, as by the sweep of records older than 90 days, waits too. These row locks hold off no read and no write
-- of another record, and the scan of search_records reads the shape of each record first.
--
-- The stamp reads the project of an agent's session anew, so the search of a session that it stamps again takes the project
-- that its session has now, as the key fill gives to a record without keys.
with stale as (
  select r.id from public.search_records r
  where r.shape = 'issue-key'
    and (r.filter_projects_truncated
        and coalesce((r.filters->>'project_count')::integer, 0) <= jsonb_array_length(coalesce(r.filters->'projects', '[]'::jsonb))
          + (select count(*) from (select upper(left(r.words, cut.at)) from generate_series(2, 10) as cut (at) where substr(r.words, cut.at + 1) ~ '^[-\s]*[0-9]{1,9}$' and substr(r.words, cut.at + 1) ~ '[1-9]' and left(r.words, cut.at) ~ '^[A-Za-z][A-Za-z0-9]{1,9}$') as of_key (key)
            where not coalesce(r.filters->'projects', '[]'::jsonb) ? of_key.key)
      or exists (select from public.projects p
        where p.key = any(array(select upper(left(r.words, cut.at)) from generate_series(2, 10) as cut (at) where substr(r.words, cut.at + 1) ~ '^[-\s]*[0-9]{1,9}$' and substr(r.words, cut.at + 1) ~ '[1-9]' and left(r.words, cut.at) ~ '^[A-Za-z][A-Za-z0-9]{1,9}$'))
          and not p.key = any(r.filter_project_keys)))
  for update
)
update public.search_records r set maker_key = r.maker_key from stale where r.id = stale.id;
