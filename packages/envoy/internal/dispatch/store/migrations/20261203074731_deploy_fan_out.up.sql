-- replaces: 20261203074731_deploy_fan_out.up.sql sha256:e640b91bb81c14d5b9577045c3ea504a69f62b0c3eb4c2b8dc80d25d53d7185d
-- replaces: 20261203074731_deploy_fan_out.up.sql sha256:4a706c0cbca1870874e841c9e6a7b975f03ab97c1e4337af85700458c9795e4c
-- The way back is an image rollback alone. By hand, with no process of this release serving:
--
-- drop index deploys_fan_out;
-- alter table deploys drop column fan_out_cursor, drop column fanned_out_at;
-- delete from schema_migrations where version = 20261203074731;
alter table deploys add column fanned_out_at timestamptz default now();
alter table deploys add column fan_out_cursor text;
create index deploys_fan_out on deploys (id) where fanned_out_at is null;
