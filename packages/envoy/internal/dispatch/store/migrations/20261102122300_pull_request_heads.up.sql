-- replaces: 20261102122300_pull_request_heads.up.sql sha256:a16ce979a9a216ac81cab7772eb77b0adb32a05be557efec3d6ac2d150680318
-- replaces: 20261102122300_pull_request_heads.up.sql sha256:3aad07d1e0634dae8855ffd4f11c90f3c8baee10790ab412645fc9ba91c472ac
-- replaces: 20261102122300_pull_request_heads.up.sql sha256:f80d72cc043ad2d8517ed8d50f992bce2275b5d49b1b3f794dd0ca4333783bde
-- replaces: 20261102122300_pull_request_heads.up.sql sha256:eb446943d114e8e14518343236da25df0825897cfa8b254c9edc302c3eaa2e3d
-- replaces: 20261102122300_pull_request_heads.up.sql sha256:93a3c2cc0d3cc13de7de8af4ee4b4d0e20c08d194e60df3e14c6fcad63017cfd
-- replaces: 20261102122300_pull_request_heads.up.sql sha256:5223eda555b98037553f43f3c05461a782a2570763315bc615755096a25e95de
-- replaces: 20261102122300_pull_request_heads.up.sql sha256:2136de197e0be3ff984ddb7e9ab0ef3aa55e4431cb8345bfc8060c1df5a94cce
-- replaces: 20261102122300_pull_request_heads.up.sql sha256:6a65418809020ac8c90c34cc133934948288ab7817807ec148dcf1050cb7b13d
-- replaces: 20261102122300_pull_request_heads.up.sql sha256:23f044786a350c7ca0d67af2f0c0333ffc15f27c06e25fb59204bd7ec1696daa
-- replaces: 20261102122300_pull_request_heads.up.sql sha256:3126c4210588546c7b5c9f576270498fbb08958f897761d13321b4516d3e0abb
-- replaces: 20261102122300_pull_request_heads.up.sql sha256:83f21ab16576dc6171e698cb056cc17fe9a91815856e213811e2cb0ea1ff19e5
-- replaces: 20261102122300_pull_request_heads.up.sql sha256:915050394be01c6c8e717c6ea994ff6173e515ece5e2c5f66260a6aa133ac999
-- replaces: 20261102122300_pull_request_heads.up.sql sha256:0a7dbf52cb85b56c02623ad50c1bfac0f965342a5175b4700bf0636b4d6ef1cd
create table pull_request_heads (
    repo text not null,
    number integer not null,
    head_sha text not null,
    head_ref text not null default '',
    base_ref text not null default '',
    state text not null check (state in ('open', 'closed', 'merged')),
    issue_key text references issues (key) on delete set null,
    attribution_source text not null default 'none',
    title text not null default '',
    url text not null default '',
    event_at timestamptz,
    checked_at timestamptz,
    primary key (repo, number)
);

-- The results read: is this commit the head of a pull request attributed to this issue?
create index pull_request_heads_issue_head on pull_request_heads (issue_key, head_sha) where issue_key is not null;
-- The reconcile's batch: the open rows read longest ago first.
create index pull_request_heads_open_stale on pull_request_heads (checked_at) where state = 'open';
-- The reconcile's second arm: the merged rows no read has reached that are attributed to
-- nobody, which one read settles. Partial on all three columns, so the arm is an index read of
-- a handful of rows rather than a scan of every merged pull request.
create index pull_request_heads_merged_unread on pull_request_heads (repo, number)
  where state = 'merged' and issue_key is null and checked_at is null;
