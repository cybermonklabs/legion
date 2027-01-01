-- replaces: 20261103205037_refs_grammar_owed.up.sql sha256:cbd1eeed81b2725a6796f748e33669c5fe94865c7c80720f8eb212a1a4c6ebe7
-- replaces: 20261103205037_refs_grammar_owed.up.sql sha256:16a45de690b4c5746052c9373265e8f31b80a8a765dd08a7044cc553a308cc86
-- replaces: 20261103205037_refs_grammar_owed.up.sql sha256:1058aaf5f3ea0de2652faed089231f800b24ae9446ec7a570eb2c1c3dbaabc38
create table refs_grammar_owed (
  kind text not null check (kind in ('comment', 'ask', 'message', 'artifact', 'scope')),
  id uuid not null,
  enqueued_at timestamptz not null default now(),
  primary key (kind, id)
);
-- The index the drain reads through, on the whole order it reads in (refs.OwedSources, `order by
-- enqueued_at, kind, id limit $1`): the seed below gives every row of the corpus one enqueued_at,
-- so an index on that column alone would leave each tick sorting the entire backlog before its
-- limit could cut it. On all three columns the read stops after its limit, and takes every column
-- it selects from the index.
create index refs_grammar_owed_enqueued on refs_grammar_owed (enqueued_at, kind, id);

-- The trigger function of the comments, asks and messages triggers: the row's kind is the
-- trigger's argument, and a write that lands on a row already owed moves its enqueued_at, so a
-- drain that read the earlier time leaves the row owed (refs.OwedSources).
create or replace function refs_grammar_owe() returns trigger language plpgsql as $$
begin
  insert into refs_grammar_owed (kind, id, enqueued_at) values (tg_argv[0], new.id, now())
  on conflict (kind, id) do update set enqueued_at = excluded.enqueued_at;
  return null;
end;
$$;

-- A document version owes two rows: the document, whose own text is read with the whole grammar
-- again, and its scope, since the version's question blocks are the map every `#id` written in
-- that document's scope resolves against, and a version can add, rename or drop one.
create or replace function refs_grammar_owe_version() returns trigger language plpgsql as $$
begin
  insert into refs_grammar_owed (kind, id, enqueued_at)
  select owed.kind, new.artifact_id, now() from unnest(array['artifact', 'scope']) as owed(kind)
  on conflict (kind, id) do update set enqueued_at = excluded.enqueued_at;
  return null;
end;
$$;

-- An ask that gains or changes the block it is the question of settles that block: every `#id`
-- naming it in the document's scope resolves from then on, so that document's scope is owed. An
-- ask whose block moves to another document owes the document it left as well, whose scope holds
-- `#id`s that resolved to it and resolve to nothing now.
create or replace function refs_grammar_owe_ask_scope() returns trigger language plpgsql as $$
begin
  if new.block_artifact_id is not null then
    insert into refs_grammar_owed (kind, id, enqueued_at) values ('scope', new.block_artifact_id, now())
    on conflict (kind, id) do update set enqueued_at = excluded.enqueued_at;
  end if;
  if tg_op = 'UPDATE' and old.block_artifact_id is not null
     and old.block_artifact_id is distinct from new.block_artifact_id then
    insert into refs_grammar_owed (kind, id, enqueued_at) values ('scope', old.block_artifact_id, now())
    on conflict (kind, id) do update set enqueued_at = excluded.enqueued_at;
  end if;
  return null;
end;
$$;
