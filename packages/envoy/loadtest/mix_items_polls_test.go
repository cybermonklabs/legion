package main

import (
	"context"
	"encoding/json"
	"math"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// The server lists to a session what people wrote to it in the last 72 hours, by an event or by a
// delivery, and nothing that an agent wrote. It reads no list from event_recipients, so a session that only
// that table names has an empty one.
func TestThePollsFindAnAnswerAsOftenAsTheHoursDid(t *testing.T) {
	t.Parallel()
	c := writeTargetCopy(t)
	const person, agent = `{"kind":"user","id":"alice"}`, `{"kind":"session","id":"ses-writer"}`
	seq := 1000
	comment := func(author string, ago time.Duration, topics ...string) string {
		seq++
		at := time.Now().Add(-ago)
		id := c.value(t, `insert into comments (issue_key, author, body, created_at) values ('ED-1', $1::jsonb, 'Drain it first.', $2) returning id::text`, author, at)
		c.exec(t, `insert into events (issue_key, seq, type, actor, payload, notify, created_at, published_at, published_destinations)
			values ('ED-1', $1, 'comment.created', $2::jsonb, jsonb_build_object('id', $3::text), false, $4, $4, $5::text[])`, seq, author, id, at, append([]string{}, topics...))
		return id
	}
	comment(person, time.Hour, contracts.LegacyAgentSubject("ses-topic"))
	comment(person, time.Hour, contracts.AgentSubject("ED", "ses-project-topic"))
	comment(person, 80*time.Hour, contracts.LegacyAgentSubject("ses-long-ago"))
	comment(agent, time.Hour, contracts.LegacyAgentSubject("ses-of-agents"))
	c.exec(t, `insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state) values ($1::uuid, 'session:ses-mention', 1, 'steer', 'ses-mention', 'sent')`, comment(person, time.Hour))
	c.exec(t, `insert into event_recipients (event_id, addressee_kind, addressee, reason, place, person_words, at_commit, event_at)
		select id, 'session', 'ses-recipient', 'author', 1, true, true, created_at from events where type = 'comment.created' and payload->>'id' = $1`, comment(person, time.Hour))
	message := c.value(t, `insert into messages (issue_key, author, body, target) values ('ED-1', $1::jsonb, 'Drain it first.', 'session:ses-message') returning id::text`, person)
	c.exec(t, `insert into message_deliveries (message_id, attempt, delivery, session_id, state) values ($1::uuid, 1, 'steer', 'ses-message', 'sent')`, message)

	const mount, share = "GET /api/v1/agents/{session_id}/answers", 0.75
	items := itemsOf(t)
	items.doc.AnsweredPolls = &mixAnsweredPolls{OverBytes: mixEmptyPollBytes, Share: share}
	doc := itemsMix(mount)
	doc.Sessions.Hours[0].AnswersPollsPerSecond = 1
	mr, _ := c.drawerWith(t, itemsOptions(items), doc, copyRecord{Multiple: 1, ProjectSpans: []copyProjectSpan{{Project: "ED", Issues: 3}}})
	ids := []string{"ses-topic", "ses-long-ago", "ses-project-topic", "ses-of-agents", "ses-recipient", "ses-mention", "ses-message", "ses-silent"}
	if _, err := c.database.CatchUpRecipients(context.Background(), model.PersonWordsEventTypesSQL); err != nil {
		t.Fatal(err)
	}
	var answered []string
	for _, id := range ids {
		var answer struct {
			Items []json.RawMessage `json:"items"`
		}
		req, rec := httptest.NewRequest(http.MethodGet, "/api/v1/agents/"+id+"/answers", nil), httptest.NewRecorder()
		req.Header.Set("Authorization", "Bearer "+mixAgentToken)
		c.handler.ServeHTTP(rec, req)
		if err := json.Unmarshal(rec.Body.Bytes(), &answer); err != nil || rec.Code != http.StatusOK {
			t.Fatalf("the answers of %s: %d %s (%v)", id, rec.Code, rec.Body, err)
		}
		if len(answer.Items) > 0 {
			answered = append(answered, id)
		}
	}
	if want := []string{"ses-topic", "ses-project-topic", "ses-mention", "ses-message"}; !slices.Equal(answered, want) {
		t.Fatalf("UNKNOWN: the server lists something to %q, want %q", answered, want)
	}

	const polls = 4000
	d, r, sent := newMixDrawer(mr.setup, ids, 1, func() int64 { return 1 }), rand.New(rand.NewPCG(5, 7)), map[string]int{}
	for range polls {
		req, _ := d.draw(r)
		sent[req.reader]++
	}
	groups := map[bool][]int{}
	for _, id := range ids {
		groups[slices.Contains(answered, id)] = append(groups[slices.Contains(answered, id)], sent[id])
	}
	total := 0
	for _, n := range groups[true] {
		total += n
	}
	if got := float64(total) / polls; math.Abs(got-share) > 0.03 {
		t.Errorf("%.3f of the polls find an answer, want the hour's %.2f: %v", got, share, sent)
	}
	for found, group := range groups {
		if slices.Max(group)-slices.Min(group) > 1 {
			t.Errorf("the sessions whose polls find an answer (%t) poll %v times, want each as often as the others", found, group)
		}
	}
	mr.setup.opt.rosterIDs = ids
	want := mixItemPolls{AnsweredShare: share, AnsweredSessions: 4, EmptySessions: 4}
	if got := mr.record(nil, nil, nil, mixSocketCounts{}).ItemPolls; got == nil || *got != want {
		t.Errorf("the run records its polls as %+v, want %+v", got, want)
	}
	check, err := checkMixTargets(context.Background(), c.url, mr.setup, 0, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if check.ItemPolls == nil || *check.ItemPolls != want {
		t.Errorf("the check before the load gives the polls as %+v, want %+v", check.ItemPolls, want)
	}
}
