package slice

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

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

// renamed says whether a store has another identity than stores name. A note names a store as it was, so a slice that
// stands at one would never see the new name. A store that does not answer says nothing here.
func renamed(ctx context.Context, log, mailboxes jetstream.JetStream, stores Stores) bool {
	logNow, logErr := storeOf(ctx, log, bus.Stream)
	mailboxesNow, mailboxesErr := storeOf(ctx, mailboxes, native.MailboxStream)
	return logErr == nil && logNow.id != stores.Log.Now.Stream || mailboxesErr == nil && mailboxesNow.id != stores.Mailboxes.Now.Stream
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
	signs  bool
	err    error
	sign   *native.FanoutSign
	found  look.Compared
	read   *reads
	second *secondRead
	began  moment
}

func (c *core) watch() {
	if c.watching {
		return
	}
	c.watching = true
	c.readAgesAgain()
	began := c.clock()
	p, at := c.front.place(c.stretch.start.Seq), c.front.m
	stood, placed, noted := c.placedMessage, c.placed, c.noted
	var wrong *native.FanoutPlace
	if c.stretch.wrong {
		wrong = &c.stretch.found
	}
	c.workers.Add(1)
	go func() {
		defer c.workers.Done()
		ctx, cancel := context.WithTimeout(c.ctx, lookTimeout)
		defer cancel()
		found := c.lookAgain(ctx, placed, stood, readMessage{Known: look.Known{LogID: p.LogID, Seq: p.LogSeq, StoredAt: p.LogAt}, m: at}, wrong)
		c.r.queue.put(func() {
			found.signs, found.began = found.signs || c.noting || c.noted != noted, began
			c.watchEnds(p, at, found)
		})
	}()
}

func (c *core) placedAt() look.Place { return placeOf(c.placed) }

func placeOf(p native.FanoutPlace) look.Place {
	return look.Place{Known: look.Known{LogID: p.LogID, Seq: p.LogSeq, StoredAt: p.LogAt}, EmptyAt: p.EmptyAt}
}

func (c *core) lookAgain(ctx context.Context, placed native.FanoutPlace, stood *route.Message, own readMessage, wrong *native.FanoutPlace) lookedAt {
	if renamed(ctx, c.d.Log, c.d.Mailboxes, c.stores) {
		return lookedAt{err: ErrStoreChanged}
	}
	stands, err := signStands(ctx, c.d.State, c.stores)
	if err != nil || stands {
		return lookedAt{signs: stands, err: err}
	}
	at, err := c.d.Look.Place(ctx, placeOf(placed))
	switch {
	case err != nil:
		return lookedAt{err: err}
	case at.Verdict == look.Uncounted:
		return lookedAt{err: ErrStoreChanged}
	case at.Verdict == look.Sign:
		return lookedAt{sign: signOfPlace(placed, at.Store, stood)}
	}
	var read *reads
	var second *secondRead
	var unread error
	found, err := c.d.Look.Compare(ctx, func(lead look.Lead) []look.Known {
		second, unread = nil, nil
		if wrong != nil && !lead.Young {
			again, err := c.readAgain(ctx, *wrong)
			second, unread = &again, err
		}
		read = c.readSoFar(ctx)
		due := read.due(lead)
		if own.m != nil && !slices.Contains(due, own.Known) {
			read.of[own.Known] = own
			due = append(due, own.Known)
		}
		return due
	})
	err = errors.Join(err, unread)
	switch {
	case err != nil:
		return lookedAt{err: err}
	case found.Verdict == look.Uncounted:
		return lookedAt{err: ErrStoreChanged}
	case found.Verdict == look.Sign:
		return lookedAt{sign: read.of[found.Known].sign()}
	}
	return lookedAt{found: found, read: read, second: second}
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
			if c.signed {
				c.ages = nil
			}
			c.signed = found.signs
			if c.signed {
				c.takeBack()
			}
			slog.WarnContext(c.ctx, "fanout: the notes of a loss sign changed", "slice", c.cfg.Slice, "stands", found.signs)
		}
		if !c.signed {
			if found.second != nil {
				c.stretchRead(*found.second)
			}
			c.led = found.found.Lead.Leadership == c.goodLead
			if !found.found.Lead.Young {
				c.led, c.goodLead, c.lookedAt = true, found.found.Lead.Leadership, found.began
				c.stretch.raise(ownStart(p, at, found.read))
			}
			p = c.stretch.place(p)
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
	if !c.signed {
		c.signed = true
		c.takeBack()
	}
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
				c.unverified = true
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
	cause, since := "", time.Now()
	switch {
	case c.stand != nil:
		cause, since = c.stand.Cause, time.Unix(0, c.stand.Since)
	case c.signed:
		cause = native.FanoutStopSignNote
	case c.holed || c.unlooked || c.retrying || len(c.short) > 0:
		cause = native.FanoutStopLossLook
	}
	if cause != c.stopCause {
		c.stopCause = cause
		if cause != "" {
			c.stoodSince = since
		}
	}
	held := c.holdsBack()
	freed := c.held && !held
	c.held = held
	if freed {
		for _, s := range c.sessions {
			c.send(s)
		}
	}
}

func (c *core) holdsBack() bool {
	return c.signed || len(c.short) > 0 || c.stand != nil || c.ending != nil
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
	known, stood := c.lastRead.Known, c.lastRead.m
	at := native.FanoutPlace{LogID: known.LogID, LogSeq: known.Seq, LogAt: known.StoredAt}
	switch h.First - 1 {
	case c.placed.LogSeq:
		at, stood = c.placed, c.placedMessage
	case c.lastRead.Seq:
	case c.stretch.start.Seq:
		start := c.stretch.start
		at, stood = native.FanoutPlace{LogID: start.LogID, LogSeq: start.Seq, LogAt: start.StoredAt}, nil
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
		found, err := c.d.Look.Place(ctx, placeOf(at))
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
	c.tellStoodStill(unread)
	c.readOn(unread.Last + 1)
}

func (c *core) readOn(next uint64) {
	c.holed = false
	c.causes()
	if c.ending == nil {
		c.readLogFrom(next)
	}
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
	placed, stood := c.placed, c.placedMessage
	c.workers.Add(1)
	go func() {
		defer c.workers.Done()
		ctx, cancel := context.WithTimeout(c.ctx, lookTimeout)
		defer cancel()
		found, err := c.d.Look.Mark(ctx, mark, placeOf(placed))
		c.r.queue.put(func() {
			switch {
			case !s.owes(turn):
			case err == nil && found.Verdict == look.Sign:
				c.noteLoss(*signOfPlace(placed, found.Store, stood))
				c.later(func() { c.lost(name, turn) })
			case err == nil && found.Verdict == look.EndedByAge:
				c.markAged(s, found.Unread)
			case err == nil && found.Verdict == look.NoLoss:
				s.behind.compared = false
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
	c.r.count.endedByAge(unread.First, unread.Last)
	onward := c.markMoved(s, b.mark, unread.Last+1)
	onward.LogID = c.logID
	goOn := func() {
		c.rewriteMark(s.name, onward, func(err error) {
			if err == nil && s.behind == b {
				c.startAgain(s)
			}
		})
	}
	if b.mark.NewSession == nil || c.servedIn(s, b.mark.Change) {
		c.ask(s, b.owedSince(), unread.Last, goOn)
		return
	}
	list, ok := s.listAt(max(c.applied, unread.Last))
	if !ok {
		goOn()
		return
	}
	gap := native.FanoutGap{Reason: native.FanoutGapBeforeFirstCopy, LastLostLogSeq: unread.Last, Since: look.NewJudge().RowLostSince(c.now())}
	o := c.ownGap(s, list, gap, route.Message{LogID: c.logID, Seq: unread.Last + 1}, nil)
	if o == nil {
		goOn()
		return
	}
	o.own, o.byID = false, true
	o.owed = &owing{of: b, left: 1, done: func(err error) {
		if err == nil {
			goOn()
		}
	}}
	b.left++
	s.open = append(s.open, o)
	c.send(s)
}

// mayStop says whether a waiting slice can write its place, which makes the place look young: only while everything
// that the place names is right, and nobody is owed a gap for its age or for another one's.
func (s *Start) mayStop(ctx context.Context, cfg Config, d Takeover) (bool, error) {
	ages, err := readAges(ctx, d.Kept, clockNow())
	if err != nil {
		return false, err
	}
	now := ages.began.wall
	if _, asks := look.Unchecked(ages.written, now); asks || now.Sub(ages.written[cfg.Slice]) > look.LookHolds {
		return false, nil
	}
	id, _ := look.ParseIdentity(s.Place.LogID)
	judge, start := d.Look(Stores{Log: Store{Ancestry: look.Ancestry{Now: id}}}), look.StartOf(s.Place)
	for _, place := range []look.Place{placeOf(s.Place), {Known: start}} {
		if at, err := judge.Place(ctx, place); err != nil || at.Verdict != look.NoLoss {
			return false, err
		}
	}
	next, err := messageAt(ctx, d, start.Seq+1)
	return err == nil && (next.Seq == 0 || now.Sub(time.Unix(0, next.StoredAt)) <= look.LookHolds), err
}

func (s *Start) await(ctx context.Context, cfg Config, d Takeover, cause string) error {
	s.tell(d, cause)
	says := s.Place.Stopped != nil && s.Place.Stopped.Cause == cause
	may := false
	if s.placed && !says {
		var err error
		if may, err = s.mayStop(ctx, cfg, d); err != nil {
			slog.WarnContext(ctx, "fanout: whether a waiting slice can say why it stands is not known", "slice", cfg.Slice, "cause", cause, "error", err)
		}
	}
	if may {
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
			s.Place.Stopped, s.written = place.Stopped, time.Now()
		default:
			slog.WarnContext(ctx, "fanout: a waiting slice cannot say why it stands", "slice", cfg.Slice, "cause", cause, "error", err)
		}
	}
	return pause(ctx, cfg.RetryEvery)
}

func (s *Start) awaitSettings(ctx context.Context, cfg Config, d Takeover) (storeInfo, error) {
	for {
		log, err := awaitStore(ctx, d.Log, bus.Stream)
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

func (s *Start) awaitLosses(ctx context.Context, cfg Config, d Takeover) (err error) {
	for {
		var lost *logLoss
		if s.Stores, err = settleLosses(ctx, cfg, d); !errors.As(err, &lost) {
			return err
		}
		if lost.sign != nil {
			lost.sign.Bucket = s.bucket
			err = noteSign(ctx, d.Kept, cfg.Slice, *lost.sign, s.Owner)
		}
		if errors.Is(err, ErrClaimLost) || errors.Is(err, state.ErrOwnerNumberLowered) {
			return err
		}
		slog.WarnContext(ctx, "fanout: the mailboxes are new and the log lost messages too, so the slice waits for the log's new identity",
			"slice", cfg.Slice, "error", err)
		if err := s.await(ctx, cfg, d, native.FanoutStopSignNote); err != nil {
			return errors.Join(ErrLossSign, err)
		}
	}
}

func (s *Start) awaitLook(ctx context.Context, cfg Config, d Takeover) error {
	judge := d.Look(s.Stores)
	for {
		if renamed(ctx, d.Log, d.Mailboxes, s.Stores) {
			return ErrStoreChanged
		}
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
	s.steps.done("place")
	if err := s.readLists(ctx, cfg, d); err != nil {
		return nil, err
	}
	s.steps.done("lists")
	if sign, err := s.lookAtRowLists(ctx, cfg, d, judge); err != nil || sign != nil {
		return sign, err
	}
	if err := s.readEarlierLists(ctx, cfg, d); err != nil {
		return nil, err
	}
	s.steps.done("earlier_lists")
	if err := s.readCopies(ctx, cfg.Slice, d); err != nil {
		return nil, err
	}
	s.steps.done("copies")
	named := s.named()
	found, sign, err := compareAtStart(ctx, judge, named)
	s.steps.done("compare")
	if err == nil && sign == nil {
		s.compared, s.logLast, s.right = named, found.Store.Last, len(s.copies)
	}
	return sign, err
}

func signOfPlace(p native.FanoutPlace, log look.Bounds, m *route.Message) *native.FanoutSign {
	known := placeOf(p).Known
	if known.Seq == 0 {
		return signAt(look.Known{LogID: p.LogID, Seq: 1, StoredAt: cmp.Or(p.EmptyAt, log.At.UnixNano())}, "")
	}
	sign := signAt(known, digestOf(known, m))
	if sign.PublicationDigest == "" && p.LookSum != "" {
		sign.LookSum, sign.LookSeq, sign.LookAt = p.LookSum, p.LookSeq, millis(p.LookAt)
	}
	return sign
}

func signAt(known look.Known, digest string) *native.FanoutSign {
	return &native.FanoutSign{Store: known.LogID, Seq: known.Seq, PublicationDigest: digest, WriteID: known.Write, StoredAt: millis(known.StoredAt)}
}

func millis(at int64) uint64 { return uint64(at / 1e6) }

func digestOf(known look.Known, m *route.Message) string {
	if m == nil || m.Seq != known.Seq {
		return ""
	}
	var msgID string
	if ids := m.Header[native.HeaderNatsMsgID]; len(ids) > 0 {
		msgID = ids[0]
	}
	publication, _ := native.SourcePublicationID(msgID, known.LogID, known.Seq)
	digest, err := native.ComputePublicationDigest(native.StatedSender(m.Data), publication, m.Subject)
	if err != nil {
		return ""
	}
	return digest.String()
}

func bucketID(ctx context.Context, d Takeover) (string, error) {
	info, err := awaitStore(ctx, d.Mailboxes, "KV_"+native.FanoutBucket)
	return info.id, err
}
