package slice

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/logread"
	"github.com/sjawhar/envoy/internal/fanout/look"
	"github.com/sjawhar/envoy/internal/fanout/route"
	"github.com/sjawhar/envoy/internal/fanout/state"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const lookTimeout = time.Minute

// Signs reads and writes the slices' notes of a loss sign; *state.State is one.
type Signs interface {
	ReadSign(ctx context.Context, slice int) (native.FanoutSign, uint64, error)
	WriteSign(ctx context.Context, slice int, sign native.FanoutSign, owner state.Owner) (state.Answer, error)
}

func signStands(ctx context.Context, signs Signs, stores Stores) (bool, error) {
	for slice := range native.FanoutSlices {
		sign, _, err := signs.ReadSign(ctx, slice)
		switch {
		case errors.Is(err, nats.ErrKeyNotFound):
		case err != nil:
			return false, err
		case sign.Store == stores.Log.ID() || sign.Store == stores.Mailboxes.ID():
			return true, nil
		}
	}
	return false, nil
}

func olderNoted(ctx context.Context, signs Signs, sign native.FanoutSign) (bool, error) {
	for slice := range native.FanoutSlices {
		noted, _, err := signs.ReadSign(ctx, slice)
		switch {
		case errors.Is(err, nats.ErrKeyNotFound):
		case err != nil:
			return false, err
		case noted.Store == sign.Store && noted.StoredAt <= sign.StoredAt:
			return true, nil
		}
	}
	return false, nil
}

func noteSign(ctx context.Context, signs Signs, slice int, sign native.FanoutSign, owner state.Owner) error {
	if noted, err := olderNoted(ctx, signs, sign); noted || err != nil {
		return err
	}
	slog.ErrorContext(ctx, "fanout: a store shows a sign of loss, so every slice stops until an operator has looked",
		"slice", slice, "store", sign.Store, "seq", sign.Seq, "stored_at", sign.StoredAt)
	answer, err := signs.WriteSign(ctx, slice, sign, owner)
	switch {
	case err != nil:
		return err
	case answer.Outcome == state.Refused:
		return ErrClaimLost
	case answer.Outcome != state.Stored:
		return errors.New("slice: the note of a loss sign has no answer")
	}
	return nil
}

type lookedAt struct {
	signs bool
	err   error
	sign  *native.FanoutSign
	found look.Compared
	read  *reads
}

func (c *core) watch() {
	if c.watching {
		return
	}
	c.watching = true
	p, at := c.front.place(), c.front.m
	stood, placed, noted := c.placedMessage, c.placedAt(), c.noted
	c.workers.Add(1)
	go func() {
		defer c.workers.Done()
		ctx, cancel := context.WithTimeout(c.ctx, lookTimeout)
		defer cancel()
		found := c.lookAgain(ctx, placed, stood)
		c.r.queue.put(func() {
			found.signs = found.signs || c.noting || c.noted != noted
			c.watchEnds(p, at, found)
		})
	}()
}

func (c *core) placedAt() look.Place {
	return look.Place{Known: look.Known{LogID: c.logID, Seq: c.placed.LogSeq, StoredAt: c.placed.LogAt}, EmptyAt: c.placed.EmptyAt}
}

func (c *core) lookAgain(ctx context.Context, placed look.Place, stood *route.Message) lookedAt {
	stands, err := signStands(ctx, c.d.State, c.stores)
	if err != nil || stands {
		return lookedAt{signs: stands, err: err}
	}
	at, err := c.d.Look.Place(ctx, placed)
	switch {
	case err != nil:
		return lookedAt{err: err}
	case at.Verdict == look.Uncounted:
		return lookedAt{err: ErrStoreChanged}
	case at.Verdict == look.Sign:
		return lookedAt{sign: signOfPlace(placed, at.Store, stood)}
	}
	var read *reads
	found, err := c.d.Look.Compare(ctx, func(lead look.Lead) []look.Known {
		read = c.readSoFar(ctx)
		return read.due(lead)
	})
	switch {
	case err != nil:
		return lookedAt{err: err}
	case found.Verdict == look.Uncounted:
		return lookedAt{err: ErrStoreChanged}
	case found.Verdict == look.Sign:
		return lookedAt{sign: read.of[found.Known].sign()}
	}
	return lookedAt{found: found, read: read}
}

func (c *core) watchEnds(p native.FanoutPlace, at *route.Message, found lookedAt) {
	c.watching = false
	c.r.count.looks.Add(1)
	switch {
	case errors.Is(found.err, ErrStoreChanged):
		c.stop(ErrStoreChanged)
		return
	case found.err != nil:
		slog.WarnContext(c.ctx, "fanout: a slice cannot look at its place, so the place waits", "slice", c.cfg.Slice, "error", found.err)
		c.unlooked = true
	case found.sign != nil:
		c.unlooked = false
		c.noteLoss(*found.sign)
	default:
		c.unlooked = false
		if c.signed != found.signs {
			c.signed = found.signs
			slog.WarnContext(c.ctx, "fanout: the notes of a loss sign changed", "slice", c.cfg.Slice, "stands", found.signs)
		}
		if !c.signed {
			c.looked, c.lookedMessage = &p, at
			c.reads.foundRight(found.found.Lead, found.read)
			c.readToTheEnd(found.found.Store.Last)
		}
	}
	c.causes()
	c.placeDue = true
}

func (c *core) readToTheEnd(last uint64) {
	if c.readAll || c.read < last {
		return
	}
	c.readAll = true
	slog.InfoContext(c.ctx, "fanout: a slice has read to the log's end for the first time since it was taken", "slice", c.cfg.Slice, "log_seq", c.read)
}

func (c *core) noteLoss(sign native.FanoutSign) {
	c.signed = true
	c.causes()
	if !c.noting {
		c.noting = true
		sign.Bucket = c.bucket
		c.writeNote(sign)
	}
}

func (c *core) writeNote(sign native.FanoutSign) {
	owner := c.owner
	c.work(func(ctx context.Context) func() {
		err := noteSign(ctx, c.d.State, c.cfg.Slice, sign, owner)
		return func() {
			switch {
			case errors.Is(err, ErrClaimLost), errors.Is(err, state.ErrOwnerNumberLowered):
				c.verifyClaim()
				c.later(func() { c.writeNote(sign) })
			case err != nil:
				slog.WarnContext(c.ctx, "fanout: the note of a loss sign is written again", "slice", c.cfg.Slice, "error", err)
				c.later(func() { c.writeNote(sign) })
			default:
				c.noting = false
				c.noted++
			}
		}
	})
}

func (c *core) causes() {
	cause := ""
	switch {
	case c.signed:
		cause = native.FanoutStopSignNote
	case c.holed || c.unlooked || len(c.short) > 0:
		cause = native.FanoutStopLossLook
	}
	if cause != c.stopCause {
		c.stopCause = cause
		if cause != "" {
			c.stoodSince = time.Now()
		}
	}
	held := c.signed || len(c.short) > 0
	freed := c.held && !held
	c.held = held
	if freed {
		for _, s := range c.sessions {
			c.send(s)
		}
	}
}

func (c *core) hole(h *logread.Hole) {
	slog.ErrorContext(c.ctx, "fanout: the log has a hole, so the slice looks at it", "slice", c.cfg.Slice, "first", h.First, "last", h.Last)
	c.holed = true
	c.causes()
	c.judgeHole(h)
}

func (c *core) judgeHole(h *logread.Hole) {
	if len(c.arrived) > 0 || c.signed {
		c.later(func() { c.judgeHole(h) })
		return
	}
	at, stood := look.Place{Known: c.lastRead.Known}, c.lastRead.m
	switch h.First - 1 {
	case c.placed.LogSeq:
		at, stood = c.placedAt(), c.placedMessage
	case c.lastRead.Seq:
	default:
		c.later(func() { c.judgeHole(h) })
		return
	}
	c.workers.Add(1)
	go func() {
		defer c.workers.Done()
		ctx, cancel := context.WithTimeout(c.ctx, lookTimeout)
		defer cancel()
		if _, err := look.NewStreamLeader(c.d.Log, bus.Stream).Get(ctx, h.First); err == nil {
			c.r.queue.put(func() { c.readOn(h.First) })
			return
		}
		found, err := c.d.Look.Place(ctx, at)
		c.r.queue.put(func() {
			switch {
			case err == nil && found.Verdict == look.Uncounted:
				c.stop(ErrStoreChanged)
			case err == nil && found.Verdict == look.Sign:
				c.noteLoss(*signOfPlace(at, found.Store, stood))
				c.later(func() { c.judgeHole(h) })
			case err == nil && found.Verdict == look.EndedByAge:
				c.passHole(found.Unread)
			default:
				slog.WarnContext(c.ctx, "fanout: a hole of the log is not settled", "slice", c.cfg.Slice, "first", h.First, "last", h.Last, "error", err)
				c.later(func() { c.judgeHole(h) })
			}
		})
	}()
}

func (c *core) passHole(unread look.Range) {
	passed := make(map[string]StoredList)
	for name, s := range c.sessions {
		if list, ok := s.listAt(c.applied); ok {
			passed[name] = list
		}
	}
	c.tellStoodStill(unread, passed)
	c.readOn(unread.Last + 1)
}

func (c *core) readOn(next uint64) {
	c.holed = false
	c.causes()
	c.limit = 0
	c.workers.Add(1)
	go c.readLog(next, c.owner.Process)
}

// Lost says that the log no longer holds a part of what the old-log pass read for a session. The slice looks
// at the mark and at its own place. Mail that ended by its age gives the session one gap: before_first_copy
// where it is a new session's waiting mail and no copy stands yet, else stood_still. The mark goes on at the
// log's first number under a higher turn. A sign of loss is noted, and nothing is skipped.
func (r *Runner) Lost(session string, turn uint64, _ *logread.Hole) {
	r.queue.put(func() { r.core.lost(session, turn) })
}

func (c *core) lost(name string, turn uint64) {
	s := c.sessions[name]
	if !s.owes(turn) {
		return
	}
	if c.signed {
		c.later(func() { c.lost(name, turn) })
		return
	}
	mark := look.Known{LogID: s.behind.mark.LogID, Seq: s.behind.mark.LogSeq}
	placed, stood := c.placedAt(), c.placedMessage
	c.workers.Add(1)
	go func() {
		defer c.workers.Done()
		ctx, cancel := context.WithTimeout(c.ctx, lookTimeout)
		defer cancel()
		found, err := c.d.Look.Mark(ctx, mark, placed)
		c.r.queue.put(func() {
			switch {
			case !s.owes(turn):
			case err == nil && found.Verdict == look.Sign:
				c.noteLoss(*signOfPlace(placed, found.Store, stood))
				c.later(func() { c.lost(name, turn) })
			case err == nil && found.Verdict == look.EndedByAge:
				c.markAged(s, found.Unread)
			case err == nil && found.Verdict == look.NoLoss:
				c.startAgain(s)
			default:
				slog.WarnContext(c.ctx, "fanout: a session's owed mail is not judged yet", "slice", c.cfg.Slice, "session", name, "verdict", found.Verdict.String(), "error", err)
				c.later(func() { c.lost(name, turn) })
			}
		})
	}()
}

func (c *core) markAged(s *session, unread look.Range) {
	b := s.behind
	onward := b.mark
	onward.LogID, onward.LogSeq, onward.LogAt = c.logID, unread.Last+1, 0
	goOn := func() {
		c.rewriteMark(s.name, onward, func(err error) {
			if err == nil && s.behind == b {
				c.startAgain(s)
			}
		})
	}
	list, ok := s.listAt(max(c.applied, unread.Last))
	if !ok {
		goOn()
		return
	}
	reason := native.FanoutGapStoodStill
	if b.mark.NewSession != nil && !s.servedIn(b.mark.Change) {
		reason = native.FanoutGapBeforeFirstCopy
	}
	gap := native.FanoutGap{Reason: reason, LastLostLogSeq: unread.Last, Since: look.NewJudge().RowLostSince(c.now())}
	o := c.ownGap(s, list, gap, route.Message{LogID: c.logID, Seq: unread.Last + 1}, nil)
	if o == nil {
		goOn()
		return
	}
	o.own = false
	o.owed = &owing{of: b, left: 1, done: func(err error) {
		if err == nil {
			goOn()
		}
	}}
	b.left++
	s.open = append(s.open, o)
	c.send(s)
}

func (s *Start) await(ctx context.Context, cfg Config, d Takeover, cause string) error {
	if s.placed && (s.Place.Stopped == nil || s.Place.Stopped.Cause != cause) {
		place := s.Place
		place.Stopped = &native.FanoutStop{Cause: cause, Since: time.Now().UnixNano()}
		if place.Began == nil {
			place.Began = &native.FanoutBegan{LogID: place.LogID}
		}
		answer, err := d.Kept.WritePlace(ctx, cfg.Slice, place, s.Owner)
		switch {
		case errors.Is(err, state.ErrOwnerNumberLowered):
			return err
		case answer.Outcome == state.Refused:
			return ErrClaimLost
		case err == nil && answer.Outcome == state.Stored:
			s.Place.Stopped = place.Stopped
		default:
			slog.WarnContext(ctx, "fanout: a waiting slice cannot say why it stands", "slice", cfg.Slice, "cause", cause, "error", err)
		}
	}
	return pause(ctx, cfg.RetryEvery)
}

func (s *Start) awaitSettings(ctx context.Context, cfg Config, d Takeover) (storeInfo, error) {
	for {
		log, err := storeOf(ctx, d.Log, bus.Stream)
		if err != nil {
			return storeInfo{}, err
		}
		wrong := logread.CheckSettings(log.config)
		if wrong == nil {
			return log, nil
		}
		slog.ErrorContext(ctx, "fanout: the log's settings let it lose messages, so the slice waits", "slice", cfg.Slice, "error", wrong)
		if err := s.await(ctx, cfg, d, native.FanoutStopSettings); err != nil {
			return storeInfo{}, fmt.Errorf("%w: %w: %w", ErrLogSettings, wrong, err)
		}
	}
}

func (s *Start) awaitLook(ctx context.Context, cfg Config, d Takeover) error {
	judge := d.Look(s.Stores)
	for {
		cause := native.FanoutStopSignNote
		var sign *native.FanoutSign
		stands, err := signStands(ctx, d.Kept, s.Stores)
		switch {
		case err != nil:
		case stands:
			sign, err = s.lookAtCopies(ctx, cfg.Slice, d, judge)
		default:
			if sign, err = s.lookAtStart(ctx, cfg, d, judge); err == nil && sign == nil {
				return nil
			}
		}
		if sign != nil {
			sign.Bucket = s.bucket
			err = noteSign(ctx, d.Kept, cfg.Slice, *sign, s.Owner)
		}
		switch {
		case errors.Is(err, ErrStoreChanged), errors.Is(err, ErrClaimLost), errors.Is(err, state.ErrOwnerNumberLowered):
			return err
		case err != nil:
			slog.WarnContext(ctx, "fanout: a slice cannot look at its place or read its lists yet", "slice", cfg.Slice, "error", err)
			if !stands {
				cause = native.FanoutStopLossLook
			}
		}
		if ended := s.await(ctx, cfg, d, cause); ended != nil {
			return errors.Join(ErrLossSign, err, ended)
		}
		if err := s.readPlace(ctx, cfg, d); err != nil {
			return err
		}
	}
}

func (s *Start) lookAtStart(ctx context.Context, cfg Config, d Takeover, judge Look) (*native.FanoutSign, error) {
	if sign, err := s.lookAtPlace(ctx, cfg, d, judge); err != nil || sign != nil {
		return sign, err
	}
	if err := s.readLists(ctx, cfg, d); err != nil {
		return nil, err
	}
	if sign, err := s.lookAtRowLists(ctx, cfg, d, judge); err != nil || sign != nil {
		return sign, err
	}
	if err := s.readEarlierLists(ctx, cfg, d); err != nil {
		return nil, err
	}
	if err := s.readCopies(ctx, cfg.Slice, d); err != nil {
		return nil, err
	}
	named := s.named()
	found, sign, err := compareAtStart(ctx, judge, named)
	if err == nil && sign == nil {
		s.compared, s.logLast, s.right = named, found.Store.Last, len(s.copies)
	}
	return sign, err
}

func signOfPlace(at look.Place, log look.Bounds, m *route.Message) *native.FanoutSign {
	known := at.Known
	if known.Seq == 0 {
		known.Seq, known.StoredAt = 1, cmp.Or(at.EmptyAt, log.At.UnixNano())
	}
	return signAt(known, "", m)
}

func signAt(known look.Known, write string, m *route.Message) *native.FanoutSign {
	sign := &native.FanoutSign{Store: known.LogID, Seq: known.Seq, WriteID: write, StoredAt: known.StoredAt}
	if write == "" {
		sign.PublicationDigest = digestAt(known, m)
	}
	return sign
}

func digestAt(known look.Known, m *route.Message) string {
	if m != nil && m.Seq == known.Seq {
		var msgID string
		if ids := m.Header[native.HeaderNatsMsgID]; len(ids) > 0 {
			msgID = ids[0]
		}
		publication, _ := native.SourcePublicationID(msgID, known.LogID, known.Seq)
		if digest, err := native.ComputePublicationDigest(native.StatedSender(m.Data), publication, m.Subject); err == nil {
			return digest.String()
		}
	}
	position := sha256.Sum256([]byte(native.PositionPublicationID(known.LogID, known.Seq).Text))
	return hex.EncodeToString(position[:])
}

func bucketID(ctx context.Context, d Takeover) (string, error) {
	info, err := storeOf(ctx, d.Mailboxes, "KV_"+native.FanoutBucket)
	return info.id, err
}
