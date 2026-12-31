//go:build measure

package refs

import (
	"cmp"
	"context"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// LeanSide is one way of LeanSummary.
type LeanSide struct {
	Deliberate, Mentions []model.ReferenceLink
	Total                int
}

// LeanSummary is a prototype of the summary that loads only the rows it answers.
func LeanSummary(ctx context.Context, q store.Queryer, who model.Actor, issueKey string, origins text.Origins, limit int) (sides [2]LeanSide, err error) {
	tagged := taggedQueryer{q}
	outRows, inRows, err := readDirectionRows(ctx, tagged, who, issueKey, LinksOut|LinksIn, newestStatements)
	if err != nil {
		return sides, err
	}
	var lists [2][]admittedLink
	deliberate, outgoing := map[[2]string]bool{}, map[[2]string]bool{}
	for index, rows := range [][]linkRow{outRows, inRows} {
		if lists[index], err = admitLinks(ctx, tagged, who, rows); err != nil {
			return sides, err
		}
		if !access.SeesEveryRow(*who.Viewer) {
			lists[index] = slices.DeleteFunc(lists[index], func(link admittedLink) bool { return link.project == "" })
		}
		for _, link := range lists[index] {
			key := [2]string{link.kind, link.id}
			outgoing[key] = outgoing[key] || index == 0
			deliberate[key] = deliberate[key] || slices.ContainsFunc(link.kinds, func(kind string) bool { return kind != "mentions" })
		}
	}
	newest := func(link admittedLink) (at time.Time) {
		for _, row := range link.rows {
			if row.newest.After(at) {
				at = row.newest
			}
		}
		return at
	}
	for index, links := range lists {
		var set, mentions []admittedLink
		for _, link := range links {
			key := [2]string{link.kind, link.id}
			switch {
			case index == 1 && outgoing[key]:
			case deliberate[key]:
				set = append(set, link)
			default:
				mentions = append(mentions, link)
			}
		}
		slices.SortFunc(mentions, func(left, right admittedLink) int {
			return cmp.Or(newest(right).Compare(newest(left)), strings.Compare(left.kind, right.kind), strings.Compare(left.id, right.id))
		})
		sides[index].Total = len(mentions)
		if sides[index].Deliberate, _, err = loadAdmittedPage(ctx, tagged, who, set, 0, len(set), origins); err != nil {
			return sides, err
		}
		if sides[index].Mentions, _, err = loadAdmittedPage(ctx, tagged, who, mentions, 0, limit, origins); err != nil {
			return sides, err
		}
	}
	return sides, nil
}
