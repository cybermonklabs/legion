-- Waits and deliveries survive a sender restart; deleting a wait or subscription removes its deliveries.
-- The new column has no default or backfill, so older sign-in writes need not supply it.
-- Withhold both copies of the endpoint, and the device keys in push_subscriptions,
-- from read-only logins before deployment.
create table push_subscriptions (
  endpoint text primary key,
  login text not null references people(email),
  p256dh text not null,
  auth text not null,
  origin text not null,
  session_generation bigint not null,
  device_label text not null check (char_length(device_label) <= 64),
  created_at timestamptz not null default now(),
  noticed_at timestamptz,
  last_success_at timestamptz,
  last_failure_at timestamptz
);
create index push_subscriptions_login on push_subscriptions (login);

create table push_waits (
  ask_id uuid not null references asks(id) on delete cascade,
  login text not null,
  found_at timestamptz not null,
  primary key (ask_id, login)
);

create table push_deliveries (
  ask_id uuid not null,
  login text not null,
  endpoint text not null references push_subscriptions(endpoint) on delete cascade,
  found_at timestamptz not null,
  -- A delivery expires after a day and retries wait at least a second.
  -- squawk-ignore prefer-bigint-over-int
  attempts int not null default 0,
  next_attempt_at timestamptz not null,
  sent_at timestamptz,
  primary key (ask_id, login, endpoint),
  foreign key (ask_id, login) references push_waits on delete cascade
);

alter table people add column last_request_at timestamptz;
