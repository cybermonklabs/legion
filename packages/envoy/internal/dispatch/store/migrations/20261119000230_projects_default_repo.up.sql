-- replaces: 20261119000230_projects_default_repo.up.sql sha256:9e4f0178e37c786bebf43196ad4ccf9889eab0cbd5ab4833f0175e014f9ea5ef
-- replaces: 20261119000230_projects_default_repo.up.sql sha256:a980e008d6197d2d90b2bee1573ed4978ec1011c52f5e13c0de0a669bddd204e
-- replaces: 20261119000230_projects_default_repo.up.sql sha256:ccad4afc07bcb40c3f174fa1b39c82807f07d6bd3ecd85c10a4cd94643dbd9d5
-- replaces: 20261119000230_projects_default_repo.up.sql sha256:7a4b30f87f2ec03341d5a2ac12cce64463575b60ad3f7b5fdb2192337fa36ba4
-- replaces: 20261119000230_projects_default_repo.up.sql sha256:29705fa835131168b93caa45d3053fcfd8c82a26d5e3f90c65a05445ce08a786
-- replaces: 20261119000230_projects_default_repo.up.sql sha256:34abec6f2684932423b4660c7d7b7e72f00dd5e325fc3a17178284bb0be1582e
alter table projects add column default_repo text
  check (default_repo <> '' and default_repo = lower(default_repo));

update projects p
set default_repo = r.repo
from repo_projects r
where r.project = p.key and r.is_default;
