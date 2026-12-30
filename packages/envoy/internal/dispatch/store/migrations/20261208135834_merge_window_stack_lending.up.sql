-- replaces: 20261208135834_merge_window_stack_lending.up.sql sha256:8e150860ddf75fc34b79580a64c3b4723a92c82f02c9029154c96319952997b6
-- replaces: 20261208135834_merge_window_stack_lending.up.sql sha256:8b18a28ec093d999027414118b35a1ee5e88cb87ecb23a2b9ee59c43e3bd5651
create table merge_window_stack_lending (
    repo text not null,
    -- Pull-request numbers already use integer in pull_request_heads.number.
    -- squawk-ignore prefer-bigint-over-int
    lower_pr integer not null,
    lower_issue text not null,
    -- Pull-request numbers already use integer in pull_request_heads.number.
    -- squawk-ignore prefer-bigint-over-int
    lender_pr integer not null,
    lender_issue text not null,
    -- Stack numbers already use integer in pull_request_window_facts.stack_number.
    -- squawk-ignore prefer-bigint-over-int
    stack_number integer not null,
    stack_trunk text not null,
    pass_at timestamptz not null,
    primary key (repo, lower_pr, lender_pr),
    check (lower_pr > 0 and lender_pr > 0 and lower_pr <> lender_pr),
    check (lower_issue <> '' and lender_issue <> '' and lower_issue <> lender_issue),
    check (stack_number > 0 and stack_trunk <> '')
);
create index merge_window_stack_lending_lower_issue on merge_window_stack_lending (lower_issue);
