-- Nullable columns with no default rewrite no row, and the build before inserts into the table
-- without naming them, so that build rolls beside this one. A row that build writes has no
-- heartbeat, and a run of it is read by its age, as that build reads it.
alter table ask_rewrites
  add column draft text,
  add column heartbeat_at timestamptz;
