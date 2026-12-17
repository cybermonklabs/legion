-- Nullable columns with no default rewrite no row, and the build before inserts into both tables
-- without naming them, so that build rolls beside this one.
alter table ask_rewrites
  add column first_text_at timestamptz,
  add column refined_at timestamptz,
  add column applied_edited_at text,
  add column refined_edited_at text;

alter table definitions
  add column started_at timestamptz,
  add column finished_at timestamptz;
