package main

import (
	"cmp"
	"fmt"
	"slices"
)

const (
	eventPagePlace = "Each item asks after=<seq>&limit=<n>: of the newest 600 events of its issue, the page whose estimated size as sent is nearest to the item's median answer in production. " +
		"An item of at most 200 bytes asks from its issue's newest event."
	eventPageLacks = "Production's log does not hold the query of these reads, so the page is known by its size alone. " +
		"An item with no size, or with no event on the copy, asks after=0&limit=200. The size is estimated from the events' text and a sample compressed as the server compresses, for the share of the item's requests that read without gzip, or of the route's where the file does not give the item's."
	eventPollPlace = "Each poll asks for the events after the newest event that its production session has read; the first asks after the newest event at the run's start. " +
		"The replicas of one of production's sessions share that cursor, so a poll finds as many events as in production, while a client with a cursor of its own that read every project's events of a log ten times as busy would read about 20 times as much for each poll."
	eventPollLacks = "The copy's events end at its snapshot, so the new events of a poll are those that the run writes. " +
		"Which of production's polls were empty and which read from further back is not known: empty_share comes from production's p50, p90 and p95, and the requests from further back, each with a limit that gives its size, are chosen so that p90 and p95 fall among them. " +
		"The times between the polls of GET /api/v1/events/log are not known either, so its limit holds a poll to 1.5 times production's p50. " +
		"An empty poll also asks before=<cursor+1>, since the run writes events faster than an answer can tell of them."
)

type mixAnswerSizes struct {
	P50 int64 `json:"p50"`
	P90 int64 `json:"p90"`
	P95 int64 `json:"p95"`
}

type mixEventPagesPlan struct {
	Items           int            `json:"items"`
	Paged           int            `json:"items_with_a_page"`
	Outside         int            `json:"items_outside_a_factor_of_2"`
	Requests        int64          `json:"requests"`
	OutsideRequests int64          `json:"requests_outside_a_factor_of_2"`
	Estimated       mixAnswerSizes `json:"estimated"`
}

type mixEventPollsPlan struct {
	FirstCursor int64          `json:"first_cursor"`
	EmptyShare  float64        `json:"empty_share"`
	Limit       int64          `json:"limit"`
	FurtherBack []mixEventBack `json:"further_back,omitempty"`
	mixEventPollCounts
}

type mixEventReads struct {
	Read       string             `json:"read"`
	Place      string             `json:"place"`
	Lacks      string             `json:"lacks"`
	Production *mixAnswerSizes    `json:"production,omitempty"`
	Pages      *mixEventPagesPlan `json:"pages,omitempty"`
	Polls      *mixEventPollsPlan `json:"polls,omitempty"`
}

func (r mixEventReads) line() string {
	out := "mix: the events of " + r.Read
	if p := r.Production; p != nil {
		out += fmt.Sprintf(" (production's p50 %d, p90 %d, p95 %d bytes)", p.P50, p.P90, p.P95)
	}
	if p := r.Pages; p != nil {
		out += fmt.Sprintf(": %d of %d items have a page, estimated p50 %d, p90 %d, p95 %d bytes; %d items with %d of %d requests are outside a factor of %d",
			p.Paged, p.Items, p.Estimated.P50, p.Estimated.P90, p.Estimated.P95, p.Outside, p.OutsideRequests, p.Requests, answerSizeFactor)
	}
	if p := r.Polls; p != nil {
		out += fmt.Sprintf(": polls from event %d on, %.3f of them empty, the others with limit=%d, from further back %+v", p.FirstCursor, p.EmptyShare, p.Limit, p.FurtherBack)
	}
	return out
}

func (s *mixSetup) eventReads(cursors *mixEventCursors) []mixEventReads {
	var out []mixEventReads
	for _, e := range s.entries {
		mount := e.Method + " " + e.Route
		if slices.ContainsFunc(out, func(r mixEventReads) bool { return r.Read == mount }) {
			continue
		}
		row := mixEventReads{Read: mount}
		if r := s.hourRoute(mount); r != nil && r.Answers.Lines > 0 {
			row.Production = &mixAnswerSizes{P50: r.Answers.P50, P90: r.Answers.P90, P95: r.Answers.P95}
		}
		polls, polled := s.pools.eventPolls[mount]
		switch {
		case polled:
			cursors.mu.Lock()
			row.Polls = &mixEventPollsPlan{FirstCursor: s.pools.newestEvent, EmptyShare: polls.empty, Limit: polls.limit, FurtherBack: polls.back, mixEventPollCounts: cursors.counts[mount]}
			cursors.mu.Unlock()
			row.Place, row.Lacks = eventPollPlace, eventPollLacks
		case readsEventPage(e) && e.items != nil:
			row.Pages = s.eventPagesPlan(e)
			row.Place, row.Lacks = eventPagePlace, eventPageLacks
		default:
			continue
		}
		out = append(out, row)
	}
	return out
}

func (s *mixSetup) eventPagesPlan(e *mixEntry) *mixEventPagesPlan {
	type answers struct{ bytes, requests int64 }
	plan, sizes := &mixEventPagesPlan{Items: len(e.items.items)}, []answers{}
	var sized int64
	for i, item := range e.items.items {
		plan.Requests += item.requests
		page, ok := s.eventPageOf(e, e.items.items[e.items.sent[i]])
		if !ok {
			continue
		}
		plan.Paged++
		sized += item.requests
		sizes = append(sizes, answers{page.bytes, item.requests})
		if item.bytes != nil && (comparedSize{Run: page.bytes, Production: *item.bytes}).outside() {
			plan.Outside++
			plan.OutsideRequests += item.requests
		}
	}
	slices.SortFunc(sizes, func(a, b answers) int { return cmp.Compare(a.bytes, b.bytes) })
	at := func(quantile float64) int64 {
		var upTo int64
		for _, size := range sizes {
			if upTo += size.requests; float64(upTo) >= quantile*float64(sized) {
				return size.bytes
			}
		}
		return 0
	}
	plan.Estimated = mixAnswerSizes{P50: at(0.5), P90: at(0.9), P95: at(0.95)}
	return plan
}
