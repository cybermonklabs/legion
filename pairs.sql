-- the numbers of neighbouring words of a stored word list: for comments, asks and messages the hash of each word with the one at the next place, cut to 22 bits; for issues the number -1 alone.
-- word_pairs_less is a control: it leaves out about every tenth pair, so a search through it must lose answers.
create schema if not exists z_places;
create or replace function z_places.pair_number(a text, b text) returns integer language sql immutable strict parallel safe as $f$ select (hashtextextended(a || ' ' || b, 0) & 4194303)::integer $f$;
create or replace function z_places.word_pairs(search tsvector, kind text) returns integer[] language sql immutable parallel safe as $f$
  select case when kind = 'issue' then '{-1}'::integer[] else (
    with w as materialized (select u.lexeme, p.at from unnest(search) u cross join lateral unnest(u.positions) p(at))
    select coalesce(array_agg(distinct (hashtextextended(a.lexeme || ' ' || b.lexeme, 0) & 4194303)::integer), '{}') from w a join w b on b.at = a.at + 1) end $f$;
create or replace function z_places.word_pairs_less(search tsvector, kind text) returns integer[] language sql immutable parallel safe as $f$
  select case when kind = 'issue' then '{-1}'::integer[] else (select coalesce(array_agg(n), '{}') from unnest(z_places.word_pairs(search, kind)) n where n % 10 <> 0) end $f$;
