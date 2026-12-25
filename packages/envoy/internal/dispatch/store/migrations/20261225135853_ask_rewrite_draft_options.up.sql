-- A nullable column with no default rewrites no row, and the build before writes a draft's body
-- alone, so that build rolls beside this one: its drafts stream with no options.
alter table ask_rewrites
  add column draft_options jsonb;
