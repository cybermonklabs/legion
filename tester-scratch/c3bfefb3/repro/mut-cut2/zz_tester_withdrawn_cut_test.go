package main

import (
	"fmt"
	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"net/http"
	"slices"
	"testing"
	"time"
)

func TestTesterAGrantWithdrawnMidScanThenAReconnectSendsNothingMore(t *testing.T) {
	t.Parallel()
	const machine, host, role, holder = "outbox-withdrawn-then-cut", "withdrawn-cut-host", "reviewer", "withdrawn-cut-holder"
	const marker = "withdrawn-then-cut-marker"
	server, seed, regrant := outboxInboxServer(t, machine, true)
	admin := bustest.Fixture(testnats.Connect(t, server.AdminURL, natsgo.CustomInboxPrefix("_TEST_ADMIN")))
	t.Cleanup(admin.Close)
	seedRoleHolder(t, admin, holder, host, role)
	database, broker := storetest.Open(t), events.NewBroker()
	seedIssues(t, database,
		`insert into projects (key, name, default_assignee) values ('TT', 'Test', 'alice')`,
		`insert into issues (key, project_key, number, title, route, created_by, rank) values ('T-1', 'TT', 1, 'Routed issue', 'role:`+role+`', '{"kind":"user","id":"alice"}', 'U')`,
		`insert into issues (key, project_key, number, title, created_by, rank) values ('T-2', 'TT', 2, 'Other issue', '{"kind":"user","id":"alice"}', 'V')`,
	)
	proxy := testnats.StartProxy(t, server.URL())
	path := dialOutboxAs(t, proxy.URL(), seed, machine, bus.WithPublishAcknowledgementClock(answeredAcknowledgements{}))
	awaitReplyPath(t, path, "the outbox's reply path confirmed", confirmedAndOpen)
	runOutboxOn(t, path, sharedClientAs(t, server.URL(), seed), database, broker, 1)

	firstAnswers := []*testnats.Withheld{proxy.WithholdPublishAck(bus.Stream, 1), proxy.WithholdPublishAck(bus.Stream, 2)}
	for _, held := range firstAnswers {
		t.Cleanup(held.Drop)
	}
	issues := []string{"T-1", "T-2"}
	const perLane = 3
	written := make([]model.Event, 0, len(issues)*perLane)
	for _, issue := range issues {
		for i := range perLane {
			actor := model.Actor{Kind: "session", ID: "outbox-writer"}
			if issue == "T-1" && i == 1 {
				actor = model.Actor{Kind: "user", ID: "alice"}
			}
			written = append(written, model.Event{IssueKey: new(issue), Type: "message.created", Actor: actor,
				Payload: model.Message{ID: fmt.Sprintf("%s-withdrawn-%02d", issue, i), IssueKey: new(issue), Body: fmt.Sprintf("%s %02d %s", issue, i, marker)}})
		}
	}
	appendEvents(t, database, broker, written)
	committed := map[string][]model.Event{}
	for i, issue := range issues {
		committed[issue] = written[i*perLane : (i+1)*perLane]
	}
	for _, held := range firstAnswers {
		testwait.Receive(t, "the stream's answer to a lane's first send held at the proxy", held.Held())
	}
	later := proxy.Withhold("", marker)
	t.Cleanup(later.Drop)

	regrant(false)
	awaitReplyPath(t, path, "the reply path's refusal once the row is withdrawn", func(status bus.ReplyPathStatus, _ bool) bool {
		return status.State == bus.ReplyRefused
	})
	refusedLife := newestOutboxConnection(t, server)
	proxy.Cut()
	awaitReplyPath(t, path, "the refused connection lost", func(status bus.ReplyPathStatus, _ bool) bool { return !status.Up })
	proxy.Restore()
	awaitReplyPath(t, path, "the inbox refused again on the next connection", func(status bus.ReplyPathStatus, _ bool) bool {
		return status.Up && status.State == bus.ReplyRefused
	})
	if again := newestOutboxConnection(t, server); again == refusedLife {
		t.Fatalf("setup: the outbox's connection %d did not connect again", again)
	}
	for _, held := range firstAnswers {
		held.Release()
	}
	for range 40 {
		code, health := healthOf(t, database, path)
		if code != http.StatusOK || health["ok"] != true || health["outbox_inbox_refused"] == nil {
			t.Fatalf("/healthz after the reconnect = %d %v, want 200, ok and the refusal named", code, health)
		}
		time.Sleep(100 * time.Millisecond)
	}
	if left := unsentEvents(t, database); left != len(written) {
		t.Fatalf("%d events unsent while the inbox is refused, want all %d", left, len(written))
	}
	if sent := later.Count(); sent != 0 {
		t.Fatalf("%d sends of the lanes reached the proxy after the reply path read the withdrawal, want none", sent)
	}
	later.Drop()

	regrant(true)
	awaitReplyPath(t, path, "the reply path connected again and confirmed", confirmedAndOpen)
	if now := newestOutboxConnection(t, server); now <= refusedLife {
		t.Fatalf("the reply path's fence opened on connection %d, the one whose subscription the server refused; want a new connection first", now)
	}
	testwait.Until(t, "every event sent", func() (int, bool) { left := unsentEvents(t, database); return left, left == 0 })
	for issue, written := range committed {
		requireStoredOnceInOrder(t, server.AdminURL, issue, written)
	}
	agent := contracts.LegacyAgentSubject(holder)
	if stored := streamBySubject(t, server.AdminURL); !slices.Equal(stored[agent], []string{fmt.Sprint(committed["T-1"][1].ID)}) {
		t.Fatalf("%s holds %v, want event %d's role forward once", agent, stored[agent], committed["T-1"][1].ID)
	}
}
