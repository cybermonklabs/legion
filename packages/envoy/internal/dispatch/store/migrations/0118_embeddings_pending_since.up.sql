-- replaces: 0118_embeddings_pending_since.up.sql sha256:bc312d069e9b6fff95348f0ec65fed4d0a3a6aad76b9c75cf8e9aa2b88c0ecd6
-- replaces: 0118_embeddings_pending_since.up.sql sha256:a70f517589dc4608e441ac5a75eae818fc72f1d26f00f27972ef7566c1cbff02
-- replaces: 0118_embeddings_pending_since.up.sql sha256:a5ed1ffa4190385a87a09990840d1bd4696635e137c8bd9140f500e767ccadf7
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
