-- The subjects of cb-word-index's present search measurement, chosen on the restored seed after
-- the head's migration, as plan A13 says: one word held by at most 10 items, one near 500, one
-- near 5,000 and the commonest, each counted by ts_stat over search_items and each a word that
-- websearch_to_tsquery keeps as itself; the largest project (benchtime's rule), the public project
-- of the fewest issues among those of at least 10, and the largest project's default assignee as the
-- reader. It prints one JSON object, which the Go measurement reads (presentIndexSubjects).
\set ON_ERROR_STOP on
create temp table word_items as select word, ndoc from ts_stat('select search from search_items');
create temp table word_candidates as
  select word, ndoc from word_items
   where word ~ '^[a-z]{4,}$' and plainto_tsquery('english', word)::text = quote_literal(word);
do $$ begin
  if not exists (select from word_candidates where ndoc <= 10) then
    raise exception 'no word of search_items is held by at most 10 items: plant one in a few issues before this step (plan A13)';
  end if;
end $$;
with rare as (select word, ndoc from word_candidates where ndoc <= 10 order by ndoc desc, word limit 1),
     near500 as (select word, ndoc from word_candidates order by abs(ndoc - 500), word limit 1),
     near5000 as (select word, ndoc from word_candidates order by abs(ndoc - 5000), word limit 1),
     commonest as (select word, ndoc from word_candidates order by ndoc desc, word limit 1),
     largest as (select project_key as key from issues group by 1 order by count(*) desc, 1 limit 1),
     small as (
       select i.project_key as key from issues i join projects p on p.key = i.project_key
        where p.visibility = 'public' group by 1 having count(*) >= 10 order by count(*), 1 limit 1),
     reader as (select default_assignee as login from projects where key = (select key from largest)),
     phrase as (
       select m[1] || ' ' || m[2] as text
         from (select regexp_match(title, '([A-Za-z]{4,}) ([A-Za-z]{4,})') as m, key
                 from issues where project_key = (select key from largest)) s
        where m is not null and numnode(phraseto_tsquery('english', m[1] || ' ' || m[2])) = 3
        order by md5(key) limit 1),
     status as (select status as value from issues where project_key = (select key from largest) group by 1 order by count(*) desc, 1 limit 1)
select jsonb_pretty(jsonb_build_object(
  'reader', (select login from reader),
  'vectors_project', (select key from largest),
  'chosen_by', 'ts_stat over search_items after the head''s migration; each word one websearch_to_tsquery keeps as itself',
  'planted_rare_word', false,
  'word_item_counts', jsonb_build_object(
    (select word from rare), (select ndoc from rare),
    (select word from near500), (select ndoc from near500),
    (select word from near5000), (select ndoc from near5000),
    (select word from commonest), (select ndoc from commonest)),
  'searches', jsonb_build_array(
    jsonb_build_object('name', 'rare word', 'q', (select word from rare)),
    jsonb_build_object('name', 'word of about 500 items', 'q', (select word from near500)),
    jsonb_build_object('name', 'word of about 5,000 items', 'q', (select word from near5000)),
    jsonb_build_object('name', 'commonest word', 'q', (select word from commonest)),
    jsonb_build_object('name', 'two middling words', 'q', (select word from near500) || ' ' || (select word from near5000)),
    jsonb_build_object('name', 'rare and commonest words', 'q', (select word from rare) || ' ' || (select word from commonest)),
    jsonb_build_object('name', 'phrase', 'q', '"' || (select text from phrase) || '"'),
    jsonb_build_object('name', 'excluded word', 'q', (select word from near5000) || ' -' || (select word from commonest)),
    jsonb_build_object('name', 'prefix as typed', 'q', left((select word from near5000), 4)),
    jsonb_build_object('name', 'kind issue', 'q', (select word from near5000), 'filters', jsonb_build_object('kind', 'issue')),
    jsonb_build_object('name', 'kind comment', 'q', (select word from near5000), 'filters', jsonb_build_object('kind', 'comment')),
    jsonb_build_object('name', 'status ' || (select value from status), 'q', (select word from near5000),
      'filters', jsonb_build_object('status', (select value from status)))),
  'scopes', jsonb_build_array(
    jsonb_build_object('name', (select key from largest), 'project', (select key from largest)),
    jsonb_build_object('name', 'small project ' || (select key from small), 'project', (select key from small)),
    jsonb_build_object('name', 'every project', 'project', ''))));
