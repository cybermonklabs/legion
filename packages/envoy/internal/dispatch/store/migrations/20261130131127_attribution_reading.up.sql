-- replaces: 20261130131127_attribution_reading.up.sql sha256:9e684ba9c21944bd3831431c0cb37c150c64653f0743012892316b616cd18a76
-- replaces: 20261130131127_attribution_reading.up.sql sha256:66544f239ff343b093cb96f6ce8ce8c82c29363ee8c832a9f87f571c0c500abc
create function attribution_keys(repo text, head_ref text, title text, body text, messages text[],
	out title_keys text[], out cited_issues text[], out branch_keys text[], out commit_keys text[],
	out body_trailer_keys text[], out commit_trailer_keys text[])
language sql immutable parallel safe
set search_path = pg_catalog
begin atomic
select
  (select coalesce(pg_catalog.array_agg(k order by n), '{}') from (select m[1] k, pg_catalog.min(n) n from pg_catalog.regexp_matches((coalesce(title, '') || E'\n' || coalesce(body, '')) collate "C", '(?<![A-Za-z0-9_])([A-Z][A-Z0-9]{1,9}-[1-9][0-9]*)(?![A-Za-z0-9_])', 'g') with ordinality r(m, n) where pg_catalog.octet_length(m[1]) <= 1024 group by m[1]) t),
  (select coalesce(pg_catalog.array_agg(u order by n), '{}') from (select u, pg_catalog.min(n) n from (
     select pg_catalog.translate((case when m[4] is null then 'https://github.com/' || m[1] || '/' || m[2] || '/issues/' || m[3]
       else 'https://github.com/' || repo || '/issues/' || m[4] end) collate "C", 'ABCDEFGHIJKLMNOPQRSTUVWXYZ', 'abcdefghijklmnopqrstuvwxyz') u, n
     from (select r.m[3:6] m, r.n, (pg_catalog.sum(pg_catalog.octet_length(r.m[1]) + pg_catalog.octet_length(r.m[2])) over (order by r.n) - pg_catalog.octet_length(r.m[2]))::integer path_at
       from pg_catalog.regexp_matches(coalesce(body, '') collate "C", '(.*?)(/([A-Za-z0-9_.-]+)/([A-Za-z0-9_.-]+)/issues/([1-9][0-9]*)(?![A-Za-z0-9_])|(?:^|[^A-Za-z0-9_&/#])#([1-9][0-9]{1,5})(?![A-Za-z0-9_]))', 'g') with ordinality r(m, n)) p,
       (select pg_catalog.convert_to(coalesce(body, ''), 'UTF8') bytes offset 0) b
     where m[4] is not null or pg_catalog.convert_from(pg_catalog.ltrim(pg_catalog.substring(b.bytes, greatest(path_at - 507, 0) + 1, least(path_at, 507)), '\x808182838485868788898a8b8c8d8e8f909192939495969798999a9b9c9d9e9fa0a1a2a3a4a5a6a7a8a9aaabacadaeafb0b1b2b3b4b5b6b7b8b9babbbcbdbebf'::bytea), 'UTF8') collate "C"
       ~ '(?<![A-Za-z0-9.-])[Gg][Ii][Tt][Hh][Uu][Bb]\.[Cc][Oo][Mm](?::[0-9]{1,253})?$') c where pg_catalog.octet_length(c.u) <= 1024 group by u) d),
  (select coalesce(pg_catalog.array_agg(k order by n), '{}') from (select m[1] k, pg_catalog.min(n) n from pg_catalog.regexp_matches(pg_catalog.translate(coalesce(head_ref, '') collate "C", 'abcdefghijklmnopqrstuvwxyzıſ', 'ABCDEFGHIJKLMNOPQRSTUVWXYZIS'), '(?<![A-Za-z0-9_])([A-Z][A-Z0-9]{1,9}-[1-9][0-9]*)(?![A-Za-z0-9_])', 'g') with ordinality r(m, n) where pg_catalog.octet_length(m[1]) <= 1024 group by m[1]) t),
  (select coalesce(pg_catalog.array_agg(k order by n), '{}') from (select m[1] k, pg_catalog.min(n) n from pg_catalog.regexp_matches(pg_catalog.array_to_string(coalesce(messages, '{}'), E'\n') collate "C", '(?<![A-Za-z0-9_])([A-Z][A-Z0-9]{1,9}-[1-9][0-9]*)(?![A-Za-z0-9_])', 'g') with ordinality r(m, n) where pg_catalog.octet_length(m[1]) <= 1024 group by m[1]) t),
  (select coalesce(pg_catalog.array_agg(k order by n), '{}') from (select k, pg_catalog.min(n) n from (
     select m[1] k, pg_catalog.row_number() over (order by l.n, r.n) n
     from pg_catalog.regexp_matches(coalesce(body, '') collate "C", '(?in)^[ \t]*dispatch:[ \t]+(.*)$', 'g') with ordinality l(line, n)
       cross join lateral pg_catalog.regexp_matches(l.line[1] collate "C", '(?<![A-Za-z0-9_])([A-Z][A-Z0-9]{1,9}-[1-9][0-9]*)(?![A-Za-z0-9_])', 'g') with ordinality r(m, n)) p
     where pg_catalog.octet_length(k) <= 1024 group by k) t),
  (select coalesce(pg_catalog.array_agg(k order by n), '{}') from (select k, pg_catalog.min(n) n from (
     select m[1] k, pg_catalog.row_number() over (order by c.n, l.n, r.n) n
     from pg_catalog.unnest(coalesce(messages, '{}')) with ordinality c(message, n)
       cross join lateral (select case when pg_catalog.strpos(c.message, E'\n') = 0 then ''
         else pg_catalog.substr(c.message, pg_catalog.strpos(c.message, E'\n') + 1) end as below) s
       cross join lateral pg_catalog.regexp_matches(s.below collate "C", '(?in)^[ \t]*dispatch:[ \t]+(.*)$', 'g') with ordinality l(line, n)
       cross join lateral pg_catalog.regexp_matches(l.line[1] collate "C", '(?<![A-Za-z0-9_])([A-Z][A-Z0-9]{1,9}-[1-9][0-9]*)(?![A-Za-z0-9_])', 'g') with ordinality r(m, n)) p
     where pg_catalog.octet_length(k) <= 1024 group by k) t);
end;

create function pull_request_texts_keys() returns trigger
language plpgsql
set search_path from current
as $body$
begin
  select k.title_keys, k.cited_issues, k.branch_keys, k.commit_keys, k.body_trailer_keys, k.commit_trailer_keys
    into new.title_keys, new.cited_issues, new.branch_keys, new.commit_keys,
         new.body_trailer_keys, new.commit_trailer_keys
    from attribution_keys(new.repo, new.head_ref, new.title, new.body, new.commit_messages) k;
  new.reading := attribution_reading();
  return new;
end
$body$;

create function attribution_reading() returns text
language sql stable parallel safe
set search_path from current
as $identity$
  select pg_catalog.md5(pg_catalog.regexp_replace(p.prosqlbody::text,
      '[[:space:]]:(location|stmt_location|stmt_len) -?[0-9]+', '', 'g')
    || ' ' || p.proisstrict::text || ' ' || coalesce(p.proconfig::text, '')
    || ' ' || t.prosrc || ' ' || coalesce(t.proconfig::text, '')
    || ' ' || (pg_catalog.current_setting('server_version_num')::integer / 10000)::text)
  from pg_catalog.pg_proc p, pg_catalog.pg_proc t
  where p.oid = 'attribution_keys(text,text,text,text,text[])'::pg_catalog.regprocedure
    and t.oid = 'pull_request_texts_keys()'::pg_catalog.regprocedure
$identity$;

create trigger pull_request_texts_keys before insert or update on pull_request_texts
  for each row execute function pull_request_texts_keys();
