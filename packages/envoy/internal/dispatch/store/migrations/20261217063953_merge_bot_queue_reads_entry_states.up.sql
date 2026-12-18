-- 20261217063953_merge_bot_queue_reads_entry_states.up.sql
--
-- Each entry of a merge_bot_queue_reads row's groups gains what merge_window_queues keeps of it, so
-- the window reads a repository's merge queue from its newest read there:
--   state         the entry's MergeQueueEntryState as GitHub answered it, absent where GitHub
--                 answered none.
--   against_held  true where a client put the entry in the queue against a held verdict, absent
--                 otherwise (delivery.recordWindowQueue decides it).
--   place         the entry's place in the read, from 1: the groups hold each merge group once,
--                 where its first entry stands, so an entry's group alone does not say where it
--                 stood, and the window checks that order against GitHub's positions
--                 (mergewindow.queueDisorder).
-- merge_window_queue_groups(entries) writes a merge_window_queues row's entries as those groups:
-- each group's head commit once, in the order its first entry stands, with its entries in queue
-- order, as delivery.recordQueueRead groups them, each entry with the three above.
--
-- merge_window_queues stays, written beside each read, so the release before this one, which reads
-- it, reads every queue while this one rolls. The release before writes its read's row of
-- merge_window_queues, then its row here without the three, in one transaction. So
-- merge_bot_queue_reads_entry_states, before such a row is written, writes its groups again from
-- the merge_window_queues row of the same repository and read, while this one rolls and after an
-- image rollback to it; a row this release writes holds a place on every entry, and the trigger
-- leaves it as it is. The insert below writes each repository's last read so, the newest row of
-- each repository the window reads, and a read older than merge_bot_queue_reads gets its row, so
-- a repository whose queue was read reads it from here as it read it before. A row of
-- merge_window_queues whose entries is not a JSON array, which no release writes, is left as it
-- is: neither the insert nor the trigger reads it.
--
-- The trigger takes SHARE ROW EXCLUSIVE on merge_bot_queue_reads, and the insert ROW EXCLUSIVE and
-- the locks of the rows it writes, one row a repository, until the commit. Rollback is an image
-- rollback: the release before reads the three as nothing.
create function merge_window_queue_groups(entries jsonb) returns jsonb
language sql immutable parallel safe as $$
    select coalesce(jsonb_agg(
        case when g.group_sha = '' then jsonb_build_object('entries', g.entries)
            else jsonb_build_object('group_sha', g.group_sha, 'entries', g.entries) end
        order by g.first), '[]')
    from (
        select coalesce(e->>'group', '') as group_sha, min(place) as first,
            jsonb_agg(jsonb_strip_nulls(jsonb_build_object(
                'number', e->'number', 'head', e->'head', 'position', coalesce(e->'position', '0'),
                'state', e->'state', 'against_held', e->'against_held', 'place', place)) order by place) as entries
        from jsonb_array_elements(entries) with ordinality as listed(e, place)
        group by coalesce(e->>'group', '')
    ) g
$$;

create function merge_bot_queue_reads_entry_states() returns trigger language plpgsql as $$
declare
    recorded jsonb;
begin
    if new.groups = '[]'::jsonb or jsonb_path_exists(new.groups, '$[*].entries[*].place') then
        return new;
    end if;
    select q.entries into recorded from merge_window_queues q where q.repo = new.repo and q.read_at = new.read_at;
    if found and jsonb_typeof(recorded) = 'array' then
        new.groups := merge_window_queue_groups(recorded);
    end if;
    return new;
end $$;

create trigger merge_bot_queue_reads_entry_states before insert or update of groups on merge_bot_queue_reads
    for each row execute function merge_bot_queue_reads_entry_states();

insert into merge_bot_queue_reads (repo, read_at, groups)
select repo, read_at, merge_window_queue_groups(entries) from merge_window_queues where jsonb_typeof(entries) = 'array'
on conflict (repo, read_at) do update set groups = excluded.groups;
