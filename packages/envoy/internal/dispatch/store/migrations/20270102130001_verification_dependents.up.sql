-- 20270102130001_verification_dependents.up.sql: the issues whose verification decision reads
-- another issue, and the trigger function that marks them owed with it.
--
-- The writer decides an issue from its task workflow (workflowstore.ReadTaskWorkflow). That read
-- also reads other issues' facts: each issue it is blocked by, each issue a task of its newest plan
-- names as its child issue or in a qualified need (ResolveDependencies), and, through a merged pull
-- request that landed through other pull requests (store.PullRequestMergeTargetJoin and its
-- attributed form, which protectedTaskFinalization and the task pulls read), the issues that own
-- those pull requests. Each issue it reaches that way is read the same way again. So a change to
-- one issue's inputs changes the decision of each issue that reaches it, and each of those is owed
-- with it.
--
-- Locks. This file makes functions alone and locks no table. The functions read their tables when
-- they run, not here.
--
-- The way back is an image rollback alone: the release before writes none of this. The down file
-- drops it all, after the trigger migration's down file.

-- verification_issue_dependents answers the issues whose decision reads p_issue directly: those
-- blocked by it (issue_links, by issue_links_target), those whose newest plan (as
-- workflowstore.NewestPlan picks it) names it in a task's child_issue or qualified_needs, and the
-- owners of the merged pull requests whose merge-target chain, at most 8 steps as the store's joins
-- walk it, reaches a pull request of p_issue. It can answer p_issue itself.
--
-- Each arm reads by an index, whatever the table's size. The plan arm finds the issues whose plans
-- name p_issue by containment on the plan nodes' attributes (workflow_nodes_plan_dependencies), then
-- reads each one's newest plan alone: its part_of tuples, and each tuple's plan node by its key. The
-- merge arm starts from p_issue's pull requests (pull_request_heads_issue_head) and steps back to
-- the ones that merged into them by pull_request_heads_merged_into. The node read and the merge
-- step are lateral reads that stay reads of their own (offset 0), so each probes its index with the
-- row before it, and no plan joins them to a read of every plan node or head row.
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
    select n.attributes, n.made_at, n.id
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
  from (
    with recursive landing (repo, number, head_sha, base_ref, issue_key, depth) as (
      select p.repo, p.number, p.head_sha, p.base_ref, p.issue_key, 0
      from pull_request_heads p
      where p.issue_key = p_issue
      union
      select merged.repo, merged.number, merged.head_sha, merged.base_ref, merged.issue_key, landing.depth + 1
      from landing
      cross join lateral (
        select h.repo, h.number, h.head_sha, h.base_ref, h.issue_key
        from pull_request_heads h
        where lower(h.repo) = lower(landing.repo) and h.merge_commit_sha = landing.head_sha and h.merge_commit_sha <> ''
          and h.base_ref = landing.base_ref and h.number <> landing.number and h.state = 'merged'
        offset 0
      ) merged
      where landing.depth < 8
    )
    select landing.issue_key from landing where landing.depth > 0 and landing.issue_key is not null
  ) landed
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
