-- words-rule.sql: does the function of the last form show each caller the same documents as the table under its three policies? Everything is undone at the end.
-- The policies are those of 20261229080415_content_policy_document_search, put on z_places.documents. Some documents get no project, some an owner and parties, some stand behind.
-- Two controls must be seen: the function with the first rule alone, and the function that shows everything.
\set ON_ERROR_STOP on
\pset footer off
begin;
set local work_mem = '64MB';
do $$
declare f text := pg_get_functiondef('z_places.words_by_document_1000(text[])'::regprocedure); asks text := '(not (select public.dispatch_request_role()))'; begin
  if (length(f) - length(replace(f, asks, ''))) / length(asks) < 1 then raise exception 'the function does not carry the three rules'; end if;
  execute replace(replace(f, 'words_by_document_1000', 'rule_one'), asks, 'false');
  execute replace(replace(f, 'words_by_document_1000', 'rule_none'), asks, 'true');
end $$;
-- one document by itself
do $$
declare d uuid; p text; w text; r boolean[]; begin
  select x.artifact_id, a.project_key, (select u.lexeme from unnest(x.search) u where u.lexeme ~ '^[a-z]{5,14}$' order by md5(u.lexeme) limit 1) into d, p, w from z_places.documents x join public.artifacts a on a.id = x.artifact_id
    where a.project_key is not null and x.words_version = x.number and length(x.search) between 200 and 3000 and a.slug not like 'z-large-%' order by md5(x.artifact_id::text) limit 1;
  perform set_config('dispatch.viewer_open', 'false', true), set_config('dispatch.viewer_sees', p, true), set_config('dispatch.viewer_person', '', true);
  update z_places.documents set project_key = null, owner = null, parties = null where artifact_id = d;
  r[1] := exists (select from z_places.rule_one(array[w]) where artifact_id = d); r[2] := exists (select from z_places.words_by_document_1000(array[w]) where artifact_id = d); r[3] := exists (select from z_places.documents where artifact_id = d and search @@ quote_literal(w)::tsquery);
  update z_places.documents set project_key = p where artifact_id = d; r[4] := exists (select from z_places.rule_one(array[w]) where artifact_id = d);
  raise notice 'ONE DOCUMENT, %, asked with one of its words by a reader whose list names its project | its row names no project: the first rule alone finds it %, the three rules as the server asks %, today''s statement % | its row names its project: the first rule alone finds it %', left(md5(d::text), 8), r[1], r[2], r[3], r[4];
  if r <> array[false, true, true, true] then raise exception 'one document was not shown as the rules say'; end if;
end $$;
create temp table few on commit drop as select artifact_id, row_number() over (order by md5(artifact_id::text || 'rule')) as i from z_places.documents where length(search) between 50 and 20000 limit 4000;
update z_places.documents d set project_key = a.project_key from public.artifacts a, few f where a.id = d.artifact_id and f.artifact_id = d.artifact_id;
update z_places.documents d set project_key = null, owner = null, parties = null from few f where f.artifact_id = d.artifact_id and f.i % 4 = 1;
update z_places.documents d set project_key = null, owner = 'person:alice', parties = array['person:alice', 'person:bob'] from few f where f.artifact_id = d.artifact_id and f.i % 8 = 2;
update z_places.documents d set words_version = number - 1 from few f where f.artifact_id = d.artifact_id and f.i % 5 = 3;
alter table z_places.documents enable row level security;
create policy dispatch_row_security on z_places.documents to dispatch_app using ((("project_key" is not null and (select public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true))) or "project_key" in (select unnest(((select public.dispatch_viewer_projects()))::text[])) or ("project_key" is null and (((select public.dispatch_viewer_open())) or ("owner" is not null and "parties" && ((select public.dispatch_viewer_parties()))::text[])))));
create policy dispatch_other_roles on z_places.documents using (not (select public.dispatch_request_role()));
do $$ begin if not exists (select from pg_roles where rolname = 'dispatch_open') then create role dispatch_open nologin nobypassrls noinherit; end if; end $$;
create policy dispatch_open_role on z_places.documents to dispatch_open using (true) with check (true);
grant usage on schema z_places to dispatch_app, dispatch_open;
grant select on z_places.documents to dispatch_app, dispatch_open;
grant execute on all functions in schema z_places to dispatch_app, dispatch_open;
do $$
declare words text[]; p uuid[]; helped int := 0; w text; c record; keys text[]; t uuid[]; f uuid[]; one uuid[]; none_ uuid[]; same int; tried int; odd_one int; odd_none int; shown bigint; total int := 0; bad int := 0; seen_one int := 0; seen_none int := 0;
begin
  select array_agg(u.lexeme order by u.n desc) into words from (select x.lexeme, count(*) as n from (select d.search from z_places.documents d join few using (artifact_id) where i <= 400) d cross join lateral unnest(d.search) x where x.lexeme ~ '^[a-z]{4,12}$' group by 1 order by n desc limit 6) u;
  select array_agg(key) into keys from (select d.project_key as key from z_places.documents d join few using (artifact_id) where d.project_key is not null group by 1 order by count(*) desc, 1 limit 2) k;
  for c in select * from (values
      (1, 'the owner of the tables, as an older build asks', null, null, null, null, false), (2, 'dispatch_open, as a newer build asks', 'dispatch_open', 'false', '', '', false), (3, 'request, open, nothing private', 'dispatch_app', 'true', '', 'alice', false),
      (4, 'request, open, one project private', 'dispatch_app', 'true', 'KEYS', 'alice', true), (5, 'request, a list of two projects', 'dispatch_app', 'false', 'KEYS', '', false), (6, 'request, a list, and a party of documents without a project', 'dispatch_app', 'false', 'KEYS', 'alice', false),
      (7, 'request, no list, a party', 'dispatch_app', 'false', '', 'bob', false), (8, 'request, no list, no party', 'dispatch_app', 'false', '', 'carol', false), (9, 'request with no settings at all', 'dispatch_app', '', '', '', false)) v(o, who, role, open, sees, person, private) order by o loop
    update public.projects set visibility = 'private' where c.private and key = keys[1];
    perform set_config('dispatch.viewer_open', coalesce(c.open, ''), true), set_config('dispatch.viewer_sees', case when c.sees = 'KEYS' then array_to_string(keys, ',') else '' end, true), set_config('dispatch.viewer_person', coalesce(c.person, ''), true);
    if c.role is not null then execute 'set local role ' || c.role; end if;
    same := 0; tried := 0; odd_one := 0; odd_none := 0; shown := 0;
    foreach w in array words loop
      execute 'select coalesce(array_agg(artifact_id order by artifact_id), ''{}'') from z_places.documents where search @@ $1::tsquery' into t using w;
      execute 'select coalesce(array_agg(artifact_id order by artifact_id), ''{}'') from z_places.words_by_document_1000(array[$1]) x where x.search @@ $1::tsquery' into f using w;
      if to_regprocedure('z_places.words_by_document_helped(text[])') is not null then
        execute 'select coalesce(array_agg(artifact_id order by artifact_id), ''{}'') from z_places.words_by_document_helped(array[$1]) x where x.search @@ $1::tsquery' into p using w; helped := helped + (t = p)::int; if t <> p then f := null; end if;
      end if;
      execute 'select coalesce(array_agg(artifact_id order by artifact_id), ''{}'') from z_places.rule_one(array[$1]) x where x.search @@ $1::tsquery' into one using w;
      execute 'select coalesce(array_agg(artifact_id order by artifact_id), ''{}'') from z_places.rule_none(array[$1]) x where x.search @@ $1::tsquery' into none_ using w;
      tried := tried + 1; same := same + coalesce(t = f, false)::int; odd_one := odd_one + (t <> one)::int; odd_none := odd_none + (t <> none_)::int; shown := shown + cardinality(t);
    end loop;
    reset role; update public.projects set visibility = 'public' where c.private and key = keys[1];
    total := total + tried; bad := bad + tried - same; seen_one := seen_one + odd_one; seen_none := seen_none + odd_none;
    raise notice 'CALLER % | % | words % | documents shown by the table % | the function shows the same % | controls that differ: first rule alone %, no rule %', c.o, c.who, tried, shown, same, odd_one, odd_none;
  end loop;
  raise notice 'ALL CALLERS: the function as the table in % of %, the one with helpers in % | the first rule alone differs in %, no rule in %', total - bad, total, helped, seen_one, seen_none;
  if bad > 0 then raise exception 'the function shows a caller other documents than the table'; end if;
  if seen_one = 0 or seen_none = 0 then raise exception 'proves nothing: a control was not seen'; end if;
end $$;
rollback;
