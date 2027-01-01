-- pgmigrate:non-transactional
-- replaces: 20261117100010_issues_unowned_p0.up.sql sha256:7a0f22d3271a42b82bd1edd91e9e3339601513a2dcafe210a9bfe3aa5170323a
-- replaces: 20261117100010_issues_unowned_p0.up.sql sha256:6c81979440a253750c01d2032f6de1891ea80bed9e0ae780f409e94235dec896
-- replaces: 20261117100010_issues_unowned_p0.up.sql sha256:b1b7b93059f266b292b07683d5c0ee5ebf83f990f235547802f085af4e630c24
-- replaces: 20261117100010_issues_unowned_p0.up.sql sha256:1006718cc815342ecb5c7613196ac7fa7aacaba3170e29fd57346b5621b3ff10
-- replaces: 20261117100010_issues_unowned_p0.up.sql sha256:86a4b616db7802bf0e4944b9c82e067c8a5fa19fe5b3ee7918fb0155c5fc3310
-- Serves the delivery measures list, CountUnownedP0 and OpenP0Keys over open priority-zero issues.
create index concurrently if not exists issues_open_p0 on issues (project_key)
    where priority = 0 and status <> 'done';
