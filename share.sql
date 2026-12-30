with cuts(age, at) as (values @CUTS@), v as materialized (
  select k.id, k.event_seq, k.started_at, lead(k.started_at) over (partition by k.id order by k.event_seq) as until, s.spec_vector, s.spec_vector_bytes as bytes
    from public.search_text_versions k left join public.search_text_versions_spec s on s.id = k.id and s.event_seq = k.event_seq where k.kind = 'issue')
select c.age, count(*) as issues, count(v.until) as replaced_since, count(*) filter (where v.spec_vector = 'version') as marked_version, coalesce(sum(v.bytes) filter (where v.spec_vector = 'version'), 0) as marked_bytes
  from cuts c join v on v.started_at <= c.at and (v.until is null or v.until > c.at) group by c.age order by c.age;
