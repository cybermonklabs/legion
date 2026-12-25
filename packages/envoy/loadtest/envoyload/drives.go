package envoyload

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/netip"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/stallrelay"
)

// DriveHooks are the run's programs as the drives act on them and read them. The Job's runtime
// supplies hooks over its real processes; a test supplies its own. A hook a drive needs that is nil
// fails that drive: an absent hook is never evidence that a drive was made.
type DriveHooks struct {
	Build      string
	Knobs      map[string]any
	Log        func(ctx context.Context, program string) ([]byte, error)
	ProcNetTCP func(ctx context.Context) ([]byte, error)
	Publish    func(ctx context.Context, subject string, data []byte) error
	Role       DriveRole

	Interest               InterestDriveHooks
	HeldMention            func(ctx context.Context) (HeldMentionReads, error)
	RoleHolderKill         func(ctx context.Context) (RoleHolderKillReads, error)
	Handback               HandbackDriveHooks
	RoleLane               RoleLaneDriveHooks
	TwoFailedRequests      func(ctx context.Context) ([]DriveAnswer, error)
	ResendInProcess        func(ctx context.Context) ([]DriveAnswer, error)
	WebhookReplayInProcess func(ctx context.Context) ([]DriveAnswer, error)
	RoleCopies             func(ctx context.Context, eventID string) (RoleCopies, error)
}

// DriveRole is the role of the role-frame drives: its claim key, the bare name or
// <project>.<role> as contracts.RoleTopicPrefix writes it, and the subject of a session that does
// not hold it.
type DriveRole struct {
	Key                 string
	OtherSessionSubject string
}

// InterestDriveHooks are the steps of interest_registration on one session of its own.
type InterestDriveHooks struct {
	Register       func(ctx context.Context, topics, totalBytes int) (DriveAnswer, error)
	Heartbeat      func(ctx context.Context) (DriveAnswer, error)
	RemoveInterest func(ctx context.Context) (DriveAnswer, error)
	Keys           func(ctx context.Context) ([]string, error)
}

// HeldMentionReads are the reads of held_first_delivery_mention: each copy the session received
// of the held delivery, and of the stored mention, in the order it received them.
type HeldMentionReads struct {
	HeldDelivery  []DriveMessage `json:"held_delivery"`
	StoredMention []DriveMessage `json:"stored_mention"`
}

// RoleHolderKillReads is the read deliveries_to_next_holder: the event ids of the role messages
// the killed holder owed, and each copy the next holder received.
type RoleHolderKillReads struct {
	Owed     []string       `json:"owed"`
	Received []DriveMessage `json:"received"`
}

// HandbackDriveHooks are the steps of takeover_stalled_handback. The drive puts its proxy between
// the hold's client and NATS, stalls it and reads the client's kernel send queue; these steps act on
// the programs.
type HandbackDriveHooks struct {
	NATSURL  string
	Hold     func(ctx context.Context, proxy HandbackProxy) error
	HandBack func(ctx context.Context) error
	TakeOver func(ctx context.Context) error
	Reads    func(ctx context.Context) (HandbackReads, error)
}

// HandbackReads are the durable's deliveries of the held message, the standby's among them, and
// each -NAK of it after its consumer was created.
type HandbackReads struct {
	Deliveries []DriveMessage `json:"deliveries"`
	NAKs       []DriveMessage `json:"naks"`
}

// RoleLaneDriveHooks are the steps of role_lane_refused_revoked, none of which restarts the
// listener: a grant reload that refuses the role lane's subscription, the lane's revocation, and
// the grant restored.
type RoleLaneDriveHooks struct {
	Refuse  func(ctx context.Context) error
	Revoke  func(ctx context.Context) error
	Restore func(ctx context.Context) error
}

// RoleCopies are where a role frame went: each copy the session that does not hold the role
// received, and each the holder received from the role's kept lane.
type RoleCopies struct {
	Session  []DriveMessage `json:"session"`
	KeptLane []DriveMessage `json:"kept_lane"`
}

// DriveAnswer is one answer a drive reads: an HTTP route's, or a NATS request's.
type DriveAnswer struct {
	Request    string    `json:"request"`
	Subject    string    `json:"subject,omitempty"`
	Status     int       `json:"status,omitempty"`
	RetryAfter string    `json:"retry_after,omitempty"`
	Code       string    `json:"code,omitempty"`
	Error      string    `json:"error,omitempty"`
	Unanswered bool      `json:"unanswered,omitempty"`
	At         time.Time `json:"at"`
}

// DriveMessage is one copy of a message where a drive read it arrive.
type DriveMessage struct {
	EventID  string    `json:"event_id"`
	Receiver string    `json:"receiver"`
	Path     string    `json:"path,omitempty"`
	At       time.Time `json:"at"`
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

// Each loop can begin one more round as its bound ends: moveLeader a pause, a cluster read and a
// step-down past the drive bound; a settle loop one pause past the settle bound; the standby's
// take-over one fetch past the drive bound; two_failed_requests a pause and a connect past its
// connect deadline.
var (
	leaderOverrun  = FixedWait(driveLeaderPoll + 2*driveRequestWait)
	settleOverrun  = FixedWait(drivePoll)
	standbyOverrun = FixedWait(driveStandbyWait)
	connectOverrun = FixedWait(drivePoll + driveRequestWait)
)

var driveSteps = map[string]driveStep{
	"interest_registration": {(*driveRun).interestRegistration, []EventWait{SettleWait}},
	"held_first_delivery_mention": {(*driveRun).heldFirstDeliveryMention, []EventWait{
		FixedWait(driveHeldMentionHold), SettleWait, settleOverrun, SettleWait,
	}},
	"role_holder_kill": {(*driveRun).roleHolderKill, []EventWait{SettleWait, settleOverrun, SettleWait}},
	"takeover_stalled_handback": {(*driveRun).takeoverStalledHandback, []EventWait{
		FixedWait(driveHoldFetchWait), SettleWait, FixedWait((handbackQueueReads - 1) * handbackQueueInterval), DriveWait, standbyOverrun,
	}},
	"role_lane_refused_revoked": {(*driveRun).roleLaneRefusedRevoked, []EventWait{
		authLockWait, SettleWait, authLockWait, SettleWait, authLockWait, SettleWait,
	}},
	"two_failed_requests": {(*driveRun).twoFailedRequests, []EventWait{
		authLockWait, FixedWait(driveConnectWait), connectOverrun, FixedWait(driveRequestWait),
	}},
	"resend_in_process": {(*driveRun).resendInProcess, []EventWait{
		DriveWait, leaderOverrun, FixedWait(driveInProcessPause), FixedWait(driveFreezeHold), DriveWait, SettleWait,
	}},
	"webhook_replay_in_process": {(*driveRun).webhookReplayInProcess, []EventWait{
		FixedWait(driveRegistryWait), DriveWait, leaderOverrun, DriveWait, leaderOverrun,
		FixedWait(driveInProcessPause), FixedWait(driveFreezeHold), DriveWait, SettleWait,
	}},
	"undecodable_role_envelope":  {(*driveRun).undecodableRoleEnvelope, []EventWait{SettleWait, SettleWait, settleOverrun}},
	"unreadable_role_frame_kept": {(*driveRun).unreadableRoleFrameKept, []EventWait{SettleWait}},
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
}

func (d *driveRun) read(name string, value any) {
	d.record.Fields[name] = value
	d.reads = append(d.reads, DriveRead{Name: name, At: d.e.now(), Value: value})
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
	record.Fields["build"] = hooks.Build
	d.hooks = hooks
	step, ok := driveSteps[event.Name]
	if !ok {
		return record, fmt.Errorf("drive: %q is no drive event of the catalogue", event.Name)
	}
	return record, step.run(d, ctx)
}

const driveLogPoll = time.Second

func (d *driveRun) logStart(ctx context.Context) (int, error) {
	program := driveLogRules[d.event.Name].program
	if d.hooks.Log == nil {
		return 0, fmt.Errorf("%s: the run supplies no reader of the %s log", d.event.Name, program)
	}
	data, err := d.hooks.Log(ctx, program)
	if err != nil {
		return 0, fmt.Errorf("%s: read the %s log: %w", d.event.Name, program, err)
	}
	return len(data), nil
}

func (d *driveRun) awaitLog(ctx context.Context, from int, done func(DriveLogMatch) bool) (DriveLogMatch, error) {
	program := driveLogRules[d.event.Name].program
	deadline := d.e.now().Add(d.e.bound())
	var logged driveLogLines
	for {
		data, err := d.hooks.Log(ctx, program)
		if err != nil {
			return DriveLogMatch{}, fmt.Errorf("%s: read the %s log: %w", d.event.Name, program, err)
		}
		if len(data) < from {
			return DriveLogMatch{}, fmt.Errorf("%s: the %s log holds %d bytes, fewer than the %d it held as the drive began", d.event.Name, program, len(data), from)
		}
		match, err := judgeDriveLog(d.event.Name, logged.read(data[from:]))
		if err != nil {
			return match, err
		}
		left := deadline.Sub(d.e.now())
		if done(match) || left <= 0 {
			return match, nil
		}
		if err := d.e.sleep(ctx, min(driveLogPoll, left)); err != nil {
			return match, err
		}
	}
}

type driveLogLines struct {
	lines  []DriveLogLine
	parsed int
	number int
}

func (p *driveLogLines) read(log []byte) []DriveLogLine {
	gained := log[p.parsed:]
	complete := bytes.LastIndexByte(gained, '\n') + 1
	p.lines, p.number = appendDriveLogLines(p.lines, p.number, gained[:complete])
	p.parsed += complete
	lines, _ := appendDriveLogLines(p.lines[:len(p.lines):len(p.lines)], p.number, gained[complete:])
	return lines
}

func (d *driveRun) logged(ctx context.Context, from int) (DriveLogMatch, error) {
	match, err := d.awaitLog(ctx, from, func(m DriveLogMatch) bool { return m.Shown })
	if err != nil {
		return match, err
	}
	d.read("log", match)
	return match, nil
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
	if h.Register == nil || h.Heartbeat == nil || h.RemoveInterest == nil || h.Keys == nil {
		return errors.New("interest_registration: the run supplies no registration, heartbeat, interest removal or interest-key read")
	}
	from, err := d.logStart(ctx)
	if err != nil {
		return err
	}
	for _, step := range []struct {
		read         string
		act          func(context.Context) (DriveAnswer, error)
		awaitsReaper bool
	}{
		{read: "interest_keys_after_register", act: func(ctx context.Context) (DriveAnswer, error) { return h.Register(ctx, topics, totalBytes) }},
		{read: "interest_keys_after_heartbeat", act: h.Heartbeat},
		{read: "interest_keys_after_deregister", act: h.RemoveInterest, awaitsReaper: true},
	} {
		answer, err := step.act(ctx)
		if err != nil {
			return fmt.Errorf("interest_registration before %s: %w", step.read, err)
		}
		d.e.evidence(d.record, "answer", answer)
		if step.awaitsReaper {
			if _, err := d.logged(ctx, from); err != nil {
				return err
			}
		}
		keys, err := h.Keys(ctx)
		if err != nil {
			return fmt.Errorf("interest_registration: read the interest keys for %s: %w", step.read, err)
		}
		d.read(step.read, nonNilSlice(keys))
	}
	return nil
}

func (d *driveRun) heldFirstDeliveryMention(ctx context.Context) error {
	if d.hooks.HeldMention == nil {
		return errors.New("held_first_delivery_mention: the run supplies no held delivery")
	}
	from, err := d.logStart(ctx)
	if err != nil {
		return err
	}
	reads, err := d.hooks.HeldMention(ctx)
	if err != nil {
		return fmt.Errorf("held_first_delivery_mention: %w", err)
	}
	d.read("held_delivery", nonNilSlice(reads.HeldDelivery))
	d.read("stored_mention", nonNilSlice(reads.StoredMention))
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
	reads, err := d.hooks.RoleHolderKill(ctx)
	if err != nil {
		return fmt.Errorf("role_holder_kill: %w", err)
	}
	d.read("deliveries_to_next_holder", RoleHolderKillReads{Owed: nonNilSlice(reads.Owed), Received: nonNilSlice(reads.Received)})
	_, err = d.logged(ctx, from)
	return err
}

const (
	handbackQueueReads    = 5
	handbackQueueInterval = 200 * time.Millisecond
)

func (d *driveRun) takeoverStalledHandback(ctx context.Context) (err error) {
	h := d.hooks.Handback
	if h.NATSURL == "" || h.Hold == nil || h.HandBack == nil || h.TakeOver == nil || h.Reads == nil {
		return errors.New("takeover_stalled_handback: the run supplies no NATS URL, hold, hand-back, take-over or durable read")
	}
	kind := "stalling"
	if value, ok := d.hooks.Knobs["handback_proxy"]; ok {
		name, _ := value.(string)
		if name != "stalling" && name != "reading" {
			return fmt.Errorf("takeover_stalled_handback: knob handback_proxy %v is not stalling or reading", value)
		}
		kind = name
	}
	d.record.Fields["handback_proxy"] = kind
	proxy, err := startHandbackProxy(kind, h.NATSURL)
	if err != nil {
		return fmt.Errorf("takeover_stalled_handback: start the %s proxy: %w", kind, err)
	}
	defer func() { err = errors.Join(err, proxy.Close()) }()
	if err := h.Hold(ctx, proxy); err != nil {
		return fmt.Errorf("takeover_stalled_handback: take the hold through the %s proxy: %w", kind, err)
	}
	proxy.Stall()
	if err := h.HandBack(ctx); err != nil {
		return fmt.Errorf("takeover_stalled_handback: write the hand-back: %w", err)
	}
	parked, cancel := context.WithTimeout(ctx, d.e.bound())
	err = proxy.AwaitParked(parked)
	cancel()
	if err != nil {
		return fmt.Errorf("takeover_stalled_handback: %w", err)
	}
	clients := proxy.Clients()
	if len(clients) == 0 {
		return fmt.Errorf("takeover_stalled_handback: the %s proxy relays no connection of the hold's client", kind)
	}
	least := uint64(math.MaxUint64)
	sample := func() error {
		data, err := d.procNetTCP(ctx)
		if err != nil {
			return fmt.Errorf("takeover_stalled_handback: read /proc/net/tcp: %w", err)
		}
		entries, err := ParseProcNetTCP(data)
		if err != nil {
			return fmt.Errorf("takeover_stalled_handback: %w", err)
		}
		var queued uint64
		for _, client := range clients {
			addr, err := clientAddrPort(client)
			if err != nil {
				return fmt.Errorf("takeover_stalled_handback: %w", err)
			}
			n, found := clientSendQueueBytes(entries, addr)
			if !found {
				return fmt.Errorf("takeover_stalled_handback: /proc/net/tcp holds no socket of the hold's client %s", client)
			}
			queued += n
		}
		d.reads = append(d.reads, DriveRead{Name: "client_send_queue", At: d.e.now(), Value: queued})
		least = min(least, queued)
		return nil
	}
	for i := range handbackQueueReads {
		if i > 0 {
			if err := d.e.sleep(ctx, handbackQueueInterval); err != nil {
				return err
			}
		}
		if err := sample(); err != nil {
			return err
		}
	}
	taken, err := proxy.ReadByProxy()
	if err != nil {
		return fmt.Errorf("takeover_stalled_handback: %w", err)
	}
	d.e.evidence(d.record, "handback_proxy", map[string]any{"proxy": kind, "clients": clients, "bytes_read_after_stall": len(taken)})
	if err := h.TakeOver(ctx); err != nil {
		return fmt.Errorf("takeover_stalled_handback: force the take-over: %w", err)
	}
	if err := sample(); err != nil {
		return err
	}
	held := least > 0
	d.record.Fields["client_send_queue"] = least
	d.record.Fields["bytes_held_in_client_send_queue"] = held
	reads, err := h.Reads(ctx)
	if err != nil {
		return fmt.Errorf("takeover_stalled_handback: read the durable's events: %w", err)
	}
	d.read("deliveries", nonNilSlice(reads.Deliveries))
	d.read("naks", nonNilSlice(reads.NAKs))
	if !held {
		return fmt.Errorf("takeover_stalled_handback: the hand-back's bytes left the client's send queue behind the %s proxy (its least tx_queue was 0): the take-over was not made behind a stalled hand-back", kind)
	}
	return nil
}

func (d *driveRun) procNetTCP(ctx context.Context) ([]byte, error) {
	if d.hooks.ProcNetTCP != nil {
		return d.hooks.ProcNetTCP(ctx)
	}
	return os.ReadFile("/proc/net/tcp")
}

func (d *driveRun) roleLaneRefusedRevoked(ctx context.Context) error {
	h := d.hooks.RoleLane
	if h.Refuse == nil || h.Revoke == nil || h.Restore == nil {
		return errors.New("role_lane_refused_revoked: the run supplies no refusal, revocation or restore of the role lane's grant")
	}
	from, err := d.logStart(ctx)
	if err != nil {
		return err
	}
	probes := func(m DriveLogMatch) int { return len(m.Lines["self_health_probe"]) }
	back := d.e.away(roleLaneRevoked)
	if err := h.Refuse(ctx); err != nil {
		return fmt.Errorf("role_lane_refused_revoked: refuse the role lane: %w", err)
	}
	refused, err := d.awaitLog(ctx, from, func(m DriveLogMatch) bool { return probes(m) >= 2 })
	if err != nil {
		return err
	}
	if err := h.Revoke(ctx); err != nil {
		return fmt.Errorf("role_lane_refused_revoked: revoke the role lane: %w", err)
	}
	if _, err := d.awaitLog(ctx, from, func(m DriveLogMatch) bool { return probes(m) > probes(refused) }); err != nil {
		return err
	}
	if err := h.Restore(ctx); err != nil {
		return fmt.Errorf("role_lane_refused_revoked: restore the role lane's grant: %w", err)
	}
	match, err := d.awaitLog(ctx, from, func(m DriveLogMatch) bool { return m.Shown })
	if err != nil {
		return err
	}
	back()
	d.read("self_health_probe", nonNilSlice(match.Lines["self_health_probe"]))
	d.read("rebind", nonNilSlice(match.Lines["rebind"]))
	d.read("log", match)
	return nil
}

func (d *driveRun) twoFailedRequests(ctx context.Context) error {
	if d.hooks.TwoFailedRequests == nil {
		return errors.New("two_failed_requests: the run supplies no two failing requests")
	}
	answers, err := d.hooks.TwoFailedRequests(ctx)
	if err != nil {
		return fmt.Errorf("two_failed_requests: %w", err)
	}
	d.read("answers", nonNilSlice(answers))
	return nil
}

func (d *driveRun) resendInProcess(ctx context.Context) error {
	return d.answeredInProcess(ctx, d.hooks.ResendInProcess)
}

func (d *driveRun) webhookReplayInProcess(ctx context.Context) error {
	return d.answeredInProcess(ctx, d.hooks.WebhookReplayInProcess)
}

func (d *driveRun) answeredInProcess(ctx context.Context, requests func(context.Context) ([]DriveAnswer, error)) error {
	if requests == nil {
		return fmt.Errorf("%s: the run supplies no requests", d.event.Name)
	}
	from, err := d.logStart(ctx)
	if err != nil {
		return err
	}
	answers, err := requests(ctx)
	if err != nil {
		return fmt.Errorf("%s: %w", d.event.Name, err)
	}
	d.read("answers", nonNilSlice(answers))
	match, err := d.logged(ctx, from)
	if err != nil {
		return err
	}
	d.read("in_process_lines", nonNilSlice(match.Lines["in_process_lines"]))
	return nil
}

func (d *driveRun) undecodableRoleEnvelope(ctx context.Context) error {
	role := d.hooks.Role
	if d.hooks.Publish == nil || d.hooks.RoleCopies == nil || role.Key == "" || role.OtherSessionSubject == "" {
		return errors.New("undecodable_role_envelope: the run supplies no publisher, copy read, role or session that does not hold it")
	}
	eventID := d.e.now().UnixNano()
	frame, err := undecodableRoleFrame(role.Key, eventID)
	if err != nil {
		return err
	}
	from, err := d.logStart(ctx)
	if err != nil {
		return err
	}
	if err := d.hooks.Publish(ctx, role.OtherSessionSubject, frame); err != nil {
		return fmt.Errorf("undecodable_role_envelope: publish the frame on %s: %w", role.OtherSessionSubject, err)
	}
	d.e.evidence(d.record, "publish", map[string]any{"subject": role.OtherSessionSubject, "event_id": eventID, "bytes": len(frame)})
	if _, err := d.logged(ctx, from); err != nil {
		return err
	}
	copies, err := d.hooks.RoleCopies(ctx, strconv.FormatInt(eventID, 10))
	if err != nil {
		return fmt.Errorf("undecodable_role_envelope: read the frame's copies: %w", err)
	}
	d.read("session_copies", nonNilSlice(copies.Session))
	d.read("kept_lane_copy", nonNilSlice(copies.KeptLane))
	return nil
}

func undecodableRoleFrame(role string, eventID int64) ([]byte, error) {
	return json.Marshal(map[string]any{
		"topic":      contracts.RoleTopicPrefix + role,
		"event_id":   eventID,
		"dedupe_key": "envoyload-drive-" + strconv.FormatInt(eventID, 10),
		"source":     "envoyload",
		"payload":    map[string]string{"drive": "undecodable_role_envelope"},
	})
}

func (d *driveRun) unreadableRoleFrameKept(ctx context.Context) error {
	role := d.hooks.Role
	if d.hooks.Publish == nil || role.Key == "" {
		return errors.New("unreadable_role_frame_kept: the run supplies no publisher or role")
	}
	eventID := "envoyload-drive-" + strconv.FormatInt(d.e.now().UnixNano(), 10)
	frame, err := unreadableRoleFrame(eventID)
	if err != nil {
		return err
	}
	from, err := d.logStart(ctx)
	if err != nil {
		return err
	}
	subject := bus.KeptRoleSubject(role.Key)
	if err := d.hooks.Publish(ctx, subject, frame); err != nil {
		return fmt.Errorf("unreadable_role_frame_kept: publish the frame on %s: %w", subject, err)
	}
	d.e.evidence(d.record, "publish", map[string]any{"subject": subject, "event_id": eventID, "bytes": len(frame)})
	match, err := d.logged(ctx, from)
	if err != nil {
		return err
	}
	d.read("kept_lane_error_line", nonNilSlice(match.Lines["kept_lane_error_line"]))
	return nil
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

// ReadClientSendQueueBytes reads, from procNetTCP (/proc/net/tcp), the kernel send queue
// (tx_queue) of the socket whose local address is localAddr, such as 127.0.0.1:43210: the bytes its
// process wrote that its peer has not acknowledged. It takes an established socket before another
// of the same address in another state, and reports false when no socket has that address.
func ReadClientSendQueueBytes(procNetTCP []byte, localAddr string) (uint64, bool, error) {
	addr, err := clientAddrPort(localAddr)
	if err != nil {
		return 0, false, err
	}
	entries, err := ParseProcNetTCP(procNetTCP)
	if err != nil {
		return 0, false, err
	}
	queued, found := clientSendQueueBytes(entries, addr)
	return queued, found, nil
}

func clientAddrPort(localAddr string) (netip.AddrPort, error) {
	addr, err := netip.ParseAddrPort(localAddr)
	if err != nil {
		return netip.AddrPort{}, fmt.Errorf("the client's address %q: %w", localAddr, err)
	}
	return netip.AddrPortFrom(addr.Addr().Unmap(), addr.Port()), nil
}

func clientSendQueueBytes(entries []ProcNetTCPEntry, addr netip.AddrPort) (uint64, bool) {
	var match *ProcNetTCPEntry
	for i := range entries {
		if entries[i].Local != addr {
			continue
		}
		if match == nil || entries[i].State == TCPEstablished && match.State != TCPEstablished {
			match = &entries[i]
		}
	}
	if match == nil {
		return 0, false
	}
	return match.TxQueue, true
}

// HandbackProxy is the proxy the hold's client of takeover_stalled_handback reaches NATS through:
// knob handback_proxy's stalling proxy (internal/stallrelay), which stops reading the client's
// socket, so the hand-back stays in the client's own kernel send queue; or its reading proxy, the
// drive's negative control, which reads the bytes and holds them, so the queue drains.
type HandbackProxy interface {
	URL() string
	Stall()
	AwaitParked(ctx context.Context) error
	Clients() []string
	ReadByProxy() ([]byte, error)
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

func (p stallingProxy) Clients() []string {
	var clients []string
	for _, stalled := range p.Stalled() {
		clients = append(clients, stalled.Client.String())
	}
	return clients
}

func (p stallingProxy) ReadByProxy() ([]byte, error) { return p.ReadByRelay() }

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
	ended          bool
	held           []byte
	took           chan struct{}
	tookOnce       sync.Once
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
		c := &readingConn{client: client, server: server, took: make(chan struct{})}
		p.mu.Lock()
		p.conns = append(p.conns, c)
		p.mu.Unlock()
		go p.toServer(c)
		go func() { _, _ = io.Copy(client, server) }()
	}
}

func (p *readingProxy) toServer(c *readingConn) {
	defer func() {
		p.mu.Lock()
		c.ended = true
		p.mu.Unlock()
	}()
	buffer := make([]byte, 32<<10)
	for {
		n, err := c.client.Read(buffer)
		if n > 0 {
			p.mu.Lock()
			stalled := c.stalled
			if stalled {
				c.held = append(c.held, buffer[:n]...)
			}
			p.mu.Unlock()
			if stalled {
				c.tookOnce.Do(func() { close(c.took) })
			} else if _, err := c.server.Write(buffer[:n]); err != nil {
				return
			}
		}
		if err != nil {
			return
		}
	}
}

// Stall stalls each connection whose client's side has not ended: a connection that ended before
// the stall never takes a byte after it, so AwaitParked would wait its whole bound on it.
func (p *readingProxy) Stall() {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, c := range p.conns {
		if !c.ended {
			c.stalled = true
		}
	}
}

func (p *readingProxy) stalledConns() []*readingConn {
	p.mu.Lock()
	defer p.mu.Unlock()
	var stalled []*readingConn
	for _, c := range p.conns {
		if c.stalled {
			stalled = append(stalled, c)
		}
	}
	return stalled
}

func (p *readingProxy) AwaitParked(ctx context.Context) error {
	for _, c := range p.stalledConns() {
		select {
		case <-c.took:
		case <-ctx.Done():
			return fmt.Errorf("the reading proxy read nothing of client %s after its stall: %w", c.client.RemoteAddr(), context.Cause(ctx))
		}
	}
	return nil
}

func (p *readingProxy) Clients() []string {
	var clients []string
	for _, c := range p.stalledConns() {
		clients = append(clients, c.client.RemoteAddr().String())
	}
	return clients
}

func (p *readingProxy) ReadByProxy() ([]byte, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	var held []byte
	for _, c := range p.conns {
		held = append(held, c.held...)
	}
	return held, nil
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

// DriveLogLine is one line of a program's log as ParseDriveLog reads it: a record of log/slog's
// JSON handler (the listener's), a record of its text handler (Dispatch's), or a line of the
// standard log package (the webhook routes' `<source> publish ...`), whose msg is the text after
// its date and time. Any other line is its msg whole.
type DriveLogLine struct {
	Line  int               `json:"line"`
	Level string            `json:"level"`
	Msg   string            `json:"msg"`
	Attrs map[string]string `json:"attrs"`
	Cut   map[string]int    `json:"cut,omitempty"`
}

// DriveLogMatch is what ParseDriveLog read of a program's log for one drive.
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
	judge   func(m *DriveLogMatch, lines []DriveLogLine)
}

const (
	reaperChunksAttr       = "chunks_collected"
	heldMentionLine        = "dispatch: a comment mention's send waits behind an earlier event of its owner"
	takeoverCopyLine       = "listener takeover copy pass copied the previous holder's role messages to the role's kept lane"
	probeFailedLine        = "self-health probe failed"
	roleLaneInactive       = "role lane subscription inactive"
	recoveredLine          = "self-health recovered"
	publishInProcess       = "publish in process"
	exceptionInProcessLine = "listener exception publish in process"
	exceptionFailedLine    = "listener exception publish failed"
	sessionRelayCopyLine   = "listener session relay copied a role message to the role's kept lane"
	keptUndecodableLine    = "listener kept role message cannot be decoded"
	keptErrorLimit         = 256
)

var webhookSources = []string{"github", "slack", "ghostwispr"}

var driveLogRules = map[string]driveLogRule{
	"interest_registration": {"listener", func(m *DriveLogMatch, lines []DriveLogLine) {
		collected := false
		for _, l := range lines {
			value, ok := l.Attrs[reaperChunksAttr]
			switch {
			case !ok:
			case l.Attrs["error"] != "":
				m.refuse(l, "a pass of a chunked store failed: "+l.Msg)
			default:
				m.add(reaperChunksAttr, l)
				if n, err := strconv.Atoi(value); err == nil && n > 0 {
					collected = true
				}
			}
		}
		if !collected {
			m.miss("no pass of the reaper logs chunks_collected above 0")
		}
	}},
	"held_first_delivery_mention": {"dispatch", func(m *DriveLogMatch, lines []DriveLogLine) {
		waited := false
		for _, l := range lines {
			if l.Msg != heldMentionLine {
				continue
			}
			m.add("held_send", l)
			if heldFor, ok := logDuration(l.Attrs["held_for"]); ok && heldFor >= time.Minute {
				waited = true
			}
		}
		if !waited {
			m.miss(fmt.Sprintf("no WARN %q names a wait (held_for) of a minute or more", heldMentionLine))
		}
	}},
	"role_holder_kill": {"listener", func(m *DriveLogMatch, lines []DriveLogLine) {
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
	"role_lane_refused_revoked": {"listener", func(m *DriveLogMatch, lines []DriveLogLine) {
		last := -1
		for i, l := range lines {
			if l.Msg == probeFailedLine && strings.Contains(l.Attrs["error"], roleLaneInactive) {
				m.add("self_health_probe", l)
				last = i
			}
		}
		if last >= 0 {
			for _, l := range lines[last+1:] {
				if l.Msg == recoveredLine {
					m.add("rebind", l)
				}
			}
		}
		if n := len(m.Lines["self_health_probe"]); n < 2 {
			m.miss(fmt.Sprintf("%d WARN %q lines name %q, want one at each probe period while the lane is refused: two at least", n, probeFailedLine, roleLaneInactive))
		}
		if len(m.Lines["rebind"]) == 0 {
			m.miss(fmt.Sprintf("no INFO %q after the last probe failure that names the role lane", recoveredLine))
		}
	}},
	"resend_in_process": {"listener", func(m *DriveLogMatch, lines []DriveLogLine) {
		for _, l := range lines {
			if strings.Contains(l.Msg, publishInProcess) {
				m.add("in_process_lines", l)
			}
		}
	}},
	"webhook_replay_in_process": {"listener", func(m *DriveLogMatch, lines []DriveLogLine) {
		source, exception := false, false
		for _, l := range lines {
			switch {
			case l.Msg == exceptionInProcessLine:
				m.add("in_process_lines", l)
				exception = true
			case l.Msg == exceptionFailedLine:
				m.refuse(l, "a delivery exception's publish logged as failed")
			default:
				switch webhookPublishResult(l.Msg) {
				case "in process":
					m.add("in_process_lines", l)
					source = true
				case "failed":
					m.refuse(l, "a webhook delivery's publish logged as failed")
				}
			}
		}
		if !source {
			m.miss("no `<source> publish in process` line of a webhook delivery")
		}
		if !exception {
			m.miss(fmt.Sprintf("no WARN %q", exceptionInProcessLine))
		}
	}},
	"undecodable_role_envelope": {"listener", func(m *DriveLogMatch, lines []DriveLogLine) {
		for _, l := range lines {
			if strings.HasPrefix(l.Msg, sessionRelayCopyLine) {
				m.add("kept_lane_copy_line", l)
			}
		}
		if len(m.Lines["kept_lane_copy_line"]) == 0 {
			m.miss(fmt.Sprintf("no INFO %q", sessionRelayCopyLine))
		}
	}},
	"unreadable_role_frame_kept": {"listener", func(m *DriveLogMatch, lines []DriveLogLine) {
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

// ParseDriveLog reads logBytes, what the drive's program logged while the drive ran, and answers
// the lines of the drive's pass read, the lines it forbids and whether the log shows it. A drive
// whose reads are no log lines is an error.
func ParseDriveLog(driveName string, logBytes []byte) (DriveLogMatch, error) {
	return judgeDriveLog(driveName, parseDriveLogLines(logBytes))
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
		return DriveLogLine{Line: number, Msg: stdLogPrefix.ReplaceAllString(text, ""), Attrs: map[string]string{}}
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

func textLogFields(text string) (map[string]string, bool) {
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
	if _, ok := fields["msg"]; !ok {
		return nil, false
	}
	return fields, true
}
