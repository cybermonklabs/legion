package envoyload

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/harnessdrop"
	"github.com/sjawhar/envoy/internal/kvchunk"
	"github.com/sjawhar/envoy/internal/stallrelay"
)

// DriveHooks are the run's programs as the drives act on them and read them. The Job's runtime
// supplies hooks over its real processes; a test supplies its own. A hook a drive needs that is nil
// fails that drive: an absent hook is never evidence that a drive was made. Logs answers the log of
// each running generation of a program, the one the drives act on first. Publish stores data on
// subject and answers its sequence in the stream, found by mark, a text only data holds. Role holds
// the role's holder and the other session from the load until release. Build is the build of the
// run's listener, and OwnBuilds, by a drive's name, the build of the first program that the drive
// starts for itself (driveStarts); a drive's record names its own where it starts one.
type DriveHooks struct {
	Build      string
	OwnBuilds  map[string]string
	Knobs      map[string]any
	Logs       func(ctx context.Context, program string) ([]ProgramLog, error)
	ProcNetTCP func(ctx context.Context) ([]byte, error)
	Publish    func(ctx context.Context, subject, mark string, data []byte) (uint64, error)
	Role       func(ctx context.Context) (role DriveRole, release func(), err error)

	Interest               InterestDriveHooks
	HeldMention            func(ctx context.Context, refused AwaitRefusedPublish) (HeldMentionReads, error)
	RoleHolderKill         func(ctx context.Context) (RoleHolderKillReads, PhaseEndRead[[]DriveMessage], error)
	Handback               HandbackDriveHooks
	RoleLane               RoleLaneDriveHooks
	TwoFailedRequests      func(ctx context.Context) (FailedRequestReads, error)
	ResendInProcess        func(ctx context.Context) (ResendReads, error)
	WebhookReplayInProcess func(ctx context.Context) (InProcessReads, error)
	RoleCopies             func(ctx context.Context, role DriveRole, mark string, original uint64) (PhaseEndRead[RoleCopies], error)
}

// ProgramLog is what one generation of a program has logged so far, whole.
type ProgramLog struct {
	InstanceID string
	Data       []byte
}

// DriveRole is the role of the role-frame drives: its claim key, the bare name or
// <project>.<role> as contracts.RoleTopicPrefix writes it, the session that holds it, and another
// that does not.
type DriveRole struct {
	Key          string
	Holder       string
	OtherSession string
}

// InterestDriveHooks are the steps of interest_registration on one session of its own. Claim gives
// that session a role of its own, and ClaimRevision reads the claim's revision. Record reads the
// registration's size and layout; RowAfterDeregister reads the stored row after removal and collection.
// Keys reads the interest-store keys that the drive caused, and SecondCopy reads its topics from another listener.
type InterestDriveHooks struct {
	Register           func(ctx context.Context, topics, totalBytes int) (DriveAnswer, error)
	Claim              func(ctx context.Context) error
	ClaimRevision      func(ctx context.Context) (uint64, error)
	Heartbeat          func(ctx context.Context) (DriveAnswer, error)
	RemoveInterest     func(ctx context.Context) (DriveAnswer, error)
	Record             func(ctx context.Context) (InterestRecordRead, error)
	RowAfterDeregister func(ctx context.Context) (InterestRowRead, error)
	Keys               func(ctx context.Context) ([]string, error)
	SecondCopy         func(ctx context.Context) (InterestCopyRead, error)
}

// InterestRowRead is the read interest_record_after_deregister: whether the session's own key
// stood in the interest store after removal and collection, and how many topics its stored row held.
type InterestRowRead struct {
	Found  bool `json:"found"`
	Topics int  `json:"topics"`
}

// InterestRecordRead is the read interest_record: how many of the topics that the drive registered
// the stored record holds and the bytes of their JSON list, the first of them, a wildcard, and how
// many others it covers, and how the interest store holds the record, in Chunks chunks of Generation,
// or whole where Chunks is 0.
type InterestRecordRead struct {
	Topics        int    `json:"topics"`
	TopicsBytes   int    `json:"topics_bytes"`
	CoveringTopic string `json:"covering_topic"`
	CoveredTopics int    `json:"covered_topics"`
	RecordBytes   int    `json:"record_bytes"`
	Generation    string `json:"generation"`
	Chunks        int    `json:"chunks"`
}

// InterestCopyRead is the read second_listener: how many of the drive's topics the listener
// Listener answers for the session, and how many it lacks.
type InterestCopyRead struct {
	Listener string `json:"listener"`
	Topics   int    `json:"topics"`
	Missing  int    `json:"missing"`
}

// AwaitRefusedPublish waits until Dispatch logs that NATS refused its publish of an event on
// subject, and answers that line.
type AwaitRefusedPublish func(ctx context.Context, subject string) (DriveLogLine, error)

// HeldMentionReads are the reads of held_first_delivery_mention: the Dispatch and the listener it
// acted on, the moments of the drive, each copy the session received of the held event and of the
// stored mention, and the issue and the held event's id in Dispatch, which name the drive's own log
// lines.
type HeldMentionReads struct {
	Programs      []DriveProgram      `json:"programs"`
	Order         []HeldMentionMoment `json:"order"`
	HeldDelivery  []DriveMessage      `json:"held_delivery"`
	StoredMention []DriveMessage      `json:"stored_mention"`
	Issue         string              `json:"issue"`
	HeldEvent     string              `json:"held_event"`
}

// HeldMentionMoment is one moment of held_first_delivery_mention: its step (heldMentionSteps), its
// time and what shows it.
type HeldMentionMoment struct {
	Step   string    `json:"step"`
	At     time.Time `json:"at"`
	Detail string    `json:"detail"`
}

const (
	heldEventStored      = "event_stored"
	heldDeliveryRefused  = "event_delivery_held"
	heldMentionStored    = "mention_stored"
	heldMentionWaiting   = "mention_waiting"
	heldDeliveryReleased = "event_delivery_released"
	heldEventReceived    = "event_received"
	heldMentionReceived  = "mention_received"
)

var heldMentionSteps = []string{heldEventStored, heldDeliveryRefused, heldMentionStored, heldMentionWaiting,
	heldDeliveryReleased, heldEventReceived, heldMentionReceived}

// RoleHolderKillReads is the read deliveries_to_next_holder: the role, its killed holder, the
// session that took the role, the event ids of the role messages the killed holder owed, and each
// copy of them that any session received by the phase's end. Kept is a read of its own.
type RoleHolderKillReads struct {
	Role         string          `json:"role"`
	FormerHolder string          `json:"former_holder"`
	NextHolder   string          `json:"next_holder"`
	Owed         []string        `json:"owed"`
	Received     []DriveMessage  `json:"received"`
	Kept         KeptRoleMessage `json:"-"`
}

// KeptRoleMessage is the read kept_role_message: one message to a role that no session had held,
// which the listener has nobody to give to. Stored is each copy of it that the stream held before a
// session took the role, ClaimedAt when the listener had answered NextHolder's claim, and Received
// each copy that any session received by the phase's end.
type KeptRoleMessage struct {
	Role       string             `json:"role"`
	EventID    string             `json:"event_id"`
	SentAt     time.Time          `json:"sent_at"`
	Stored     []RoleMessageStore `json:"stored"`
	NextHolder string             `json:"next_holder"`
	ClaimedAt  time.Time          `json:"claimed_at"`
	Received   []DriveMessage     `json:"received"`
}

// RoleMessageStore is one stored copy of a role message: its place in the stream and its subject.
type RoleMessageStore struct {
	StreamSeq uint64    `json:"stream_seq"`
	Subject   string    `json:"subject"`
	At        time.Time `json:"at"`
}

// ResendReads are the answers of resend_in_process, and what NATS carried of each of its publishes.
type ResendReads struct {
	Answers   []DriveAnswer
	InProcess []InProcessPublish
}

// InProcessPublish is what a connection of the harness to Server, the leader of the stream that
// stores nothing, read of one publish of resend_in_process: the message id of the first publish and
// when it came to that server; and when the stream refused a later publish under that id, with its
// words, which say that the first is still in process.
type InProcessPublish struct {
	Request   string    `json:"request"`
	Subject   string    `json:"subject"`
	Server    string    `json:"server"`
	MessageID string    `json:"message_id"`
	SeenAt    time.Time `json:"seen_at,omitzero"`
	RefusedAt time.Time `json:"refused_at,omitzero"`
	Refusal   string    `json:"refusal"`
}

// InProcessReads are the answers of webhook_replay_in_process, and which lines of the listener's
// log are of its own requests.
type InProcessReads struct {
	Answers []DriveAnswer
	Own     func(DriveLogLine) bool
}

// HandbackDriveHooks are the steps of takeover_stalled_handback on two Dispatch processes of the
// drive's build that share a database of their own: the holder of the job intake's durable, which
// reaches NATS at NATSURL through the drive's proxy, and a standby, which reaches it directly.
//
// Hold starts both, and answers the local address of the holder's job intake's connection once the
// holder has been delivered every message of the drive, handles the first, and waits on its hold's
// row to renew it. The drive then stalls the proxy. Acknowledge has the holder acknowledge the
// messages it does not hand back, which fill what a stalled proxy still takes in, so no later byte
// leaves the holder's kernel. HandBack stops the holder, and answers how many bytes its naks take.
// Lose names another holder in the row, which the waiting renewal finds at once. The holder's NATS
// client gives up a connection that answers no ping two to three seconds after the stall, and its
// intake waits one second for its hand-back's flush before it severs, so a loss later than one second
// after the stall (handbackWindow) may come after the client gave the connection up by itself.
// TakeOver waits until the standby's consumer has been delivered every message handed back, and Reads
// reads what became of each once the proxy moved again. Close ends both processes and removes what
// they made, whichever step failed.
type HandbackDriveHooks struct {
	NATSURL     string
	Hold        func(ctx context.Context, proxy HandbackProxy) (client string, err error)
	Acknowledge func(ctx context.Context) error
	HandBack    func(ctx context.Context) (nakBytes uint64, err error)
	Lose        func(ctx context.Context) error
	TakeOver    func(ctx context.Context) error
	Reads       func(ctx context.Context) (HandbackReads, error)
	Close       func(ctx context.Context) error
}

// HandbackReads are what the drive read of its messages: the event ids of those the holder handed
// back; each incarnation of the durable; each delivery of a message of the drive, with the
// incarnation that made it and that incarnation's own count of the message's deliveries; each -NAK
// that reached the durable's name; and the holder's WARN lines that say it severed its connection.
// Each incarnation numbers its deliveries from 1, so one whose number does not rise is the first of
// the next incarnation. A -NAK names no process that sent it.
type HandbackReads struct {
	HandedBack     []string
	DurableCreated []HandbackConsumer
	Deliveries     []DriveMessage
	NAKs           []DriveMessage
	SeveredLines   []DriveLogLine
}

// HandbackConsumer is one incarnation of the intake's durable, which a take-over deletes and creates
// again under the same name: Consumer is its deliver subject, which no other incarnation has,
// Receiver the process whose log says that it took the hold, and CreatedAt the server's time of its
// creation.
type HandbackConsumer struct {
	Consumer  string    `json:"consumer"`
	Receiver  string    `json:"receiver"`
	CreatedAt time.Time `json:"created_at"`
}

// HandbackSocket is one read of the holder's job intake's socket in /proc/net/tcp: Moment is the step
// it follows, TCPState the file's st and TxQueue the bytes the process wrote that the proxy has not
// acknowledged. Exists is false once no socket has the address, as after a reset; a socket its process
// closed normally stays listed while the kernel still holds bytes to send.
type HandbackSocket struct {
	Moment   string    `json:"moment"`
	At       time.Time `json:"at"`
	Exists   bool      `json:"exists"`
	TCPState uint8     `json:"tcp_state"`
	TxQueue  uint64    `json:"tx_queue"`
}

// RoleLaneDriveHooks are the steps of role_lane_refused_revoked, neither of which restarts the
// listener. Take reloads the authorization with no subscription of the role lane in the listener's
// grant, which ends the live lane's and refuses each new one, and fails where the grant holds none
// to take. Restore reloads it with the grant as Take found it.
type RoleLaneDriveHooks struct {
	Take    func(ctx context.Context) error
	Restore func(ctx context.Context) error
}

// RoleLaneChange is one change of the role lane's grant in role_lane_refused_revoked, with the time
// at which the drive asked for it: revoke, while the lane is live, refuse, once the lane had come
// back from its revocation, and restore after each.
type RoleLaneChange struct {
	Change string    `json:"change"`
	At     time.Time `json:"at"`
}

const (
	laneGrantRevoked  = "revoke"
	laneGrantRefused  = "refuse"
	laneGrantRestored = "restore"
)

// PhaseEndRead reads what a drive caused at its phase's end, among frames, every frame that the
// phase's sessions received.
type PhaseEndRead[T any] func(ctx context.Context, frames []FrameTranscript) (T, error)

// RoleFrameStores is the read stored_frames of undecodable_role_envelope: the stream sequence of
// the frame on the session's own subject, of each copy of it on the role's kept lane, and of each
// copy forwarded to a session's own subject.
type RoleFrameStores struct {
	Original  uint64   `json:"original"`
	Kept      []uint64 `json:"kept"`
	Forwarded []uint64 `json:"forwarded"`
}

// RoleCopies are where a role frame went: each place the stream stored it at, each copy that a
// session which does not hold the role received, and each that the role's holder received.
type RoleCopies struct {
	Stored  RoleFrameStores
	Session []DriveMessage
	Holder  []DriveMessage
}

const (
	copyOriginal  = "original"
	copyKeptLane  = "kept_lane"
	copyForwarded = "forwarded"
)

const driveResendSuffix = "_resend"

// DriveAnswer is one answer a drive reads: an HTTP route's, or a NATS request's. EventID is the
// message the answer names, and Duplicate says that the stream already held it. Stored says that
// the stream holds the message the request made, where the drive reads it there: once, for a
// message that was sent again.
type DriveAnswer struct {
	Request    string    `json:"request"`
	Subject    string    `json:"subject,omitempty"`
	Status     int       `json:"status,omitempty"`
	RetryAfter string    `json:"retry_after,omitempty"`
	EventID    string    `json:"event_id,omitempty"`
	Duplicate  bool      `json:"duplicate,omitempty"`
	Code       string    `json:"code,omitempty"`
	Error      string    `json:"error,omitempty"`
	Unanswered bool      `json:"unanswered,omitempty"`
	Stored     bool      `json:"stored,omitempty"`
	SentAt     time.Time `json:"sent_at,omitzero"`
	At         time.Time `json:"at"`
}

func (a DriveAnswer) accepted() bool { return a.Status == http.StatusOK && a.RetryAfter == "" }

// DriveMessage is one copy of a message where a drive read it arrive. EventID is the one that the copy
// itself carried, or the drive's mark for a frame that nothing decodes. StreamSeq is the place of the
// stored message the copy came from, where the drive reads it.
type DriveMessage struct {
	EventID   string    `json:"event_id"`
	Receiver  string    `json:"receiver,omitempty"`
	Path      string    `json:"path,omitempty"`
	StreamSeq uint64    `json:"stream_seq,omitempty"`
	Consumer  string    `json:"consumer,omitempty"`
	Count     uint64    `json:"count,omitempty"`
	At        time.Time `json:"at"`
}

// DriveRead is one read of a drive record (drive_record.reads).
type DriveRead struct {
	Name   string    `json:"name"`
	At     time.Time `json:"at"`
	Value  any       `json:"value"`
	Object *string   `json:"object"`
}

type driveHooksKey struct{}

// WithDriveHooks gives the drive makers of every event run under ctx the run's hooks.
func WithDriveHooks(ctx context.Context, hooks *DriveHooks) context.Context {
	return context.WithValue(ctx, driveHooksKey{}, hooks)
}

type driveStep struct {
	run   func(*driveRun, context.Context) error
	waits []EventWait
}

var (
	leaderOverrun = FixedWait(driveLeaderPoll + 2*driveRequestWait)
	settleOverrun = FixedWait(drivePoll)
)

var driveStarts = map[string][]string{
	handbackDrive:       {programDispatch},
	failedRequestsDrive: {programListener},
	mentionDrive:        {programDispatch, programListener},
}

const (
	driveReaperPeriod    = 5 * time.Minute
	driveKeptSweepPeriod = 5 * time.Minute
	driveCollectionWait  = kvchunk.Grace + driveReaperPeriod
)

var driveSteps = map[string]driveStep{
	"interest_registration": {(*driveRun).interestRegistration, []EventWait{SettleWait, settleOverrun, FixedWait(driveCollectionWait), SettleWait}},
	"held_first_delivery_mention": {(*driveRun).heldFirstDeliveryMention, []EventWait{
		authLockWait, FixedWait(2 * defaultReadyTimeout), SettleWait, settleOverrun, authLockWait, SettleWait, FixedWait(driveHeldMentionHold), authLockWait,
		FixedWait(driveHeldRetryWait), SettleWait, settleOverrun, FixedWait(driveSecondCopyWait), FixedWait(2 * driveProgramStopWait), authLockWait, SettleWait,
	}},
	"role_holder_kill": {(*driveRun).roleHolderKill, []EventWait{SettleWait, FixedWait(driveKeptStoreWait), settleOverrun, SettleWait}},
	handbackDrive: {(*driveRun).takeoverStalledHandback, []EventWait{
		authLockWait, FixedWait(defaultReadyTimeout), FixedWait(defaultReadyTimeout), FixedWait(handbackSteps * handbackStepWait), FixedWait(handbackReadWait),
		FixedWait(handbackRenewWait), FixedWait(handbackWindow), DriveWait, DriveWait, FixedWait(handbackSettle), FixedWait(driveProgramStopWait),
	}},
	"role_lane_refused_revoked": {(*driveRun).roleLaneRefusedRevoked, []EventWait{
		authLockWait, SettleWait, authLockWait, SettleWait, authLockWait, SettleWait, authLockWait, SettleWait, authLockWait,
	}},
	failedRequestsDrive: {(*driveRun).twoFailedRequests, []EventWait{
		authLockWait, FixedWait(defaultReadyTimeout), FixedWait(failedRequestTries * failedRequestTry), FixedWait(driveProgramStopWait), authLockWait,
	}},
	"resend_in_process": {(*driveRun).resendInProcess, []EventWait{
		DriveWait, leaderOverrun, FixedWait(driveRequestWait), FixedWait(driveFreezeHold), DriveWait, SettleWait, settleOverrun,
	}},
	"webhook_replay_in_process": {(*driveRun).webhookReplayInProcess, []EventWait{
		FixedWait(driveRegistryWait), DriveWait, leaderOverrun, DriveWait, leaderOverrun,
		FixedWait(driveInProcessPause), FixedWait(driveFreezeHold), DriveWait, SettleWait, settleOverrun, SettleWait,
	}},
	"undecodable_role_envelope": {(*driveRun).undecodableRoleEnvelope, []EventWait{
		SettleWait, settleOverrun, SettleWait, SettleWait, settleOverrun,
	}},
	"unreadable_role_frame_kept": {(*driveRun).unreadableRoleFrameKept, []EventWait{
		SettleWait, settleOverrun, FixedWait(driveKeptSweepPeriod), SettleWait,
	}},
}

func init() {
	for name, step := range driveSteps {
		RegisterEventMaker(name, "drive", step.waits, makeDrive)
	}
}

type driveRun struct {
	e      *EventContext
	hooks  *DriveHooks
	event  ScheduledEvent
	record *EventRecord
	reads  []DriveRead
	own    func(DriveLogLine) bool
}

func (d *driveRun) read(name string, value any) {
	d.record.Fields[name] = value
	d.reads = append(d.reads, DriveRead{Name: name, At: d.e.now(), Value: value})
}

func (d *driveRun) atPhaseEnd(read func(ctx context.Context, frames []FrameTranscript) error) {
	d.record.complete = func(ctx context.Context, record *EventRecord, frames []FrameTranscript) error {
		err := read(ctx, frames)
		record.Fields["reads"] = d.reads
		markFailed(record, err)
		return err
	}
}

func makeDrive(ctx context.Context, e *EventContext, event ScheduledEvent) (record EventRecord, err error) {
	record = beginEvent(e, event)
	d := &driveRun{e: e, event: event, record: &record, reads: []DriveRead{}}
	defer func() {
		record.Fields["reads"] = d.reads
		record, err = finishEvent(e, record, err)
	}()
	hooks, _ := ctx.Value(driveHooksKey{}).(*DriveHooks)
	if hooks == nil {
		return record, errors.New("drive: the run supplies no drive hooks (WithDriveHooks)")
	}
	if hooks.Build == "" {
		return record, errors.New("drive: the run names no build its programs run at")
	}
	record.Fields["build"] = cmp.Or(hooks.OwnBuilds[event.Name], hooks.Build)
	d.hooks = hooks
	step, ok := driveSteps[event.Name]
	if !ok {
		return record, fmt.Errorf("drive: %q is no drive event of the catalogue", event.Name)
	}
	return record, step.run(d, ctx)
}

const (
	driveLogPoll     = time.Second
	driveLongLogPoll = 10 * time.Second
)

type logMarks map[string]int

func (d *driveRun) logs(ctx context.Context) ([]ProgramLog, error) {
	rule := driveLogRules[d.event.Name]
	if d.hooks.Logs == nil {
		return nil, fmt.Errorf("%s: the run supplies no reader of the %s log", d.event.Name, rule.program)
	}
	logs, err := d.hooks.Logs(ctx, rule.program)
	if err != nil {
		return nil, fmt.Errorf("%s: read the %s log: %w", d.event.Name, rule.program, err)
	}
	if len(logs) == 0 {
		return nil, fmt.Errorf("%s: no running %s logs", d.event.Name, rule.program)
	}
	if !rule.every {
		logs = logs[:1]
	}
	return logs, nil
}

func (d *driveRun) logStart(ctx context.Context) (logMarks, error) {
	logs, err := d.logs(ctx)
	if err != nil {
		return nil, err
	}
	marks := logMarks{}
	for _, log := range logs {
		marks[log.InstanceID] = len(log.Data)
	}
	return marks, nil
}

var errDriveLineMissing = errors.New("the log showed no such line")

func (d *driveRun) awaitLog(ctx context.Context, from logMarks, wait, poll time.Duration, done func(DriveLogMatch) bool) (DriveLogMatch, error) {
	deadline := d.e.now().Add(wait)
	read := map[string]*driveLogLines{}
	for {
		logs, err := d.logs(ctx)
		if err != nil {
			return DriveLogMatch{}, err
		}
		var lines []DriveLogLine
		for _, log := range logs {
			start := from[log.InstanceID]
			if len(log.Data) < start {
				return DriveLogMatch{}, fmt.Errorf("%s: the log of %s holds %d bytes, fewer than the %d it held as the drive began", d.event.Name, log.InstanceID, len(log.Data), start)
			}
			if read[log.InstanceID] == nil {
				read[log.InstanceID] = &driveLogLines{log: log.InstanceID, own: d.own}
			}
			lines = append(lines, read[log.InstanceID].read(log.Data[start:])...)
		}
		match, err := judgeDriveLog(d.event.Name, lines)
		if err != nil {
			return match, err
		}
		if done(match) {
			return match, nil
		}
		left := deadline.Sub(d.e.now())
		if left <= 0 {
			return match, fmt.Errorf("%w within %s: missing %q, with %d refused lines", errDriveLineMissing, wait, match.Missing, len(match.Refused))
		}
		if err := d.e.sleep(ctx, min(poll, left)); err != nil {
			return match, err
		}
	}
}

type driveLogLines struct {
	log    string
	own    func(DriveLogLine) bool
	lines  []DriveLogLine
	parsed int
	number int
}

func (p *driveLogLines) read(log []byte) []DriveLogLine {
	gained := log[p.parsed:]
	complete := bytes.LastIndexByte(gained, '\n') + 1
	p.lines, p.number = p.take(p.lines, gained[:complete])
	p.parsed += complete
	lines, _ := p.take(p.lines[:len(p.lines):len(p.lines)], gained[complete:])
	return lines
}

func (p *driveLogLines) take(lines []DriveLogLine, data []byte) ([]DriveLogLine, int) {
	held := len(lines)
	lines, number := appendDriveLogLines(lines, p.number, data)
	kept := lines[:held]
	for _, line := range lines[held:] {
		if p.own == nil || p.own(line) {
			line.Log = p.log
			kept = append(kept, line)
		}
	}
	return kept, number
}

func (d *driveRun) logged(ctx context.Context, from logMarks) (DriveLogMatch, error) {
	return d.loggedWithin(ctx, from, d.e.bound(), driveLogPoll)
}

func (d *driveRun) loggedWithin(ctx context.Context, from logMarks, wait, poll time.Duration) (DriveLogMatch, error) {
	match, err := d.awaitLog(ctx, from, wait, poll, func(m DriveLogMatch) bool { return m.Shown })
	if err == nil || errors.Is(err, errDriveLineMissing) {
		d.read("log", match)
	}
	return match, err
}

func (d *driveRun) interestRegistration(ctx context.Context) error {
	topics, err := eventCount(d.event.Params, "topics", 302)
	if err != nil {
		return err
	}
	totalBytes, err := eventCount(d.event.Params, "total_bytes", 1182682)
	if err != nil {
		return err
	}
	h := d.hooks.Interest
	if h.Register == nil || h.Claim == nil || h.ClaimRevision == nil || h.Heartbeat == nil || h.RemoveInterest == nil || h.Record == nil || h.RowAfterDeregister == nil || h.Keys == nil || h.SecondCopy == nil {
		return errors.New("interest_registration: the run supplies no registration, role claim, heartbeat, interest removal, record, post-removal row, interest-key or second listener's read")
	}
	d.own = func(l DriveLogLine) bool { _, ok := l.Attrs[reaperChunksAttr]; return ok }
	answers := []DriveAnswer{}
	keysAfter := func(step, read string, act func(context.Context) (DriveAnswer, error)) (accepted bool, err error) {
		answer, err := act(ctx)
		if err != nil {
			return false, fmt.Errorf("interest_registration: %s: %w", step, err)
		}
		answers = append(answers, answer)
		if read == "" {
			return answer.accepted(), nil
		}
		keys, err := h.Keys(ctx)
		if err != nil {
			return false, fmt.Errorf("interest_registration: read the interest keys for %s: %w", read, err)
		}
		d.read(read, nonNilSlice(keys))
		return answer.accepted(), nil
	}
	registered, err := keysAfter("register", "interest_keys_after_register", func(ctx context.Context) (DriveAnswer, error) { return h.Register(ctx, topics, totalBytes) })
	if err != nil {
		return err
	}
	stored, err := h.Record(ctx)
	if err != nil {
		return fmt.Errorf("interest_registration: read the interest record: %w", err)
	}
	d.read("interest_record", stored)
	var before, after uint64
	if registered {
		if err := h.Claim(ctx); err != nil {
			return fmt.Errorf("interest_registration: claim a role for the session: %w", err)
		}
		if before, err = h.ClaimRevision(ctx); err != nil {
			return fmt.Errorf("interest_registration: read the role claim before the heartbeat: %w", err)
		}
	}
	if _, err := keysAfter("heartbeat", "interest_keys_after_heartbeat", h.Heartbeat); err != nil {
		return err
	}
	if registered {
		if after, err = h.ClaimRevision(ctx); err != nil {
			return fmt.Errorf("interest_registration: read the role claim after the heartbeat: %w", err)
		}
	}
	d.read("claim_revisions", map[string]uint64{"before_heartbeat": before, "after_heartbeat": after})
	second, err := h.SecondCopy(ctx)
	if err != nil {
		return fmt.Errorf("interest_registration: read the topics from a second listener: %w", err)
	}
	d.read("second_listener", second)
	if _, err := keysAfter("remove the interest", "", h.RemoveInterest); err != nil {
		return err
	}
	d.read("answers", answers)
	return d.interestCollected(ctx)
}

func (d *driveRun) interestCollected(ctx context.Context) error {
	from, err := d.logStart(ctx)
	if err != nil {
		return err
	}
	deadline := d.e.now().Add(driveCollectionWait + d.e.bound())
	for passes := 0; ; {
		match, err := d.awaitLog(ctx, from, deadline.Sub(d.e.now()), driveLongLogPoll, func(m DriveLogMatch) bool { return len(m.Lines[reaperChunksAttr]) > passes })
		if err != nil && !(passes > 0 && errors.Is(err, errDriveLineMissing)) {
			return err
		}
		passes = len(match.Lines[reaperChunksAttr])
		keys, err := d.hooks.Interest.Keys(ctx)
		if err != nil {
			return fmt.Errorf("interest_registration: read the interest keys after the reaper's pass: %w", err)
		}
		if !slices.ContainsFunc(keys, kvchunk.IsChunkKey) || !d.e.now().Before(deadline) {
			d.read("log", match)
			d.read("interest_keys_after_deregister", nonNilSlice(keys))
			row, err := d.hooks.Interest.RowAfterDeregister(ctx)
			if err != nil {
				return fmt.Errorf("interest_registration: read the interest row after deregistration: %w", err)
			}
			d.read("interest_record_after_deregister", row)
			return nil
		}
	}
}

func (d *driveRun) heldFirstDeliveryMention(ctx context.Context) error {
	if d.hooks.HeldMention == nil {
		return errors.New("held_first_delivery_mention: the run supplies no held delivery")
	}
	from, err := d.logStart(ctx)
	if err != nil {
		return err
	}
	reads, err := d.hooks.HeldMention(ctx, func(ctx context.Context, subject string) (DriveLogLine, error) {
		d.own = func(l DriveLogLine) bool {
			return l.Msg == outboxPublishFailed && strings.Contains(l.Attrs["error"], `"`+subject+`"`)
		}
		match, err := d.awaitLog(ctx, from, d.e.bound(), driveLogPoll, func(m DriveLogMatch) bool { return len(m.Lines["held_event"]) > 0 })
		if err != nil {
			return DriveLogLine{}, fmt.Errorf("wait for Dispatch's refused publish on %s: %w", subject, err)
		}
		return match.Lines["held_event"][0], nil
	})
	d.read("programs", nonNilSlice(reads.Programs))
	d.read("order", nonNilSlice(reads.Order))
	d.read("held_delivery", nonNilSlice(reads.HeldDelivery))
	d.read("stored_mention", nonNilSlice(reads.StoredMention))
	if err != nil {
		return fmt.Errorf("held_first_delivery_mention: %w", err)
	}
	d.own = func(l DriveLogLine) bool {
		return l.Attrs["owner"] == reads.Issue || l.Msg == outboxPublishFailed && l.Attrs["event_id"] == reads.HeldEvent
	}
	_, err = d.logged(ctx, from)
	return err
}

func (d *driveRun) roleHolderKill(ctx context.Context) error {
	if d.hooks.RoleHolderKill == nil {
		return errors.New("role_holder_kill: the run supplies no kill of a role's holder")
	}
	from, err := d.logStart(ctx)
	if err != nil {
		return err
	}
	kill, copies, err := d.hooks.RoleHolderKill(ctx)
	if err != nil {
		return fmt.Errorf("role_holder_kill: %w", err)
	}
	kill.Owed = nonNilSlice(kill.Owed)
	d.atPhaseEnd(func(ctx context.Context, frames []FrameTranscript) error {
		received, err := copies(ctx, frames)
		if err != nil {
			return fmt.Errorf("role_holder_kill: read the copies of the owed messages at the phase's end: %w", err)
		}
		kept := kill.Kept
		kill.Received, kept.Received = []DriveMessage{}, []DriveMessage{}
		for _, copy := range received {
			if copy.EventID == kept.EventID {
				kept.Received = append(kept.Received, copy)
			} else {
				kill.Received = append(kill.Received, copy)
			}
		}
		d.read("deliveries_to_next_holder", kill)
		d.read("kept_role_message", kept)
		return nil
	})
	d.own = func(l DriveLogLine) bool {
		return l.Attrs["role"] == kill.Role && l.Attrs["previous_session_id"] == kill.FormerHolder
	}
	_, err = d.logged(ctx, from)
	return err
}

const (
	handbackPoll   = 10 * time.Millisecond
	handbackQuiet  = 250 * time.Millisecond
	handbackWindow = time.Second

	handbackAcknowledged = "acknowledged"
	handbackHandedBack   = "handed_back"
	handbackTakenOver    = "taken_over"
)

var handbackNAKs = regexp.MustCompile(`PUB ` + regexp.QuoteMeta("$JS.ACK."+bus.Stream+"."+bus.DispatchJobDurable+".") + `\S+ 4\r\n-NAK\r\n`)

var errHoldLostLate = fmt.Errorf("past the %s in which the holder's NATS client surely still has the stalled connection: the event was not made", handbackWindow)

func (d *driveRun) takeoverStalledHandback(ctx context.Context) error {
	if err := d.stalledHandback(ctx); err != nil {
		return fmt.Errorf("takeover_stalled_handback: %w", err)
	}
	return nil
}

func (d *driveRun) stalledHandback(ctx context.Context) (err error) {
	h := d.hooks.Handback
	if h.NATSURL == "" || h.Hold == nil || h.Acknowledge == nil || h.HandBack == nil || h.Lose == nil || h.TakeOver == nil || h.Reads == nil || h.Close == nil {
		return errors.New("the run supplies no NATS URL, hold, acknowledgements, hand-back, loss, take-over, reads or end")
	}
	kind := "stalling"
	if value, ok := d.hooks.Knobs["handback_proxy"]; ok {
		name, _ := value.(string)
		if name != "stalling" && name != "reading" {
			return fmt.Errorf("knob handback_proxy %v is not stalling or reading", value)
		}
		kind = name
	}
	d.record.Fields["handback_proxy"] = kind
	proxy, err := startHandbackProxy(kind, h.NATSURL)
	if err != nil {
		return fmt.Errorf("start the %s proxy: %w", kind, err)
	}
	defer func() { err = errors.Join(err, h.Close(ctx), proxy.Close()) }()
	client, err := h.Hold(ctx, proxy)
	if err != nil {
		return fmt.Errorf("take the hold through the %s proxy: %w", kind, err)
	}
	sockets := []HandbackSocket{}
	defer func() { d.read("client_send_queue", sockets) }()

	stalledAt := d.e.now()
	proxy.Stall()
	if err := h.Acknowledge(ctx); err != nil {
		return fmt.Errorf("fill what the %s proxy still takes in: %w", kind, err)
	}
	acknowledged, taken, err := d.settledHandback(ctx, proxy, client, stalledAt.Add(handbackWindow))
	if err != nil {
		return err
	}
	sockets = append(sockets, acknowledged)
	want := uint64(len(taken)) + acknowledged.TxQueue
	nakBytes, err := h.HandBack(ctx)
	if err != nil {
		return fmt.Errorf("stop the holder: %w", err)
	}
	want += nakBytes
	var queued HandbackSocket
	var held bool
	for {
		if queued, taken, err = d.handbackWritten(ctx, proxy, handbackHandedBack, client); err != nil {
			return err
		}
		held = uint64(len(taken))+queued.TxQueue >= want && queued.TxQueue >= nakBytes && !handbackNAKs.Match(taken)
		written := held
		if kind == "reading" {
			written = queued.TxQueue == 0 && handbackNAKs.Match(taken)
		}
		if written || d.e.now().Sub(stalledAt) >= handbackWindow {
			break
		}
		if err := d.e.sleep(ctx, handbackPoll); err != nil {
			return err
		}
	}
	sockets = append(sockets, queued)
	left := len(handbackNAKs.FindAll(taken, -1))
	d.record.Fields["bytes_held_in_client_send_queue"] = held
	d.e.evidence(d.record, "handback_proxy", map[string]any{
		"proxy": kind, "client": client, "bytes_read_after_stall": len(taken), "naks_read_after_stall": left, "nak_bytes": nakBytes,
	})
	switch {
	case kind == "stalling" && !held:
		return fmt.Errorf("the hand-back is not in the client's send queue behind the stalling proxy %s after the stall: its naks take %d bytes, its tx_queue is %d, and the proxy read %d bytes with %d naks among them, of the %d in all that the client's acknowledgements and naks take: the take-over was not forced behind a stalled hand-back",
			d.e.now().Sub(stalledAt), nakBytes, queued.TxQueue, len(taken), left, want)
	case kind == "reading" && (queued.TxQueue > 0 || left == 0):
		return fmt.Errorf("the hand-back's bytes stayed in the client's send queue behind the reading proxy: its tx_queue is %d and the proxy read %d naks: the control planted nothing", queued.TxQueue, left)
	}
	if err := h.Lose(ctx); err != nil {
		return fmt.Errorf("force the take-over: %w", err)
	}
	lost := d.e.now().Sub(stalledAt)
	d.e.evidence(d.record, "hold_lost", map[string]any{"after_stall_ms": lost.Milliseconds(), "window_ms": handbackWindow.Milliseconds()})
	if lost > handbackWindow {
		return fmt.Errorf("the hold was lost %s after the stall, %w", lost, errHoldLostLate)
	}
	if err := h.TakeOver(ctx); err != nil {
		return fmt.Errorf("await the take-over: %w", err)
	}
	after, err := d.handbackSocket(ctx, proxy, handbackTakenOver, client)
	if err != nil {
		return err
	}
	sockets = append(sockets, after)
	proxy.Move()
	ending, cancel := context.WithTimeout(ctx, driveBound(d.e))
	err = proxy.AwaitEnded(ending, client)
	cancel()
	if err != nil {
		return err
	}
	reads, err := h.Reads(ctx)
	if err != nil {
		return fmt.Errorf("read what became of the messages: %w", err)
	}
	d.read("handed_back", nonNilSlice(reads.HandedBack))
	d.read("durable_created", nonNilSlice(reads.DurableCreated))
	d.read("deliveries", nonNilSlice(reads.Deliveries))
	d.read("naks", nonNilSlice(reads.NAKs))
	d.read("severed_lines", nonNilSlice(reads.SeveredLines))
	return nil
}

func (d *driveRun) handbackSocket(ctx context.Context, proxy HandbackProxy, moment, client string) (HandbackSocket, error) {
	data, err := d.procNetTCP(ctx)
	if err != nil {
		return HandbackSocket{}, fmt.Errorf("read /proc/net/tcp: %w", err)
	}
	entries, err := ParseProcNetTCP(data)
	if err != nil {
		return HandbackSocket{}, err
	}
	local, remote, err := proxiedConnection(client, proxy.URL())
	if err != nil {
		return HandbackSocket{}, err
	}
	socket := HandbackSocket{Moment: moment, At: d.e.now()}
	if i := slices.IndexFunc(entries, func(e ProcNetTCPEntry) bool { return e.Local == local && e.Remote == remote }); i >= 0 {
		socket.Exists, socket.TCPState, socket.TxQueue = true, entries[i].State, entries[i].TxQueue
	}
	return socket, nil
}

func (d *driveRun) handbackWritten(ctx context.Context, proxy HandbackProxy, moment, client string) (HandbackSocket, []byte, error) {
	taken, err := proxy.ReadByProxy(client)
	if err != nil {
		return HandbackSocket{}, nil, err
	}
	socket, err := d.handbackSocket(ctx, proxy, moment, client)
	return socket, taken, err
}

func (d *driveRun) settledHandback(ctx context.Context, proxy HandbackProxy, client string, until time.Time) (HandbackSocket, []byte, error) {
	var written uint64
	since := d.e.now()
	for {
		socket, taken, err := d.handbackWritten(ctx, proxy, handbackAcknowledged, client)
		if err != nil {
			return socket, taken, err
		}
		now := d.e.now()
		if n := uint64(len(taken)) + socket.TxQueue; n != written {
			written, since = n, now
		}
		if now.Sub(since) >= handbackQuiet || !now.Before(until) {
			return socket, taken, nil
		}
		if err := d.e.sleep(ctx, handbackPoll); err != nil {
			return socket, taken, err
		}
	}
}

func (d *driveRun) procNetTCP(ctx context.Context) ([]byte, error) {
	if d.hooks.ProcNetTCP != nil {
		return d.hooks.ProcNetTCP(ctx)
	}
	return os.ReadFile("/proc/net/tcp")
}

func (d *driveRun) roleLaneRefusedRevoked(ctx context.Context) (err error) {
	h := d.hooks.RoleLane
	if h.Take == nil || h.Restore == nil {
		return errors.New("role_lane_refused_revoked: the run supplies no change or restore of the role lane's grant")
	}
	from, err := d.logStart(ctx)
	if err != nil {
		return err
	}
	var match DriveLogMatch
	changes := []RoleLaneChange{}
	taken := false
	defer func() {
		if taken {
			restoreCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), d.e.bound())
			defer cancel()
			err = errors.Join(err, h.Restore(restoreCtx))
		}
		d.read("grant_changes", changes)
		for _, read := range []string{laneRevokedRead, laneRefusedRead, laneProbeRead, laneRebindRead} {
			d.read(read, nonNilSlice(match.Lines[read]))
		}
		d.read("log", match)
	}()
	change := func(name string, apply func(context.Context) error, takes bool) error {
		changes = append(changes, RoleLaneChange{Change: name, At: d.e.now().UTC()})
		taken = taken || takes
		if err := apply(ctx); err != nil {
			return fmt.Errorf("role_lane_refused_revoked: %s the role lane's grant: %w", name, err)
		}
		taken = takes
		return nil
	}
	await := func(what string, done func(DriveLogMatch) bool) error {
		var err error
		if match, err = d.awaitLog(ctx, from, d.e.bound(), driveLogPoll, done); err != nil {
			return fmt.Errorf("role_lane_refused_revoked: wait for %s: %w", what, err)
		}
		return nil
	}
	lines := func(m DriveLogMatch, read string) int { return len(m.Lines[read]) }
	back := d.e.away(roleLaneRevoked)
	if err := change(laneGrantRevoked, h.Take, true); err != nil {
		return err
	}
	if err := await("the end of the live lane's subscription", func(m DriveLogMatch) bool { return lines(m, laneRevokedRead) > 0 }); err != nil {
		return err
	}
	if err := change(laneGrantRestored, h.Restore, false); err != nil {
		return err
	}
	if err := await("the lane to come back after its revocation", func(m DriveLogMatch) bool { return lines(m, laneRebindRead) > 0 }); err != nil {
		return err
	}
	before := match
	if err := change(laneGrantRefused, h.Take, true); err != nil {
		return err
	}
	if err := await("a refusal of the lane's new subscription at two probes", func(m DriveLogMatch) bool {
		return lines(m, laneRefusedRead) > lines(before, laneRefusedRead) && lines(m, laneProbeRead) >= lines(before, laneProbeRead)+2
	}); err != nil {
		return err
	}
	if err := change(laneGrantRestored, h.Restore, false); err != nil {
		return err
	}
	if err := await("the lane to come back after its refusal", func(m DriveLogMatch) bool { return m.Shown }); err != nil {
		return err
	}
	back()
	return nil
}

func (d *driveRun) twoFailedRequests(ctx context.Context) error {
	if d.hooks.TwoFailedRequests == nil {
		return errors.New("two_failed_requests: the run supplies no two failing requests")
	}
	reads, err := d.hooks.TwoFailedRequests(ctx)
	d.read("requests", nonNilSlice(reads.Requests))
	d.e.evidence(d.record, failedRequestsEvidence, map[string]any{"tries": reads.Tries, "discarded": nonNilSlice(reads.Discarded)})
	if err != nil {
		return fmt.Errorf("two_failed_requests: %w", err)
	}
	return nil
}

func (d *driveRun) resendInProcess(ctx context.Context) error {
	if d.hooks.ResendInProcess == nil {
		return errors.New("resend_in_process: the run supplies no publishes and resends")
	}
	reads, err := d.hooks.ResendInProcess(ctx)
	d.read("answers", nonNilSlice(reads.Answers))
	d.read("in_process", nonNilSlice(reads.InProcess))
	if err != nil {
		return fmt.Errorf("resend_in_process: %w", err)
	}
	return nil
}

func (d *driveRun) webhookReplayInProcess(ctx context.Context) error {
	if d.hooks.WebhookReplayInProcess == nil {
		return errors.New("webhook_replay_in_process: the run supplies no delivery and replay")
	}
	from, err := d.logStart(ctx)
	if err != nil {
		return err
	}
	reads, err := d.hooks.WebhookReplayInProcess(ctx)
	if err != nil {
		return fmt.Errorf("webhook_replay_in_process: %w", err)
	}
	d.read("answers", nonNilSlice(reads.Answers))
	d.own = reads.Own
	match, err := d.logged(ctx, from)
	d.read("in_process_lines", nonNilSlice(match.Lines["in_process_lines"]))
	return err
}

func (d *driveRun) undecodableRoleEnvelope(ctx context.Context) error {
	if d.hooks.Publish == nil || d.hooks.RoleCopies == nil || d.hooks.Role == nil {
		return errors.New("undecodable_role_envelope: the run supplies no publisher, copy read, or role and session that does not hold it")
	}
	role, release, err := d.hooks.Role(ctx)
	if err != nil {
		return fmt.Errorf("undecodable_role_envelope: %w", err)
	}
	defer release()
	eventID := d.e.now().UnixNano()
	mark := driveFrameMark(eventID)
	frame, err := undecodableRoleFrame(role.Key, eventID)
	if err != nil {
		return err
	}
	from, err := d.logStart(ctx)
	if err != nil {
		return err
	}
	subject := contracts.LegacyAgentSubject(role.OtherSession)
	seq, err := d.hooks.Publish(ctx, subject, mark, frame)
	if err != nil {
		return fmt.Errorf("undecodable_role_envelope: publish the frame on %s: %w", subject, err)
	}
	d.e.evidence(d.record, "publish", map[string]any{"subject": subject, "event_id": eventID, "stream_seq": seq, "bytes": len(frame)})
	d.own = func(l DriveLogLine) bool { return l.Attrs["stream_seq"] == strconv.FormatUint(seq, 10) }
	copies, copiesErr := d.hooks.RoleCopies(ctx, role, mark, seq)
	if copiesErr != nil {
		copiesErr = fmt.Errorf("undecodable_role_envelope: read the frame's copies: %w", copiesErr)
	} else {
		d.atPhaseEnd(func(ctx context.Context, frames []FrameTranscript) error {
			read, err := copies(ctx, frames)
			if err != nil {
				return fmt.Errorf("undecodable_role_envelope: read the frame's copies at the phase's end: %w", err)
			}
			read.Stored.Kept, read.Stored.Forwarded = nonNilSlice(read.Stored.Kept), nonNilSlice(read.Stored.Forwarded)
			d.read("stored_frames", read.Stored)
			d.read("session_copies", nonNilSlice(read.Session))
			d.read("kept_lane_copy", nonNilSlice(read.Holder))
			return nil
		})
	}
	_, err = d.logged(ctx, from)
	return errors.Join(copiesErr, err)
}

const driveFrameMarkPrefix = harnessdrop.ControlMarker + "-drive-"

func driveFrameMark(eventID int64) string {
	return driveFrameMarkPrefix + strconv.FormatInt(eventID, 10)
}

func undecodableRoleFrame(role string, eventID int64) ([]byte, error) {
	return json.Marshal(map[string]any{
		"topic":           contracts.RoleTopicPrefix + role,
		"event_id":        eventID,
		"source_event_id": driveFrameMark(eventID),
		"dedupe_key":      driveFrameMark(eventID),
		"source":          "envoyload",
		"payload":         map[string]string{"drive": "undecodable_role_envelope"},
	})
}

func (d *driveRun) unreadableRoleFrameKept(ctx context.Context) error {
	if d.hooks.Publish == nil || d.hooks.Role == nil {
		return errors.New("unreadable_role_frame_kept: the run supplies no publisher or role")
	}
	role, release, err := d.hooks.Role(ctx)
	if err != nil {
		return fmt.Errorf("unreadable_role_frame_kept: %w", err)
	}
	defer release()
	mark := driveFrameMark(d.e.now().UnixNano())
	frame, err := unreadableRoleFrame(mark)
	if err != nil {
		return err
	}
	from, err := d.logStart(ctx)
	if err != nil {
		return err
	}
	subject := bus.KeptRoleSubject(role.Key)
	seq, err := d.hooks.Publish(ctx, subject, mark, frame)
	if err != nil {
		return fmt.Errorf("unreadable_role_frame_kept: publish the frame on %s: %w", subject, err)
	}
	d.e.evidence(d.record, "publish", map[string]any{"subject": subject, "event_id": mark, "stream_seq": seq, "bytes": len(frame)})
	d.own = func(l DriveLogLine) bool {
		return l.Attrs["role"] == role.Key && l.Attrs["sequence"] == strconv.FormatUint(seq, 10)
	}
	match, err := d.loggedWithin(ctx, from, driveKeptSweepPeriod+d.e.bound(), driveLongLogPoll)
	d.read("kept_lane_error_line", nonNilSlice(match.Lines["kept_lane_error_line"]))
	return err
}

const unreadableTopicItems = 16384

func unreadableRoleFrame(eventID string) ([]byte, error) {
	topic := make([]string, unreadableTopicItems)
	for i := range topic {
		topic[i] = fmt.Sprintf("notifications.load.drive.%06d", i)
	}
	frame, err := json.Marshal(map[string]any{"topic": topic, "event_id": eventID, "dedupe_key": eventID, "source": "envoyload"})
	if err != nil {
		return nil, err
	}
	if len(frame) >= 1<<20 {
		return nil, fmt.Errorf("unreadable_role_frame_kept: the frame is %d bytes, not under the server's 1 MiB max payload", len(frame))
	}
	return frame, nil
}

func proxiedConnection(client, proxyURL string) (local, remote netip.AddrPort, err error) {
	proxy, err := url.Parse(proxyURL)
	if err != nil {
		return local, remote, fmt.Errorf("the proxy's address: %w", err)
	}
	if local, err = netip.ParseAddrPort(client); err != nil {
		return local, remote, fmt.Errorf("the client's address: %w", err)
	}
	if remote, err = netip.ParseAddrPort(proxy.Host); err != nil {
		return local, remote, fmt.Errorf("the proxy's address: %w", err)
	}
	return netip.AddrPortFrom(local.Addr().Unmap(), local.Port()), remote, nil
}

// HandbackProxy is the proxy the holder of takeover_stalled_handback reaches NATS through: knob
// handback_proxy's stalling proxy (internal/stallrelay), which stops reading the client's socket, so
// the hand-back stays in the client's own kernel send queue; or its reading proxy, the drive's
// negative control, which reads the bytes and holds them, so the queue drains. ReadByProxy is what the
// proxy read or holds of the client at that address since the stall. With the client's send queue it
// adds up to what the client wrote since then, but only once the sum has stood still for longer than
// Linux delays an acknowledgement (200 ms at most): until then a byte the proxy's kernel received is
// still in the client's queue too. Move ends the stall: the stalling proxy reads what the client's
// kernel still sends, and the reading one forwards what it held. AwaitEnded then waits until the
// stalled connection of the client at that address has ended at both ends.
type HandbackProxy interface {
	URL() string
	Connections() []stallrelay.Connection
	Stall()
	ReadByProxy(client string) ([]byte, error)
	Move()
	AwaitEnded(ctx context.Context, client string) error
	Close() error
}

func startHandbackProxy(kind, target string) (HandbackProxy, error) {
	if kind == "reading" {
		proxy, err := startReadingProxy(target)
		if err != nil {
			return nil, err
		}
		return proxy, nil
	}
	relay, err := stallrelay.Start(target)
	if err != nil {
		return nil, err
	}
	return stallingProxy{relay}, nil
}

type stallingProxy struct{ *stallrelay.Relay }

func (p stallingProxy) AwaitEnded(ctx context.Context, client string) error {
	for _, stalled := range p.Stalled() {
		if stalled.Client.String() == client {
			return awaitProxyEnd(ctx, client, stalled.Ended)
		}
	}
	return fmt.Errorf("the stalling proxy stalled no connection of client %s", client)
}

func awaitProxyEnd(ctx context.Context, client string, ended <-chan struct{}) error {
	select {
	case <-ended:
		return nil
	case <-ctx.Done():
		return fmt.Errorf("the stalled connection of client %s did not end at both ends once the proxy moved: %w", client, context.Cause(ctx))
	}
}

func (p stallingProxy) ReadByProxy(client string) ([]byte, error) { return p.ReadFromClient(client) }

type readingProxy struct {
	listener net.Listener
	target   string
	url      string

	mu    sync.Mutex
	conns []*readingConn
}

type readingConn struct {
	client, server net.Conn
	stalled        bool
	stopped        bool
	clientEnded    bool
	held           []byte
	ended          chan struct{}
}

func startReadingProxy(target string) (*readingProxy, error) {
	server, err := url.Parse(target)
	if err != nil {
		return nil, fmt.Errorf("read the NATS URL %q the reading proxy relays to: %w", target, err)
	}
	if server.Host == "" {
		return nil, fmt.Errorf("read the NATS URL %q the reading proxy relays to: it names no host", target)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, fmt.Errorf("listen for the reading proxy: %w", err)
	}
	relayed := *server
	relayed.Host = listener.Addr().String()
	p := &readingProxy{listener: listener, target: server.Host, url: relayed.String()}
	go p.serve()
	return p, nil
}

func (p *readingProxy) URL() string { return p.url }

func (p *readingProxy) serve() {
	for {
		client, err := p.listener.Accept()
		if err != nil {
			return
		}
		server, err := net.Dial("tcp", p.target)
		if err != nil {
			_ = client.Close()
			continue
		}
		c := &readingConn{client: client, server: server, ended: make(chan struct{})}
		p.mu.Lock()
		p.conns = append(p.conns, c)
		p.mu.Unlock()
		go p.toServer(c)
		go c.toClient()
	}
}

func (p *readingProxy) toServer(c *readingConn) {
	buffer := make([]byte, 32<<10)
	for {
		n, err := c.client.Read(buffer)
		p.mu.Lock()
		stalled := c.stalled
		if stalled {
			c.held = append(c.held, buffer[:n]...)
		}
		c.clientEnded = err != nil
		p.mu.Unlock()
		if !stalled && n > 0 {
			if _, err := c.server.Write(buffer[:n]); err != nil {
				return
			}
		}
		if err != nil {
			if !stalled {
				c.endServer()
			}
			return
		}
	}
}

func (c *readingConn) toClient() {
	defer close(c.ended)
	defer c.client.Close()
	defer c.server.Close()
	if _, err := io.Copy(c.client, c.server); err != nil {
		_, _ = io.Copy(io.Discard, c.server)
	}
}

func (c *readingConn) endServer() { _ = c.server.(*net.TCPConn).CloseWrite() }

func (p *readingProxy) Connections() []stallrelay.Connection {
	p.mu.Lock()
	defer p.mu.Unlock()
	connections := make([]stallrelay.Connection, len(p.conns))
	for i, c := range p.conns {
		connections[i] = stallrelay.Connection{Client: c.client.RemoteAddr(), Upstream: c.server.LocalAddr()}
	}
	return connections
}

func (p *readingProxy) Stall() {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, c := range p.conns {
		if !c.clientEnded {
			c.stalled, c.stopped = true, true
		}
	}
}

func (p *readingProxy) ReadByProxy(client string) ([]byte, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	var held []byte
	for _, c := range p.conns {
		if c.client.RemoteAddr().String() == client {
			held = append(held, c.held...)
		}
	}
	return held, nil
}

func (p *readingProxy) Move() {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, c := range p.conns {
		if !c.stalled {
			continue
		}
		_, _ = c.server.Write(c.held)
		c.stalled = false
		if c.clientEnded {
			c.endServer()
		}
	}
}

func (p *readingProxy) AwaitEnded(ctx context.Context, client string) error {
	p.mu.Lock()
	i := slices.IndexFunc(p.conns, func(c *readingConn) bool { return c.stopped && c.client.RemoteAddr().String() == client })
	p.mu.Unlock()
	if i < 0 {
		return fmt.Errorf("the reading proxy stalled no connection of client %s", client)
	}
	return awaitProxyEnd(ctx, client, p.conns[i].ended)
}

func (p *readingProxy) Close() error {
	err := p.listener.Close()
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, c := range p.conns {
		_ = c.client.Close()
		_ = c.server.Close()
	}
	return err
}

// DriveLogLine is one line of a program's log as parseDriveLogLines reads it: a record of log/slog's
// JSON handler (the listener's), a record of its text handler (Dispatch's), or a line of the
// standard log package without its date and time: a record of log/slog's default handler (the
// listener's NATS connections'), or a msg alone (the webhook routes' `<source> publish ...`). Any
// other line is its msg whole. Log is the generation whose log holds it.
type DriveLogLine struct {
	Log   string            `json:"log,omitempty"`
	Line  int               `json:"line"`
	Level string            `json:"level"`
	Msg   string            `json:"msg"`
	Attrs map[string]string `json:"attrs"`
	Cut   map[string]int    `json:"cut,omitempty"`
}

func (l DriveLogLine) at() (time.Time, error) { return time.Parse(time.RFC3339Nano, l.Attrs["time"]) }

// DriveLogMatch is what judgeDriveLog read of a program's log for one drive.
type DriveLogMatch struct {
	Drive   string                    `json:"drive"`
	Lines   map[string][]DriveLogLine `json:"lines"`
	Refused []DriveLogRefusal         `json:"refused"`
	Missing []string                  `json:"missing"`
	Shown   bool                      `json:"shown"`
}

// DriveLogRefusal is a line a drive's pass read forbids.
type DriveLogRefusal struct {
	Line DriveLogLine `json:"line"`
	Why  string       `json:"why"`
}

const driveLogAttrCap = 1024

func (l DriveLogLine) cut() DriveLogLine {
	attrs := make(map[string]string, len(l.Attrs))
	for key, value := range l.Attrs {
		if len(value) > driveLogAttrCap {
			if l.Cut == nil {
				l.Cut = map[string]int{}
			}
			l.Cut[key] = len(value)
			value = strings.ToValidUTF8(value[:driveLogAttrCap], "")
		}
		attrs[key] = value
	}
	l.Attrs = attrs
	return l
}

func (m *DriveLogMatch) add(read string, l DriveLogLine) {
	m.Lines[read] = append(m.Lines[read], l.cut())
}

func (m *DriveLogMatch) refuse(l DriveLogLine, why string) {
	m.Refused = append(m.Refused, DriveLogRefusal{Line: l.cut(), Why: why})
}

func (m *DriveLogMatch) miss(why string) { m.Missing = append(m.Missing, why) }

type driveLogRule struct {
	program string
	every   bool
	judge   func(m *DriveLogMatch, lines []DriveLogLine)
}

const (
	reaperChunksAttr       = "chunks_collected"
	heldMentionLine        = "dispatch: a comment mention's send waits behind an earlier event of its owner"
	heldFallbackLine       = "dispatch outbox: a fallback copy of a mention waits behind an earlier event of its owner"
	outboxPublishFailed    = "dispatch outbox: publish event"
	takeoverCopyLine       = "listener takeover copy pass copied the previous holder's role messages to the role's kept lane"
	probeFailedLine        = "self-health probe failed"
	roleLaneInactive       = "role lane subscription inactive"
	recoveredLine          = "self-health recovered"
	asyncErrorLine         = "envoy nats async error"
	publishInProcess       = "publish in process"
	exceptionInProcessLine = "listener exception publish in process"
	exceptionFailedLine    = "listener exception publish failed"
	sessionRelayCopyLine   = "listener session relay copied a role message to the role's kept lane"
	keptUndecodableLine    = "listener kept role message cannot be decoded"
	keptErrorLimit         = 256
)

const (
	laneRevokedRead = "lane_revoked"
	laneRefusedRead = "lane_refused"
	laneProbeRead   = "self_health_probe"
	laneRebindRead  = "rebind"
)

var laneRefusal = regexp.MustCompile(`Subscription to "` + regexp.QuoteMeta(contracts.RoleTopicPrefix) + `>"(?: using queue "[^"]*")?( \(sid "[^"]*"\))?$`)

func roleLaneRead(l DriveLogLine) string {
	switch {
	case l.Msg == probeFailedLine && strings.Contains(l.Attrs["error"], roleLaneInactive):
		return laneProbeRead
	case l.Msg == recoveredLine:
		return laneRebindRead
	case l.Msg != asyncErrorLine:
		return ""
	}
	refusal := laneRefusal.FindStringSubmatch(l.Attrs["error"])
	switch {
	case refusal == nil:
		return ""
	case refusal[1] == "":
		return laneRefusedRead
	}
	return laneRevokedRead
}

var webhookSources = []string{"github", "slack", "ghostwispr"}

var driveLogRules = map[string]driveLogRule{
	"interest_registration": {"listener", false, func(m *DriveLogMatch, lines []DriveLogLine) {
		for _, l := range lines {
			switch _, ok := l.Attrs[reaperChunksAttr]; {
			case !ok:
			case l.Attrs["error"] != "":
				m.refuse(l, "a pass of a chunked store failed: "+l.Msg)
			default:
				m.add(reaperChunksAttr, l)
			}
		}
		if len(m.Lines[reaperChunksAttr]) == 0 {
			m.miss("no pass of the reaper logs chunks_collected")
		}
	}},
	"held_first_delivery_mention": {"dispatch", false, func(m *DriveLogMatch, lines []DriveLogLine) {
		waited := false
		for _, l := range lines {
			switch l.Msg {
			case heldMentionLine, heldFallbackLine:
				m.add("held_send", l)
				if heldFor, ok := logDuration(l.Attrs["held_for"]); ok && heldFor >= time.Minute {
					waited = true
				}
			case outboxPublishFailed:
				m.add("held_event", l)
			}
		}
		if held := m.Lines["held_event"]; len(held) > 1 {
			first, firstErr := held[0].at()
			last, lastErr := held[len(held)-1].at()
			waited = waited || firstErr == nil && lastErr == nil && last.Sub(first) >= time.Minute
		}
		if !waited {
			m.miss(fmt.Sprintf("no WARN %q or %q names a wait (held_for) of a minute or more, and the ERROR %q lines of the held event span no minute", heldMentionLine, heldFallbackLine, outboxPublishFailed))
		}
	}},
	"role_holder_kill": {"listener", true, func(m *DriveLogMatch, lines []DriveLogLine) {
		copied := false
		for _, l := range lines {
			if l.Msg != takeoverCopyLine {
				continue
			}
			m.add("takeover_copy", l)
			if n, err := strconv.Atoi(l.Attrs["copied"]); err == nil && n > 0 {
				copied = true
			}
		}
		if !copied {
			m.miss(fmt.Sprintf("no INFO %q names a copy (copied above 0)", takeoverCopyLine))
		}
	}},
	"role_lane_refused_revoked": {"listener", false, func(m *DriveLogMatch, lines []DriveLogLine) {
		var outages [2]struct {
			ended, refused, probes int
			back                   bool
		}
		n := 0
		for _, l := range lines {
			read := roleLaneRead(l)
			if read == "" || n == len(outages) {
				continue
			}
			outage := &outages[n]
			switch read {
			case laneRevokedRead:
				outage.ended++
			case laneRefusedRead:
				outage.refused++
			case laneProbeRead:
				outage.probes++
			case laneRebindRead:
				if outage.probes == 0 {
					continue
				}
				outage.back = true
				n++
			}
			m.add(read, l)
		}
		revoked, refused := outages[0], outages[1]
		if revoked.ended == 0 {
			m.miss(fmt.Sprintf("no %q says that NATS ended the live role lane's subscription (its sid)", asyncErrorLine))
		}
		if revoked.probes == 0 {
			m.miss(fmt.Sprintf("no WARN %q names %q once the lane is revoked", probeFailedLine, roleLaneInactive))
		}
		if !revoked.back {
			m.miss(fmt.Sprintf("no INFO %q after the revoked lane's grant is restored", recoveredLine))
		}
		if refused.refused == 0 {
			m.miss(fmt.Sprintf("no %q says that NATS refused a new subscription of the role lane once the lane had come back", asyncErrorLine))
		}
		if refused.probes < 2 {
			m.miss(fmt.Sprintf("%d WARN %q lines name %q while the lane is refused, want one at each probe period: two at least", refused.probes, probeFailedLine, roleLaneInactive))
		}
		if !refused.back {
			m.miss(fmt.Sprintf("no INFO %q after the refused lane's grant is restored", recoveredLine))
		}
	}},
	"webhook_replay_in_process": {"listener", false, func(m *DriveLogMatch, lines []DriveLogLine) {
		replayed := false
		for _, l := range lines {
			switch {
			case l.Msg == exceptionInProcessLine:
				m.add("in_process_lines", l)
			case l.Msg == exceptionFailedLine:
				m.refuse(l, "a delivery exception's publish logged as failed")
			default:
				switch webhookPublishResult(l.Msg) {
				case "in process":
					m.add("in_process_lines", l)
					replayed = true
				case "failed":
					m.refuse(l, "a webhook delivery's publish logged as failed")
				}
			}
		}
		if !replayed {
			m.miss("no `<source> publish in process` line of a webhook delivery")
		}
	}},
	"undecodable_role_envelope": {"listener", true, func(m *DriveLogMatch, lines []DriveLogLine) {
		for _, l := range lines {
			if strings.HasPrefix(l.Msg, sessionRelayCopyLine) {
				m.add("kept_lane_copy_line", l)
			}
		}
		if len(m.Lines["kept_lane_copy_line"]) == 0 {
			m.miss(fmt.Sprintf("no INFO %q", sessionRelayCopyLine))
		}
	}},
	"unreadable_role_frame_kept": {"listener", true, func(m *DriveLogMatch, lines []DriveLogLine) {
		named := false
		for _, l := range lines {
			if l.Msg != keptUndecodableLine {
				continue
			}
			m.add("kept_lane_error_line", l)
			text := l.Attrs["error"]
			switch {
			case !strings.EqualFold(l.Level, "ERROR"):
				m.refuse(l, fmt.Sprintf("logged at %q, not ERROR", l.Level))
			case len(text) > keptErrorLimit:
				m.refuse(l, fmt.Sprintf("its error is %d bytes, over %d", len(text), keptErrorLimit))
			case strings.Contains(text, "topic") && strings.Contains(text, "a JSON array"):
				named = true
			}
		}
		if !named {
			m.miss(fmt.Sprintf("no ERROR %q names the topic and its JSON type in %d bytes or fewer", keptUndecodableLine, keptErrorLimit))
		}
	}},
}

func webhookPublishResult(msg string) string {
	for _, source := range webhookSources {
		switch {
		case strings.Contains(msg, source+" "+publishInProcess):
			return "in process"
		case strings.Contains(msg, source+" publish failed"):
			return "failed"
		}
	}
	return ""
}

func logDuration(value string) (time.Duration, bool) {
	if d, err := time.ParseDuration(value); err == nil {
		return d, true
	}
	if n, err := strconv.ParseInt(value, 10, 64); err == nil {
		return time.Duration(n), true
	}
	return 0, false
}

func judgeDriveLog(driveName string, lines []DriveLogLine) (DriveLogMatch, error) {
	rule, ok := driveLogRules[driveName]
	if !ok {
		return DriveLogMatch{}, fmt.Errorf("drive %q parses no log", driveName)
	}
	m := DriveLogMatch{Drive: driveName, Lines: map[string][]DriveLogLine{}, Refused: []DriveLogRefusal{}, Missing: []string{}}
	rule.judge(&m, lines)
	m.Shown = len(m.Missing) == 0 && len(m.Refused) == 0
	return m, nil
}

func parseDriveLogLines(data []byte) []DriveLogLine {
	lines, _ := appendDriveLogLines(nil, 0, data)
	return lines
}

func appendDriveLogLines(lines []DriveLogLine, number int, data []byte) ([]DriveLogLine, int) {
	for text := range strings.Lines(string(data)) {
		number++
		text = strings.TrimRight(text, "\r\n")
		if strings.TrimSpace(text) == "" {
			continue
		}
		lines = append(lines, parseDriveLogLine(number, text))
	}
	return lines, number
}

var stdLogPrefix = regexp.MustCompile(`^\d{4}/\d{2}/\d{2} \d{2}:\d{2}:\d{2}(?:\.\d+)? `)

func parseDriveLogLine(number int, text string) DriveLogLine {
	fields, ok := jsonLogFields(text)
	if !ok {
		fields, ok = textLogFields(text)
	}
	if !ok {
		text = stdLogPrefix.ReplaceAllString(text, "")
		fields, ok = defaultLogFields(text)
	}
	if !ok {
		return DriveLogLine{Line: number, Msg: text, Attrs: map[string]string{}}
	}
	line := DriveLogLine{Line: number, Attrs: fields}
	for _, key := range []string{"level", "severity"} {
		if value, ok := fields[key]; ok {
			line.Level = value
			delete(fields, key)
			break
		}
	}
	for _, key := range []string{"msg", "message"} {
		if value, ok := fields[key]; ok {
			line.Msg = value
			delete(fields, key)
			break
		}
	}
	return line
}

func jsonLogFields(text string) (map[string]string, bool) {
	text = strings.TrimSpace(text)
	if !strings.HasPrefix(text, "{") {
		return nil, false
	}
	decoder := json.NewDecoder(strings.NewReader(text))
	decoder.UseNumber()
	var record map[string]any
	if err := decoder.Decode(&record); err != nil {
		return nil, false
	}
	fields := make(map[string]string, len(record))
	for key, value := range record {
		switch v := value.(type) {
		case string:
			fields[key] = v
		case json.Number:
			fields[key] = v.String()
		case nil:
			fields[key] = ""
		default:
			data, err := json.Marshal(v)
			if err != nil {
				return nil, false
			}
			fields[key] = string(data)
		}
	}
	return fields, true
}

func defaultLogFields(text string) (map[string]string, bool) {
	name, rest, _ := strings.Cut(text, " ")
	var level slog.Level
	if level.UnmarshalText([]byte(name)) != nil || level.String() != name {
		return nil, false
	}
	msg, fields := rest, map[string]string{}
	for i := range rest {
		if rest[i] != ' ' {
			continue
		}
		if attrs, ok := keyValues(rest[i+1:]); ok && len(attrs) > 0 {
			msg, fields = rest[:i], attrs
			break
		}
	}
	fields["level"], fields["msg"] = name, msg
	return fields, true
}

func textLogFields(text string) (map[string]string, bool) {
	fields, ok := keyValues(text)
	if !ok {
		return nil, false
	}
	_, ok = fields["msg"]
	return fields, ok
}

func keyValues(text string) (map[string]string, bool) {
	fields := map[string]string{}
	for i := 0; i < len(text); {
		if text[i] == ' ' {
			i++
			continue
		}
		eq := strings.IndexByte(text[i:], '=')
		if eq <= 0 || strings.ContainsAny(text[i:i+eq], " \"") {
			return nil, false
		}
		key := text[i : i+eq]
		i += eq + 1
		if i < len(text) && text[i] == '"' {
			quoted, err := strconv.QuotedPrefix(text[i:])
			if err != nil {
				return nil, false
			}
			value, err := strconv.Unquote(quoted)
			if err != nil {
				return nil, false
			}
			fields[key], i = value, i+len(quoted)
			continue
		}
		end := strings.IndexByte(text[i:], ' ')
		if end < 0 {
			end = len(text) - i
		}
		fields[key], i = text[i:i+end], i+end
	}
	return fields, true
}
