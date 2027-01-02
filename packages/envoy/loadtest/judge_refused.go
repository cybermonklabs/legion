package main

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
)

// reportRefusals names each entry of the mix that the server refused although production answers its
// route. The tables of routes start at a share of the load, so a small refused route stands in none.
type reportRefusals struct {
	NotCompared string         `json:"not_compared,omitempty"`
	Entries     []refusedEntry `json:"entries"`
}

type refusedEntry struct {
	Entry             string         `json:"entry"`
	ShareOfPlan       float64        `json:"share_of_plan"`
	Answered          int64          `json:"answered"`
	Codes             map[string]int `json:"codes"`
	RefusedShare      float64        `json:"refused_share"`
	ProductionRefused *float64       `json:"production_refused_share,omitempty"`
	Known             string         `json:"known,omitempty"`
}

// A refused entry is one that the run was refused more often than not, and at least so many times as
// often as production: a route that production refuses as often is no fault of the load.
const (
	refusedMostly         = 0.5
	refusedOverProduction = 2
)

func refusedStatus(status string) bool {
	return strings.HasPrefix(status, "4") || strings.HasPrefix(status, "5")
}

func (r *mixRoute) refusedByServer() *float64 {
	var refused, total float64
	for status, n := range r.Statuses {
		total += n
		if refusedStatus(status) {
			refused += n
		}
	}
	if total == 0 {
		return nil
	}
	return new(refused / total)
}

type codeTally map[string]int

func entryCodes(sum summary) map[string]codeTally {
	out := map[string]codeTally{}
	for name, r := range sum.Requests.Routes {
		if len(r.Codes) > 0 {
			out[name] = r.Codes
		}
	}
	return out
}

func (in judgeInput) refusals() *reportRefusals {
	if len(in.Entries) == 0 {
		return nil
	}
	out := &reportRefusals{NotCompared: in.planUnread(), Entries: []refusedEntry{}}
	if out.NotCompared != "" {
		return out
	}
	var offered int64
	for _, e := range in.Entries {
		offered += e.Offered
	}
	for _, e := range in.Entries {
		codes, refused := map[string]int{}, 0
		for code, n := range in.EntryCodes[e.Entry] {
			if refusedStatus(code) {
				codes[code] = n
				refused += n
			}
		}
		share := float64(refused) / float64(max(1, e.Answered))
		if share <= refusedMostly {
			continue
		}
		var production *float64
		inMix := cmp.Or(e.MovedFrom, e.Method+" "+e.Route)
		if i := slices.IndexFunc(in.Plan.Doc.Routes, func(r mixRoute) bool { return r.Method+" "+r.Route == inMix }); i >= 0 {
			production = in.Plan.Doc.Routes[i].refusedByServer()
		}
		if production != nil && share < refusedOverProduction**production {
			continue
		}
		out.Entries = append(out.Entries, refusedEntry{Entry: e.Entry, ShareOfPlan: float64(e.Offered) / float64(max(1, offered)), Answered: e.Answered,
			Codes: codes, RefusedShare: share, ProductionRefused: production, Known: mixRefusedReads[inMix]})
	}
	slices.SortFunc(out.Entries, func(a, b refusedEntry) int { return strings.Compare(a.Entry, b.Entry) })
	return out
}

func renderRefusalsMarkdown(b *strings.Builder, r *reportRefusals) {
	if r == nil {
		return
	}
	fmt.Fprint(b, "\n## Routes that production answers and this run was refused\n\n")
	if r.NotCompared != "" {
		fmt.Fprintf(b, "The run's refusals are not compared with production's: %s.\n", r.NotCompared)
		return
	}
	rule := fmt.Sprintf("the server answered over %g%% of its requests with 4xx or 5xx, and at least %d times production's share", 100*refusedMostly, refusedOverProduction)
	if len(r.Entries) == 0 {
		fmt.Fprintf(b, "None. A route of the mix would stand here, however small, if %s.\n", rule)
		return
	}
	fmt.Fprintf(b, "Each route of the mix stands here, however small, if %s. The mix keeps production's share by route, so each form of a route has the same one. This reading fails and voids nothing.\n\n", rule)
	fmt.Fprint(b, "| route | share of the plan | answers in the run | refused in the run | refused in production | codes | known reason |\n| --- | --- | --- | --- | --- | --- | --- |\n")
	for _, e := range r.Entries {
		production := "not in the mix file"
		if e.ProductionRefused != nil {
			production = fmt.Sprintf("%.1f%%", 100**e.ProductionRefused)
		}
		codes := make([]string, 0, len(e.Codes))
		for _, code := range sortedKeys(e.Codes) {
			codes = append(codes, fmt.Sprintf("%s: %d", code, e.Codes[code]))
		}
		known := e.Known
		if known == "" {
			known = "none"
		}
		fmt.Fprintf(b, "| %s | %.2f%% | %d | %.1f%% | %s | %s | %s |\n", mdCell(e.Entry), 100*e.ShareOfPlan, e.Answered, 100*e.RefusedShare, production, mdEscape(strings.Join(codes, ", ")), mdEscape(known))
	}
}
