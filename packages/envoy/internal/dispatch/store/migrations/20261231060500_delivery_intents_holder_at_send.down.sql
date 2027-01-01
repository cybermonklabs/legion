-- Run by hand, after no process of the build that writes the columns serves: each of its tries names them.
alter table public.delivery_intents
    drop column holder_at_send,
    drop column holder_epoch_at_send;

delete from public.schema_migrations where version = 20261231060500;
