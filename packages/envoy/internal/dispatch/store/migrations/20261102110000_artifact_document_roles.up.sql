-- 20261102110000_artifact_document_roles.up.sql
-- replaces: 20261102110000_artifact_document_roles.up.sql sha256:06a3953573459043a9f1fb1415135d982efa5dad9f5de36c6a195e706222bf19
--
-- The role an issue's document plays, beside is_primary, which keeps naming the spec. A document
-- an issue holds under one of two reserved names is the issue's Verification document or its
-- Plan, and the tabs that show each find it by this column, or, for an issue's unretired document
-- that a rolling deploy left with no role, by its reserved slug (api's documentPlays,
-- inboxsql.DocumentRolePredicate):
--   role  'verification' for the document created as verification.md, 'plan' for the one created
--         as plan.md, null for every other document this release writes (20261105232931 later
--         admitted 'decisions', which a later release wrote on an issue's decisions document).
--         The upload route sets it from the slug the
--         name gives when it creates the row (api/artifacts.go), and a later upload sets it from
--         the row's slug where the row holds none; it never replaces a role a row holds, as
--         is_primary never changes: a second upload of the same name is that document's next
--         version, under the row this one already made. A retirement clears it
--         (docs.RetireDocument).
-- Its two checks hold the column to what that writer can produce: one of the two roles, and only
-- on a markdown document of an issue (a project document and a conversation's file have no
-- issue to play a role for). The partial unique index holds an issue to one document per role.
-- Both are sound on every stored row, which starts null, and on the backfill below:
-- artifacts_ref_key_key (0009) makes <issue key>/<slug> unique, so an issue holds at most one
-- verification-md and at most one plan-md document.
--
-- The backfill gives the role to the issue documents already stored under those slugs, so the
-- Plan tab works on every issue that already has a plan rather than only on plans written after
-- this deploy. It reads the slug, not the name, because the slug is what the upload route holds
-- unique within an issue and what it derives the role from.
--
-- The column is nullable with no default: the release before this one neither reads nor writes it
-- and goes on writing documents with no role, which this schema admits, so it rolls beside this
-- one (`internal/dispatch/store/README.md`). The add takes artifacts' ACCESS EXCLUSIVE lock and
-- checks its two constraints against every stored row under it. It holds that lock until the
-- transaction commits, so the backfill and the unique index build run under it too.
-- replaces: 20261102110000_artifact_document_roles.up.sql sha256:c1baf6dd0b73518908dcb2ea3e1c75266785ddd26f4cfdfd2f6c7d40071beeec
-- replaces: 20261102110000_artifact_document_roles.up.sql sha256:e115a323a6bb24d737ca4996fe74e79c13c54b644b792c31996b12111dff2ae0
-- replaces: 20261102110000_artifact_document_roles.up.sql sha256:b5a52d598ebf3d4ce72c8f515f8d1fbda1226deee235d220b4426b71f4f72564
-- replaces: 20261102110000_artifact_document_roles.up.sql sha256:3aff970e84f5d410c00ebcf63a8c234778b8fc82d5e41631f103fcd755fb9699
--
-- `artifacts_issue_role` is the partial unique index. A later Markdown upload can also turn an
-- older file or image at a
-- reserved slug into a role-bearing document. Adding the column does not rewrite the table; the
-- backfill updates only matching documents, and no existing row is refused.
alter table artifacts
    add column role text,
    add constraint artifacts_role_check check (role is null or role in ('verification', 'plan')),
    add constraint artifacts_role_is_an_issue_document check (role is null or (kind = 'doc' and issue_key is not null));

update artifacts
set role = case slug when 'verification-md' then 'verification' else 'plan' end
where kind = 'doc' and issue_key is not null and slug in ('verification-md', 'plan-md');

create unique index artifacts_issue_role on artifacts (issue_key, role) where role is not null;
