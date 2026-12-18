-- 20261218031417_meaning_vectors_default_writes.up.sql - a count of the writes of rows into the
-- meaning vectors' default partition, which the index pass's drain of that partition reads to know
-- that no row came in while it walked it.
--
-- Why. A partition attach scans the whole default partition in ATTACH PARTITION, and moves the
-- project's rows out of it in its own transaction (store.attachMeaningVectorPartitionInTx). With
-- many rows there, the 569,046 rows of one project the recipe's meaning smoke staged, that
-- transaction cannot keep its bounds cold: ATTACH PARTITION alone read 35,916 pages, about 24.7 s at
-- 0.687 ms a page, and no attach of any project committed while those rows stood. So the index pass
-- drains a default partition past the size an attach can carry (store.drainMeaningVectorsDefault):
-- in short transactions it walks the partition's rows by its primary key and queues an owner repair
-- for the owner of each copy, which writes the copy again from its source once the project's
-- partition is attached, and then it truncates the partition, which takes no time whatever its size.
-- A truncate removes every row, so it is right only when no row came in after the walk began:
-- meaning_vectors_default_writes counts each row written into the partition, and the truncate runs
-- only where the count stands where it stood when the walk began, which the walk read while no
-- transaction held a write of the partition open.
--
-- What changes. The sequence meaning_vectors_default_writes; meaning_vectors_default_written, a
-- trigger function that takes its next value; and the row trigger meaning_vectors_default_written
-- on meaning_vectors_default before each insert and each update, which leaves the row as it is.
--
-- During a roll. No function of this schema copies a vector into the default partition
-- (20261216010614), so neither build writes a row there, and the release before's attach only
-- deletes from it. A row a writer outside Dispatch writes there is written as before, and counted.
-- An image rollback needs no schema rollback.
--
-- What it costs to apply. A create sequence, a create function and a create trigger, which takes
-- meaning_vectors_default in SHARE ROW EXCLUSIVE for the catalog write alone and reads no row.
create sequence public.meaning_vectors_default_writes;

create function public.meaning_vectors_default_written() returns trigger
language plpgsql as $$
begin
  perform pg_catalog.nextval('public.meaning_vectors_default_writes'::regclass);
  return new;
end;
$$;

create trigger meaning_vectors_default_written before insert or update on public.meaning_vectors_default
for each row execute function public.meaning_vectors_default_written();
