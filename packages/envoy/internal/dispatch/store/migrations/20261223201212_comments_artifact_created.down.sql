-- Run by hand outside a transaction, once no process serves a build that pages document comments in SQL.
drop index concurrently if exists comments_artifact_created;
