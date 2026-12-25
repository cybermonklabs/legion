package protocol

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/fanout/marks"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// MarkView is a marked session's view, which the partition keeps beside its State: Standing, Ended
// or PendingView, nil for an unmarked session. The core's mark decisions read it alone.
type MarkView interface{ isMarkView() }

// SettledView is a view no write holds, Standing or Ended, nil for an unmarked session: what a
// pending view's Prior holds, so no pending view holds another.
type SettledView interface {
	MarkView
	isSettledView()
}

// Standing is a session whose record stands: Record, whose Ended is nil.
type Standing struct{ Record native.MarkRecord }

// Ended is a session whose record an end ended: Record, whose Ended holds the time the end first
// applied, from which its contexts' absence counts (marks.AbsenceFrom).
type Ended struct{ Record native.MarkRecord }

// PendingView is a session whose record a write holds: Kind, this process's own put in flight or a
// start's or takeover's write-back, and Prior, the view of the record that stands meanwhile, nil
// for none. Owner and P are an own put's mark, its owner and its source's position, which the
// session's wakes name while no record of it stands; a write-back's Kind names its own.
type PendingView struct {
	Kind  marks.InFlight
	Prior SettledView
	Owner string
	P     Position
}

func (Standing) isMarkView()    {}
func (Ended) isMarkView()       {}
func (PendingView) isMarkView() {}

func (Standing) isSettledView() {}
func (Ended) isSettledView()    {}

// MarkOutcome is the outcome of the write a pending view waits for: MarkSettled or MarkRefused.
type MarkOutcome interface{ isMarkOutcome() }

// MarkSettled is a write that settled with the session holding View, nil for no record: stored, or
// read back at the leader as Decision 2 of the plan settles a lost answer.
type MarkSettled struct{ View SettledView }

// MarkRefused is a write that JetStream refused and stored nothing for: the session's view goes
// back to its pending view's Prior.
type MarkRefused struct{}

func (MarkSettled) isMarkOutcome() {}
func (MarkRefused) isMarkOutcome() {}

// checkView refuses a view whose record does not say what its form does.
func checkView(v MarkView) error {
	switch v := v.(type) {
	case nil:
		return nil
	case Standing:
		if v.Record.Ended != nil {
			return errors.New("protocol: a standing view holds an ended record")
		}
	case Ended:
		if v.Record.Ended == nil {
			return errors.New("protocol: an ended view holds a standing record")
		}
	case PendingView:
		if v.Kind == nil {
			return errors.New("protocol: a pending view names no write")
		}
		if _, own := v.Kind.(marks.PendingOwnPut); own && v.Owner == "" {
			return errors.New("protocol: a pending view of an own put names no owner")
		}
		return checkView(v.Prior)
	default:
		return fmt.Errorf("protocol: a mark view %T", v)
	}
	return nil
}

// SetMarked sets session sid's view to v, nil for an unmarked session: at activation for each
// session the partition's own copies hold, and after each applied write. It replaces every release
// the session's contexts held, so a newer mark or an entry's removal leaves no release standing.
func (p *Partition) SetMarked(sid string, v MarkView) error {
	if err := checkView(v); err != nil {
		return err
	}
	p.setView(sid, v)
	return nil
}

// ResumeMark settles sid's pending view with the outcome of the write it waited for: a settled
// write sets the view it settled with, and a refused one sets the view back to its Prior.
func (p *Partition) ResumeMark(sid string, outcome MarkOutcome) error {
	switch o := outcome.(type) {
	case MarkSettled:
		return p.SetMarked(sid, o.View)
	case MarkRefused:
		if v, pending := p.views[sid].(PendingView); pending {
			p.setView(sid, v.Prior)
		}
		return nil
	}
	return fmt.Errorf("protocol: a mark outcome %T", outcome)
}

// MarkPending is sid's pending view's write, NotPending where no write holds the view.
func (p *Partition) MarkPending(sid string) marks.Pending {
	if v, pending := p.views[sid].(PendingView); pending {
		return v.Kind
	}
	return marks.NotPending{}
}

// MarksLoaded records that the activation has set every marked view, so the partition's contexts
// may owe absence retirements, and puts each marked session's copy age read pending from
// activatedAt, until each of its registered contexts has its handled position and its oldest
// waiting copy.
func (p *Partition) MarksLoaded(activatedAt time.Time) {
	p.marksLoaded = true
	for _, age := range p.ages {
		age.pending, age.from = true, activatedAt
	}
}

// Release grants key, a context the last ReadReleased of its session's current standing mark
// named, the absence rule from from: it retires once the bound has passed since the later of from
// and its session's last presence. A release read under an earlier view grants nothing.
func (p *Partition) Release(key ContextKey, from time.Time) {
	if _, read := p.releaseRead[key]; !read {
		return
	}
	if _, standing := p.views[key.Session].(Standing); standing {
		p.released[key] = from
	}
}

// setView sets sid's view to v, drops its contexts' releases, and keeps a copy age for it while it
// is standing or pending.
func (p *Partition) setView(sid string, v MarkView) {
	if v == nil {
		delete(p.views, sid)
	} else {
		p.views[sid] = v
	}
	for _, key := range p.sessionContexts(sid) {
		delete(p.released, key)
		delete(p.releaseRead, key)
	}
	switch v.(type) {
	case Standing, PendingView:
		if p.ages[sid] == nil {
			p.ages[sid] = &sessionAge{contexts: map[string]*contextAge{}}
		}
	default:
		delete(p.ages, sid)
	}
}

// mark decides src, cls's mark source: one WriteMark at its position, and the session's view
// pending on this process's own put, beside the record that stands meanwhile, unless an own put
// holds the view already, which answers nothing until its outcome and keeps the view. A source the
// reader rule refuses (markRefusal) is withheld: settled with no answer, its view unchanged.
func (p *Partition) mark(src Source, cls Classification, result Result) Result {
	p.state.Applied = src.Position()
	if !p.sessionPartition(cls.Session) {
		return result
	}
	if err := markRefusal(src); err != nil {
		result.Unreadable = err
		return result
	}
	result.Writes = []Write{{Kind: WriteMark, Session: cls.Session, Source: src.Position(), OriginSubject: src.Subject}}
	var prior SettledView
	switch v := p.views[cls.Session].(type) {
	case SettledView:
		prior = v
	case PendingView:
		if _, own := v.Kind.(marks.PendingOwnPut); own {
			return result
		}
		prior = v.Prior
	}
	owner := strings.TrimSuffix(cls.Key, "."+cls.Session)
	p.setView(cls.Session, PendingView{Kind: marks.PendingOwnPut{}, Prior: prior, Owner: owner, P: src.Position()})
	return result
}

// markReaderHeaders is the one key a mark source's stored header block may hold: the owner's
// Nats-Msg-Id.
var markReaderHeaders = []string{native.HeaderNatsMsgID}

// markRefusal is why src, a mark source, is no owner's mark, and nil for one that is: no reader read
// its raw header block; the block fails listenerwire.CheckStoredHeaderBlock with Nats-Msg-Id the
// one key it may hold (a byte past its first empty line, any of the four headers of a direct get's
// answer, any other key, a key twice); or its Nats-Msg-Id is absent or is not the body's
// publication_id, which a direct get answer, stored with no header or with its own, never carries.
// The body's other fields are the mark step's to decode, so a publication_id the decoder refuses
// passes here where the header names it too.
func markRefusal(src Source) error {
	if src.HeaderBlock == nil {
		return errors.New("protocol: no reader read the header block of a mark source")
	}
	header, err := listenerwire.CheckStoredHeaderBlock(src.HeaderBlock, markReaderHeaders)
	if err != nil {
		return fmt.Errorf("protocol: a mark source's stored header block is no owner's: %w", err)
	}
	var body struct {
		PublicationID *string `json:"publication_id"`
	}
	if err := json.Unmarshal(src.Data, &body); err != nil {
		return fmt.Errorf("protocol: a mark source's body is no JSON object: %w", err)
	}
	ids := header[native.HeaderNatsMsgID]
	if len(ids) != 1 || body.PublicationID == nil || ids[0] != *body.PublicationID {
		return fmt.Errorf("protocol: a mark source's Nats-Msg-Id %q is not its body's publication_id", ids)
	}
	return nil
}
