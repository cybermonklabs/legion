-- A return from closing/private has its own generation. Nullable and with no
-- backfill: a project that never closed has nothing to hand over. The old build
-- remains able to read and write projects during the rolling release.
alter table projects add column public_since timestamptz;
