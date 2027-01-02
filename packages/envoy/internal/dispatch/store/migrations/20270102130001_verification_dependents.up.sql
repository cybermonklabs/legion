-- 20270102130001_verification_dependents.up.sql: the issues whose verification decision reads
-- another issue, or a pull request that another pull request landed through, and the trigger
-- functions that mark them owed.
--
-- The writer decides an issue from its task workflow (workflowstore.ReadTaskWorkflow). That read
-- also reads other issues' facts: each issue it is blocked by, and each issue a task of its newest
-- plan names as its child issue or in a qualified need (ResolveDependencies). Each issue it reaches
-- that way is read the same way again. So a change to one issue's inputs changes the decision of
-- each issue that reaches it, and each of those is owed with it.
--
-- The read also follows each merged pull request it reads to the pull request it landed through,
-- one merge commit at a time (store.PullRequestMergeTargetJoin and its attributed form, which the
-- task pulls, protectedTaskFinalization and the dependency results read). So a change to a head
-- row on that chain changes the decision of each issue that reads a pull request that landed
-- through it, whichever issue owns the row, or none. A mark of the issue that owns a pull request
-- on the chain marks them too.
--
-- Locks. This file makes functions alone and locks no table. The functions read their tables when
-- they run, not here.
--
-- The way back is an image rollback alone: the release before writes none of this. The down file
-- drops it all, after the trigger migrations' down files.

-- verification_pull_owners answers the issues whose task workflow reads the pull request p_number
-- of p_repo as one of its own, in any spelling of the repository name: the issue its head rows name,
-- the issue whose task it is bound to (workflow_task_pull_requests), each issue that links it
-- (issue_external_links, where an issue opened from it keeps it), and each issue with a task run
-- that names it: a launch placed on it, or a report whose result it is, as
-- workflowstore.TaskRunNames reads them. It reads each table by an index.
create function verification_pull_owners(p_repo text, p_number integer) returns setof text language sql stable as $$
  select h.issue_key from pull_request_heads h
  where lower(h.repo) = lower(p_repo) and h.number = p_number and h.issue_key is not null
  union
  select b.issue_key from workflow_task_pull_requests b
  where b.repo = lower(p_repo) and b.number = p_number
  union
  select l.issue_key from issue_external_links l
  where lower(l.url) = 'https://github.com/' || lower(p_repo) || '/pull/' || p_number
  union
  select r.issue_key from workflow_run_reports r
  where lower(r.result_pull_request ->> 'repository') = lower(p_repo) and r.result_pull_request -> 'number' = to_jsonb(p_number)
  union
  select l.issue_key from workflow_run_launches l
  where lower(l.placement ->> 'repository') = lower(p_repo) and l.placement -> 'pull_request' = to_jsonb(p_number)
$$;

-- verification_landed_owners answers the owners (verification_pull_owners) of each merged pull
-- request whose merge-target chain reads the head row p_repo #p_number at p_head_sha on p_base_ref,
-- or a row with its GitHub ids under another repository name, which the chain's test for an
-- unowned terminal reads (workflowstore's taskPullUnownedJoin). The store's joins step from a
-- merged pull request to each row of the same repository and base whose head is its merge commit,
-- at most 8 times, and then ask whether the last pull request merged into another such row. So the
-- walk steps back from the row to the merged pull requests whose merge commit is its head, and
-- from those again, at most 9 times. It answers a superset: each step keeps every pull request that
-- merged into the row, where the store's step picks one row for each.
--
-- Each step is a lateral read of its own (offset 0), so it probes pull_request_heads_merged_into
-- with the row before it, and no plan joins it to a read of every head row.
create function verification_landed_owners(p_repo text, p_number integer, p_head_sha text, p_base_ref text,
  p_repository_id bigint, p_pull_id bigint) returns setof text language sql stable as $$
  select owner.issue_key
  from (
    with recursive landing (repo, number, head_sha, base_ref, depth) as (
      select p_repo, p_number, p_head_sha, p_base_ref, 0
      union
      select s.repo, s.number, s.head_sha, s.base_ref, 0
      from pull_request_heads s
      where s.number = p_number and s.pull_repository_id = p_repository_id and s.pull_request_id = p_pull_id
        and p_pull_id > 0
      union
      select merged.repo, merged.number, merged.head_sha, merged.base_ref, landing.depth + 1
      from landing
      cross join lateral (
        select h.repo, h.number, h.head_sha, h.base_ref
        from pull_request_heads h
        where lower(h.repo) = lower(landing.repo) and h.merge_commit_sha = landing.head_sha and h.merge_commit_sha <> ''
          and h.base_ref = landing.base_ref and h.number <> landing.number and h.state = 'merged'
        offset 0
      ) merged
      where landing.depth < 9
    )
    select distinct landing.repo, landing.number from landing where landing.depth > 0
  ) landed
  cross join lateral verification_pull_owners(landed.repo, landed.number) owner (issue_key)
$$;

-- verification_issue_dependents answers the issues whose decision reads p_issue directly: those
-- blocked by it (issue_links, by issue_links_target), those whose newest plan (as
-- workflowstore.NewestPlan picks it) names it in a task's child_issue or qualified_needs, and the
-- owners of the merged pull requests that landed through a pull request of p_issue
-- (verification_landed_owners). It can answer p_issue itself.
--
-- Each arm reads by an index, whatever the table's size. The plan arm finds the issues whose plans
-- name p_issue by containment on the plan nodes' attributes (workflow_nodes_plan_dependencies), then
-- reads each one's newest plan alone: its part_of tuples, and each tuple's plan node by its key. The
-- merge arm starts from p_issue's pull requests (pull_request_heads_issue_head). The node read is a
-- lateral read that stays a read of its own (offset 0), so it probes its index with the tuple
-- before it, and no plan joins it to a read of every plan node.
--
-- It casts no value that could fail, since a failure would refuse the input write that marks: a
-- plan generation that is not a number, which the store never writes, sorts as 0.
create function verification_issue_dependents(p_issue text) returns setof text language sql stable as $$
  select l.issue_key
  from issue_links l
  where l.target_key = p_issue and l.kind = 'blocked_by'
  union
  select candidate.issue
  from (
    select distinct membership.to_id as issue
    from workflow_nodes named
    join workflow_tuples membership on membership.from_kind = named.kind and membership.from_id = named.id
    where named.kind = 'plan' and membership.to_kind = 'issue' and membership.kind = 'part_of' and membership.asserted
      and (named.attributes @> jsonb_build_object('tasks', jsonb_build_array(jsonb_build_object('child_issue', p_issue)))
        or named.attributes @> jsonb_build_object('tasks', jsonb_build_array(jsonb_build_object(
             'qualified_needs', jsonb_build_array(jsonb_build_object('issue', p_issue))))))
  ) candidate
  cross join lateral (
    select n.attributes
    from workflow_tuples t
    cross join lateral (
      select n.attributes, n.made_at, n.id
      from workflow_nodes n
      where n.kind = t.from_kind and n.id = t.from_id
      offset 0
    ) n
    where t.to_kind = 'issue' and t.to_id = candidate.issue and t.kind = 'part_of' and t.from_kind = 'plan' and t.asserted
    order by coalesce(case when jsonb_typeof(n.attributes -> 'generation') = 'number' then (n.attributes -> 'generation')::numeric end, 0) desc,
      n.made_at desc, n.id collate "C" desc
    limit 1
  ) newest
  where newest.attributes @> jsonb_build_object('tasks', jsonb_build_array(jsonb_build_object('child_issue', p_issue)))
     or newest.attributes @> jsonb_build_object('tasks', jsonb_build_array(jsonb_build_object(
          'qualified_needs', jsonb_build_array(jsonb_build_object('issue', p_issue)))))
  union
  select landed.issue_key
  from pull_request_heads p
  cross join lateral verification_landed_owners(p.repo, p.number, p.head_sha, p.base_ref,
    p.pull_repository_id, p.pull_request_id) landed (issue_key)
  where p.issue_key = p_issue
$$;

-- verification_dependents answers the transitive dependents of p_issues: each issue whose decision
-- reads one of them (verification_issue_dependents), then each issue whose decision reads one of
-- those, until no new issue comes. The walk keeps each issue once, so a cycle of dependencies ends.
-- p_issues themselves are left out.
create function verification_dependents(p_issues text[]) returns setof text language sql stable as $$
  with recursive reached (issue_key) as (
    select seed from unnest(p_issues) seed where seed <> ''
    union
    select dependent.issue_key
    from reached
    cross join lateral verification_issue_dependents(reached.issue_key) dependent (issue_key)
  )
  select reached.issue_key from reached
  except
  select seed from unnest(p_issues) seed
$$;

-- verification_owe_dependents marks owed, in the transaction of a mark, every transitive dependent
-- of the marked issue (verification_dependents), through verification_owe as the input triggers
-- mark. Its own marks fan out no further: the closure is already whole. So it sets
-- dispatch.verification_owing_dependents to on, for this transaction, while it marks, and a call
-- that finds the setting on marks nothing. It runs as its owner, so a caller whose reads a policy
-- limits still marks every dependent, and it is not open to PUBLIC.
create function verification_owe_dependents() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
  if current_setting('dispatch.verification_owing_dependents', true) = 'on' then
    return null;
  end if;
  perform set_config('dispatch.verification_owing_dependents', 'on', true);
  perform verification_owe(dependent) from verification_dependents(array[new.issue_key]) dependent;
  perform set_config('dispatch.verification_owing_dependents', 'off', true);
  return null;
end
$$;
revoke all on function verification_owe_dependents() from public;

-- verification_owe_on_pull_request_merges marks owed, where a head row comes, goes or changes, the
-- owners of each merged pull request whose merge-target chain reads the row before or after
-- (verification_landed_owners). Where the row's merge commit moves, it also marks the row's own
-- owners (verification_pull_owners), whose chain steps from it; the head row's own trigger
-- (verification_owe_on_pull_request_heads) marks them where anything else it reads moves. It runs
-- as its owner, so a writer whose reads a policy limits still marks every owner, and it is not
-- open to PUBLIC.
create function verification_owe_on_pull_request_merges() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
  if tg_op <> 'INSERT' then
    perform verification_owe(owner) from verification_landed_owners(old.repo, old.number, old.head_sha, old.base_ref,
      old.pull_repository_id, old.pull_request_id) owner;
  end if;
  if tg_op <> 'DELETE' then
    perform verification_owe(owner) from verification_landed_owners(new.repo, new.number, new.head_sha, new.base_ref,
      new.pull_repository_id, new.pull_request_id) owner;
  end if;
  if tg_op = 'UPDATE' and old.merge_commit_sha is distinct from new.merge_commit_sha then
    perform verification_owe(owner) from verification_pull_owners(old.repo, old.number) owner;
    perform verification_owe(owner) from verification_pull_owners(new.repo, new.number) owner;
  end if;
  return null;
end
$$;
revoke all on function verification_owe_on_pull_request_merges() from public;
