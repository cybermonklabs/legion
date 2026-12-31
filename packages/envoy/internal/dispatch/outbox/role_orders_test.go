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

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/rolesend"
	"github.com/sjawhar/envoy/internal/dispatch/subjectnames"
	"github.com/sjawhar/envoy/internal/legionclaim"
	"github.com/sjawhar/envoy/roleresolution"
)

// An order is one course of events around a post for a role: what the first try reads, how it ends, who
// holds the role after it, and what comes next. Session a holds the role at the first try, and is away where
// the role service keeps the post. Session f follows the comment's thread, has had nothing of the mention,
// and is the role's next holder where there is one. Session c takes the issue's role once a has left it.
type (
	orderRead   string
	orderTry    string
	orderThen   string
	orderNext   string
	orderReader string
	orderCopies string
)

const (
	readsHolder   orderRead = "reads a"
	readsNoMode   orderRead = "reads a without the mode"
	readsNobody   orderRead = "reads nobody"
	readsNoAnswer orderRead = "reads no answer"

	tryDelivered     orderTry = "delivered"
	tryLost          orderTry = "delivered, the answer lost"
	tryVanished      orderTry = "the request lost"
	tryKept          orderTry = "kept"
	tryNothing       orderTry = "took nothing"
	repliedDelivered orderTry = "delivered, and a replies before the answer"
	repliedLost      orderTry = "delivered, and a replies, the answer lost"
	stoppedBefore    orderTry = "stopped before the send"
	stoppedDelivered orderTry = "delivered, stopped before the record"
	stoppedKept      orderTry = "kept, stopped before the record"
	stoppedNothing   orderTry = "took nothing, stopped before the record"

	thenStays    orderThen = "a stays"
	thenLeaves   orderThen = "a leaves"
	thenGives    orderThen = "a gives the role to f"
	thenReplaced orderThen = "a leaves and f takes the role"
	thenReads    orderThen = "a reads what was kept and gives the role to f"
	thenAway     orderThen = "a is away until all is done"

	nextTry       orderNext = "tried again"
	nextNothing   orderNext = "tried again, which takes nothing"
	nextAnswered  orderNext = "tried again, and f replies before the answer"
	nextTurn      orderNext = "the setting turns"
	nextTurnEmpty orderNext = "a try that takes nothing, then the setting turns"
	nextRetry     orderNext = "a person's Retry"
	nextReply     orderNext = "a replies"
	nextAge       orderNext = "its time runs out"

	// aFollows and aHoldsRoute are how a comment also comes to a, as a copy of its event. A message has
	// no other copy.
	aFollows    orderReader = "a follows the thread"
	aHoldsRoute orderReader = "a holds the issue's role"
	noCopies    orderReader = "a message"

	copiesDuring orderCopies = "copies go during the first try"
	copiesSecond orderCopies = "copies go during the second"
	copiesLast   orderCopies = "copies go once the mention has ended"
	copiesNone   orderCopies = ""
)

type order struct {
	fromListener bool
	reader       orderReader
	copies       orderCopies
	read         orderRead
	try          orderTry
	then         orderThen
	next         orderNext
}

func (o order) String() string {
	from := "service"
	if o.fromListener {
		from = "listener"
	}
	parts := []string{"at " + from, string(o.reader)}
	if o.copies != copiesNone {
		parts = append(parts, string(o.copies))
	}
	return strings.Join(append(parts, string(o.read), string(o.try), string(o.then), string(o.next)), "; ")
}

func (o order) kind() string {
	if o.reader == noCopies {
		return "message"
	}
	return "comment"
}

func (o order) turns() bool { return o.next == nextTurn || o.next == nextTurnEmpty }

// ends is whether the first try settles the post, so that Dispatch has nothing left to try.
func (o order) ends() bool {
	return slices.Contains([]orderTry{tryDelivered, tryKept, repliedDelivered, repliedLost}, o.try)
}

// answerLost is whether nobody can say after the first try whether a session has the post.
func (o order) answerLost() bool {
	return slices.Contains([]orderTry{tryLost, tryVanished, stoppedDelivered, stoppedKept, stoppedNothing}, o.try)
}

// orderPart is the orders that one test plays: the message ones, or those of a comment by when its copies go,
// by how the comment also comes to a, and by whether the first try's answer is lost.
type orderPart int

const (
	ofMessages orderPart = iota
	besideFollower
	besideFollowerLost
	besideRoute
	besideRouteLost
	beforeFollower
	beforeFollowerLost
	beforeRoute
	beforeRouteLost
	endedFollower
	endedFollowerLost
	endedRoute
	endedRouteLost
	orderPartCount
)

var orderParts = [orderPartCount]struct {
	copies orderCopies
	reader orderReader
	// tries is which first tries the part plays, by whether their answer is lost.
	tries func(lost bool) bool
}{
	ofMessages:         {copiesNone, noCopies, func(bool) bool { return true }},
	besideFollower:     {copiesDuring, aFollows, answerCame},
	besideFollowerLost: {copiesDuring, aFollows, answerWasLost},
	besideRoute:        {copiesDuring, aHoldsRoute, answerCame},
	besideRouteLost:    {copiesDuring, aHoldsRoute, answerWasLost},
	beforeFollower:     {copiesSecond, aFollows, answerCame},
	beforeFollowerLost: {copiesSecond, aFollows, answerWasLost},
	beforeRoute:        {copiesSecond, aHoldsRoute, answerCame},
	beforeRouteLost:    {copiesSecond, aHoldsRoute, answerWasLost},
	endedFollower:      {copiesLast, aFollows, answerCame},
	endedFollowerLost:  {copiesLast, aFollows, answerWasLost},
	endedRoute:         {copiesLast, aHoldsRoute, answerCame},
	endedRouteLost:     {copiesLast, aHoldsRoute, answerWasLost},
}

func answerCame(lost bool) bool    { return !lost }
func answerWasLost(lost bool) bool { return lost }

// orderCounts is one number for each orderPart, in its order.
type orderCounts [orderPartCount]int

type impossibleOrder struct {
	why    string
	orders orderCounts
	is     func(o order) bool
}

// impossibleOrders are the orders that cannot happen. The first reason that fits an order leaves it out, and
// orders is how many each leaves out.
var impossibleOrders = []impossibleOrder{
	{"the first try settled the post, so nothing of it is left to try or to run out, and only copies that are still owed to turn", orderCounts{}, func(o order) bool {
		turns := o.next == nextTurn && (o.copies == copiesSecond || o.copies == copiesLast)
		return o.ends() && !turns && o.next != nextTry && o.next != nextRetry && o.next != nextReply
	}},
	{"nothing was kept for a to read", orderCounts{}, func(o order) bool {
		return o.then == thenReads && (o.try != tryKept && o.try != stoppedKept || o.read == readsNoMode)
	}},
	{"a session that is gone or away replies to nothing", orderCounts{}, func(o order) bool {
		return o.next == nextReply && (o.then == thenLeaves || o.then == thenReplaced || o.then == thenAway)
	}},
	{"a session that has nothing replies to nothing, and one that has replied has no more to say", orderCounts{}, func(o order) bool {
		reads := (o.then == thenStays || o.then == thenReads) && (o.try == tryKept || o.try == stoppedKept) && o.read != readsNoMode
		return o.next == nextReply && !slices.Contains([]orderTry{tryDelivered, tryLost, stoppedDelivered}, o.try) && !reads
	}},
	{"f does not hold the role, so it has no post to reply to", orderCounts{}, func(o order) bool {
		return o.next == nextAnswered && (o.then == thenStays || o.then == thenLeaves || o.then == thenAway)
	}},
	{"a Retry waits for the comment's own event, so copies that are still owed go before it, as where they go during the second try", orderCounts{}, func(o order) bool {
		return o.next == nextRetry && o.copies == copiesLast && !o.ends()
	}},
	{"an order that stays at listener is not this rule's", orderCounts{}, func(o order) bool {
		return o.fromListener && !o.turns()
	}},
	{"a reply before the listener's answer is not this rule's", orderCounts{}, func(o order) bool {
		return o.fromListener && (o.try == repliedDelivered || o.try == repliedLost)
	}},
	{"the listener keeps a post for a role that nobody holds, and a holds this one", orderCounts{}, func(o order) bool {
		return o.fromListener && (o.try == tryKept || o.try == stoppedKept)
	}},
	{"the listener's way ends or keeps a post at a read that finds no mode or nobody, with no send, so only copies that are still owed are left to turn", orderCounts{}, func(o order) bool {
		turns := o.try == tryNothing && o.next == nextTurn && (o.copies == copiesSecond || o.copies == copiesLast)
		return o.fromListener && (o.read == readsNoMode || o.read == readsNobody) && !turns
	}},
	{"the listener is asked nothing after a read without an answer, so Dispatch stops at no answer of it", orderCounts{}, func(o order) bool {
		return o.fromListener && o.read == readsNoAnswer && o.try == stoppedNothing
	}},
	{"the listener's way ends or keeps a post at a try that finds a gone, or nobody, so that try cannot take nothing", orderCounts{}, func(o order) bool {
		return o.fromListener && o.next == nextTurnEmpty && (o.then == thenLeaves || o.then == thenReplaced && o.read == readsHolder)
	}},
	{"the listener sends to the session that Dispatch read, and to none where it read none", orderCounts{}, func(o order) bool {
		return o.fromListener && o.read != readsHolder && o.try != tryNothing && o.try != stoppedBefore && o.try != stoppedNothing
	}},
}

// everyOrder is every order of part, and how many each row of impossibleOrders leaves out.
func everyOrder(part orderPart) (orders []order, left []int) {
	left = make([]int, len(impossibleOrders))
	plays := orderParts[part]
	for _, from := range []bool{false, true} {
		for _, read := range []orderRead{readsHolder, readsNoMode, readsNobody, readsNoAnswer} {
			for _, try := range []orderTry{
				tryDelivered, tryLost, tryVanished, tryKept, tryNothing, repliedDelivered, repliedLost,
				stoppedBefore, stoppedDelivered, stoppedKept, stoppedNothing,
			} {
				for _, then := range []orderThen{thenStays, thenLeaves, thenGives, thenReplaced, thenReads, thenAway} {
					for _, next := range []orderNext{nextTry, nextNothing, nextAnswered, nextTurn, nextTurnEmpty, nextRetry, nextReply, nextAge} {
						one := order{from, plays.reader, plays.copies, read, try, then, next}
						if !plays.tries(one.answerLost()) {
							continue
						}
						because := slices.IndexFunc(impossibleOrders, func(row impossibleOrder) bool { return row.is(one) })
						if because >= 0 {
							left[because]++
							continue
						}
						orders = append(orders, one)
					}
				}
			}
		}
	}
	return orders, left
}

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
	deps.Publisher = orderStream{w.published, w}
	deps.RoleClaims, deps.Sessions = orderHolders{roleresolution.Windows{Now: roleRigNow}, w}, orderHolders{roleresolution.Windows{Now: roleRigNow}, w}
	w.atWay[false] = deps
	deps.Intents, deps.Undelivered, deps.RoleSender = relaysAtService.RelayIntent, relaysAtService.Undelivered, w
	w.serves = map[bool]http.Handler{false: w.handler, true: atService}
	w.atWay[true] = deps
	w.root = createdID(t, "the thread's first comment", dispatchAs(t, w.handler, http.MethodPost, "/api/v1/issues/"+relayIssue+"/comments", map[string]any{"body": "The thread."}))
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
	return roleresolution.RoleClaim{HolderSessionID: h.world.holders[role]}, nil
}

func (h orderHolders) Holder(_ context.Context, session string) (roleresolution.SessionEntry, error) {
	entry := roleresolution.SessionEntry{SelfSubscribed: true, UpdatedAt: h.Now().UnixMilli()}
	if !h.world.lacksMode(session) {
		entry.Capabilities = []string{"steer"}
	}
	return entry, nil
}

func (orderHolders) LastSeen(string) int64 { return 0 }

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
// those copies are decided while the try is on its way. The copies of the role's holder and of the
// session that the attempt names wait for the answer.
func (w *orderWorld) awaitCopies(ctx context.Context) {
	for {
		w.mu.Lock()
		waits := false
		if w.owes && !w.held && w.order.reader != noCopies {
			for _, session := range []string{w.a, w.f} {
				follows := session == w.f || w.order.reader == aFollows
				waits = waits || follows && !w.copied[session] && w.holders[w.role] != session && w.named != session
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

// takes is whether the role service hands a message to a role's holder now, and does not keep it.
func (w *orderWorld) takes(holder string) bool {
	return holder != "" && (holder != w.a || !w.away)
}

// Send is the role service. It hands a repeated send to the role's present holder, as the real one does where it
// hands a send to a listener. A send that it takes itself is answered as at first when it is repeated.
func (w *orderWorld) Send(ctx context.Context, request rolesend.Request) rolesend.Answer {
	item := request.Envelope
	w.mu.Lock()
	ofPost := item.SourceEventID == "dispatch-post:"+w.order.kind()+":"+w.post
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
	request := httptest.NewRequest(http.MethodPost, "/api/v1/"+w.order.kind()+"s/"+w.post+"/reply", strings.NewReader(body))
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
	defer w.mu.Unlock()
	if !strings.Contains(send.key, w.post) {
		return
	}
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
		update events set next_attempt_at = now() where published_at is null and next_attempt_at is not null`)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	_, owes := w.open(t)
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

	w.exec(t, `update events set published_at = now() where published_at is null`)
	w.exec(t, `update delivery_intents set state = 'failed', settled_at = now() where state = 'pending'`)
	w.exec(t, `delete from comment_thread_follows`)
	w.exec(t, `insert into comment_thread_follows (comment_id, session_id, follows) select $1, unnest($2::text[]), true`, w.root, func() []string {
		if o.reader == aFollows {
			return []string{w.a, w.f}
		}
		return []string{w.f}
	}())
	w.exec(t, `update issues set route = case when $1 then $2 end where key = $3`, o.reader == aHoldsRoute, "role:"+w.route, relayIssue)
	path, body := "/comments", map[string]any{"body": "For the role.", "reply_to": w.root, "mentions": []map[string]any{{"target": "role:" + w.role}}}
	if o.reader == noCopies {
		path, body = "/messages", map[string]any{"body": "For the role.", "target": "role:" + w.role, "delivery": "steer"}
	}
	post := createdID(t, o.String(), dispatchAs(t, w.handler, http.MethodPost, "/api/v1/issues/"+relayIssue+path, body))
	event := eventOfPost(t, w.database, o.kind()+".created", post)
	w.mu.Lock()
	w.post, w.event = post, event
	w.mu.Unlock()
}

// open is whether an attempt of the post is still to end, or its event still owes a copy.
func (w *orderWorld) open(t *testing.T) (post, event bool) {
	t.Helper()
	if err := w.database.Pool.QueryRow(t.Context(), `
		select exists (select 1 from delivery_intents where post_id = $1 and state = 'pending'),
		       exists (select 1 from events where id = $2 and published_at is null)`, w.post, w.event).Scan(&post, &event); err != nil {
		t.Fatalf("%s: read what is still owed: %v", w.order, err)
	}
	return post, event
}

// age has the post's time run out.
func (w *orderWorld) age(t *testing.T) {
	t.Helper()
	w.exec(t, `update delivery_intents set created_at = created_at - interval '73 hours', first_tried_at = first_tried_at - interval '73 hours' where post_id = $1`, w.post)
	w.exec(t, `update `+w.order.kind()+`_deliveries set created_at = created_at - interval '73 hours' where `+w.order.kind()+`_id = $1`, w.post)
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
	case nextRetry:
		if o.copies == copiesLast {
			w.mu.Lock()
			w.held = false
			w.mu.Unlock()
			w.pass(t)
		}
		answer := dispatchAs(t, w.serves[w.service], http.MethodPost, "/api/v1/"+o.kind()+"s/"+w.post+"/deliveries", map[string]any{"target": "role:" + w.role, "delivery": "steer"})
		if answer.Code != http.StatusCreated {
			t.Fatalf("%s: the Retry: status=%d body=%s", o, answer.Code, answer.Body.String())
		}
	case nextReply:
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
		post, event := w.open(t)
		if !post && !event {
			break
		}
		if !post {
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
	return w.judge(t)
}

func (w *orderWorld) judge(t *testing.T) (wrong []string) {
	t.Helper()
	if post, event := w.open(t); post || event {
		return []string{fmt.Sprintf("it never ends: an attempt is pending %t, the event is owed %t", post, event)}
	}
	table := w.order.kind() + "_deliveries"
	var undelivered bool
	var ends string
	if err := w.database.Pool.QueryRow(t.Context(), `select bool_and(state = 'failed'), string_agg(state || coalesce(' (' || error || ')', ''), ', ' order by attempt) from `+table+
		` where `+w.order.kind()+`_id = $1`, w.post).Scan(&undelivered, &ends); err != nil {
		t.Fatalf("%s: read the attempts: %v", w.order, err)
	}
	var told []string
	if err := w.database.Pool.QueryRow(t.Context(), `
		select coalesce(array_agg(body order by created_at), '{}') from comments where author ->> 'kind' = 'system' and position($1 in body) > 0`,
		"the "+w.order.kind()+" dispatch://"+relayIssue+"/"+w.order.kind()+"/"+w.post).Scan(&told); err != nil {
		t.Fatalf("%s: read the comments about its end: %v", w.order, err)
	}

	w.mu.Lock()
	defer w.mu.Unlock()
	holder := w.holders[w.role]
	if holder == "" {
		w.take(w.role, w.f)
	}
	w.isBack(w.route, w.role)
	if w.gone {
		w.take(w.route, w.c)
	}
	somebody := false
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
		somebody = somebody || len(posts) > 0
		for _, drop := range w.dropped[session] {
			if drop[1].copy && !drop[0].copy {
				somebody = true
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
	if w.stuck {
		wrong = append(wrong, "a copy that waits for no answer did not go during the try")
	}
	hasIt := func(session string) bool { return len(w.shown[session]) > 0 }
	for _, session := range []string{w.a, w.f} {
		if follows := w.order.reader != noCopies && (session == w.f || !w.gone); follows && !hasIt(session) {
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
	if !undelivered && !somebody && !w.lacks[w.holders[w.role]] {
		wrong = append(wrong, "its attempt ended taken, and nobody has the post")
	}
	switch {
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

// orderLimits are the ends that are agreed, each by its name and with how many it excuses. An order that
// fails in another way is a fault.
var orderLimits = []struct {
	name string
	ends orderCounts
	is   func(o order, wrong string) bool
}{
	{"a turn after a kept post or an answer that nobody knows can show the post, or its comment, once more to the session that has it, since each way of sending has keys of its own", orderCounts{}, func(o order, wrong string) bool {
		has := "a"
		if (o.try == tryKept || o.try == stoppedKept) && (o.then == thenGives || o.then == thenReplaced) {
			has = "f"
		}
		mayRepeat := slices.Contains([]orderTry{tryLost, stoppedDelivered, stoppedKept}, o.try)
		return o.turns() && (o.try == tryKept || mayRepeat) && wrong == has+" is shown the comment again as a copy" ||
			o.turns() && mayRepeat && wrong == has+" is shown the post twice"
	}},
	{"after a lost answer and a turn to listener only the session that may have the post is asked, and a comment says that Dispatch does not know", orderCounts{}, func(o order, wrong string) bool {
		return !o.fromListener && o.turns() && o.try == tryVanished && o.read == readsHolder && o.then == thenReplaced && strings.HasPrefix(wrong, "nobody has the post")
	}},
	{"after a turn the listener hands a post that names one session to the session that holds the role by then: the named one gets no copy, and the other gets its own copy too", orderCounts{}, func(o order, wrong string) bool {
		handsOn := !o.fromListener && o.turns() && o.read == readsHolder && o.then == thenGives
		return handsOn && (o.try == tryVanished && wrong == "a misses the comment" ||
			(o.try == tryLost || o.try == tryVanished) && wrong == "f is shown the comment again as a copy")
	}},
	{"a refusal of the listener ends a post, and stands on the attempt's line alone where no answer of the role service was lost", orderCounts{}, func(o order, wrong string) bool {
		if o.fromListener {
			return o.turns() && o.read == readsNoMode && (strings.Contains(wrong, "and 0 comments tell of it") || wrong == "nobody has the post, and f holds the role")
		}
		return o.turns() && !o.answerLost() && strings.Contains(wrong, "and 0 comments tell of it")
	}},
	{"a mention that is kept for its role and the copy for the issue's role are two messages, and a session that holds both roles is shown both", orderCounts{}, func(o order, wrong string) bool {
		kept := o.try == tryKept || o.try == stoppedKept || o.then == thenAway && (o.try == tryNothing || o.try == stoppedBefore)
		return kept && o.reader == aHoldsRoute && shownBoth(wrong)
	}},
	{"after a lost answer too, a mention that is then kept and the copy for the issue's role are two messages", orderCounts{}, func(o order, wrong string) bool {
		return o.answerLost() && o.try != stoppedKept && o.then == thenAway && o.reader == aHoldsRoute && shownBoth(wrong)
	}},
	{"where Dispatch stops before it records that the post is kept, and the attempt ends by its age or a Retry, the copy for the issue's role goes under the post's key, so a session with both roles that takes the copy first has the text alone, without the mode and the way to reply", orderCounts{}, func(o order, wrong string) bool {
		return o.reader == aHoldsRoute && o.try == stoppedKept && o.then == thenAway && (o.next == nextAge || o.next == nextRetry) &&
			wrong == "a has the text of the post alone, by a copy"
	}},
	{"after a lost answer the copy of a follower goes under the post's key, and where the follower takes the role later, it has the text alone, without the mode and the way to reply", orderCounts{}, func(o order, wrong string) bool {
		return o.answerLost() && o.then == thenLeaves && wrong == "f has the text of the post alone, by a copy"
	}},
	{"nothing tells Dispatch which session read a kept post, so that session cannot reply once it gave the role up", orderCounts{}, func(o order, wrong string) bool {
		return o.try == tryKept && o.then == thenReads && o.next == nextReply && strings.HasSuffix(wrong, "its reply is refused with 403")
	}},
	{"nothing names the session that has the post, where Dispatch stopped during the send or its own read had not found that session, so it cannot reply once it gave the role up", orderCounts{}, func(o order, wrong string) bool {
		unnamed := o.try == stoppedDelivered || o.try == stoppedKept || o.try == tryLost && o.read != readsHolder
		return unnamed && (o.then == thenGives || o.then == thenReads) && o.next == nextReply && strings.HasSuffix(wrong, "its reply is refused with 403")
	}},
	{"a session that is away while the mention is kept for its role gets no copy, and none later where the role goes to another session", orderCounts{}, func(o order, wrong string) bool {
		return o.try == tryKept && o.reader == aFollows && o.then == thenGives && wrong == "a misses the comment"
	}},
	{"nothing tells Dispatch that a session read a kept mention, so a copy that goes after it gave the role up shows it the comment again, and the role's next holder gets no copy", orderCounts{}, func(o order, wrong string) bool {
		return o.try == tryKept && o.then == thenReads &&
			(wrong == "a is shown the comment again as a copy" || wrong == "f misses the comment")
	}},
}

// shownBoth is whether wrong says that a was shown the post and a copy, in either order.
func shownBoth(wrong string) bool {
	return wrong == "a is shown the comment again as a copy" || wrong == "a is shown the post after its copy, which came while it held the role"
}

func orderLimit(o order, wrong string) string {
	for _, limit := range orderLimits {
		if limit.is(o, wrong) {
			return limit.name
		}
	}
	return ""
}

// The parts have a small target each in BUILD.bazel. Their orders run side by side, and their time is their own
// (playEveryOrder), so no other test runs beside them.

//nolint:paralleltest // see above.
func TestNoOrderLosesOrRepeatsARolesMessage(t *testing.T) { playEveryOrder(t, ofMessages) }

//nolint:paralleltest // see above.
func TestNoOrderLosesOrRepeatsAMentionBesideTheCopyOfAFollower(t *testing.T) {
	playEveryOrder(t, besideFollower)
}

//nolint:paralleltest // see above.
func TestNoOrderLosesOrRepeatsAMentionBesideTheCopyOfAFollowerAfterALostAnswer(t *testing.T) {
	playEveryOrder(t, besideFollowerLost)
}

//nolint:paralleltest // see above.
func TestNoOrderLosesOrRepeatsAMentionBesideTheCopyOfARoute(t *testing.T) {
	playEveryOrder(t, besideRoute)
}

//nolint:paralleltest // see above.
func TestNoOrderLosesOrRepeatsAMentionBesideTheCopyOfARouteAfterALostAnswer(t *testing.T) {
	playEveryOrder(t, besideRouteLost)
}

//nolint:paralleltest // see above.
func TestNoOrderLosesOrRepeatsAMentionBeforeTheCopyOfAFollower(t *testing.T) {
	playEveryOrder(t, beforeFollower)
}

//nolint:paralleltest // see above.
func TestNoOrderLosesOrRepeatsAMentionBeforeTheCopyOfAFollowerAfterALostAnswer(t *testing.T) {
	playEveryOrder(t, beforeFollowerLost)
}

//nolint:paralleltest // see above.
func TestNoOrderLosesOrRepeatsAMentionBeforeTheCopyOfARoute(t *testing.T) {
	playEveryOrder(t, beforeRoute)
}

//nolint:paralleltest // see above.
func TestNoOrderLosesOrRepeatsAMentionBeforeTheCopyOfARouteAfterALostAnswer(t *testing.T) {
	playEveryOrder(t, beforeRouteLost)
}

//nolint:paralleltest // see above.
func TestNoOrderLosesOrRepeatsAnEndedMentionBeforeTheCopyOfAFollower(t *testing.T) {
	playEveryOrder(t, endedFollower)
}

//nolint:paralleltest // see above.
func TestNoOrderLosesOrRepeatsAnEndedMentionBeforeTheCopyOfAFollowerAfterALostAnswer(t *testing.T) {
	playEveryOrder(t, endedFollowerLost)
}

//nolint:paralleltest // see above.
func TestNoOrderLosesOrRepeatsAnEndedMentionBeforeTheCopyOfARoute(t *testing.T) {
	playEveryOrder(t, endedRoute)
}

//nolint:paralleltest // see above.
func TestNoOrderLosesOrRepeatsAnEndedMentionBeforeTheCopyOfARouteAfterALostAnswer(t *testing.T) {
	playEveryOrder(t, endedRouteLost)
}

var ordersPlayed = orderCounts{}

// playEveryOrder plays the orders of part side by side in a few worlds. It fails where another number of orders
// ran, or where a reason leaves out or a limit excuses another number than it says, so that no change of them
// takes orders away unseen.
func playEveryOrder(t *testing.T, part orderPart) {
	t.Helper()
	const worlds = 4
	orders, left := everyOrder(part)
	for index, row := range impossibleOrders {
		if want := row.orders[part]; left[index] != want {
			t.Errorf("%d orders are left out, want %d: %s", left[index], want, row.why)
		}
	}
	var mu sync.Mutex
	ran, limits := 0, map[string]int{}
	began := time.Now()
	t.Run("worlds", func(t *testing.T) {
		for first := range worlds {
			t.Run(fmt.Sprint(first+1), func(t *testing.T) {
				t.Parallel()
				world := newOrderWorld(t)
				for index := first; index < len(orders); index += worlds {
					wrong := world.run(t, orders[index])
					mu.Lock()
					ran++
					for _, one := range wrong {
						if limit := orderLimit(orders[index], one); limit != "" {
							limits[limit]++
							continue
						}
						t.Errorf("%s => %s", orders[index], one)
					}
					mu.Unlock()
				}
			})
		}
	})
	for _, limit := range orderLimits {
		if want := limit.ends[part]; limits[limit.name] != want {
			t.Errorf("%d ends are within a limit, want %d: %s", limits[limit.name], want, limit.name)
		}
	}
	t.Logf("ran %d orders in %s", ran, time.Since(began).Round(time.Second))
	if want := ordersPlayed[part]; ran != want {
		t.Errorf("ran %d orders, want %d", ran, want)
	}
}
