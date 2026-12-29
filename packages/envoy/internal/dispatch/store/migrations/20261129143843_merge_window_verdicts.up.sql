-- replaces: 20261129143843_merge_window_verdicts.up.sql sha256:d8213ceb2b170b3a9a9d292b59830d2e691451c8f87048d55e915fb0c68030ae
-- replaces: 20261129143843_merge_window_verdicts.up.sql sha256:d52a348b2649f9bdc2257658a47d291d24ba79b0c9f92b1e0b4744424079b2c3
-- replaces: 20261129143843_merge_window_verdicts.up.sql sha256:655fe93262914976fc5d491708c1f602193b4bfa73f9cf2e51783e63b3119296
create table merge_window_verdicts (
    repo text not null,
    head_sha text not null,
    check_run_id bigint not null,
    conclusion text not null check (conclusion in ('success', 'failure')),
    title text not null,
    summary_sha256 text not null,
    posted_at timestamptz not null,
    primary key (repo, head_sha)
);
