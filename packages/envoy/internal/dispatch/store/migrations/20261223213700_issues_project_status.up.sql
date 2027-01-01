-- pgmigrate:non-transactional
-- issues_project_status on issues (project_key, status) serves the count pass of a filtered
-- document or comment search that names a status (store.searchFilteredPassIndexes): the pass reads
-- the searched projects' issues in that status through it, then their items on search_items by
-- issue. Without it the pass reads every issue of each searched project to test its status. The
-- pass reads whether the index is valid, ready and live in its own statement
-- (store.FilteredPassIndexesCurrentSQL), and proves no count until it is.
--
-- project_key and status are already columns of other indexes of issues (issues_project_rank, and
-- the predicates of issues_open_p0 and issues_in_flight_projects), so no update Postgres writes as
-- a heap-only tuple stops being one; each other update of an issue writes one entry more.
--
-- It is built concurrently, outside the runner's transaction, as an index on an existing table is
-- (internal/dispatch/store/README.md): issues is the table every issue write, claim, route and
-- status change writes, and the build takes SHARE UPDATE EXCLUSIVE, which none of them waits on. A
-- build that fails leaves an INVALID index of this name, which the runner drops and builds again at
-- the next attempt.
create index concurrently if not exists issues_project_status
    on issues (project_key, status);
