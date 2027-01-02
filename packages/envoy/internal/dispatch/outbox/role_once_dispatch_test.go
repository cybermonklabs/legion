package outbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	dispatchenvoy "github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/rolesend"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/legionclaim"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/roleresolution"
)

type onceDeployment struct {
	Database      string `json:"database"`
	Hub           string `json:"hub"`
	HubToken      string `json:"hub_token"`
	Listener      string `json:"listener"`
	ListenerToken string `json:"listener_token"`
	ByLookup      bool   `json:"by_lookup"`
}

type onceDatabase struct {
	*oncePrograms
	store      *store.Store
	deployment onceDeployment
}

func (p *oncePrograms) openDatabase(t *testing.T) *onceDatabase {
	t.Helper()
	p.databases++
	d := &onceDatabase{oncePrograms: p, store: storetest.Open(t)}
	d.deployment = onceDeployment{
		Database: d.store.Pool.Config().ConnString(), Hub: p.hub, HubToken: p.tokenFile(t, dispatchAccount, hubAudience, ""),
		Listener: p.listener.URL, ListenerToken: p.tokenFile(t, dispatchAccount, listenerAudience, ""),
		ByLookup: p.recipientsByLookup,
	}
	d.exec(t, `insert into projects (key, name, default_assignee) values ($1, 'Test', 'alice')`, onceProject)
	d.exec(t, `select setval(pg_get_serial_sequence('events', 'id'), $1)`, 1000*p.databases)
	return d
}

func (p *oncePrograms) admitControllerDelivery(t *testing.T) {
	t.Helper()
	gate := store.NewControllerDeliveryGate(storetest.Open(t).Pool)
	noError(t, "initialize the controller delivery gate", gate.Initialize(testwait.Context(t), nil))
	sub, err := p.stream.ServeControllerDelivery(context.Background(), func(ctx context.Context, operation string, data []byte) envoybustest.ControllerDeliveryAnswer {
		switch operation {
		case envoybustest.ControllerDeliveryStateOperation:
			return onceAdmission(data, func(req envoybustest.ControllerDeliveryStateRequest) (any, error) {
				return gate.State(ctx, req.SessionID)
			})
		case envoybustest.ControllerDeliveryReserveOperation:
			return onceAdmission(data, func(req envoybustest.ControllerDeliveryReserveRequest) (any, error) {
				return struct{}{}, gate.Reserve(ctx, req.SessionID, req.Epoch, req.Permit)
			})
		case envoybustest.ControllerDeliveryFinishOperation:
			return onceAdmission(data, func(req envoybustest.ControllerDeliveryFinishRequest) (any, error) {
				return struct{}{}, gate.FinishReservation(ctx, req.Permit, req.Result)
			})
		case envoybustest.ControllerDeliveryBatchReserveOperation:
			return onceAdmission(data, func(req envoybustest.ControllerDeliveryBatchReserveRequest) (any, error) {
				return gate.ReserveBatch(ctx, req.Reservations)
			})
		case envoybustest.ControllerDeliveryBatchFinishOperation:
			return onceAdmission(data, func(req envoybustest.ControllerDeliveryBatchFinishRequest) (any, error) {
				return struct{}{}, gate.FinishBatch(ctx, req.Results)
			})
		}
		return envoybustest.ControllerDeliveryAnswer{Error: "unknown controller delivery operation"}
	})
	noError(t, "serve the controller delivery admission", err)
	t.Cleanup(func() { _ = sub.Unsubscribe() })
	noError(t, "flush the controller delivery admission's subscription", p.stream.Connection().FlushWithContext(testwait.Context(t)))
}

func onceAdmission[Request any](data []byte, run func(Request) (any, error)) envoybustest.ControllerDeliveryAnswer {
	var req Request
	if err := json.Unmarshal(data, &req); err != nil {
		return envoybustest.ControllerDeliveryAnswer{Error: "invalid controller delivery request"}
	}
	value, err := run(req)
	if err != nil {
		answer := envoybustest.ControllerDeliveryAnswer{Error: err.Error()}
		if errors.Is(err, store.ErrControllerDeliveryMember) {
			answer.Code = "ineligible"
		}
		return answer
	}
	encoded, err := json.Marshal(value)
	if err != nil {
		return envoybustest.ControllerDeliveryAnswer{Error: "cannot encode controller delivery result"}
	}
	return envoybustest.ControllerDeliveryAnswer{Value: encoded}
}

func (d *onceDatabase) exec(t *testing.T, statement string, args ...any) {
	t.Helper()
	if _, err := d.store.Pool.Exec(t.Context(), statement, args...); err != nil {
		t.Errorf("%s: %v", statement, err)
	}
}

type onceIssue struct{ key, role, other string }

func (d *onceDatabase) issue(t *testing.T) onceIssue {
	t.Helper()
	d.issues++
	key := fmt.Sprintf("%s-%d", onceProject, d.issues)
	d.exec(t, `insert into issues (key, project_key, number, title, created_by, rank) values ($1, $2, $3, 'An issue', '{"kind":"user","id":"alice"}', 'U')`,
		key, onceProject, d.issues)
	return onceIssue{key: key, role: legionclaim.RoleToken("tt", key, "planner"), other: legionclaim.RoleToken("tt", key, "reviewer")}
}

func (d *onceDatabase) route(t *testing.T, issue onceIssue, role string) {
	t.Helper()
	d.exec(t, `update issues set route = $1 where key = $2`, "role:"+role, issue.key)
}

func (d *onceDatabase) age(t *testing.T, comment string) {
	t.Helper()
	d.exec(t, `update delivery_intents set created_at = created_at - interval '72 hours', first_tried_at = first_tried_at - interval '72 hours' where post_id = $1`, comment)
	d.exec(t, `update comment_deliveries set created_at = created_at - interval '72 hours' where comment_id = $1`, comment)
}

type onceDelivery struct {
	state                    string
	envelope, session, error string
}

func (d *onceDatabase) delivery(t *testing.T, comment, target string) onceDelivery {
	t.Helper()
	var read onceDelivery
	noError(t, "read the delivery of "+comment, d.store.Pool.QueryRow(t.Context(), `
		select state, coalesce(envelope_id, ''), coalesce(session_id, ''), coalesce(error, '')
		from comment_deliveries where comment_id = $1 and target = $2 order by attempt desc limit 1
	`, comment, target).Scan(&read.state, &read.envelope, &read.session, &read.error))
	return read
}

func (d *onceDatabase) requireDelivery(t *testing.T, comment, target, state string) onceDelivery {
	t.Helper()
	read := d.delivery(t, comment, target)
	if read.state != state {
		t.Fatalf("the delivery of %s to %s reads %+v, want it %s", comment, target, read, state)
	}
	return read
}

func (d *onceDatabase) requireOwed(t *testing.T, event model.Event) {
	t.Helper()
	if at := publishedAt(t, d.store, event.ID); at != nil {
		t.Fatalf("event %d reads as sent at %s, want it still owed", event.ID, at)
	}
}

type onceDispatch struct {
	*onceDatabase
	handler  http.Handler
	broker   *events.Broker
	outbox   *Outbox
	losing   *atomic.Bool
	service  *cutService
	listener *cutListener
}

func startDispatch(t *testing.T, d *onceDatabase, service bool) *onceDispatch {
	t.Helper()
	told := d.deployment
	client, err := envoybustest.Connect([]string{told.Hub}, envoybustest.WithEnvironment(serviceEnvironment(told.HubToken)), envoybustest.WithName("dispatch"))
	noError(t, "connect Dispatch to NATS", err)
	t.Cleanup(func() { envoybustest.Close(t, client) })
	dispatch := &onceDispatch{onceDatabase: d, broker: events.NewBroker(), losing: &atomic.Bool{}}
	if told.ByLookup {
		dispatch.broker.LeaveRecipients()
	}
	dispatch.listener = startCutListener(t, told.Listener, dispatch.losing)
	logger := slog.New(slog.NewTextHandler(t.Output(), nil))
	var sender rolesend.Sender
	if service {
		caller, err := dispatchenvoy.NewRoleCaller(dispatchMachine)
		noError(t, "name Dispatch as a caller of the role service", err)
		dispatch.service = connectCutService(t, told, caller, dispatch.losing)
		sender = dispatchenvoy.NewRoleSender(caller, dispatch.service, clock.Real(), logger)
	}
	handler, background := relayAPI(t, d.store, dispatch.broker, dispatch.listener.url, func(input *api.DepsInput) {
		input.EnvoyAccountTokenFile, input.AgentPublisher, input.RoleSender = told.ListenerToken, client, sender
	})
	dispatch.handler = handler
	holders := roleresolution.NewBuckets(client, roleresolution.Windows{})
	dispatch.outbox = holding(t, Deps{
		Store: d.store, Publisher: cutPublisher{client, dispatch.losing}, Broker: dispatch.broker,
		RoleClaims: holders, Sessions: holders, KeptLanes: client,
		Intents: background.RelayIntent, Undelivered: background.Undelivered, RoleSender: sender,
		Logger: logger, ControllerDeliveryGate: true,
	})
	return dispatch
}

func (d *onceDispatch) pass(t *testing.T) {
	t.Helper()
	d.exec(t, `update delivery_intents set next_attempt_at = now() where state = 'pending' and next_attempt_at is not null`)
	d.exec(t, `update event_delivery_state set next_attempt_at = now() where published_at is null and next_attempt_at is not null`)
	d.exec(t, `update outbox_role_copy_expiries set next_attempt_at = now() where settled_at is null and next_attempt_at is not null`)
	d.outbox.scan(t.Context(), unfenced{})
	d.outbox.passKeptExpiries(t.Context(), unfenced{})
	d.outbox.relayDueIntents(t.Context(), unfenced{}, false)
}

func (d *onceDispatch) passLosing(t *testing.T) {
	t.Helper()
	d.losing.Store(true)
	d.pass(t)
	d.losing.Store(false)
}

func (d *onceDispatch) passWhile(t *testing.T, role string, do func()) {
	t.Helper()
	held := d.service.hold(role)
	done := make(chan struct{})
	go func() {
		defer close(done)
		d.pass(t)
		d.pass(t)
	}()
	testwait.Receive(t, "Dispatch to send its message for "+role, held.arrived)
	do()
	close(held.released)
	testwait.Receive(t, "Dispatch's passes to end", done)
}

func (d *onceDispatch) comment(t *testing.T, issue onceIssue, target string) string {
	t.Helper()
	return createdID(t, "the comment", dispatchAs(t, d.handler, http.MethodPost, "/api/v1/issues/"+issue.key+"/comments",
		map[string]any{"body": "Work for the role.", "mentions": []map[string]any{{"target": target}}}))
}

func (d *onceDispatch) retry(t *testing.T, comment, target string) {
	t.Helper()
	createdAttempt(t, "the Retry of "+comment, dispatchAs(t, d.handler, http.MethodPost, "/api/v1/comments/"+comment+"/deliveries",
		map[string]any{"target": target, "delivery": "steer"}))
}

func (d *onceDispatch) event(t *testing.T, issue onceIssue) model.Event {
	t.Helper()
	event := appendEvent(t, d.store, d.broker, model.Event{
		IssueKey: new(issue.key), Type: contracts.DispatchChildStatus, Actor: model.Actor{Kind: "user", ID: "alice"},
		Payload: model.ChildStatusEventPayload{ChildKey: "KID-7", From: "todo", To: "done"},
	})
	d.exec(t, `update events set notify = true where id = $1`, event.ID)
	return event
}

var errAnswerLost = errors.New("the test lost the answer")

type cutService struct {
	*envoybus.RoleService
	losing *atomic.Bool
	mu     sync.Mutex
	held   *heldMessage
	given  []native.RoleSendAnswer
	after  func(given []native.RoleSendAnswer)
}

type heldMessage struct {
	role              string
	arrived, released chan struct{}
}

func connectCutService(t *testing.T, told onceDeployment, caller dispatchenvoy.RoleCaller, losing *atomic.Bool) *cutService {
	t.Helper()
	connection, err := envoybus.ConnectRoleService("dispatch-role-service", []string{told.Hub}, serviceEnvironment(told.HubToken), caller.ReplyPrefix, caller.Subject)
	noError(t, "connect Dispatch to the role service", err)
	t.Cleanup(connection.Close)
	noError(t, "wait for the right to the role service's answers", connection.AwaitReplies(testwait.Context(t)))
	return &cutService{RoleService: connection, losing: losing}
}

func (c *cutService) Request(ctx context.Context, body []byte, limitPassed func() bool) (envoybus.RoleServiceAnswer, error) {
	asked, err := native.DecodeRoleSendRequest(body)
	if err != nil {
		return envoybus.RoleServiceAnswer{}, err
	}
	if held := c.takeHeld(asked.Role); held != nil {
		close(held.arrived)
		select {
		case <-held.released:
		case <-ctx.Done():
			return envoybus.RoleServiceAnswer{}, ctx.Err()
		}
	}
	reply, err := c.RoleService.Request(ctx, body, limitPassed)
	if err != nil {
		return reply, err
	}
	answer, err := native.DecodeRoleSendAnswer(reply.Body)
	if err != nil {
		return reply, err
	}
	c.mu.Lock()
	c.given = append(c.given, answer)
	given, after := slices.Clone(c.given), c.after
	c.mu.Unlock()
	if after != nil {
		after(given)
	}
	if c.losing.Load() {
		return envoybus.RoleServiceAnswer{}, errAnswerLost
	}
	return reply, nil
}

func (c *cutService) hold(role string) *heldMessage {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.held = &heldMessage{role: role, arrived: make(chan struct{}), released: make(chan struct{})}
	return c.held
}

func (c *cutService) takeHeld(role string) *heldMessage {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.held == nil || c.held.role != role {
		return nil
	}
	held := c.held
	c.held = nil
	return held
}

func (c *cutService) answers(publicationID string) []native.RoleSendAnswer {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.DeleteFunc(slices.Clone(c.given), func(answer native.RoleSendAnswer) bool { return answer.PublicationID != publicationID })
}

type cutListener struct {
	url  string
	down atomic.Bool
}

func startCutListener(t *testing.T, listener string, losing *atomic.Bool) *cutListener {
	t.Helper()
	target, err := url.Parse(listener)
	noError(t, "read the listener's address", err)
	c := &cutListener{}
	proxy := httputil.NewSingleHostReverseProxy(target)
	proxy.Transport = &http.Transport{DisableKeepAlives: true}
	proxy.ModifyResponse = func(response *http.Response) error {
		if losing.Load() && strings.HasPrefix(response.Request.URL.Path, "/v1/messages/") {
			return errAnswerLost
		}
		return nil
	}
	proxy.ErrorHandler = func(http.ResponseWriter, *http.Request, error) { panic(http.ErrAbortHandler) }
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if c.down.Load() {
			panic(http.ErrAbortHandler)
		}
		proxy.ServeHTTP(w, r)
	}))
	t.Cleanup(server.Close)
	c.url = server.URL
	return c
}

type cutPublisher struct {
	*envoybustest.Client
	losing *atomic.Bool
}

func (p cutPublisher) WindowUntil(deadline func() time.Time) envoybustest.Sender {
	return cutSender{p.Client.WindowUntil(deadline), p.losing}
}

type cutSender struct {
	envoybustest.Sender
	losing *atomic.Bool
}

func (s cutSender) PublishStoredAsync(subject string, item contracts.Envelope, msgID string, identity *envoybustest.KeptCopyIdentity) <-chan error {
	return s.heard(s.Sender.PublishStoredAsync(subject, item, msgID, identity))
}

func (s cutSender) Request(subject string, item contracts.Envelope, opts envoybustest.RequestOptions) <-chan error {
	return s.heard(s.Sender.Request(subject, item, opts))
}

func (s cutSender) heard(answer <-chan error) <-chan error {
	if !s.losing.Load() {
		return answer
	}
	lost := make(chan error, 1)
	go func() {
		<-answer
		lost <- fmt.Errorf("%w: %w", envoybustest.ErrUnacknowledged, errAnswerLost)
	}()
	return lost
}

const onceKillCopyEnv = "DISPATCH_TEST_ROLE_ONCE_KILL_COPY"

const onceKilled = "role once copy: killed after the answers to "

const onceKillGuard = 2 * time.Minute

func sendUntilKilled(t *testing.T, encoded string) {
	var told onceDeployment
	noError(t, "decode the copy's marker", json.Unmarshal([]byte(encoded), &told))
	database, err := store.Open(t.Context(), told.Database)
	noError(t, "open the parent's database", err)
	t.Cleanup(database.Pool.Close)
	dispatch := startDispatch(t, &onceDatabase{store: database, deployment: told}, true)
	dispatch.service.after = func(given []native.RoleSendAnswer) {
		if len(given) == 2 {
			if _, err := fmt.Fprintf(os.Stdout, "%s%s %s\n", onceKilled, given[0].PublicationID, given[1].PublicationID); err != nil {
				t.Errorf("tell the parent what was answered: %v", err)
			}
			if err := syscall.Kill(os.Getpid(), syscall.SIGKILL); err != nil {
				t.Errorf("send the copy SIGKILL: %v", err)
			}
		}
		select {}
	}
	dispatch.pass(t)
	t.Fatal("the copy made its pass, and the role service did not answer two messages of it")
}

func killAfterTheAnswers(t *testing.T, d *onceDatabase) []string {
	t.Helper()
	encoded, err := json.Marshal(d.deployment)
	noError(t, "encode the copy's marker", err)
	stdout, stderr, err := testwait.RunChild(t, os.Args[0], onceKillGuard, "^TestARoleMessageArrivesOnce$", onceKillCopyEnv+"="+string(encoded))
	var exit *exec.ExitError
	sent, answered := markedLine(stdout, onceKilled)
	if !errors.As(err, &exit) || !diedOfSIGKILL(exit) || !answered {
		t.Fatalf("the copy ended (%v), and was not killed after two answers:\nstdout:\n%s\nstderr:\n%s", err, stdout, stderr)
	}
	return strings.Fields(sent)
}
