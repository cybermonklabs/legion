-- replaces: 20261121130000_session_owners.up.sql sha256:88f0e441e4f6ce3fdb5a26d2ffe06cedd0c8598b2a0c44808a6824fc7fe90cc8
-- replaces: 20261121130000_session_owners.up.sql sha256:62a4d12c7e70f3eef361bb28d83e08d0485051f4c63fa313ad082f305ab1f274
create table session_owners (
    session_id text not null check (session_id <> ''),
    login text not null check (login <> ''),
    first_at timestamptz not null default now()
);

create index session_owners_pair on session_owners (session_id, login);
