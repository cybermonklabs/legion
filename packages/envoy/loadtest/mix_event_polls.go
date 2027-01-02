package main

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"math"
	"math/rand/v2"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/jackc/pgx/v5"
)

const (
	eventLogMount   = "GET /api/v1/events/log"
	eventLogV2Mount = "GET /api/v2/events"
)

const (
	eventLogPage       = 1000
	eventLogPagesOf    = 20 * eventLogPage
	mixEventPollLimit  = "limit=1000"
	mixEmptyPollsLeast = 0.55
	mixEventBackShare  = 0.075
	mixEventBackOver   = 8
	mixEventLogMost    = 1.5
)

type mixEventPoll int

const (
	eventPollNone mixEventPoll = iota
	eventPollNew
	eventPollEmpty
	eventPollBack
)

type mixEventBack struct {
	Share float64 `json:"share"`
	After int64   `json:"after"`
	Limit int64   `json:"limit"`
	Bytes int64   `json:"bytes"`
}

func (b mixEventBack) query() string { return fmt.Sprintf("after=%d&limit=%d", b.After, b.Limit) }

type mixEventPolls struct {
	empty float64
	limit int64
	back  []mixEventBack
}

type mixEventLogPage struct {
	after      int64
	text, sent float64
}

func (p mixEventPolls) draw(r *rand.Rand) (poll mixEventPoll, query string) {
	at := r.Float64()
	if at < p.empty {
		return eventPollEmpty, mixEventPollLimit
	}
	from := 1.0
	for _, back := range p.back {
		if from -= back.Share; at >= from {
			return eventPollBack, back.query()
		}
	}
	return eventPollNew, fmt.Sprintf("limit=%d", p.limit)
}

func emptyPollShare(a mixItemAnswers) float64 {
	if a.P50 > mixEmptyPollBytes {
		return 0
	}
	p50, p90, p95 := float64(a.P50), float64(a.P90), float64(a.P95)
	mean := 0.5*p50 + 0.4*(p50+p90)/2 + 0.05*(p90+p95)/2 + 0.05*p95
	return max(mixEmptyPollsLeast, 1-mean/p90)
}

func fullEventPages(pages []mixEventLogPage, plain float64) []mixEventBack {
	out := make([]mixEventBack, len(pages))
	for i, page := range pages {
		out[i] = mixEventBack{After: page.after, Limit: eventLogPage, Bytes: int64(math.Pow(page.text, plain) * math.Pow(page.sent, 1-plain))}
	}
	return out
}

func (b mixEventBack) cut(want float64) mixEventBack {
	if want < float64(b.Bytes) {
		b.Limit = int64(math.Ceil(float64(b.Limit) * want / float64(b.Bytes)))
		b.Bytes = int64(want)
	}
	return b
}

func eventsFurtherBack(a mixItemAnswers, pages []mixEventBack) []mixEventBack {
	if len(pages) == 0 || a.P50 <= mixEmptyPollBytes {
		return nil
	}
	var out []mixEventBack
	for _, want := range []int64{a.P95, a.P90} {
		if want <= mixEventBackOver*a.P50 {
			continue
		}
		page := slices.MaxFunc(pages, func(a, b mixEventBack) int { return cmp.Compare(a.Bytes, b.Bytes) })
		if at := slices.IndexFunc(pages, func(page mixEventBack) bool { return page.Bytes >= want }); at >= 0 {
			page = pages[at].cut(float64(want))
		}
		page.Share = mixEventBackShare
		out = append(out, page)
	}
	return out
}

func loadMixEventPolls(ctx context.Context, conn *pgx.Conn, p *mixPools, s *mixSetup) error {
	p.eventPolls = map[string]mixEventPolls{}
	for _, e := range s.entries {
		if mount := e.Method + " " + e.Route; mount == eventLogMount || mount == eventLogV2Mount {
			p.eventPolls[mount] = mixEventPolls{limit: eventLogPage}
		}
	}
	if len(p.eventPolls) == 0 {
		return nil
	}
	if s.opt.items != nil {
		done := s.listing("the newest events of the log")
		rows, err := conn.Query(ctx, `select min(e.id) - 1, string_agg(e.text, ',' order by e.id) from (
			select e.id, (row_number() over (order by e.id desc) - 1) / $1::int as page, `+mixEventTextSQL+` as text
			from (select * from public.events order by id desc limit $2) e) e group by e.page having count(*) = $1::int order by e.page`, eventLogPage, eventLogPagesOf)
		if err != nil {
			return fmt.Errorf("the newest events of the log: %w", err)
		}
		var pages []mixEventLogPage
		var after int64
		var text string
		if _, err := pgx.ForEachRow(rows, []any{&after, &text}, func() error {
			sent, err := gzippedAnswerBytes(text)
			pages = append(pages, mixEventLogPage{after: after, text: float64(len(text)), sent: float64(sent)})
			return err
		}); err != nil {
			return fmt.Errorf("the newest events of the log: %w", err)
		}
		done(len(pages))
		for mount, polls := range p.eventPolls {
			route := s.hourRoute(mount)
			if route == nil || route.Answers.Lines == 0 {
				continue
			}
			full := fullEventPages(pages, route.Plain)
			polls.empty, polls.back = emptyPollShare(route.Answers), eventsFurtherBack(route.Answers, full)
			if mount == eventLogMount && len(full) > 0 {
				polls.limit = full[0].cut(mixEventLogMost * float64(route.Answers.P50)).Limit
			}
			p.eventPolls[mount] = polls
		}
	}
	if err := conn.QueryRow(ctx, `select coalesce(max(id), 0) from public.events`).Scan(&p.newestEvent); err != nil {
		return fmt.Errorf("the newest event: %w", err)
	}
	return nil
}

func (s *mixSetup) hourRoute(mount string) *mixItemsRoute {
	if s.opt.items == nil {
		return nil
	}
	method, route, _ := strings.Cut(mount, " ")
	return s.opt.items.routes[mixKey{method, route}]
}

func eventPoller(s *agentSessions, req mixRequest, credential *callerCredential) string {
	if s == nil || credential == nil {
		return req.caller
	}
	_, session, _, named := splitAuthorBrokerToken(credential.token)
	if !named {
		return req.caller
	}
	return s.replicatedSession(session)
}

func (s *agentSessions) replicatedSession(session string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	for at, successor := range s.successors {
		if successor == session {
			return heldAgentSession(at % s.held)
		}
	}
	if at, err := strconv.Atoi(strings.TrimPrefix(session, mixBrokerSession+"_")); err == nil {
		return heldAgentSession((at - 1) % s.held)
	}
	return session
}

type mixEventPollCounts struct {
	Polls    int64 `json:"polls"`
	Empty    int64 `json:"empty"`
	FromBack int64 `json:"from_further_back"`
}

type mixEventCursors struct {
	mu     sync.Mutex
	newest int64
	last   map[string]int64
	counts map[string]mixEventPollCounts
}

func newMixEventCursors(newest int64) *mixEventCursors {
	return &mixEventCursors{newest: newest, last: map[string]int64{}, counts: map[string]mixEventPollCounts{}}
}

func (c *mixEventCursors) ask(req *mixRequest, poller string) {
	if req.eventPoll == eventPollBack {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	position := c.newest
	if req.eventPoll == eventPollNew {
		if last, asked := c.last[poller]; asked {
			position = last
		}
		c.last[poller] = max(position, c.newest)
	}
	req.path += "&after=" + strconv.FormatInt(position, 10)
	if req.eventPoll == eventPollEmpty {
		req.path += "&before=" + strconv.FormatInt(position+1, 10)
	}
}

func (c *mixEventCursors) answered(req mixRequest, poller string, res callResult, in bool) {
	var newest int64
	if req.eventPoll != eventPollBack {
		newest = newestEventOf(res)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if newest > 0 {
		c.last[poller], c.newest = max(c.last[poller], newest), max(c.newest, newest)
	}
	if !in {
		return
	}
	mount := req.entry.Method + " " + req.entry.Route
	n := c.counts[mount]
	n.Polls++
	switch {
	case req.eventPoll == eventPollBack:
		n.FromBack++
	case res.ok() && newest == 0:
		n.Empty++
	}
	c.counts[mount] = n
}

func newestEventOf(res callResult) int64 {
	type event struct {
		ID int64 `json:"id"`
	}
	var events []event
	if !res.ok() {
		return 0
	}
	if json.Unmarshal(res.body, &events) != nil {
		var page struct {
			Items []event `json:"items"`
		}
		if json.Unmarshal(res.body, &page) != nil {
			return 0
		}
		events = page.Items
	}
	var newest int64
	for _, e := range events {
		newest = max(newest, e.ID)
	}
	return newest
}
