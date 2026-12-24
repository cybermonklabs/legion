package outbox

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestDispatchWritePopulationReceiptOutbox(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	db := storetest.Open(t)
	client, _, _ := grantedNATS(t, "notifications.>", "_INBOX.>", "$JS.API.>", "$JS.ACK.>")
	broker := events.NewBroker()
	if _, err := db.Pool.Exec(ctx, `insert into projects (key, name, visibility, default_assignee)
		values ('OPEN', 'Public', 'public', 'ann'), ('CHANGE', 'Changes', 'public', 'ann'), ('SHUT', 'Private', 'private', 'ann')`); err != nil {
		t.Fatal(err)
	}
	deps := Deps{Store: db, Publisher: client, Broker: broker, Listen: db.Pool.Listener, CoverageStore: db.Pool}
	deps.CoverageReady = func(ctx context.Context) error {
		return client.ClickHouseDurableCovers(ctx, "notifications.dispatch.record.*.coverage.project.dispatch_write_population_verified")
	}
	var to time.Time
	if err := db.Pool.QueryRow(ctx, `select date_trunc('day', clock_timestamp(), 'UTC')`).Scan(&to); err != nil {
		t.Fatal(err)
	}
	seedCoverageBoundary(t, db, to.Add(-24*time.Hour))
	if _, err := New(deps).writePopulationPass(ctx, unfenced{}, to); err == nil {
		t.Fatal("coverage accepted without a copier durable")
	}
	var unbound int
	if err := db.Pool.QueryRow(ctx, `select count(*) from dispatch_write_population_receipts`).Scan(&unbound); err != nil || unbound != 0 {
		t.Fatalf("without a copier durable, receipt count = %d, %v; want no receipt", unbound, err)
	}
	copier := bus.ClickHouseDurableConfig()
	if _, err := client.JS().AddConsumer(bus.Stream, &copier); err != nil {
		t.Fatal(err)
	}
	horizon := events.NewHorizon(db.Pool)
	gonePrivate, err := events.ObserveDispatchWritePopulation(ctx, db.Pool, horizon, "CHANGE", to)
	if err != nil {
		t.Fatal(err)
	}
	queued, err := stageWritePopulation(ctx, deps, "CHANGE", gonePrivate)
	if err != nil || queued == 0 {
		t.Fatalf("stage public receipt: id %d, %v", queued, err)
	}
	if _, err := db.Pool.Exec(ctx, `update projects set visibility = 'private' where key = 'CHANGE'`); err != nil {
		t.Fatal(err)
	}
	if id, err := stageWritePopulation(ctx, deps, "CHANGE", gonePrivate); id != 0 || !errors.Is(err, events.ErrWritePopulationScope) {
		t.Fatalf("stage the same receipt after privatization: id %d, %v; want nothing and a scope refusal", id, err)
	}

	run := func(deps Deps) func() {
		t.Helper()
		lifetime, stop := context.WithCancel(t.Context())
		ended := make(chan struct{})
		go func() { defer close(ended); New(deps).Run(lifetime) }()
		return func() { stop(); testwait.Receive(t, "outbox to stop", ended) }
	}
	stop := run(deps)
	t.Cleanup(stop)
	waitFor(t, "public receipt and queued private refusal", func() bool {
		var sent, refused bool
		if err := db.Pool.QueryRow(ctx, `select
			exists (select from events e join dispatch_write_population_receipts r on r.event_id = e.id where r.project_key = 'OPEN' and e.type = $1 and e.published_at is not null),
			exists (select from events where id = $2 and published_at is null and publish_error is not null)`, events.WritePopulationVerified, queued).Scan(&sent, &refused); err != nil {
			t.Fatal(err)
		}
		return sent && refused
	})
	stop()
	const subject = "notifications.dispatch.record.OPEN.coverage.project.dispatch_write_population_verified"
	msg, err := client.JS().GetLastMsg(bus.Stream, subject)
	if err != nil {
		t.Fatal(err)
	}
	var envelope contracts.Envelope
	if err := json.Unmarshal(msg.Data, &envelope); err != nil {
		t.Fatal(err)
	}
	var sent struct {
		Project    string                         `json:"project"`
		IssueKey   json.RawMessage                `json:"issue_key"`
		ArtifactID *string                        `json:"artifact_id"`
		Type       string                         `json:"type"`
		Quiet      bool                           `json:"quiet"`
		Notify     bool                           `json:"notify"`
		Actor      struct{ Kind, ID string }      `json:"actor"`
		Payload    events.DispatchWritePopulation `json:"payload"`
	}
	if err := json.Unmarshal([]byte(envelope.Payload), &sent); err != nil {
		t.Fatal(err)
	}
	if envelope.Topic != subject || envelope.Source != "dispatch" || envelope.SourceSession != "" || sent.Project != "OPEN" || string(sent.IssueKey) != "null" || sent.ArtifactID != nil || sent.Notify || !sent.Quiet || sent.Actor.Kind != "system" || sent.Type != "project.dispatch_write_population_verified" {
		t.Fatalf("wrong receipt scope, authorship or route: %+v (%+v)", envelope, sent)
	}
	if sent.Payload.SchemaVersion != 2 || sent.Payload.EventCount != 0 || !sent.Payload.CoveredTo.Equal(to) {
		t.Fatalf("empty project receipt = %+v; want V2 with no writes through %v", sent.Payload, to)
	}
	for _, field := range []string{"source_anchor", "oldest_id", "oldest_at", "newest_id", "newest_at"} {
		if bytes.Contains([]byte(envelope.Payload), []byte(field)) {
			t.Fatalf("receipt exposed the private source anchor field %s", field)
		}
	}
	eventID := sourceEventID(t, envelope)
	var created time.Time
	var lastSeq int
	var logPayload []byte
	if err := db.Pool.QueryRow(ctx, `select e.created_at, p.last_seq, e.payload from events e cross join projects p
		where e.id = $1 and e.issue_key is null and e.artifact_id is null and e.project_key is null and p.key = 'OPEN'`, eventID).Scan(&created, &lastSeq, &logPayload); err != nil {
		t.Fatal(err)
	}
	if envelope.IssuedAt != created.UnixMilli() || lastSeq != 0 || string(logPayload) != `{"pending": true}` {
		t.Fatalf("receipt issued_at = %d, log time = %v, last_seq = %d, global log body = %s", envelope.IssuedAt, created, lastSeq, logPayload)
	}
	for _, incorrect := range []string{
		"notifications.dispatch.record.CHANGE.coverage.project.dispatch_write_population_verified",
		"notifications.dispatch.record.SHUT.coverage.project.dispatch_write_population_verified",
		"notifications.dispatch.project.OPEN.project.dispatch_write_population_verified",
	} {
		if _, err := client.JS().GetLastMsg(bus.Stream, incorrect); !errors.Is(err, nats.ErrMsgNotFound) {
			t.Fatalf("check unexpected subject %s: %v", incorrect, err)
		}
	}

	if _, err := db.Pool.Exec(ctx, `update dispatch_write_population_receipts set send_after = now() where event_id = $1`, eventID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Pool.Exec(ctx, `update events set published_at = null, published_destinations = '{}' where id = $1`, eventID); err != nil {
		t.Fatal(err)
	}
	if _, err := New(deps).writePopulationPass(ctx, unfenced{}, to); err != nil {
		t.Fatalf("repeat the same send after losing the acknowledgement in PostgreSQL: %v", err)
	}
	if event := readEventRow(t, db, eventID); event.publishedAt == nil || len(event.destinations) != 1 || event.destinations[0] != subject {
		t.Fatalf("duplicate receipt was not acknowledged on its one subject: %+v", event)
	}
	if _, err := db.Pool.Exec(ctx, `insert into projects (key, name, visibility, default_assignee) values ('EXTRA', 'Extra', 'public', 'ann')`); err != nil {
		t.Fatal(err)
	}
	disabled, unavailable := deps, deps
	disabled.CoverageStore, unavailable.Publisher = nil, nil
	for _, off := range []Deps{disabled, unavailable} {
		if _, err := New(off).writePopulationPass(ctx, unfenced{}, to); err != nil {
			t.Fatal(err)
		}
	}
	info, err := client.JS().StreamInfo(bus.Stream)
	if err != nil {
		t.Fatal(err)
	}
	var attempts int
	if err := db.Pool.QueryRow(ctx, `select count(*) from events where type = $1`, events.WritePopulationVerified).Scan(&attempts); err != nil {
		t.Fatal(err)
	}
	if info.State.Msgs != 1 || attempts != 2 {
		t.Fatalf("made %d rows and %d bus messages, want two rows and one acknowledged message despite repeated or disabled passes", attempts, info.State.Msgs)
	}
}

func TestDispatchWritePopulationActorEvidenceReachesNATS(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	db := storetest.Open(t)
	client, _, _ := grantedNATS(t, "notifications.>", "_INBOX.>", "$JS.API.>", "$JS.ACK.>")
	broker := events.NewBroker()
	project := "DEMO"
	if _, err := db.Pool.Exec(ctx, `insert into projects (key, name, visibility, default_assignee)
		values ($1, 'Demo', 'public', 'ann')`, project); err != nil {
		t.Fatal(err)
	}
	var to time.Time
	if err := db.Pool.QueryRow(ctx, `select date_trunc('day', clock_timestamp(), 'UTC') - interval '1 day'`).Scan(&to); err != nil {
		t.Fatal(err)
	}
	frames := []struct {
		issue, actor, act string
	}{
		{"DEMO-1", `{"kind":"user","id":"alice","proven":true}`, ""},
		{"DEMO-2", `{"kind":"user","id":"alice","proven":true,"act":null}`, "null"},
		{"DEMO-3", `{"kind":"user","id":"alice","proven":true,"act":{"session":"delegate","session_proven":true,"token_id":"evidence"}}`, `{"session":"delegate","session_proven":true,"token_id":"evidence"}`},
	}
	created := appendEvent(t, db, broker, model.Event{
		Type: "project.created", ProjectKey: &project, Actor: model.Actor{Kind: "system", ID: "dispatch"},
		Payload: map[string]string{"key": project, "visibility": "public"},
	})
	if _, err := db.Pool.Exec(ctx, `update events set created_at = $2 where id = $1`, created.ID, to.Add(-48*time.Hour)); err != nil {
		t.Fatal(err)
	}
	handler := answerRoute(t, db, broker)
	asker := model.Actor{Kind: "session", ID: "fixture"}
	for n, frame := range frames {
		issue := frame.issue
		if _, err := db.Pool.Exec(ctx, `insert into issues (key, project_key, number, title, created_by, rank)
			values ($1, $2, $3, 'Fixture', '{"kind":"user","id":"alice"}', 'U')`, issue, project, n+1); err != nil {
			t.Fatal(err)
		}
		const prompt = "May this proceed?"
		askID := seedAsk(t, db, issue, asker, prompt)
		appendEvent(t, db, broker, model.Event{
			IssueKey: &issue, Type: "ask.opened", Actor: asker,
			Payload: model.NewAskEventPayload(model.Ask{
				ID: askID, IssueKey: &issue, Author: asker, Question: prompt, State: "open",
			}, model.ReferenceChanges{}, ""),
		})
		answerAs(t, handler, askID, "alice", "Yes.")
		id := answeredEvent(t, db, askID)
		if _, err := db.Pool.Exec(ctx, `update events set actor = $2::jsonb, created_at = $3 where id = $1`, id, frame.actor, to.Add(-time.Hour)); err != nil {
			t.Fatal(err)
		}
	}
	deps := Deps{Store: db, Publisher: client, Broker: broker, CoverageStore: db.Pool}
	holding(t, deps).scan(ctx, unfenced{})
	type captured struct {
		Subject string `json:"subject"`
		Data    []byte `json:"data"`
	}
	public, err := client.JS().GetLastMsg(bus.Stream, "notifications.dispatch.project.DEMO.project.created")
	if err != nil {
		t.Fatal(err)
	}
	capture := []captured{{Subject: public.Subject, Data: public.Data}}
	for _, row := range frames {
		subject := "notifications.dispatch.issue.DEMO." + row.issue + ".ask.answered"
		msg, err := client.JS().GetLastMsg(bus.Stream, subject)
		if err != nil {
			t.Fatal(err)
		}
		capture = append(capture, captured{Subject: msg.Subject, Data: msg.Data})
		var envelope contracts.Envelope
		if err := json.Unmarshal(msg.Data, &envelope); err != nil {
			t.Fatal(err)
		}
		var event struct {
			Actor json.RawMessage `json:"actor"`
		}
		if err := json.Unmarshal([]byte(envelope.Payload), &event); err != nil {
			t.Fatal(err)
		}
		var actor struct {
			Proven bool            `json:"proven"`
			Act    json.RawMessage `json:"act"`
		}
		if err := json.Unmarshal(event.Actor, &actor); err != nil {
			t.Fatal(err)
		}
		if !actor.Proven || string(actor.Act) != row.act {
			t.Errorf("%s actor %s; want a proved actor with act %q", subject, event.Actor, row.act)
		}
	}
	const receipt = "notifications.dispatch.record.DEMO.coverage.project.dispatch_write_population_verified"
	stop := to.AddDate(0, 0, 1)
	box := New(deps)
	for _, day := range []struct {
		end   time.Time
		count int
	}{{to, 3}, {stop, 0}} {
		if _, err := box.writePopulationPass(ctx, unfenced{}, day.end); err != nil {
			t.Fatal(err)
		}
		wire, err := client.JS().GetLastMsg(bus.Stream, receipt)
		if err != nil {
			t.Fatal(err)
		}
		for _, private := range []string{"alice", "delegate", "DEMO-1", "DEMO-2", "DEMO-3", "May this proceed?", "Yes."} {
			if bytes.Contains(wire.Data, []byte(private)) {
				t.Fatalf("receipt exposed a member's actor, issue or text")
			}
		}
		capture = append(capture, captured{Subject: wire.Subject, Data: wire.Data})
		var envelope contracts.Envelope
		if err := json.Unmarshal(wire.Data, &envelope); err != nil {
			t.Fatal(err)
		}
		var record struct {
			Payload events.DispatchWritePopulation `json:"payload"`
		}
		if err := json.Unmarshal([]byte(envelope.Payload), &record); err != nil {
			t.Fatal(err)
		}
		if !record.Payload.CoveredTo.Equal(day.end) || record.Payload.EventCount != day.count {
			t.Fatalf("received %s count %d; want %s count %d", record.Payload.CoveredTo, record.Payload.EventCount, day.end, day.count)
		}
		t.Logf("received project=%s covered_to=%s event_count=%d population_sha256=%s actor_sha256=%s",
			project, day.end.UTC().Format(time.RFC3339), day.count, record.Payload.PopulationSHA256, record.Payload.ActorSHA256)
	}
	if dir := os.Getenv("LEGION_GO_JOB_ARTIFACTS"); dir != "" {
		path := filepath.Join(dir, "dispatch-write-population-nats.json")
		data, err := json.Marshal(capture)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
		t.Logf("captured %d exact stored NATS messages in %s", len(capture), path)
	}
}

func TestDispatchWritePopulationVisibilityWhileAReceiptIsInFlight(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	db := storetest.Open(t)
	client, _, _ := grantedNATS(t, "notifications.>", "_INBOX.>", "$JS.API.>", "$JS.ACK.>")
	broker := events.NewBroker()
	if _, err := db.Pool.Exec(ctx, `insert into projects (key, name, visibility, default_assignee)
		values ('DEMO', 'Public', 'public', 'ann')`); err != nil {
		t.Fatal(err)
	}
	var to time.Time
	if err := db.Pool.QueryRow(ctx, `select date_trunc('day', clock_timestamp(), 'UTC') - interval '1 day'`).Scan(&to); err != nil {
		t.Fatal(err)
	}
	seedCoverageBoundary(t, db, to.Add(-24*time.Hour))
	deps := Deps{Store: db, Publisher: client, Broker: broker, CoverageStore: db.Pool}
	observed, err := events.ObserveDispatchWritePopulation(ctx, db.Pool, events.NewHorizon(db.Pool), "DEMO", to)
	if err != nil {
		t.Fatal(err)
	}
	id, err := stageWritePopulation(ctx, deps, "DEMO", observed)
	if err != nil {
		t.Fatal(err)
	}
	var legacyPending bool
	if err := db.Pool.QueryRow(ctx, `select not settled from dispatch_write_population_receipts where event_id = $1`, id).Scan(&legacyPending); err != nil || legacyPending {
		t.Fatalf("the V1 sender sees the V2 receipt as pending: %t, %v", legacyPending, err)
	}
	legacy := deps
	legacy.CoverageStore = nil
	holding(t, legacy).scan(ctx, unfenced{})
	if row := readEventRow(t, db, id); row.publishedAt != nil || len(row.destinations) != 0 {
		t.Fatalf("generic outbox selected the pending receipt: %+v", row)
	}
	ack := make(chan error, 1)
	sent := make(chan error, 1)
	deps.Publisher = coveragePausedAck{Publisher: client, ack: ack, sent: sent}
	wait := make(chan error, 1)
	go func() {
		_, err := New(deps).sendWritePopulation(ctx, unfenced{}, writePopulationWork{id: id, project: "DEMO"})
		wait <- err
	}()
	if err := testwait.Receive(t, "NATS to acknowledge the actual send", sent); err != nil {
		t.Fatal(err)
	}
	_, err = db.Pool.Exec(ctx, `select key from projects where key = 'DEMO' for no key update nowait`)
	var blocked *pgconn.PgError
	if !errors.As(err, &blocked) || blocked.Code != "55P03" {
		t.Fatalf("the project lock while the receipt awaits acknowledgement = %v; want lock_not_available", err)
	}
	ack <- nil
	if err := testwait.Receive(t, "coverage send to settle", wait); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Pool.Exec(ctx, `update projects set visibility = 'private' where key = 'DEMO'`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Pool.Exec(ctx, `update dispatch_write_population_receipts set send_after = now() where event_id = $1`, id); err != nil {
		t.Fatal(err)
	}
	deps.Publisher = client
	if _, err := New(deps).sendWritePopulation(ctx, unfenced{}, writePopulationWork{id: id, project: "DEMO"}); err != nil {
		t.Fatal(err)
	}
	var refused *string
	if err := db.Pool.QueryRow(ctx, `select publish_error from events where id = $1`, id).Scan(&refused); err != nil {
		t.Fatal(err)
	}
	if refused == nil || *refused != "project is not public" {
		t.Fatalf("replay after privatization was not refused: %v", refused)
	}
	info, err := client.JS().StreamInfo(bus.Stream)
	if err != nil || info.State.Msgs != 1 {
		t.Fatalf("the stream did not retain exactly the one receipt accepted while public: %+v, %v", info, err)
	}
}

func TestDispatchWritePopulationInterruptedAttemptDoesNotPinTheNextHolder(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	db := storetest.Open(t)
	client, _, _ := grantedNATS(t, "notifications.>", "_INBOX.>", "$JS.API.>", "$JS.ACK.>")
	to := coverageToday(t, db)
	seedCoverageBoundary(t, db, to.Add(-24*time.Hour))
	if _, err := db.Pool.Exec(ctx, `insert into projects (key, name, default_assignee)
		values ('ALFA', 'First', 'ann'), ('ZEND', 'Last', 'ann')`); err != nil {
		t.Fatal(err)
	}
	block, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer block.Rollback(ctx)
	if _, err := block.Exec(ctx, `lock table projects in exclusive mode`); err != nil {
		t.Fatal(err)
	}
	deps := Deps{Store: db, Publisher: client, Broker: events.NewBroker(), CoverageStore: db.Pool}
	pass, cancel := context.WithCancel(ctx)
	defer cancel()
	ended := make(chan error, 1)
	go func() {
		_, err := New(deps).writePopulationPass(pass, unfenced{}, to)
		ended <- err
	}()
	waitFor(t, "the first attempt to be reserved before staging", func() bool {
		var reserved bool
		if err := db.Pool.QueryRow(ctx, `select exists (select from dispatch_write_population_attempts
			where project_key = 'ALFA' and covered_to = $1 and retry_at > now())`, to).Scan(&reserved); err != nil {
			t.Fatal(err)
		}
		return reserved
	})
	cancel()
	if err := testwait.Receive(t, "the interrupted coverage pass", ended); !errors.Is(err, context.Canceled) {
		t.Fatalf("attempt did not stop on interruption: %v", err)
	}
	if err := block.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	more, err := New(deps).writePopulationPass(ctx, unfenced{}, to)
	if err != nil || !more {
		t.Fatalf("next holder: more = %t, error = %v; want the interruption still backed off", more, err)
	}
	if _, err := client.JS().GetLastMsg(bus.Stream, coverageSubject("ALFA")); !errors.Is(err, nats.ErrMsgNotFound) {
		t.Fatalf("the interrupted attempt was not backed off: %v", err)
	}
	if _, err := client.JS().GetLastMsg(bus.Stream, coverageSubject("ZEND")); err != nil {
		t.Fatalf("the interrupted early key held up the next project: %v", err)
	}
}

func TestDispatchWritePopulationPassReachesProject129AfterARefusal(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	db := storetest.Open(t)
	client, _, _ := grantedNATS(t, "notifications.>", "_INBOX.>", "$JS.API.>", "$JS.ACK.>")
	to := coverageToday(t, db)
	seedCoverageBoundary(t, db, to.Add(-24*time.Hour))
	if _, err := db.Pool.Exec(ctx, `insert into projects (key, name, default_assignee)
		select 'S' || lpad(n::text, 3, '0'), 'Example', 'ann' from generate_series(1, 129) n`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Pool.Exec(ctx, `insert into events (project_key, seq, type, actor, payload, notify, created_at, published_at)
		values ('S001', 1, 'project.created', '{"kind":"system","id":"dispatch"}', '{"pending":true}', false, $1, now())`,
		to.Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	deps := Deps{Store: db, Publisher: client, Broker: events.NewBroker(), CoverageStore: db.Pool}
	more, err := New(deps).writePopulationPass(ctx, unfenced{}, to)
	if !more || !errors.Is(err, events.ErrWritePopulationPending) {
		t.Fatalf("first pass: more = %t, error = %v; want bounded progress despite a pending project", more, err)
	}
	if _, err := client.JS().GetLastMsg(bus.Stream, coverageSubject("S129")); !errors.Is(err, nats.ErrMsgNotFound) {
		t.Fatalf("the first pass reached beyond its limit: %v", err)
	}
	if _, err := db.Pool.Exec(ctx, `update events set payload = '{}' where project_key = 'S001'`); err != nil {
		t.Fatal(err)
	}
	more, err = New(deps).writePopulationPass(ctx, unfenced{}, to)
	if err != nil || !more {
		t.Fatalf("restarted pass: more = %t, error = %v; want the refused project still backed off", more, err)
	}
	if _, err := client.JS().GetLastMsg(bus.Stream, coverageSubject("S129")); err != nil {
		t.Fatalf("project 129 did not receive its receipt on the next pass: %v", err)
	}
	if _, err := client.JS().GetLastMsg(bus.Stream, coverageSubject("S001")); !errors.Is(err, nats.ErrMsgNotFound) {
		t.Fatalf("the first project's back-off did not survive restart: %v", err)
	}
	if _, err := db.Pool.Exec(ctx, `update dispatch_write_population_attempts set retry_at = now()
		where project_key = 'S001' and covered_to = $1`, to); err != nil {
		t.Fatal(err)
	}
	if _, err := New(deps).writePopulationPass(ctx, unfenced{}, to); err != nil {
		t.Fatal(err)
	}
	if _, err := client.JS().GetLastMsg(bus.Stream, coverageSubject("S001")); err != nil {
		t.Fatalf("the first project's receipt did not retry after back-off: %v", err)
	}
}

func TestDispatchWritePopulationBackfillsOnlyObservableClosedDaysAfterOutage(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	db := storetest.Open(t)
	client, _, _ := grantedNATS(t, "notifications.>", "_INBOX.>", "$JS.API.>", "$JS.ACK.>")
	to := coverageToday(t, db)
	seedCoverageBoundary(t, db, to.Add(-72*time.Hour))
	if _, err := db.Pool.Exec(ctx, `insert into projects (key, name, default_assignee) values ('DEMO', 'Public', 'ann')`); err != nil {
		t.Fatal(err)
	}
	deps := Deps{Store: db, Publisher: client, Broker: events.NewBroker(), CoverageStore: db.Pool}
	if _, err := New(deps).writePopulationPass(ctx, unfenced{}, to.Add(-48*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, err := New(deps).writePopulationPass(ctx, unfenced{}, to); err != nil {
		t.Fatal(err)
	}
	var recovered, total int
	if err := db.Pool.QueryRow(ctx, `select count(*) filter (
		where r.covered_to in ($1::timestamptz, $1 - interval '24 hours', $1 - interval '48 hours')
		   and e.published_at is not null), count(*)
		from dispatch_write_population_receipts r join events e on e.id = r.event_id
		where r.project_key = 'DEMO'`, to).Scan(&recovered, &total); err != nil {
		t.Fatal(err)
	}
	if recovered != 3 || total != 3 {
		t.Fatalf("published %d of the three observable closed days, staged %d total; want all three and no unavailable or open day", recovered, total)
	}
}

func TestDispatchWritePopulationSendBackoffDoesNotBlockAnotherProject(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	db := storetest.Open(t)
	client, _, _ := grantedNATS(t, coverageSubject("ZEND"), "_INBOX.>", "$JS.API.>", "$JS.ACK.>")
	to := coverageToday(t, db)
	seedCoverageBoundary(t, db, to.Add(-24*time.Hour))
	if _, err := db.Pool.Exec(ctx, `insert into projects (key, name, default_assignee)
		values ('DENY', 'Denied by the broker', 'ann'), ('ZEND', 'Allowed by the broker', 'ann')`); err != nil {
		t.Fatal(err)
	}
	deps := Deps{Store: db, Publisher: client, Broker: events.NewBroker(), CoverageStore: db.Pool}
	more, err := New(deps).writePopulationPass(ctx, unfenced{}, to)
	if err == nil || !more {
		t.Fatalf("pass with a denied receipt: more = %t, error = %v; want a held retry and an error", more, err)
	}
	if _, err := client.JS().GetLastMsg(bus.Stream, coverageSubject("ZEND")); err != nil {
		t.Fatalf("the healthy project's receipt did not pass the denied one: %v", err)
	}
	if _, err := New(deps).writePopulationPass(ctx, unfenced{}, to); err != nil {
		t.Fatalf("another holder retried the refused send before its back-off elapsed: %v", err)
	}
}

func TestDispatchWritePopulationResetBeforeStagingRefusesTheOldObservation(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	db := storetest.Open(t)
	to := coverageToday(t, db)
	oldest := seedCoverageBoundary(t, db, to.Add(-24*time.Hour))
	if _, err := db.Pool.Exec(ctx, `insert into projects (key, name, default_assignee) values ('DEMO', 'Public', 'ann')`); err != nil {
		t.Fatal(err)
	}
	deps := Deps{Store: db, Broker: events.NewBroker(), CoverageStore: db.Pool}
	observed, err := events.ObserveDispatchWritePopulation(ctx, db.Pool, events.NewHorizon(db.Pool), "DEMO", to)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Pool.Exec(ctx, `delete from events where id = $1`, oldest); err != nil {
		t.Fatal(err)
	}
	seedCoverageBoundary(t, db, to.Add(-time.Hour))
	if id, err := stageWritePopulation(ctx, deps, "DEMO", observed); id != 0 || !errors.Is(err, events.ErrWritePopulationPending) {
		t.Fatalf("staging after losing the source history: id = %d, error = %v; want refusal before recording a marker", id, err)
	}
	var staged int
	if err := db.Pool.QueryRow(ctx, `select count(*) from events where type = $1`, events.WritePopulationVerified).Scan(&staged); err != nil || staged != 0 {
		t.Fatalf("stale observation produced %d markers, %v; want none", staged, err)
	}
}

func TestDispatchWritePopulationResetBeforeSendDropsTheReceiptAndAllowsReplacement(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	db := storetest.Open(t)
	client, _, _ := grantedNATS(t, "notifications.>", "_INBOX.>", "$JS.API.>", "$JS.ACK.>")
	to := coverageToday(t, db)
	seedCoverageBoundary(t, db, to.Add(-24*time.Hour))
	head := seedCoverageBoundary(t, db, to.Add(-time.Hour))
	if _, err := db.Pool.Exec(ctx, `insert into projects (key, name, default_assignee) values ('DEMO', 'Public', 'ann')`); err != nil {
		t.Fatal(err)
	}
	deps := Deps{Store: db, Publisher: client, Broker: events.NewBroker(), CoverageStore: db.Pool}
	observed, err := events.ObserveDispatchWritePopulation(ctx, db.Pool, events.NewHorizon(db.Pool), "DEMO", to)
	if err != nil {
		t.Fatal(err)
	}
	id, err := stageWritePopulation(ctx, deps, "DEMO", observed)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Pool.Exec(ctx, `update events set created_at = $2 where id = $1`, head, to.Add(-2*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if dropped, err := New(deps).sendWritePopulation(ctx, unfenced{}, writePopulationWork{id: id, project: "DEMO"}); err != nil || !dropped {
		t.Fatalf("send after moving the source head: dropped = %t, error = %v", dropped, err)
	}
	if _, err := client.JS().GetLastMsg(bus.Stream, coverageSubject("DEMO")); !errors.Is(err, nats.ErrMsgNotFound) {
		t.Fatalf("the old observation reached the broker after its head moved: %v", err)
	}
	var dropped bool
	if err := db.Pool.QueryRow(ctx, `select published_at is null and publish_error is not null from events where id = $1`, id).Scan(&dropped); err != nil || !dropped {
		t.Fatalf("old marker %d dropped with publish_error: %t, %v", id, dropped, err)
	}
	if _, err := New(deps).writePopulationPass(ctx, unfenced{}, to); err != nil {
		t.Fatal(err)
	}
	var replacement int64
	if err := db.Pool.QueryRow(ctx, `select r.event_id from dispatch_write_population_receipts r join events e on e.id = r.event_id
		where r.project_key = 'DEMO' and r.covered_to = $1 and e.published_at is not null`, to).Scan(&replacement); err != nil || replacement == id {
		t.Fatalf("published replacement = %d, %v; want a new receipt for the same day, not %d", replacement, err, id)
	}
}

func TestDispatchWritePopulationSettlesPendingV1WithoutSendingIt(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	db := storetest.Open(t)
	client, _, _ := grantedNATS(t, "notifications.>", "_INBOX.>", "$JS.API.>", "$JS.ACK.>")
	to := coverageToday(t, db)
	seedCoverageBoundary(t, db, to.Add(-24*time.Hour))
	if _, err := db.Pool.Exec(ctx, `insert into projects (key, name, default_assignee) values ('DEMO', 'Public', 'ann')`); err != nil {
		t.Fatal(err)
	}
	broker := events.NewBroker()
	legacy := appendEvent(t, db, broker, model.Event{
		Type: events.WritePopulationVerified, Actor: model.Actor{Kind: "system", ID: "dispatch"},
		Payload: events.DispatchWritePopulationRecord{Pending: true},
	})
	observed, err := events.ObserveDispatchWritePopulation(ctx, db.Pool, events.NewHorizon(db.Pool), "DEMO", to)
	if err != nil {
		t.Fatal(err)
	}
	observed.SchemaVersion = 1
	if _, err := db.Pool.Exec(ctx, `insert into dispatch_write_population_receipts (event_id, project_key, covered_to, body)
		values ($1, 'DEMO', $2, $3)`, legacy.ID, to, observed); err != nil {
		t.Fatal(err)
	}
	deps := Deps{Store: db, Publisher: client, Broker: broker, CoverageStore: db.Pool}
	if _, err := New(deps).writePopulationPass(ctx, unfenced{}, to); err != nil {
		t.Fatal(err)
	}
	var skipped bool
	if err := db.Pool.QueryRow(ctx, `select published_at is null and publish_error is not null and payload = '{"pending":true}'
		from events where id = $1`, legacy.ID).Scan(&skipped); err != nil || !skipped {
		t.Fatalf("legacy marker %d settled without a send: %t, %v", legacy.ID, skipped, err)
	}
	info, err := client.JS().StreamInfo(bus.Stream)
	if err != nil || info.State.Msgs != 1 {
		t.Fatalf("want the broker to receive only the V2 replacement: %+v, %v", info, err)
	}
	msg, err := client.JS().GetLastMsg(bus.Stream, coverageSubject("DEMO"))
	if err != nil {
		t.Fatal(err)
	}
	var envelope contracts.Envelope
	if err := json.Unmarshal(msg.Data, &envelope); err != nil {
		t.Fatal(err)
	}
	if id := sourceEventID(t, envelope); id == legacy.ID || !bytes.Contains([]byte(envelope.Payload), []byte(`"schema_version":2`)) {
		t.Fatalf("want a V2 replacement with a different ID, got %d: %s", id, envelope.Payload)
	}
}

func coverageToday(t *testing.T, db *store.Store) time.Time {
	t.Helper()
	var to time.Time
	if err := db.Pool.QueryRow(t.Context(), `select date_trunc('day', clock_timestamp(), 'UTC')`).Scan(&to); err != nil {
		t.Fatal(err)
	}
	return to
}

func seedCoverageBoundary(t *testing.T, db *store.Store, at time.Time) int64 {
	t.Helper()
	var id int64
	if err := db.Pool.QueryRow(t.Context(), `insert into events (seq, type, actor, payload, notify, created_at, published_at)
		values (1, 'test.source', '{"kind":"system","id":"dispatch"}', '{}', false, $1, now()) returning id`, at).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

func coverageSubject(project string) string {
	return contracts.DispatchRecordSubject(project, "coverage", events.WritePopulationVerified)
}

type coveragePausedAck struct {
	Publisher
	ack  chan error
	sent chan error
}

func (p coveragePausedAck) WindowUntil(deadline func() time.Time) bus.Sender {
	return coverageAckWindow{Sender: p.Publisher.WindowUntil(deadline), ack: p.ack, sent: p.sent}
}

type coverageAckWindow struct {
	bus.Sender
	ack  <-chan error
	sent chan<- error
}

func (w coverageAckWindow) PublishAsync(item contracts.Envelope) <-chan error {
	answer := w.Sender.PublishAsync(item)
	go func() { w.sent <- <-answer }()
	return w.ack
}
