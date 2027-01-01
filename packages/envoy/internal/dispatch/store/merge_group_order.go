package store

// MergeGroupsFromTheFront is SQL for a subquery (repo, head_sha, place) of the stored merge groups that named gives as rows
// (repo, head_sha), and of every group in front of them. A statement that locks several groups locks all of these, by place.
//
// A group's change passes on to the groups that stand on its commit, so a writer goes from the front to the back, and
// received_at does not tell that order: one read of the queue stores all its groups at one time, and the message of a group
// can come before that of the one in front. After a failure the queue forms again on another base, and one pull request has a
// group in the old branch and one in the new. A writer takes both, the older first, and then goes down each branch. So place
// is the times from the front to the group, which puts a whole branch before a younger one. The groups in front are locked
// too, because the first of them is where such a writer and the statement meet: whoever comes second waits there and holds
// no group behind it.
//
// The walk ends at the default branch, which passes nothing on, and after 100 groups.
//
// The offset 0 keeps PostgreSQL from turning the first read into a plain join, for which it can choose to read the stored
// groups again for every named one: with 100 named groups that took seconds.
func MergeGroupsFromTheFront(named string) string {
	return `(with recursive t (named, repo, head_sha, base_sha, received_at, ahead) as (
		select g.head_sha, g.repo, g.head_sha, g.base_sha, g.received_at, 0 from (select distinct repo, head_sha from ` + named + ` n) n
			cross join lateral (select g.* from public.merge_window_merge_groups g
				where g.repo = n.repo and g.head_sha = n.head_sha offset 0) g
		union all
		select t.named, t.repo, front.head_sha, front.base_sha, front.received_at, t.ahead + 1 from t
			join public.merge_window_merge_groups front on front.repo = t.repo and front.head_sha = t.base_sha
			where t.ahead < 100 and not ` + onDefaultBranch("t.base_sha") + `
	) select distinct on (repo, head_sha) repo, head_sha, array_agg(received_at) over (partition by repo, named order by ahead desc) as place
		from t order by repo, head_sha)`
}
