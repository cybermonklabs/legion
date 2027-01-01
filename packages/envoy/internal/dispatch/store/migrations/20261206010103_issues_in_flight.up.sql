-- pgmigrate:non-transactional
-- replaces: 20261206010103_issues_in_flight.up.sql sha256:6d4769ddc21a16a39ce300de6ec6efad35266fa1343e1be872ae3b3174370775
-- replaces: 20261206010103_issues_in_flight.up.sql sha256:133a92295835feed0add1d0d05c6d378cb8f2837bf2a605bd0c1cc2fcfdd012e
-- Served priorityReadQuery and prioritySummaryQuery for open issues in flight.
create index concurrently if not exists issues_in_flight on issues (key)
    where closed_at is null and status in ('in_progress', 'testing', 'needs_review', 'retro');
