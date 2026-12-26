-- Drops issue_unmet_blockers. Only the release that ships with it calls it, so roll the image back
-- past that release first.
drop function if exists public.issue_unmet_blockers(jsonb);
