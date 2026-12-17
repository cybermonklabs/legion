-- 20261217020000_embeddings_claims.up.sql - the embedding queue's claims, renewals and retries
-- live in a table of their own, so none of them rewrites a row of embeddings.
--
-- Why. The queue (internal/dispatch/embedqueue) claimed a pending row by moving its
-- next_attempt_at claimWindow ahead, renewed the claim the same way, and scheduled a retry the same
-- way. next_attempt_at is a key of embeddings_pending, so each such update made a new version of
-- the row, never HOT, and PostgreSQL inserted it into every index whose predicate it met: a pending
-- row that still holds the vector of an earlier text (embeddings_enqueue leaves it in place) went
-- into embeddings_cosine and its kind's own HNSW graph again, a graph search pgvector does not
-- interrupt. In a failover window one claim held its row 5,842 ms, past its own statement_timeout
-- and the client's deadline.
--
-- What changes. embeddings_claims holds at most one claim per row of embeddings: the content_hash
-- the claim read, claimed_until (when the claim lapses, or when the retry a failed attempt
-- scheduled falls due), the claimer (the token of the claim statement that made it) and the retry
-- counts. A row of embeddings is due when it is pending and alive, its next_attempt_at has come,
-- and no claim names it at its content_hash with a claimed_until still to come. A write that
-- changes the row's text changes content_hash, so a claim of the earlier text holds nothing and the
-- row is due at once, as before; a crashed claimer's rows are due once their claims lapse. The
-- claim, its renewal and the retry write this table alone; the commit writes the vector, matched by
-- content_hash, and deletes the claim; a row the queue marks dead loses its claim too. Each of them
-- takes a claim FOR UPDATE SKIP LOCKED, and a claim is inserted only by a claim statement that
-- holds the row of embeddings locked, so no statement waits for another's claim.
--
-- The roll. The release before this one claims, renews and retries through next_attempt_at and
-- reads no claim here; this release honours a next_attempt_at still to come, so it claims no row
-- that release holds. embeddings_claim_held keeps that release off a row this one holds: an update
-- that moves next_attempt_at to a moment still to come and leaves content_hash as it was - that
-- release's claim, renewal or retry; this release sends none - writes nothing to a row a live claim
-- here holds at that content_hash, so that release's claim answers the row unclaimed, and its late
-- renewal or retry of a row it no longer holds changes nothing. Every other write of embeddings
-- passes the trigger's condition and runs no function. The next release drops the trigger once no
-- release that claims through next_attempt_at serves.
--
-- What it costs to apply. A create table of a new table, a create function, and a create trigger
-- on embeddings, which takes SHARE ROW EXCLUSIVE on it to this migration's commit: the runner
-- tries it under a 500 ms lock_timeout, as 20261212052521 does, and again after a lock timeout. No
-- row is rewritten. An image rollback needs no schema rollback: the release before ignores the
-- table, and the trigger finds no live claim once this release stops claiming.
set local lock_timeout = '500ms';

create table public.embeddings_claims (
  kind text not null,
  id text not null,
  content_hash text not null,
  claimed_until timestamptz not null,
  claimer text not null,
  -- The retry counts of embeddings, as integer as they are there.
  -- squawk-ignore prefer-bigint-over-int
  attempt_count integer not null default 0,
  -- squawk-ignore prefer-bigint-over-int
  confirmed_failures integer not null default 0,
  primary key (kind, id)
);

create function public.embeddings_claim_held() returns trigger
language plpgsql as $$
begin
  if exists (
    select 1 from public.embeddings_claims c
     where c.kind = new.kind and c.id = new.id and c.content_hash = new.content_hash and c.claimed_until > now()
  ) then
    return null;
  end if;
  return new;
end;
$$;

create trigger embeddings_claim_held before update of next_attempt_at on public.embeddings
for each row when (new.next_attempt_at > now() and new.next_attempt_at is distinct from old.next_attempt_at
  and new.content_hash = old.content_hash)
execute function public.embeddings_claim_held();
