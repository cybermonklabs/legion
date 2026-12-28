-- The projects of the credential that sent a post, where the post's row does not record them: a row records the
-- project of a credential that is held to one, and no list of any other.
-- The column is null where the credential lists no project, on every later try, and in each row of a build before it.
-- dispatch_reader gets no grant on it: a credential's list is no part of any answer.
set local lock_timeout = '3s';

alter table public.delivery_intents add column writer_projects text[];
