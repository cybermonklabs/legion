-- replaces: 20261203074732_deploy_generation.up.sql sha256:c0378db7abb0eca4e7fc95253a2c1f98aa6732c7e25762aff047213f18e09d3c
-- replaces: 20261203074732_deploy_generation.up.sql sha256:174694e1635f3e4ee05c0c497bb80858217f658119affb8703796971e41bcda7
-- The way back is an image rollback alone. By hand, with no process of this release serving:
--
-- drop index deploys_generation;
-- alter table deploys drop column config_fingerprint, drop column image_digest, drop column generation;
-- delete from schema_migrations where version = 20261203074732;
alter table deploys add column generation bigint check (generation >= 1);
alter table deploys add column image_digest text check (image_digest ~ '^sha256:[0-9a-f]{64}$');
alter table deploys add column config_fingerprint text check (char_length(config_fingerprint) between 1 and 128);
create unique index deploys_generation on deploys (repo, program, generation) where generation is not null;
