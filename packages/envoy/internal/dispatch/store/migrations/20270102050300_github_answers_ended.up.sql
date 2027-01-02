-- Every stored answer of GitHub about who may read a repository ends, and the stored lines go.
--
-- A build before the one that reads a repository's visibility and its lines as one answer could store a late "public" after a
-- newer "private", and lines of one repository under the id of another that took its name. Such a row looks like a right one.
-- The raised number makes every stored visibility and every proof of access invalid, the notification makes each server drop
-- its copies in memory, and the next reader of a file asks GitHub again.
--
-- Publish locks a repository's number before it touches the files, so the numbers come first here too. Each statement waits
-- for a lock for at most the lock_timeout below; the runner tries the migration again after a refusal.
set local lock_timeout = '500ms';

update public.github_repository_generations set generation = generation + 1;
select pg_notify('dispatch_github_authority', '');
delete from public.github_snippet_files;
delete from public.github_snippet_refs;
