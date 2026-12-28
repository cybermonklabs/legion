create table public.spec_query_requirement_sources (
    issue_key text not null,
    requirement_id text not null,
    fact_count bigint not null check (fact_count >= 0),
    primary key (issue_key, requirement_id)
);
create index spec_query_requirement_dependents on public.spec_query_requirement_sources (requirement_id, issue_key);
