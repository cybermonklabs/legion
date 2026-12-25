package sessionanswers

import (
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/answerswindow"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

const (
	measurementOld    = "measurement-old"
	measurementMost   = "measurement-most"
	measurementFewest = "measurement-fewest"
)

func openAnswersMeasurement(t *testing.T) *store.Store {
	t.Helper()
	database := storetest.Open(t)
	end := time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC)
	start := end.AddDate(-1, 0, 0)
	since := end.Add(-answerswindow.Length)
	f := &answersFixture{t: t, database: database, batch: &pgx.Batch{}, answersValues: answersValues{seqs: map[string]int{}}}
	f.exec(`insert into projects (key, name, default_assignee) values ('AN', 'Answers', 'alice')`)
	f.exec(`
		insert into issues (key, project_key, number, title, rank, created_by, created_at)
		values ('AN-1', 'AN', 1, 'Measured work', 'U1', $1, $2),
		       ('AN-2', 'AN', 2, 'Other deliveries', 'U2', $1, $2)
	`, f.encode(alice), start)
	for _, session := range []string{measurementOld, measurementMost} {
		f.writeMeasurementItems(session, end)
	}
	f.commentCreated(f.comment(fixtureComment{issue: "AN-1", author: alice, body: "Use the latest reading.", at: since}), agentTopic(measurementFewest))
	f.send()

	// With only the measured deliveries, the planner can choose the time-only index for
	// both texts. Keep the scale-one density of person events in and out of the window.
	seedMeasurementBackground(t, database, start, since, 1_319_000, 247_945)
	seedMeasurementBackground(t, database, since, end, 11_000, 2_055)
	oldEnd := since.Add(-96 * time.Hour)
	seedMeasurementDeliveries(t, database, oldEnd.AddDate(0, 0, -60), oldEnd, 10_000, 0, true)
	seedMeasurementDeliveries(t, database, since, end, 1_959, 10_000, false)
	if err := testdb.ExecSetupMaintenance(t.Context(), database.Pool, `vacuum (analyze)`); err != nil {
		t.Fatalf("vacuum and analyze the answers measurement fixture: %v", err)
	}
	return database
}

func (f *answersFixture) writeMeasurementItems(session string, end time.Time) {
	owner := issueOwner("AN-1")
	actor := model.Actor{Kind: "session", ID: session}
	topic := agentTopic(session)
	root := f.message(fixtureMessage{issue: owner.key, author: actor, body: "Can we retry the shard?", at: end.Add(-answerswindow.Length)})
	for i := range 20 {
		at := end.Add(-time.Duration(i) * 3 * time.Hour)
		text := fmt.Sprintf("Check shard %d before retrying.", i+1)
		switch i % 5 {
		case 0:
			f.answer(f.ask(owner, actor, "Which shard should we retry?", at.Add(-time.Hour)), alice, text, at, topic)
		case 1:
			f.commentCreated(f.comment(fixtureComment{issue: owner.key, author: alice, body: text, at: at}), topic)
		case 2:
			f.messageCreated(f.message(fixtureMessage{issue: owner.key, author: alice, body: text, at: at}), topic)
		case 3:
			f.messageCreated(f.message(fixtureMessage{issue: owner.key, author: alice, body: text, at: at, inReplyTo: root}), topic)
		case 4:
			f.decline(f.ask(owner, actor, "Can we drop this shard?", at.Add(-time.Hour)), alice, text, at, topic)
		}
	}
}

func seedMeasurementBackground(t *testing.T, database *store.Store, from, to time.Time, total, personEvents int) {
	t.Helper()
	// A single insert of the corpus need not fit the role's normal statement timeout.
	const batch = 25_000
	for first := 1; first <= total; first += batch {
		if _, err := database.Pool.Exec(t.Context(), `
			with background as (
				select $5::timestamptz + ($6::timestamptz - $5::timestamptz) * ((n - 1)::double precision / $3::bigint) as at,
				       n * $4::bigint / $3::bigint <> (n - 1) * $4::bigint / $3::bigint as person
				from generate_series($1::bigint, $2::bigint) n
			)
			insert into events (seq, type, actor, payload, notify, created_at, published_at)
			select 0, case when person then 'message.created' else 'issue.updated' end,
			       case when person then '{"kind":"user","id":"alice"}'::jsonb else '{"kind":"session","id":"background"}'::jsonb end,
			       case when person then jsonb_build_object('id', gen_random_uuid(), 'body', 'The shard has finished.') else '{}'::jsonb end,
			       false, at, at
			from background
		`, first, min(first+batch-1, total), total, personEvents, from, to); err != nil {
			t.Fatalf("seed competing answer events %d through %d of %d: %v", first, min(first+batch-1, total), total, err)
		}
	}
}

func seedMeasurementDeliveries(t *testing.T, database *store.Store, from, to time.Time, count, seq int, historical bool) {
	t.Helper()
	// The 398 round-robin recipients each get more than one and fewer than 20 in-window events.
	if _, err := database.Pool.Exec(t.Context(), `
		with deliveries as materialized (
			select gen_random_uuid() as id, $2::int + n as seq,
			       $3::timestamptz + ($4::timestamptz - $3::timestamptz) * (n::double precision / $1::int) as at,
			       array[$5::text, $6::text || (n % 398)]
			       || case when $7::bool then array[$8::text]
			               else (array[$6 || ((n + 137) % 398), $6 || ((n + 227) % 398)])[1:n % 3] end
			       || case when $7 and n <= 22 then array[$9::text]
			               when $7 and n <= 54 then array[$10::text]
			               else '{}'::text[] end as destinations
			from generate_series(1, $1::int) n
		), written as (
			insert into comments (id, issue_key, author, body, created_at)
			select id, 'AN-2', '{"kind":"user","id":"alice"}', 'Check the shard before retrying.', at
			from deliveries returning id, issue_key, author, body, created_at
		)
		insert into events (issue_key, seq, type, actor, payload, notify, created_at, published_at, published_destinations)
		select issue_key, seq, 'comment.created', author, jsonb_build_object('id', id, 'body', body), true, created_at, created_at, destinations
		from written join deliveries using (id)
	`, count, seq, from, to, issueOwner("AN-2").topicStem+"comment.created", contracts.AgentTopicPrefix+"measurement-other-",
		historical, agentTopic(measurementOld), agentTopic(measurementMost), agentTopic(measurementFewest)); err != nil {
		t.Fatalf("seed %d answer deliveries between %s and %s: %v", count, from, to, err)
	}
}
