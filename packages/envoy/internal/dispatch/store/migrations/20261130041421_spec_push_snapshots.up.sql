-- 20261130041421_spec_push_snapshots.up.sql
--
-- The spec files of each spec source at each push, and the commit each pushed commit is compared
-- from (C1 of the work-units plan, R2: "Dispatch compares the files at each push of a change").
-- internal/dispatch/specpush writes them and reads the comparison of a commit's files with the
-- approved spec from them at each read, so a later approval changes the answer and no stored
-- answer goes stale.
--
--   spec_blobs      the content of each spec file a snapshot names, once per repository and blob
--                   id, so a push that changes no spec file reads no blob from GitHub again.
--   spec_snapshots  the spec files of a repository at one commit: the directory's tree id ('' when
--                   the commit holds no .dispatch/spec, which is a read of an empty tree and not a
--                   missing read) and each file name with its blob id. A commit Dispatch never read
--                   has no row, and a read of its comparison is an error, never the empty tree.
--   spec_pushes     each commit pushed to a spec source of a project, any branch: the branch it was
--                   first pushed to, the source's branch, and the merge base of the two, whose files
--                   the comparison reads as the change's base. A push of the source's own branch is
--                   its own base. The first push of a commit sets its row.
--
-- New tables: nothing existing is read, locked or rewritten, and the release before this one
-- neither reads nor writes them, so they roll beside this one. The census answers 0.
create table spec_blobs (
  repo text not null,
  blob_sha text not null,
  content bytea not null,
  primary key (repo, blob_sha)
);

create table spec_snapshots (
  repo text not null,
  commit_sha text not null,
  tree_sha text not null,
  files jsonb not null,
  read_at timestamptz not null default now(),
  primary key (repo, commit_sha)
);

create table spec_pushes (
  project_key text not null references projects (key) on delete cascade,
  repo text not null,
  commit_sha text not null,
  branch text not null,
  source_branch text not null,
  base_sha text not null,
  pushed_at timestamptz not null default now(),
  primary key (project_key, repo, commit_sha)
);
