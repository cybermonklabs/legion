-- replaces: 20261105232931_artifact_decisions_role.up.sql sha256:51a14b71f0ecbca1eea8a5eedc7511c06ac233396cd6943a09c31db1555c7ffb
-- replaces: 20261105232931_artifact_decisions_role.up.sql sha256:bf4bc615f8a957a59f0f3f30114f2a9e95e4da5489128f1cbc02c5e2e0a0526c
-- replaces: 20261105232931_artifact_decisions_role.up.sql sha256:b6b45b268b3f496150a891c8107ed9e20fe12a6f1af4c08d2913eb95cb2525f2
-- replaces: 20261105232931_artifact_decisions_role.up.sql sha256:17e3feae467e8fd7066922a4d9e56b636a777102a667241524e969f896525210
alter table artifacts
    drop constraint artifacts_role_check,
    add constraint artifacts_role_check check (role is null or role in ('verification', 'plan', 'decisions'));
