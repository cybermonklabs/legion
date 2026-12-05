-- 20261117002045 creates artifact_retirements with two retirement times, an update mark and a
-- version mark.
-- The table does not exist when the census is taken. This migration refuses no existing row
-- and rewrites no value any reader had before it, so the count is 0.
select 0
