-- Retain a merge or deploy envelope whose timeline facts intake could not store.
create table delivery_owed_envelopes (
  delivery_guid text primary key check (delivery_guid <> ''),
  subject text not null,
  payload jsonb not null,
  owed_since timestamptz not null default now(),
  next_attempt_at timestamptz not null default now(),
  last_error text
);

-- The newly created table is empty and cannot yet be read by a server.
-- squawk-ignore require-concurrent-index-creation
create index delivery_owed_envelopes_oldest on delivery_owed_envelopes (owed_since, delivery_guid);
