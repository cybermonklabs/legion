package store

// MergeGroupsFromTheFront is SQL for a subquery (repo, head_sha, ahead) of the stored merge groups that named gives as rows
// (repo, head_sha), where ahead is how many groups stand in front of each. A group's change passes on to the group that
// stands on its commit, so a statement that locks several groups locks them by ahead first. received_at does not tell that
// order: one read of the queue stores all its groups at one time, and the message of a group can come before that of the one
// in front. The walk ends at the default branch, which passes nothing on, and after 100 groups.
func MergeGroupsFromTheFront(named string) string {
	return `(with recursive t (named, repo, base_sha, ahead) as (
		select g.head_sha, g.repo, g.base_sha, 0 from (select distinct repo, head_sha from ` + named + ` n) n
			join public.merge_window_merge_groups g on g.repo = n.repo and g.head_sha = n.head_sha
		union all
		select t.named, t.repo, front.base_sha, t.ahead + 1 from t
			join public.merge_window_merge_groups front on front.repo = t.repo and front.head_sha = t.base_sha
			where t.ahead < 100 and not ` + onDefaultBranch("t.base_sha") + `
	) select repo, named as head_sha, max(ahead) as ahead from t group by repo, named)`
}
