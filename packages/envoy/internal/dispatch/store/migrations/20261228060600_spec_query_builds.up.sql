create table server_build_spec_query_heads (
  commit text primary key check (commit <> '')
);
