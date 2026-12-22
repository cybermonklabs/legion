// A page builder that ranks and counts a meaning statement's rows from kinds, past the comment
// kind's meaning list, which TestEveryRankedReadsTheCommentList must find.

package fixture

func meaningPageOverKinds(legs string) string {
	return `ranked as (
  select *, row_number() over (partition by kind, list order by r desc) as pos
    from kinds
),
` + legs + `totals as (
  select (select count(*) from (select distinct kind, id from kinds) u) as total
),
`
}
