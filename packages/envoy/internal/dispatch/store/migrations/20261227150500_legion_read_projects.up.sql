-- The projects of the issues that a batch of state events is about. The Legion views give a reader the time of a batch
-- only where they see each of these projects.
-- The column is null for a whole read, for a batch with an issue whose project cannot be read, and in each row of a
-- build before it.
-- dispatch_reader gets no grant on it: no operator query reads it.
set local lock_timeout = '3s';

alter table public.legion_reads add column projects text[];
