-- The projects of the credential that sent a post, where it names more than one: a post records the
-- one project that its writer was held to, and none for a writer that names several.
-- The column is null for every other credential and in each row of a build before it.
-- dispatch_reader gets no grant on it: a credential's list is no part of any answer.
alter table public.delivery_intents add column writer_projects text[];
