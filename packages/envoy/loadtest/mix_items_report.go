package main

import (
	"fmt"
	"math"
)

const mixNoItemHeld = "the copy holds none of its items"

// routeItemDraw is how a route of the items file is drawn: the file's own items and requests, and how many
// of them go to an item that stands in for one that the copy does not hold. A row with Kind is of a kind
// of the write whose targets are a pool of their own, beside the route's own row. A row with ItemsOf is
// of a read that names an issue in its query, which it draws from that other route's items.
type routeItemDraw struct {
	Method          string `json:"method"`
	Route           string `json:"route"`
	Kind            string `json:"kind,omitempty"`
	ItemsOf         string `json:"items_of,omitempty"`
	Items           int    `json:"items"`
	StandInItems    int    `json:"stand_in_items"`
	Requests        int64  `json:"requests"`
	StandInRequests int64  `json:"stand_in_requests"`
	FellBack        string `json:"fell_back,omitempty"`
}

type mixItemsSource struct {
	Name     string `json:"name"`
	SHA256   string `json:"sha256"`
	Hour     string `json:"hour"`
	Items    int    `json:"items"`
	Requests int64  `json:"requests"`
}

func (r *mixItemsRoute) itemDraw(kind string, d *mixItemDraw, why string) routeItemDraw {
	row := routeItemDraw{Method: r.Method, Route: r.Route, Kind: kind, Items: len(r.Items), Requests: r.Requests}
	if d == nil {
		row.FellBack = why
		return row
	}
	row.StandInItems, row.StandInRequests = d.standIns()
	return row
}

func (s *mixSetup) itemDrawRow(e *mixEntry) routeItemDraw {
	for _, key := range []mixKey{{e.source.Method, e.source.Route}, {e.Method, e.Route}} {
		if r := s.opt.items.routes[key]; r != nil {
			return routeItemDraw{Method: r.Method, Route: r.Route, Requests: r.Requests}
		}
	}
	return routeItemDraw{Method: e.Method, Route: e.Route}
}

func (s *mixSetup) queryItemDraw(e *mixEntry) routeItemDraw {
	row := s.itemDrawRow(e)
	row.ItemsOf = mixIssueItems.method + " " + mixIssueItems.route
	switch issues := s.opt.items.routes[mixIssueItems]; {
	case s.issueItems != nil:
		standIns, requests := s.issueItems.standIns()
		row.Items, row.StandInItems = len(issues.Items), standIns
		row.StandInRequests = int64(math.Round(float64(row.Requests) * float64(requests) / float64(s.issueItems.cum[len(issues.Items)-1])))
	case issues != nil && len(issues.Items) > 0:
		row.Items, row.FellBack = len(issues.Items), mixNoItemHeld
	default:
		row.FellBack = "the file names no item of " + row.ItemsOf
	}
	return row
}

func (s *mixSetup) itemsSource() *mixItemsSource {
	in := s.opt.items
	if in == nil {
		return nil
	}
	out := &mixItemsSource{Name: in.name, SHA256: in.sha256, Hour: in.doc.Hour.UTC().Format("2006-01-02T15:04:05Z")}
	for _, r := range in.doc.Routes {
		out.Items += len(r.Items)
		out.Requests += r.Requests
	}
	return out
}

func (s *mixSetup) itemsLine() string {
	source := s.itemsSource()
	var drawn, back routeItemDraw
	var routes, backRoutes int
	for _, row := range s.itemDraws {
		switch {
		case row.Kind != "":
			continue
		case row.FellBack != "":
			backRoutes++
			back.Requests += row.Requests
			continue
		case row.ItemsOf == "":
			drawn.Items += row.Items
			drawn.StandInItems += row.StandInItems
		}
		routes++
		drawn.Requests += row.Requests
		drawn.StandInRequests += row.StandInRequests
	}
	return fmt.Sprintf("mix items: %s (SHA-256 %s) of the hour %s: %d routes of %d requests draw from its %d items; %d items with %.2f%% of those requests go to a stand-in; %d routes of %d requests keep the mix's own draw",
		source.Name, source.SHA256, source.Hour, routes, drawn.Requests, drawn.Items, drawn.StandInItems,
		100*float64(drawn.StandInRequests)/float64(max(1, drawn.Requests)), backRoutes, back.Requests)
}
