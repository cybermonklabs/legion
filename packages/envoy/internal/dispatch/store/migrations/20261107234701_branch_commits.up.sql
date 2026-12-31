-- replaces: 20261107234701_branch_commits.up.sql sha256:b31cfdac0d970572bc105bd70a746955ff474c9b6edee109e4fbb031a598ab6f
-- replaces: 20261107234701_branch_commits.up.sql sha256:544e5f82281b023a0e83a098416fdb9d3792761eb6752868ef1c6a0ee4934440
-- replaces: 20261107234701_branch_commits.up.sql sha256:5358f3b7d63ed3472227290e393d54fdd3992ed60cd6515620686153af4d78b2
-- replaces: 20261107234701_branch_commits.up.sql sha256:bf4d90e688e88295ca9eb38dd7a95895ff8595c43b680c86ef62ad1c0f87b407
-- replaces: 20261107234701_branch_commits.up.sql sha256:31c0a9045a9c5731e8d5dbad8df396cc904365ba329643bacdd45addc9266d2a
create table branch_commits (
    repo text not null,
    branch text not null,
    sha text not null,
    on_branch boolean not null,
    checked_at timestamptz not null default now(),
    primary key (repo, branch, sha)
);
