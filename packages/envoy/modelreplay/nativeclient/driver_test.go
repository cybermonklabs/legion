package nativeclient

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/modelreplay"
	client "github.com/sjawhar/envoy/nativeclient"
)

// The driver: one Machine for each of the model's sessions that has a context, driven with the
// Inputs each model step stands for, and the catch-up service, the host and the position bucket
// that answer its Effects at once, as the model's atomic steps assume. The model's actions map to
// machine inputs as follows.
//
//   - copyStep, rebuildStep, restartOwner, restore and restoreNotifications append mailbox messages;
//     each to a context whose client is up or waiting is a republished frame of that context's
//     mailbox, whose Nats-Last-Sequence is the model's pred. The frame waits on the wire until the
//     model's client handles it (see arrive). restore also discards the frames on the wire, as the
//     model clears every live list.
//   - handleLive hands the machine the first frame on the wire.
//   - readNext hands the machine the catch-up frame of the message the model's read handles, with
//     the read's chain predecessor and its retention gap before the first copy above accounted_seq.
//     With no such copy the read's answer carries the gap. Where that frame passes the machine's buffer
//     bound beside a live frame it buffers, the machine reads again from its position and the
//     frame comes again on that read. A read whose client still holds a replaced
//     mailbox_stream_id gets its answer naming the new identity, which the machine learns from.
//   - Where a registration marker starts the view again (the model's startAgain), at readNext or at
//     handleLive, the machine gets that marker's frame, then the answer of the tail check it sends for
//     it, and asks for its merged view from 0. The model's client handles the marker only when that
//     read reaches it.
//   - heartbeat fires the machine's heartbeat timer, connect confirms the subscription
//     (Subscribed), goOff loses the connection (Disconnected), loseFrame drops the newest frame on
//     the wire, startN is the scope change from O to N (ChangeScope, then N's Subscribed).
//   - registerN is the library's registration of N: the position record it wrote is the model's
//     client N, which the scope change starts N from. The machine sends the registration again when
//     the scope change subscribes N, at startN, and the service answers it before the subscription's
//     tail check. A re-landed registration keeps its captured triple; a replacement captures a new
//     one. So a restore between registerN and startN takes N's view down the stream_replaced path,
//     and a re-landed registration can give N another pair than its record's.
//   - tick moves the catch-up service's clock one mailbox retention on; publish, expire, the
//     absence retirement and every fan-out step but the three that append messages change only
//     what the catch-up service answers; stall and unstall change nothing the machine meets, since
//     a stalled client's frames wait on the wire.
//
// The service answers a tail request with the model's mailbox stream, the newest message of the
// mailboxes that the context's next read reads (newest) as its tail_seq and the model's clock,
// and, for a stream a restore made, that restore's restored_through; or, while the record
// in force on the context's subject is a retirement, with the challenge of a retired binding that
// names that retirement record (the challenge, the host's report and then the registration that
// acknowledges the binding, which the replay checks; the model's reregistered step is all three,
// compared after the last). A tail answer and a registration's answer both name the context's
// registration in force: its pair, the mailbox stream, tail and clock it captured, and its first
// watermark as catch-up computes it (firstWatermark). The model's watermark is an epoch alone, so
// the comparison reads no accounted_seq. The host answers each Deliver and ReportGap applied, the
// bucket holds and confirms each WritePosition.

// sessionRig is the machine of one model session and every input it has taken.
type sessionRig struct {
	id    string
	cfg   client.Config
	m     *client.Machine
	log   []client.Input
	armed map[client.Timer]time.Time
}

// wireFrame is a republished frame the model's client buffers that the machine has not met yet.
type wireFrame struct {
	seq, pred int
	item      mailboxItem
	stream    string
}

// replacedGap is a stream_replaced gap of a new identity: the identity it names and the
// restored_through it was answered under, where a restore made that identity (restored).
type replacedGap struct {
	stream   string
	through  uint64
	restored bool
}

// readAttempt is the catch-up read the machine has in flight for a context: its request id, its
// chain head, the first copy it returned, 0 while none, and whether it reads every mailbox of the
// session (merged) or the context's own.
type readAttempt struct {
	id     string
	head   uint64
	first  uint64
	merged bool
}

// registration is a registration's identity, the model's rev of the record it first landed as,
// which a restore that lands it again keeps, and the mailbox stream, tail and clock it captured.
type registration struct {
	rev, sid, tail, now int
}

type replay struct {
	sessions map[string]*sessionRig
	ids      map[string]string // model context -> context id
	byID     map[string]string // context id -> model context
	mailbox  map[string]string // model context -> mailbox subject
	clock    time.Time

	wire     map[string][]wireFrame
	attempts map[string]*readAttempt
	leaving  map[string]bool
	// connecting answers the read a context sends when it connects at the trace's start.
	connecting bool
	// serviceRetired says the catch-up service finds the context's record in force a retirement.
	serviceRetired map[string]bool
	// challenged is the binding of the challenge a context's tail check was answered with, which
	// its next registration acknowledges, after the host's report of its gap.
	challenged map[string]*native.ContextBinding
	// heard is the newest epoch of the catch-up service's clock an answer gave the context.
	heard map[string]int
	// registered is each context's registration in force, and positions its position record as the
	// bucket holds it.
	registered map[string]registration
	positions  map[string]native.NativePosition
	// The model's live list of a context is its frames on the wire, then dropped, then the frames
	// of the current stream the machine buffers less extra. staleLive counts the frames of a
	// replaced stream the machine still buffers, which a restore discarded from the model's live
	// list. The machine's buffer bound counts a read's frames beside the live ones, where the
	// model's window counts the live ones alone, so during a read the two can discard different
	// frames: dropped are frames the model's window holds that the machine discarded when a read's
	// frame passed its bound; extra are frames the machine buffers that the model's full window
	// discarded. Neither is handled before the read's tail, where the model discards its live list
	// and the machine drops every buffered frame as behind its position.
	staleLive map[string]int
	dropped   map[string][]int
	extra     map[string][]uint64
	overflows map[string]int
	// liveStream is the mailbox stream identity each frame the replay handed a context names, by
	// its sequence.
	liveStream map[string]map[uint64]string
	// restoredThrough is the restored_through of each mailbox stream a restore made, by the
	// model's mailbox sid: the restored stream's last sequence while its writers were held.
	restoredThrough map[int]uint64

	// fate is the outcome of each message for each session as the machine's deliveries and gaps
	// give it; pending are the retention gaps the model's read gave a context that the machine has
	// not shown yet in that read; retentionShown says the machine showed the read's retention gap;
	// retiredShown are the retirement records of the context_retired gaps shown in this step;
	// replacedShown is the stream_replaced gap of a new identity the machine showed a context and the
	// model's client has not taken yet (the model takes it at its read's next step): the identity
	// it names, and the restored_through the tail answer that named it gave.
	fate           map[fateKey]string
	pending        map[string][]fateKey
	retentionShown map[string]bool
	retiredShown   map[string][]uint64
	replacedShown  map[string]replacedGap

	pre, post *modelState
	// journal holds each input and effect of the step, which a disagreement's report describes.
	journal []journalEntry
}

// journalEntry is one input ("in") or effect ("out") of a step, as the machine took or returned it.
type journalEntry struct {
	dir string
	v   any
}

// requestIDs is a source of request ids for a machine of the replay: a counter as 32 hexadecimal
// characters, so a machine rebuilt from the same inputs draws the same ids.
func requestIDs() func() string {
	n := 0
	return func() string {
		n++
		return fmt.Sprintf("%032x", n)
	}
}

// changeIDs is a source of change ids for a machine of the replay, a counter as requestIDs is: the
// model holds no change id, and a machine rebuilt from the same inputs draws the same ones.
func changeIDs() func() (string, error) {
	n := 0
	return func() (string, error) {
		n++
		return fmt.Sprintf("c%031x", n), nil
	}
}

func scopeOf(c string) string {
	return "scope-" + strings.ToLower(c)
}

func newReplay(init *modelState) (*replay, error) {
	if init.action != "init" {
		return nil, fmt.Errorf("first action %q, want init", init.action)
	}
	r := &replay{
		sessions: map[string]*sessionRig{}, ids: map[string]string{}, byID: map[string]string{},
		mailbox: map[string]string{}, clock: t0, wire: map[string][]wireFrame{}, attempts: map[string]*readAttempt{},
		leaving: map[string]bool{}, serviceRetired: map[string]bool{}, challenged: map[string]*native.ContextBinding{}, heard: map[string]int{},
		registered: map[string]registration{}, positions: map[string]native.NativePosition{}, staleLive: map[string]int{},
		dropped: map[string][]int{}, extra: map[string][]uint64{}, overflows: map[string]int{}, liveStream: map[string]map[uint64]string{}, restoredThrough: map[int]uint64{},
		fate: map[fateKey]string{}, pending: map[string][]fateKey{}, retentionShown: map[string]bool{},
		retiredShown: map[string][]uint64{}, replacedShown: map[string]replacedGap{}, pre: init, post: init,
	}
	for _, c := range contexts {
		id, err := native.ContextID(sessionOf(c), scopeOf(c), false, []string{project})
		if err != nil {
			return nil, err
		}
		mailbox, err := native.SessionMailboxSubject(sessionOf(c), id)
		if err != nil {
			return nil, err
		}
		r.ids[c], r.byID[id], r.mailbox[c] = id, c, mailbox
	}
	// The profile's history before the trace: the messages its clients handled.
	for k, v := range init.fate {
		r.fate[k] = v
	}
	// A machine for each session with a context the profile starts with: registered when its
	// session started, so activated from read_seq 0. Even an all-zero cursor has its modeled
	// registration's position; a context that handled copies also keeps its source pair.
	for _, c := range contexts {
		k := init.clients[c]
		if k.st == "idle" {
			continue
		}
		if k.st != "up" || !init.initiallyRegistered(c) {
			return nil, fmt.Errorf("context %s starts %s, not up and registered", c, k.st)
		}
		s := r.sessions[sessionOf(c)]
		if s == nil {
			s = &sessionRig{id: sessionOf(c), armed: map[client.Timer]time.Time{}}
			s.cfg = client.Config{Session: s.id, BufferFrames: 1}
			r.sessions[s.id] = s
		}
		cc := client.ContextConfig{ID: r.ids[c], Scope: scopeOf(c), Projects: []string{project}, Topics: initialTopics(init.profile, c), Position: r.position(c, k)}
		cc.Position.Activated = true
		s.cfg.Contexts = append(s.cfg.Contexts, cc)
		// The profile registered the context before the trace, under the stream it starts on.
		r.registered[c] = registration{rev: k.reg, sid: k.sid, now: init.now}
		r.positions[c] = *cc.Position
	}
	for _, s := range r.sessions {
		s.cfg.NewRequestID, s.cfg.NewChangeID = requestIDs(), changeIDs()
		m, err := client.NewMachine(s.cfg)
		if err != nil {
			return nil, err
		}
		s.m = m
	}
	// Each context connects and reads what its position has not passed, which is nothing: the
	// model's client starts up, with no read in progress.
	r.connecting = true
	for _, c := range contexts {
		if s := r.sessions[sessionOf(c)]; s != nil && init.clients[c].st == "up" {
			if err := r.input(s, client.Subscribed{Now: r.clock, Context: r.ids[c]}); err != nil {
				return nil, err
			}
		}
	}
	r.connecting = false
	r.noteViews()
	return r, r.compare()
}

// input steps session s's machine with in and takes every Effect it calls for, answering each at
// once, until the machine calls for nothing more.
func (r *replay) input(s *sessionRig, in client.Input) error {
	queue := []client.Input{in}
	for len(queue) > 0 {
		in := queue[0]
		queue = queue[1:]
		s.log = append(s.log, in)
		r.journal = append(r.journal, journalEntry{"in ", in})
		var answers []client.Input
		for _, e := range s.m.Step(in) {
			r.journal = append(r.journal, journalEntry{"out", e})
			next, err := r.effect(s, e)
			if err != nil {
				return fmt.Errorf("%T of %s: %w", e, r.describe(in), err)
			}
			answers = append(answers, next...)
		}
		// A registration's answer goes before the answers of the step's other requests: the
		// model's library registers a context (registerN) before the scope change subscribes it
		// (startN), so the registration was answered before the subscription's tail check.
		slices.SortStableFunc(answers, func(a, b client.Input) int {
			_, ra := a.(client.RegistrationAnswer)
			_, rb := b.(client.RegistrationAnswer)
			switch {
			case ra && !rb:
				return -1
			case rb && !ra:
				return 1
			}
			return 0
		})
		queue = append(queue, answers...)
	}
	return nil
}

// describe is one line naming an input or effect, with its context as the model names it, a
// frame's kind, mailbox, sequence and predecessor, and a catch-up read's form and cursor.
func (r *replay) describe(v any) string {
	switch v := v.(type) {
	case client.LiveMessage:
		f, err := native.DecodeFrame(v.Header, v.Data)
		if err != nil {
			return fmt.Sprintf("LiveMessage of %s refused: %v", r.byID[v.Context], err)
		}
		return fmt.Sprintf("LiveMessage of %s: %s frame of %s's mailbox, %s %d after %d, stream %s", r.byID[v.Context],
			f.Kind, r.byMailbox(f.Subject), f.Item.Type, f.Sequence, f.LastSequence, f.MailboxStreamID)
	case client.SendCatchup:
		if q := v.Request.MailboxSeq; q != nil {
			return fmt.Sprintf("SendCatchup of %s: request %s, its own mailbox after mailbox_seq %d", r.byID[v.Context], v.Request.RequestID, *q)
		}
		if q := v.Request.ReadSeq; q != nil {
			return fmt.Sprintf("SendCatchup of %s: request %s, the merged view of %s after read_seq %d", r.byID[v.Context], v.Request.RequestID, v.Request.MailboxStreamID, *q)
		}
	case client.TailAnswer:
		switch a := v.Answer; {
		case a.Challenge != nil && a.Challenge.Challenge.Retirement != nil:
			return fmt.Sprintf("TailAnswer of %s: challenge %s, retirement record %d", r.byID[v.Context], a.Challenge.Challenge.Reason, a.Challenge.Challenge.Retirement.Seq)
		case a.Result != nil && v.RestoredThrough != nil:
			return fmt.Sprintf("TailAnswer of %s: stream %s at %d, restored_through %d", r.byID[v.Context], a.Result.MailboxStreamID, a.Result.TailSeq, *v.RestoredThrough)
		case a.Result != nil:
			return fmt.Sprintf("TailAnswer of %s: stream %s at %d", r.byID[v.Context], a.Result.MailboxStreamID, a.Result.TailSeq)
		}
	}
	text := strings.TrimPrefix(fmt.Sprintf("%T %+v", v, v), "nativeclient.")
	for id, c := range r.byID {
		text = strings.ReplaceAll(text, id, c)
	}
	if len(text) > 300 {
		text = text[:300] + "…"
	}
	return text
}

func (r *replay) byMailbox(subject string) string {
	for c, m := range r.mailbox {
		if m == subject {
			return c
		}
	}
	return subject
}

// position is the position record of context c that holds the model's client k, not activated.
func (r *replay) position(c string, k clientState) *native.NativePosition {
	pair := pairOf(k.reg)
	p := &native.NativePosition{
		MailboxStreamID: streamName(k.sid), MailboxSubject: r.mailbox[c], MailboxSeq: uint64(k.mseq),
		RegistrationSeq: pair.Seq, RegistrationStream: pair.Stream, ReadSeq: uint64(k.rseq),
		SourceSeq: uint64(k.srcSeq), AccountedSeq: uint64(k.rseq),
		AccountedAt: epochTime(k.accAt), Outcome: native.OutcomeRegistered,
	}
	if k.mseq > 0 || k.rseq > 0 || k.srcSeq > 0 {
		p.Outcome = native.OutcomeHandled
	}
	if k.srcSeq > 0 {
		p.SourceStreamID = sourceStream
	}
	return p
}

// registrationAt is c's registration in force, whose record is at position g.
func (r *replay) registrationAt(c string, g int) (registration, error) {
	rev := 0
	if g > 0 {
		rev = r.post.stream[g-1].rev
	}
	reg, ok := r.registered[c]
	if !ok || reg.rev != rev {
		return registration{}, fmt.Errorf("the registration of %s at record %d has identity %d, and the replay saw %+v captured", c, g, rev, reg)
	}
	return reg, nil
}

func (r *replay) firstWatermark(c string, g int, reg registration) (uint64, time.Time) {
	seq, at := uint64(reg.tail), epochTime(reg.now)
	for _, o := range contexts {
		p, held := r.positions[o]
		held = held && p.MailboxStreamID == streamName(reg.sid) && !p.AccountedAt.IsZero()
		if sessionOf(o) != sessionOf(c) || !(o == c && held || r.registeredBefore(o, c, g)) {
			continue
		}
		if !held {
			return 0, time.Time{}
		}
		seq = min(seq, p.AccountedSeq)
		if p.AccountedAt.Before(at) {
			at = p.AccountedAt
		}
	}
	return seq, at
}

func (r *replay) registeredBefore(o, c string, g int) bool {
	if other, ok := r.registered[o]; o != c && ok && other.rev < r.registered[c].rev {
		return true
	}
	if g > 0 && r.post.initiallyRegistered(o) {
		return true
	}
	for j := 1; j < g; j++ {
		rec := r.post.stream[j-1]
		earlier := !rec.lost
		if o == c {
			earlier = rec.rev < r.registered[c].rev
		}
		if rec.ctx == o && isContextRecord(rec) && earlier {
			return true
		}
	}
	return false
}

// newest is the sequence of the newest message in the mailboxes a read of c reads, every one of its
// session's for a merged read and else its own, or 0. A message there that c's view leaves out
// counts too.
func (r *replay) newest(c string, merged bool) uint64 {
	for a := len(r.post.items) - 1; a >= 0; a-- {
		it := r.post.items[a]
		if !it.expired && (it.ctx == c || merged && sessionOf(it.ctx) == sessionOf(c)) {
			return uint64(a + 1)
		}
	}
	return 0
}

// effect carries out one Effect and returns the inputs that answer it.
func (r *replay) effect(s *sessionRig, e client.Effect) ([]client.Input, error) {
	now := r.clock
	switch e := e.(type) {
	case client.SendTail:
		c := r.byID[e.Context]
		if r.leaving[c] {
			return nil, fmt.Errorf("stopped context %s sent a tail request", c)
		}
		ans := listenerwire.CatchupTailAnswer{RequestID: e.Request.RequestID}
		in := client.TailAnswer{Now: now, Context: e.Context}
		if r.serviceRetired[c] {
			b, err := retiredBinding(c, r.ids[c], uint64(r.pre.retirement(c)), epochTime(r.post.now))
			if err != nil {
				return nil, err
			}
			r.challenged[c] = &b
			ans.Challenge = &listenerwire.CatchupTailChallenge{ContextChallenge: native.ContextChallenge{Change: e.Request.RequestID, Challenge: b}}
		} else {
			g := r.post.registrationOf(c)
			reg, err := r.registrationAt(c, g)
			if err != nil {
				return nil, err
			}
			accountedSeq, accountedAt := r.firstWatermark(c, g, reg)
			p := r.positions[c]
			ans.Result = &listenerwire.CatchupTailResult{
				MailboxStreamID: streamName(r.post.sid), TailSeq: r.newest(c, !p.Activated), TailAt: epochTime(r.post.now),
				Registration: listenerwire.CatchupTailRegistration{
					Change:                "0f0e0d0c0b0a09080706050403020100",
					ContextRetirementPair: pairOf(g),
					Watermark:             listenerwire.CatchupHeadWatermark{MailboxStreamID: streamName(reg.sid), ContextWatermark: native.ContextWatermark{Seq: uint64(reg.tail), At: epochTime(reg.now)}},
					AccountedSeq:          accountedSeq,
					AccountedAt:           accountedAt,
				},
			}
			r.heard[c] = r.post.now
			// The answer for a mailbox identity a restore made names that restore's
			// restored_through, as the service reads it from the stream's recovery record; the
			// machine takes it on the stream_replaced path alone.
			if through, ok := r.restoredThrough[r.post.sid]; ok {
				in.RestoredThrough = &through
			}
		}
		in.Answer = ans
		return []client.Input{in}, nil
	case client.SendRegistration:
		c := r.byID[e.Context]
		g := r.post.registrationOf(c)
		if g == 0 {
			return nil, fmt.Errorf("context %s registers, and the model holds no registration record of it", c)
		}
		if b := r.challenged[c]; b != nil {
			if e.Request.Acknowledges == nil || !reflect.DeepEqual(*e.Request.Acknowledges, *b) {
				return nil, fmt.Errorf("context %s registers again acknowledging %+v, want the binding of its tail check's challenge %+v", c, e.Request.Acknowledges, *b)
			}
			if !slices.Contains(r.retiredShown[c], b.Retirement.Seq) {
				return nil, fmt.Errorf("context %s registers again before its host's report of the context_retired gap from %d", c, b.Retirement.Seq)
			}
			delete(r.challenged, c)
		}
		r.serviceRetired[c] = false
		reg, err := r.registrationAt(c, g)
		if err != nil {
			return nil, err
		}
		accountedSeq, accountedAt := r.firstWatermark(c, g, reg)
		r.heard[c] = max(r.heard[c], reg.now)
		pair := pairOf(g)
		return []client.Input{client.RegistrationAnswer{Now: now, Context: e.Context,
			RequestID: e.Request.RequestID,
			Result: &listenerwire.CatchupRegisterResult{
				Commit: native.ContextCommitAnswer{
					Change: e.Request.Change, Seq: uint64(g), RegistrationSeq: pair.Seq, RegistrationStream: pair.Stream,
					Watermark: native.ContextWatermark{Seq: uint64(reg.tail), At: epochTime(reg.now)},
				},
				MailboxStreamID: streamName(reg.sid), AccountedSeq: accountedSeq, AccountedAt: accountedAt,
			},
		}}, nil
	case client.SendCatchup:
		c := r.byID[e.Context]
		if r.leaving[c] {
			return nil, fmt.Errorf("stopped context %s sent a catch-up read", c)
		}
		head := e.Request.MailboxSeq
		if head == nil {
			head = e.Request.ReadSeq
		}
		if head == nil {
			return nil, errors.New("a catch-up read names no cursor")
		}
		merged := e.Request.ReadSeq != nil
		if !r.connecting {
			r.attempts[c] = &readAttempt{id: e.Request.RequestID, head: *head, merged: merged}
			return nil, nil
		}
		if newest := r.newest(c, merged); newest > *head {
			return nil, fmt.Errorf("context %s connects at %d, behind the newest message %d of the mailboxes it reads", c, *head, newest)
		}
		r.heard[c] = r.post.now
		return []client.Input{client.CatchupAnswer{Now: now, Context: e.Context, Answer: listenerwire.CatchupCatchupAnswer{
			RequestID: e.Request.RequestID,
			Result: &listenerwire.CatchupFramesResult{
				MailboxStreamID: streamName(r.post.sid), TailSeq: *head, TailAt: epochTime(r.post.now), LastFrameSeq: *head,
			},
		}}}, nil
	case client.Deliver:
		c := r.byID[e.Context]
		if r.leaving[c] {
			return nil, fmt.Errorf("stopped context %s gave its host a copy", c)
		}
		it, err := r.itemAt(e.Copy.MailboxSubject, e.Copy.MailboxSeq)
		if err != nil {
			return nil, fmt.Errorf("context %s delivered %w", c, err)
		}
		if it.kind != "copy" {
			return nil, fmt.Errorf("context %s delivered mailbox message %d, a %s", c, e.Copy.MailboxSeq, it.kind)
		}
		r.fate[fateKey{sessionOf(c), it.src}] = "delivered"
		return []client.Input{client.HostAnswer{Now: now, Context: e.Context, Ticket: e.Ticket, Outcome: client.HostApplied}}, nil
	case client.ReportGap:
		if c := r.byID[e.Context]; r.leaving[c] {
			return nil, fmt.Errorf("stopped context %s showed its host a gap", c)
		}
		if err := r.showGap(r.byID[e.Context], e.Gap); err != nil {
			return nil, err
		}
		return []client.Input{client.HostAnswer{Now: now, Context: e.Context, Ticket: e.Ticket, Outcome: client.HostApplied}}, nil
	case client.WritePosition:
		r.positions[r.byID[e.Context]] = e.Position
		return []client.Input{client.PositionWritten{Now: now, Context: e.Context, Write: e.Write}}, nil
	case client.Arm:
		s.armed[e.Timer] = e.At
	case client.Disarm:
		delete(s.armed, e.Timer)
	case client.SendRetirement:
		// The scope change's fourth step. The model retires O only in its move profile, which no
		// trace module runs, so the retirement stays in flight and O stays registered, as in the
		// model.
		if c := r.byID[e.Context]; !r.leaving[c] {
			return nil, fmt.Errorf("context %s retires, and the model stops it at no step", c)
		}
	case client.Count:
		if e.Reason == client.CountBufferOverflow {
			r.overflows[r.byID[e.Context]]++
		}
	case client.DropChange, client.WithheldCopies:
		// The adapter's alone: one cancels a staged change request, which the replay never stages,
		// and the other tells the host a count of withheld items, which the model holds none of. The
		// model has no step for either, so the replay answers neither.
	case client.SendRoleCatchup, client.SendReceipt, client.ReadLease:
		// The model holds no role mailbox (its README, "What it leaves out"), and no context the
		// replay configures holds a role.
		return nil, fmt.Errorf("a role effect, and the model holds no role mailbox: %+v", e)
	default:
		return nil, fmt.Errorf("an effect the model has no counterpart of: %+v", e)
	}
	return nil, nil
}

// itemAt is the model's mailbox message the machine names by its mailbox and sequence.
func (r *replay) itemAt(mailbox string, seq uint64) (mailboxItem, error) {
	if seq < 1 || seq > uint64(len(r.post.items)) {
		return mailboxItem{}, fmt.Errorf("mailbox message %d, past the model's %d", seq, len(r.post.items))
	}
	it := r.post.items[seq-1]
	if r.mailbox[it.ctx] != mailbox {
		return mailboxItem{}, fmt.Errorf("mailbox message %d of %s, which the model stores in %s's mailbox", seq, mailbox, it.ctx)
	}
	return it, nil
}

// showGap records the outcome of a gap the machine showed context c's host.
func (r *replay) showGap(c string, g client.Gap) error {
	session := sessionOf(c)
	switch {
	case g.MailboxSubject != "":
		it, err := r.itemAt(g.MailboxSubject, g.MailboxSeq)
		if err != nil {
			return fmt.Errorf("context %s showed a %s gap of %w", c, g.Kind, err)
		}
		if it.kind != g.Kind {
			return fmt.Errorf("context %s showed a %s gap of mailbox message %d, a %s", c, g.Kind, g.MailboxSeq, it.kind)
		}
		switch g.Kind {
		case native.GapKindRepositoryWithheld:
			r.markGap(session, []int{it.src}, "repository_withheld")
		case native.GapKindStreamReplaced:
			r.markGap(session, it.cover, "store_loss")
		default:
			return fmt.Errorf("context %s showed a stored %s gap, which no model message is", c, g.Kind)
		}
	case g.Kind == native.GapKindStreamReplaced:
		// The machine shows the change of identity itself, from the tail answer that names the new
		// identity, which can come a step before the model's client takes it: the model's store_loss
		// of the messages the restore lost goes with that gap (settleFate).
		through, ok := r.restoredThrough[r.post.sid]
		r.replacedShown[c] = replacedGap{stream: g.MailboxStreamID, through: through, restored: ok}
	case g.Kind == client.GapContextRetired:
		r.retiredShown[c] = append(r.retiredShown[c], g.RetirementSeq)
	case g.Kind == native.GapKindRetention:
		r.retentionShown[c] = true
		r.markGap(session, srcsOf(r.pending[c]), "retention")
		r.pending[c] = nil
	default:
		return fmt.Errorf("context %s showed a %s gap, which the model has no counterpart of", c, g.Kind)
	}
	return nil
}

func srcsOf(keys []fateKey) []int {
	var out []int
	for _, k := range keys {
		out = append(out, k.src)
	}
	return out
}

// markGap is the model's markGap: a gap of kind for each source with no outcome yet.
func (r *replay) markGap(session string, srcs []int, kind string) {
	for _, i := range srcs {
		if _, ok := r.fate[fateKey{session, i}]; !ok {
			r.fate[fateKey{session, i}] = kind
		}
	}
}

// retiredBinding is the binding of a challenge of context c, whose id is cid, read at at over a
// head whose record in force is the retirement record at seq.
func retiredBinding(c, cid string, seq uint64, at time.Time) (native.ContextBinding, error) {
	ckey, err := native.ContextCkey(sessionOf(c), cid)
	if err != nil {
		return native.ContextBinding{}, err
	}
	history, err := native.ContextHistory("notifications-1", nil)
	if err != nil {
		return native.ContextBinding{}, err
	}
	state := sha256.Sum256(fmt.Appendf(nil, "retirement %d", seq))
	return native.ContextBinding{
		Context: ckey, Generation: "generation-1", Revision: seq, State: hex.EncodeToString(state[:]), History: history,
		Reason: native.ContextChallengeRetired, Retirement: &native.ContextRetirementPair{Seq: seq, Stream: registrationStream}, At: at.UTC(),
	}, nil
}

func (r *replay) view(c string) (client.ContextView, bool) {
	s := r.sessions[sessionOf(c)]
	if s == nil {
		return client.ContextView{}, false
	}
	return s.m.View(r.ids[c])
}

// register takes each registration the step lands for the first time: what it captured, before the
// step's own mailbox messages, and, for a context no machine holds yet, the position record its
// library wrote from the answer.
func (r *replay) register() {
	for j := len(r.pre.stream); j < len(r.post.stream); j++ {
		rec := r.post.stream[j]
		if rec.kind != "register" || rec.rev != j+1 {
			continue
		}
		c, k := rec.ctx, r.post.clients[rec.ctx]
		reg := registration{rev: rec.rev, sid: r.post.sid, tail: len(r.pre.items), now: r.post.now}
		r.registered[c] = reg
		if _, held := r.view(c); !held {
			p := r.position(c, k)
			p.AccountedSeq, p.AccountedAt = r.firstWatermark(c, j+1, reg)
			r.positions[c] = *p
		}
	}
}

// step drives the machines through the model's step from the last state the replay took to post,
// and compares them with post. A disagreement names the inputs and effects of the step.
func (r *replay) step(post *modelState) error {
	r.pre, r.post = r.post, post
	r.journal = nil
	r.clock = r.clock.Add(time.Second)
	if at := epochTime(post.now); r.clock.Before(at) {
		r.clock = at
	}
	for _, c := range contexts {
		r.serviceRetired[c] = r.pre.retirement(c) > 0
		r.retiredShown[c] = nil
	}
	r.register()
	err := r.drive()
	if err == nil {
		r.noteViews()
		err = r.settleFate()
	}
	if err == nil {
		err = r.compare()
	}
	if err != nil && len(r.journal) > 0 {
		lines := make([]string, len(r.journal))
		for i, j := range r.journal {
			lines[i] = "  " + j.dir + " " + r.describe(j.v)
		}
		return fmt.Errorf("%w\nthe step's inputs and effects:\n%s", err, strings.Join(lines, "\n"))
	}
	return err
}

// drive hands the machines the inputs post's action stands for.
func (r *replay) drive() error {
	pre, post := r.pre, r.post
	switch post.action {
	case "copyStep", "rebuildStep", "restartOwner", "restoreNotifications":
		// restartOwner, fan-out's restart under a new term, appends a message only where a
		// restore stopped the owner: the stream_replaced markers of the contexts its checkpoint
		// registers. Otherwise it writes only fan-out's owner key and fences. restoreNotifications,
		// a restore of ENVOY_NOTIFICATIONS alone, appends those markers and keeps the mailbox stream.
		if post.sid != pre.sid || len(post.items) < len(pre.items) {
			return fmt.Errorf("%s replaced the mailbox stream", post.action)
		}
		return r.arriveAll(len(pre.items))
	case "restore":
		v, ok := post.pick("k")
		if !ok {
			return errors.New("restore picked no snapshot length k")
		}
		k, err := intOf(v, "pick k")
		if err != nil {
			return err
		}
		// The model's restore keeps the first k messages of the mailbox stream under its new
		// mailbox_stream_id, and its next messages, the stream_replaced markers first, reuse the
		// sequences above them: so k, the restored stream's last kept sequence, is the restore's
		// restored_through, taken from the model's restore step and never from the machine.
		r.restoredThrough[post.sid] = uint64(k)
		// The restore discards every frame of the old stream: the model clears each live list.
		for _, c := range contexts {
			r.wire[c], r.dropped[c], r.extra[c] = nil, nil, nil
			if v, ok := r.view(c); ok {
				r.staleLive[c] = len(v.Live)
			}
		}
		return r.arriveAll(k)
	case "handleLive":
		c, err := post.pickedContext()
		if err != nil {
			return err
		}
		if len(r.wire[c]) == 0 {
			return fmt.Errorf("the model's client %s handles a live frame, and no frame of it waits on the wire", c)
		}
		f := r.wire[c][0]
		r.wire[c] = r.wire[c][1:]
		return r.deliver(c, f)
	case "readNext":
		c, err := post.pickedContext()
		if err != nil {
			return err
		}
		return r.readNext(c)
	case "heartbeat":
		c, err := post.pickedContext()
		if err != nil {
			return err
		}
		s := r.sessions[sessionOf(c)]
		timer := client.Timer{Kind: client.TimerHeartbeat, Context: r.ids[c]}
		at, ok := s.armed[timer]
		if !ok {
			return fmt.Errorf("the model's client %s takes its heartbeat, and the machine has no heartbeat armed", c)
		}
		if r.clock.Before(at) {
			r.clock = at
		}
		return r.input(s, client.TimerFired{Now: r.clock, Timer: timer})
	case "connect":
		c, err := post.pickedContext()
		if err != nil {
			return err
		}
		return r.input(r.sessions[sessionOf(c)], client.Subscribed{Now: r.clock, Context: r.ids[c]})
	case "goOff":
		c, err := post.pickedContext()
		if err != nil {
			return err
		}
		r.wire[c], r.attempts[c], r.staleLive[c], r.dropped[c], r.extra[c] = nil, nil, 0, nil, nil
		r.retentionShown[c] = false
		return r.input(r.sessions[sessionOf(c)], client.Disconnected{Now: r.clock, Context: r.ids[c]})
	case "loseFrame":
		c, err := post.pickedContext()
		if err != nil {
			return err
		}
		switch {
		case len(r.wire[c]) > 0:
			r.wire[c] = r.wire[c][:len(r.wire[c])-1]
		case len(r.dropped[c]) > 0:
			r.dropped[c] = r.dropped[c][:len(r.dropped[c])-1]
		default:
			return fmt.Errorf("the model loses a live frame of %s, and no frame of it waits on the wire", c)
		}
	case "startN":
		s := r.sessions[sessionOf("N")]
		if s == nil {
			return errors.New("startN with no machine of N's session")
		}
		r.wire["O"], r.attempts["O"], r.leaving["O"] = nil, nil, true
		r.retentionShown["O"] = false
		p, held := r.positions["N"]
		if !held {
			return errors.New("startN has no position record from its registration")
		}
		if err := r.input(s, client.ChangeScope{Now: r.clock, From: r.ids["O"], To: client.ContextConfig{
			ID: r.ids["N"], Scope: scopeOf("N"), Projects: []string{project}, Topics: []string{originSubject("A"), originSubject("B")},
			Position: &p,
		}}); err != nil {
			return err
		}
		return r.input(s, client.Subscribed{Now: r.clock, Context: r.ids["N"]})
	case "stall", "unstall":
		// The stalled host takes no frame: the frames of its window wait on the wire until the
		// model's client handles them, so the machine meets nothing to wait for.
	case "publish", "commitStep", "installCopyFence", "installMailboxFence", "activate", "writerPass",
		"takeover", "retireO", "absenceRetire", "tick", "expire", "restoreFanout", "registerN", "stutter":
	default:
		return fmt.Errorf("action %q, which the replay does not map", post.action)
	}
	return nil
}

// arriveAll hands each context the frames of the mailbox messages post appended from index from.
func (r *replay) arriveAll(from int) error {
	for q := from + 1; q <= len(r.post.items); q++ {
		if err := r.arrive(r.post.items[q-1].ctx, q); err != nil {
			return err
		}
	}
	return nil
}

// arrive is the live republish of mailbox message q to its context c: the model's frame. The
// machine hands a frame it can handle to its host the moment it meets it, where the model's
// client buffers it until handleLive, and a full window of the model discards that buffered frame
// too. So the frame waits on the wire while the model's window holds it, and meets the machine
// when the model's client handles it (handleLive), discards it at a read's tail (readNext), or
// its window overflows; loseFrame drops it from the wire. At an overflow the machine meets the
// new frame first, which its buffer holds, since its predecessor is the unhandled frame, and the
// waiting frame after it, which passes the buffer's bound of one frame, the model's WINDOW.
func (r *replay) arrive(c string, q int) error {
	k := r.pre.clients[c]
	if k.st != "up" && k.st != "waiting" {
		return nil
	}
	f := wireFrame{seq: q, pred: r.post.pred(c, q), item: r.post.items[q-1], stream: streamName(r.post.sid)}
	if len(r.wire[c])+len(r.dropped[c])+len(r.machineLive(c)) < 1 {
		r.wire[c] = append(r.wire[c], f)
		return nil
	}
	waiting := r.wire[c]
	r.wire[c] = nil
	if err := r.deliver(c, f); err != nil {
		return err
	}
	for _, w := range waiting {
		if err := r.deliver(c, w); err != nil {
			return err
		}
	}
	// The model's full window discards every frame it held: whatever the machine still buffers,
	// where its buffer had room, is beyond the model's list.
	r.endStale(c)
	v, _ := r.view(c)
	r.dropped[c] = nil
	r.extra[c] = slices.Clone(v.Live[min(r.staleLive[c], len(v.Live)):])
	return nil
}

// machineLive is the frames of the model's live list of c that the machine buffers: those of the
// current stream, less extra.
func (r *replay) machineLive(c string) []uint64 {
	v, _ := r.view(c)
	var out []uint64
	for _, seq := range v.Live[min(r.staleLive[c], len(v.Live)):] {
		if !slices.Contains(r.extra[c], seq) {
			out = append(out, seq)
		}
	}
	return out
}

// deliver hands context c the republished frame f.
func (r *replay) deliver(c string, f wireFrame) error {
	mailbox := r.mailbox[f.item.ctx]
	stored, body, err := storedHeader(r.post, f.item, mailbox, f.stream, r.sessionContexts(sessionOf(c)))
	if err != nil {
		return err
	}
	h, err := republished(stored, mailbox, uint64(f.seq), uint64(f.pred), storedAt(f.item.at, uint64(f.seq)))
	if err != nil {
		return err
	}
	if r.liveStream[c] == nil {
		r.liveStream[c] = map[uint64]string{}
	}
	r.liveStream[c][uint64(f.seq)] = f.stream
	return r.input(r.sessions[sessionOf(c)], client.LiveMessage{Now: r.clock, Context: r.ids[c], Header: h, Data: body})
}

// sessionContexts are the context ids of session, which fan-out names on each copy.
func (r *replay) sessionContexts(session string) []string {
	var out []string
	for _, c := range contexts {
		if sessionOf(c) == session {
			out = append(out, r.ids[c])
		}
	}
	return out
}

// readNext is one step of the model's catch-up read of c.
func (r *replay) readNext(c string) error {
	pre, post := r.pre, r.post
	s := r.sessions[sessionOf(c)]
	k := pre.clients[c]
	a := r.attempts[c]
	if k.sid != pre.sid {
		// The model's read restarts the view under the new mailbox_stream_id. The machine
		// learns it from a tail answer, which may have come already; else the read's answer
		// names the new identity, and the machine asks the tail for it.
		if v, _ := r.view(c); v.MailboxStreamID == streamName(pre.sid) {
			return nil
		}
		if a == nil {
			return fmt.Errorf("the model's read of %s restarts under mailbox stream %d, and the machine has no read in flight", c, pre.sid)
		}
		delete(r.attempts, c)
		return r.input(s, client.CatchupAnswer{Now: r.clock, Context: r.ids[c], Answer: listenerwire.CatchupCatchupAnswer{
			RequestID: a.id,
			Result: &listenerwire.CatchupFramesResult{
				MailboxStreamID: streamName(post.sid), TailSeq: r.newest(c, a.merged), TailAt: epochTime(post.now), LastFrameSeq: a.head,
			},
		}})
	}
	if a == nil {
		return fmt.Errorf("the model's client %s reads, and the machine has no catch-up read in flight", c)
	}
	kp := post.clients[c]
	if !kp.reading {
		// The read's tail: its answer, then the frames the model's client discards, which are
		// behind the position the read reached.
		delete(r.attempts, c)
		result := &listenerwire.CatchupFramesResult{
			MailboxStreamID: streamName(post.sid), TailSeq: max(a.head, r.newest(c, a.merged)), TailAt: epochTime(post.now), LastFrameSeq: a.head,
		}
		// The gap names the message after the tail that the read captured, which can be above tail_seq.
		if k.gapFlag && a.first == 0 {
			result.Gap = &native.CatchupGap{Kind: native.GapKindRetention, FirstSeq: uint64(len(post.items)) + 1}
		}
		r.heard[c] = post.now
		if err := r.input(s, client.CatchupAnswer{Now: r.clock, Context: r.ids[c], Answer: listenerwire.CatchupCatchupAnswer{RequestID: a.id, Result: result}}); err != nil {
			return err
		}
		waiting := r.wire[c]
		r.wire[c] = nil
		for _, f := range waiting {
			if err := r.deliver(c, f); err != nil {
				return err
			}
		}
		r.dropped[c], r.extra[c] = nil, nil
		return nil
	}
	q := kp.rseq
	if q == 0 {
		// The marker that starts the view again: every item of a client's own mailbox is in its
		// view, so it is the first one there above the position.
		if q = pre.nextOwn(c, k.rseq); q == 0 || pre.items[q-1].kind != "register" {
			return fmt.Errorf("the model's read of %s starts its view again, and the next message of its own mailbox after %d is %d, no registration marker", c, k.rseq, q)
		}
	}
	if q > len(post.items) {
		return fmt.Errorf("the model's read of %s handles mailbox message %d, past the mailbox", c, q)
	}
	held := r.machineLive(c)
	overflows := r.overflows[c]
	if err := r.sendFrame(c, a, q); err != nil {
		return err
	}
	if r.overflows[c] == overflows {
		return nil
	}
	// The read's frame passed the machine's buffer bound, which counts it beside the live frames
	// the machine buffers: the machine discarded them all and asks again from its position, and
	// the service's answer to that read brings the frame again.
	for _, seq := range held {
		r.dropped[c] = append(r.dropped[c], int(seq))
	}
	r.extra[c] = nil
	b := r.attempts[c]
	if b == nil || b == a {
		return fmt.Errorf("the machine discarded the frame of mailbox message %d of its read of %s and asks for no read again", q, c)
	}
	return r.sendFrame(c, b, q)
}

// sendFrame hands context c the frame of mailbox message q of its read a.
func (r *replay) sendFrame(c string, a *readAttempt, q int) error {
	post := r.post
	if uint64(q) <= a.head {
		return fmt.Errorf("the model's read of %s handles mailbox message %d, and the machine's read is past %d", c, q, a.head)
	}
	it := post.items[q-1]
	mailbox := r.mailbox[it.ctx]
	stored, body, err := storedHeader(post, it, mailbox, streamName(post.sid), r.sessionContexts(sessionOf(c)))
	if err != nil {
		return err
	}
	view, ok := r.view(c)
	if !ok {
		return fmt.Errorf("context %s has no view for its read", c)
	}
	gap := r.pre.clients[c].gapFlag && a.first == 0 && it.kind == "copy" && uint64(q) > view.AccountedSeq
	h, err := catchupFrame(stored, mailbox, uint64(q), storedAt(it.at, uint64(q)), streamName(post.sid), a.id, a.head, gap)
	if err != nil {
		return err
	}
	a.head = uint64(q)
	if it.kind == "copy" && uint64(q) > view.AccountedSeq && a.first == 0 {
		a.first = uint64(q)
	}
	return r.input(r.sessions[sessionOf(c)], client.LiveMessage{Now: r.clock, Context: r.ids[c], Header: h, Data: body})
}

// endStale ends c's count of a replaced stream's frames once the machine holds the new identity or
// lost its connection, since it buffers none of them then.
func (r *replay) endStale(c string) {
	if v, ok := r.view(c); ok && (v.Held == streamName(r.post.sid) || !v.Subscribed) {
		r.staleLive[c] = 0
	}
}

// noteViews takes what each context's view shows after a step: a replaced stream's frames may be
// gone (endStale), and a client that took a new mailbox_stream_id dropped its live frames.
func (r *replay) noteViews() {
	for _, c := range contexts {
		r.endStale(c)
	}
	if r.post.action == "readNext" {
		c, err := r.post.pickedContext()
		if err != nil {
			return
		}
		// The model's client takes a new mailbox_stream_id by starting its view again from the new
		// stream's first copy, and drops every live frame it held: that read covers them. The
		// machine keeps the frames of the new identity it buffers until its read's tail, which
		// covers them too, so what it buffers is beyond the model's list, and the frames still on
		// the wire never reach either side live.
		if r.pre.clients[c].sid != r.post.clients[c].sid {
			r.wire[c], r.dropped[c] = nil, nil
			if v, ok := r.view(c); ok {
				r.extra[c] = slices.Clone(v.Live[min(r.staleLive[c], len(v.Live)):])
			}
		}
	}
}

// settleFate takes the model's new outcomes of the step: each must be one the machine's
// deliveries and gaps of the step give, but the retention gaps of a read, which the machine shows
// once in the read and may show at its tail.
func (r *replay) settleFate() error {
	pre, post := r.pre, r.post
	keys := sortedKeys(post.fate, nil)
	acting, _ := post.pickedContext()
	for _, key := range keys {
		kind := post.fate[key]
		if pre.fate[key] == kind || kind != "retention" {
			continue
		}
		if post.action != "readNext" || sessionOf(acting) != key.session {
			return fmt.Errorf("the model gives source %d a retention gap at %s", key.src, post.action)
		}
		if r.retentionShown[acting] {
			r.markGap(key.session, []int{key.src}, "retention")
		} else {
			r.pending[acting] = append(r.pending[acting], key)
		}
	}
	for _, c := range contexts {
		shown := r.retiredShown[c]
		again := (post.action == "heartbeat" || post.action == "connect") && c == acting && pre.retirement(c) > 0
		switch {
		case again && (len(shown) != 1 || shown[0] != uint64(pre.retirement(c))):
			return fmt.Errorf("the model registers %s again after its retirement record at %d, and the machine showed context_retired gaps from %v", c, pre.retirement(c), shown)
		case again:
			for _, key := range keys {
				if post.fate[key] == "context_retired" && pre.fate[key] != "context_retired" && key.session == sessionOf(c) {
					r.markGap(key.session, []int{key.src}, "context_retired")
				}
			}
		case len(shown) > 0:
			return fmt.Errorf("the machine showed %s a context_retired gap from %v, and the model registers it again at no step", c, shown)
		}
	}
	if post.action == "readNext" && pre.clients[acting].sid != post.clients[acting].sid {
		if err := r.takeIdentity(acting, keys); err != nil {
			return err
		}
	}
	// A retention gap the model gave is moot once the session holds the message.
	for c, keys := range r.pending {
		r.pending[c] = slices.DeleteFunc(keys, func(k fateKey) bool { _, ok := r.fate[k]; return ok })
	}
	if post.action == "readNext" {
		k := post.clients[acting]
		if p := r.pending[acting]; !k.reading && len(p) > 0 {
			return fmt.Errorf("the model's read of %s gave sources %v a retention gap, and the machine's read showed none", acting, srcsOf(p))
		}
		// Each read reports its retention gap once, and one that starts the view again is another.
		if !k.reading || k.rseq == 0 {
			r.retentionShown[acting] = false
		}
	}
	return nil
}

// takeIdentity checks the step at which the model's client of c takes a new mailbox_stream_id,
// the one step where the replay maps the model's identity change to the machine's earlier one,
// and gives the machine's fate the model's store_loss. keys are the model's fate keys after the
// step.
//
// The model's read gives store_loss to the messages the restore lost at or below its
// restored_through that the context accepts (lostFor). The stream_replaced gap the machine showed
// stands for exactly those: it must name that identity, under the same restored_through, at this
// step or at the earlier tail answer that named it, and the model may give no other message
// store_loss at this step. The frames the machine keeps buffered across the new identity, which
// the model's restarted read drops (noteViews), must be the new identity's alone: the machine
// drops every frame that names another.
func (r *replay) takeIdentity(c string, keys []fateKey) error {
	pre, post := r.pre, r.post
	k := post.clients[c]
	want := replacedGap{stream: streamName(post.sid)}
	if k.restoredThrough != noRestore {
		want.through, want.restored = uint64(k.restoredThrough), true
	}
	if shown := r.replacedShown[c]; shown != want {
		return fmt.Errorf("the model's client of %s takes the mailbox identity %+v, and the machine showed the stream_replaced gap %+v", c, want, shown)
	}
	delete(r.replacedShown, c)
	for _, key := range keys {
		if post.fate[key] != "store_loss" || pre.fate[key] == "store_loss" {
			continue
		}
		if key.session != sessionOf(c) {
			return fmt.Errorf("the model gives source %d of session %s store_loss at %s's new mailbox identity", key.src, key.session, c)
		}
		r.markGap(key.session, []int{key.src}, "store_loss")
	}
	for _, seq := range r.extra[c] {
		if got := r.liveStream[c][seq]; got != streamName(post.sid) {
			return fmt.Errorf("at %s's new mailbox identity %s the machine still buffers frame %d of %s", c, streamName(post.sid), seq, got)
		}
	}
	return nil
}

// The driver answers the adapter's own effects, which the model has no step for, with nothing and
// no error: a change attempt the machine drops and a withheld count, as a suspension or a scope
// change tells it. A trace that meets either goes on.
func TestTheDriverTakesTheAdaptersOwnEffects(t *testing.T) {
	t.Parallel()
	r := &replay{}
	for _, e := range []client.Effect{
		client.DropChange{Context: "c", Verb: listenerwire.CatchupVerbRegister, RequestID: "r"},
		client.WithheldCopies{Context: "c", Count: 1},
	} {
		if inputs, err := r.effect(nil, e); err != nil || inputs != nil {
			t.Errorf("effect %T answered %v, %v; want nothing", e, inputs, err)
		}
	}
}

// A read's tail includes retained messages in the mailboxes it reads, even excluded sibling
// markers, but not another session's messages or expired copies. Catches a stream-wide tail, an
// own-mailbox tail for a merged read, and a merged tail for an own-mailbox read.
func TestTheDriverFindsTheTailOfTheMailboxesRead(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		items  []mailboxItem
		merged bool
		want   uint64
	}{
		{name: "empty mailboxes", merged: true},
		{name: "another session alone", items: []mailboxItem{{ctx: "R", kind: "copy"}}, merged: true},
		{name: "own mailbox excludes sibling", items: []mailboxItem{
			{ctx: "N", kind: "register"}, {ctx: "O", kind: "copy"}, {ctx: "R", kind: "copy"},
		}, want: 1},
		{name: "merged read includes excluded sibling marker", items: []mailboxItem{
			{ctx: "N", kind: "register"}, {ctx: "O", kind: "rebuild_complete"}, {ctx: "R", kind: "copy"},
		}, merged: true, want: 2},
		{name: "expired newest item", items: []mailboxItem{
			{ctx: "N", kind: "register"}, {ctx: "O", kind: "copy", expired: true},
		}, merged: true, want: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := &replay{post: &modelState{items: tc.items}}
			if got := r.newest("N", tc.merged); got != tc.want {
				t.Fatalf("mailboxes' newest message = %d, want %d", got, tc.want)
			}
		})
	}
	t.Run("merged read activates before the excluded sibling tail", func(t *testing.T) {
		init := &modelState{
			action: "init", profile: "restore", sid: 1,
			stream: []record{{kind: "msg", topic: "D"}, {kind: "msg", topic: "D"}},
			items:  []mailboxItem{{ctx: "O", kind: "copy", src: 1}, {ctx: "O", kind: "copy", src: 2}},
			clients: map[string]clientState{
				"O": {st: "up", sid: 1, restoredThrough: noRestore, floor: noRestore, mseq: 2, rseq: 2, srcSeq: 2},
				"N": {st: "idle", sid: 1, restoredThrough: noRestore, floor: noRestore},
				"R": {st: "idle", sid: 1, restoredThrough: noRestore, floor: noRestore},
			},
			fate: map[fateKey]string{{sessionOf("O"), 1}: "delivered", {sessionOf("O"), 2}: "delivered"},
		}
		r, err := newReplay(init)
		if err != nil {
			t.Fatal(err)
		}
		advance := func(action string, n, o clientState, stream []record, items []mailboxItem) {
			t.Helper()
			post := *r.post
			post.action, post.stream, post.items = action, stream, items
			post.clients = map[string]clientState{"N": n, "O": o, "R": init.clients["R"]}
			post.picks = modelreplay.Record{"c": modelreplay.Variant{Tag: "Some", Value: "N"}}
			if err := r.step(&post); err != nil {
				t.Fatalf("%s: %v", action, err)
			}
		}
		n, o := init.clients["N"], init.clients["O"]
		stream := append(slices.Clone(init.stream), record{kind: "register", ctx: "N", rev: 3})
		n.reg = 3
		advance("registerN", n, o, stream, init.items)
		n.st, n.reading, o.st = "up", true, "stopped"
		advance("startN", n, o, stream, init.items)
		items := append(slices.Clone(init.items), mailboxItem{ctx: "N", kind: "register", src: 3}, mailboxItem{ctx: "O", kind: "rebuild_complete"})
		n.live = []int{3}
		advance("rebuildStep", n, o, stream, items)
		n.rseq, n.mseq = 3, 3
		advance("readNext", n, o, stream, items)
		n.rseq, n.reading, n.live = 4, false, nil
		advance("readNext", n, o, stream, items)
	})
}

func TestTheReplayUsesTheCapturedFirstWatermarkSequence(t *testing.T) {
	t.Parallel()
	init := &modelState{
		action: "init", profile: "restore", sid: 1,
		stream: []record{{kind: "msg", topic: "D"}, {kind: "msg", topic: "D"}},
		items:  []mailboxItem{{ctx: "O", kind: "copy", src: 1}, {ctx: "O", kind: "copy", src: 2}},
		clients: map[string]clientState{
			"O": {st: "up", sid: 1, restoredThrough: noRestore, floor: noRestore, mseq: 2, rseq: 2, srcSeq: 2},
			"N": {st: "idle", sid: 1, restoredThrough: noRestore, floor: noRestore},
			"R": {st: "idle", sid: 1, restoredThrough: noRestore, floor: noRestore},
		},
		fate: map[fateKey]string{{sessionOf("O"), 1}: "delivered", {sessionOf("O"), 2}: "delivered"},
	}
	r, err := newReplay(init)
	if err != nil {
		t.Fatal(err)
	}
	step := func(action string, change func(*modelState)) {
		t.Helper()
		post := *r.post
		post.clients = make(map[string]clientState, len(r.post.clients))
		for c, k := range r.post.clients {
			post.clients[c] = k
		}
		post.action = action
		change(&post)
		if err := r.step(&post); err != nil {
			t.Fatalf("%s: %v", action, err)
		}
	}
	step("registerN", func(post *modelState) {
		post.stream = append(slices.Clone(post.stream), record{kind: "register", ctx: "N", rev: 3})
		k := post.clients["N"]
		k.reg = 3
		post.clients["N"] = k
	})
	step("startN", func(post *modelState) {
		k := post.clients["O"]
		k.st = "stopped"
		post.clients["O"] = k
		k = post.clients["N"]
		k.st, k.reading = "up", true
		post.clients["N"] = k
	})
	if v, _ := r.view("N"); v.AccountedSeq != 2 {
		t.Fatalf("start wrote accounted_seq %d, want O's captured 2", v.AccountedSeq)
	}
	pickN := modelreplay.Record{"c": modelreplay.Variant{Tag: "Some", Value: "N"}}
	step("copyStep", func(post *modelState) {
		post.items = append(slices.Clone(post.items), mailboxItem{ctx: "N", kind: "register", src: 3})
		k := post.clients["N"]
		k.live = []int{3}
		post.clients["N"] = k
	})
	step("readNext", func(post *modelState) {
		k := post.clients["N"]
		k.mseq, k.rseq = 3, 3
		post.clients["N"] = k
		post.picks = pickN
	})
	step("readNext", func(post *modelState) {
		k := post.clients["N"]
		k.reading, k.live = false, nil
		post.clients["N"] = k
		post.picks = pickN
	})
	step("tick", func(post *modelState) { post.now = 1 })
	step("heartbeat", func(post *modelState) {
		k := post.clients["N"]
		k.reading, k.gapFlag = true, true
		post.clients["N"] = k
		post.picks = pickN
	})
	step("readNext", func(post *modelState) {
		k := post.clients["N"]
		k.reading, k.gapFlag, k.accAt = false, false, 1
		post.clients["N"] = k
		post.picks = pickN
	})
	if v, _ := r.view("N"); v.AccountedSeq != 3 {
		t.Fatalf("read after tick wrote accounted_seq %d, want 3", v.AccountedSeq)
	}
	before, _ := r.view("N")
	s := r.sessions[sessionOf("N")]
	timer := client.Timer{Kind: client.TimerHeartbeat, Context: r.ids["N"]}
	if at := s.armed[timer]; r.clock.Before(at) {
		r.clock = at
	}
	r.journal = nil
	if err := r.input(s, client.TimerFired{Now: r.clock, Timer: timer}); err != nil {
		t.Fatal(err)
	}
	after, _ := r.view("N")
	if !reflect.DeepEqual(before, after) {
		t.Fatalf("ordinary same-pair heartbeat changed the locally advanced position: before %+v, after %+v", before, after)
	}
	for _, j := range r.journal {
		switch j.v.(type) {
		case client.SendCatchup, client.WritePosition:
			t.Fatalf("ordinary same-pair heartbeat called for %s", r.describe(j.v))
		}
	}
	step("rebuildStep", func(post *modelState) {
		post.items = append(slices.Clone(post.items), mailboxItem{ctx: "N", kind: "register", src: 3})
		k := post.clients["N"]
		k.live = []int{4}
		post.clients["N"] = k
	})
	step("handleLive", func(post *modelState) {
		k := post.clients["N"]
		k.rseq, k.floor, k.accAt, k.reading, k.gapFlag, k.live = 0, 3, 0, true, true, nil
		post.clients["N"] = k
		post.picks = pickN
	})
	if v, _ := r.view("N"); v.AccountedSeq != 2 {
		t.Fatalf("second marker wrote accounted_seq %d, want the captured first watermark 2", v.AccountedSeq)
	}
	t.Run("relanded registration takes the pair in force at startN", func(t *testing.T) {
		t.Parallel()
		r, err := newReplay(init)
		if err != nil {
			t.Fatal(err)
		}
		advance := func(action string, change func(*modelState)) {
			t.Helper()
			post := *r.post
			post.clients = make(map[string]clientState, len(r.post.clients))
			for c, k := range r.post.clients {
				post.clients[c] = k
			}
			post.action = action
			change(&post)
			if err := r.step(&post); err != nil {
				t.Fatalf("%s: %v", action, err)
			}
		}
		advance("registerN", func(post *modelState) {
			post.stream = append(slices.Clone(post.stream), record{kind: "register", ctx: "N", rev: 3})
			k := post.clients["N"]
			k.reg = 3
			post.clients["N"] = k
		})
		advance("restoreNotifications", func(post *modelState) {
			stream := slices.Clone(post.stream)
			stream[2].lost = true
			post.stream = append(stream, record{kind: "register", ctx: "N", rev: 3})
		})
		advance("startN", func(post *modelState) {
			k := post.clients["O"]
			k.st = "stopped"
			post.clients["O"] = k
			k = post.clients["N"]
			k.st, k.reading, k.reg = "up", true, 4
			post.clients["N"] = k
		})
		if v, _ := r.view("N"); v.RegistrationSeq != 4 || v.AccountedSeq != 2 {
			t.Fatalf("startN under relanded registration gave pair %d watermark %d, want 4 and 2", v.RegistrationSeq, v.AccountedSeq)
		}
	})
	t.Run("firstWatermark recomputes over current durable positions and bounds by original capture", func(t *testing.T) {
		t.Parallel()
		reg := registration{rev: 3, sid: 1, tail: 2, now: 1}
		base := func(pos map[string]native.NativePosition) *replay {
			return &replay{
				post:       &modelState{profile: "restore", sid: 1, now: 2, stream: []record{{kind: "msg"}, {kind: "msg"}, {kind: "register", ctx: "N", rev: 3}}},
				registered: map[string]registration{"O": {rev: 0, sid: 1, now: 0}, "N": reg},
				positions:  pos,
			}
		}
		for _, tc := range []struct {
			name    string
			pos     map[string]native.NativePosition
			wantSeq uint64
			wantAt  time.Time
		}{
			{
				name:    "durable advance stays bounded by original capture",
				pos:     map[string]native.NativePosition{"O": {MailboxStreamID: "mbx-1", AccountedSeq: 5, AccountedAt: epochTime(2)}},
				wantSeq: 2, wantAt: epochTime(1),
			},
			{
				name:    "earlier durable position below original capture lowers answer",
				pos:     map[string]native.NativePosition{"O": {MailboxStreamID: "mbx-1", AccountedSeq: 1, AccountedAt: epochTime(0)}},
				wantSeq: 1, wantAt: epochTime(0),
			},
			{
				name: "own position without an earlier source record lowers answer",
				pos: map[string]native.NativePosition{
					"O": {MailboxStreamID: "mbx-1", AccountedSeq: 5, AccountedAt: epochTime(2)},
					"N": {MailboxStreamID: "mbx-1", AccountedSeq: 1, AccountedAt: epochTime(0)},
				},
				wantSeq: 1, wantAt: epochTime(0),
			},
			{
				name: "first registration needs no own position",
				pos: map[string]native.NativePosition{
					"O": {MailboxStreamID: "mbx-1", AccountedSeq: 5, AccountedAt: epochTime(2)},
				},
				wantSeq: 2, wantAt: epochTime(1),
			},
			{
				name: "first registration ignores own position of another identity",
				pos: map[string]native.NativePosition{
					"O": {MailboxStreamID: "mbx-1", AccountedSeq: 5, AccountedAt: epochTime(2)},
					"N": {MailboxStreamID: "mbx-2", AccountedSeq: 1, AccountedAt: epochTime(0)},
				},
				wantSeq: 2, wantAt: epochTime(1),
			},
			{
				name: "first registration ignores own position without time",
				pos: map[string]native.NativePosition{
					"O": {MailboxStreamID: "mbx-1", AccountedSeq: 5, AccountedAt: epochTime(2)},
					"N": {MailboxStreamID: "mbx-1", AccountedSeq: 1},
				},
				wantSeq: 2, wantAt: epochTime(1),
			},
			{
				name: "missing earlier durable position voids",
				pos:  map[string]native.NativePosition{},
			},
			{
				name: "wrong mailbox identity voids",
				pos:  map[string]native.NativePosition{"O": {MailboxStreamID: "mbx-2", AccountedSeq: 2, AccountedAt: epochTime(1)}},
			},
			{
				name: "zero accounted_at voids",
				pos:  map[string]native.NativePosition{"O": {MailboxStreamID: "mbx-1", AccountedSeq: 2}},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				seq, at := base(tc.pos).firstWatermark("N", 3, reg)
				if seq != tc.wantSeq || !at.Equal(tc.wantAt) {
					t.Fatalf("firstWatermark = (%d, %s), want (%d, %s)", seq, stamp(at), tc.wantSeq, stamp(tc.wantAt))
				}
			})
		}
		t.Run("own earlier registration survives lost source records", func(t *testing.T) {
			t.Parallel()
			reg5 := registration{rev: 5, sid: 1, tail: 4, now: 1}
			for _, tc := range []struct {
				name    string
				lost    bool
				own     *native.NativePosition
				wantSeq uint64
				wantAt  time.Time
			}{
				{
					name:    "retained source record",
					own:     &native.NativePosition{MailboxStreamID: "mbx-1", AccountedSeq: 1, AccountedAt: epochTime(0)},
					wantSeq: 1, wantAt: epochTime(0),
				},
				{
					name:    "lost source record",
					lost:    true, own: &native.NativePosition{MailboxStreamID: "mbx-1", AccountedSeq: 1, AccountedAt: epochTime(0)},
					wantSeq: 1, wantAt: epochTime(0),
				},
				{name: "missing own position voids", lost: true},
				{
					name: "wrong own identity voids", lost: true,
					own:  &native.NativePosition{MailboxStreamID: "mbx-2", AccountedSeq: 1, AccountedAt: epochTime(0)},
				},
				{
					name: "missing own time voids", lost: true,
					own:  &native.NativePosition{MailboxStreamID: "mbx-1", AccountedSeq: 1},
				},
			} {
				t.Run(tc.name, func(t *testing.T) {
					t.Parallel()
					r := &replay{
						post: &modelState{profile: "restore", sid: 1, now: 1, stream: []record{
							{kind: "msg"}, {kind: "msg"}, {kind: "register", ctx: "N", rev: 3, lost: tc.lost}, {kind: "msg"}, {kind: "register", ctx: "N", rev: 5},
						}},
						registered: map[string]registration{"O": {rev: 0, sid: 1, now: 0}, "N": reg5},
						positions: map[string]native.NativePosition{
							"O": {MailboxStreamID: "mbx-1", AccountedSeq: 4, AccountedAt: epochTime(1)},
						},
					}
					if tc.own != nil {
						r.positions["N"] = *tc.own
					}
					seq, at := r.firstWatermark("N", 5, reg5)
					if seq != tc.wantSeq || !at.Equal(tc.wantAt) {
						t.Fatalf("firstWatermark = (%d, %s), want (%d, %s)", seq, stamp(at), tc.wantSeq, stamp(tc.wantAt))
					}
				})
			}
		})
		t.Run("relanded first registration needs no own position", func(t *testing.T) {
			t.Parallel()
			r := base(map[string]native.NativePosition{
				"O": {MailboxStreamID: "mbx-1", AccountedSeq: 5, AccountedAt: epochTime(2)},
			})
			r.post.stream[2].lost = true
			r.post.stream = append(r.post.stream, record{kind: "register", ctx: "N", rev: 3})
			seq, at := r.firstWatermark("N", 4, reg)
			if seq != 2 || !at.Equal(epochTime(1)) {
				t.Fatalf("relanded firstWatermark = (%d, %s), want (2, %s)", seq, stamp(at), stamp(epochTime(1)))
			}
		})
	})
	t.Run("unchanged retry keeps own position until read completes", func(t *testing.T) {
		t.Parallel()
		r, err := newReplay(init)
		if err != nil {
			t.Fatal(err)
		}
		advance := func(action string, change func(*modelState)) {
			t.Helper()
			post := *r.post
			post.clients = make(map[string]clientState, len(r.post.clients))
			for c, k := range r.post.clients {
				post.clients[c] = k
			}
			post.action = action
			change(&post)
			if err := r.step(&post); err != nil {
				t.Fatalf("%s: %v", action, err)
			}
		}
		pickO := modelreplay.Record{"c": modelreplay.Variant{Tag: "Some", Value: "O"}}
		pickN := modelreplay.Record{"c": modelreplay.Variant{Tag: "Some", Value: "N"}}
		advance("tick", func(post *modelState) { post.now = 1 })
		advance("registerN", func(post *modelState) {
			post.stream = append(slices.Clone(post.stream), record{kind: "register", ctx: "N", rev: 3})
			k := post.clients["N"]
			k.reg, k.accAt = 3, 0
			post.clients["N"] = k
		})
		advance("heartbeat", func(post *modelState) {
			k := post.clients["O"]
			k.reading, k.gapFlag = true, true
			post.clients["O"] = k
			post.picks = pickO
		})
		advance("readNext", func(post *modelState) {
			k := post.clients["O"]
			k.reading, k.gapFlag, k.accAt = false, false, 1
			post.clients["O"] = k
			post.picks = pickO
		})
		advance("startN", func(post *modelState) {
			k := post.clients["O"]
			k.st = "stopped"
			post.clients["O"] = k
			k = post.clients["N"]
			k.st, k.reading, k.gapFlag = "up", true, true
			post.clients["N"] = k
		})
		var retryAt time.Time
		for _, j := range r.journal {
			if ans, ok := j.v.(client.RegistrationAnswer); ok && ans.Result != nil {
				retryAt = ans.Result.AccountedAt
			}
		}
		if !retryAt.Equal(epochTime(0)) {
			t.Fatalf("unchanged retry RegistrationAnswer accounted_at = %s, want %s from N's durable position", stamp(retryAt), stamp(epochTime(0)))
		}
		advance("copyStep", func(post *modelState) {
			post.items = append(slices.Clone(post.items), mailboxItem{ctx: "N", kind: "register", src: 3})
			k := post.clients["N"]
			k.live = []int{3}
			post.clients["N"] = k
		})
		advance("readNext", func(post *modelState) {
			k := post.clients["N"]
			k.mseq, k.rseq = 3, 3
			post.clients["N"] = k
			post.picks = pickN
		})
		advance("readNext", func(post *modelState) {
			k := post.clients["N"]
			k.reading, k.gapFlag, k.accAt, k.live = false, false, 1, nil
			post.clients["N"] = k
			post.picks = pickN
		})
		advance("rebuildStep", func(post *modelState) {
			post.items = append(slices.Clone(post.items), mailboxItem{ctx: "N", kind: "register", src: 3})
			k := post.clients["N"]
			k.live = []int{4}
			post.clients["N"] = k
		})
		advance("handleLive", func(post *modelState) {
			k := post.clients["N"]
			k.rseq, k.floor, k.accAt, k.reading, k.gapFlag, k.live = 0, 3, 1, true, false, nil
			post.clients["N"] = k
			post.picks = pickN
		})
		if v, _ := r.view("N"); !v.AccountedAt.Equal(epochTime(1)) || v.AccountedSeq != 2 {
			t.Fatalf("second marker wrote (%d, %s), want (2, %s)", v.AccountedSeq, stamp(v.AccountedAt), stamp(epochTime(1)))
		}
	})
}
