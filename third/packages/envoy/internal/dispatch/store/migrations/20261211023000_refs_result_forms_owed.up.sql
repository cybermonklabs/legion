-- replaces: 20261211023000_refs_result_forms_owed.up.sql sha256:b40a00cbbb1d0d80b5c669aaf412421b0e1715910fef27f87126503a73878e6b
-- replaces: 20261211023000_refs_result_forms_owed.up.sql sha256:f7caecb57c7c77529076a877a9580de1e79d8b778cbf0b76703493e1f39ff494
-- kept for one release: result-forms-ref-repair
create table refs_result_forms_owed (
  kind text not null check (kind in ('comment', 'ask', 'message', 'artifact')),
  id uuid not null,
  enqueued_at timestamptz not null default now(),
  primary key (kind, id)
);
create index refs_result_forms_owed_enqueued on refs_result_forms_owed (enqueued_at, kind, id);
