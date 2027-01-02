// Package holdermail takes the mail of a role from the role service for a holder whose client takes its
// messages from its listener. Each message goes from the role's mailbox to the holder's own subject, is
// given out from there while it still stands in the mailbox, and ends at the service with the receipt
// that follows the client's acknowledgement.
package holdermail

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/roleframe"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const (
	callWait   = 5 * time.Second
	judgeWait  = 2 * time.Second
	quietFor   = 5 * time.Second
	lookEvery  = 5 * time.Second
	listEvery  = time.Minute
	firstPause = 5 * time.Second
	mostPause  = time.Minute
)

// ErrTooLarge is Store's answer for a message that the log can never hold.
var ErrTooLarge = errors.New("the message is larger than the log takes")

// Service is the role service. Each call but Holders is made on behalf of a session.
type Service interface {
	Holders(ctx context.Context, ask native.RoleHoldersRequest) (native.RoleHoldersAnswer, error)
	Catchup(ctx context.Context, by native.VerifiedDelegatedCaller, ask native.RoleCatchupRequest) (native.RoleCatchupAnswer, error)
	Receipt(ctx context.Context, by native.VerifiedDelegatedCaller, ask native.RoleReceiptRequest) (native.RoleEndAnswer, error)
	Refuse(ctx context.Context, by native.VerifiedDelegatedCaller, ask native.RoleRefuseRequest) (native.RoleEndAnswer, error)
}

// Message is one copy of a role's mailbox for the session that holds the role with the epoch of Held.
// PassedOver is the number in the log of its last store that the session was passed over at, or 0.
type Message struct {
	Session    string
	Held       native.HeldRole
	Copy       native.RoleMailCopy
	Item       contracts.Envelope
	PassedOver uint64
}

// Host is the listener. Caller answers false for a session whose messages another listener gives out.
// Store answers no error where the log holds the message already and the session still gets it from there, and
// ErrTooLarge where the log never can hold it. It stores the message again where the session is past it.
// TellGap tells the session once for each time. Refusal is the kind of a refusal of a
// message that the session's client does not take, and empty for one that it takes. ServedHere says, by a fresh read,
// that a listener serves the role and the service does not.
type Host interface {
	Caller(session string) (native.VerifiedDelegatedCaller, bool)
	Store(ctx context.Context, m Message) error
	TellGap(ctx context.Context, session string, held native.HeldRole, at uint64) error
	Refusal(session string, item contracts.Envelope) string
	ServedHere(ctx context.Context, held native.HeldRole) bool
}

// Verdict says what becomes of a stored copy that the session would get now.
type Verdict uint8

const (
	// Wait keeps the copy: nobody can say now whether it still stands.
	Wait Verdict = iota
	// Give gives it out.
	Give
	// PassOver ends it without a word: it is gone from the mailbox, or the session lost the role.
	PassOver
	// Receipted ends it without a word: nothing more is owed for it, since the client has acknowledged it or a listener
	// serves the role again.
	Receipted
)

type roleOf struct{ session, project, role string }

type mailbox struct {
	roleOf
	epoch   uint64
	by      native.VerifiedDelegatedCaller
	after   uint64
	gap     uint64
	turn    uint64
	places  map[string]uint64
	taken   map[string]bool
	passed  map[string]uint64
	owed    map[string]uint64
	refused map[string]native.RoleRefuseRequest
	wanted  bool
	reading bool
	wake    chan struct{}
}

func (b *mailbox) act(by native.VerifiedDelegatedCaller) {
	if !b.sees(by) {
		b.fromTheStart()
	}
	b.by = by
}

func (b *mailbox) sees(by native.VerifiedDelegatedCaller) bool {
	return b.by.Scope.Scope == by.Scope.Scope && slices.Equal(b.by.Scope.Projects, by.Scope.Projects)
}

func (b *mailbox) fromTheStart() {
	b.after = 0
	b.turn++
}

func (b *mailbox) held() native.HeldRole {
	return native.HeldRole{Role: b.role, Project: b.project, HolderEpoch: b.epoch}
}

// Options holds what a Reader needs besides its service and its host. Waits counts the messages of a
// newer format, which stay in their mailbox while the ones after them are read.
type Options struct {
	Clock  clock.Clock
	Logger *slog.Logger
	Waits  func()
}

// Reader reads the mailboxes of the roles whose holders take their messages from this listener.
type Reader struct {
	service Service
	host    Host
	Options

	ctx     context.Context
	stop    context.CancelFunc
	reads   sync.WaitGroup
	mu      sync.Mutex
	stopped bool
	boxes   map[roleOf]*mailbox
	quiet   time.Time
	list    time.Time
	pause   time.Duration
}

// New makes a Reader that reads nothing until it hears of a role.
func New(service Service, host Host, options Options) *Reader {
	ctx, stop := context.WithCancel(context.Background())
	return &Reader{service: service, host: host, Options: options, ctx: ctx, stop: stop, boxes: map[roleOf]*mailbox{}, pause: firstPause}
}

// Stop ends every read and waits for them.
func (r *Reader) Stop() {
	r.mu.Lock()
	r.stopped = true
	r.stop()
	r.mu.Unlock()
	r.reads.Wait()
}

// Push says that mail can wait for the session that holds a role: the service said so, or the session has
// just claimed the role. It reads the mailbox from the start for a new epoch, and for other rights of the
// session, with which it may see copies that the service passed over before.
func (r *Reader) Push(mail native.RolePassMail) {
	by, ours := r.host.Caller(mail.Session)
	if !ours {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if b := r.boxLocked(by, mail.HeldRole); b != nil {
		b.act(by)
		r.readLocked(b)
	}
}

// Reconnected reads each role again, since a push can be lost with the connection.
func (r *Reader) Reconnected() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.quiet, r.list = time.Time{}, time.Time{}
	for _, b := range r.boxes {
		r.readLocked(b)
	}
}

// Watch asks the service who holds which role, at once, after each reconnect and each minute, while hears
// answers false: no push reaches this listener then. A listener that never gets one gives an interval in
// which it reads the roles that it knows.
func (r *Reader) Watch(hears func() bool, known time.Duration) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.stopped {
		return
	}
	r.reads.Go(func() {
		var read time.Time
		for {
			now := r.Clock.Now()
			if !hears() && r.listDue(now) {
				r.listed(now, r.listHolders())
			}
			if known > 0 && !now.Before(read) {
				read = now.Add(known)
				r.readKnown()
			}
			if r.Clock.Sleep(r.ctx, lookEvery) != nil {
				return
			}
		}
	})
}

func (r *Reader) listDue(now time.Time) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return !now.Before(r.list)
}

func (r *Reader) listed(at time.Time, err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	switch {
	case err == nil:
		r.list, r.pause = at.Add(listEvery), firstPause
	case r.ctx.Err() == nil:
		if r.pause == firstPause {
			r.Logger.Warn("the role service did not say who holds which role; the listener asks again, and logs this once until it is answered", "error", err)
		}
		r.list, r.pause = at.Add(r.pause), min(2*r.pause, mostPause)
	}
}

func (r *Reader) listHolders() error {
	for ask := (native.RoleHoldersRequest{}); ; {
		var answer native.RoleHoldersAnswer
		err := r.bounded(r.ctx, callWait, func(ctx context.Context) (err error) {
			answer, err = r.service.Holders(ctx, ask)
			return err
		})
		if err == nil && answer.Result != native.RoleHoldersResultPage {
			err = errLater
		}
		if err != nil {
			return err
		}
		for _, held := range answer.Holders {
			r.Push(native.RolePassMail{HeldRole: held.HeldRole, Session: held.Session})
		}
		if answer.Next == "" {
			return nil
		}
		ask.After = answer.Next
	}
}

func (r *Reader) readKnown() {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, b := range r.boxes {
		if !b.reading {
			r.readLocked(b)
		}
	}
}

func (r *Reader) boxLocked(by native.VerifiedDelegatedCaller, held native.HeldRole) *mailbox {
	of := roleOf{by.Session, held.Project, held.Role}
	b := r.boxes[of]
	if b != nil && b.epoch > held.HolderEpoch {
		return nil
	}
	if b == nil || b.epoch < held.HolderEpoch {
		b = &mailbox{
			roleOf: of, epoch: held.HolderEpoch, by: by,
			places: map[string]uint64{}, taken: map[string]bool{}, passed: map[string]uint64{}, owed: map[string]uint64{},
			refused: map[string]native.RoleRefuseRequest{}, wake: make(chan struct{}, 1),
		}
		r.boxes[of] = b
	}
	return b
}

func (r *Reader) readLocked(b *mailbox) {
	b.wanted = true
	if b.reading {
		select {
		case b.wake <- struct{}{}:
		default:
		}
		return
	}
	if !r.stopped {
		b.reading = true
		r.reads.Go(func() { r.read(b) })
	}
}

func (r *Reader) read(b *mailbox) {
	pause := firstPause
	for r.nextRead(b) {
		if r.host.ServedHere(r.ctx, b.held()) {
			r.drop(b.session, b.held())
			return
		}
		later, err := r.page(b)
		if err == nil {
			pause = firstPause
			continue
		}
		if r.ctx.Err() != nil {
			return
		}
		r.Logger.Warn("a role's mail could not be taken from the role service; the listener reads again",
			"role", b.role, "project", b.project, "session_id", b.session, "error", err)
		timer := r.Clock.NewTimer(max(later, pause))
		pause = min(2*pause, mostPause)
		select {
		case <-r.ctx.Done():
		case <-b.wake:
		case <-timer.C():
		}
		timer.Stop()
		r.mu.Lock()
		b.wanted = true
		r.mu.Unlock()
	}
}

func (r *Reader) nextRead(b *mailbox) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	b.reading = b.wanted && r.boxes[b.roleOf] == b && r.ctx.Err() == nil
	b.wanted = false
	return b.reading
}

var errLater = errors.New("the role service answers that nobody can say now")

func (r *Reader) page(b *mailbox) (later time.Duration, err error) {
	r.repeatEnds(b)
	now, ours := r.host.Caller(b.session)
	r.mu.Lock()
	if ours {
		b.act(now)
	}
	by, after, gap, turn := b.by, b.after, b.gap, b.turn
	r.mu.Unlock()
	page, err := r.catchup(r.ctx, by, native.RoleCatchupRequest{HeldRole: b.held(), After: after}, callWait)
	switch {
	case err != nil:
		return 0, err
	case page.Result == native.RoleCatchupResultUnavailable:
		return time.Duration(page.RetryAfterMs) * time.Millisecond, errLater
	case page.Result != native.RoleCatchupResultPage:
		if !r.forget(b) && page.Result == native.RoleCatchupResultSuperseded {
			return 0, errors.New("the role has another holder, and a receipt for it is still owed")
		}
		return 0, nil
	}
	if page.GapAt != 0 && page.GapAt != gap {
		if err := r.bounded(r.ctx, callWait, func(ctx context.Context) error { return r.host.TellGap(ctx, b.session, b.held(), page.GapAt) }); err != nil {
			return 0, fmt.Errorf("the word about a gap: %w", err)
		}
		r.mu.Lock()
		b.gap = page.GapAt
		clear(b.taken)
		if after != 0 {
			b.fromTheStart()
			b.wanted = true
			r.mu.Unlock()
			return 0, nil
		}
		r.mu.Unlock()
	}
	for _, copied := range page.Copies {
		if err := r.take(b, copied); err != nil {
			return 0, err
		}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if b.turn == turn {
		b.after = page.Next
	}
	b.wanted = b.wanted || page.More
	if !b.wanted && len(b.refused) > 0 {
		return 0, fmt.Errorf("a refusal of a message: %w", errLater)
	}
	return 0, nil
}

func (r *Reader) repeatEnds(b *mailbox) {
	r.mu.Lock()
	owed := slices.Sorted(maps.Keys(b.owed))
	refused := slices.SortedFunc(maps.Values(b.refused), func(one, other native.RoleRefuseRequest) int { return cmp.Compare(one.Seq, other.Seq) })
	r.mu.Unlock()
	for _, copyID := range owed {
		if _, err := r.receipt(r.ctx, b, copyID, true); err != nil {
			return
		}
	}
	for _, ask := range refused {
		if r.refuse(b, ask) != nil {
			return
		}
	}
}

func (r *Reader) take(b *mailbox, copied native.RoleMailCopy) error {
	r.mu.Lock()
	b.places[copied.Copy] = copied.Seq
	taken, passed := b.taken[copied.Copy], b.passed[copied.Copy]
	r.mu.Unlock()
	if taken {
		return nil
	}
	m := Message{Session: b.session, Held: b.held(), Copy: copied, PassedOver: passed}
	var refusal string
	var newer *native.UnsupportedEnvelopeFormatError
	_, err := native.ReadEnvelope([]byte(copied.Body))
	switch {
	case errors.As(err, &newer):
		r.Logger.Error("a role's message has a newer format and stays in the role's mailbox", "role", b.role, "project", b.project, "copy", copied.Copy)
		if r.Waits != nil {
			r.Waits()
		}
		r.took(b, copied, passed)
		return nil
	case err == nil:
		if m.Item, err = roleframe.DecodeEnvelope([]byte(copied.Body)); err == nil {
			err = m.Item.Validate()
		}
	}
	if err != nil {
		r.Logger.Error("a role's message cannot be read and is refused", "role", b.role, "project", b.project, "copy", copied.Copy)
		refusal = native.RefuseKindUnreadable
	} else {
		refusal = r.host.Refusal(b.session, m.Item)
	}
	if refusal == "" {
		err := r.bounded(r.ctx, callWait, func(ctx context.Context) error { return r.host.Store(ctx, m) })
		switch {
		case err == nil:
			r.took(b, copied, passed)
			return nil
		case !errors.Is(err, ErrTooLarge):
			return fmt.Errorf("copy %s is not stored: %w", copied.Copy, err)
		}
		r.Logger.Error("a role's message is larger than the log takes and is refused", "role", b.role, "project", b.project, "copy", copied.Copy)
		refusal = native.RefuseKindHostRefused
	}
	ask := native.RoleRefuseRequest{
		RoleReceiptRequest: native.RoleReceiptRequest{HeldRole: m.Held, Copy: copied.Copy, Seq: copied.Seq},
		Reason:             native.DeadLetterReason{Kind: refusal},
	}
	r.mu.Lock()
	b.refused[copied.Copy] = ask
	r.mu.Unlock()
	return r.refuse(b, ask)
}

// refuse keeps a refusal until the service has done it: a page shows no copy whose end has begun, so the listener
// would not meet it again.
func (r *Reader) refuse(b *mailbox, ask native.RoleRefuseRequest) error {
	r.mu.Lock()
	by := b.by
	r.mu.Unlock()
	var answer native.RoleEndAnswer
	err := r.bounded(r.ctx, callWait, func(ctx context.Context) (err error) {
		answer, err = r.service.Refuse(ctx, by, ask)
		return err
	})
	if err == nil && answer.Result != native.RoleEndResultUnavailable {
		r.ended(b, ask.Copy)
	}
	return err
}

func (r *Reader) took(b *mailbox, copied native.RoleMailCopy, passed uint64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if b.passed[copied.Copy] == passed {
		b.taken[copied.Copy] = true
	}
}

func (r *Reader) bounded(ctx context.Context, wait time.Duration, do func(context.Context) error) error {
	ctx, cancel := clock.WithShownTimeout(r.Clock, ctx, wait)
	defer cancel()
	return do(ctx)
}

func (r *Reader) catchup(ctx context.Context, by native.VerifiedDelegatedCaller, ask native.RoleCatchupRequest, wait time.Duration) (answer native.RoleCatchupAnswer, err error) {
	err = r.bounded(ctx, wait, func(ctx context.Context) error {
		answer, err = r.service.Catchup(ctx, by, ask)
		return err
	})
	return answer, err
}

func (r *Reader) forget(b *mailbox) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	clear(b.refused)
	if len(b.owed) > 0 {
		b.fromTheStart()
		return false
	}
	if r.boxes[b.roleOf] == b {
		delete(r.boxes, b.roleOf)
	}
	return true
}

// Judge asks the service whether session holds the role with the epoch of held and whether the copy
// still stands. A copy that the client has acknowledged gets its receipt first, and is then Receipted. After
// a call without an answer every copy waits for a moment without a call, so that a silent service holds
// no other message of the session back. Each answer goes by the rights that the session has now.
// Where a listener serves the role again, each message that was unread at the service has gone to the listeners, so the
// copy is Receipted, and a receipt that is still owed for it is dropped.
// At is the number of the message in the log. A session that is passed over there can get the right to see the
// copy back, and then the copy is stored again.
func (r *Reader) Judge(ctx context.Context, session string, held native.HeldRole, copyID string, at uint64) Verdict {
	if r.host.ServedHere(ctx, held) {
		r.drop(session, held)
		return Receipted
	}
	b, ours := r.boxOf(session, held)
	switch {
	case !ours:
		return Wait
	case b == nil:
		return PassOver
	}
	r.mu.Lock()
	place, owed := b.owed[copyID]
	by := b.by
	quiet := r.Clock.Now().Before(r.quiet)
	r.mu.Unlock()
	switch {
	case quiet:
		return Wait
	case !owed:
		_, verdict, _ := r.find(ctx, b, copyID)
		if verdict == PassOver && !r.passOver(b, copyID, by, at) {
			return Wait
		}
		return verdict
	case r.Done(ctx, session, held, copyID, place):
		return Receipted
	}
	return Wait
}

func (r *Reader) drop(session string, held native.HeldRole) {
	r.mu.Lock()
	defer r.mu.Unlock()
	of := roleOf{session, held.Project, held.Role}
	if b := r.boxes[of]; b != nil && b.epoch == held.HolderEpoch {
		delete(r.boxes, of)
	}
}

func (r *Reader) boxOf(session string, held native.HeldRole) (b *mailbox, ours bool) {
	by, ours := r.host.Caller(session)
	r.mu.Lock()
	defer r.mu.Unlock()
	b = r.boxes[roleOf{session, held.Project, held.Role}]
	known := b != nil && b.epoch == held.HolderEpoch
	switch {
	case ours && known:
		b.act(by)
	case ours:
		b = r.boxLocked(by, held)
	case !known:
		b = nil
	}
	return b, ours
}

func (r *Reader) find(ctx context.Context, b *mailbox, copyID string) (uint64, Verdict, error) {
	r.mu.Lock()
	by, place := b.by, b.places[copyID]
	r.mu.Unlock()
	ask := native.RoleCatchupRequest{HeldRole: b.held()}
	if place != 0 {
		ask.After, ask.Limit = place-1, 1
	}
	for {
		page, err := r.catchup(ctx, by, ask, judgeWait)
		if err != nil {
			if ctx.Err() == nil {
				r.mu.Lock()
				r.quiet = r.Clock.Now().Add(quietFor)
				r.mu.Unlock()
			}
			return 0, Wait, err
		}
		switch page.Result {
		case native.RoleCatchupResultPage:
		case native.RoleCatchupResultSuperseded:
			r.forget(b)
			return 0, PassOver, nil
		default:
			return 0, Wait, nil
		}
		found := uint64(0)
		r.mu.Lock()
		for _, copied := range page.Copies {
			b.places[copied.Copy] = copied.Seq
			if copied.Copy == copyID {
				found = copied.Seq
			}
		}
		r.mu.Unlock()
		switch {
		case found != 0:
			return found, Give, nil
		case place != 0:
			place, ask.After, ask.Limit = 0, 0, 0
		case page.More:
			ask.After = page.Next
		default:
			return 0, PassOver, nil
		}
	}
}

func (r *Reader) passOver(b *mailbox, copyID string, by native.VerifiedDelegatedCaller, at uint64) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !b.sees(by) {
		return false
	}
	b.end(copyID)
	b.passed[copyID] = at
	return true
}

func (r *Reader) ended(b *mailbox, copyID string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	b.end(copyID)
	delete(b.passed, copyID)
}

func (b *mailbox) end(copyID string) {
	delete(b.places, copyID)
	delete(b.taken, copyID)
	delete(b.owed, copyID)
	delete(b.refused, copyID)
}

// Done sends the receipt for a copy whose message the client has acknowledged, and answers whether
// nothing more is owed for it: the service took it, or the role has another holder. A receipt that the
// service did not take goes out again before each read of the mailbox, and each repeat looks the copy up
// first: for a number at which the copy does not stand, the service ends nothing and says that it is done.
// Where the service does not show the copy, the receipt names the number that it had when it was stored: the
// session can have claimed the role there itself, or the end of the copy can have begun, and then its receipt
// still counts. A session whose record cannot be read has its receipt by the rights that it had.
func (r *Reader) Done(ctx context.Context, session string, held native.HeldRole, copyID string, stored uint64) bool {
	b, ours := r.boxOf(session, held)
	if b == nil {
		return ours
	}
	r.mu.Lock()
	_, repeated := b.owed[copyID]
	b.owed[copyID] = cmp.Or(b.places[copyID], stored, b.owed[copyID])
	r.mu.Unlock()
	done, _ := r.receipt(ctx, b, copyID, repeated)
	return done
}

func (r *Reader) receipt(ctx context.Context, b *mailbox, copyID string, repeated bool) (done bool, err error) {
	r.mu.Lock()
	by, place, known := b.by, b.places[copyID], b.owed[copyID]
	r.mu.Unlock()
	if place == 0 || repeated {
		var verdict Verdict
		if place, verdict, err = r.find(ctx, b, copyID); verdict == Wait {
			return false, err
		}
		place = cmp.Or(place, known)
	}
	if place == 0 {
		r.ended(b, copyID)
		return true, nil
	}
	var answer native.RoleEndAnswer
	err = r.bounded(ctx, callWait, func(ctx context.Context) (err error) {
		answer, err = r.service.Receipt(ctx, by, native.RoleReceiptRequest{HeldRole: b.held(), Copy: copyID, Seq: place})
		return err
	})
	if err != nil || answer.Result == native.RoleEndResultUnavailable {
		return false, err
	}
	r.ended(b, copyID)
	return true, nil
}
