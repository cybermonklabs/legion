-- replaces: 20261105152945_going_requests.up.sql sha256:85ed4817aecb66ab34f969e810596e219acb79fa5980c3d52ce7a6fed7566539
-- replaces: 20261105152945_going_requests.up.sql sha256:778de2e4b6dc98edfeb30610f20746ec664f2c86eca7f6def28af72d7973a4b2
-- replaces: 20261105152945_going_requests.up.sql sha256:802171408d6d9782f9b5bdbb30e492f0e7597f75120c0a22c76a15476e2bb15b
create table going_requests (
  id uuid primary key default gen_random_uuid(),
  author jsonb not null,
  project text not null,
  words text not null,
  created_at timestamptz not null default now(),
  ends_at timestamptz not null
);

create table going_events (
  request_id uuid not null references going_requests(id) on delete cascade,
  sequence integer not null check (sequence > 0),
  name text not null,
  data jsonb not null,
  created_at timestamptz not null default now(),
  unique (request_id, sequence)
);

create unique index going_events_terminal on going_events (request_id) where name in ('end', 'error');
