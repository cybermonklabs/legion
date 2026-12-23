-- legion_reader reads no GitHub row of a private project's repository, a CI delivery's copy and
-- marker among them, and no GitHub row that names no repository.
--
-- events.github_deliveries' repository is the listener's payload's repo, lower case. A CI
-- delivery's copy on GitHub's lane (notifications.github.<owner>.<repo>.ci.<event>.<token>, with
-- ENVOY_GITHUB_CI_COPIES=on) is GitHub's body whole, which names its repository as
-- repository.full_name, and the marker that stands for a copy too large to store names it as
-- repository, a string; neither has a repo, so the row's repository is ''. events.github_deliveries_public
-- kept a row whose repository is none of events.private_repositories, and '' is none of them, so
-- legion_reader read a private repository's copies whole.
--
-- named_repository is the repository a row names: its repository where that is set, else the
-- payload's repository, the marker's string or the body's repository.full_name, lower case as
-- events.private_repositories lists them; '' where the payload names none (an installation's or an
-- App authorization's event). It is a column whose DEFAULT reads repository and payload, so
-- events.github_deliveries_mv, which names neither, is unchanged, and a row of any listener's
-- release, old or new, gets it at its insert. A part written before this migration computes it at
-- each read from the part's payload until a merge or a mutation writes it (REFERENCE.md gives the
-- statement that writes it); no stored row changes. The sort key stays (repository, fact_key).
--
-- events.github_deliveries_public keeps a row only where named_repository is set and is none of
-- events.private_repositories, so a row that names no repository stays out (fails closed).
--
-- Every statement can run again over what it made: ALTER ... ADD COLUMN IF NOT EXISTS, CREATE OR
-- REPLACE VIEW and a GRANT.
ALTER TABLE events.github_deliveries
    ADD COLUMN IF NOT EXISTS named_repository String DEFAULT multiIf(repository != '', repository,
        JSONType(payload, 'repository') = 'String', lower(JSONExtractString(payload, 'repository')),
        lower(JSONExtractString(payload, 'repository', 'full_name')));

CREATE OR REPLACE VIEW events.github_deliveries_public
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT * FROM events.github_deliveries
WHERE (SELECT count() FROM events.project_visibility WHERE is_snapshot = 1) > 0
    AND named_repository != ''
    AND named_repository NOT IN (SELECT repository FROM events.private_repositories);

GRANT ON CLUSTER events SELECT ON events.github_deliveries_public TO legion_reader, legion_dispatch_reader;
