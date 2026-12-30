-- Store each receipt repair's sanitized answer before publishing it. The outbox holds the exact
-- copy key and claim generation, and saves the read's original lease while the key is held for
-- publication. After the broker acknowledges the answer, receipt repair restores the original
-- lease, extends it for a covering answer, or releases it for a terminal answer.
-- The preceding worker sees a held claim and can keep processing other keys during a rollout.
create table public.ci_repair_outbox (
    raw_stream text not null,
    stream_epoch bigint not null,
    repo text not null,
    kind text not null,
    object_id bigint not null,
    context text not null,
    attempt bigint not null,
    head_key text not null,
    claim_gen bigint primary key,
    lease_until timestamptz not null,
    status_created_at timestamptz,
    status_id bigint,
    insufficient boolean not null,
    end_reads boolean not null,
    answer bytea not null,
    stored_at timestamptz not null default clock_timestamp(),
    unique (raw_stream, stream_epoch, repo, kind, object_id, context, attempt, head_key)
);

do $$
begin
    if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
        grant select (raw_stream, stream_epoch, repo, kind, object_id, context, attempt, head_key, claim_gen, lease_until,
            status_created_at, status_id, insufficient, end_reads, answer, stored_at) on public.ci_repair_outbox to dispatch_reader;
    end if;
end
$$;
