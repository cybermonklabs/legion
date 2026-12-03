-- 20261203001000_refs_one_source_owed.up.sql
-- The queue of text owed an index with the rule this release gives a mention one source: a bare
-- key or a `#id` written in code - a code span, a fence or an indented block - is held by no
-- index, where an address written there is a reference as one written in prose is; the question
-- and the options of an ask a document block holds belong to the block, so the document indexes
-- them and the ask's own rows hold its answer alone; and a document reads no reference inside
-- the `answer=` or `selected=` value of an ask block's opening line, which is a copy of the
-- ask's answer. A build that predates the rule reads all three, so every time it indexes a text
-- it writes those edges back. The triggers of the four migrations after this one owe every
-- write any build makes, the five after those owe every source an edge insert touches, and the
-- walk whose cursor the migration after them creates (20261203001010,
-- store.WalkRefsOneSourceSeed) owes the text already stored, a committed batch at a time in the
-- drain's own loop, so an edge an older build wrote goes with no edit and no command run. A row
-- stays owed until a build that reads this rule has indexed that text itself.
--
-- The fault this queue keeps owed is an edge an older build INSERTS, where refs_forms_owed's
-- (20261117025900) was an edge an older build DELETES: these three readings each hold an edge
-- this build does not write, so the triggers of migrations 20261203001005-20261203001009 watch
-- the inserts into refs and into the four block tables, where 20261117025906-20261117025910 watch
-- the deletes.
--
-- A queue of its own rather than a row in 20261117025900's refs_forms_owed, for that migration's
-- reasons read against the release before this one: a server of it drains refs_forms_owed and
-- settles a row by (kind, id) alone, when it writes that source or drains it with the rule it
-- knows, so during a rolling update it would consume this step's rows and no build would index
-- those texts with this rule. It knows nothing of this table, so what is enqueued here waits for
-- a build that reads it, and this build drains it beside the forms queue, a pass of its own in
-- the one loop under the refs-drains lease (docs.RefsDrainsLease,
-- docs.Service.RunRefsFormsReconciliation).
--
-- No `scope` kind: this rule changes no `#id`, so a question block's settlement moves no edge of
-- it, and every row names one source.
--
-- Its own migration: it creates a table, an index and two functions no trigger calls yet, so it
-- takes no existing table's lock, and the four trigger migrations after it each hold one table's
-- own (20261117025900-20261117025904's precedent).
create table refs_one_source_owed (
  kind text not null check (kind in ('comment', 'ask', 'message', 'artifact')),
  id uuid not null,
  enqueued_at timestamptz not null default now(),
  primary key (kind, id)
);
-- The index the drain reads through, on the whole order it reads in (refs.ListOwed, `order by
-- enqueued_at, kind, id limit $1`): the walk that seeds the queue (20261203001010) gives a whole
-- batch of the corpus one enqueued_at, so an index on that column alone would leave each pass
-- sorting the backlog of a batch before its limit could cut it (refs_forms_owed_enqueued's
-- reason).
create index refs_one_source_owed_enqueued on refs_one_source_owed (enqueued_at, kind, id);

-- The trigger function of the comments, asks and messages triggers: the row's kind is the
-- trigger's argument, and a write that lands on a row already owed moves its enqueued_at, so a
-- drain that read the earlier time leaves the row owed (refs.SettleOwed).
create or replace function refs_one_source_owe() returns trigger language plpgsql as $$
begin
  insert into refs_one_source_owed (kind, id, enqueued_at) values (tg_argv[0], new.id, now())
  on conflict (kind, id) do update set enqueued_at = excluded.enqueued_at;
  return null;
end;
$$;

-- A document version owes its document: the version's own text is the text read again.
create or replace function refs_one_source_owe_version() returns trigger language plpgsql as $$
begin
  insert into refs_one_source_owed (kind, id, enqueued_at) values ('artifact', new.artifact_id, now())
  on conflict (kind, id) do update set enqueued_at = excluded.enqueued_at;
  return null;
end;
$$;
