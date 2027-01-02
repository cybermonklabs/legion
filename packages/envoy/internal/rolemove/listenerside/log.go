package listenerside

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/rolemove"
	"github.com/sjawhar/envoy/internal/rolemove/atleader"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const (
	readChunk   = 1024
	readCompare = 3
)

var errWentBack = errors.New("messages that were read have left the log, so the next reading starts anew")

var mailSubjects = []string{
	bus.KeptTopicPrefix, bus.TakeoverSubjectPrefix, contracts.AgentTopicPrefix,
	native.DispatchAgentPrefix, native.GithubMergeStatePrefix, native.BrokerWakePrefix, native.NoticePrefix,
}

type mark struct {
	seq    uint64
	cursor bus.KeptRoleCursor
	unread bool
}

type logRead struct {
	from      leader
	group     contracts.CutoffGroup
	nameOf    func(m *mail) string
	first     uint64
	last      uint64
	lastAt    time.Time
	missing   []uint64
	subjects  map[string][]uint64
	cutoffs   map[string]rolemove.CutoffValue
	marks     map[string][]mark
	begun     map[uint64][]string
	notices   map[string]uint64
	mail      []*mail
	unnamed   []rolemove.Gap
	takeovers bool
}

func newLogRead(from leader, group contracts.CutoffGroup, nameOf func(m *mail) string) *logRead {
	return &logRead{
		from: from, group: group, nameOf: nameOf, takeovers: true,
		subjects: map[string][]uint64{}, cutoffs: map[string]rolemove.CutoffValue{}, marks: map[string][]mark{},
		begun: map[uint64][]string{}, notices: map[string]uint64{},
	}
}

type passedOver struct {
	counts map[string]uint64
	among  []uint64
}

const numbersShown = 20

func (p passedOver) numbers() string {
	shown := fmt.Sprintf("it gives none of the messages %d", p.among[:min(numbersShown, len(p.among))])
	if more := len(p.among) - numbersShown; more > 0 {
		shown += fmt.Sprintf(" and of %d more, up to %d", more, slices.Max(p.among))
	}
	return shown
}

func (l *logRead) catchUp(ctx context.Context, after []rolemove.OwnCutoff) (passedOver, error) {
	var patience atleader.Patience
	for compared := 0; ; {
		state, err := l.from.state(ctx)
		if err != nil {
			return passedOver{}, err
		}
		if state.Messages == 0 {
			state.First = state.Last + 1
		}
		l.expire(state.First)
		if state.Last >= l.last {
			if err := l.readThrough(ctx, state.First, state.Last); err != nil {
				return passedOver{}, err
			}
			l.lastAt = state.LastAt
		}
		if state.Last < l.last || !l.holds(after) {
			if err := l.readMissing(ctx); err != nil {
				return passedOver{}, err
			}
			if err := patience.Pause(ctx); err != nil {
				return passedOver{}, fmt.Errorf("the leader of %s shows nothing of a write that it confirmed before: %w", l.from.stream, err)
			}
			continue
		}
		mine := state.Last + 1 - state.First - uint64(len(l.missing))
		switch compared++; {
		case mine == state.Messages:
			return passedOver{}, nil
		case mine > state.Messages:
			*l = *newLogRead(l.from, l.group, l.nameOf)
			return passedOver{}, errWentBack
		case compared == readCompare:
			return l.passes(ctx)
		}
		if err := l.readMissing(ctx); err != nil {
			return passedOver{}, err
		}
	}
}

func (l *logRead) holds(after []rolemove.OwnCutoff) bool {
	return !slices.ContainsFunc(after, func(own rolemove.OwnCutoff) bool {
		return own.Store.Kind == rolemove.StoreLog && l.cutoffs[contracts.KeptCutoffSubject(l.group, uint64(own.Store.Number))].Revision < own.Revision
	})
}

func (l *logRead) expire(first uint64) {
	if first <= l.first {
		return
	}
	l.first, l.last = first, max(l.last, first-1)
	l.missing = slices.DeleteFunc(l.missing, func(seq uint64) bool { return seq < first })
	for subject, held := range l.subjects {
		l.subjects[subject] = slices.DeleteFunc(held, func(seq uint64) bool { return seq < first })
	}
	l.mail = slices.DeleteFunc(l.mail, func(m *mail) bool { return m.seq < first })
	l.unnamed = slices.DeleteFunc(l.unnamed, func(g rolemove.Gap) bool { return g.Last < first })
	maps.DeleteFunc(l.cutoffs, func(_ string, value rolemove.CutoffValue) bool { return value.Revision < first })
	maps.DeleteFunc(l.marks, func(_ string, held []mark) bool { return held[len(held)-1].seq < first })
	maps.DeleteFunc(l.begun, func(seq uint64, _ []string) bool { return seq < first })
	maps.DeleteFunc(l.notices, func(_ string, seq uint64) bool { return seq < first })
}

func (l *logRead) readBack(ctx context.Context, to uint64) error {
	for to = max(to, 1); to < l.first; {
		end := to
		if l.first-to > readChunk {
			end = l.first - readChunk
		}
		numbers := make([]uint64, 0, l.first-end)
		for seq := l.first - 1; seq >= end; seq-- {
			numbers = append(numbers, seq)
		}
		before := len(l.mail)
		missing, err := l.read(ctx, numbers)
		if err != nil {
			return fmt.Errorf("the log is read back to %d of %d: %w", l.first, to, err)
		}
		if end > to {
			for _, m := range l.mail[before:] {
				m.text = nil
			}
		}
		l.missing, l.first = append(l.missing, missing...), end
	}
	return nil
}

func (l *logRead) readThrough(ctx context.Context, first, to uint64) error {
	if err := l.readBack(ctx, first); err != nil {
		return err
	}
	for from := l.last + 1; from <= to; from = l.last + 1 {
		end := min(to, from+readChunk-1)
		numbers := make([]uint64, 0, end-from+1)
		for seq := from; seq <= end; seq++ {
			numbers = append(numbers, seq)
		}
		before := len(l.mail)
		missing, err := l.read(ctx, numbers)
		if err != nil {
			return fmt.Errorf("the log is read up to %d of %d: %w", l.last, to, err)
		}
		if end < to {
			for _, m := range l.mail[before:] {
				m.text = nil
			}
		}
		l.missing, l.last = append(l.missing, missing...), end
	}
	return nil
}

func (l *logRead) readMissing(ctx context.Context) error {
	missing, err := l.read(ctx, l.missing)
	if err == nil {
		l.missing = missing
	}
	return err
}

func (l *logRead) read(ctx context.Context, numbers []uint64) (missing []uint64, err error) {
	got := make([]found, len(numbers))
	reads, ctx := errgroup.WithContext(ctx)
	reads.SetLimit(atOnce)
	for i, seq := range numbers {
		reads.Go(func() (err error) {
			if got[i], err = l.from.at(ctx, seq); noMessage(err) {
				return nil
			}
			return err
		})
	}
	if err := reads.Wait(); err != nil {
		return nil, err
	}
	for i, seq := range numbers {
		if got[i].seq == 0 {
			missing = append(missing, seq)
			continue
		}
		l.take(got[i])
	}
	return missing, nil
}

func (l *logRead) take(f found) {
	l.takeNotice(f)
	if !slices.ContainsFunc(mailSubjects, func(prefix string) bool { return strings.HasPrefix(f.subject, prefix) }) {
		return
	}
	l.subjects[f.subject] = append(l.subjects[f.subject], f.seq)
	switch {
	case strings.HasPrefix(f.subject, bus.TakeoverSubjectPrefix):
		l.takeovers = true
	case f.subject == l.cutoffSubject(f.subject):
		l.takeCutoff(f)
	case isMark(f.subject):
		l.takeMark(f)
	default:
		m, gap := readMail(f)
		if gap != nil {
			l.unnamed = append(l.unnamed, *gap)
		}
		if m != nil {
			if m.move == 0 {
				m.name = l.nameOf(m)
			}
			l.mail = append(l.mail, m)
		}
	}
}

func (l *logRead) cutoffSubject(subject string) string {
	for number := range logStores() {
		if own := contracts.KeptCutoffSubject(l.group, uint64(number)); own == subject {
			return own
		}
	}
	return ""
}

func cutoffValue(f found) rolemove.CutoffValue {
	said := contracts.ReadCutoff(f.data)
	return rolemove.CutoffValue{Number: said.Number, Revision: f.seq, At: f.at, Foreign: !said.Ours}
}

func (l *logRead) takeCutoff(f found) {
	if l.cutoffs[f.subject].Revision < f.seq {
		l.cutoffs[f.subject] = cutoffValue(f)
	}
}

func (l *logRead) takeMark(f found) {
	m := mark{seq: f.seq}
	m.unread = json.Unmarshal(f.data, &m.cursor) != nil
	l.beginsEnd(m.cursor.Claiming, m.cursor.Notice)
	for _, gap := range m.cursor.Gaps {
		l.beginsEnd(gap.Unconfirmed, gap.Notice)
	}
	held := l.marks[f.subject]
	at, _ := slices.BinarySearchFunc(held, m.seq, func(h mark, seq uint64) int { return int(int64(h.seq) - int64(seq)) })
	held = slices.Insert(held, at, m)
	cutoff := l.cutoffs[contracts.KeptCutoffSubject(l.group, uint64(numberOf(roleOfMark(f.subject))))].Revision
	kept := held[:0]
	for i, h := range held {
		if i == len(held)-1 || h.seq < cutoff && cutoff < held[i+1].seq {
			kept = append(kept, h)
		}
	}
	l.marks[f.subject] = kept
}

func (l *logRead) markBefore(subject string, cutoff uint64) mark {
	for _, m := range slices.Backward(l.marks[subject]) {
		if cutoff == 0 || m.seq < cutoff {
			return m
		}
	}
	return mark{}
}

func (l *logRead) passes(ctx context.Context) (passedOver, error) {
	over := passedOver{counts: map[string]uint64{}}
	for _, prefix := range mailSubjects {
		counts, err := l.from.subjects(ctx, prefix+">")
		if err != nil {
			return over, err
		}
		maps.Copy(over.counts, counts)
	}
	state, err := l.from.withDeleted(ctx)
	if err != nil {
		return over, err
	}
	l.expire(state.First)
	if err := l.readThrough(ctx, state.First, state.Last); err != nil {
		return over, err
	}
	for subject, count := range over.counts {
		held := uint64(len(l.subjects[subject]))
		if held >= count {
			delete(over.counts, subject)
			continue
		}
		over.counts[subject] = count - held
	}
	gone := map[uint64]bool{}
	for _, seq := range state.Deleted {
		gone[seq] = true
	}
	for _, seq := range l.missing {
		if !gone[seq] {
			over.among = append(over.among, seq)
		}
	}
	slices.Sort(over.among)
	return over, nil
}
