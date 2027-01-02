package outbox

import (
	"cmp"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/rolesend"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/subjectnames"
	"github.com/sjawhar/envoy/internal/legionclaim"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/roleresolution"
)

// orderClock runs armed at the relay's next reading of its clock, which comes after it has prepared an
// attempt and before its send.
type orderClock struct {
	clock.Clock
	armed atomic.Pointer[func()]
}

func (c *orderClock) Now() time.Time {
	if run := c.armed.Swap(nil); run != nil {
		(*run)()
	}
	return c.Clock.Now()
}

// shown is one thing that came to a session: a copy of the comment's event, or the mention or message itself.
type shown struct {
	copy bool
	key  string
	// afterLoss is whether an answer had been lost before it came, and held whether the session held the
	// post's role then, so that the post was its own to get.
	afterLoss, held bool
	// kept is whether it was kept for a role until the session took it.
	kept bool
}

func (s shown) String() string {
	if s.copy {
		return "the copy"
	}
	return "the post"
}

// orderWorld is one Dispatch at both values of the setting, on one database, with a role service and a
// listener that keep one ledger. The ledger holds what each session was shown: the stream drops a message whose
// id its subject holds already, and a session's host one whose dedupe key it holds.
type orderWorld struct {
	*relayRig
	clock *orderClock
	atWay map[bool]Deps
	// serves is the API at each value of the setting.
	serves   map[bool]http.Handler
	root     string
	role     string
	route    string
	sessions int

	mu       sync.Mutex
	order    order
	service  bool
	a, f, c  string
	post     string
	event    int64
	holders  map[string]string
	lacks    map[string]bool
	try      orderTry
	fault    orderRead
	held     bool
	lost     bool
	kept     []rolesend.Request
	keptPost []string
	stop     func()
	copied   map[string]bool
	streamed map[string]bool
	keys     map[string]shown
	shown    map[string][]shown
	dropped  map[string][][2]shown
	changed  chan struct{}
	// away is whether a, which holds its roles, takes nothing for now, and handsOver whether a session takes what
	// was kept for a role right now.
	away, handsOver bool
	// unplayed is each try that the order names and that did not happen.
	unplayed []string
	// owes is whether this pass's scan sends the event's copies, and named the session that the
	// attempt names while it is pending.
	owes  bool
	named string
	gone  bool
	stuck bool
	// aged is whether the order itself has the post's time run out, and waits who could have had the post
	// while it only waited.
	aged    bool
	waits   string
	refused []string
}

func newOrderWorld(t *testing.T) *orderWorld {
	t.Helper()
	w := &orderWorld{
		clock: &orderClock{Clock: clock.Real()}, atWay: map[bool]Deps{},
		role: legionclaim.RoleToken("t", relayIssue, "planner"), route: legionclaim.RoleToken("t", relayIssue, "reviewer"),
	}
	listener := newStandInListener(t, map[string]string{}, map[string]string{})
	listener.took, listener.faultOf, listener.lacksMode = w.listenerTook, w.faultOf, w.lacksMode
	w.relayRig = newRelayRig(t, listener, func(input *api.DepsInput) { input.Clock = w.clock })
	atService, relaysAtService := relayAPI(t, w.database, w.broker, listener.url, func(input *api.DepsInput) { input.Clock, input.RoleSender = w.clock, w })
	deps := w.deps(t)
	deps.Publisher, deps.ControllerDeliveryGate = orderStream{w.published, w}, true
	deps.RoleClaims, deps.Sessions = orderHolders{roleresolution.Windows{Now: roleRigNow}, w}, orderHolders{roleresolution.Windows{Now: roleRigNow}, w}
	w.atWay[false] = deps
	deps.Intents, deps.Undelivered, deps.RoleSender = relaysAtService.RelayIntent, relaysAtService.Undelivered, w
	w.serves = map[bool]http.Handler{false: w.handler, true: atService}
	w.atWay[true] = deps
	return w
}

// orderHolders is the outbox's own reading of who holds a role, which no fault of the relay's reading touches.
type orderHolders struct {
	roleresolution.Windows
	world *orderWorld
}

func (h orderHolders) RoleClaim(_ context.Context, role string) (roleresolution.RoleClaim, error) {
	h.world.mu.Lock()
	defer h.world.mu.Unlock()
	return roleresolution.RoleClaim{HolderSessionID: h.world.holders[role], BoundEpoch: h.world.listener.epochOf(role)}, nil
}

func (h orderHolders) Holder(_ context.Context, session string) (roleresolution.SessionEntry, error) {
	entry := roleresolution.SessionEntry{SelfSubscribed: true, UpdatedAt: h.Now().UnixMilli()}
	if !h.world.lacksMode(session) {
		entry.Capabilities = []string{"steer"}
	}
	return entry, nil
}

func (orderHolders) LastSeenEntry(context.Context, string) roleresolution.SessionEntry {
	return roleresolution.SessionEntry{}
}

func (w *orderWorld) faultOf() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return map[orderRead]string{readsNobody: standInNobody, readsNoAnswer: standInNoAnswer}[w.fault]
}

func (w *orderWorld) lacksMode(session string) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.lacks[session]
}

// show puts one message on session's subject. The caller holds w.mu.
func (w *orderWorld) show(session, streamID, key string, isCopy bool) {
	if session == "" || w.streamed[session+" "+streamID] {
		return
	}
	w.streamed[session+" "+streamID] = true
	one := shown{copy: isCopy, key: key, afterLoss: w.lost, held: w.holders[w.role] == session, kept: w.handsOver}
	if had, held := w.keys[session+" "+key]; held {
		w.dropped[session] = append(w.dropped[session], [2]shown{one, had})
		return
	}
	w.keys[session+" "+key] = one
	w.shown[session] = append(w.shown[session], one)
}

// noteCopy records that session's copy went, whatever became of it, and wakes a send that waits for it.
func (w *orderWorld) noteCopy(session string) {
	w.copied[session] = true
	close(w.changed)
	w.changed = make(chan struct{})
}

func (w *orderWorld) isCopy(item contracts.Envelope) bool {
	return item.EventID == envelopeKey(w.event)
}

// orderStream is the stream that Dispatch's outbox publishes to.
type orderStream struct {
	*lanePublisher
	world *orderWorld
}

func (s orderStream) WindowUntil(deadline func() time.Time) envoybustest.Sender {
	return deadlineWindow{Sender: s, deadline: deadline}
}

// PublishAsync stores a copy for a session on its subject. The stream's id of an event's copy is the event's.
func (s orderStream) PublishAsync(item contracts.Envelope) <-chan error {
	session, ofSession := strings.CutPrefix(item.Topic, contracts.AgentTopicPrefix)
	if !ofSession {
		return s.lanePublisher.PublishAsync(item)
	}
	return answered(s.world.publish(session, envoybustest.StoredMsgID(item), item))
}

// PublishAutomaticEnvelope stores a copy that the controller delivery gate admitted, as PublishAsync does.
func (s orderStream) PublishAutomaticEnvelope(
	ctx context.Context, holder, subject string, item contracts.Envelope, msgID string, keep envoybustest.Keep,
) (envoybustest.StoredAck, error) {
	return s.PublishAutomaticEnvelopeUntil(ctx, holder, subject, item, msgID, keep, nil)
}

// PublishAutomaticEnvelopeUntil is PublishAutomaticEnvelope within the outbox's hold of its lease.
func (s orderStream) PublishAutomaticEnvelopeUntil(
	_ context.Context, _, subject string, item contracts.Envelope, _ string, _ envoybustest.Keep, deadline func() time.Time,
) (envoybustest.StoredAck, error) {
	item.Topic = subject
	return envoybustest.StoredAck{}, <-s.WindowUntil(deadline).PublishAsync(item)
}

// Request forwards a role's copy to the role's holder, as the outbox does it at listener.
func (s orderStream) Request(subject string, item contracts.Envelope, options envoybustest.RequestOptions) <-chan error {
	session, _ := subjectnames.AgentSession(subject)
	return answered(s.world.publish(session, options.MsgID, item))
}

// PublishStoredAsync keeps a copy for the next holder of a role that nobody holds.
func (s orderStream) PublishStoredAsync(subject string, item contracts.Envelope, _ string, identity *envoybustest.KeptCopyIdentity) <-chan error {
	if identity == nil {
		return s.PublishAsync(item)
	}
	s.world.mu.Lock()
	defer s.world.mu.Unlock()
	if s.world.held && s.world.isCopy(item) {
		return answered(errHeldBack)
	}
	s.world.kept = append(s.world.kept, rolesend.Request{Role: identity.Role, PublicationID: subject + identity.LogicalID(), Envelope: item})
	return answered(nil)
}

func (w *orderWorld) publish(session, streamID string, item contracts.Envelope) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if !w.isCopy(item) {
		return nil
	}
	if w.held {
		return errHeldBack
	}
	w.show(session, streamID, item.DedupeKey, true)
	w.noteCopy(session)
	return nil
}

// awaitCopies holds a send of the post until each copy that waits for no answer to it has gone, so that
// those copies are decided while the try is on its way. The copies of the role's holder, of the session that
// the attempt names, and of each that can have the post by an earlier try wait for the answer.
func (w *orderWorld) awaitCopies(ctx context.Context) {
	for {
		w.mu.Lock()
		waits := false
		if w.owes && !w.held && w.order.hasCopies() {
			for _, session := range []string{w.a, w.f} {
				follows := session == w.f || w.order.reader == aFollows
				waits = waits || follows && !w.copied[session] && w.holders[w.role] != session && w.named != session && !w.mayHave(session)
			}
		}
		changed := w.changed
		w.mu.Unlock()
		if !waits {
			return
		}
		select {
		case <-changed:
		case <-ctx.Done():
			return
		case <-time.After(20 * time.Second):
			w.mu.Lock()
			w.stuck = true
			w.mu.Unlock()
			return
		}
	}
}

// mayHave is whether session can have the post by the first try, as far as Dispatch can tell, once that try's answer
// is lost. The caller holds w.mu.
func (w *orderWorld) mayHave(session string) bool {
	return w.lost && (w.order.read == readsNoAnswer || w.order.read != readsNobody && session == w.a)
}

// takes is whether the role service hands a message to a role's holder now, and does not keep it.
func (w *orderWorld) takes(holder string) bool {
	return holder != "" && (holder != w.a || !w.away)
}

// Send is the role service. It hands a repeated send to the role's present holder, as the real one does where it
// hands a send to a listener. A send that it takes itself is answered as at first when it is repeated.
func (w *orderWorld) Send(ctx context.Context, request rolesend.Request) rolesend.Answer {
	item := request.Envelope
	w.mu.Lock()
	ofPost := strings.HasPrefix(item.SourceEventID, "dispatch-post:") && strings.HasSuffix(item.SourceEventID, ":"+w.post)
	if !ofPost {
		defer w.mu.Unlock()
		holder := w.holders[request.Role]
		switch {
		case w.held && w.isCopy(item):
			return rolesend.Answer{Outcome: rolesend.Unavailable}
		case !w.takes(holder):
			w.kept = append(w.kept, request)
			return rolesend.Answer{Outcome: rolesend.Stored, EventID: "kept"}
		}
		if w.isCopy(item) {
			w.deliver(holder, request)
		}
		return rolesend.Answer{Outcome: rolesend.Delivered, EventID: "delivered", Holder: holder}
	}
	w.mu.Unlock()
	w.awaitCopies(ctx)
	w.mu.Lock()
	defer w.mu.Unlock()
	holder, try := w.holders[w.role], w.try
	if (try == tryLost || try == tryVanished) && w.order.read == readsHolder {
		w.named = w.a
	}
	w.try, w.fault = "", ""
	if try == "" {
		switch {
		case !w.takes(holder):
			try = tryKept
		case w.lacks[holder]:
			return rolesend.Answer{Outcome: rolesend.Refused, Reason: rolesend.ForbiddenMode}
		default:
			try = tryDelivered
		}
	}
	switch try {
	case tryDelivered, tryLost, stoppedDelivered, repliedDelivered, repliedLost:
		w.deliver(holder, request)
	case tryKept, stoppedKept:
		w.away = w.away || holder == w.a
		w.kept = append(w.kept, request)
	}
	if try == repliedDelivered || try == repliedLost {
		w.mu.Unlock()
		w.reply(holder)
		w.mu.Lock()
	}
	switch try {
	case tryDelivered, repliedDelivered:
		return rolesend.Answer{Outcome: rolesend.Delivered, EventID: "delivered", Holder: holder}
	case tryKept:
		return rolesend.Answer{Outcome: rolesend.Stored, EventID: "kept"}
	case tryNothing:
		return rolesend.Answer{Outcome: rolesend.Unavailable}
	case tryLost, tryVanished, repliedLost:
		w.lost = true
		return rolesend.Answer{Outcome: rolesend.Unavailable, Reason: rolesend.MaybeStored}
	}
	w.lost = true
	w.stop()
	return rolesend.Answer{Outcome: rolesend.Unavailable}
}

// reply is session's reply to the first attempt of the post, which it has.
func (w *orderWorld) reply(session string) {
	body := fmt.Sprintf(`{"actor":{"kind":"session","id":%q},"attempt":1,"body":"Done."}`, session)
	request := httptest.NewRequest(http.MethodPost, "/api/v1/comments/"+w.post+"/reply", strings.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Authorization", "Bearer agent-token")
	response := httptest.NewRecorder()
	w.mu.Lock()
	serves := w.serves[w.service]
	w.mu.Unlock()
	serves.ServeHTTP(response, request)
	if response.Code != http.StatusCreated {
		w.mu.Lock()
		defer w.mu.Unlock()
		w.refused = append(w.refused, fmt.Sprintf("%s has the post, and its reply is refused with %d", session[:1], response.Code))
	}
}

func (w *orderWorld) deliver(holder string, request rolesend.Request) {
	w.show(holder, "role "+request.PublicationID, contracts.RoleForwardDedupeKey(request.Envelope, holder), w.isCopy(request.Envelope))
}

// listenerTook is the listener's answer to one send of the post, and the disturbed try's end where that
// try is the listener's.
func (w *orderWorld) listenerTook(send standInSend) {
	w.mu.Lock()
	ofPost := strings.Contains(send.key, w.post)
	w.mu.Unlock()
	if !ofPost {
		return
	}
	w.awaitCopies(context.Background())
	w.mu.Lock()
	defer w.mu.Unlock()
	try := w.try
	w.try, w.fault = "", ""
	took := func(session string) {
		sent := contracts.Envelope{DedupeKey: contracts.AgentSendDedupeKey(send.session, send.key)}
		w.show(session, "agent."+session+"."+send.key, contracts.RoleForwardDedupeKey(sent, session), false)
	}
	switch topic, kept := strings.CutPrefix(send.answered, sendKeptPrefix); {
	case kept && send.session == "":
		w.keptPost = append(w.keptPost, send.key)
	case kept:
		took(topic)
	case send.answered == sendStored, send.answered == sendDuplicate:
		took(send.session)
	case send.answered == sendMaybeStored:
		if try != tryVanished {
			took(send.session)
		}
		w.lost = true
	}
	if try == stoppedDelivered || try == stoppedNothing {
		w.lost = true
		w.stop()
	}
}

// take gives role to session, which then reads what was kept for the role. Envoy ends a post that is kept for a
// session that lacks its mode.
func (w *orderWorld) take(role, session string) {
	w.holders[role] = session
	w.listener.moveRole(role, session)
	if session == "" {
		return
	}
	w.away = w.away && session != w.a
	w.handsOver = true
	defer func() { w.handsOver = false }()
	w.kept = slices.DeleteFunc(w.kept, func(request rolesend.Request) bool {
		if request.Role == role && (w.isCopy(request.Envelope) || !w.lacks[session]) {
			w.deliver(session, request)
		}
		return request.Role == role
	})
	if role == w.role {
		for _, key := range w.keptPost {
			w.show(session, "kept "+key, contracts.RoleForwardDedupePrefix+"publish."+key, false)
		}
		w.keptPost = nil
	}
}

// isBack has a read what was kept for each of roles that it holds. Kept mail has an order within one role
// alone, so the roles can come in any order.
func (w *orderWorld) isBack(roles ...string) {
	for _, role := range roles {
		if w.holders[role] == w.a {
			w.take(role, w.a)
		}
	}
}

func (w *orderWorld) exec(t *testing.T, statement string, args ...any) {
	t.Helper()
	if _, err := w.database.Pool.Exec(t.Context(), statement, args...); err != nil {
		t.Fatalf("%s: %s: %v", w.order, statement, err)
	}
}

// pass is one pass of a Dispatch that has just started, up to where the order stops it.
func (w *orderWorld) pass(t *testing.T) {
	t.Helper()
	w.exec(t, `with intents as (update delivery_intents set next_attempt_at = now() where state = 'pending' and next_attempt_at is not null)
		update event_delivery_state set next_attempt_at = now() where published_at is null and next_attempt_at is not null`)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	_, _, owes := w.open(t)
	w.mu.Lock()
	w.stop, w.owes = cancel, owes
	deps := w.atWay[w.service]
	w.mu.Unlock()
	outbox := holding(t, deps)
	outbox.scan(ctx, unfenced{})
	w.mu.Lock()
	w.owes = false
	w.mu.Unlock()
	if ctx.Err() == nil {
		outbox.relayDueIntents(ctx, unfenced{}, false)
	}
}

// disturb is a pass whose try of the post reads read and ends as try.
func (w *orderWorld) disturb(t *testing.T, read orderRead, try orderTry) {
	t.Helper()
	w.mu.Lock()
	w.fault, w.try = read, try
	if try == stoppedBefore {
		w.try = ""
		stop := func() { w.stop() }
		w.clock.armed.Store(&stop)
	}
	if !w.service {
		w.answerAll(map[orderTry]string{
			tryLost: answersMaybeStored, tryVanished: answersMaybeStored, tryNothing: answersOutage, stoppedNothing: answersOutage,
		}[try])
	}
	w.mu.Unlock()
	w.pass(t)
	unarmed := w.clock.armed.Swap(nil) == nil
	w.mu.Lock()
	defer w.mu.Unlock()
	// At listener a read that finds no holder to send to is followed by no send, so the try takes nothing by
	// itself.
	sends := w.service || read == readsHolder || read == "" || try != tryNothing
	if sends && (w.try != "" || !unarmed) {
		w.unplayed = append(w.unplayed, fmt.Sprintf("the try that ends %q did not happen", try))
	}
	w.fault, w.try = "", ""
	w.answerAll(answersStored)
}

// answerAll has the listener answer each send to a session that is there with answer.
func (w *orderWorld) answerAll(answer string) {
	if !w.gone {
		w.listener.answer(w.a, answer)
	}
	w.listener.answer(w.f, answer)
}

func (w *orderWorld) begin(t *testing.T, o order) {
	t.Helper()
	w.sessions++
	w.mu.Lock()
	w.order, w.service, w.held, w.lost, w.post, w.event = o, !o.fromListener, o.copies == copiesSecond || o.copies == copiesLast, false, "", 0
	w.a, w.f, w.c = fmt.Sprintf("a%d", w.sessions), fmt.Sprintf("f%d", w.sessions), fmt.Sprintf("c%d", w.sessions)
	w.away, w.unplayed = false, nil
	w.holders, w.lacks = map[string]string{}, map[string]bool{w.a: o.read == readsNoMode}
	w.copied, w.streamed = map[string]bool{}, map[string]bool{}
	w.keys, w.shown, w.dropped = map[string]shown{}, map[string][]shown{}, map[string][][2]shown{}
	w.kept, w.keptPost, w.changed = nil, nil, make(chan struct{})
	w.owes, w.named, w.gone, w.stuck, w.aged, w.waits, w.refused = false, "", false, false, false, "", nil
	if o.fromListener && o.read == readsHolder {
		w.named = w.a
	}
	w.listener.answer(w.a, answersStored)
	w.listener.answer(w.f, answersStored)
	w.take(w.route, "")
	w.take(w.role, w.a)
	if o.reader == aHoldsRoute {
		w.take(w.route, w.a)
	}
	w.mu.Unlock()

	w.exec(t, `update event_delivery_state set published_at = now() where published_at is null`)
	w.exec(t, `update delivery_intents set state = 'failed', settled_at = now() where state = 'pending'`)
	// A comment also goes to each session that has written in its thread, so orders that shared one would each
	// send to the sessions of all orders before them.
	w.root = uuid.NewString()
	w.exec(t, `insert into comments (id, issue_key, author, body) values ($1, $2, '{"kind":"user","id":"alice"}', 'The thread.')`, w.root, relayIssue)
	follows := []storetest.ThreadFollow{{Root: w.root, Session: w.f, Follows: true}}
	if o.reader == aFollows {
		follows = append(follows, storetest.ThreadFollow{Root: w.root, Session: w.a, Follows: true})
	}
	storetest.FollowThreads(t, w.database, follows...)
	w.exec(t, `update issues set route = case when $1 then $2 end where key = $3`, o.reader == aHoldsRoute, "role:"+w.route, relayIssue)
	var post string
	created := "comment.created"
	switch o.reader {
	case carriedMessage:
		post = w.baseMessageTo(t, "role:"+w.role, model.Message{IssueKey: new(relayIssue), Body: "For the role."}, nil)
		created = "message.created"
	case noCopies:
		post = createdID(t, o.String(), dispatchAs(t, w.handler, http.MethodPost, "/api/v1/issues/"+relayIssue+"/messages",
			map[string]any{"body": "For the role.", "target": "role:" + w.role, "delivery": "steer"}))
	default:
		post = createdID(t, o.String(), dispatchAs(t, w.handler, http.MethodPost, "/api/v1/issues/"+relayIssue+"/comments",
			map[string]any{"body": "For the role.", "reply_to": w.root, "mentions": []map[string]any{{"target": "role:" + w.role}}}))
	}
	event := eventOfPost(t, w.database, created, post)
	w.mu.Lock()
	w.post, w.event = post, event
	w.mu.Unlock()
}

// open is whether an attempt of the post is still to end, whether its last one is, and whether its event still
// owes a copy. A first attempt whose place a Retry has ends once that event's copies are out.
func (w *orderWorld) open(t *testing.T) (post, last, event bool) {
	t.Helper()
	if err := w.database.Pool.QueryRow(t.Context(), `
		select exists (select 1 from delivery_intents where post_id = $1 and state = 'pending'),
		       (select state = 'pending' from delivery_intents where post_id = $1 order by attempt desc limit 1),
		       exists (select 1 from event_delivery where id = $2 and published_at is null)`, w.post, w.event).Scan(&post, &last, &event); err != nil {
		t.Fatalf("%s: read what is still owed: %v", w.order, err)
	}
	return post, last, event
}

// age has the post's time run out.
func (w *orderWorld) age(t *testing.T) {
	t.Helper()
	w.exec(t, `update delivery_intents set created_at = created_at - interval '73 hours', first_tried_at = first_tried_at - interval '73 hours' where post_id = $1`, w.post)
	w.exec(t, `update comment_deliveries set created_at = created_at - interval '73 hours' where comment_id = $1`, w.post)
}

// expire has Envoy drop the Retry that it keeps for the role, and Dispatch read the notice of that. A Retry is of a
// comment, also where the post's first attempt is a message's.
func (w *orderWorld) expire(t *testing.T) {
	t.Helper()
	post := listenerwire.DispatchPost{Kind: listenerwire.DispatchPostComment, ID: w.post}
	w.mu.Lock()
	kept := len(w.kept)
	w.kept = slices.DeleteFunc(w.kept, func(request rolesend.Request) bool {
		return request.Envelope.SourceEventID == envoybustest.DispatchPostEventID(post)
	})
	if len(w.kept) == kept {
		w.unplayed = append(w.unplayed, "no Retry of the post was kept that could expire")
	}
	deps := w.atWay[w.service]
	w.mu.Unlock()
	err := inHolderTransaction(t.Context(), deps, holding(t, deps).instance, "the notice that the Retry of "+post.ID+" expired",
		func(ctx context.Context, tx pgx.Tx) (holderWrite, error) {
			written, _, err := settleKeptDelivery(ctx, deps, tx, post, envoybustest.KeptCopyExpiry{EventID: "kept", Role: w.role})
			return written, err
		})
	if err != nil {
		t.Fatalf("%s: settle the kept post that expired: %v", w.order, err)
	}
}

// run plays o and answers what went wrong in it, or nothing.
func (w *orderWorld) run(t *testing.T, o order) []string {
	t.Helper()
	w.begin(t, o)
	w.disturb(t, o.read, o.try)

	w.mu.Lock()
	if o.then == thenLeaves || o.then == thenReplaced {
		w.take(w.role, "")
		w.take(w.route, "")
		w.listener.forget(w.a)
		w.gone = true
	}
	switch o.then {
	case thenStays:
		w.isBack(w.role, w.route)
	case thenAway:
		w.away = true
	case thenReads:
		w.isBack(w.role, w.route)
		w.take(w.role, w.f)
	case thenReturned:
		w.take(w.role, w.f)
		w.take(w.role, w.a)
	case thenBack:
		w.take(w.role, "")
	case thenGives, thenReplaced:
		w.take(w.role, w.f)
	}
	w.held = o.copies == copiesLast
	w.mu.Unlock()

	switch o.next {
	case nextNothing, nextTurnEmpty:
		w.disturb(t, "", tryNothing)
	case nextAnswered:
		w.disturb(t, "", repliedDelivered)
	case nextRetry, nextRetryEnds:
		answer := dispatchAs(t, w.serves[w.service], http.MethodPost, "/api/v1/comments/"+w.post+"/deliveries", map[string]any{"target": "role:" + w.role, "delivery": "steer"})
		if answer.Code != http.StatusCreated {
			t.Fatalf("%s: the Retry: status=%d body=%s", o, answer.Code, answer.Body.String())
		}
	case nextReply:
		w.reply(w.a)
	case nextLateReply:
		w.pass(t)
		w.reply(w.a)
	case nextAge:
		w.aged = true
		w.age(t)
	}
	if o.turns() {
		w.mu.Lock()
		w.service = !w.service
		w.mu.Unlock()
	}

	for pass := range 12 {
		post, last, event := w.open(t)
		if !post && !event {
			break
		}
		if !last {
			w.mu.Lock()
			w.held = false
			w.mu.Unlock()
		} else if pass == 6 {
			w.mu.Lock()
			if holder := w.holders[w.role]; !w.lacks[holder] {
				w.waits = cmp.Or(holder, "nobody")
			}
			w.mu.Unlock()
			w.age(t)
		}
		w.pass(t)
	}
	if o.next == nextRetryEnds {
		w.aged = true
		w.expire(t)
	}
	return w.judge(t)
}

func (w *orderWorld) judge(t *testing.T) (wrong []string) {
	t.Helper()
	if post, _, event := w.open(t); post || event {
		return []string{fmt.Sprintf("it never ends: an attempt is pending %t, the event is owed %t", post, event)}
	}
	var undelivered bool
	var ends string
	if err := w.database.Pool.QueryRow(t.Context(), `
		select bool_and(state = 'failed'), string_agg(state || coalesce(' (' || error || ')', ''), ', ' order by attempt)
		from comment_deliveries where comment_id = $1`, w.post).Scan(&undelivered, &ends); err != nil {
		t.Fatalf("%s: read the attempts: %v", w.order, err)
	}
	var told []string
	if err := w.database.Pool.QueryRow(t.Context(), `
		select coalesce(array_agg(body order by created_at), '{}') from comments where author ->> 'kind' = 'system' and position($1 in body) > 0`,
		"the comment dispatch://"+relayIssue+"/comment/"+w.post).Scan(&told); err != nil {
		t.Fatalf("%s: read the comments about its end: %v", w.order, err)
	}

	w.mu.Lock()
	defer w.mu.Unlock()
	holder := w.holders[w.role]
	switch {
	case holder == "" && w.order.then == thenBack:
		w.take(w.role, w.a)
	case holder == "":
		w.take(w.role, w.f)
	}
	w.isBack(w.route, w.role)
	if w.gone {
		w.take(w.route, w.c)
	}
	got := map[string]bool{}
	for _, session := range []string{w.a, w.f, w.c} {
		posts, copies, own := map[string]int{}, 0, false
		for _, one := range w.shown[session] {
			switch {
			case one.copy && len(posts) > 0:
				wrong = append(wrong, session[:1]+" is shown the comment again as a copy")
			case one.copy:
				copies++
				own = own || one.held
			default:
				if own {
					wrong = append(wrong, session[:1]+" is shown the post after its copy, which came while it held the role")
				}
				posts[postKey(one.key)]++
			}
		}
		if copies > 1 {
			wrong = append(wrong, session[:1]+" is shown two copies")
		}
		if len(posts) > 1 && w.order.next != nextRetry {
			wrong = append(wrong, fmt.Sprintf("%s is shown the post under %d keys", session[:1], len(posts)))
		}
		for _, times := range posts {
			if times > 1 {
				wrong = append(wrong, session[:1]+" is shown the post twice")
			}
		}
		got[session] = len(posts) > 0
		for _, drop := range w.dropped[session] {
			if drop[1].copy && !drop[0].copy {
				got[session] = true
				switch {
				case !drop[1].afterLoss:
					wrong = append(wrong, session[:1]+" loses the post to a copy, and no answer was lost before it")
				case drop[0].kept && drop[1].held && strings.HasPrefix(ends, model.DeliveryStateQueued):
					// Dispatch knew that the post was kept, and that it comes to this session.
					wrong = append(wrong, session[:1]+" loses the kept post to a copy")
				default:
					wrong = append(wrong, session[:1]+" has the text of the post alone, by a copy")
				}
			}
		}
	}
	somebody := got[w.a] || got[w.f] || got[w.c]
	if w.stuck {
		wrong = append(wrong, "a copy that waits for no answer did not go during the try")
	}
	hasIt := func(session string) bool { return len(w.shown[session]) > 0 }
	for _, session := range []string{w.a, w.f} {
		if follows := w.order.hasCopies() && (session == w.f || !w.gone); follows && !hasIt(session) {
			wrong = append(wrong, session[:1]+" misses the comment")
		}
	}
	if w.order.reader == aHoldsRoute && w.gone && !hasIt(w.a) && !hasIt(w.c) {
		wrong = append(wrong, "no holder of the issue's role has the comment")
	}
	wrong = append(append(wrong, w.refused...), w.unplayed...)
	if w.waits != "" {
		wrong = append(wrong, "it waits, though "+strings.TrimRight(w.waits, "0123456789")+" holds the role")
	}
	if !w.aged && !somebody && holder != "" && !w.lacks[holder] {
		wrong = append(wrong, "nobody has the post, and "+holder[:1]+" holds the role")
	}
	if last := w.holders[w.role]; w.order.next == nextRetry && !w.aged && somebody && !w.lacks[last] && !got[last] {
		wrong = append(wrong, last[:1]+" holds the role, and the Retry did not bring it the post")
	}
	if !undelivered && !somebody && !w.lacks[w.holders[w.role]] {
		wrong = append(wrong, "its attempt ended taken, and nobody has the post")
	}
	switch {
	case !undelivered && len(told) == 1 && strings.HasPrefix(told[0], "Dispatch does not know"):
		wrong = append(wrong, "a comment says that Dispatch does not know whether it arrived, and its attempts ended "+ends)
	case !undelivered && len(told) > 0:
		wrong = append(wrong, fmt.Sprintf("%d comments say that it was not delivered, and its attempts ended %s", len(told), ends))
	case undelivered && len(told) != 1:
		wrong = append(wrong, fmt.Sprintf("it ended undelivered, and %d comments tell of it: %s", len(told), ends))
	case len(told) == 1 && strings.Contains(told[0], "Dispatch did not deliver") && somebody:
		wrong = append(wrong, "the comment says that it was not delivered, and a session has it")
	}
	return wrong
}

// postKey is the key of a post without what each way of handing it to a session puts before it.
func postKey(key string) string {
	key = strings.TrimPrefix(strings.TrimPrefix(key, contracts.RoleForwardDedupePrefix), "publish.")
	if sent, ofSession := strings.CutPrefix(key, "agent."); ofSession {
		_, key, _ = strings.Cut(sent, ".")
	}
	return key
}
