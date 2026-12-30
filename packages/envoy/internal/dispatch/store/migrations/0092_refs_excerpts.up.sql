-- replaces: 0092_refs_excerpts.up.sql sha256:d1a3502691fa393dfbed7fe7abc1aafb5c5dad1595650fb4e2f27b2b73e39a2a
-- replaces: 0092_refs_excerpts.up.sql sha256:c4bd62c1312998401527e35bacb2b2687a1ba7a75f0d71a254a37c9d23974553
-- replaces: 0092_refs_excerpts.up.sql sha256:54a447e3de256fb9f8c54da26a4de2db906f08e8262b6f440073a68b7b321db3
-- replaces: 0092_refs_excerpts.up.sql sha256:c888559ce23287847eeccd024867a9a3cfe49e5af057e8568a0a21dedc5254db
alter table refs
  add column excerpt_block_id text,
  add column excerpt_text text,
  add column excerpt_version integer;
create index refs_excerpt_drift on refs (from_id) where from_kind = 'artifact' and excerpt_version is null;
