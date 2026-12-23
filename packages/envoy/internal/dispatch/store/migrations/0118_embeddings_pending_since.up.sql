-- 0118_embeddings_pending_since.up.sql
-- replaces: 0118_embeddings_pending_since.up.sql sha256:bc312d069e9b6fff95348f0ec65fed4d0a3a6aad76b9c75cf8e9aa2b88c0ecd6
-- INFRA-393: the server keeps meaning search's coverage itself (internal/dispatch/embedqueue's
-- coverage pass), and its coverage report says how long the oldest item has waited for a current
-- vector. Two columns serve that:
--
-- pending_since is when a row's wait began: it was inserted, its text changed (embeddings_enqueue
-- below), the coverage pass repaired it, the pass re-admitted it after it died under another model
-- or place, or the pass dropped a vector another model or place made. A text change and a repair
-- restart it even on a row already pending; only the vector drop leaves a pending row's value as it
-- was. A worker's retry does not write it, so a retry never resets the age the report shows. A row
-- that is pending at this migration takes its own created_at, the closest record of when it began
-- waiting.
--
-- dead_model is the embedder identity (embed.Embedder.Identity) under which a row was confirmed
-- dead. A row dead under another model or place gets this place's attempts once (the coverage
-- pass re-admits it); a row dead under the configured identity stays dead until its text changes,
-- or, when its text has nothing to embed, until the pass settles it with no vector.
--
-- Both are additive with a default, so the release before this one keeps reading and writing the
-- table: it inserts only through embeddings_enqueue, replaced below, or with an insert that names
-- neither column (the default fills pending_since), and it never reads either.
--
-- `embeddings.pending_since` is `not null default now()` and `embeddings.dead_model` is nullable.
-- This migration replaces `embeddings_enqueue` so a text change restarts the wait and clears
-- `dead_model`. A row already dead at this migration records `us.cohere.embed-v4:0`
-- (`embed.BedrockModel`), the earlier identity assumed by the migration. A deployment keeping that
-- identity does not re-admit the row; one switching to Azure re-admits it once. A row the earlier
-- release confirmed dead during the roll held no identity, and got the new release's attempts once.
--
-- Migrations `0118_embeddings_pending_since` and `0119_drop_embeddings_backfill_progress` moved
-- meaning search's coverage into the server (`internal/dispatch/embedqueue`).
-- replaces: 0118_embeddings_pending_since.up.sql sha256:a70f517589dc4608e441ac5a75eae818fc72f1d26f00f27972ef7566c1cbff02
-- replaces: 0118_embeddings_pending_since.up.sql sha256:a5ed1ffa4190385a87a09990840d1bd4696635e137c8bd9140f500e767ccadf7
-- `0118`'s updates write only the columns it adds, and `0119` drops nothing a running build
-- still reads.
alter table embeddings
  add column pending_since timestamptz not null default now(),
  add column dead_model text;

update embeddings set pending_since = created_at
  where embedded_hash is distinct from content_hash;

-- Every row already dead here died under us.cohere.embed-v4:0 on Bedrock (embed.BedrockModel), the
-- identity every release before this one embedded with, so it records that identity: a deployment
-- that keeps Bedrock leaves these rows dead rather than spending its attempts on them again, and a
-- switch to Azure still re-admits each of them once, as for any row dead under another identity.
-- During the roll, a row the release before this one confirms dead after this update records no
-- identity, so this release's coverage pass gives it this identity's attempts once.
update embeddings set dead_model = 'us.cohere.embed-v4:0'
  where dead;

-- embeddings_enqueue as 0072 wrote it, and on a text change it also starts the row's wait again
-- and forgets the identity it died under: a row whose content moved on deserves a fresh set of
-- attempts wherever it is embedded.
create or replace function embeddings_enqueue(p_kind text, p_id text, p_text text) returns void
language plpgsql as $$
declare
  v_hash text := encode(sha256(convert_to(p_text, 'UTF8')), 'hex');
begin
  insert into embeddings (kind, id, text_snapshot, content_hash)
  values (p_kind, p_id, p_text, v_hash)
  on conflict (kind, id) do update
    set text_snapshot = excluded.text_snapshot,
        content_hash = excluded.content_hash,
        attempt_count = 0,
        confirmed_failures = 0,
        next_attempt_at = now(),
        dead = false,
        dead_model = null,
        pending_since = now()
    where embeddings.content_hash is distinct from excluded.content_hash;
end;
$$;
