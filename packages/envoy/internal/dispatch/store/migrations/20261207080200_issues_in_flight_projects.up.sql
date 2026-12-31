-- pgmigrate:non-transactional
-- replaces: 20261207080200_issues_in_flight_projects.up.sql sha256:b388925b248acabce626acda701a5e6362de2d37c42b62f40cb7ac5aee7d2aca
-- replaces: 20261207080200_issues_in_flight_projects.up.sql sha256:d305dd5a8e41f762aab3a998d52d495fcc10cb8630482e74239132607b389bf1
-- replaces: 20261207080200_issues_in_flight_projects.up.sql sha256:e56eee22a04f0988b460c6b99d9dc8036b7eb827133590729f2efc46a18eab18
-- Serves the priorities read and summary over open issues in flight, including the project filter.
create index concurrently if not exists issues_in_flight_projects on issues (key) include (project_key)
    where closed_at is null and status in ('in_progress', 'testing', 'needs_review', 'retro');
