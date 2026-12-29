-- replaces: 20261117100008_session_titles.up.sql sha256:cf2ccbf3199420010c1d03379ce05453b04c2f01631ea9be409230a28ad9b24b
-- replaces: 20261117100008_session_titles.up.sql sha256:8d08d9f281b330f108a601fe5ce21182491a8629a9f895a99d19498c610e2b09
-- replaces: 20261117100008_session_titles.up.sql sha256:c3f70a39ab7136b606450944dbf0fe3cab1f0ac1033bf59d009ec1fd4d38d491
create table session_titles (
    session_id text primary key,
    title text not null check (title <> ''),
    titled_at timestamptz not null
);
