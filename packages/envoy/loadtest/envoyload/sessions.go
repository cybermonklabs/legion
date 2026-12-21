package envoyload

import (
	"context"
	"errors"
	"fmt"
	"math"
	"math/rand/v2"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
)

// The session driver (README.md, "The session driver"): Sessions is the one interface through which
// the workload and the events reach sessions, and names no transport, so another driver (the native
// NATS driver) implements it too; sessions_listener.go is this harness's implementation, on the
// listener. Each session writes a transcript of every frame it read and every registration answer
// it took, and the counts of a phase come from those transcripts and the harness's own record of
// what the stream stored (CountStorageToReceipt), never from a program's metric.

// SlowRecipientInterval is how often a slow recipient answers: one receipt each 10 seconds.
const SlowRecipientInterval = 10 * time.Second

// DefaultRegistrationInterval is how often a session registers again when its spec names no
// interval: the plugin's heartbeat. The plugin reads SESSION_HEARTBEAT_MS of packages/contracts,
// outside this module, and contracts.SessionHeartbeat is the Go constant generated from it.
const DefaultRegistrationInterval = contracts.SessionHeartbeat

// AnswerPolicy is how a simulated session answers each relay frame. Each frame draws one word at
// the shares, which sum to 1: bus.RelayReplyReceived, bus.RelayReplyProgress, bus.RelayReplyDone
// or bus.RelayReplyNak. A slow session answers no sooner than SlowInterval after its last answer.
// A silent session reads each frame and answers nothing; an absent one reads nothing at all, and
// each delivery to it counts as intentionally absent.
type AnswerPolicy struct {
	ReceivedShare float64
	ProgressShare float64
	DoneShare     float64
	NakShare      float64
	SlowInterval  time.Duration
	Absent        bool
	Silent        bool
}

// answerWords is each word a policy draws, in the order its shares are read.
var answerWords = [...]string{bus.RelayReplyReceived, bus.RelayReplyProgress, bus.RelayReplyDone, bus.RelayReplyNak}

// shares is p's share of each of answerWords.
func (p AnswerPolicy) shares() [len(answerWords)]float64 {
	return [...]float64{p.ReceivedShare, p.ProgressShare, p.DoneShare, p.NakShare}
}

// Validate refuses a policy no session can follow: a negative slow interval, or, for a session that
// answers, a share that is negative or not finite, or shares that do not sum to 1.
func (p AnswerPolicy) Validate() error {
	if p.SlowInterval < 0 {
		return errors.New("answer policy: the slow interval must not be negative")
	}
	if p.Absent || p.Silent {
		return nil
	}
	sum := 0.0
	for i, share := range p.shares() {
		if share < 0 || math.IsNaN(share) || math.IsInf(share, 0) {
			return fmt.Errorf("answer policy: the %s share %g must be finite and not negative", answerWords[i], share)
		}
		sum += share
	}
	if math.Abs(sum-1) > 1e-9 {
		return fmt.Errorf("answer policy: the shares sum to %g, not 1", sum)
	}
	return nil
}

// draw is the word p answers a frame with, by one draw of rng.
func (p AnswerPolicy) draw(rng *rand.Rand) string {
	x := rng.Float64()
	last := ""
	for i, share := range p.shares() {
		if share <= 0 {
			continue
		}
		if x < share {
			return answerWords[i]
		}
		x -= share
		last = answerWords[i]
	}
	// The shares sum to 1 within rounding, so a draw past them is the last word's.
	return last
}

// SessionSpec is one simulated session: its id, the instance of the listener it is assigned to,
// the topics it follows, how it answers, and how often it registers again (0 for
// DefaultRegistrationInterval). Contexts are a native session's contexts; the listener's sessions
// hold none.
type SessionSpec struct {
	ID                   string
	Listener             string
	Topics               []string
	Policy               AnswerPolicy
	RegistrationInterval time.Duration
	Plugin               string
	PluginVersion        string
	Contexts             []SessionContext
}

// SessionContext is one context of a native session: the projects of its person scope, and the
// subjects it follows beside its session's topics.
type SessionContext struct {
	Projects []string
	Follows  []string
}

const sessionPluginsKnob = "session_plugins"

type sessionPlugin struct {
	Plugin        string
	PluginVersion string
}

// Reject padded values rather than offering labels unlike the listener's trimmed counters.
func sessionPlugins(v any) ([]sessionPlugin, error) {
	if v == nil {
		return nil, nil
	}
	entries, ok := v.([]any)
	if !ok || len(entries) == 0 {
		return nil, fmt.Errorf("%v is not a list of plugin and plugin_version pairs", v)
	}
	offer := make([]sessionPlugin, 0, len(entries))
	for i, entry := range entries {
		fields, isMap := entry.(map[string]any)
		plugin, isPlugin := fields["plugin"].(string)
		version, isVersion := fields["plugin_version"].(string)
		pair := sessionPlugin{Plugin: plugin, PluginVersion: version}
		switch {
		case !isMap || len(fields) != 2 || !isPlugin || !isVersion:
			return nil, fmt.Errorf("entry %d %v is not a mapping of a plugin and a plugin_version, each a string", i, entry)
		case plugin == "" || version == "" || plugin != strings.TrimSpace(plugin) || version != strings.TrimSpace(version):
			return nil, fmt.Errorf("entry %d names plugin %q and plugin_version %q: each must be a value with no space at either end", i, plugin, version)
		case slices.Contains(offer, pair):
			return nil, fmt.Errorf("entry %d repeats plugin %q at plugin_version %q", i, plugin, version)
		}
		offer = append(offer, pair)
	}
	return offer, nil
}

// FrameTranscript is one relay frame a session read and its answer. Context is the native
// context whose mailbox the copy is in, "" on the listener, and MailboxSeq the copy's own sequence
// in ENVOY_MAILBOXES, 0 on the listener, whose frames name no stored copy.
type FrameTranscript struct {
	SessionID  string
	Context    string `json:",omitempty"`
	MailboxSeq uint64 `json:",omitempty"`
	// ListenerInstance is the listener the session was assigned to when the frame came.
	ListenerInstance string
	// ReplyInbox is the inbox of the listener connection that asked for the answer: the frame's
	// reply subject without its last token.
	ReplyInbox   string
	ReplySubject string
	// Subject, StreamSeq, StreamID, Delivered, StoredAt and GapHeader are the frame's Envoy-*
	// headers (listenerclient.ReadRelayFrame).
	Subject    string
	StreamSeq  uint64
	StreamID   string
	Delivered  int
	StoredAt   time.Time
	ReceivedAt time.Time
	GapHeader  bool
	// AnswerWord is the word the session answered, "" for none; AnswerErr is why the answer did not
	// go out, "" when it did.
	AnswerWord string
	AnsweredAt time.Time
	AnswerErr  string
}

// RegistrationTranscript is one registration a session sent and the listener's answer to it.
type RegistrationTranscript struct {
	SessionID        string
	ListenerInstance string
	ListenerAddr     string
	// At is when the session took the answer, or the call failed or its context ended.
	At     time.Time
	Topics []string
	// ResumeSeq and ResumeStreamID are the resume point the registration sent, 0 and "" for none.
	ResumeSeq      uint64
	ResumeStreamID string
	// GapAnswer and ConsumerStart are the answer's delivery gap and consumer start.
	GapAnswer     bool
	ConsumerStart uint64
	// Status is 200 for an answer the listener took, the status of a refusal, and 0 for a call that
	// got no answer, one its context ended among them; Err is the failure, "" for none.
	Status int
	Err    string
	// RequestRecorded distinguishes a recorded request from an older transcript with no request
	// fields. For an accepted registration, SentAt and At bracket the listener's count and entry
	// write; a call that got no answer can still be admitted after At. ResumePresent keeps a
	// literal zero resume distinct from an absent one.
	RequestRecorded  bool
	SentAt           time.Time
	Plugin           string
	PluginVersion    string
	ClientInstanceID string
	ResumePresent    bool
	// KeepAlive marks the session's own registration (registerEvery), and KeepAliveLagMS is how
	// long after it came due its request was sent; every other registration has neither.
	KeepAlive      bool    `json:",omitempty"`
	KeepAliveLagMS float64 `json:",omitempty"`
}

// GapTracker counts one session's gap notices as its client reads them
// (packages/envoy-client/src/consumer-delivery.ts): a registration answer's gap is a notice, and the
// very next frame's Envoy-Gap is the same gap, no second notice; any other frame's Envoy-Gap is a
// notice of its own.
type GapTracker struct {
	notices int
	// told says the last registration answer told a gap and no frame came since.
	told bool
}

// RecordRegistrationGap takes a registration answer's gap.
func (g *GapTracker) RecordRegistrationGap(gap bool) {
	if gap {
		g.notices++
		g.told = true
	}
}

// RecordFrameGap takes a frame's Envoy-Gap.
func (g *GapTracker) RecordFrameGap(gap bool) {
	if gap && !g.told {
		g.notices++
	}
	g.told = false
}

// Notices is the gap notices counted.
func (g *GapTracker) Notices() int { return g.notices }

// Sessions is the session driver: it starts and stops simulated sessions, has them follow topics,
// send a direct, role or topic message, and answer by a policy, and hands back what each read and
// was answered.
type Sessions interface {
	// StartSession starts spec's session: it connects, subscribes its relay, and registers with
	// its listener, then registers again whenever its interval passes with no registration, until
	// it stops.
	StartSession(ctx context.Context, spec SessionSpec) error
	// StopSession stops a session as production's stop does: it hands back each role it holds,
	// deletes its session (DELETE /v1/sessions/<id> with its client instance) and leaves its relay.
	StopSession(ctx context.Context, sessionID string) error
	// FollowTopics has a session follow topics in place of its earlier ones, and registers them.
	FollowTopics(ctx context.Context, sessionID string, topics []string) error
	// SendDirect sends text from session from to session to.
	SendDirect(ctx context.Context, from, to, text string) error
	// SendRole sends text from session from to role.
	SendRole(ctx context.Context, from, role, text string) error
	// PublishTopic publishes text from session from on topic.
	PublishTopic(ctx context.Context, from, topic, text string) error
	// SetAnswerPolicy changes how a session answers from its next frame on.
	SetAnswerPolicy(sessionID string, policy AnswerPolicy) error
	// Transcripts is every frame each session read, in the order it read them.
	Transcripts() []FrameTranscript
	// Registrations is every registration each session sent, in the order it took the answers.
	Registrations() []RegistrationTranscript
	// Close stops every session still running.
	Close() error
}

// SessionConnections changes a connection without deregistering its durable
// session or discarding its resume point. DisconnectSession is idempotent and
// lets reconnect_all close every connection before opening any of them.
// Drivers that support move events implement this optional extension.
type SessionConnections interface {
	DisconnectSession(context.Context, string) error
	ReconnectSession(context.Context, string) error
	MoveSession(context.Context, string, string) error
	RegisterListener(instanceID, address, previousInstanceID string) error
}

// LatencySummary is a set of times in milliseconds: their count and their p50, p99 and max by
// nearest rank, each nil with no sample (results-v1.schema.json, latency_summary).
type LatencySummary struct {
	Count int      `json:"count"`
	P50MS *float64 `json:"p50_ms"`
	P99MS *float64 `json:"p99_ms"`
	MaxMS *float64 `json:"max_ms"`
}

// StorageToReceiptSummary is a phase's deliveries from storage to receipt (README.md, the counts).
// A delivery is one pair of a stored message and one of its eligible recipients that a session's
// transcript can show receiving it: a session, or the holder a role-marked forward names. A kept
// copy reaches its holder as a forward, a stored message of its own, and a service durable reads
// through its own consumer, so neither is counted here.
type StorageToReceiptSummary struct {
	Stored int `json:"stored"`
	// Eligible is the deliveries.
	Eligible int `json:"eligible"`
	// Delivered is the deliveries with at least one frame in a transcript.
	Delivered int `json:"delivered"`
	// DeliveredTwice is the deliveries whose recipient read two stored copies of the message: two
	// mailbox copies on a native step (FrameTranscript.MailboxSeq), and any second frame on the
	// listener.
	DeliveredTwice int `json:"delivered_twice"`
	// Reread is the deliveries whose recipient read one stored copy more than once, nil where the
	// frames name no copy (DeliveryAccounting.MailboxCopies): a harness fault the record names,
	// which the deciding run's correctness reading does not count as fan-out's.
	Reread *int `json:"reread,omitempty"`
	// Lost is the deliveries with no frame, whose recipient was not intentionally absent.
	Lost int `json:"lost"`
	// Owed is the deliveries with no frame that DeliveryAccounting.Owed takes as owed rather than
	// lost, nil where the count has no such rule.
	Owed *int `json:"owed,omitempty"`
	// Withheld is the deliveries with no frame that DeliveryAccounting.Withheld takes as withheld
	// rather than lost, nil where the count has no such rule.
	Withheld *int `json:"withheld,omitempty"`
	// Absent is the deliveries to intentionally absent recipients.
	Absent int `json:"absent"`
	// Gaps is the gap notices, counted as the client reads them (GapTracker).
	Gaps int `json:"gaps"`
	// StorageToReceipt is the time from storage to each delivery's first frame.
	StorageToReceipt LatencySummary `json:"storage_to_receipt"`
}

// DeliveryAccounting counts a phase's deliveries. Registrations are the sessions' registration
// answers, whose gap the client reads beside each frame's Envoy-Gap. OnLost, nil for none, takes
// each delivery the count finds lost, as it counts it: a step's own count sets it to keep the lost
// identities in its phase record, and the settle's polls, which count only to wait, leave it nil.
// Owed, nil for none, takes each delivery with no frame and answers whether it is owed, which the
// count then counts as owed and not lost: the full-store phase's where its drain did not finish
// (FullStoreDrain.owes). Withheld, nil for none, takes each delivery with no frame that is not owed
// and answers whether fan-out withheld it as its rule allows, which the count then counts as
// withheld and not lost: a native step's GitHub delivery under no fresh pass (countNativeDeliveries).
// MailboxCopies is whether each frame names the mailbox copy it read, as a native step's do, so
// that the count tells a second stored copy from a second read of one copy.
type DeliveryAccounting struct {
	Registrations []RegistrationTranscript
	OnLost        func(LostDelivery)
	Owed          func(LostDelivery) bool
	Withheld      func(LostDelivery) bool
	MailboxCopies bool
}

// LostDelivery is one delivery CountStorageToReceipt counted lost: the recipient's session, and the
// stored message's stream sequence, subject and storage time from the harness's own record of what
// the stream stored (StoredMessage). That record holds no stream id, so neither does this. Copy is
// what a native step's guard read of the recipient's mailbox at the step's end, nil elsewhere.
type LostDelivery struct {
	SessionID string    `json:"session_id"`
	StreamSeq uint64    `json:"stream_seq"`
	Subject   string    `json:"subject"`
	StoredAt  time.Time `json:"stored_at"`
	Copy      *LostCopy `json:"copy,omitempty"`
}

// eligibility is the harness's own record of who may receive each stored message: the listener's
// RecipientLedger, or a native run's nativeLedger.
type eligibility interface {
	EligibleRecipients(msg StoredMessage) EligibleResult
}

// frameRecipient is the recipient a frame shows receiving its copy: its session on the listener,
// and on the native path the session's context, <sid>/<ctx>, as nativeLedger names it.
func frameRecipient(f FrameTranscript) string {
	if f.Context == "" {
		return f.SessionID
	}
	return f.SessionID + "/" + f.Context
}

// CountStorageToReceipt counts each stored message's deliveries, by the eligible recipients ledger
// gives it, against the frames of the transcripts. A delivery with no frame is lost, never left
// out, and goes to OnLost where it is set, unless its recipient is in absentSessions, when it
// counts as absent. A frame of a second stored copy of the message to the same recipient makes the
// delivery delivered twice, and, where the frames name their copies (MailboxCopies), a second
// frame of one copy makes it reread; neither adds a delivery.
func (a DeliveryAccounting) CountStorageToReceipt(stored []StoredMessage, ledger eligibility, frames []FrameTranscript, absentSessions map[string]bool) StorageToReceiptSummary {
	type delivery struct {
		session string
		seq     uint64
	}
	type receipt struct {
		frames, copies int
		first          time.Time
		read           []uint64
	}
	receipts := make(map[delivery]receipt, len(frames))
	for _, f := range frames {
		d := delivery{frameRecipient(f), f.StreamSeq}
		r := receipts[d]
		if r.frames == 0 || f.ReceivedAt.Before(r.first) {
			r.first = f.ReceivedAt
		}
		r.frames++
		if !a.MailboxCopies || !slices.Contains(r.read, f.MailboxSeq) {
			r.copies++
			if a.MailboxCopies {
				r.read = append(r.read, f.MailboxSeq)
			}
		}
		receipts[d] = r
	}
	s := StorageToReceiptSummary{Stored: len(stored)}
	var latencies []float64
	owed, withheld, reread := 0, 0, 0
	for _, m := range stored {
		for _, recipient := range ledger.EligibleRecipients(m).Recipients {
			session, ok := receivingSession(recipient)
			if !ok {
				continue
			}
			s.Eligible++
			if absentSessions[session] {
				s.Absent++
				continue
			}
			r, received := receipts[delivery{session, m.StreamSeq}]
			if !received {
				lost := LostDelivery{SessionID: session, StreamSeq: m.StreamSeq, Subject: m.Subject, StoredAt: m.StoredAt}
				switch {
				case a.Owed != nil && a.Owed(lost):
					owed++
				case a.Withheld != nil && a.Withheld(lost):
					withheld++
				default:
					s.Lost++
					if a.OnLost != nil {
						a.OnLost(lost)
					}
				}
				continue
			}
			s.Delivered++
			if r.copies > 1 {
				s.DeliveredTwice++
			}
			if r.frames > r.copies {
				reread++
			}
			latencies = append(latencies, float64(r.first.Sub(m.StoredAt))/float64(time.Millisecond))
		}
	}
	s.StorageToReceipt = latencySummary(latencies)
	if a.Owed != nil {
		s.Owed = &owed
	}
	if a.Withheld != nil {
		s.Withheld = &withheld
	}
	if a.MailboxCopies {
		s.Reread = &reread
	}
	s.Gaps = countGapNotices(a.Registrations, frames)
	return s
}

// receivingSession is the session whose transcript shows recipient's receipt, and whether one does.
func receivingSession(recipient Recipient) (string, bool) {
	switch recipient.Kind {
	case RecipientSession:
		return recipient.ID, true
	case RecipientRole:
		return recipient.ID, !strings.HasPrefix(recipient.ID, keptRecipientPrefix)
	}
	return "", false
}

// countGapNotices replays each session's registration answers and frames in the order it took them
// through a GapTracker of its own, a registration before a frame of the same time, and sums the
// notices.
func countGapNotices(registrations []RegistrationTranscript, frames []FrameTranscript) int {
	type read struct {
		at           time.Time
		registration bool
		gap          bool
	}
	bySession := make(map[string][]read)
	for _, r := range registrations {
		bySession[r.SessionID] = append(bySession[r.SessionID], read{r.At, true, r.GapAnswer})
	}
	for _, f := range frames {
		bySession[f.SessionID] = append(bySession[f.SessionID], read{f.ReceivedAt, false, f.GapHeader})
	}
	notices := 0
	for _, reads := range bySession {
		slices.SortStableFunc(reads, func(a, b read) int { return a.at.Compare(b.at) })
		var g GapTracker
		for _, r := range reads {
			if r.registration {
				g.RecordRegistrationGap(r.gap)
			} else {
				g.RecordFrameGap(r.gap)
			}
		}
		notices += g.Notices()
	}
	return notices
}

// latencySummary is the summary of ms, which it sorts.
func latencySummary(ms []float64) LatencySummary {
	s := LatencySummary{Count: len(ms)}
	if len(ms) == 0 {
		return s
	}
	slices.Sort(ms)
	p50, p99, most := nearestRankMS(ms, 50), nearestRankMS(ms, 99), ms[len(ms)-1]
	s.P50MS, s.P99MS, s.MaxMS = &p50, &p99, &most
	return s
}

// nearestRankMS is the p-th percentile of sorted by nearest rank: the value at rank ⌈p/100 × n⌉.
func nearestRankMS(sorted []float64, p int) float64 {
	rank := (p*len(sorted) + 99) / 100
	return sorted[max(rank, 1)-1]
}
