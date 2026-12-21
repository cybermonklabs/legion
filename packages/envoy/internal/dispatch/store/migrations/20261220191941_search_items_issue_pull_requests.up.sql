-- 20261220191941_search_items_issue_pull_requests.up.sql — an issue's search_items row holds the
-- number and the title's words of each pull request linked to it: search_items' insert trigger
-- writes them, the record of the pass that writes the rows stored before gates it, and queue
-- triggers keep the rows current.
--
-- Why. An issue's row held its key, its title and its spec (20261201082431). The pull requests
-- that delivered the issue were not in it: their numbers and titles were in the comments that named
-- them, where any did, so a question such as "which pull request added the byte budgets" found a
-- comment, or nothing, and never the issue the pull request was for.
--
-- The lines (search_items_issue_lines). An issue's pull requests are the union of two sources,
-- one row a pull request, keyed by its repository, compared without case as delivery's
-- linkedHeadJoin compares it, and its number: the pull requests attributed to the issue
-- (pull_request_heads.issue_key), the attribution the issue page and the results read take an
-- issue's pull requests from; and the pull requests its external links name by their own URL,
-- matched by refs.PullRequestURLPattern's very text, which is how a person or an agent ties an
-- issue to a pull request the attribution gave another issue, or none: an umbrella issue links each
-- pull request of its parts. delivery_pull_requests is no source: it follows pull_request_heads
-- (delivery/stored_attribution.go) and holds no row in production. A pull request linked from two
-- issues is in both rows. The lines write each repository once, on a line of its own, in the
-- order of the repository in lower case, and under it a line for each of its pull requests, newest
-- first: `#<number>` and the words of its title that no earlier line of the issue wrote, compared
-- without case, newest first across the issue's repositories. A word is a token of Postgres's
-- default parser, which search_token_words reads the text through too, read from the title through
-- search_text: a hyphenated word is its parts, not the whole, and `INFRA-1588` is the word `INFRA`
-- and the number `-1588`, so an issue whose titles all end with an issue key writes `INFRA` once
-- and each number once. The title is the head row's; a link to a pull request no head row holds
-- has no title, and spells the repository as the link does.
--
-- Why each word once. An umbrella issue holds hundreds of pull requests whose titles repeat the
-- same words (`feat`, `fix`, a scope, a project's key). Written whole, those words' frequency
-- saturates BM25's term-frequency curve, and the issue ranked first or second for one-word queries
-- such as `fix` on a production-shaped copy, where it ranked past fiftieth before. A cap on the
-- number of pull requests made it worse, because a shorter text is less length-normalized, and it
-- dropped the oldest pull request, the very one a search of its title then cannot find. Each word
-- once keeps every pull request's number and every word of every title in the row, so the issue is
-- found by any of them, and no word's frequency grows with the number of pull requests.
--
-- The trigger (search_items_add_lines, search_items_lines). Every writer of an issue's row writes
-- it through search_items' insert trigger, as 20261217015906's search_items_words adds the words of
-- slash-joined tokens: the worker, the fill, the words refresh, the lines pass below, and a process
-- of the release before, during a roll or after a rollback, since the trigger stays with the
-- database whatever build runs. For an issue's row, once the lines pass's record reads begun, it
-- puts the lines after the line of the key and the title and before the spec, with a newline after
-- them, and adds their lexemes to the vector after the issue's own through
-- search_vector_with_words, which leaves eight empty positions before each line, so a quoted phrase
-- does not run from one line into the next, and keeps the vector as it was where the two would pass
-- Postgres's 1 MB limit of a tsvector. An issue with no linked pull request keeps its row byte for
-- byte. A row whose text already holds its lines there takes nothing more. The trigger is named so
-- that it fires before search_items_words (Postgres fires a table's triggers of one event in the
-- order of their names), and the words of the lines' slash-joined repository names are added with
-- the rest. The upsert's `where` compares the trigger's row, so a writer's upsert of an issue whose
-- row already holds its lines changes nothing. The trigger reads the record and the links only for
-- an issue's row.
--
-- The record and the lines pass (search_items_lines_refresh). A database whose search table holds
-- rows already keeps them in the form they were written in until the lines pass begins: store's
-- RefreshIssueLinesWhen begins it only once 20261217015906's words refresh reads done, setting
-- begun under the search items lock, so a worker batch either committed before it, and the pass
-- writes that row again, or reads the record after it. It then walks the issue kind alone, in paced
-- batches of its own size under the same lock and the fill's lease, after the words refresh
-- (api.RunSearchItemsRefresh), rewriting each linked issue's row, and records itself done. So the
-- words refresh and the lines pass are two passes, never merged into one, in any order of release.
-- A database with no search item records the pass begun and done, and its fill writes every row
-- with its lines. The rows the pass rewrites leave the bm25 indexes' statistics stale until the
-- deployment's repack of search_items, which waits for the pass's record to read done
-- (store/README.md gives the order).
--
-- The queue triggers. A row of search_items follows its item's write through the queue
-- 20261201082432's triggers fill, and an issue's lines read two tables those triggers do not watch,
-- so a write of either queues the issues whose lines it changes, one row an issue, inside the
-- writer's transaction, and the worker writes their rows:
--
--   - pull_request_heads: an insert, a delete, and an update that moves repo, number, title or
--     issue_key queue the issue the row named before and the one it names now, and each issue
--     whose external link is the pull request's own URL, before and after. The link is compared
--     with `https://github.com/<repo>/pull/<number>` in lower case on both sides, not as written:
--     the lines read a link's owner and name in any case and join them to the head by lower(repo),
--     and a person types a link as they like (`https://github.com/Acme/Widgets/pull/7`), so a link
--     compared exactly would hold a line whose title change queues nothing. Each comparison is one
--     probe of issue_external_links_url_lower, the index on lower(url) that
--     0085_delivery_attribution_inputs created and check_states' functions (20261206090012) probe
--     the same way, so this migration builds no index. Every writer of a head names each column
--     in its `do update set` on each write (20261206090020's header), so the update trigger tests
--     that one of the four moved, as that migration's does: a write of the state, the head commit,
--     the times of a read or anything else queues nothing, nor does a head that no issue holds and
--     no link names.
--   - issue_external_links: an insert, a delete, and an update that moves url or issue_key queue
--     the issue the row named before and the one it names now. A patch of an issue's links deletes
--     them all and inserts the new ones in two statements (api's writeExternalLinks), so it queues a
--     row a link, which the worker reads as one issue a batch; a link that names no pull request
--     queues its issue too, whose row the worker then reads as it stands and leaves unwritten.
--
-- Each table and function every trigger and function below names is named with its schema: they
-- run in the transaction of whatever writes the row, and a data-only restore loads with
-- search_path empty (20261217015906's header). coalesce is an SQL form, not a function. A
-- pg_restore of a whole dump creates the triggers after it loads the data, so a restored database
-- keeps its stored rows as they were dumped. A data-only restore into a database that has the
-- triggers fires them: a row whose text already holds its lines takes nothing more, and a row
-- loaded before the record or the issue it names reads as not begun or as no issue, and is loaded
-- as it stands.
--
-- A roll and a rollback. The trigger, the record and the queue triggers stay after a rollback, so
-- the release before writes each issue's row through the trigger as this build does, with its
-- lines once the record reads begun, and no linked issue's row is left without them; the record
-- keeps its state across the roll, and a pass a rollback stopped resumes from its cursor at the
-- next boot of a build that has it.
--
-- What it costs. Each queue trigger is one insert into search_items_queue a queued issue and at
-- most two index probes. search_items_add_lines reads the one-row record for each issue row a
-- writer inserts, and once it reads begun, the issue's attributed heads, its links and each link's
-- head, by their indexes, and its own key and title; a row of another kind reads nothing. The lines
-- pass, its batches and what searches and queued writes beside it see are measured on a copy of
-- production's shape in the pull request that adds this migration.
--
-- The locks. `create trigger` takes SHARE ROW EXCLUSIVE on its table: a read is not held, every
-- write of that table waits for the commit, and the migration waits for the writes already in
-- flight, the release before's worker and fill batches among them. The three tables are taken in
-- the order of their names, the order of the runner's first lock (pgmigrate.FirstLockTables), and
-- the record, which this migration creates, last. A live writer that writes two of them in another
-- order, as an issue's delete may through its foreign keys, can still meet it, and the lock_timeout
-- below is 20261201082432's answer to that, kept for the same reason: half a second, shorter than
-- deadlock_timeout, makes this migration give up first, with 55P03 and having applied nothing, and
-- the runner tries again within its shared run budget (internal/pgmigrate/doc.go). No statement
-- reads a row of the three tables, and the probe of search_items stops at its first row.
set local lock_timeout = '500ms';

create table public.search_items_lines_refresh (
  singleton boolean primary key default true check (singleton),
  kind text not null default '',
  id text not null default '',
  begun boolean not null default false,
  done boolean not null default false,
  completed_at timestamptz
);

-- The lines of issue's linked pull requests, as the header says, or null where it has none.
create function public.search_items_issue_lines(issue text) returns text
language sql stable parallel safe strict as $$
  with links as (
    select distinct on (pg_catalog.lower(x.repo), x.number) x.repo, x.number, x.title
      from (
        select h.repo, h.number, h.title, 0 as source
          from public.pull_request_heads h
         where h.issue_key = $1
        union all
        select coalesce(h.repo, m.part[1] || '/' || m.part[2]), m.part[3]::integer, coalesce(h.title, ''), 1
          from public.issue_external_links e
         cross join lateral pg_catalog.regexp_match(e.url, '^[hH][tT][tT][pP][sS]://[gG][iI][tT][hH][uU][bB]\.[cC][oO][mM]/([A-Za-z0-9][A-Za-z0-9_-]{0,38})/([A-Za-z0-9._-]+)/pull/([1-9][0-9]{0,8})$') as m (part)
          left join public.pull_request_heads h
            on pg_catalog.lower(h.repo) = pg_catalog.lower(m.part[1] || '/' || m.part[2]) and h.number = m.part[3]::integer
         where e.issue_key = $1 and m.part is not null
      ) x
     order by pg_catalog.lower(x.repo), x.number, x.source, x.repo
  ), ranked as (
    select l.repo, l.number, l.title, pg_catalog.row_number() over (order by l.number desc, pg_catalog.lower(l.repo)) as pos
      from links l
  ), words as (
    select r.pos, w.token as word, w.at,
           pg_catalog.row_number() over (partition by pg_catalog.lower(w.token) order by r.pos, w.at) as seen
      from ranked r
     cross join lateral pg_catalog.ts_parse('pg_catalog.default', public.search_text(r.title)) with ordinality as w (tokid, token, at)
      join pg_catalog.ts_token_type('pg_catalog.default') k on k.tokid = w.tokid
     where k.alias not in ('blank', 'numhword', 'asciihword', 'hword')
  ), fresh as (
    select pos, pg_catalog.string_agg(word, ' ' order by at) filter (where seen = 1) as words from words group by pos
  ), blocks as (
    select pg_catalog.lower(r.repo) as repo_key,
           (pg_catalog.array_agg(r.repo order by r.pos))[1] || E'\n' ||
             pg_catalog.string_agg('#' || r.number || coalesce(' ' || f.words, ''), E'\n' order by r.pos) as block
      from ranked r
      left join fresh f on f.pos = r.pos
     group by pg_catalog.lower(r.repo)
  )
  select public.search_text(pg_catalog.string_agg(block, E'\n' order by repo_key)) from blocks
$$;

-- An issue's row with its lines, once the lines pass's record reads begun: after the first line of
-- the text, the key and the title, which every writer's source writes and ends with a newline, and
-- in the vector after the issue's own lexemes. A row whose text already holds its lines there
-- takes nothing more, which is what a data-only restore of a stored row loads.
--
-- It reads the row's own text and writes it again, and calls no function that hands Postgres's
-- text-search parser anything, as search_items_add_words does (20261217015906): the parser's input
-- is normalised where it is read (search_items_issue_lines), so this function is no trigger of
-- api's TestEverySearchTriggerHandsTheParserOnlyNormalisedText, whose six it leaves as they are.
create function public.search_items_add_lines() returns trigger
language plpgsql as $$
declare
  lines text;
  first integer;
begin
  if new.kind <> 'issue' then
    return new;
  end if;
  if not coalesce((select r.begun from public.search_items_lines_refresh r), false) then
    return new;
  end if;
  lines := public.search_items_issue_lines(new.id);
  if lines is null then
    return new;
  end if;
  first := pg_catalog.strpos(new.text, E'\n');
  if first = 0 or pg_catalog.substr(new.text, first + 1, pg_catalog.length(lines) + 1) = lines || E'\n' then
    return new;
  end if;
  new.text := pg_catalog.left(new.text, first) || lines || E'\n' || pg_catalog.substr(new.text, first + 1);
  new.search := public.search_vector_with_words(new.search, lines);
  return new;
end $$;

-- The issues whose lines a write of a head changes: the issue the head named before and the one it
-- names now, and each issue whose external link is the pull request's own URL under either form of
-- the row. OLD is null in an insert and NEW in a delete, and their fields with them.
create function public.pull_request_heads_search_items_queue() returns trigger
language plpgsql as $$
begin
  insert into public.search_items_queue (kind, item_id)
  select 'issue', queued.issue_key
    from (
      select old.issue_key
      union
      select new.issue_key
      union
      select l.issue_key
        from public.issue_external_links l
       where pg_catalog.lower(l.url) = any (array[
               pg_catalog.lower('https://github.com/' || old.repo || '/pull/' || old.number),
               pg_catalog.lower('https://github.com/' || new.repo || '/pull/' || new.number)])
    ) queued (issue_key)
   where queued.issue_key is not null;
  return null;
end $$;

-- The issues whose lines a write of an external link changes: the issue the link named before and
-- the one it names now.
create function public.issue_external_links_search_items_queue() returns trigger
language plpgsql as $$
begin
  insert into public.search_items_queue (kind, item_id)
  select 'issue', queued.issue_key
    from (select old.issue_key union select new.issue_key) queued (issue_key)
   where queued.issue_key is not null;
  return null;
end $$;

create trigger issue_external_links_search_items_queue
  after insert or delete on public.issue_external_links
  for each row execute function public.issue_external_links_search_items_queue();
create trigger issue_external_links_search_items_queue_update
  after update on public.issue_external_links
  for each row when ((old.url, old.issue_key) is distinct from (new.url, new.issue_key))
  execute function public.issue_external_links_search_items_queue();
create trigger pull_request_heads_search_items_queue
  after insert or delete on public.pull_request_heads
  for each row execute function public.pull_request_heads_search_items_queue();
create trigger pull_request_heads_search_items_queue_update
  after update on public.pull_request_heads
  for each row when ((old.repo, old.number, old.title, old.issue_key)
    is distinct from (new.repo, new.number, new.title, new.issue_key))
  execute function public.pull_request_heads_search_items_queue();
create trigger search_items_lines before insert on public.search_items
  for each row execute function public.search_items_add_lines();

-- Inserted after the trigger, under its lock, so that a row written before the trigger is one the
-- probe sees.
insert into public.search_items_lines_refresh (begun, done, completed_at)
select not held.items, not held.items, case when not held.items then now() end
  from (select exists (select from public.search_items) as items) held;
