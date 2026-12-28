package api

import (
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
)

var zzListLateral = strings.Replace(listIssuesQueryAtCut, issueProgressGroupedJoin, issueProgressLateralAtCut, 1)

var zzListGrouped = strings.Replace(listIssuesQueryAtCut, issueProgressGroupedJoin, `left join (
		select c.parent_key, count(*) filter (where c.status = 'done') as children_done, count(*) as children_total
		from `+issueCandidates(asof.IssuesNamingParent(`any(array(select key from subjects))`))+`
		cross join lateral (select c.status, c.parent_key from issues c where c.key = candidate.candidate_key offset 0) c
		where c.parent_key in (select key from subjects)
		group by c.parent_key
	) progress on progress.parent_key = i.key`, 1)

func zzList() string {
	switch {
	case asof.ZZOn(asof.ZZList):
		return zzListLateral
	case asof.ZZOn(asof.ZZListGrouped):
		return zzListGrouped
	}
	return listIssuesQueryAtCut
}

func zzOpenAsks(clock string) string {
	if !asof.ZZOn(asof.ZZAsks) {
		return ""
	}
	return ` and a.id in ` + asof.ZZOpenAskCandidates(clock)
}
