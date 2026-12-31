package fanouttest

import (
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"slices"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/listenerwire/native"
)

// FillConfig is what a filling puts into the stores before the replica starts.
type FillConfig struct {
	// Seed draws everything that the staged day does not fix: the same seed and window give the same
	// copies, rows, order and replaced rows.
	Seed uint64 `json:"seed"`
	// Rows is how many rows the bucket holds, one for each session of the load and the rest for sessions
	// that get no mail in the run.
	Rows int `json:"rows"`
	// Blocks is about how many blocks of BlockBytes the copies fill.
	Blocks     int   `json:"blocks"`
	BlockBytes int64 `json:"block_bytes"`
	// Newest is how many of each stream's newest bytes stay in the machines' memory.
	Newest int64 `json:"newest"`
	// Between is the size of the body of each copy that is not the last of a session of the load, or 0 for
	// sizes drawn from the staged day's, as those of the last copies are.
	Between int `json:"between,omitempty"`
	// Rest is how long nothing is written or read before the files are dropped from the machines' file caches.
	// A server drops its own copy of a block ten seconds after its last use, and the block's list of subjects
	// after two minutes. Until then a write that expects its subject's newest copy reads no block.
	Rest time.Duration `json:"rest"`
}

// DefaultFill is a filling of the size that production's stores have after some days.
var DefaultFill = FillConfig{Seed: 8633, Rows: 170_440, Blocks: 1_700, BlockBytes: 8 << 20, Newest: 64 << 20, Rest: 130 * time.Second}

// rowCopies is how many copies a row can name: its newest and the ones before it.
const rowCopies = native.FanoutStepsMax + 1

// DayCopies is how many copies each session of the staged day got, by its place in the replay's header,
// and the size of each copy's body. The direct mail that a session gets after its own end is not among them, so
// that a filling is the same whether or not the day names the session for it.
type DayCopies struct {
	Of    []int
	Sizes []int32
}

// ReadDayCopies reads the whole staged day.
func ReadDayCopies(replay io.Reader) (DayCopies, error) {
	var day DayCopies
	var sessions []string
	ends := ownEnds{}
	_, _, err := ReadReplay(replay, func(r ReplayRecord) error {
		switch {
		case r.Header != nil:
			sessions = r.Header.Sessions
			day.Of = make([]int, len(sessions))
		case r.List != nil:
			ends.take(*r.List)
		case r.Message != nil:
			to := r.Message.To
			if place, _ := ends.addresseeIn(r.Message, sessions); place >= 0 {
				to = slices.Delete(to, place, place+1)
			}
			for _, session := range to {
				day.Of[session]++
				day.Sizes = append(day.Sizes, int32(r.Message.DataBytes))
			}
		}
		return nil
	})
	return day, err
}

// FillPlace is the part of the mailboxes in which the newest filled copy of a session lies.
type FillPlace string

const (
	// Anywhere is for a session that gets no mail in the run.
	Anywhere FillPlace = "anywhere"
	// OldLead is the oldest part, for the sessions whose first copy of the run comes before the window and
	// is one to a quiet session.
	OldLead FillPlace = "old, first quiet before the window"
	// OldWindow is the part behind it, for those whose first copy comes in the window and is one to a quiet
	// session. Each has a block of its own where the filling has enough.
	OldWindow FillPlace = "old, first quiet in the window"
	// Recent is the newest part, which stays in memory, for those that had mail just before their first copy.
	Recent FillPlace = "recent"
)

// FillSession is one session of a filling.
type FillSession struct {
	Name string
	// Of is the session's place in the replay's header, or -1 for one that the load does not have.
	Of     int
	Place  FillPlace
	Copies int
}

// FillCopy is one filled copy: whose, and the size of its body.
type FillCopy struct {
	Session, Bytes int32
	// Last is the newest filled copy of a session whose first copy of the run finds it.
	Last bool
}

// Filling is what a filling writes, in its order. The mailboxes start empty, so the copy at i gets the
// number i+1.
type Filling struct {
	Config   FillConfig
	Sessions []FillSession
	Copies   []FillCopy
	// Rows is the order in which the sessions' rows are written, and Replaced that of the half of them that
	// is written again.
	Rows, Replaced []int32
	// PerBlock is how many sessions of OldWindow lie within one block's bytes.
	PerBlock int

	parts []fillPart
}

// fillPart is a part of the mailboxes up to its last number, behind the part before it.
type fillPart struct {
	place FillPlace
	last  uint64
}

func (w *Window) places() []FillPlace {
	places := make([]FillPlace, len(w.Sessions))
	for i := range places {
		places[i] = Anywhere
	}
	for _, r := range w.Records {
		if r.Message == nil {
			continue
		}
		for i, session := range r.Message.To {
			switch {
			case places[session] != Anywhere:
			case !r.Rested[i]:
				places[session] = Recent
			case r.Message.Time.Before(w.From):
				places[session] = OldLead
			default:
				places[session] = OldWindow
			}
		}
	}
	return places
}

// filledHeader is the header of a filled copy. It names the log's number 1, which is a list, so that no
// message of the run counts as one that the filled copy covers.
func filledHeader(mailboxID, logID string, before, list uint64, at int64) (nats.Header, error) {
	lines, err := native.CopyHeader{MailboxID: mailboxID, MailboxBefore: before, LogID: logID, LogSeq: 1, ListSeq: list, MessageID: filledMessageID,
		Kind: native.SessionMailCopyKindMessage, LogTime: at, Change: 1}.Encode()
	return nats.Header(lines), err
}

var filledMessageID = FixtureContext("a filled copy")

// recordBytes is what a stream's file takes for a message beside its subject, header lines and body.
const recordBytes = 22 + 4 + 8

func storedBytes(msg *nats.Msg) int64 {
	header := len("NATS/1.0\r\n") + len("\r\n")
	for name, values := range msg.Header {
		for _, value := range values {
			header += len(name) + len(": ") + len(value) + len("\r\n")
		}
	}
	return int64(recordBytes + len(msg.Subject) + header + len(msg.Data))
}

// apartBy is the least distance between the starts of two copies that never share a block: a little more
// than a block.
func apartBy(blockBytes int64) int64 { return blockBytes + blockBytes/64 }

// filler lays the copies from the newest to the oldest, so that each copy of a session is older than its
// last. ready holds the session of each copy that can come next.
type filler struct {
	f     *Filling
	day   DayCopies
	rng   *rand.Rand
	ready []int32
	fixed []int64
	bytes int64
}

func (p *filler) lay(session int32, last bool) {
	size := p.f.Config.Between
	if last || size == 0 {
		size = int(p.day.Sizes[p.rng.IntN(len(p.day.Sizes))])
	}
	p.f.Copies = append(p.f.Copies, FillCopy{Session: session, Bytes: int32(size), Last: last})
	p.bytes += p.fixed[session] + int64(size)
}

func (p *filler) layBetween() bool {
	if len(p.ready) == 0 {
		return false
	}
	at, end := p.rng.IntN(len(p.ready)), len(p.ready)-1
	session := p.ready[at]
	p.ready[at] = p.ready[end]
	p.ready = p.ready[:end]
	p.lay(session, false)
	return true
}

func (p *filler) layLast(session int32) {
	p.lay(session, true)
	p.ready = slices.Grow(p.ready, p.f.Sessions[session].Copies)
	for range p.f.Sessions[session].Copies - 1 {
		p.ready = append(p.ready, session)
	}
}

func (p *filler) shuffled(place FillPlace) []int32 {
	var of []int32
	for i, s := range p.f.Sessions {
		if s.Place == place {
			of = append(of, int32(i))
		}
	}
	p.rng.Shuffle(len(of), func(i, j int) { of[i], of[j] = of[j], of[i] })
	return of
}

// PlanFilling lays out the filling of the window's stores.
func PlanFilling(w *Window, day DayCopies, cfg FillConfig) (*Filling, error) {
	if len(day.Of) != len(w.Sessions) || len(day.Sizes) == 0 {
		return nil, fmt.Errorf("%d sessions with copies of %d sizes, want the window's %d sessions and a copy", len(day.Of), len(day.Sizes), len(w.Sessions))
	}
	sets, places := w.Arrangement.Sets, w.places()
	f := &Filling{Config: cfg}
	p := &filler{f: f, day: day, rng: rand.New(rand.NewPCG(cfg.Seed, 0))}
	own := 0
	for set := range sets {
		for i, name := range w.Sessions {
			s := FillSession{Name: SetName(name, set, sets), Of: i, Place: places[i], Copies: min(day.Of[i], rowCopies)}
			if s.Place != Anywhere {
				s.Copies = max(s.Copies, 1)
			}
			own += s.Copies
			f.Sessions = append(f.Sessions, s)
		}
	}
	made := cfg.Rows - len(f.Sessions)
	if made < 1 {
		return nil, fmt.Errorf("%d rows are too few for the load's %d sessions and others", cfg.Rows, len(f.Sessions))
	}
	for i := range made {
		f.Sessions = append(f.Sessions, FillSession{Name: madeName(p.rng, i), Of: -1, Place: Anywhere})
	}
	for _, s := range f.Sessions {
		fixed, err := fixedBytes(s.Name)
		if err != nil {
			return nil, err
		}
		p.fixed = append(p.fixed, fixed)
	}
	mean := int64(cfg.Between)
	if mean == 0 {
		for _, size := range day.Sizes {
			mean += int64(size)
		}
		mean /= int64(len(day.Sizes))
	}
	wanted := int(int64(cfg.Blocks) * cfg.BlockBytes / (mean + p.fixed[0]))
	rest := wanted - own
	if rest < 0 {
		return nil, fmt.Errorf("the load's sessions have %d copies of %d bytes on average, more than the %d that fill %d blocks", own, mean+p.fixed[0], wanted, cfg.Blocks)
	}
	for i := range made {
		s := &f.Sessions[len(f.Sessions)-made+i]
		if s.Copies = rest / made; i < rest%made {
			s.Copies++
		}
		s.Copies = min(s.Copies, rowCopies)
	}
	if err := p.layAll(); err != nil {
		return nil, err
	}
	slices.Reverse(f.Copies)
	order := func() []int32 {
		all := make([]int32, len(f.Sessions))
		for i, at := range p.rng.Perm(len(all)) {
			all[i] = int32(at)
		}
		return all
	}
	f.Rows, f.Replaced = order(), order()[:len(f.Sessions)/2]
	return f, nil
}

func (p *filler) layAll() error {
	f, cfg := p.f, p.f.Config
	for i, s := range f.Sessions {
		if s.Place == Anywhere {
			for range s.Copies {
				p.ready = append(p.ready, int32(i))
			}
		}
	}
	recent, window, lead := p.shuffled(Recent), p.shuffled(OldWindow), p.shuffled(OldLead)
	for i, session := range recent {
		for p.bytes < int64(i)*(cfg.Newest*3/4)/int64(len(recent)) && p.layBetween() {
		}
		p.layLast(session)
	}
	if p.bytes > cfg.Newest {
		return fmt.Errorf("the copies of %d sessions with recent mail take %d bytes, more than the newest %d", len(recent), p.bytes, cfg.Newest)
	}
	apart := apartBy(cfg.BlockBytes)
	room := int64(cfg.Blocks)*cfg.BlockBytes - cfg.Newest - 2*apart
	f.PerBlock = 1
	for f.PerBlock < len(window) && int64(len(window))*apart/int64(f.PerBlock) > room {
		f.PerBlock++
	}
	next := cfg.Newest + apart
	newerThanWindow := 0
	for i, session := range window {
		for p.bytes+p.fixed[session] < next {
			if !p.layBetween() {
				return fmt.Errorf("too few copies to keep the last ones of %d sessions %d bytes apart", len(window), apart/int64(f.PerBlock))
			}
		}
		if i == 0 {
			newerThanWindow = len(f.Copies)
		}
		p.layLast(session)
		next = p.bytes + apart/int64(f.PerBlock)
	}
	newerThanLead := len(f.Copies)
	for p.bytes < next-apart/int64(f.PerBlock)+apart && p.layBetween() {
	}
	left := len(p.ready)
	for _, session := range lead {
		left += f.Sessions[session].Copies
	}
	every := left / (len(lead) + 1)
	for _, session := range lead {
		p.layLast(session)
		for range every - 1 {
			if !p.layBetween() {
				break
			}
		}
	}
	for p.layBetween() {
	}
	n := len(f.Copies)
	if n == 0 {
		return errors.New("the filling has no copy")
	}
	f.parts = []fillPart{{OldLead, uint64(n - newerThanLead)}, {OldWindow, uint64(n - newerThanWindow)}, {Recent, uint64(n)}}
	return nil
}

func madeName(rng *rand.Rand, i int) string {
	return fmt.Sprintf("%08x-%04x-7%03x-%04x-%012x-f", 0x01a1f000+i>>16, i&0xffff, rng.IntN(1<<12), 0x8000|rng.IntN(1<<14), rng.Uint64N(1<<48))
}

// fixedBytes is the least that a filled copy to session takes in the stream's file beside its body.
func fixedBytes(session string) (int64, error) {
	subject, err := native.SessionMailboxSubject(session, FixtureContext(session))
	if err != nil {
		return 0, err
	}
	header, err := filledHeader("0", "0", 0, 1, 1)
	if err != nil {
		return 0, err
	}
	return storedBytes(&nats.Msg{Subject: subject, Header: header}), nil
}
