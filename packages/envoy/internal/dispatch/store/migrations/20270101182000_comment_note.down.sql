set local lock_timeout = '500ms';

alter table comments drop column note;
delete from public.schema_migrations where version = 20270101182000;
