-- The rollback an operator runs by hand: a person's reply through a process of the build before this
-- release, below a post that is a comment, then reaches only the agents that it names.
drop trigger name_recipient_of_older_reply on events;
drop function name_recipient_of_older_reply();
delete from public.schema_migrations where version = 20261230200106;
