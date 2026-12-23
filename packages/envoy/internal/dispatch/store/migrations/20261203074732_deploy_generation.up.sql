-- 20261203074732_deploy_generation.up.sql
--
-- What a deploy's sender may give of a roll beside its commit, each null where it gave none:
--
--   deploys.generation the roll's number, 1 or more, which the deploy path orders its applies by. A
--                      deploy that names one is keyed by (repo, program, generation): the same
--                      generation again records nothing; a generation below the program's newest,
--                      or a deployed_at before the current deploy's, is refused (DeployNotNewest);
--                      and any other generation records a new deploy whatever its commit
--                      (delivery.RecordDeploy).
--   deploys.image_digest
--                      the deployed image's digest, sha256: and 64 lower-case hexadecimal characters.
--   deploys.config_fingerprint
--                      a fingerprint of the deployed configuration, 1 to 128 characters.
--   deploys_generation one row per (repo, program, generation), for the rows that name one.
--
-- A nullable column with no default writes the catalog alone and rewrites no row, and PostgreSQL
-- reads deploys once to verify each new column's CHECK. The runner applies the file in one
-- transaction, so the ACCESS EXCLUSIVE on deploys that the first ALTER takes lasts until the
-- migration commits, through those reads and the index build, which reads the table too. The
-- table holds one row per deploy and no generation yet. The release before this one names its
-- columns in each insert and reads none of these.
-- replaces: 20261203074732_deploy_generation.up.sql sha256:c0378db7abb0eca4e7fc95253a2c1f98aa6732c7e25762aff047213f18e09d3c
-- replaces: 20261203074732_deploy_generation.up.sql sha256:174694e1635f3e4ee05c0c497bb80858217f658119affb8703796971e41bcda7
--
-- The way back is an image rollback alone. By hand, with no process of this release serving:
--
-- drop index deploys_generation;
-- alter table deploys drop column config_fingerprint, drop column image_digest, drop column generation;
-- delete from schema_migrations where version = 20261203074732;
alter table deploys add column generation bigint check (generation >= 1);
alter table deploys add column image_digest text check (image_digest ~ '^sha256:[0-9a-f]{64}$');
alter table deploys add column config_fingerprint text check (char_length(config_fingerprint) between 1 and 128);
create unique index deploys_generation on deploys (repo, program, generation) where generation is not null;
