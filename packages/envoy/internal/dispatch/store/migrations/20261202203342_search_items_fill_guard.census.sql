-- 20261202203342 refuses a database whose search items fill is not done, with a line that names
-- search_items_fill and the way out. This census answers 1 for such a database and 0 for one whose
-- fill is done, so the pre-deploy census stops the deploy before a pod is replaced. It counts no
-- row the migration rewrites: the migration writes nothing.
--
-- search_items_fill is 20261201082431_search_items's, which ships in an earlier release. A
-- database that has not applied 20261201082431 has no such table, and the census refuses it for
-- that: such a deployment deploys the release that holds 20261201082431, and lets its fill finish,
-- before this one.
select count(*) from search_items_fill where not done;
