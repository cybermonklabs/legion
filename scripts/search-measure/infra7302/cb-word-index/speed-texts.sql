-- The texts of cb-word-index's speed rounds, chosen from the seed's own vocabulary in the session
-- that ran subjects.sql, whose word_candidates it reads: 140 words, as many from each of 12 even
-- steps of the logarithm of the item count as the step holds; 60 quoted pairs of words that stand
-- side by side in an issue's title; every public project's name; and whole issue titles up to 240
-- texts. It writes one JSON object to :texts_file, which the Go measurement reads (speedTexts).
\o :texts_file
with stepped as (
  select word, ndoc, row_number() over (partition by step order by md5(word)) as place, step
    from (select word, ndoc, width_bucket(ln(ndoc), 0, (select max(ln(ndoc)) from word_candidates) + 0.001, 12) as step
            from word_candidates) s
), words as (
  select word as text, 'word' as source, ndoc as items, row_number() over (order by place, step) as place
    from stepped order by place, step limit 140
), titles as (
  select title, md5(key) as shuffled from issues where char_length(title) between 10 and 200
), phrases as (
  select text, 'phrase' as source, null::bigint as items, row_number() over (order by min(shuffled)) as place
    from (select '"' || m[1] || ' ' || m[2] || '"' as text, m, shuffled
            from (select regexp_match(title, '([A-Za-z]{4,}) ([A-Za-z]{4,})') as m, shuffled from titles) t
           where m is not null and numnode(phraseto_tsquery('english', m[1] || ' ' || m[2])) = 3) p
   group by text order by min(shuffled) limit 60
), names as (
  select btrim(name) as text, 'project name' as source, null::bigint as items, row_number() over (order by min(key)) as place
    from projects where visibility = 'public' and btrim(name) <> '' group by btrim(name)
), whole as (
  select btrim(title) as text, 'issue title' as source, null::bigint as items, row_number() over (order by max(shuffled) desc) as place
    from titles group by btrim(title) order by max(shuffled) desc limit 240
), listed as (
  select distinct on (text) text, source, items, place, rank
    from (select *, 1 as rank from words union all select *, 2 from phrases union all select *, 3 from names union all select *, 4 from whole) every_source
   order by text, rank
), kept as (
  select * from listed order by rank, place limit 240
)
select jsonb_pretty(jsonb_build_object('texts', jsonb_agg(jsonb_build_object('text', text, 'from', source, 'items', items) order by rank, place)))
  from kept;
\o
