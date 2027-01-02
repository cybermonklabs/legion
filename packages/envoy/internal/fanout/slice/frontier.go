package slice

import (
	"cmp"
	"slices"

	"github.com/cybermonklabs/legion/packages/envoy/internal/fanout/copywrite"
	"github.com/cybermonklabs/legion/packages/envoy/internal/fanout/route"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

type logWork struct {
	seq  uint64
	at   int64
	open int
	m    *route.Message
}

type copyWork struct {
	floor  uint64
	seq    uint64
	logID  string
	logSeq uint64
	names  uint64
	at     int64
	row    bool
}

type frontier struct {
	p       native.FanoutPlace
	m       *route.Message
	logs    []*logWork
	copies  []*copyWork
	unknown map[*copyWork]bool
	newest  uint64
	holding bool
	mail    uint64
}

func newFrontier(p native.FanoutPlace) *frontier {
	p.EmptyAt, p.Stopped = 0, nil
	return &frontier{p: p, newest: p.MailboxSeq, mail: p.MailboxSeq, unknown: make(map[*copyWork]bool)}
}

func (f *frontier) add(seq uint64, at int64, open int) *logWork {
	w := &logWork{seq: seq, at: at, open: open}
	f.logs = append(f.logs, w)
	f.advance()
	return w
}

func (f *frontier) at(seq uint64) *logWork {
	at, stands := slices.BinarySearchFunc(f.logs, seq, func(w *logWork, seq uint64) int { return cmp.Compare(w.seq, seq) })
	if !stands {
		return nil
	}
	return f.logs[at]
}

func (f *frontier) complete(w *logWork) {
	w.open--
	f.advance()
}

func (f *frontier) advance() {
	for len(f.logs) > 0 && f.logs[0].open == 0 {
		w := f.logs[0]
		f.p.LogSeq, f.p.LogAt, f.m = w.seq, w.at, w.m
		f.logs[0] = nil
		f.logs = f.logs[1:]
	}
}

func (f *frontier) beginCopy() *copyWork {
	w := &copyWork{floor: f.known()}
	f.unknown[w] = true
	return w
}

func (f *frontier) stored(w *copyWork, seq uint64, logID string, logSeq uint64, at int64) {
	delete(f.unknown, w)
	w.seq, w.logID, w.logSeq, w.at = seq, logID, logSeq, at
	f.newest = max(f.newest, seq)
	f.copies = append(f.copies, w)
}

func (f *frontier) found(r copywrite.Result) *copyWork {
	w := f.beginCopy()
	logID := r.Header.LogID
	if r.Header.LogTime == 0 {
		logID = ""
	}
	f.stored(w, r.Answer.Seq, logID, r.Header.LogSeq, r.Header.LogTime)
	w.names = highestNamed(r)
	return w
}

func highestNamed(r copywrite.Result) uint64 {
	return max(r.Header.LogSeq, r.Gap.LogSeq, r.Gap.LastLostLogSeq)
}

func (f *frontier) known() uint64 {
	if f.holding {
		return f.mail
	}
	return f.newest
}

func (f *frontier) endHold() { f.holding, f.newest = false, max(f.newest, f.mail) }

func (f *frontier) cannotLand(w *copyWork) { delete(f.unknown, w) }

func (f *frontier) place(start uint64) native.FanoutPlace {
	p := f.p
	p.MailboxSeq = f.known()
	for w := range f.unknown {
		p.MailboxSeq = min(p.MailboxSeq, w.floor)
	}
	for _, w := range f.copies {
		if (!w.row || w.names > start) && w.seq <= p.MailboxSeq {
			p.MailboxSeq = w.seq - 1
		}
	}
	for _, w := range f.copies {
		if w.seq <= p.MailboxSeq && w.logID == p.LogID && w.logSeq > p.NamedSeq {
			p.NamedLogID, p.NamedSeq, p.NamedAt = w.logID, w.logSeq, w.at
		}
	}
	return p
}

func (f *frontier) committed(p native.FanoutPlace) {
	f.p.MailboxSeq, f.p.NamedLogID, f.p.NamedSeq, f.p.NamedAt = p.MailboxSeq, p.NamedLogID, p.NamedSeq, p.NamedAt
	f.copies = slices.DeleteFunc(f.copies, func(w *copyWork) bool { return w.seq <= p.MailboxSeq })
}
