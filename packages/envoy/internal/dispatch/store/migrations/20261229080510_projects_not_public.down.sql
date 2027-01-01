-- Run by hand outside a transaction. Without the index the same look scans public.projects.
drop index concurrently if exists public.projects_not_public;
