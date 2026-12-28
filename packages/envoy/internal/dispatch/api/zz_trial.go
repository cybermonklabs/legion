package api

import (
	"context"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

var zzListLateral = strings.Replace(listIssuesQueryAtCut, issueProgressGroupedJoin, issueProgressLateralAtCut, 1)

var zzListGrouped = strings.Replace(listIssuesQueryAtCut, issueProgressGroupedJoin, `left join (
		select c.parent_key, count(*) filter (where c.status = 'done') as children_done, count(*) as children_total
		from `+issueCandidates(asof.IssuesNamingParent(`any(array(select key from subjects))`))+`
		cross join lateral (select c.status, c.parent_key from issues c where c.key = candidate.candidate_key offset 0) c
		where c.parent_key in (select key from subjects)
		group by c.parent_key
	) progress on progress.parent_key = i.key`, 1)

var zzListKeyed = zzSwap(zzSwap(zzListGrouped,
	refs.IssueChainTerm("subjects_chain", "filtered i"), refs.IssueChainTermByKey("subjects_chain", "filtered i", nil)),
	`join issue_components ic on ic.issue_key = c.key`,
	`cross join lateral (select one.mode, one.reason from issue_components one where one.issue_key = c.key offset 0) ic`)

func zzSwap(text, old, with string) string {
	if strings.Count(text, old) != 1 {
		panic("the list's statement holds " + old + " not once")
	}
	return strings.Replace(text, old, with, 1)
}

func zzList() string {
	switch {
	case asof.ZZOn(asof.ZZListKeyed):
		return zzListKeyed
	case asof.ZZOn(asof.ZZList):
		return zzListLateral
	case asof.ZZOn(asof.ZZListGrouped):
		return zzListGrouped
	}
	return listIssuesQueryAtCut
}

func zzFound(atCut bool, clock string) string {
	if !atCut || !asof.ZZOn(asof.ZZAsks|asof.ZZAsksRow) {
		return ""
	}
	return `, found as materialized ` + asof.ZZOpenAskCandidates(clock)
}

func zzFrom(atCut bool) string {
	if !atCut || !asof.ZZOn(asof.ZZAsks|asof.ZZAsksRow) {
		return `asks a`
	}
	return `found cross join lateral (select one.* from asks one where one.id = found.id offset 0) a`
}

func zzCommentCount(ctx context.Context) string {
	if cut, atCut := asof.CutFrom(ctx); atCut && asof.ZZOn(asof.ZZCount) {
		return asof.ZZCommentCount(cut)
	}
	return issueCommentCountStatement
}
