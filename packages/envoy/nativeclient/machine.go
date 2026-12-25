package nativeclient

import (
	"cmp"
	"errors"
	"fmt"
	"math"
	"slices"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// The machine is pure: it starts no goroutine, reads no clock, does no I/O and draws no random
// number. Every Input carries the moment it happened (Now), every wait is an Effect (Arm) that comes
// back as a TimerFired input, and the one source of request ids is Config.NewRequestID, and of
// change ids Config.NewChangeID. The NATS adapter that drives a session and the replay of the
// delivery-promise model therefore drive the same rules, one Input at a time, and a test drives
// each rule with no real period.
//
// A context's work runs one item at a time, in order: one copy or gap is with the host, or one
// position write is in flight, and the next waits for it. So a receipt is durable before the next
// message counts as received, and a reset of the view (a new registration, a replaced stream)
// never meets a copy of the view it replaces. Each role mailbox the context holds runs its own
// items the same way, beside the context's, and its receipts one at a time (machine_roles.go).

const (
	// DefaultHeartbeat is the tail check's period when Periods.Heartbeat is zero.
	DefaultHeartbeat = time.Minute
	// DefaultBufferFrames and DefaultBufferBytes bound a context's live buffer when the Config's
	// bounds are zero.
	DefaultBufferFrames = 1024
	DefaultBufferBytes  = 64 << 20
	// DefaultReadBound is the catch-up service's D default.
	DefaultReadBound = 5 * time.Minute
	// DefaultRoleAnswer is Periods.RoleAnswer when it is zero.
	DefaultRoleAnswer = 10 * time.Second
	// DefaultRolePageFrames and DefaultRolePageBytes are the bounds of each page of an ordered role
	// read when RoleBuffer's are zero: the most frames a request may name, and 16 MiB.
	DefaultRolePageFrames = native.StoredReadPageMaxItems
	DefaultRolePageBytes  = 16 << 20

	// repeatsFlush is how soon a raised repeats count is durable with no later mail.
	repeatsFlush = time.Second
	// watermarkEvery is how often, at most, a context's retention watermark moves.
	watermarkEvery = time.Hour
)

// DefaultCatchupAnswer is R, the session export's response threshold, and DefaultRetry the retry
// interval of the service's unavailable answer: the defaults of Periods.CatchupAnswer and
// Periods.Retry.
const (
	DefaultCatchupAnswer = listenerwire.CatchupResponseThresholdDefaultMs * time.Millisecond
	DefaultRetry         = listenerwire.CatchupUnavailableRetryAfterMs * time.Millisecond
)

// mailboxRetention is a session copy's age in its mailbox, its Nats-TTL.
var mailboxRetention = func() time.Duration {
	d, err := time.ParseDuration(native.FanoutCopyTTL)
	if err != nil {
		panic(fmt.Sprintf("nativeclient: native.FanoutCopyTTL %q is no duration: %v", native.FanoutCopyTTL, err))
	}
	return d
}()

// Config is a session's native contexts and the periods and bounds its machine keeps.
type Config struct {
	// Session is the session id (native.ValidNativeSessionID).
	Session  string
	Contexts []ContextConfig
	Periods  Periods
	// Retention is the catch-up service's retention-gap rule, which the machine reads to know,
	// before a read's first copy, that the read reports a retention gap.
	Retention RetentionRule
	// BufferFrames and BufferBytes bound each context's unhandled frames. A full live buffer is
	// discarded and read again; an inherited read keeps an authorized prefix so a larger page
	// can make durable progress before the next attempt.
	BufferFrames int
	BufferBytes  int
	// RoleBuffer bounds each role mailbox's live buffer and the pages of its ordered role read.
	RoleBuffer RoleBuffer
	// NewRequestID draws the request id of each catch-up service request: 32 lowercase hex
	// characters of 128 random bits.
	NewRequestID func() string
	// NewChangeID draws the change id of each context change, a registration, a follow, an unfollow
	// or a retirement, when the change sends its first attempt: 32 lowercase hex characters of 128
	// random bits, which every attempt of that change carries. An error draws none: the change counts it
	// (CountChangeIDFailed) and draws again after Periods.Retry.
	NewChangeID func() (string, error)
}

// ContextConfig is one native context of the session.
type ContextConfig struct {
	// ID is the context id (native.ContextID of the session's token answer).
	ID string
	// Scope, ReadOnly and Projects are the token answer's scope, which the context id hashes, and
	// Topics the follows the host holds: what a registration of the context sends.
	Scope    string
	ReadOnly bool
	Projects []string
	Topics   []string
	// Position is the context's position as envoy_session_positions holds it, or nil for a context
	// with none, which the machine registers before it reads.
	Position *native.NativePosition
	// Activated says the context's activation point is 0: it was registered when its session
	// started and has had no registration since, so its view is its own mailbox from the start. A
	// context with a position whose activation point is unknown reads its merged view, which also
	// holds every copy of its own mailbox, until it passes its activation point. Where a restore
	// bounds its identity and its registration was captured before that restore, it first reads
	// the merged view again from 0, since only the restored prefix says whether the restore kept its
	// registration's marker; the frames at or below read_seq pass again with no host call. With no
	// Position, the context registers again regardless of Activated, and learns its new activation
	// point from that registration's marker.
	Activated bool
	// Roles are the role leases the context holds, whose role mailboxes it reads.
	Roles []HeldRole
}

// RoleBuffer is each role mailbox's live buffer: its capacity, the bounds of each page of its
// ordered role read, which every request carries, and the reserve it keeps for live frames while
// it reads. A page's frames are held apart from the live frames. While the mailbox reads, a live
// frame that finds the reserve full is discarded, displaces no frame of the page and restarts
// nothing: the read goes on past its sequence, since the copy stays stored. While it reads
// nothing, a live frame that finds the capacity full is discarded with every frame the buffer
// holds, and the mailbox reads past them. NewMachine refuses a capacity smaller than the page's
// bounds plus the reserve, and page bounds a request cannot carry.
type RoleBuffer struct {
	// Frames and Bytes are the capacity. Zero is DefaultBufferFrames and DefaultBufferBytes.
	Frames int
	Bytes  int
	// PageFrames is each page's frame bound, from 1 to native.StoredReadPageMaxItems, and zero is
	// DefaultRolePageFrames. PageBytes is its byte bound, from native.RoleServiceFrameMaxBytes, so
	// that every page holds a frame, to native.JSONSequenceMax, and zero is DefaultRolePageBytes.
	PageFrames int
	PageBytes  int
	// ReserveFrames and ReserveBytes are the reserve. Zero is the capacity less the page's bound.
	ReserveFrames int
	ReserveBytes  int
}

// HeldRole is a role lease a context holds: the role the claim request named, and the granted
// claim's answer (listenerwire.DecodeRoleClaimAnswer), whose holder is the machine's session. The
// answer carries no role of its own. Each project of the answer names one role mailbox,
// native.RoleMailboxSubject(project, role), with its handled position and its expiry floor; an
// answer with no project holds no mailbox.
type HeldRole struct {
	Role  string
	Claim listenerwire.RoleClaimAnswer
}

// Periods are the machine's waits.
type Periods struct {
	// Heartbeat is the period of a context's tail check. Zero is DefaultHeartbeat.
	Heartbeat time.Duration
	// CatchupAnswer is R: a request with no answer after it is lost, and the machine asks again
	// under a new request id. Zero is DefaultCatchupAnswer.
	CatchupAnswer time.Duration
	// Retry is the wait before a step is tried again where no answer names one (a host that
	// answers wait or error, a position write or a request that failed), and the least wait an
	// answer's retry_after_ms can ask for. Zero is DefaultRetry.
	Retry time.Duration
	// RoleAnswer is the wait for a role receipt's or a lease read's answer: a receipt with no
	// answer after it has an unknown result, which a lease read resolves, and a lease read with
	// none is read again. Zero is DefaultRoleAnswer.
	RoleAnswer time.Duration
}

// RetentionRule is the catch-up service's rule for a session mailbox's retention gap: a read that
// starts at service time t reports one when t + ReadBound ≥ accounted_at + Mailbox − 2·ClockSkew.
// The machine applies it to the latest service time an answer gave it, so a read the rule already
// covers reports its gap before its first copy.
type RetentionRule struct {
	// Mailbox is the mailbox retention. Zero is a session copy's Nats-TTL (native.FanoutCopyTTL).
	Mailbox time.Duration
	// ReadBound is D, the longest read. Zero is DefaultReadBound.
	ReadBound time.Duration
	// ClockSkew is S, the skew between the service's clock and every NATS server's. Zero is
	// contracts.ClockSkewBound.
	ClockSkew time.Duration
}

// Machine is the native delivery state of one session's contexts. It is not safe for concurrent
// use: its driver feeds it one Input at a time and carries out the Effects in the order returned.
type Machine struct {
	session      string
	periods      Periods
	retention    RetentionRule
	bufferFrames int
	bufferBytes  int
	roleBuffer   RoleBuffer
	newRequestID func() string
	newChangeID  func() (string, error)
	contexts     map[string]*contextState
	// newerFormats keys each copy the host was told waits for a newer reader, so a reconnect or
	// a scope change's merged view that meets it again in this session neither counts nor tells.
	newerFormats map[newerFormatKey]struct{}
	// armed is the time each armed timer is set for.
	armed map[Timer]time.Time
	out   []Effect
	// tickets is the session's one ticket counter (ticket), of every host call of every context
	// and role mailbox, so a host's answer names one call however many contexts of one id the
	// session held.
	tickets uint64

	// moves are the old contexts of the scope changes in progress, in the order they began.
	moves []*contextState
	// ending says EndSession or Suspend was taken, suspended that it was Suspend, and closed that
	// the session's Close went out; report is every answer the end's retirements took, in the
	// order they came.
	ending    bool
	suspended bool
	closed    bool
	report    []RetirementReport
}

// contextState is one context's state.
type contextState struct {
	id       string
	mailbox  string
	scope    string
	readOnly bool
	projects []string
	topics   []string

	// pos is the position as the machine holds it; written is the record last sent to the bucket,
	// or the one the bucket held, and has no MailboxStreamID while there is none.
	pos     native.NativePosition
	written native.NativePosition

	registered bool
	// startActivated is the start's ContextConfig.Activated: a record a first write meets takes
	// activation point 0 by it (reconcilePosition).
	startActivated bool
	// registrations counts the registration results the context took, so a tail answer to a
	// request sent before a registration committed is told apart from one sent after it.
	registrations uint64
	reg           *registration

	subscribed bool
	// held is the mailbox_stream_id of the last tail answer to a request sent after the live
	// subscription was confirmed, "" until then.
	held string
	// replacing is the new identity a stream_replaced gap resets the view to, "" when none is
	// owed; replaceQueued says its notice waits in notices; restoredThrough is the restored_through
	// the tail answer that named that identity gave, nil when it named none.
	replacing       string
	replaceQueued   bool
	restoredThrough *uint64
	act             activation
	// reread is set while a start or a found record left the position's activation point unknown
	// and the read from 0 that may owe the activation its evidence has not ended (sendRead): the last
	// frame at or below read_seq that read passed again, or 0 before it passed any.
	reread *uint64

	tail *tailRequest
	// serviceAt is the latest catch-up service time an answer named.
	serviceAt time.Time

	reading bool
	// gapDue, gapReported and gapQueued are the pending attempt's retention gap: due before its
	// first copy above accounted_seq, reported to the host, or placed among its frames from its
	// answer. Each attempt starts them again (sendRead), so an attempt after a lost frame or answer
	// reports the gap the service carries again.
	gapDue      bool
	gapReported bool
	gapQueued   bool
	attempt     *attempt
	inherited   inheritedState
	// withheld counts the withheld items the context passed for one catch-up request, whose host is
	// told the count once that request's read ends (tellWithheld).
	withheld withheldCount
	// readHold is a read that waits for its retry timer after a refusal.
	readHold bool

	// frameBuffer is every frame taken and not yet handled or dropped, in arrival order, with the
	// retention gap a read's answer names placed among its frames, and arrivals numbers each frame
	// as it arrives.
	frameBuffer
	arrivals uint64

	notices []notice

	// item is the copy or gap with the host, hostWaiting one the host answered wait or error for.
	item        *item
	hostWaiting bool

	// formatWaiting stops reads and deliveries after a newer-format copy until a new connection
	// or stream identity meets it again.
	formatWaiting bool

	// writing is the position write in flight, writeHold one that failed and waits for its
	// retry, and writeQueued a write the context owes that waits for the one in flight.
	writing     *write
	writeHold   bool
	writeQueued bool
	writes      uint64

	// roles are the role leases the context holds, by role name in order, and attempts numbers
	// each role receipt and lease read the context sends. released are the role mailboxes a claim
	// no longer names whose host call is still out: its answer moves nothing, and no context works
	// the mailbox until it comes (handingOver).
	roles    []*roleState
	released []*roleMailbox
	attempts uint64

	// successor is, for a context a scope change stops, that change's new context (leaving).
	// predecessor is, for a new context, the old one whose last position write must be durable
	// before it reads.
	successor   *contextState
	predecessor *contextState
	// retiring is the context's retirement, at a scope change or the session's end.
	retiring *retirement
	// changes are the context's follows and unfollows in the order they came, the first in
	// progress, and recheckOwed says a retired or unknown refusal waits for a tail request sent
	// after it.
	changes     []*topicChange
	recheckOwed bool

	// challenge is the state the context is in until a registration replaces it, nil while it is
	// in none; pairMarker is a registration marker of its own mailbox naming another pair than the
	// position, held until the tail check it started answers.
	challenge  *challenge
	pairMarker *entry
	// question is the ticket of the question over a missing head with the host, 0 for none, and
	// overlap the recovery report with the host that overlaps a Handle: each is the context's
	// until the host returns, also once a later challenge replaces the one that asked it.
	question uint64
	overlap  *item
	// answeredNew says the host answered new for the context in this run, and acknowledged that the
	// library sent an acknowledged registration after that answer. Together with a challenge over
	// the creation record's bytes, they show that record is the library's own. A commit answer ends
	// neither: a restore after a landed commit leaves a lost mark at the head, never a bare creation
	// record.
	answeredNew  bool
	acknowledged bool
}

// challenge is a challenge the context took and what it owes for it: the binding as the challenge
// carried it, its generation_seen (zero for none) and its record key; missing says the host is
// asked first, over a missing head it has not answered known for; asking is the ticket of its
// question in flight, 0 for none, and askHold a failed question that waits for its retry; report
// is its report with the host, overlap one that overlaps a Handle; acked says the host answered the
// report with success, or new, so the registration that acknowledges the binding may go; own says
// the binding is the creation record of the context's own acknowledged registration in this run,
// which owes neither a question nor a report.
type challenge struct {
	binding native.ContextBinding
	seen    time.Time
	key     string
	missing bool
	own     bool
	asking  uint64
	askHold bool
	report  *item
	overlap bool
	acked   bool
}

// activation is what the machine knows of a context's activation point: known with its point, or
// the marker it waits for. With no restored_through, no recorded restore kept a copy of the stream,
// so the point is the registration marker of the registration in force, the one whose
// Envoy-Source-Seq is registration_seq and whose source stream's native.RegistrationStream is
// registration_stream. A restore's restored_through (through) can bound the identity stream the
// position is bound to. A marker at or below through is then one the restore kept, which cannot
// show that fan-out rebuilt the view, so it activates no context, and the point is the first
// marker stored above through that either is that registration marker or is a rebuild_complete
// marker under two conditions. First, the registration was captured under an earlier identity
// than stream (captured, of its pair: capture); one captured under stream committed after the
// restore that made stream, so fan-out stores its marker above through. Second, kept holds: the
// mailbox holds that registration's marker at or below through, so the restore kept it and
// fan-out need store none of it above through. Without kept, the registration's marker was stored
// after the restore or will be. Once the point is known, a marker stored after it moves nothing. A
// marker at or below floor, the mailbox_seq the context kept when its pair last changed or held at
// its start, is one it passed under an earlier registration, so it activates nothing either: the
// resolved pair can come back to one an earlier marker names. Such a marker still sets kept, since
// it names the pair in force. Only the read sets kept (meet), and a new pair clears it.
// setActivation is the one writer.
type activation struct {
	known    bool
	point    uint64
	through  *uint64
	stream   string
	floor    uint64
	kept     bool
	captured string
	of       native.ContextRetirementPair
}

// capture is the identity the registration at pair was captured under, "" while the context has
// learned none.
func (a activation) capture(pair native.ContextRetirementPair) string {
	if a.of != pair {
		return ""
	}
	return a.captured
}

type tailPurpose int

const (
	// tailConnect is the tail request that follows a confirmed subscription.
	tailConnect tailPurpose = iota
	// tailIdentity is one a frame naming an identity the context does not hold started.
	tailIdentity
	// tailHeartbeat is the heartbeat's tail check.
	tailHeartbeat
	// tailRecheck is the check a retired or unknown refusal of a change, a read or a retirement
	// starts, or a registration refused registration_moved.
	tailRecheck
	// tailPair is the check a registration marker naming another pair than the position starts.
	tailPair
)

// tailRequest is a context's one tail request: pending, or waiting for its retry timer.
type tailRequest struct {
	id string
	// sentAt is the arrival number of the last frame taken when the request was sent: the answer
	// decides every frame numbered at or below it.
	sentAt  uint64
	purpose tailPurpose
	pending bool
	// recheck says the request went after a retired or unknown refusal, so its result decides it,
	// pair that it went while a registration marker waits for it (pairMarker), and moved that it
	// went while the registration was refused registration_moved (registration.moved).
	recheck bool
	pair    bool
	moved   bool
	// registrations is the context's registrations when the request went.
	registrations uint64
	progress      native.ProgressReport
}

// registration is one registration of a context: its change id, "" until its first attempt draws
// it, which every attempt keeps, and the request id of its latest attempt, which is pending until
// that attempt has its answer; and, for the registration that follows a challenge's report or a
// host's answer new, the binding it acknowledges, as the challenge carried it. moved says catch-up
// refused it registration_moved: it committed nothing, it goes no more, and a tail check sent after
// that refusal decides the context in its place.
type registration struct {
	change       string
	id           string
	pending      bool
	retryAt      time.Time
	failed       error
	moved        bool
	acknowledges *native.ContextBinding
}

// attempt is one catch-up attempt: its request id, its chain head (its start cursor, then its
// last accepted frame), and whether it takes frames still. A closed attempt with a result
// completes its read once its accepted frames are handled; one without a result starts the next
// attempt.
type attempt struct {
	id     string
	head   uint64
	closed bool
	result *listenerwire.CatchupFramesResult
}

type entryState int

const (
	// entryWaiting is a frame whose identity no tail answer has decided yet.
	entryWaiting entryState = iota
	// entryChained is a catch-up frame its attempt's chain accepted, or a read's retention gap.
	entryChained
	// entryLive is a republished frame that waits for live handling.
	entryLive
	// entryReplay is an operator replay's copy that waits for the host, apart from any read.
	entryReplay
	entryInherited
)

// entry is one buffered frame, or a gap a read's answer named (frame zero, gap set) among a read's
// frames. A copy frame holds its copy, the permanent refusal it takes its place with, whose reason
// and detail a role copy's refusal receipt carries, or, for a newer envelope format, the copy that
// waits for a newer reader.
type entry struct {
	frame   native.Frame
	copy    *Copy
	refusal *deadLetter
	newer   *NewerFormatCopy
	replay  bool
	gap     *Gap
	size    int
	// arrived numbers the frame among every frame the context took.
	arrived uint64
	state   entryState
	// tailStarted says the frame started a tail request, which it does at most once, and
	// pairChecked that a registration marker's tail check found the position's pair in force.
	tailStarted bool
	pairChecked bool
}

// framed says the entry is a frame: DecodeFrame takes no frame at sequence 0.
func (e *entry) framed() bool {
	return e.frame.Sequence != 0
}

// isCopy says the entry is a data copy's frame: one the host can be given, a refused one, or one
// that waits for a newer reader.
func (e *entry) isCopy() bool {
	return e.copy != nil || e.refusal != nil || e.newer != nil
}

// frameBuffer is a buffer of entries in arrival order, a context's or a role mailbox's. frames and
// bytes measure its frames against the machine's bounds; a gap a read's answer placed among them
// counts in neither.
type frameBuffer struct {
	buf    []*entry
	frames int
	bytes  int
}

// push appends frame e.
func (b *frameBuffer) push(e *entry) {
	b.buf = append(b.buf, e)
	b.frames++
	b.bytes += e.size
}

// remove takes entry i out of the buffer.
func (b *frameBuffer) remove(i int) {
	if e := b.buf[i]; e.framed() {
		b.frames--
		b.bytes -= e.size
	}
	b.buf = slices.Delete(b.buf, i, i+1)
}

// first is the index of the first entry in state s, or -1.
func (b *frameBuffer) first(s entryState) int {
	return slices.IndexFunc(b.buf, func(e *entry) bool { return e.state == s })
}

// overBound says one more frame of size bytes would take buffer b past one of the machine's
// bounds.
func (m *Machine) overBound(b *frameBuffer, size int) bool {
	return b.frames+1 > m.bufferFrames || b.bytes+size > m.bufferBytes
}

type noticeKind int

const (
	// noticeReplaced shows the stream_replaced gap and restarts the view under the new identity.
	noticeReplaced noticeKind = iota
	// noticeRegistered takes a registration answer.
	noticeRegistered
)

// notice is work the machine itself makes, which goes before any frame.
type notice struct {
	kind noticeKind
	reg  *listenerwire.CatchupRegisterResult
}

// item is the copy or gap with the host, or the permanent refusal whose dead letter is in
// progress: frame is the frame it passes, nil for a gap the machine learned from an answer and for
// a replay.
type item struct {
	ticket  uint64
	frame   *native.Frame
	copy    *Copy
	gap     *Gap
	refusal *deadLetter
}

type write struct {
	id  uint64
	rec native.NativePosition
}

// NewMachine is the machine of cfg's contexts, or an error naming what cfg gets wrong.
func NewMachine(cfg Config) (*Machine, error) {
	if !native.ValidNativeSessionID(cfg.Session) {
		return nil, fmt.Errorf("nativeclient: %q is not a session id of the native path", cfg.Session)
	}
	if cfg.NewRequestID == nil {
		return nil, errors.New("nativeclient: Config.NewRequestID is nil")
	}
	if cfg.NewChangeID == nil {
		return nil, errors.New("nativeclient: Config.NewChangeID is nil")
	}
	if len(cfg.Contexts) == 0 {
		return nil, errors.New("nativeclient: a session has at least one context")
	}
	periods, err := withDefaults(cfg.Periods)
	if err != nil {
		return nil, err
	}
	retention, err := retentionWithDefaults(cfg.Retention)
	if err != nil {
		return nil, err
	}
	if cfg.BufferFrames < 0 || cfg.BufferBytes < 0 {
		return nil, errors.New("nativeclient: a buffer bound is negative")
	}
	bufferFrames, bufferBytes := cmp.Or(cfg.BufferFrames, DefaultBufferFrames), cmp.Or(cfg.BufferBytes, DefaultBufferBytes)
	roleBuffer, err := roleBufferWithDefaults(cfg.RoleBuffer)
	if err != nil {
		return nil, err
	}
	m := &Machine{
		session:      cfg.Session,
		periods:      periods,
		retention:    retention,
		bufferFrames: bufferFrames,
		bufferBytes:  bufferBytes,
		roleBuffer:   roleBuffer,
		newRequestID: cfg.NewRequestID,
		newChangeID:  cfg.NewChangeID,
		contexts:     make(map[string]*contextState, len(cfg.Contexts)),
		armed:        make(map[Timer]time.Time),
	}
	for _, cc := range cfg.Contexts {
		c, err := newContextState(cfg.Session, cc)
		if err != nil {
			return nil, err
		}
		if _, dup := m.contexts[c.id]; dup {
			return nil, fmt.Errorf("nativeclient: context %s is named twice", c.id)
		}
		for _, r := range c.roles {
			for _, mb := range r.mailboxes {
				if other := m.roleMailboxHolder(c, mb.subject); other != nil {
					return nil, fmt.Errorf("nativeclient: role mailbox %s is held by contexts %s and %s", mb.subject, other.id, c.id)
				}
			}
		}
		m.contexts[c.id] = c
	}
	return m, nil
}

func withDefaults(p Periods) (Periods, error) {
	if p.Heartbeat < 0 || p.CatchupAnswer < 0 || p.Retry < 0 || p.RoleAnswer < 0 {
		return p, errors.New("nativeclient: a period is negative")
	}
	p.Heartbeat = cmp.Or(p.Heartbeat, DefaultHeartbeat)
	p.CatchupAnswer = cmp.Or(p.CatchupAnswer, DefaultCatchupAnswer)
	p.Retry = cmp.Or(p.Retry, DefaultRetry)
	p.RoleAnswer = cmp.Or(p.RoleAnswer, DefaultRoleAnswer)
	return p, nil
}

func retentionWithDefaults(r RetentionRule) (RetentionRule, error) {
	if r.Mailbox < 0 || r.ReadBound < 0 || r.ClockSkew < 0 {
		return r, errors.New("nativeclient: a retention rule's duration is negative")
	}
	r.Mailbox = cmp.Or(r.Mailbox, mailboxRetention)
	r.ReadBound = cmp.Or(r.ReadBound, DefaultReadBound)
	r.ClockSkew = cmp.Or(r.ClockSkew, contracts.ClockSkewBound)
	return r, nil
}

// roleBufferWithDefaults is b with its defaults, or an error naming a bound that leaves a page no
// room beside the reserve, or that a request cannot carry.
func roleBufferWithDefaults(b RoleBuffer) (RoleBuffer, error) {
	if b.Frames < 0 || b.Bytes < 0 || b.PageFrames < 0 || b.PageBytes < 0 || b.ReserveFrames < 0 || b.ReserveBytes < 0 {
		return b, errors.New("nativeclient: a role buffer bound is negative")
	}
	b.Frames, b.Bytes = cmp.Or(b.Frames, DefaultBufferFrames), cmp.Or(b.Bytes, DefaultBufferBytes)
	b.PageFrames, b.PageBytes = cmp.Or(b.PageFrames, DefaultRolePageFrames), cmp.Or(b.PageBytes, DefaultRolePageBytes)
	if b.PageFrames > native.StoredReadPageMaxItems {
		return b, fmt.Errorf("nativeclient: a role page's frame bound %d is above %d", b.PageFrames, native.StoredReadPageMaxItems)
	}
	if b.PageBytes < native.RoleServiceFrameMaxBytes || int64(b.PageBytes) > native.JSONSequenceMax {
		return b, fmt.Errorf("nativeclient: a role page's byte bound %d is not from the largest role service frame, %d, to %d", b.PageBytes, native.RoleServiceFrameMaxBytes, int64(native.JSONSequenceMax))
	}
	b.ReserveFrames = cmp.Or(b.ReserveFrames, max(b.Frames-b.PageFrames, 0))
	b.ReserveBytes = cmp.Or(b.ReserveBytes, max(b.Bytes-b.PageBytes, 0))
	if b.Frames < b.PageFrames+b.ReserveFrames || b.Bytes < b.PageBytes+b.ReserveBytes {
		return b, fmt.Errorf("nativeclient: a role mailbox's live buffer of %d frames and %d bytes is smaller than its page bound of %d frames and %d bytes plus its reserve of %d frames and %d bytes",
			b.Frames, b.Bytes, b.PageFrames, b.PageBytes, b.ReserveFrames, b.ReserveBytes)
	}
	return b, nil
}

func newContextState(sid string, cc ContextConfig) (*contextState, error) {
	mailbox, err := native.SessionMailboxSubject(sid, cc.ID)
	if err != nil {
		return nil, fmt.Errorf("nativeclient: context %q: %w", cc.ID, err)
	}
	c := &contextState{
		id:             cc.ID,
		mailbox:        mailbox,
		scope:          cc.Scope,
		readOnly:       cc.ReadOnly,
		projects:       slices.Compact(slices.Sorted(slices.Values(cc.Projects))),
		topics:         slices.Clone(cc.Topics),
		registered:     cc.Position != nil,
		startActivated: cc.Activated,
	}
	switch p := cc.Position; {
	case p != nil && cc.Activated:
		c.setActivation(activation{known: true})
	case p != nil:
		c.setActivation(activation{floor: p.MailboxSeq})
		c.reread = new(uint64)
	}
	c.pos.MailboxSubject = mailbox
	if p := cc.Position; p != nil {
		if p.MailboxSubject != mailbox {
			return nil, fmt.Errorf("nativeclient: context %s: its position names mailbox %q, not %q", cc.ID, p.MailboxSubject, mailbox)
		}
		if !native.ValidStreamID(p.MailboxStreamID) {
			return nil, fmt.Errorf("nativeclient: context %s: its position names no mailbox stream", cc.ID)
		}
		c.pos = *p
		c.written = *p
	}
	for _, h := range cc.Roles {
		if c.role(h.Role) != nil {
			return nil, fmt.Errorf("nativeclient: context %s holds role %q twice", cc.ID, h.Role)
		}
		r, err := newRoleState(sid, h)
		if err != nil {
			return nil, fmt.Errorf("nativeclient: context %s: %w", cc.ID, err)
		}
		c.addRole(r)
	}
	return c, nil
}

// Step takes one input and returns the effects it calls for, in order. An input of a context the
// machine does not hold changes nothing and returns one Count, and so does every input after the
// session's Close.
func (m *Machine) Step(in Input) []Effect {
	if m.closed {
		return []Effect{Count{Context: in.contextID(), Reason: CountSessionEnded}}
	}
	now := in.when()
	switch in := in.(type) {
	case EndSession:
		m.endSession(now)
		return m.flush()
	case Suspend:
		m.suspend()
		return m.flush()
	case ChangeScope:
		m.changeScope(in)
		m.moveScopes(now)
		return m.flush()
	case ChangeTopics:
		m.takeTopics(now, in)
		return m.flush()
	}
	c, ok := m.contexts[in.contextID()]
	if !ok {
		return []Effect{Count{Context: in.contextID(), Reason: CountUnknownContext}}
	}
	switch in := in.(type) {
	case Subscribed:
		c.pairMarker = nil
		m.subscribe(c, now)
	case Disconnected:
		c.pairMarker = nil
		m.disconnect(c)
	case LiveMessage:
		m.take(c, in.Header, in.Data)
	case TailAnswer:
		m.tailAnswer(c, now, in.Answer, in.RestoredThrough)
	case CatchupAnswer:
		m.catchupAnswer(c, now, in.Answer)
	case InheritedAnswer:
		m.inheritedAnswer(c, now, in.Answer)
	case RegistrationAnswer:
		m.registrationAnswer(c, now, in)
	case DeadLetterAnswer:
		m.deadLetterAnswer(c, now, in.Answer)
	case RetirementAnswer:
		m.retirementAnswer(c, now, in)
	case FollowAnswer:
		m.topicsAnswer(c, now, listenerwire.CatchupVerbFollow, in.RequestID, in.Result, contextRefusal(in.Refusal), in.Err)
	case UnfollowAnswer:
		m.topicsAnswer(c, now, listenerwire.CatchupVerbUnfollow, in.RequestID, in.Result, contextRefusal(in.Refusal), in.Err)
	case ContextPartStored:
		m.partStored(c, now, in)
	case RequestFailed:
		m.requestFailed(c, now, in.Verb, in.RequestID)
	case HostAnswer:
		m.hostAnswer(c, now, in.Ticket, in.Outcome)
		m.challengeReported(c, now)
	case ContextIsNewAnswer:
		m.questionAnswered(c, now, in)
	case PositionWritten:
		m.positionWritten(c, in.Write)
	case PositionWriteFailed:
		m.positionWriteFailed(c, now, in.Write)
	case PositionFound:
		m.reconcilePosition(c, in)
	case RoleHeld:
		m.roleHeld(c, in.Role)
	case RoleCatchupAnswer:
		if mb := c.roleReadOf(in.Answer.Request); mb != nil {
			m.roleReadAnswer(c, mb, now, in.Answer)
		} else {
			m.count(c, CountStaleAnswer, roleReadDetail)
		}
	case ReceiptAnswer:
		m.receiptAnswer(c, now, in)
	case LeaseAnswer:
		m.leaseAnswer(c, now, in)
	case TimerFired:
		m.timerFired(c, now, in.Timer)
	}
	if m.contexts[c.id] == c {
		m.redeliver(c)
		m.pump(c, now)
		m.recover(c, now)
		m.retire(c, now)
	}
	m.moveScopes(now)
	m.finishEnd()
	return m.flush()
}

// flush is the effects the step called for, which it hands the driver.
func (m *Machine) flush() []Effect {
	out := m.out
	m.out = nil
	return out
}

// View is a copy of context ctx's state, and false for a context the machine does not hold.
func (m *Machine) View(ctx string) (ContextView, bool) {
	c, ok := m.contexts[ctx]
	if !ok {
		return ContextView{}, false
	}
	v := ContextView{
		Subscribed:         c.subscribed,
		HostWaiting:        c.hostWaiting,
		Held:               c.held,
		MailboxStreamID:    c.pos.MailboxStreamID,
		MailboxSeq:         c.pos.MailboxSeq,
		ReadSeq:            c.pos.ReadSeq,
		RegistrationSeq:    c.pos.RegistrationSeq,
		RegistrationStream: c.pos.RegistrationStream,
		SourceStreamID:     c.pos.SourceStreamID,
		SourceSeq:          c.pos.SourceSeq,
		AccountedSeq:       c.pos.AccountedSeq,
		AccountedAt:        c.pos.AccountedAt,
		Repeats:            c.pos.Repeats,
		Registered:         c.registered,
		Activated:          c.activated(),
		Reading:            c.reading,
		GapDue:             c.reading && (c.gapDue || c.gapQueued || c.gapReported),
		Topics:             slices.Clone(c.topics),
	}
	for _, e := range c.buf {
		if e.gap == nil && e.frame.Kind == native.FrameKindRepublished {
			v.Live = append(v.Live, e.frame.Sequence)
		}
	}
	return v, true
}

func (c *contextState) activated() bool {
	return c.act.known && c.pos.ReadSeq >= c.act.point
}

// setActivation is the one write of the context's activation. A known point needs no restore
// boundary. An unknown one waits for a marker above floor and keeps the restore boundary it holds
// while the position stays under the identity that boundary bounds, unless next names one of its
// own: a new pair or a record a first write met moves no restore, so a marker the restore kept
// stays one that activates nothing. kept stands only where next carries it from the activation
// held: a new pair, a new stream or a found record leaves it to the read to learn again. Every
// write keeps the capture it holds unless next names one: the identity a registration was
// captured under is fixed at its commit, and counts only while the position holds that
// registration's pair (capture).
func (c *contextState) setActivation(next activation) {
	if !next.known && next.through == nil && c.act.through != nil && c.act.stream == c.pos.MailboxStreamID {
		next.through, next.stream = c.act.through, c.act.stream
	}
	if next.captured == "" {
		next.captured, next.of = c.act.captured, c.act.of
	}
	c.act = next
}

// capturedUnder gives the activation stream as the identity the registration at pair was captured
// under, where pair is the position's.
func (c *contextState) capturedUnder(pair native.ContextRetirementPair, stream string) {
	if pair != c.pair() {
		return
	}
	next := c.act
	next.captured, next.of = stream, pair
	c.setActivation(next)
}

// pair is the pair of the registration in force that the position holds.
func (c *contextState) pair() native.ContextRetirementPair {
	return native.ContextRetirementPair{Seq: c.pos.RegistrationSeq, Stream: c.pos.RegistrationStream}
}

// leaving says a scope change stops the context's deliveries and reads. A retirement refused
// retired or unknown still checks the tail and can register it again before resending.
func (c *contextState) leaving() bool {
	return c.successor != nil
}

// ready says the frames of the held identity may be used: an identity is held, and the view is
// bound to it.
func (c *contextState) ready() bool {
	return c.held != "" && c.pos.MailboxStreamID == c.held && c.replacing == ""
}

func (c *contextState) hasRecord() bool {
	return c.written.MailboxStreamID != ""
}

// idle says the context's own lane is free (hostHeld), no position write is in flight or owed,
// and no registration marker waits for its tail check.
func (c *contextState) idle() bool {
	return !c.hostHeld() && c.writing == nil && !c.writeQueued && c.pairMarker == nil
}

// hostHeld says the context's own lane is held: a host call of it is outstanding (hostBusy), or
// its item waits to go to the host again after a wait or an error, or waits for its dead letter.
// Handling one item at a time and a scope change's steps read it; the session's end and its
// suspension wait only for the calls hostBusy names, since no retry goes once they begin.
func (c *contextState) hostHeld() bool {
	return c.item != nil || c.hostBusy(nil)
}

// hostBusy says a host call of the context's own is outstanding: the copy or gap with the host
// that it has not answered yet, the recovery report that overlaps a Handle, or the question over a
// missing head. It is the one test of an outstanding host call: handling one item at a time (idle),
// a redelivery, a scope change's steps and the session's end read it, and with roles
// (rolesBusy) the role mailboxes' too.
func (c *contextState) hostBusy(beside *item) bool {
	it := c.item
	return it != nil && it != beside && it.refusal == nil && !c.hostWaiting || c.question != 0 || c.overlap != nil
}

// rolesBusy says a host call of one of the context's role mailboxes is outstanding.
func (c *contextState) rolesBusy() bool {
	for _, r := range c.roles {
		for _, mb := range r.mailboxes {
			if mb.hostBusy() {
				return true
			}
		}
	}
	return len(c.released) > 0
}

// emit hands effect e to the driver, and says whether it did. While the session ends it is the one
// gate of the end: only the end's own effects pass (endEffect), and every other effect stops here.
func (m *Machine) emit(e Effect) bool {
	if m.ending && !endEffect(e) {
		return false
	}
	m.out = append(m.out, e)
	return true
}

// endEffect says effect e is one the session's end makes: a retirement or a position write, the
// timers of either, a disarmed timer, the end of a wait or a change, a withheld count the end
// tells, a count, the end's report and its close.
func endEffect(e Effect) bool {
	switch e := e.(type) {
	case SendRetirement, WritePosition, Disarm, TopicsChanged, DropChange, WithheldCopies, Count, EndReport, Close:
		return true
	case Arm:
		return e.Timer.Kind == TimerRetirement || e.Timer.Kind == TimerWrite || e.Timer.Kind == TimerRepeats
	}
	return false
}

func (m *Machine) hostCall(call func(ticket uint64) Effect, outstanding func(ticket uint64)) {
	m.tickets++
	if m.emit(call(m.tickets)) {
		outstanding(m.tickets)
	}
}

func (m *Machine) count(c *contextState, reason, detail string) {
	m.emit(Count{Context: c.id, Reason: reason, Detail: detail})
}

func (m *Machine) arm(c *contextState, kind TimerKind, at time.Time) {
	m.armTimer(Timer{Kind: kind, Context: c.id}, at)
}

func (m *Machine) disarm(c *contextState, kind TimerKind) {
	m.disarmTimer(Timer{Kind: kind, Context: c.id})
}

func (m *Machine) armTimer(t Timer, at time.Time) {
	if m.emit(Arm{Timer: t, At: at}) {
		m.armed[t] = at
	}
}

func (m *Machine) disarmTimer(t Timer) {
	if _, ok := m.armed[t]; ok {
		delete(m.armed, t)
		m.emit(Disarm{Timer: t})
	}
}

func (m *Machine) isArmed(c *contextState, kind TimerKind) bool {
	_, ok := m.armed[Timer{Kind: kind, Context: c.id}]
	return ok
}

// retryAfter is the wait a refusal asks for, at least Periods.Retry.
func (m *Machine) retryAfter(r *listenerwire.CatchupRefusal) time.Duration {
	wait := m.periods.Retry
	if r != nil && r.RetryAfterMs != nil {
		wait = max(wait, retryWait(*r.RetryAfterMs))
	}
	return wait
}

// retryWait is a retry_after_ms of ms as a wait, held at the longest whole milliseconds a
// time.Duration holds: the decoders take values up to native.JSONSequenceMax, which would wrap.
func retryWait(ms uint64) time.Duration {
	return time.Duration(min(ms, uint64(math.MaxInt64/int64(time.Millisecond)))) * time.Millisecond
}

func (m *Machine) timerFired(c *contextState, now time.Time, t Timer) {
	at, ok := m.armed[t]
	if !ok || now.Before(at) {
		return
	}
	delete(m.armed, t)
	if m.ending && t.Kind != TimerRetirement && t.Kind != TimerWrite && t.Kind != TimerRepeats {
		// The session's end keeps the retirements and the position writes in flight; every other
		// wait ends with it.
		return
	}
	if t.Mailbox != "" {
		m.roleTimerFired(c, now, t)
		return
	}
	switch t.Kind {
	case TimerHeartbeat:
		m.heartbeat(c, now)
	case TimerTail:
		if c.tail != nil {
			// No answer within R, or the retry of a refused or failed request: ask again under a
			// new request id.
			m.sendTail(c, now, c.tail.purpose)
		}
	case TimerCatchup:
		if a := c.attempt; a != nil && !a.closed {
			// No answer within R: the attempt is lost, and the next one starts from the cursor once
			// the frames it accepted are handled.
			m.closeAttempt(c)
		}
		c.readHold = false
	case TimerInherited:
		m.inheritedTimer(c)
	case TimerRegistration:
		if g := c.reg; g != nil && g.pending {
			m.retryLost(c, listenerwire.CatchupVerbRegister, g.id, func() string {
				m.register(c, now)
				if !g.pending {
					return ""
				}
				return g.id
			})
		} else if g != nil {
			m.register(c, now)
		}
	case TimerQuestion:
		if ch := c.challenge; ch != nil {
			ch.askHold = false
		}
	case TimerWrite:
		if c.writing != nil && c.writeHold {
			c.writeHold = false
			m.emit(WritePosition{Context: c.id, Write: c.writing.id, Position: c.writing.rec})
		}
	case TimerRepeats:
		m.flushWrite(c)
	case TimerDeadLetter:
		if it := c.item; it != nil && it.refusal != nil {
			// No answer within R, or the retry of a refused or failed attempt: pump sends the next
			// one under a new request id.
			it.refusal.wake()
		}
	case TimerRetirement:
		if rt := c.retiring; rt != nil {
			// No answer within R, or the retry of an unavailable or failed attempt: retire sends the
			// next one under a new request id.
			lost := rt.id
			rt.wake()
			if lost != "" {
				m.retryLost(c, listenerwire.CatchupVerbRetire, lost, func() string {
					m.retire(c, now)
					return rt.id
				})
			}
		}
	case TimerChange:
		if len(c.changes) > 0 {
			ch := c.changes[0]
			lost := ch.id
			ch.id, ch.hold = "", false
			if lost != "" {
				m.retryLost(c, ch.verb, lost, func() string {
					m.sendChange(c, now)
					return ch.id
				})
			}
		}
	}
}

func (m *Machine) retryLost(c *contextState, verb listenerwire.CatchupVerb, id string, retry func() string) {
	if retry() == "" {
		m.dropChange(c, verb, id)
	}
}
