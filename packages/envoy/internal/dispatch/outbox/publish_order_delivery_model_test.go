package outbox

//ci:reads packages/envoy/internal/dispatch/outbox/publishorder/publish_order_delivery_replay.qnt TestTheOutboxKeepsTheModelsDeliveryPaths replays the ITF traces that Quint generates from it
//ci:reads packages/envoy/internal/dispatch/outbox/publishorder/publish_order_delivery.qnt TestTheOutboxKeepsTheModelsDeliveryPaths imports it through the replay modules

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/report"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/duty"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/subjectnames"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
	"github.com/cybermonklabs/legion/packages/envoy/modelreplay"
	"github.com/cybermonklabs/legion/packages/envoy/roleresolution"
)

const (
	deliveryTopic   = "topic"
	deliverySession = "session:s"
	deliveryRole    = "legacy-role:r"
	deliveryKept    = "kept:r"
	deliveryHTTP    = "http:intent"
	deliveryWake    = "wake:dependent"
	deliveryHolder  = "delivery-model-holder"
)

type deliveryModelEvent struct {
	ID, Seq int
	Owner   string
}

type deliveryModelMessage struct {
	Copy    orderModelCopy
	StandIn bool
}

type deliveryModelState struct {
	At                         int
	Events                     map[int]deliveryModelEvent
	Owed, ReadCopies, Flight   []orderModelCopy
	StandIns, Settled, Refused []orderModelCopy
	Stream                     []deliveryModelMessage
	Kept, FailedHandover       []int
	Marked                     []int
}

func readDeliveryModel(state modelreplay.State) (deliveryModelState, error) {
	fields := map[string]any{}
	for name, value := range state.Vars {
		fields[name[strings.LastIndex(name, ":")+1:]] = plainModelValue(value)
	}
	var read deliveryModelState
	encoded, err := json.Marshal(fields)
	if err != nil {
		return read, err
	}
	err = json.Unmarshal(encoded, &read)
	return read, err
}

func deliveryLane(to string) string {
	switch to {
	case deliverySession, deliveryRole, deliveryHTTP:
		return deliverySession
	case deliveryKept:
		return deliveryRole
	default:
		return to
	}
}

func deliveryMayStore(state deliveryModelState, copy orderModelCopy) error {
	if !slices.Contains(state.ReadCopies, copy) || slices.Contains(state.Settled, copy) {
		return fmt.Errorf("copy %+v is not owed by this read", copy)
	}
	for _, before := range state.Owed {
		if state.Events[before.Event].Owner == state.Events[copy.Event].Owner &&
			state.Events[before.Event].ID < state.Events[copy.Event].ID &&
			(before.To == deliveryTopic || deliveryLane(before.To) == deliveryLane(copy.To)) &&
			!slices.Contains(state.Settled, before) {
			return fmt.Errorf("copy %+v passes unsettled copy %+v", copy, before)
		}
	}
	return nil
}

func deliveryUnanswered(state deliveryModelState, owner string) []orderModelCopy {
	return slices.DeleteFunc(slices.Clone(state.ReadCopies), func(copy orderModelCopy) bool {
		return owner != "" && state.Events[copy.Event].Owner != owner || slices.Contains(state.Settled, copy)
	})
}

func deliveryMarksAgree(state deliveryModelState, published, answered map[int]time.Time) error {
	for event := 1; event <= len(state.Events); event++ {
		at, isPublished := published[event]
		if slices.Contains(state.Marked, event) {
			if !isPublished {
				return fmt.Errorf("event %d is not published, and the model has marked it", event)
			}
			if at.Before(answered[event]) {
				return fmt.Errorf("event %d was published at %s, before its last answer at %s", event, at, answered[event])
			}
			continue
		}
		if !isPublished {
			continue
		}
		if !slices.ContainsFunc(state.ReadCopies, func(copy orderModelCopy) bool { return copy.Event == event }) {
			return fmt.Errorf("event %d is published before a pass read it", event)
		}
		if open := deliveryUnanswered(state, state.Events[event].Owner); len(open) != 0 {
			return fmt.Errorf("event %d is published before the answer of %+v", event, open)
		}
	}
	return nil
}

func readDeliveryMarks(t *testing.T, q store.Queryer, written map[int]model.Event) map[int]time.Time {
	t.Helper()
	published := map[int]time.Time{}
	for event, row := range written {
		var at *time.Time
		if err := q.QueryRow(t.Context(), `select published_at from event_delivery where id = $1`, row.ID).Scan(&at); err != nil {
			t.Fatalf("read whether event %d is published: %v", event, err)
		}
		if at != nil {
			published[event] = *at
		}
	}
	return published
}

type deliveryModelSend struct {
	item           contracts.Envelope
	subject, msgID string
	kind           string
	answer         chan error
	rejected       error
	accept         chan struct{}
	stored         chan struct{}
}

type deliveryModelPublisher struct {
	publishOnly
	handed     chan *deliveryModelSend
	mu         sync.Mutex
	all        []*deliveryModelSend
	state      deliveryModelState
	events     map[string]int
	httpEvents map[string]int64
	failures   []error
}

func (p *deliveryModelPublisher) WindowUntil(func() time.Time) bus.Sender { return p }

func (p *deliveryModelPublisher) hand(kind, subject, id string, item contracts.Envelope) <-chan error {
	return p.handSend(&deliveryModelSend{item: item, kind: kind, subject: subject, msgID: id, answer: make(chan error, 1)})
}

func (p *deliveryModelPublisher) handSend(send *deliveryModelSend) <-chan error {
	item, kind, subject := send.item, send.kind, send.subject
	p.mu.Lock()
	copy := orderModelCopy{Event: p.events[item.SourceEventID], To: deliveryTopic}
	switch {
	case kind == "keep":
		copy.To = deliveryKept
	case kind == "forward":
		copy.To = deliveryRole
	case kind == "http":
		copy.To = deliveryHTTP
	case strings.HasSuffix(subject, "."+report.TaskDependencyChangedEvent):
		copy.To = deliveryWake
	case subject == contracts.LegacyAgentSubject(deliveryHolder):
		copy.To = deliverySession
	}
	if err := deliveryMayStore(p.state, copy); err != nil {
		send.rejected = err
		p.failures = append(p.failures, err)
	}
	p.all = append(p.all, send)
	p.mu.Unlock()
	p.handed <- send
	return send.answer
}

func (p *deliveryModelPublisher) PublishAsync(item contracts.Envelope) <-chan error {
	return p.hand("publish", item.Topic, bus.StoredMsgID(item), item)
}

func (p *deliveryModelPublisher) Request(subject string, item contracts.Envelope, options bus.RequestOptions) <-chan error {
	return p.hand("forward", subject, options.MsgID, item)
}

func (p *deliveryModelPublisher) PublishStoredAsync(subject string, item contracts.Envelope, id string, _ *bus.KeptCopyIdentity) <-chan error {
	return p.hand("keep", subject, id, item)
}

func (p *deliveryModelPublisher) Stop() {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, send := range p.all {
		select {
		case send.answer <- bus.ErrWindowStopped:
		default:
		}
	}
}

type deliveryModelRoles struct {
	heldRoles
	mu       sync.Mutex
	holder   string
	reads    atomic.Int32
	sessions atomic.Int32
}

func (r *deliveryModelRoles) RoleClaim(context.Context, string) (roleresolution.RoleClaim, error) {
	r.reads.Add(1)
	r.mu.Lock()
	defer r.mu.Unlock()
	return roleresolution.RoleClaim{HolderSessionID: r.holder}, nil
}

func (r *deliveryModelRoles) Holder(ctx context.Context, holder string) (roleresolution.SessionEntry, error) {
	r.sessions.Add(1)
	return r.heldRoles.Holder(ctx, holder)
}

func (r *deliveryModelRoles) claim() {
	r.mu.Lock()
	r.holder = deliveryHolder
	r.mu.Unlock()
}

type deliveryModelLanes struct {
	handoverReads
	reads atomic.Int32
}

func (r *deliveryModelLanes) ReadKeptRoleCursor(context.Context, string) (bus.StoredKeptRoleCursor, error) {
	r.reads.Add(1)
	return bus.StoredKeptRoleCursor{}, errors.New("the kept cursor cannot be read")
}

type deliveryModelReplay struct {
	t          *testing.T
	database   *store.Store
	broker     *events.Broker
	box        *Outbox
	hold       *duty.Hold
	publisher  *deliveryModelPublisher
	roles      *deliveryModelRoles
	lanes      *deliveryModelLanes
	mode       string
	role       string
	documents  map[string]string
	topics     map[int][]string
	written    map[int]model.Event
	flights    map[orderModelCopy]*deliveryModelSend
	pending    []*deliveryModelSend
	identities map[string]string
	stored     map[string]bool
	log        []deliveryModelMessage
	pass       chan orderModelPass
	cancel     context.CancelFunc
	last       *deliveryModelState
	seen       map[string]int
	mailbox    *agentLanes
	handler    http.Handler
	intents    map[int]model.DeliveryIntent
	marks      store.Queryer
	answered   map[int]time.Time
}

func newDeliveryModelReplay(t *testing.T, mode string, seen map[string]int) *deliveryModelReplay {
	r := &deliveryModelReplay{
		t: t, database: storetest.Open(t), broker: events.NewBroker(), mode: mode, seen: seen, role: "reviewer",
		publisher: &deliveryModelPublisher{handed: make(chan *deliveryModelSend, 100), events: map[string]int{}},
		roles:     &deliveryModelRoles{heldRoles: heldRoles{Windows: roleresolution.Windows{Now: roleRigNow}}},
		lanes:     &deliveryModelLanes{}, written: map[int]model.Event{}, flights: map[orderModelCopy]*deliveryModelSend{},
		identities: map[string]string{}, stored: map[string]bool{},
		documents: map[string]string{}, topics: map[int][]string{}, answered: map[int]time.Time{},
	}
	r.marks = r.database.Pool
	if mode == "mailbox" || mode == "wake-marked" {
		r.broker.RecordRecipients()
	}
	if err := events.RaiseIDs(t.Context(), r.database.Pool); err != nil {
		t.Fatal(err)
	}
	var route *string
	if mode == "forward" || mode == "kept" || mode == "mailbox" {
		route = new("role:reviewer")
	}
	seedIssue(t, r.database, "T-1", route)
	if mode == "owners" {
		seedSecondIssue(t, r.database, "T-2")
	}
	if mode == "project" {
		if _, err := r.database.Pool.Exec(t.Context(), `insert into projects (key, name, default_assignee) values ('UU', 'Other', 'alice')`); err != nil {
			t.Fatal(err)
		}
	}
	if mode == "document" {
		for _, owner := range []string{"a", "b"} {
			r.documents[owner] = seedDocument(t, r.database, nil, "delivery-model-"+owner, model.Actor{Kind: "user", ID: "alice"})
		}
	}
	if strings.HasPrefix(mode, "wake-") {
		seedSecondIssue(t, r.database, "T-2")
	}
	if mode == "controller" {
		r.role = feedRole
	}
	if mode == "refusal" {
		claimIssue(t, r.database, "T-1", model.Actor{Kind: "session", ID: deliveryHolder})
	}
	if mode == "forward" || mode == "controller" || mode == "mailbox" {
		r.roles.claim()
	}
	r.box = New(Deps{
		Store: r.database, Publisher: r.publisher, Broker: r.broker,
		RoleClaims: r.roles, Sessions: r.roles, KeptLanes: r.lanes, clock: roleRigNow,
	})
	if mode == "mailbox" {
		r.configureMailbox()
	}
	if mode == "wake-plan" {
		r.box.deps.TaskPlanDependents = readDeliveryPlanDependents
	}
	r.box.holdClock = clocktest.New(time.Now())
	if r.hold, _ = r.box.tryHold(t.Context()); r.hold == nil {
		t.Fatal("the delivery replay did not take the free publisher hold")
	}
	if _, err := r.database.Pool.Exec(t.Context(), `update duty_holds set expires_at = now() + interval '1 hour' where name = $1`, publisherHold); err != nil {
		t.Fatal(err)
	}
	if end := r.box.readPriorSends(t.Context()); end != "" {
		t.Fatalf("read the sent-before boundary: %s", end)
	}
	return r
}

func (r *deliveryModelReplay) commit(number int, modelOwner string) model.Event {
	owner := "T-1"
	if modelOwner == "b" {
		owner = "T-2"
	}
	actor := model.Actor{Kind: "user", ID: "alice"}
	event := model.Event{
		IssueKey: new(owner), Type: "message.created", Actor: actor,
		Payload: model.MessageEventPayload{Message: model.Message{
			ID: fmt.Sprintf("8f14e45f-ceea-467a-9c1e-%012d", number), IssueKey: new(owner), Body: "delivery model",
		}},
	}
	switch r.mode {
	case "project":
		project := "TT"
		if modelOwner == "b" {
			project = "UU"
		}
		event = model.Event{ProjectKey: new(project), Project: project, Type: "project.updated", Actor: actor,
			Payload: model.ProjectUpdatedEventPayload{Project: model.Project{Name: "Delivery model"}}}
		r.topics[number] = []string{"notifications.dispatch.project." + project + ".project.updated"}
	case "document":
		document := r.documents[modelOwner]
		event = model.Event{ArtifactID: new(document), Project: "TT", Type: "artifact.version", Actor: actor,
			Payload: model.ArtifactVersionEventPayload{ArtifactID: document}}
		r.topics[number] = []string{"notifications.dispatch.document.TT.delivery-model-" + modelOwner + ".artifact.version"}
	case "record":
		event = model.Event{Type: model.StepRecordedEventType, Actor: model.Actor{Kind: "system", ID: "workflow"},
			Payload: model.StepRecordedEventPayload{StepRecord: model.StepRecord{Issue: owner}, Changed: []string{"issue"}}}
		r.topics[number] = []string{contracts.DispatchRecordSubject("TT", owner, event.Type)}
	case "controller":
		event = model.Event{ProjectKey: new("TT"), Project: "TT", Type: model.ControllerFeedEventType, Actor: model.ControllerFeedActor,
			Payload: model.ControllerFeedEventPayload{
				Project: "TT", Write: model.ControllerFeedWrite{EventType: "issue.created", EventID: int64(number), Actor: actor},
				Changes: []model.ControllerFeedChange{{Kind: "created", Issue: owner, Title: "Delivery model"}}, Text: "Delivery model",
			}}
	case "wake-marked", "wake-unmarked", "wake-plan", "wake-grant", "wake-joined":
		event.Type, event.Actor = laneWakingType, model.Actor{Kind: "system", ID: "attribution"}
		event.Payload = model.IssuePullRequestAttributionEventPayload{Number: number}
		if r.mode == "wake-grant" {
			event.Type, event.Payload = report.TaskChangedEvent, report.TaskChanged{Task: "work"}
		}
		if r.mode == "wake-joined" {
			event.Type, event.Actor = "pull_request.finalized", model.Actor{Kind: "system", ID: "pull-request-finalized"}
			event.Payload = model.PullRequestFinalizedEventPayload{
				Repository: "acme/delivery-model", Number: 2, Head: strings.Repeat("2", 40), Merge: strings.Repeat("3", 40),
				State: "merged", Base: "main", Protected: true,
			}
		}
		r.topics[number] = []string{contracts.LegacyDispatchIssueSubject(owner, event.Type), contracts.DispatchIssueSubject("TT", owner, event.Type)}
	default:
		r.topics[number] = []string{contracts.LegacyDispatchIssueSubject(owner, event.Type), contracts.DispatchIssueSubject("TT", owner, event.Type)}
	}
	if r.mode == "mailbox" {
		if number == 3 {
			if _, err := r.database.Pool.Exec(r.t.Context(), `update issues set route = null where key = 'T-1'`); err != nil {
				r.t.Fatal(err)
			}
			post := createdID(r.t, "the mailbox intent", dispatchAs(r.t, r.handler, http.MethodPost, "/api/v1/issues/T-1/comments",
				map[string]any{"body": "delivery mailbox", "mentions": []map[string]any{{"target": "session:" + deliveryHolder}}}))
			intent := requireCommittedIntents(r.t, r.database, post, 1)[0]
			if intent.EventID == nil || intent.EventOwner != "issue:T-1" || intent.EventSeq != 3 {
				r.t.Fatalf("the mailbox intent changed its source event: %+v", intent)
			}
			r.intents[number] = intent
			r.publisher.mu.Lock()
			r.publisher.httpEvents[intent.DedupeID] = *intent.EventID
			r.publisher.mu.Unlock()
			items, err := readEvents(r.t.Context(), r.box.deps, []int64{*intent.EventID})
			if err != nil || len(items) != 1 {
				r.t.Fatalf("read the mailbox intent's event: %v, %d rows", err, len(items))
			}
			written := items[0].event
			r.topics[number] = []string{contracts.LegacyDispatchIssueSubject(owner, written.Type), contracts.DispatchIssueSubject("TT", owner, written.Type)}
			return written
		}
		if number == 2 {
			if _, err := r.database.Pool.Exec(r.t.Context(), `update issues set route = $1 where key = 'T-1'`, "session:"+deliveryHolder); err != nil {
				r.t.Fatal(err)
			}
		}
	}
	var written model.Event
	if r.mode == "wake-unmarked" {
		written = insertUnmarkedEvent(r.t, r.database, event)
	} else {
		written = appendEvent(r.t, r.database, r.broker, event)
	}
	if r.mode == "mailbox" {
		kind, addressee := model.RecipientKindRole, r.role
		if number == 2 {
			kind, addressee = model.RecipientKindSession, deliveryHolder
		}
		rows := storetest.ReadRecipientRows(r.t, r.database, []int64{written.ID})[written.ID]
		if len(rows) != 1 || rows[0].Kind != kind || rows[0].Addressee != addressee ||
			rows[0].Reason != model.RecipientReasonRoute || !rows[0].AtCommit {
			r.t.Fatalf("event %d committed recipients=%+v, want route to %s:%s", number, rows, kind, addressee)
		}
	}
	if r.mode == "wake-marked" {
		var marked bool
		if err := r.database.Pool.QueryRow(r.t.Context(), `select exists (select from event_recipients_written where event_id = $1)`, written.ID).Scan(&marked); err != nil {
			r.t.Fatal(err)
		}
		if !marked {
			r.t.Fatalf("the commit of event %d recorded no recipients", number)
		}
	}
	return written
}

func readDeliveryPlanDependents(ctx context.Context, q store.Queryer, sources []string) (map[string][]string, error) {
	rows, err := q.Query(ctx, `
		select source.key, membership.to_id
		from unnest($1::text[]) as source(key)
		join workflow_nodes plan on plan.kind = 'plan'
			and plan.attributes @> jsonb_build_object('tasks', jsonb_build_array(jsonb_build_object(
				'qualified_needs', jsonb_build_array(jsonb_build_object('issue', source.key)))))
		join workflow_tuples membership on membership.from_kind = plan.kind and membership.from_id = plan.id
			and membership.kind = 'part_of' and membership.to_kind = 'issue' and membership.asserted
		order by source.key, membership.to_id
	`, sources)
	if err != nil {
		return nil, err
	}
	dependents := map[string][]string{}
	var source, issue string
	if _, err := pgx.ForEachRow(rows, []any{&source, &issue}, func() error {
		dependents[source] = append(dependents[source], issue)
		return nil
	}); err != nil {
		return nil, err
	}
	return dependents, nil
}

func (r *deliveryModelReplay) readWakes() error {
	switch r.mode {
	case "wake-plan":
		tx, err := r.database.Pool.Begin(r.t.Context())
		if err != nil {
			return err
		}
		defer tx.Rollback(context.Background())
		for _, statement := range []string{
			`insert into workflow_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
			 values ('plan', '144aecc1-74c2-44b0-84f8-b0db21e1a8b1', 'plan', 'project', 'live',
			         '{"issue":"T-2","project":"TT","generation":1,"source":"default","artifact_id":"","version":0,
			           "tasks":[{"id":"consume","role":"implementer","needs":["T-1"],
			                     "qualified_needs":[{"reference":"T-1","issue":"T-1"}]}]}',
			         now(), '{"kind":"system","id":"delivery-model"}', 0)`,
			`insert into workflow_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
			 select kind, id, 'part_of', 'issue', attributes->>'issue', made_at, made_by, source_event
			 from workflow_nodes where kind = 'plan' and id = '144aecc1-74c2-44b0-84f8-b0db21e1a8b1'`,
		} {
			if _, err := tx.Exec(r.t.Context(), statement); err != nil {
				return err
			}
		}
		return tx.Commit(r.t.Context())
	case "wake-grant":
		_, err := r.database.Pool.Exec(r.t.Context(), `
			insert into workflow_task_slots (issue_key, task_key, task_id)
			values ('T-1', 'default/work', 'work');
			insert into workflow_task_attempts (issue_key, id, task_key, task_id, team_run, team_project, plan_id, plan_version, task)
			values ('T-1', '144aecc1-74c2-44b0-84f8-b0db21e1a8b2', 'default/work', 'work',
			        '144aecc1-74c2-44b0-84f8-b0db21e1a8b3', 'TT', 'delivery-model', 1, '{"team_issue":"T-2"}');
			update workflow_task_slots set attempt = '144aecc1-74c2-44b0-84f8-b0db21e1a8b2'
			where issue_key = 'T-1' and task_key = 'default/work';
		`)
		return err
	case "wake-joined":
		_, err := r.database.Pool.Exec(r.t.Context(), `
			insert into pull_request_heads (repo, number, head_sha, base_ref, state, issue_key, attribution_source, attribution_complete,
				merge_commit_sha, event_at, merged_at, pull_repository_id, pull_request_id)
			values ('acme/delivery-model', 1, repeat('1', 40), 'main', 'merged', 'T-2', 'title', true, repeat('2', 40), now(), now(), 7177, 7177001),
			       ('acme/delivery-model', 2, repeat('2', 40), 'main', 'merged', 'T-1', 'title', true, repeat('3', 40), now(), now(), 7177, 7177002)
		`)
		return err
	default:
		_, err := r.database.Pool.Exec(r.t.Context(), `update issues set parent_key = 'T-2' where key = 'T-1'`)
		return err
	}
}

func (r *deliveryModelReplay) configureMailbox() {
	listener := newStandInListener(r.t, map[string]string{deliveryHolder: answersStored}, map[string]string{r.role: deliveryHolder})
	r.mailbox, r.intents = listener.lanes, map[int]model.DeliveryIntent{}
	r.publisher.httpEvents = map[string]int64{}
	front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		body, err := io.ReadAll(request.Body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		var send *deliveryModelSend
		if request.URL.Path == "/v1/messages/send" {
			var input listenerwire.SendRequest
			if err := json.Unmarshal(body, &input); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			r.publisher.mu.Lock()
			eventID, ok := r.publisher.httpEvents[input.IdempotencyKey]
			r.publisher.mu.Unlock()
			if !ok {
				http.Error(w, "an HTTP send names no committed model intent", http.StatusBadRequest)
				return
			}
			key := contracts.AgentSendDedupeKey(input.TargetSession, input.IdempotencyKey)
			send = &deliveryModelSend{
				item:    contracts.Envelope{SourceEventID: fmt.Sprint(eventID), DedupeKey: key, Payload: string(body)},
				subject: contracts.LegacyAgentSubject(input.TargetSession), msgID: key, kind: "http",
				answer: make(chan error, 1), accept: make(chan struct{}), stored: make(chan struct{}),
			}
			r.publisher.handSend(send)
			select {
			case <-send.accept:
			case err := <-send.answer:
				http.Error(w, fmt.Sprint(err), http.StatusServiceUnavailable)
				return
			case <-request.Context().Done():
				return
			}
		}
		upstream, err := http.NewRequestWithContext(request.Context(), request.Method, listener.url+request.URL.RequestURI(), bytes.NewReader(body))
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		upstream.Header = request.Header.Clone()
		response, err := http.DefaultClient.Do(upstream)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		defer response.Body.Close()
		reply, err := io.ReadAll(response.Body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		if send != nil {
			close(send.stored)
			select {
			case err := <-send.answer:
				if err != nil {
					http.Error(w, err.Error(), http.StatusServiceUnavailable)
					return
				}
			case <-request.Context().Done():
				return
			}
		}
		for name, values := range response.Header {
			w.Header()[name] = values
		}
		w.WriteHeader(response.StatusCode)
		_, _ = w.Write(reply)
	}))
	r.t.Cleanup(front.Close)
	handler, background := relayAPI(r.t, r.database, r.broker, front.URL)
	r.handler, r.box.deps.Intents = handler, background.RelayIntent
}

func (r *deliveryModelReplay) readMailbox(state deliveryModelState) error {
	var expected []subjectCopy
	for _, message := range state.Stream {
		switch message.Copy.To {
		case deliveryRole:
			key := contracts.RoleForwardDedupePrefix + events.EnvelopeEventID(r.written[message.Copy.Event].ID)
			expected = append(expected, subjectCopy{key: key, what: events.EnvelopeEventID(r.written[message.Copy.Event].ID)})
		case deliverySession:
			key := events.EnvelopeEventID(r.written[message.Copy.Event].ID)
			expected = append(expected, subjectCopy{key: key, what: key})
		case deliveryHTTP:
			intent := r.intents[message.Copy.Event]
			expected = append(expected, subjectCopy{key: contracts.AgentSendDedupeKey(deliveryHolder, intent.DedupeID), what: sendOf(intent.DedupeID)})
		}
	}
	stored := r.mailbox.of(deliveryHolder)
	if !slices.Equal(stored, expected) {
		return fmt.Errorf("actual shared mailbox=%+v, model copies=%+v", stored, expected)
	}
	if len(stored) >= 2 {
		r.seen["real shared-mailbox transition"]++
	}
	if len(stored) == 3 {
		r.seen["real shared-mailbox intent transition"]++
	}
	return nil
}

func (r *deliveryModelReplay) close() {
	if r.cancel != nil {
		r.cancel()
	}
	r.publisher.Stop()
	if r.pass != nil {
		testwait.Receive(r.t, "the delivery replay's stopped pass", r.pass)
	}
	if r.hold != nil {
		_ = r.hold.Release(context.Background())
	}
}

func (r *deliveryModelReplay) start() error {
	if r.pass != nil {
		return nil
	}
	if _, err := r.database.Pool.Exec(r.t.Context(), `update event_delivery_state set next_attempt_at = now() where published_at is null`); err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(r.t.Context())
	r.cancel = cancel
	deps := r.box.deps
	deps.take = r.hold.TakeID()
	pass := make(chan orderModelPass, 1)
	r.pass = pass
	go func() {
		result, err := scanBatch(ctx, deps, r.hold, r.box.instance)
		pass <- orderModelPass{result: result, err: err}
	}()
	return nil
}

func (r *deliveryModelReplay) finish() error {
	if r.pass == nil {
		return nil
	}
	pass := testwait.Receive(r.t, "the delivery replay's record", r.pass)
	r.pass = nil
	r.cancel()
	return pass.err
}

func (r *deliveryModelReplay) copyOf(send *deliveryModelSend) (orderModelCopy, error) {
	if send.rejected != nil {
		return orderModelCopy{}, send.rejected
	}
	copy := orderModelCopy{}
	for event, written := range r.written {
		if send.item.SourceEventID == fmt.Sprint(written.ID) {
			copy.Event = event
		}
	}
	written, ok := r.written[copy.Event]
	if !ok {
		return copy, fmt.Errorf("uncommitted source event %q", send.item.SourceEventID)
	}
	switch send.kind {
	case "keep":
		copy.To = deliveryKept
		if send.subject != bus.KeptRoleSubject(r.role) || send.msgID != bus.KeptAttemptMsgID(send.item.DedupeKey, r.role, 0) {
			return copy, fmt.Errorf("invalid kept subject or message id: %+v", send)
		}
	case "http":
		copy.To = deliveryHTTP
		intent, ok := r.intents[copy.Event]
		var request listenerwire.SendRequest
		if err := json.Unmarshal([]byte(send.item.Payload), &request); err != nil {
			return copy, err
		}
		if !ok || request.TargetSession != deliveryHolder || request.IdempotencyKey != intent.DedupeID ||
			send.item.DedupeKey != contracts.AgentSendDedupeKey(deliveryHolder, intent.DedupeID) {
			return copy, errors.New("the mailbox HTTP send changed its committed intent or target")
		}
	case "forward":
		copy.To = deliveryRole
		if send.subject != contracts.LegacyAgentSubject(deliveryHolder) || send.msgID != bus.ForwardMsgID(send.item.DedupeKey, send.subject) {
			return copy, fmt.Errorf("invalid legacy forward subject or message id: %+v", send)
		}
	case "publish":
		copy.To = deliveryTopic
		if send.subject == contracts.LegacyAgentSubject(deliveryHolder) {
			copy.To = deliverySession
		} else if strings.HasSuffix(send.subject, "."+report.TaskDependencyChangedEvent) {
			copy.To = deliveryWake
			var wake report.TaskDependencyWake
			if err := json.Unmarshal([]byte(send.item.Payload), &wake); err != nil {
				return copy, err
			}
			if wake.ID != written.ID || wake.IssueKey != "T-2" || wake.Project != "TT" ||
				send.subject != contracts.DispatchIssueSubject("TT", "T-2", report.TaskDependencyChangedEvent) ||
				send.item.DedupeKey != events.EnvelopeEventID(written.ID)+":dependency:T-2" {
				return copy, fmt.Errorf("the dependency wake changed its source or target: %+v", wake)
			}
		} else if !slices.Contains(r.topics[copy.Event], send.subject) {
			return copy, fmt.Errorf("unexpected topic %q", send.subject)
		}
	default:
		return copy, fmt.Errorf("unexpected send kind %q", send.kind)
	}
	if copy.To != deliveryWake && copy.To != deliveryHTTP {
		var payload model.Event
		if err := json.Unmarshal([]byte(send.item.Payload), &payload); err != nil {
			return copy, err
		}
		expected := written
		if r.mode == "record" {
			expected.IssueKey, expected.Project = new("T-1"), "TT"
		}
		if payload.ID != expected.ID || payload.Seq != expected.Seq || !reflect.DeepEqual(payload.IssueKey, expected.IssueKey) ||
			!reflect.DeepEqual(payload.ArtifactID, expected.ArtifactID) || send.item.EventID != events.EnvelopeEventID(written.ID) {
			return copy, fmt.Errorf("copy %+v changed its event id, owner or owner sequence: %+v", copy, payload)
		}
	}
	identity := fmt.Sprintf("%d/%s/%s", copy.Event, copy.To, send.subject)
	if previous := r.identities[identity]; previous != "" && previous != send.msgID {
		return copy, fmt.Errorf("copy %+v changed message id from %q to %q", copy, previous, send.msgID)
	}
	if copy.To != deliveryRole && copy.To != deliveryKept && copy.To != deliveryHTTP && send.msgID != bus.StoredMsgID(send.item) {
		return copy, fmt.Errorf("copy %+v did not use its actual stored message id", copy)
	}
	if send.msgID == "" {
		return copy, fmt.Errorf("copy %+v has no message id", copy)
	}
	r.identities[identity] = send.msgID
	return copy, nil
}

func (r *deliveryModelReplay) take(copy orderModelCopy, state deliveryModelState) (*deliveryModelSend, error) {
	for {
		for index, send := range r.pending {
			got, err := r.copyOf(send)
			if err != nil {
				return nil, err
			}
			if got == copy {
				r.pending = slices.Delete(r.pending, index, index+1)
				return send, nil
			}
		}
		if err := r.start(); err != nil {
			return nil, err
		}
		select {
		case send := <-r.publisher.handed:
			got, err := r.copyOf(send)
			if err != nil {
				return nil, err
			}
			if err := deliveryMayStore(state, got); err != nil {
				return nil, err
			}
			r.pending = append(r.pending, send)
		case pass := <-r.pass:
			r.pass = nil
			r.cancel()
			if pass.err != nil {
				return nil, pass.err
			}
		case <-r.t.Context().Done():
			return nil, r.t.Context().Err()
		}
	}
}

func (r *deliveryModelReplay) store(copy orderModelCopy, state deliveryModelState) error {
	if err := deliveryMayStore(state, copy); err != nil {
		return err
	}
	send := r.flights[copy]
	if send == nil {
		return fmt.Errorf("no real send for model storage %+v", copy)
	}
	if copy.To == deliveryKept {
		return nil
	}
	if copy.To == deliveryHTTP {
		close(send.accept)
		testwait.Receive(r.t, "the actual mailbox HTTP storage", send.stored)
		if countOfCopies(r.mailbox.of(deliveryHolder), sendOf(r.intents[copy.Event].DedupeID)) != 1 {
			return errors.New("the HTTP send did not store exactly one actual mailbox copy")
		}
		r.log = append(r.log, deliveryModelMessage{Copy: copy})
		return nil
	}
	var frame struct {
		Payload struct {
			Omitted bool `json:"payload_omitted"`
		} `json:"payload"`
	}
	if err := json.Unmarshal([]byte(send.item.Payload), &frame); err != nil {
		return err
	}
	if frame.Payload.Omitted != slices.Contains(state.StandIns, copy) {
		return fmt.Errorf("copy %+v stand-in=%t, model stand-ins=%v", copy, frame.Payload.Omitted, state.StandIns)
	}
	key := send.subject + "\x00" + send.msgID
	if r.mailbox != nil && (copy.To == deliveryRole || copy.To == deliverySession) {
		r.mailbox.store(deliveryHolder, send.item.DedupeKey, send.item.EventID, "")
	}
	if !r.stored[key] {
		r.log = append(r.log, deliveryModelMessage{Copy: copy, StandIn: frame.Payload.Omitted})
		r.stored[key] = true
	}
	if copy.To == deliveryTopic && len(r.topics[copy.Event]) == 2 {
		send.answer <- nil
		other, err := r.take(copy, state)
		if err != nil {
			return err
		}
		if other.subject == send.subject {
			return fmt.Errorf("topic family repeated %q instead of publishing its other form", send.subject)
		}
		r.flights[copy] = other
	}
	return nil
}

func (r *deliveryModelReplay) step(state modelreplay.State) error {
	now, err := readDeliveryModel(state)
	if err != nil {
		return err
	}
	if r.last == nil {
		r.last = &now
		return nil
	}
	was := *r.last
	r.publisher.mu.Lock()
	r.publisher.state = now
	r.publisher.mu.Unlock()
	if len(now.Events) > len(was.Events) {
		event := len(now.Events)
		written := r.commit(event, now.Events[event].Owner)
		if written.Seq != now.Events[event].Seq || written.ID == int64(written.Seq) {
			return fmt.Errorf("event %d has id=%d seq=%d, model owner sequence=%d", event, written.ID, written.Seq, now.Events[event].Seq)
		}
		r.written[event] = written
		r.publisher.mu.Lock()
		r.publisher.events[fmt.Sprint(written.ID)] = event
		r.publisher.mu.Unlock()
	}
	if len(now.Owed) > len(was.Owed) && len(now.Events) == len(was.Events) {
		if err := r.readWakes(); err != nil {
			return err
		}
	}
	for _, copy := range now.Flight {
		if !slices.Contains(was.Flight, copy) {
			send, err := r.take(copy, now)
			if err != nil {
				return err
			}
			r.flights[copy] = send
			switch copy.To {
			case deliveryRole:
				r.seen["legacy role forward"]++
			case deliveryKept:
				r.seen["real kept publish"]++
			case deliverySession:
				r.seen["direct session copy"]++
			case deliveryWake:
				r.seen["real dependency wake"]++
				r.seen[r.mode+" dependency wake"]++
				switch r.mode {
				case "wake-plan":
					r.seen["real selected-plan dependency wake"]++
				case "wake-grant":
					r.seen["real grant wake"]++
				case "wake-joined":
					r.seen["real joined wake"]++
				}
			}
			if copy.To == deliveryKept {
				r.roles.claim()
			}
		}
	}
	for _, copy := range now.StandIns {
		if !slices.Contains(was.StandIns, copy) {
			r.flights[copy].answer <- fmt.Errorf("%w: payload too large", bus.ErrRefused)
			send, err := r.take(copy, now)
			if err != nil {
				return err
			}
			r.flights[copy] = send
			r.seen["refusal stand-in"]++
		}
	}
	for _, message := range now.Stream[len(was.Stream):] {
		if message.Copy.To == deliveryRole && slices.Contains(now.Kept, message.Copy.Event) {
			return errors.New("a real kept drain belongs to the listener adapter")
		}
		if err := r.store(message.Copy, now); err != nil {
			return err
		}
	}
	for _, copy := range was.Flight {
		if slices.Contains(now.Flight, copy) {
			continue
		}
		var answered time.Time
		if err := r.database.Pool.QueryRow(r.t.Context(), `select clock_timestamp()`).Scan(&answered); err != nil {
			return err
		}
		r.answered[copy.Event] = answered
		send := r.flights[copy]
		switch {
		case slices.Contains(now.Refused, copy):
			send.answer <- fmt.Errorf("%w: stand-in refused too", bus.ErrRefused)
			r.seen["terminal refusal"]++
		case slices.Contains(now.Settled, copy):
			if copy.To != deliveryTopic && copy.To != deliveryKept && copy.To != deliveryHTTP && len(now.Stream) == len(was.Stream) {
				if err := r.store(copy, was); err != nil {
					return err
				}
			}
			send.answer <- nil
		case !slices.Contains(now.Settled, copy):
			send.answer <- bus.ErrNotAcknowledged
			r.seen["legacy forward retry"]++
		}
		delete(r.flights, copy)
	}
	if len(now.FailedHandover) > len(was.FailedHandover) {
		if err := r.finish(); err != nil {
			return err
		}
		if r.lanes.reads.Load() == 0 || r.roles.reads.Load() < 2 {
			return errors.New("the kept send did not use KeptLanes and re-read RoleClaims")
		}
		r.seen["failed kept handover"]++
	}
	if r.mailbox != nil {
		if err := r.readMailbox(now); err != nil {
			return err
		}
	}
	if !reflect.DeepEqual(r.log, now.Stream) && !(len(r.log) == 0 && len(now.Stream) == 0) {
		return fmt.Errorf("real stream projection=%+v, model=%+v", r.log, now.Stream)
	}
	if err := r.checkMarks(now); err != nil {
		return err
	}
	if r.mode == "owners" && len(now.Stream) == 1 && now.Stream[0].Copy.Event == 2 {
		r.seen["another owner progresses"]++
	}
	if r.mode == "project" {
		r.seen["real project owner topic"] += len(now.Stream) - len(was.Stream)
	}
	if r.mode == "document" {
		r.seen["real artifact owner topic"] += len(now.Stream) - len(was.Stream)
	}
	if r.mode == "record" {
		r.seen["real record owner topic"] += len(now.Stream) - len(was.Stream)
	}
	if r.mode == "controller" {
		r.seen["real controller feed"] += len(now.Stream) - len(was.Stream)
	}
	r.last = &now
	return nil
}

func (r *deliveryModelReplay) checkMarks(now deliveryModelState) error {
	switch {
	case len(now.Marked) == 0:
	case len(deliveryUnanswered(now, "")) == 0:
		if err := r.finish(); err != nil {
			return err
		}
	default:
		waitFor(r.t, fmt.Sprintf("the record of events %v beside another owner's open send", now.Marked), func() bool {
			published := readDeliveryMarks(r.t, r.marks, r.written)
			return !slices.ContainsFunc(now.Marked, func(event int) bool { return published[event].IsZero() })
		})
	}
	return deliveryMarksAgree(now, readDeliveryMarks(r.t, r.marks, r.written), r.answered)
}

func (r *deliveryModelReplay) stepRejectingEarlyMarks(state modelreplay.State) error {
	var marked []int
	if r.last != nil {
		marked = r.last.Marked
	}
	if err := r.step(state); err != nil {
		return err
	}
	for _, copy := range r.last.Flight {
		stored := slices.ContainsFunc(r.last.Stream, func(message deliveryModelMessage) bool { return message.Copy == copy })
		if !stored && (copy.To != deliveryKept || !slices.Contains(r.last.Kept, copy.Event)) {
			continue
		}
		want := fmt.Sprintf("event %d is published before the answer of ", copy.Event)
		if err := r.rejectsMark(state, copy.Event, time.Now(), want); err != nil {
			return err
		}
		r.seen["mark of a stored copy without its answer rejected"]++
	}
	for _, event := range r.last.Marked {
		if slices.Contains(marked, event) {
			continue
		}
		want := fmt.Sprintf("event %d was published at ", event)
		if err := r.rejectsMark(state, event, r.answered[event].Add(-time.Microsecond), want); err != nil {
			return err
		}
		r.seen["mark older than the last answer rejected"]++
	}
	return nil
}

func (r *deliveryModelReplay) rejectsMark(state modelreplay.State, event int, at time.Time, want string) error {
	tx, err := r.database.Pool.Begin(r.t.Context())
	if err != nil {
		return err
	}
	defer tx.Rollback(context.Background())
	if _, err := tx.Exec(r.t.Context(), `update event_delivery_state set published_at = $2 where id = $1`, r.written[event].ID, at); err != nil {
		return err
	}
	r.marks = tx
	defer func() { r.marks = r.database.Pool }()
	if err := r.step(state); err == nil || !strings.HasPrefix(err.Error(), want) {
		return fmt.Errorf("the replay of event %d published at %s says %v, want %q", event, at, err, want)
	}
	return nil
}

func (r *deliveryModelReplay) checkRows() error {
	if err := r.finish(); err != nil {
		return err
	}
	r.publisher.mu.Lock()
	failures := slices.Clone(r.publisher.failures)
	r.publisher.mu.Unlock()
	if len(failures) != 0 {
		return fmt.Errorf("the real outbox handed off copies past unsettled predecessors: %v", failures)
	}
	if (r.mode == "forward" || r.mode == "kept" || r.mode == "controller" || r.mode == "mailbox") && (r.roles.reads.Load() == 0 || r.roles.sessions.Load() == 0) {
		return errors.New("the real role path did not read both RoleClaims and Sessions")
	}
	if len(r.pending) != 0 || len(r.publisher.handed) != 0 || len(r.flights) != 0 {
		return errors.New("the delivery replay left sends outside the model")
	}
	for event, written := range r.written {
		row := readRefusedRow(r.t, r.database, written.ID)
		if row.publishedAt == nil || !slices.Contains(r.last.Marked, event) {
			return fmt.Errorf("event %d ends published=%t, and the model's marked events are %v", event, row.publishedAt != nil, r.last.Marked)
		}
		for _, copy := range r.last.Owed {
			if copy.Event != event {
				continue
			}
			subject := contracts.LegacyAgentSubject(deliveryHolder)
			switch copy.To {
			case deliveryHTTP:
				intent := r.intents[event]
				if settled := intentByID(r.t, r.database, intent.ID); settled.State != model.IntentSent {
					return fmt.Errorf("mailbox intent settled %s", settled.State)
				}
				continue
			case deliveryTopic:
				subject = r.topics[event][0]
				for _, topic := range r.topics[event] {
					if !slices.Contains(row.destinations, topic) {
						return fmt.Errorf("event %d did not record its owner topic %s", event, topic)
					}
				}
			case deliveryWake:
				subject = contracts.DispatchIssueSubject("TT", "T-2", report.TaskDependencyChangedEvent)
			case deliveryRole, deliveryKept:
				subject = subjectnames.RoleTopic(r.role)
			}
			if slices.Contains(r.last.Refused, copy) {
				if _, ok := row.refused[subject]; !ok || slices.Contains(row.destinations, subject) {
					return fmt.Errorf("event %d did not record only a refusal at %s", event, subject)
				}
			} else if !slices.Contains(row.destinations, subject) {
				return fmt.Errorf("event %d did not record destination %s", event, subject)
			}
		}
	}
	return nil
}

func deliveryModelModule(mode string) string {
	switch mode {
	case "project", "document":
		return "owners"
	case "kept":
		return "kept_handover"
	case "wake-marked", "wake-unmarked", "wake-plan", "wake-grant", "wake-joined":
		return "wake"
	}
	return mode
}

func TestTheOutboxKeepsTheModelsDeliveryPaths(t *testing.T) {
	t.Parallel()
	var runs []modelreplay.RunOptions
	for _, module := range []string{"owners", "forward", "kept_handover", "refusal", "http", "record", "controller", "wake", "mailbox"} {
		steps := 20
		if module == "mailbox" {
			steps = 26
		}
		runs = append(runs, modelreplay.RunOptions{
			Main:   "packages/envoy/internal/dispatch/outbox/publishorder/publish_order_delivery_replay.qnt",
			Module: "publish_order_delivery_" + module + "_replay", Seed: "0x717b", Traces: 1, Samples: 1, Steps: steps,
		})
	}
	traces, seen := modelTraces(t, runs), map[string]int{}
	for _, mode := range []string{"owners", "forward", "kept", "refusal", "http", "project", "document", "record", "controller", "wake-marked", "wake-unmarked", "wake-plan", "wake-grant", "wake-joined", "mailbox"} {
		if !t.Run(mode, func(t *testing.T) {
			for _, trace := range traces["publish_order_delivery_"+deliveryModelModule(mode)+"_replay"] {
				if mode == "http" {
					replayDeliveryHTTP(t, trace)
					seen["HTTP intent retry"]++
					continue
				}
				replay := newDeliveryModelReplay(t, mode, seen)
				defer replay.close()
				modelreplay.Replay(t, trace, replay.stepRejectingEarlyMarks)
				if err := replay.checkRows(); err != nil {
					t.Fatal(err)
				}
			}
		}) {
			return
		}
	}
	for _, behaviour := range []string{
		"another owner progresses", "legacy forward retry", "failed kept handover",
		"refusal stand-in", "terminal refusal", "HTTP intent retry", "legacy role forward", "real kept publish", "direct session copy",
		"real dependency wake", "wake-marked dependency wake", "wake-unmarked dependency wake", "real project owner topic",
		"real artifact owner topic", "real record owner topic", "real controller feed",
		"real selected-plan dependency wake", "real grant wake", "real joined wake", "real shared-mailbox transition",
		"real shared-mailbox intent transition", "mark of a stored copy without its answer rejected",
		"mark older than the last answer rejected",
	} {
		if seen[behaviour] == 0 {
			t.Errorf("no trace exercised %s", behaviour)
		}
	}
}

func TestTheDeliveryReplayRejectsStoragePastARefusedSend(t *testing.T) {
	for _, to := range []string{deliveryTopic, deliverySession, deliveryRole, deliveryHTTP} {
		before := orderModelCopy{Event: 1, To: to}
		after := orderModelCopy{Event: 2, To: deliverySession}
		state := deliveryModelState{
			Events: map[int]deliveryModelEvent{1: {ID: 107, Owner: "a", Seq: 1}, 2: {ID: 114, Owner: "a", Seq: 2}},
			Owed:   []orderModelCopy{before, after}, ReadCopies: []orderModelCopy{before, after},
			Flight: []orderModelCopy{before}, StandIns: []orderModelCopy{before},
		}
		if err := deliveryMayStore(state, after); err == nil {
			t.Fatalf("the judge accepted %+v past refused, unsettled %+v", after, before)
		}
		state.Settled, state.Refused = []orderModelCopy{before}, []orderModelCopy{before}
		if err := deliveryMayStore(state, after); err != nil {
			t.Fatalf("the judge rejected a copy after the terminal refusal: %v", err)
		}
	}
}

func replayDeliveryHTTP(t *testing.T, trace modelreplay.Trace) {
	listener := newStandInListener(t, map[string]string{deliveryHolder: answersStored}, nil)
	upstream := listener.url
	var dropped atomic.Bool
	accepted := make(chan struct{})
	release := make(chan struct{})
	var releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	defer unblock()
	front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		request, err := http.NewRequestWithContext(r.Context(), r.Method, upstream+r.URL.RequestURI(), r.Body)
		if err != nil {
			t.Error(err)
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		request.Header = r.Header.Clone()
		response, err := http.DefaultClient.Do(request)
		if err != nil {
			t.Error(err)
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		defer response.Body.Close()
		body, err := io.ReadAll(response.Body)
		if err != nil {
			t.Error(err)
			return
		}
		if r.URL.Path == "/v1/messages/send" && dropped.CompareAndSwap(false, true) {
			close(accepted)
			<-release
			panic(http.ErrAbortHandler)
		}
		for name, values := range response.Header {
			w.Header()[name] = values
		}
		w.WriteHeader(response.StatusCode)
		_, _ = w.Write(body)
	}))
	t.Cleanup(front.Close)
	t.Cleanup(unblock)
	listener.url = front.URL
	rig := newRelayRig(t, listener)
	timers := clocktest.New(time.Now())
	var intent model.DeliveryIntent
	var previous *deliveryModelState
	modelreplay.Replay(t, trace, func(state modelreplay.State) error {
		now, err := readDeliveryModel(state)
		if err != nil {
			return err
		}
		if previous == nil {
			previous = &now
			return nil
		}
		was := *previous
		switch {
		case len(now.Events) > len(was.Events):
			comment := rig.mention(t, "HTTP delivery model", nil, "session:"+deliveryHolder)
			intent = requireCommittedIntents(t, rig.database, comment, 1)[0]
			if intent.EventID == nil || *intent.EventID != eventOfPost(t, rig.database, "comment.created", comment) {
				return errors.New("the HTTP intent changed its event identity")
			}
		case len(now.Flight) > len(was.Flight):
			if !dropped.Load() {
				rig.runRelay(t, timers)
				testwait.Receive(t, "the listener's accepted send before its lost response", accepted)
			} else {
				dueIntent(t, rig.database, intent.ID)
				awaitFiring(t, timers, "the HTTP duplicate retry", func() bool {
					return len(listener.sendsUnder(intent.DedupeID)) >= 2
				})
			}
		case len(now.Flight) < len(was.Flight) && len(now.Settled) == 0:
			unblock()
			awaitFailedTry(t, rig.database, intent.ID, 1)
		case len(now.Settled) > len(was.Settled):
			if settled := awaitIntentSettled(t, rig.database, intent.ID); settled.State != model.IntentSent {
				return fmt.Errorf("HTTP intent settled %s", settled.State)
			}
		case len(now.Marked) > len(was.Marked):
			awaitFiring(t, timers, "the HTTP event's record", func() bool {
				return len(readDeliveryMarks(t, rig.database.Pool, map[int]model.Event{1: {ID: *intent.EventID}})) == 1
			})
		}
		if len(now.Stream) > 0 && countOfCopies(listener.lanes.of(deliveryHolder), sendOf(intent.DedupeID)) != len(now.Stream) {
			return errors.New("the listener's stored copies differ from the model")
		}
		previous = &now
		return deliveryMarksAgree(now, readDeliveryMarks(t, rig.database.Pool, map[int]model.Event{1: {ID: *intent.EventID}}), nil)
	})
	sends := listener.sendsUnder(intent.DedupeID)
	if len(sends) != 2 || sends[0].answered != sendStored || sends[1].answered != sendDuplicate {
		t.Fatalf("HTTP responses=%v, want stored then duplicate under one key", sends)
	}
}
