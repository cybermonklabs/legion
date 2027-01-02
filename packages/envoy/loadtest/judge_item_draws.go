package main

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
)

const itemDrawRows = 20

func renderItemDrawsMarkdown(b *strings.Builder, draws []routeItemDraw) {
	if len(draws) == 0 {
		return
	}
	var routes []routeItemDraw
	kinds := map[string][]routeItemDraw{}
	var requests, standIns int64
	for _, d := range draws {
		if name := mixEntryName(d.Method, d.Route, ""); d.Kind != "" {
			kinds[name] = append(kinds[name], d)
			continue
		}
		requests, standIns = requests+d.Requests, standIns+d.StandInRequests
		if d.StandInRequests > 0 || d.FellBack != "" {
			routes = append(routes, d)
		}
	}
	fmt.Fprint(b, "\n## Stand-ins for the hour's items\n\n")
	fmt.Fprintf(b, "The replay draws each request's item from the items of production's hour. The copy does not hold them all, and another item stands in for one that it lacks. "+
		"By the hour's own counts, %s of the %d requests of these routes go to a stand-in.\n", itemShare(standIns, requests), requests)
	if len(routes) == 0 {
		return
	}
	slices.SortStableFunc(routes, func(a, b routeItemDraw) int {
		return cmp.Compare(max(b.StandInRequests, backRequests(b)), max(a.StandInRequests, backRequests(a)))
	})
	fmt.Fprint(b, "\n| route | items | stand-ins | requests in the hour | to a stand-in | share | note |\n| --- | --- | --- | --- | --- | --- | --- |\n")
	row := func(d routeItemDraw) {
		name, note := mixEntryName(d.Method, d.Route, ""), d.FellBack
		if d.Kind != "" {
			name += ", " + d.Kind
		}
		if d.ItemsOf != "" {
			note = joinReasons("draws what its query names from the items of "+d.ItemsOf, note)
		}
		fmt.Fprintf(b, "| %s | %d | %d | %d | %d | %s | %s |\n", mdCell(name), d.Items, d.StandInItems, d.Requests, d.StandInRequests, itemShare(d.StandInRequests, d.Requests), mdEscape(note))
	}
	for _, d := range routes[:min(itemDrawRows, len(routes))] {
		row(d)
		for _, kind := range kinds[mixEntryName(d.Method, d.Route, "")] {
			row(kind)
		}
	}
	if more := len(routes) - itemDrawRows; more > 0 {
		fmt.Fprintf(b, "\n%s more with a stand-in or a note, each with fewer requests to it, in report.json `run.item_draws`.\n", plural(more, "route"))
	}
}

func backRequests(d routeItemDraw) int64 {
	if d.FellBack == "" {
		return 0
	}
	return d.Requests
}

func itemShare(n, of int64) string {
	if of == 0 {
		return "—"
	}
	return fmt.Sprintf("%.1f%%", 100*float64(n)/float64(of))
}
