-- pgmigrate:non-transactional
-- One row of pull_request_heads for each pull request, whatever the spelling of its repository.
--
-- GitHub compares a repository's name without its case, and the primary key (repo, number) does not:
-- a write under `acme/widgets` could store a second row of a pull request stored as `Acme/Widgets`.
-- Each insert into the table names this index as its conflict target, so a write in another spelling
-- lands on the row that stands, and that row keeps its spelling. The index also serves each read of
-- one pull request by lower(repo) and number.
--
-- The release before this one inserts with the conflict target (repo, number). It reads the stored
-- spelling first, under the lock that every head write takes on lower(repo) and number
-- (refs.PullRequestHeadLock), so its writes give this index no second key while the two releases run
-- side by side.
--
-- The build fails with SQLSTATE 23505 where two rows differ in the case of their repository alone,
-- and names their key. Delete the row that is not current, and run the migration again: the runner
-- drops the INVALID index that the failed build leaves, and builds the index again. The build is
-- concurrent, so no read or write of a head waits for it.
create unique index concurrently if not exists pull_request_heads_one_row
    on pull_request_heads (lower(repo), number);
