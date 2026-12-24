create table work_pr_contributors (
    repo text not null,
    number bigint not null,
    issue_key text not null,
    source_issue text not null,
    task_id text not null,
    primary key (repo, number, issue_key, source_issue, task_id),
    foreign key (repo, number, issue_key) references work_pr_bindings(repo, number, issue_key) on delete cascade,
    foreign key (source_issue, task_id) references work_tasks(issue_key, task_id) on delete cascade
);

create index work_pr_contributors_source on work_pr_contributors (source_issue, task_id);

create view work_pr_implementation_tasks as
    select repo, number, issue_key, issue_key as source_issue, task_id from work_pr_bindings
    union all
    select repo, number, issue_key, source_issue, task_id from work_pr_contributors;

alter table work_report_evidence
    add column gate_only boolean not null default false,
    add column standing_head text;

alter table work_delivery_sets add column delivery_check text;

create table independent_pass (
    issue_key text not null references issues(key) on delete cascade,
    task_id text not null,
    repo text not null,
    number bigint not null,
    head text not null,
    state text not null check (state in ('holds', 'failed', 'unknown')),
    reason text not null,
    revision bigint not null,
    primary key (issue_key, repo, number, task_id, head)
);

create function check_states_owe_pr_contributor_sources() returns trigger language plpgsql as $$
begin
    perform check_states_owe(issue_key)
    from (
        select t.source_issue as issue_key from work_pr_implementation_tasks t
        where t.repo=lower(new.repo) and t.number=new.number and t.source_issue<>t.issue_key
        union
        select r.issue_key from work_pr_implementation_tasks t
        join work_session_requests r on r.owning_issue=t.source_issue and r.task_id=t.task_id
        where t.repo=lower(new.repo) and t.number=new.number and r.issue_key<>t.issue_key
    ) sources;
    return null;
end $$;

create trigger check_states_owe_pr_contributor_head
    after update on pull_request_heads for each row
    when ((old.head_sha,old.state,old.base_ref) is distinct from (new.head_sha,new.state,new.base_ref))
    execute function check_states_owe_pr_contributor_sources();
