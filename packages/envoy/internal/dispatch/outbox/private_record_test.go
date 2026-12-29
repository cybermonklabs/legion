package outbox

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/dpopreplay"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/subjectnames"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/testnatsstream"
)

const recordGrantMachine = "record-publisher"

type privateRecordHub struct {
	server   *testnats.Granted
	admin    *natsgo.Conn
	seed     string
	key      string
	readers  []testnats.GrantedUser
	readerA  *natsgo.Conn
	readerB  *natsgo.Conn
	created  time.Time
	identity string
}

func recordServerGrant(p natsgrant.Permissions) testnats.Grant {
	return testnats.Grant{
		Publish:   testnats.GrantRules{Allow: p.Publish, Deny: p.PublishDeny},
		Subscribe: testnats.GrantRules{Allow: p.Subscribe, Deny: p.SubscribeDeny},
	}
}

func newPrivateRecordHub(t *testing.T, writer natsgrant.Permissions) *privateRecordHub {
	t.Helper()
	seed, key := testnats.User(t)
	aSeed, aKey := testnats.User(t)
	bSeed, bKey := testnats.User(t)
	a := natsgrant.Permissions{
		Publish:   []string{"record-reader.AA.control"},
		Subscribe: []string{"notifications.dispatch.>", "private.AA.notifications.>"},
	}
	b := natsgrant.Permissions{
		Publish:   []string{"record-reader.BB.control"},
		Subscribe: []string{"private.BB.notifications.>"},
	}
	readers := []testnats.GrantedUser{
		{Public: aKey, Grant: recordServerGrant(a)},
		{Public: bKey, Grant: recordServerGrant(b)},
	}
	users := append(slices.Clone(readers), testnats.GrantedUser{Public: key, Grant: recordServerGrant(writer)})
	server := testnats.StartGranted(t, users...)
	if _, err := testnatsstream.Provision([]string{server.AdminURL}, testnatsstream.Settings{}); err != nil {
		t.Fatal(err)
	}
	admin := testnats.Connect(t, server.AdminURL)
	t.Cleanup(admin.Close)
	js, err := admin.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	info, err := js.StreamInfo(bus.Stream)
	if err != nil {
		t.Fatal(err)
	}
	connect := func(seed string) *natsgo.Conn {
		t.Helper()
		conn, err := bus.Dial("record-reader", []string{server.URL()}, testnats.SeedOnly(seed))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(conn.Close)
		return conn
	}
	return &privateRecordHub{
		server:   server,
		admin:    admin,
		seed:     seed,
		key:      key,
		readers:  readers,
		readerA:  connect(aSeed),
		readerB:  connect(bSeed),
		created:  info.Created,
		identity: info.Config.Metadata[bus.StreamIDMetadataKey],
	}
}

func (h *privateRecordHub) publisher(t *testing.T) *bus.Client {
	t.Helper()
	client, err := bus.Connect(
		[]string{h.server.URL()},
		bus.WithName("dispatch-outbox"),
		bus.WithInboxPrefix(natsgrant.DispatchOutboxInbox(recordGrantMachine)),
		bus.WithEnvironment(testnats.SeedOnly(h.seed)),
	)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { bustest.Close(t, client) })
	return client
}

func (h *privateRecordHub) regrant(t *testing.T, writer natsgrant.Permissions) {
	t.Helper()
	h.server.Regrant(t, append(slices.Clone(h.readers), testnats.GrantedUser{Public: h.key, Grant: recordServerGrant(writer)})...)
}

func newPrivateRecordScene(t *testing.T) *laneScene {
	t.Helper()
	scene := newLaneScene(t)
	if _, err := scene.database.Pool.Exec(t.Context(), `update issues set key = 'TT-1' where key = 'T-1'`); err != nil {
		t.Fatal(err)
	}
	return scene
}

func seedRecordProjects(t *testing.T, database *store.Store) {
	t.Helper()
	if _, err := database.Pool.Exec(t.Context(), `
		insert into projects (key, name, default_assignee, visibility) values
		('AA', 'Public records', 'alice', 'public'), ('BB', 'Private records', 'alice', 'private');
		insert into issues (key, project_key, number, title, created_by, rank) values
		('AA-1', 'AA', 1, 'Public records', '{"kind":"user","id":"alice"}', 'U'),
		('BB-1', 'BB', 1, 'Private records', '{"kind":"user","id":"alice"}', 'U')
	`); err != nil {
		t.Fatal(err)
	}
}

type recordAPICaller struct {
	handler http.Handler
	proof   *ciphertokentest.Caller
	project string
}

func newRecordAPICaller(t *testing.T, database *store.Store, broker *events.Broker, project string) *recordAPICaller {
	t.Helper()
	if _, err := database.Pool.Exec(t.Context(), `
		insert into project_access (project_key, principal_kind, principal, added_by)
		values ($1, 'person', 'alice', '{"kind":"user","id":"alice"}')
	`, project); err != nil {
		t.Fatalf("grant the record caller access to %s: %v", project, err)
	}
	proof := ciphertokentest.NewCaller(t)
	tokens := ciphertokentest.NewStubBroker(t)
	tokens.Says("record-daemon-token", ciphertoken.Introspection{
		Active:       true,
		Session:      ciphertoken.LegionDaemonSessionPrefix + project,
		Person:       "alice",
		ProjectScope: ciphertoken.ProjectScopeNamed,
		Projects:     []string{project},
		Scope:        ciphertoken.ScopeLegionStatus,
		ExpiresAt:    time.Now().Add(time.Hour).Unix(),
		ValidFor:     new(int64(8)),
		ClientID:     ciphertoken.ExchangeClientID,
		Thumbprint:   proof.JKT(),
	})
	accountToken := filepath.Join(t.TempDir(), "account-token")
	if err := os.WriteFile(accountToken, []byte("record-introspection-account"), 0o600); err != nil {
		t.Fatal(err)
	}
	verifier, err := ciphertoken.New(ciphertoken.Options{
		BrokerURL: tokens.Server.URL,
		Account:   ciphertoken.NewAccountToken("DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE", accountToken),
		Origins:   []string{"https://dispatch.example"},
		Replay:    dpopreplay.NewDPoPProofs(database.Pool),
		Address:   auth.ForwardedAddress,
		WaitArm:   testwait.BoundArm(t),
	})
	if err != nil {
		t.Fatalf("record caller verifier: %v", err)
	}
	documents := docs.New(docs.Deps{Store: database, Events: broker, Origins: text.NewOrigins("https://dispatch.example"), Settle: 20 * time.Millisecond})
	t.Cleanup(func() {
		if err := documents.Shutdown(context.Background()); err != nil {
			t.Errorf("shut down the record document service: %v", err)
		}
	})
	people := peoplestore.NewPgPeopleStore(database.Pool, auth.SingleSigningKey("signing-key"), nil)
	deps, err := api.NewDeps(api.DepsInput{
		Store:             database,
		Identity:          identity.HeaderIdentity{People: people},
		IdentityDepsInput: api.IdentityDepsInput{BrokerTokens: verifier},
		ServerURL:         "https://dispatch.example",
		Docs:              documents,
		Events:            broker,
	})
	if err != nil {
		t.Fatalf("record API dependencies: %v", err)
	}
	mux := http.NewServeMux()
	background := api.Register(mux, t.Context(), deps)
	t.Cleanup(background.Wait)
	return &recordAPICaller{handler: mux, proof: proof, project: project}
}

func (c *recordAPICaller) write(t *testing.T, path string, body map[string]any) {
	t.Helper()
	body["actor"] = map[string]any{"kind": "session", "id": ciphertoken.LegionDaemonSessionPrefix + c.project}
	data, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("encode the write of %s: %v", path, err)
	}
	signed := c.proof.Signed(t, http.MethodPut, "https://dispatch.example"+path, "record-daemon-token")
	request := httptest.NewRequest(http.MethodPut, path, bytes.NewReader(data))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Authorization", signed.Header.Get("Authorization"))
	request.Header.Set("DPoP", signed.Header.Get("DPoP"))
	response := httptest.NewRecorder()
	c.handler.ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("write %s as the daemon of %s: status=%d body=%s, want 200", path, c.project, response.Code, response.Body.String())
	}
}

func writeRecordPair(t *testing.T, caller *recordAPICaller, issue string) {
	t.Helper()
	caller.write(t, "/api/v1/issues/"+issue+"/plans/"+uuid.NewString(), map[string]any{
		"generation": 1,
		"source":     "default",
		"tasks":      []map[string]any{{"id": "default", "steps": []string{"implementer", "tester"}}},
	})
	writeRecordStep(t, caller, issue)
}

func writeRecordStep(t *testing.T, caller *recordAPICaller, issue string) {
	t.Helper()
	caller.write(t, "/api/v1/issues/"+issue+"/steps/"+uuid.NewString(), map[string]any{
		"task":       "default",
		"step":       1,
		"kind":       "step",
		"role":       "tester",
		"type":       "testing",
		"generation": 1,
		"agent":      "record-test",
		"started_at": time.Date(2026, 11, 16, 10, 0, 0, 0, time.UTC),
	})
}

func privateRecordReceipts(t *testing.T, conn *natsgo.Conn, filters ...string) <-chan *natsgo.Msg {
	t.Helper()
	received := make(chan *natsgo.Msg, 32)
	for _, filter := range filters {
		if _, err := conn.ChanSubscribe(filter, received); err != nil {
			t.Fatal(err)
		}
	}
	flushSubscriber(t, conn)
	return received
}

func readPrivateRecordBarrier(t *testing.T, received <-chan *natsgo.Msg, barrier string) []*natsgo.Msg {
	t.Helper()
	ctx := testwait.Context(t)
	var messages []*natsgo.Msg
	for {
		select {
		case msg := <-received:
			if msg.Subject == barrier {
				return messages
			}
			messages = append(messages, msg)
		case <-ctx.Done():
			t.Fatalf("reader never received barrier %s: %v", barrier, ctx.Err())
		}
	}
}

func recordEnvelope(t *testing.T, data []byte) contracts.Envelope {
	t.Helper()
	var item contracts.Envelope
	if err := json.Unmarshal(data, &item); err != nil {
		t.Fatal(err)
	}
	return item
}

func privateRecordDependencyWake(t *testing.T, subject string, item contracts.Envelope) bool {
	t.Helper()
	if !strings.HasSuffix(subject, "."+report.TaskDependencyChangedEvent) {
		return false
	}
	var wake report.TaskDependencyWake
	if err := json.Unmarshal([]byte(item.Payload), &wake); err != nil {
		t.Fatal(err)
	}
	want, err := json.Marshal(report.TaskDependencyWake{
		ID: wake.ID, IssueKey: wake.IssueKey, Project: wake.Project, Type: report.TaskDependencyChangedEvent,
	})
	if err != nil {
		t.Fatal(err)
	}
	expected := "notifications.dispatch.issue." + wake.Project + "." + wake.IssueKey + "." + report.TaskDependencyChangedEvent
	if strings.HasPrefix(subject, "private.") {
		expected = "private." + wake.Project + "." + expected
	}
	if wake.ID == 0 || wake.IssueKey == "" || wake.Project == "" || item.Payload != string(want) || item.TraceID != item.EventID ||
		subject != expected ||
		item.Topic != subject || item.SourceEventID != strconv.FormatInt(wake.ID, 10) ||
		item.EventID != "dispatch-"+strconv.FormatInt(wake.ID, 10) ||
		item.DedupeKey != item.EventID+":dependency:"+wake.IssueKey {
		t.Fatalf("dependency wake on %s carries a record or lost its identity: %+v", subject, item)
	}
	return true
}

func privateRecordStreamMessages(t *testing.T, conn *natsgo.Conn, allowedWakes ...string) []*natsgo.RawStreamMsg {
	t.Helper()
	var records []*natsgo.RawStreamMsg
	for _, message := range streamMessages(t, conn) {
		if privateRecordDependencyWake(t, message.Subject, recordEnvelope(t, message.Data)) {
			if !slices.Contains(allowedWakes, message.Subject) {
				t.Fatalf("record stream received an unexpected dependency wake on %s", message.Subject)
			}
			continue
		}
		records = append(records, message)
	}
	return records
}

func privateRecordDestinations(record recordRow, subject, project, issue string) []string {
	destinations := []string{subject}
	if record.typ == model.PlanRecordedEventType {
		prefix := ""
		if strings.HasPrefix(subject, "private.") || subject == "" {
			prefix = "private." + project + "."
		}
		destinations = append(destinations, prefix+"notifications.dispatch.issue."+project+"."+issue+"."+report.TaskDependencyChangedEvent)
	}
	return destinations
}

func samePrivateRecordDestinations(got, want []string) bool {
	return slices.Equal(slices.Sorted(slices.Values(got)), slices.Sorted(slices.Values(want)))
}

func requireRecordIdentity(t *testing.T, item contracts.Envelope, row recordRow, project, issue, subject string) {
	t.Helper()
	id := "dispatch-" + strconv.FormatInt(row.id, 10)
	if item.Topic != subject || item.EventID != id || item.DedupeKey != id || item.SourceEventID != fmt.Sprint(row.id) {
		t.Fatalf("record %d on %s has topic %s, event %s, key %s, source %s", row.id, subject, item.Topic, item.EventID, item.DedupeKey, item.SourceEventID)
	}
	var carried struct {
		model.Event
		Quiet bool `json:"quiet"`
	}
	if err := json.Unmarshal([]byte(item.Payload), &carried); err != nil {
		t.Fatal(err)
	}
	if carried.ID != row.id || carried.Type != row.typ || carried.IssueKey == nil || *carried.IssueKey != issue ||
		carried.Project != project || carried.ProjectKey != nil || carried.Seq != 0 || carried.Notify || !carried.Quiet {
		t.Fatalf("record %d lost its quiet ownerless event identity: %+v", row.id, carried)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal([]byte(item.Payload), &fields); err != nil {
		t.Fatal(err)
	}
	if _, exposed := fields["visibility"]; exposed {
		t.Fatalf("record %d exposes routing visibility in the event", row.id)
	}
}

func assertReaderRecords(t *testing.T, messages []*natsgo.Msg, expected []recordRow, project, issue, prefix string) {
	t.Helper()
	want := map[int64]recordRow{}
	for _, row := range expected {
		want[row.id] = row
	}
	seen := map[int64]int{}
	for _, msg := range messages {
		item := recordEnvelope(t, msg.Data)
		if project == "AA" && (strings.Contains(msg.Subject, "BB") || strings.Contains(string(msg.Data), "BB")) {
			t.Fatalf("public record reader received private project identity on %s: %s", msg.Subject, msg.Data)
		}
		if privateRecordDependencyWake(t, msg.Subject, item) {
			id := sourceEventID(t, item)
			row, found := want[id]
			subject := prefix + "notifications.dispatch.issue." + project + "." + issue + "." + report.TaskDependencyChangedEvent
			if !found || row.typ != model.PlanRecordedEventType || msg.Subject != subject {
				t.Fatalf("reader of %s received an unexpected dependency wake on %s for %d", project, msg.Subject, id)
			}
			continue
		}
		id := sourceEventID(t, item)
		row, ok := want[id]
		if !ok {
			t.Fatalf("reader of %s received unexpected event %d on %s", project, id, msg.Subject)
		}
		seen[id]++
		subject := prefix + "notifications.dispatch.record." + project + "." + issue + "." + row.typ
		requireRecordIdentity(t, item, row, project, issue, subject)
	}
	for id := range want {
		if seen[id] != 1 {
			t.Fatalf("reader of %s received record %d %d times, want once", project, id, seen[id])
		}
	}
}

type publicRecordLeakPublisher struct {
	Publisher
}

type publicRecordLeakSender struct {
	bus.Sender
}

func (p publicRecordLeakPublisher) WindowUntil(deadline func() time.Time) bus.Sender {
	return publicRecordLeakSender{Sender: p.Publisher.WindowUntil(deadline)}
}

func publicRecordLeak(item contracts.Envelope) contracts.Envelope {
	item.Topic = strings.TrimPrefix(item.Topic, "private.BB.")
	return item
}

func (s publicRecordLeakSender) PublishAsync(item contracts.Envelope) <-chan error {
	return s.Sender.PublishAsync(publicRecordLeak(item))
}

func (s publicRecordLeakSender) PublishStoredAsync(_ string, item contracts.Envelope, msgID string) <-chan error {
	item = publicRecordLeak(item)
	return s.Sender.PublishStoredAsync(item.Topic, item, msgID)
}

func TestPrivateRecordSubjectsRespectProjectGrants(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	grant := natsgrant.Dispatch(recordGrantMachine)
	if len(grant.PublishDeny) == 0 {
		t.Fatal("production Dispatch grant dropped its publish denies")
	}
	if os.Getenv("LEGION_TEST_PRIVATE_RECORD_REMOVE_PUBLISH_ALLOW") == "1" {
		grant = withoutPrivateRecordPublish(t, grant)
	}
	hub := newPrivateRecordHub(t, grant)
	client := hub.publisher(t)
	a := privateRecordReceipts(t, hub.readerA, "notifications.dispatch.>", "private.AA.notifications.>")
	b := privateRecordReceipts(t, hub.readerB, "private.BB.notifications.>")
	database, broker := storetest.Open(t), events.NewBroker()
	seedRecordProjects(t, database)
	writeRecordPair(t, newRecordAPICaller(t, database, broker, "AA"), "AA-1")
	writeRecordPair(t, newRecordAPICaller(t, database, broker, "BB"), "BB-1")
	var publisher Publisher = client
	if os.Getenv("LEGION_TEST_PRIVATE_RECORD_PUBLIC_COPY") == "1" {
		publisher = publicRecordLeakPublisher{Publisher: client}
	}
	holding(t, Deps{Store: database, Publisher: publisher, Broker: broker}).scan(ctx, unfenced{})
	for _, issue := range []string{"AA-1", "BB-1"} {
		rows := recordRowsOf(t, database, issue)
		if len(rows) != 2 || rows[0].typ != model.PlanRecordedEventType || rows[1].typ != model.StepRecordedEventType {
			t.Fatalf("API writes of %s produced %+v, want a plan and a step", issue, rows)
		}
		for _, record := range rows {
			row := readEventRow(t, database, record.id)
			if row.publishedAt == nil || row.attempts != 0 {
				t.Fatalf("record %d was not delivered: %+v", record.id, row)
			}
		}
	}
	const aBarrier = "notifications.dispatch.project.AA.record_barrier"
	const bBarrier = "private.BB.notifications.dispatch.project.BB.record_barrier"
	for _, subject := range []string{aBarrier, bBarrier} {
		if err := hub.admin.Publish(subject, []byte("barrier")); err != nil {
			t.Fatal(err)
		}
	}
	flushSubscriber(t, hub.admin)
	publicMessages := readPrivateRecordBarrier(t, a, aBarrier)
	assertReaderRecords(t, publicMessages, recordRowsOf(t, database, "AA-1"), "AA", "AA-1", "")
	wakes := map[string]int{}
	for _, message := range publicMessages {
		if privateRecordDependencyWake(t, message.Subject, recordEnvelope(t, message.Data)) {
			wakes[message.Subject]++
		}
	}
	const publicWake = "notifications.dispatch.issue.AA.AA-1.workflow.task.dependency_changed"
	if len(wakes) != 1 || wakes[publicWake] != 1 {
		t.Fatalf("the public reader received dependency wakes %v, want only %s", wakes, publicWake)
	}
	privateMessages := readPrivateRecordBarrier(t, b, bBarrier)
	assertReaderRecords(t, privateMessages, recordRowsOf(t, database, "BB-1"), "BB", "BB-1", "private.BB.")
	privateWakes := 0
	for _, message := range privateMessages {
		if privateRecordDependencyWake(t, message.Subject, recordEnvelope(t, message.Data)) {
			if message.Subject != "private.BB.notifications.dispatch.issue.BB.BB-1.workflow.task.dependency_changed" {
				t.Fatalf("authorized reader received a wake on %s", message.Subject)
			}
			privateWakes++
		}
	}
	if privateWakes != 1 {
		t.Fatalf("authorized reader received %d private dependency wakes, want one", privateWakes)
	}
	counts := map[string]int{}
	for _, msg := range streamMessages(t, hub.admin) {
		if msg.Subject == aBarrier || msg.Subject == bBarrier {
			continue
		}
		counts[msg.Subject]++
	}
	for _, subject := range []string{
		"notifications.dispatch.record.AA.AA-1.plan.recorded",
		"notifications.dispatch.record.AA.AA-1.step.recorded",
		"private.BB.notifications.dispatch.record.BB.BB-1.plan.recorded",
		"private.BB.notifications.dispatch.record.BB.BB-1.step.recorded",
		"notifications.dispatch.issue.AA.AA-1.workflow.task.dependency_changed",
		"private.BB.notifications.dispatch.issue.BB.BB-1.workflow.task.dependency_changed",
	} {
		if counts[subject] != 1 {
			t.Fatalf("%s stores %d messages, want one", subject, counts[subject])
		}
		delete(counts, subject)
	}
	if len(counts) != 0 {
		t.Fatalf("the stream stores extra subjects, including any public private-project leak: %v", counts)
	}
	js, err := hub.admin.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	info, err := js.StreamInfo(bus.Stream)
	if err != nil || !info.Created.Equal(hub.created) || info.Config.Name != bus.Stream ||
		hub.identity == "" || info.Config.Metadata[bus.StreamIDMetadataKey] != hub.identity {
		t.Fatalf("the publisher replaced the owning writer's stream: %+v, %v", info, err)
	}
}

func withoutPrivateRecordPublish(t *testing.T, grant natsgrant.Permissions) natsgrant.Permissions {
	t.Helper()
	before := len(grant.Publish)
	grant.Publish = slices.DeleteFunc(slices.Clone(grant.Publish), func(subject string) bool {
		return strings.HasPrefix(subject, "private.") && bus.SubjectContains(subject, "private.BB.notifications.dispatch.record.BB.BB-1.plan.recorded")
	})
	if len(grant.Publish) != before-1 {
		t.Fatalf("removed %d writer permissions, want only the production private publish entry", before-len(grant.Publish))
	}
	return grant
}

func TestPrivateRecordPublisherDeniedRetriesWithProductionGrant(t *testing.T) {
	t.Parallel()
	for _, independent := range []bool{false, true} {
		name := "private publish permission removed"
		if independent {
			name = "one step denied does not hold the later plan"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			full := natsgrant.Dispatch(recordGrantMachine)
			denied := withoutPrivateRecordPublish(t, full)
			if independent {
				denied = natsgrant.Dispatch(recordGrantMachine)
				denied.PublishDeny = append(slices.Clone(denied.PublishDeny), "private.BB.notifications.dispatch.record.BB.BB-1.step.recorded")
			}
			hub := newPrivateRecordHub(t, denied)
			client := hub.publisher(t)
			database, broker := storetest.Open(t), events.NewBroker()
			seedRecordProjects(t, database)
			writeRecordPair(t, newRecordAPICaller(t, database, broker, "AA"), "AA-1")
			privateCaller := newRecordAPICaller(t, database, broker, "BB")
			writeRecordStep(t, privateCaller, "BB-1")
			privateCaller.write(t, "/api/v1/issues/BB-1/plans/"+uuid.NewString(), map[string]any{
				"generation": 1,
				"source":     "default",
				"tasks":      []map[string]any{{"id": "default", "steps": []string{"tester"}}},
			})
			var log lockedBuffer
			box := holding(t, Deps{Store: database, Publisher: client, Broker: broker, Logger: slog.New(slog.NewTextHandler(&log, nil))})
			box.scan(ctx, unfenced{})
			private := recordRowsOf(t, database, "BB-1")
			if len(private) != 2 || private[0].typ != model.StepRecordedEventType || private[1].typ != model.PlanRecordedEventType {
				t.Fatalf("API writes produced %+v, want the independent step before the plan", private)
			}
			for index, record := range private {
				row := readEventRow(t, database, record.id)
				if independent && index == 1 {
					if row.publishedAt == nil || row.attempts != 0 {
						t.Fatalf("the denied step held the later record of its issue: %+v", row)
					}
				} else if row.publishedAt != nil || row.attempts != 1 || row.nextAttempt == nil ||
					!slices.Equal(row.destinations, privateRecordDestinations(record, "", "BB", "BB-1")[1:]) {
					t.Fatalf("NATS-denied record %d was not left owed: %+v", record.id, row)
				}
			}
			for _, record := range recordRowsOf(t, database, "AA-1") {
				if row := readEventRow(t, database, record.id); row.publishedAt == nil || row.attempts != 0 {
					t.Fatalf("private denial stopped public control %d: %+v", record.id, row)
				}
			}
			if !strings.Contains(log.String(), "Permissions Violation for Publish") ||
				!strings.Contains(log.String(), "private.BB.notifications.dispatch.record.BB.BB-1.step.recorded") {
				t.Fatalf("the failed attempt did not report a broker denial of the private destination: %s", log.String())
			}
			hub.regrant(t, full)
			client = hub.publisher(t)
			if _, err := database.Pool.Exec(ctx, `update events set next_attempt_at = now() - interval '1 second' where published_at is null`); err != nil {
				t.Fatal(err)
			}
			holding(t, Deps{Store: database, Publisher: client, Broker: broker}).scan(ctx, unfenced{})
			for _, record := range private {
				want := privateRecordDestinations(record, "private.BB.notifications.dispatch.record.BB.BB-1."+record.typ, "BB", "BB-1")
				if row := readEventRow(t, database, record.id); row.publishedAt == nil || !samePrivateRecordDestinations(row.destinations, want) {
					t.Fatalf("record %d did not reach only its private destination on retry: %+v", record.id, row)
				}
			}
			counts := map[int64]int{}
			for _, msg := range privateRecordStreamMessages(t, hub.admin,
				"notifications.dispatch.issue.AA.AA-1.workflow.task.dependency_changed",
				"private.BB.notifications.dispatch.issue.BB.BB-1.workflow.task.dependency_changed") {
				item := recordEnvelope(t, msg.Data)
				counts[sourceEventID(t, item)]++
				if strings.Contains(msg.Subject, ".record.BB.") && !strings.HasPrefix(msg.Subject, "private.BB.") {
					t.Fatalf("private retry leaked %s", msg.Subject)
				}
			}
			for _, issue := range []string{"AA-1", "BB-1"} {
				for _, record := range recordRowsOf(t, database, issue) {
					if counts[record.id] != 1 {
						t.Fatalf("record %d was stored %d times", record.id, counts[record.id])
					}
				}
			}
		})
	}
}

func TestRecordEnvelopeRequiresExplicitVisibility(t *testing.T) {
	t.Parallel()
	event := model.Event{
		ID:       73,
		IssueKey: new("BB-1"),
		Project:  "BB",
		Type:     model.StepRecordedEventType,
		Actor:    model.Actor{Kind: "session", ID: "record-test"},
		Payload:  map[string]any{"issue": "BB-1"},
	}
	for _, tc := range []struct {
		visibility string
		subject    string
	}{
		{model.ProjectPublic, "notifications.dispatch.record.BB.BB-1.step.recorded"},
		{model.ProjectPrivate, "private.BB.notifications.dispatch.record.BB.BB-1.step.recorded"},
		{"", ""},
		{"unknown", ""},
	} {
		item, subjects, err := Envelope(event, "", tc.visibility)
		if tc.subject == "" {
			if err == nil || len(subjects) != 0 {
				t.Fatalf("visibility %q built %s on %v", tc.visibility, item.Topic, subjects)
			}
			continue
		}
		if err != nil || !slices.Equal(subjects, []string{tc.subject}) {
			t.Fatalf("visibility %q: item %+v, subjects %v, error %v", tc.visibility, item, subjects, err)
		}
		requireRecordIdentity(t, item, recordRow{id: 73, typ: model.StepRecordedEventType}, "BB", "BB-1", tc.subject)
	}
	if canonical := contracts.DispatchRecordSubject("BB", "BB-1", model.StepRecordedEventType); canonical != "notifications.dispatch.record.BB.BB-1.step.recorded" {
		t.Fatalf("canonical record builder changed its form: %s", canonical)
	}
}

func TestPrivateRecordSubjectsJoinTheOwnersTopicFamily(t *testing.T) {
	t.Parallel()
	for _, subject := range []string{
		"private.BB.notifications.dispatch.record.BB.BB-1.plan.recorded",
		"private.BB.notifications.dispatch.record.BB.BB-1.step.recorded",
	} {
		if got := destinationKey(subject); got != ownerTopicKey {
			t.Errorf("destinationKey(%q) = %q, want owner topic family", subject, got)
		}
		if got := subjectnames.OldForm(subject); got != subject {
			t.Errorf("OldForm(%q) = %q, want the private subject for the single and batch message IDs", subject, got)
		}
		event := &batchEvent{pendingEvent: pendingEvent{owner: recordLanePrefix + "73"}}
		send := &chainSend{event: event, dest: destination{subject: subject}}
		lane := &chain{sends: []*chainSend{send}}
		if run := laneRun(lane, DefaultLaneWindow); len(run) != 1 || run[0] != send {
			t.Fatalf("new private record's lane run = %+v, want its single send", run)
		}
		event.mayBeSent = true
		if run := laneRun(lane, DefaultLaneWindow); len(run) != 0 {
			t.Fatalf("possibly sent private record entered a fast run: %+v", run)
		}
	}
	for _, subject := range []string{
		"private.AA.notifications.dispatch.record.BB.BB-1.plan.recorded",
		"private.*.notifications.dispatch.record.BB.BB-1.plan.recorded",
		"private.BB.notifications.dispatch.record.BB.BB-1.result.recorded",
		"private.BB.notifications.dispatch.record.BB.BB-1.plan.recorded.extra",
	} {
		if got := destinationKey(subject); got == ownerTopicKey {
			t.Errorf("malformed or non-record destination %q entered the record owner family", subject)
		}
	}
}

func TestRecordWithMissingStoredVisibilityIsRetriedWithoutPublication(t *testing.T) {
	t.Parallel()
	database, broker := storetest.Open(t), events.NewBroker()
	seedIssue(t, database, recordIssueKey, nil)
	writeRecordPair(t, newRecordAPICaller(t, database, broker, "TT"), recordIssueKey)
	if _, err := database.Pool.Exec(t.Context(), `alter table projects alter column visibility drop not null; update projects set visibility = null`); err != nil {
		t.Fatal(err)
	}
	publisher := &recordingPublisher{}
	holding(t, Deps{Store: database, Publisher: publisher, Broker: broker}).scan(t.Context(), unfenced{})
	for _, record := range recordRowsOf(t, database, recordIssueKey) {
		row := readEventRow(t, database, record.id)
		if row.publishedAt != nil || row.attempts != 1 || row.nextAttempt == nil || len(row.destinations) != 0 {
			t.Fatalf("record %d without stored visibility was not left owed: %+v", record.id, row)
		}
	}
	if items := publisher.all(); len(items) != 0 {
		t.Fatalf("missing visibility fell back to a publication: %+v", items)
	}
}

func TestPendingRecordRetriesSelectTheCurrentPrivateDestination(t *testing.T) {
	t.Parallel()
	for _, history := range []string{"no public copy", "stored public copy with lost completion", "retained public acknowledgement"} {
		t.Run(history, func(t *testing.T) {
			t.Parallel()
			scene := newPrivateRecordScene(t)
			writeRecordPair(t, newRecordAPICaller(t, scene.database, scene.broker, "TT"), "TT-1")
			records := recordRowsOf(t, scene.database, "TT-1")
			pending, stopped, err := readRows(t.Context(), scene.outbox.deps, scene.outbox.instance, []string{})
			if err != nil || stopped || len(pending) != 2 {
				t.Fatalf("read public records: %+v, stopped %t, error %v", pending, stopped, err)
			}
			publicItems := map[int64]contracts.Envelope{}
			for _, row := range pending {
				if row.owner != recordLanePrefix+fmt.Sprint(row.event.ID) || row.event.IssueKey != nil || row.event.Project != "" || row.event.ProjectKey != nil {
					t.Fatalf("record changed owner lane or model event: %+v", row)
				}
				item, err := envelope(row.event, row.slug, row.record)
				if err != nil || !strings.HasPrefix(item.Topic, "notifications.dispatch.record.TT.TT-1.") {
					t.Fatalf("initial public selection: %+v, %v", item, err)
				}
				publicItems[row.event.ID] = item
				if history == "stored public copy with lost completion" {
					if err := scene.client.PublishStoredAs(t.Context(), item.Topic, item, bus.StoredMsgID(item)); err != nil {
						t.Fatal(err)
					}
				}
			}
			if history == "retained public acknowledgement" {
				scene.scan(t).await(t)
			}
			if _, err := scene.database.Pool.Exec(t.Context(), `
				update events set published_at = null, attempt_count = 1, next_attempt_at = now() - interval '1 second';
				update projects set visibility = 'private' where key = 'TT'
			`); err != nil {
				t.Fatal(err)
			}
			scene.scan(t).await(t)
			counts := map[string]int{}
			allowedWakes := []string{"private.TT.notifications.dispatch.issue.TT.TT-1.workflow.task.dependency_changed"}
			if history == "retained public acknowledgement" {
				allowedWakes = append(allowedWakes, "notifications.dispatch.issue.TT.TT-1.workflow.task.dependency_changed")
			}
			for _, message := range privateRecordStreamMessages(t, scene.conn, allowedWakes...) {
				item := recordEnvelope(t, message.Data)
				id := sourceEventID(t, item)
				counts[message.Subject]++
				if !strings.HasPrefix(message.Subject, "private.TT.") {
					continue
				}
				public := publicItems[id]
				want := public
				want.Topic = "private.TT." + public.Topic
				if !reflect.DeepEqual(item, want) {
					t.Fatalf("retry changed envelope identity or payload: got %+v, want %+v", item, want)
				}
				if got := message.Header.Get(natsgo.MsgIdHdr); got != bus.StoredMsgID(item) {
					t.Fatalf("private record %d is stored under ID %q, want %q", id, got, bus.StoredMsgID(item))
				}
			}
			for _, record := range records {
				public := publicItems[record.id].Topic
				private := "private.TT." + public
				wantPublic := 1
				if history == "no public copy" {
					wantPublic = 0
				}
				if counts[public] != wantPublic || counts[private] != 1 {
					t.Fatalf("record %d stored public=%d private=%d, want public=%d private=1", record.id, counts[public], counts[private], wantPublic)
				}
				row := readEventRow(t, scene.database, record.id)
				wantDestinations := privateRecordDestinations(record, private, "TT", "TT-1")
				if history == "retained public acknowledgement" {
					wantDestinations = append(privateRecordDestinations(record, public, "TT", "TT-1"), private)
					if record.typ == model.PlanRecordedEventType {
						wantDestinations = slices.DeleteFunc(wantDestinations, func(subject string) bool {
							return strings.HasPrefix(subject, "private.") && strings.HasSuffix(subject, "."+report.TaskDependencyChangedEvent)
						})
					}
				}
				if row.publishedAt == nil || !samePrivateRecordDestinations(row.destinations, wantDestinations) {
					t.Fatalf("record %d accepted a stale acknowledgement or lost history: %+v", record.id, row)
				}
			}
			batches, singles := scene.publisher.snapshot()
			if len(batches) != 0 {
				t.Fatalf("records, each alone on its lane, used %d fast batches", len(batches))
			}
			privateSends := 0
			for _, item := range singles {
				if strings.HasPrefix(item.Topic, "private.TT.") {
					privateSends++
				}
			}
			wantPrivateSends := 2
			if history != "retained public acknowledgement" {
				wantPrivateSends++
			}
			if privateSends != wantPrivateSends {
				t.Fatalf("retry sent %d private envelopes, want %d records and outstanding wakes", privateSends, wantPrivateSends)
			}
		})
	}
}

func TestNewRecordsAfterVisibilityChangeArePrivateWithoutRewritingHistory(t *testing.T) {
	t.Parallel()
	scene := newPrivateRecordScene(t)
	caller := newRecordAPICaller(t, scene.database, scene.broker, "TT")
	writeRecordPair(t, caller, "TT-1")
	scene.scan(t).await(t)
	old := privateRecordStreamMessages(t, scene.conn, "notifications.dispatch.issue.TT.TT-1.workflow.task.dependency_changed")
	if _, err := scene.database.Pool.Exec(t.Context(), `update projects set visibility = 'private' where key = 'TT'`); err != nil {
		t.Fatal(err)
	}
	writeRecordPair(t, caller, "TT-1")
	scene.scan(t).await(t)
	messages := privateRecordStreamMessages(t, scene.conn,
		"notifications.dispatch.issue.TT.TT-1.workflow.task.dependency_changed",
		"private.TT.notifications.dispatch.issue.TT.TT-1.workflow.task.dependency_changed")
	if len(old) != 2 || len(messages) != 4 {
		t.Fatalf("history holds %d then %d messages, want two public followed by two private", len(old), len(messages))
	}
	for index, previous := range old {
		if !reflect.DeepEqual(messages[index], previous) || strings.HasPrefix(previous.Subject, "private.") {
			t.Fatalf("completed public record changed: before %+v, after %+v", previous, messages[index])
		}
		id := sourceEventID(t, recordEnvelope(t, previous.Data))
		record := recordRow{typ: strings.TrimPrefix(previous.Subject, "notifications.dispatch.record.TT.TT-1.")}
		if row := readEventRow(t, scene.database, id); row.publishedAt == nil ||
			!samePrivateRecordDestinations(row.destinations, privateRecordDestinations(record, previous.Subject, "TT", "TT-1")) {
			t.Fatalf("old completion changed: %+v", row)
		}
	}
	newMessages := map[int64]*natsgo.RawStreamMsg{}
	for _, message := range messages[2:] {
		newMessages[sourceEventID(t, recordEnvelope(t, message.Data))] = message
	}
	for _, record := range recordRowsOf(t, scene.database, "TT-1")[2:] {
		message := newMessages[record.id]
		if message == nil {
			t.Fatalf("new record %d is absent from the stream", record.id)
		}
		want := "private.TT.notifications.dispatch.record.TT.TT-1." + record.typ
		if message.Subject != want {
			t.Fatalf("new record %d stored on %s, want %s alone", record.id, message.Subject, want)
		}
		requireRecordIdentity(t, recordEnvelope(t, message.Data), record, "TT", "TT-1", want)
	}
}

func TestPrivateOversizedPlanGoesOutAsItsStandInOnItsPrivateSubjectAlone(t *testing.T) {
	t.Parallel()
	scene := newPrivateRecordScene(t)
	if _, err := scene.database.Pool.Exec(t.Context(), `update projects set visibility = 'private' where key = 'TT'`); err != nil {
		t.Fatal(err)
	}
	tasks := make([]model.PlanTask, 25_000)
	for index := range tasks {
		tasks[index] = model.PlanTask{ID: fmt.Sprintf("task-%05d", index), Steps: []string{"implement", "test", "review"}}
	}
	plan := model.PlanRecordedEventPayload{
		PlanRecord: model.PlanRecord{ID: uuid.NewString(), Issue: "TT-1", Generation: 1, Source: "default", Tasks: tasks},
		Changed:    []string{"tasks"},
	}
	data, err := json.Marshal(plan)
	if err != nil {
		t.Fatal(err)
	}
	if int64(len(data)) <= scene.conn.MaxPayload() {
		t.Fatalf("plan of %d bytes fits the server's payload limit", len(data))
	}
	event := appendEvent(t, scene.database, scene.broker, model.Event{
		Type:    model.PlanRecordedEventType,
		Actor:   model.Actor{Kind: "session", ID: "record-test"},
		Payload: plan,
	})
	rows := recordRowsOf(t, scene.database, "TT-1")
	scene.scan(t).await(t)
	messages := privateRecordStreamMessages(t, scene.conn, "private.TT.notifications.dispatch.issue.TT.TT-1.workflow.task.dependency_changed")
	if len(messages) != 1 {
		t.Fatalf("oversized plan stored %d copies, want only its private stand-in", len(messages))
	}
	message := messages[0]
	const subject = "private.TT.notifications.dispatch.record.TT.TT-1.plan.recorded"
	item := recordEnvelope(t, message.Data)
	requireRecordIdentity(t, item, rows[0], "TT", "TT-1", subject)
	if message.Subject != subject || message.Header.Get(natsgo.MsgIdHdr) != bus.StoredMsgID(item) {
		t.Fatalf("stand-in changed destination or message ID: %+v", message)
	}
	var carried struct {
		Payload map[string]any `json:"payload"`
	}
	if err := json.Unmarshal([]byte(item.Payload), &carried); err != nil {
		t.Fatal(err)
	}
	if carried.Payload["payload_omitted"] != true || carried.Payload["id"] != plan.ID || carried.Payload["issue"] != "TT-1" || carried.Payload["tasks"] != nil {
		t.Fatalf("private stand-in lost its identity or kept oversized tasks: %+v", carried.Payload)
	}
	var storedTasks int
	if err := scene.database.Pool.QueryRow(t.Context(), `select jsonb_array_length(payload -> 'tasks') from events where id = $1`, event.ID).Scan(&storedTasks); err != nil {
		t.Fatal(err)
	}
	if storedTasks != len(tasks) {
		t.Fatalf("stand-in rewrote the stored plan to %d tasks", storedTasks)
	}
	writeRecordStep(t, newRecordAPICaller(t, scene.database, scene.broker, "TT"), "TT-1")
	scene.scan(t).await(t)
	if messages := privateRecordStreamMessages(t, scene.conn, "private.TT.notifications.dispatch.issue.TT.TT-1.workflow.task.dependency_changed"); len(messages) != 2 || messages[1].Subject != "private.TT.notifications.dispatch.record.TT.TT-1.step.recorded" {
		t.Fatalf("stand-in held or leaked the later record: %+v", messages)
	}
}

func TestRecordBatchSelectedBeforeVisibilityChangeMayFinishOnItsPublicSubject(t *testing.T) {
	t.Parallel()
	scene := newPrivateRecordScene(t)
	writeRecordPair(t, newRecordAPICaller(t, scene.database, scene.broker, "TT"), "TT-1")
	pending, stopped, err := readRows(t.Context(), scene.outbox.deps, scene.outbox.instance, []string{})
	if err != nil || stopped || len(pending) != 2 {
		t.Fatalf("read the public record batch: rows=%d stopped=%t error=%v", len(pending), stopped, err)
	}
	if _, err := scene.database.Pool.Exec(t.Context(), `update projects set visibility = 'private' where key = 'TT'`); err != nil {
		t.Fatal(err)
	}
	if _, err := publishBatch(t.Context(), scene.outbox.deps, unfenced{}, scene.outbox.instance, pending, false); err != nil {
		t.Fatal(err)
	}
	messages := privateRecordStreamMessages(t, scene.conn, "private.TT.notifications.dispatch.issue.TT.TT-1.workflow.task.dependency_changed")
	if len(messages) != 2 {
		t.Fatalf("the already-selected batch stored %d messages, want its two public records", len(messages))
	}
	for _, message := range messages {
		if !strings.HasPrefix(message.Subject, "notifications.dispatch.record.TT.TT-1.") {
			t.Fatalf("an already-selected destination was rewritten after the read: %s", message.Subject)
		}
		id := sourceEventID(t, recordEnvelope(t, message.Data))
		record := recordRow{typ: strings.TrimPrefix(message.Subject, "notifications.dispatch.record.TT.TT-1.")}
		want := []string{message.Subject}
		if record.typ == model.PlanRecordedEventType {
			want = append(want, "private.TT.notifications.dispatch.issue.TT.TT-1.workflow.task.dependency_changed")
		}
		if row := readEventRow(t, scene.database, id); row.publishedAt == nil ||
			!samePrivateRecordDestinations(row.destinations, want) {
			t.Fatalf("record %d was not completed on its selected subject: %+v", id, row)
		}
	}
}

func TestNewPrivateRecordsAreStoredOnceUnderTheMessageIDOfTheirPrivateSubject(t *testing.T) {
	t.Parallel()
	scene := newPrivateRecordScene(t)
	if _, err := scene.database.Pool.Exec(t.Context(), `update projects set visibility = 'private' where key = 'TT'`); err != nil {
		t.Fatal(err)
	}
	writeRecordPair(t, newRecordAPICaller(t, scene.database, scene.broker, "TT"), "TT-1")
	scene.scan(t).await(t)
	messages := privateRecordStreamMessages(t, scene.conn, "private.TT.notifications.dispatch.issue.TT.TT-1.workflow.task.dependency_changed")
	if len(messages) != 2 {
		t.Fatalf("new private records stored %d messages, want one each", len(messages))
	}
	for _, message := range messages {
		item := recordEnvelope(t, message.Data)
		id := sourceEventID(t, item)
		if !strings.HasPrefix(message.Subject, "private.TT.notifications.dispatch.record.TT.TT-1.") ||
			message.Header.Get(natsgo.MsgIdHdr) != bus.StoredMsgID(item) {
			t.Fatalf("new private record %d is not stored under its private subject's message ID: %+v", id, message)
		}
	}
}
