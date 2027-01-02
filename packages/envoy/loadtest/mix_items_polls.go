package main

import (
	"context"
	"fmt"
	"math/rand/v2"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/sessionanswers"
	"github.com/sjawhar/envoy/internal/dispatch/subjectnames"
)

const mixEmptyPollBytes = 200

type mixAnsweredPolls struct {
	OverBytes int64   `json:"over_bytes"`
	Share     float64 `json:"share"`
}

// mixItemPolls is how the run draws its answers polls: AnsweredShare of them from the sessions that the
// copy answers with what a person wrote to them, and the others from the rest of the run's sessions.
type mixItemPolls struct {
	AnsweredShare    float64 `json:"answered_share"`
	AnsweredSessions int     `json:"answered_sessions"`
	EmptySessions    int     `json:"empty_sessions"`
}

// markdown gives the share of the run's polls that went to sessions with an answer beside the hour's. They differ
// where the copy holds sessions of one group alone.
func (p *mixItemPolls) markdown() string {
	if p == nil {
		return ""
	}
	sent := p.AnsweredShare
	switch {
	case p.AnsweredSessions == 0:
		sent = 0
	case p.EmptySessions == 0:
		sent = 1
	}
	return fmt.Sprintf("\nAnswers polls: %.1f%% of production's in the replayed hour found an answer. The run sent %.1f%% of its own for the %d of its %d sessions that people wrote to in the %.0f hours before the load's end.\n",
		100*p.AnsweredShare, 100*sent, p.AnsweredSessions, p.AnsweredSessions+p.EmptySessions, sessionanswers.Window.Hours())
}

const mixListedEventSQL = `(e.type <> 'ask.resolved' or e.payload->'resolution'->>'kind' = '` + model.AskResolutionDeclined + `')`

func mixAnsweredSessionsSQL(deliveries string) string {
	return `select distinct named.subject from (
		select unnest(e.published_destinations) as subject from ` + deliveries + ` e
			where e.actor->>'kind' = 'user' and e.type in ` + model.PersonWordsEventTypesSQL + ` and e.created_at >= $1 and ` + mixListedEventSQL + `
		union all
		select '` + contracts.AgentTopicPrefix + `' || r.addressee from public.event_recipients r join public.events e on e.id = r.event_id
			where r.addressee_kind = '` + model.RecipientKindSession + `' and r.person_words and r.event_at >= $1 and ` + mixListedEventSQL + `
		union all
		select '` + contracts.AgentTopicPrefix + `' || d.session_id from public.comments c join public.comment_deliveries d on d.comment_id = c.id
			where c.author->>'kind' = 'user' and c.created_at >= $1 and d.state in ` + model.DeliveryTakenStatesSQL + `
		union all
		select '` + contracts.AgentTopicPrefix + `' || d.session_id from public.messages m join public.message_deliveries d on d.message_id = m.id
			where m.author->>'kind' = 'user' and m.created_at >= $1 and d.state in ` + model.DeliveryTakenStatesSQL + `) named
	where named.subject is not null`
}

func (s *mixSetup) answeredPolls() *mixAnsweredPolls {
	if s.opt.items == nil {
		return nil
	}
	return s.opt.items.doc.AnsweredPolls
}

func (s *mixSetup) drawsAnsweredPolls() bool {
	return s.answeredPolls() != nil && slices.ContainsFunc(s.entries, func(e *mixEntry) bool { return e.poll })
}

func loadMixAnsweredSessions(ctx context.Context, conn *pgx.Conn, p *mixPools, s *mixSetup) error {
	load := time.Duration(s.opt.loadSeconds * float64(time.Second))
	done := s.listing("the sessions that people wrote to")
	deliveries, err := byEventDelivery(ctx, conn, eventsRelation, deliveryRelation)
	if err != nil {
		return err
	}
	rows, err := conn.Query(ctx, mixAnsweredSessionsSQL(deliveries), time.Now().Add(load-sessionanswers.Window))
	if err != nil {
		return err
	}
	p.answered = map[string]bool{}
	var subject string
	if _, err := pgx.ForEachRow(rows, []any{&subject}, func() error {
		if session, ok := subjectnames.AgentSession(subject); ok {
			p.answered[session] = true
		}
		return nil
	}); err != nil {
		return err
	}
	done(len(p.answered))
	return nil
}

type mixPollGroup struct {
	at   []int
	next int
}

func (g *mixPollGroup) turn() int {
	g.next++
	return g.at[(g.next-1)%len(g.at)]
}

type mixPollGroups struct{ answered, empty mixPollGroup }

func (s *mixSetup) pollGroups(ids []string) *mixPollGroups {
	groups := &mixPollGroups{}
	for i, id := range ids {
		group := &groups.empty
		if s.pools.answered[id] {
			group = &groups.answered
		}
		group.at = append(group.at, i)
	}
	return groups
}

func (d *mixDrawer) pollTurn(r *rand.Rand) int {
	if d.s.pools.answered == nil {
		d.pollNext++
		return d.pollNext - 1
	}
	if d.pollGroups == nil {
		d.pollGroups = d.s.pollGroups(d.ids)
	}
	group, other := &d.pollGroups.empty, &d.pollGroups.answered
	if r.Float64() < d.s.answeredPolls().Share {
		group, other = other, group
	}
	if len(group.at) == 0 {
		group = other
	}
	return group.turn()
}

func (s *mixSetup) itemPolls(ids []string) *mixItemPolls {
	if s.pools.answered == nil {
		return nil
	}
	groups := s.pollGroups(ids)
	return &mixItemPolls{AnsweredShare: s.answeredPolls().Share, AnsweredSessions: len(groups.answered.at), EmptySessions: len(groups.empty.at)}
}
