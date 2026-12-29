-- replaces: 20261206134926_server_process_registrations.up.sql sha256:f69f463a95cb57a6ac824c7ca29d889093f2dd3bef01a1ec0af214f055a06676
-- replaces: 20261206134926_server_process_registrations.up.sql sha256:5afed4ebb520b3c6d16f99a232985711a6d6bddfa9253a49d5d79c0ca2bd5c83
create table if not exists server_process_excerpts_owed_by_document (
  instance uuid primary key
);

create table if not exists server_process_keyword_spec_vectors (
  instance uuid primary key,
  keyword_spec_vectors integer not null
);
