-- replaces: 20261102110000_artifact_document_roles.up.sql sha256:06a3953573459043a9f1fb1415135d982efa5dad9f5de36c6a195e706222bf19
-- replaces: 20261102110000_artifact_document_roles.up.sql sha256:c1baf6dd0b73518908dcb2ea3e1c75266785ddd26f4cfdfd2f6c7d40071beeec
-- replaces: 20261102110000_artifact_document_roles.up.sql sha256:e115a323a6bb24d737ca4996fe74e79c13c54b644b792c31996b12111dff2ae0
-- replaces: 20261102110000_artifact_document_roles.up.sql sha256:b5a52d598ebf3d4ce72c8f515f8d1fbda1226deee235d220b4426b71f4f72564
-- replaces: 20261102110000_artifact_document_roles.up.sql sha256:3aff970e84f5d410c00ebcf63a8c234778b8fc82d5e41631f103fcd755fb9699
alter table artifacts
    add column role text,
    add constraint artifacts_role_check check (role is null or role in ('verification', 'plan')),
    add constraint artifacts_role_is_an_issue_document check (role is null or (kind = 'doc' and issue_key is not null));

update artifacts
set role = case slug when 'verification-md' then 'verification' else 'plan' end
where kind = 'doc' and issue_key is not null and slug in ('verification-md', 'plan-md');

create unique index artifacts_issue_role on artifacts (issue_key, role) where role is not null;
