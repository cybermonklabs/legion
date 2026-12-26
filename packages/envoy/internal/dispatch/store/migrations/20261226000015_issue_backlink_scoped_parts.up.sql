-- NOT VALID avoids scanning stored counts while the catalog lock is held.
-- Earlier builds still need their key function and part grammar during rollout and rollback.
set local lock_timeout = '500ms';

alter table public.issue_backlink_counts
    -- squawk-ignore ban-drop-constraint
    drop constraint issue_backlink_counts_part_check,
    add constraint issue_backlink_counts_part_check
        check (part = '' or part like 'author:%' or part like 'credential:%' or part like 'scoped-author:%') not valid;

create function public.issue_backlink_count_keys_da99a6d8d40c(p_credential jsonb) returns text[] language sql immutable called on null input set search_path = pg_catalog, public as $$
select array['', 'author:' || (jsonb_build_object('kind', (p_credential::jsonb -> 'author')->>'kind', 'id', case when (p_credential::jsonb -> 'author')->>'kind' = 'person' then user_threads_login((p_credential::jsonb -> 'author')->>'id') else (p_credential::jsonb -> 'author')->>'id' end))::text, 'credential:' || ((p_credential::jsonb - 'author'::text - 'person_scope'::text))::text, case when coalesce(p_credential::jsonb @> '{"person_scope":true}'::jsonb, false) then 'scoped-author:' || (jsonb_build_object('kind', (p_credential::jsonb -> 'author')->>'kind', 'id', case when (p_credential::jsonb -> 'author')->>'kind' = 'person' then user_threads_login((p_credential::jsonb -> 'author')->>'id') else (p_credential::jsonb -> 'author')->>'id' end))::text end]
$$;

create function public.issue_backlink_fill_ready(definition text, keys text[]) returns boolean
language sql volatile set search_path = pg_catalog, public set enable_seqscan = off as $$
    select exists (
        select 1 from unnest(($2)[1:256]) k (key)
        where (select true from public.issues i where i.key = k.key) is null
            or (select true from public.issue_backlink_counts n
                where n.issue_key = k.key and n.definition_id = $1 and n.part = '')
            or (select true from public.issue_backlink_count_claims c
                where c.issue_key = k.key) is null
            or (select true from public.issue_backlink_count_claims c
                where c.issue_key = k.key
                for update of c skip locked)
    )
$$;
