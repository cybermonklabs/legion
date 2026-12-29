-- pgmigrate:non-transactional
-- replaces: 20261127112234_issues_done_p0.up.sql sha256:c2d45be4e9a28b398be316027db9ea217962c760ab02158f1da94d2980b9ccaf
-- replaces: 20261127112234_issues_done_p0.up.sql sha256:7ad2f668bc03d25fd97b701c3b2d885b8b38f837e17669fc350b40ab3839cc93
-- replaces: 20261127112234_issues_done_p0.up.sql sha256:c2c376a7011103ab3a7298343aa46f1a5477047c5d56a7a4b8adf20887e7ba75
-- Serves delivery.ListUnownedP0, CountUnownedP0 and OpenP0Keys when they descend from done priority-zero parents.
create index concurrently if not exists issues_done_p0 on issues (key)
    where priority = 0 and status = 'done';
