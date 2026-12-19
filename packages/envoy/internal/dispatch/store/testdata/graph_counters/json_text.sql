select 'server_version_major=' || (current_setting('server_version_num')::integer / 10000)::text;
select 'track_counts=' || current_setting('track_counts');
select ('[]'::jsonb || to_jsonb(array[9223372036854775807, 1]::bigint[]))::text;
select to_json(array['quote"', E'back\\slash', E'control\001'])::text;
select coalesce(jsonb_agg(n.id order by split_part(n.id, '/', 1) collate "C",
    substr(n.id, strpos(n.id, '/') + 1) collate "C"), '[]'::jsonb)::text
from (select distinct e.id
    from jsonb_array_elements_text(to_jsonb(array['block/accounting#z', 'block/accounting#a/with/slash'])) e(id)) n;
