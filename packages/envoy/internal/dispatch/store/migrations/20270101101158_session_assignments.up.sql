-- Where each workload session runs, as its owner registered it at Dispatch (POST
-- /api/session-assignments, internal/workloadsession). Dispatch admits a workload session, such as
-- an Agent Substrate actor's, only where its row says it runs, and holds a person's pod's session
-- that a row names to that row. It asks the secrets broker nothing for it.
--
-- version counts the session's moves. Every check of a session reads its row, so a move refuses an
-- answer admitted under the old version from the move's commit; the new row is admitted only from
-- in_force_at, the commit plus Dispatch's hold. A write that checks its caller in its own
-- transaction reads the row under its share lock, so a move waits for that write to commit.
--
-- A new table that the release before neither reads nor writes, so it rolls beside this one
-- (internal/dispatch/store/README.md, "Rolling releases").
create table session_assignments (
    session text collate "C" primary key,
    principal text not null,
    runtime text not null check (runtime in ('actor', 'pod')),
    issuer text not null,
    account text not null,
    workload_uid text not null,
    thumbprint text not null,
    generation bigint not null check (generation >= 0),
    version bigint not null check (version > 0),
    owner text not null,
    released boolean not null,
    set_at timestamptz not null,
    in_force_at timestamptz not null
);

-- The read role reads every column but the thumbprint, which names the key a session's proofs are
-- signed with. dispatch_reader_test.go names it in dispatchReaderNeverRead.
do $$
begin
  if not exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    return;
  end if;
  grant select (session, principal, runtime, issuer, account, workload_uid, generation, version, owner, released, set_at, in_force_at)
    on public.session_assignments to dispatch_reader;
end
$$;
