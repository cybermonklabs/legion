-- replaces: 20261117025900_refs_forms_owed.up.sql sha256:60de149daaffc3c8f5084a3bb01c628c620b290c3a33345ab030a8fc64e32c10
-- replaces: 20261117025900_refs_forms_owed.up.sql sha256:40090ecc401e8626f78e94e9b7f3b9019ef642e0e42e59e0e42e30f76e7deeec
-- replaces: 20261117025900_refs_forms_owed.up.sql sha256:4117c4013b2d975d1f310acca2dd708beae7b85a8297dd51af23de6e8b36d8d3
create table refs_forms_owed (
  kind text not null check (kind in ('comment', 'ask', 'message', 'artifact')),
  id uuid not null,
  enqueued_at timestamptz not null default now(),
  primary key (kind, id)
);
-- The index the drain reads through, on the whole order it reads in (refs.ListOwed, `order by
-- enqueued_at, kind, id limit $1`): the seed below gives every row of the corpus one enqueued_at,
-- so an index on that column alone would leave each pass sorting the entire backlog before its
-- limit could cut it (refs_grammar_owed_enqueued's reason).
create index refs_forms_owed_enqueued on refs_forms_owed (enqueued_at, kind, id);

-- The trigger function of the comments, asks and messages triggers: the row's kind is the
-- trigger's argument, and a write that lands on a row already owed moves its enqueued_at, so a
-- drain that read the earlier time leaves the row owed (refs.SettleOwed).
create or replace function refs_forms_owe() returns trigger language plpgsql as $$
begin
  insert into refs_forms_owed (kind, id, enqueued_at) values (tg_argv[0], new.id, now())
  on conflict (kind, id) do update set enqueued_at = excluded.enqueued_at;
  return null;
end;
$$;

-- A document version owes its document: the version's own text is the text read again.
create or replace function refs_forms_owe_version() returns trigger language plpgsql as $$
begin
  insert into refs_forms_owed (kind, id, enqueued_at) values ('artifact', new.artifact_id, now())
  on conflict (kind, id) do update set enqueued_at = excluded.enqueued_at;
  return null;
end;
$$;
