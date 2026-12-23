-- replaces: 20261105204141_project_gated_steps.up.sql sha256:7d990bd3d7e3c3171d56902e0ff73e6e755b9d553c4bf07f7d7ab778966545de
-- replaces: 20261105204141_project_gated_steps.up.sql sha256:a7cdc7cbff22b1725998b87e422a3a842c16048c22b90f9611112a5651ded256
alter table projects
  add column gated_steps text[] not null default '{}'
  check (gated_steps <@ array['decisions', 'criteria', 'spec']);
