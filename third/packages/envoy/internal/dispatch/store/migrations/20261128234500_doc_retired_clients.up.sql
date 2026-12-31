-- replaces: 20261128234500_doc_retired_clients.up.sql sha256:a8c6f0ddec469c75871b4e76764d37ed8e7920d62821531f93d29d64c6225816
-- replaces: 20261128234500_doc_retired_clients.up.sql sha256:e473dacd300ac6406015a11750234bb9e9ffac572bb03d7a259a6a9554621adb
-- The way back is an image rollback alone. By hand, with no process of this release serving, the
-- block below also takes the schema back: it loses every document's retired clients, so a browser
-- that held a rebuilt document's replaced history can hand it back again, and its last statement
-- makes the next boot of this release apply this migration again.
--
-- drop table doc_retired_clients;
-- delete from schema_migrations where version = 20261128234500;
create table doc_retired_clients (
    artifact_id uuid not null references artifacts(id) on delete cascade,
    client bigint not null,
    primary key (artifact_id, client)
);
