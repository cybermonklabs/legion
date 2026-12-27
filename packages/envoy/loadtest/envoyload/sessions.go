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

// SlowRecipientInterval is how often a slow recipient answers: one receipt each 10 seconds.
const SlowRecipientInterval = 10 * time.Second

// DefaultRegistrationInterval is how often a session registers again when its spec names no
// interval: the plugin's heartbeat. The plugin reads SESSION_HEARTBEAT_MS of packages/contracts,
// outside this module, and contracts.SessionHeartbeat is the Go constant generated from it.
const DefaultRegistrationInterval = contracts.SessionHeartbeat

// AnswerPolicy is how a simulated session answers each relay frame. A session that Settles answers
// each frame bus.RelayReplyReceived as it arrives and then bus.RelayReplyDone, as the shipped client
// does (packages/envoy-client/src/consumer-delivery.ts), and has no share. For any other session
// each frame draws one word at the shares, which sum to 1: bus.RelayReplyReceived,
// bus.RelayReplyProgress, bus.RelayReplyDone or bus.RelayReplyNak. A slow session gives a frame its
// first answer no sooner than SlowInterval after its last answer. A silent session reads each frame
// and answers nothing; an absent one reads nothing at all, and each delivery to it counts as
// intentionally absent.
type AnswerPolicy struct {
	Settles       bool
	ReceivedShare float64
	ProgressShare float64
	DoneShare     float64
	NakShare      float64
	SlowInterval  time.Duration
	Absent        bool
	Silent        bool
}

var answerWords = [...]string{bus.RelayReplyReceived, bus.RelayReplyProgress, bus.RelayReplyDone, bus.RelayReplyNak}

func (p AnswerPolicy) shares() [len(answerWords)]float64 {
	return [...]float64{p.ReceivedShare, p.ProgressShare, p.DoneShare, p.NakShare}
}

// Validate refuses a policy no session can follow: a negative slow interval, a policy that settles
// and has a share, or, for a session that answers by its shares, a share that is negative or not
// finite, or shares that do not sum to 1.
func (p AnswerPolicy) Validate() error {
	if p.SlowInterval < 0 {
		return errors.New("answer policy: the slow interval must not be negative")
	}
	if p.Settles {
		for i, share := range p.shares() {
			if share != 0 {
				return fmt.Errorf("answer policy: a session that settles each frame has no %s share, not %g", answerWords[i], share)
			}
		}
		return nil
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
	return last
}

// SessionSpec is one simulated session: its id, the instance of the listener it is assigned to,
// the topics it follows, how it answers, how often it registers again (0 for
// DefaultRegistrationInterval), and the plugin and plugin version every registration of it names,
// "" for none.
type SessionSpec struct {
	ID                   string
	Listener             string
	Topics               []string
	Policy               AnswerPolicy
	RegistrationInterval time.Duration
	Plugin               string
	PluginVersion        string
	// Revoked says that the run revoked the session's credential, which it does not get back: NATS
	// refuses its connection, so it receives nothing, while its client goes on registering.
	Revoked bool
}

const sessionPluginsKnob = "session_plugins"

type sessionPlugin struct {
	Plugin        string
	PluginVersion string
}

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

// FrameTranscript is one relay frame a session read and its last answer: AnswerWord and AnsweredAt,
// with AnswerErr naming each word that could not be sent. ReceiptAt is when a settling session
// answered received, before its done; it is nil for any other frame, and where that received could
// not be sent.
type FrameTranscript struct {
	SessionID        string
	ListenerInstance string
	ReplyInbox       string
	ReplySubject     string
	Subject          string
	StreamSeq        uint64
	StreamID         string
	Delivered        int
	StoredAt         time.Time
	ReceivedAt       time.Time
	GapHeader        bool
	ReceiptAt        *time.Time
	AnswerWord       string
	AnsweredAt       time.Time
	AnswerErr        string
}

// RegistrationTranscript is one registration a session sent and the listener's answer to it.
type RegistrationTranscript struct {
	SessionID        string
	ListenerInstance string
	ListenerAddr     string
	At               time.Time
	Topics           []string
	ResumeSeq        uint64
	ResumeStreamID   string
	GapAnswer        bool
	ConsumerStart    uint64
	Status           int
	Err              string
	RequestRecorded  bool
	SentAt           time.Time
	Plugin           string
	PluginVersion    string
	ClientInstanceID string
	ResumePresent    bool
	KeepAlive        bool    `json:",omitempty"`
	KeepAliveLagMS   float64 `json:",omitempty"`
}

// GapTracker counts one session's gap notices as its client reads them
// (packages/envoy-client/src/consumer-delivery.ts): a registration answer's gap is a notice, and the
// very next frame's Envoy-Gap is the same gap, no second notice; any other frame's Envoy-Gap is a
// notice of its own.
type GapTracker struct {
	notices int
	told    bool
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
	StartSession(ctx context.Context, spec SessionSpec) error
	StopSession(ctx context.Context, sessionID string) error
	FollowTopics(ctx context.Context, sessionID string, topics []string) error
	SendDirect(ctx context.Context, from, to, text string) error
	SendRole(ctx context.Context, from, role, text string) error
	PublishTopic(ctx context.Context, from, topic, text string) error
	SetAnswerPolicy(sessionID string, policy AnswerPolicy) error
	Transcripts() []FrameTranscript
	Registrations() []RegistrationTranscript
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
// transcript can show receiving it: a session, or a role's holder. A recoverable raw role frame can
// be received through an observed kept-lane forward, which remains a stored obligation of its own.
// A kept copy itself and a service durable's reads are not counted here.
type StorageToReceiptSummary struct {
	Stored           int            `json:"stored"`
	Eligible         int            `json:"eligible"`
	Delivered        int            `json:"delivered"`
	DeliveredTwice   int            `json:"delivered_twice"`
	Lost             int            `json:"lost"`
	Absent           int            `json:"absent"`
	Gaps             int            `json:"gaps"`
	StorageToReceipt LatencySummary `json:"storage_to_receipt"`
}

// DeliveryAccounting counts a phase's deliveries. Registrations are the sessions' registration
// answers, whose gap the client reads beside each frame's Envoy-Gap. OnLost, nil for none, takes
// each delivery the count finds lost, as it counts it: a step's own count sets it to keep the lost
// identities in its phase record, and the settle's polls, which count only to wait, leave it nil.
type DeliveryAccounting struct {
	Registrations []RegistrationTranscript
	OnLost        func(LostDelivery)
}

// LostDelivery is one delivery CountStorageToReceipt counted lost: the recipient's session, and the
// stored message's stream sequence, subject and storage time from the harness's own record of what
// the stream stored (StoredMessage). That record holds no stream id, so neither does this.
type LostDelivery struct {
	SessionID string    `json:"session_id"`
	StreamSeq uint64    `json:"stream_seq"`
	Subject   string    `json:"subject"`
	StoredAt  time.Time `json:"stored_at"`
}

// CountStorageToReceipt counts each stored message's deliveries, by the eligible recipients ledger
// gives it, against the frames of the transcripts. A delivery with no frame is lost, never left
// out, and goes to OnLost where it is set, unless its recipient is in absentSessions, when it
// counts as absent; a second frame of the same message to the same recipient makes the delivery
// delivered twice and adds no delivery.
func (a DeliveryAccounting) CountStorageToReceipt(stored []StoredMessage, ledger *RecipientLedger, frames []FrameTranscript, absentSessions map[string]bool) StorageToReceiptSummary {
	type delivery struct {
		session string
		seq     uint64
	}
	type receipt struct {
		frames int
		first  time.Time
	}
	receipts := make(map[delivery]receipt, len(frames))
	for _, f := range frames {
		d := delivery{f.SessionID, f.StreamSeq}
		r := receipts[d]
		if r.frames == 0 || f.ReceivedAt.Before(r.first) {
			r.first = f.ReceivedAt
		}
		r.frames++
		receipts[d] = r
	}
	s := StorageToReceiptSummary{Stored: len(stored)}
	var latencies []float64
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
			for forward := m.RoleForwards; forward != nil; forward = forward.Previous {
				if forward.SessionID != session {
					continue
				}
				next, ok := receipts[delivery{session, forward.StreamSeq}]
				if !ok {
					continue
				}
				if !received || next.first.Before(r.first) {
					r.first = next.first
				}
				r.frames += next.frames
				received = true
			}
			if !received {
				s.Lost++
				if a.OnLost != nil {
					a.OnLost(LostDelivery{SessionID: session, StreamSeq: m.StreamSeq, Subject: m.Subject, StoredAt: m.StoredAt})
				}
				continue
			}
			s.Delivered++
			if r.frames > 1 {
				s.DeliveredTwice++
			}
			latencies = append(latencies, float64(r.first.Sub(m.StoredAt))/float64(time.Millisecond))
		}
	}
	s.StorageToReceipt = latencySummary(latencies)
	s.Gaps = countGapNotices(a.Registrations, frames)
	return s
}

func receivingSession(recipient Recipient) (string, bool) {
	switch recipient.Kind {
	case RecipientSession:
		return recipient.ID, true
	case RecipientRole:
		return recipient.ID, !strings.HasPrefix(recipient.ID, keptRecipientPrefix)
	}
	return "", false
}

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

func nearestRankMS(sorted []float64, p int) float64 {
	rank := (p*len(sorted) + 99) / 100
	return sorted[max(rank, 1)-1]
}
