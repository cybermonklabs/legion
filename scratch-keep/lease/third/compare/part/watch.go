// Package part is the lease's part of the library, with this file as the only one of its own: it hands the part a call and
// an answer in the way that the library's holder does, and says what the part knows after it.
package part

import (
	"reflect"
	"time"

	native "thirdcomparison/compare/wire"
)

// These three stand in reactions.go, which the part takes them from.
const maxWaitMs = 24 * 60 * 60 * 1000

type verdict struct{ wait time.Duration }

func waitOf(retryAfterMs uint64) verdict {
	return verdict{wait: time.Duration(min(retryAfterMs, maxWaitMs)) * time.Millisecond}
}

func namedWait(wait time.Duration, spread func(time.Duration) time.Duration) time.Duration {
	return min(maxWaitMs*time.Millisecond, spread(wait))
}

// Lease is the part's value. Its host has asked for the role, and there is a connection.
type Lease struct{ l lease }

func New(session, process string, at time.Time) Lease {
	l := newLease(session, process, "", leaseDefaults())
	l.claim(false, at)
	l.connects(at)
	return Lease{l}
}

func (p Lease) Clone() Lease { return Lease{p.l.clone()} }

func (p *Lease) Goes(verb string, epoch uint64, at time.Time) uint64 {
	return p.l.sent(p.call(verb, epoch), 0, at)
}

// GoesNot tells the part of a call that could not be sent.
func (p *Lease) GoesNot(verb string, epoch uint64, at time.Time) {
	p.l.unsent(p.call(verb, epoch), 0, at)
}

func (p *Lease) call(verb string, epoch uint64) leaseCall {
	call := leaseCall{verb: verb, epoch: epoch, word: p.l.word.number}
	if verb == native.RoleCallVerbClaim {
		call.mode = native.RoleClaimModeSoft
	}
	return call
}

func (p *Lease) Answered(verb string, number uint64, raw []byte, at time.Time) {
	var a leaseAnswer
	switch verb {
	case native.RoleCallVerbClaim:
		c, _ := native.DecodeRoleClaimAnswer(raw)
		a = claimAnswerOf(c)
	case native.RoleCallVerbRead:
		r, _ := native.DecodeRoleLeaseRead(raw)
		a = readAnswerOf(r)
	default:
		e, _ := native.DecodeRoleEndAnswer(raw)
		a = endAnswerOf(e)
	}
	p.l.answered(number, a, at)
}

// MailEnds is the answer to a page of mail, which ends an epoch also under older rights.
func (p *Lease) MailEnds(epoch uint64, result string, at time.Time) {
	p.l.mailEnds(leaseMailEnd{epoch: epoch, rights: p.l.changes, result: result, isPage: true}, at)
}

// Knows says what the part knows: the highest epoch, whether it is over, whether it is a hold of this process, and who
// holds the role. isTold is false before the first answer that says anything of the holder.
func (p *Lease) Knows() (epoch uint64, isOver, lives bool, who int, session string, isTold bool) {
	k := &p.l.known
	return k.epoch, k.epoch != 0 && p.l.isEnded(k.epoch), p.l.epoch() != 0, int(k.who), k.holder.session, k.epoch != 0 || k.call != 0 || k.who != leaseNobody
}

const (
	Nobody  = int(leaseNobody)
	Ours    = int(leaseOurs)
	Twin    = int(leaseTwin)
	Other   = int(leaseOther)
	Hidden  = int(leaseHidden)
	Unknown = int(leaseUnknown)
	Again   = int(leaseAgain)
)

// Differs notes in changed each field in which two values of the part differ, and of known each of its own fields.
func (p *Lease) Differs(q *Lease, changed map[string]bool) {
	compares := func(a, b reflect.Value, name string) {
		for i := range a.NumField() {
			field := name + a.Type().Field(i).Name
			if changed[field] {
				continue
			}
			x, y := a.Field(i), b.Field(i)
			x, y = reflect.NewAt(x.Type(), x.Addr().UnsafePointer()).Elem(), reflect.NewAt(y.Type(), y.Addr().UnsafePointer()).Elem()
			if !reflect.DeepEqual(x.Interface(), y.Interface()) {
				changed[field] = true
			}
		}
	}
	compares(reflect.ValueOf(&p.l).Elem(), reflect.ValueOf(&q.l).Elem(), "")
	compares(reflect.ValueOf(&p.l.known).Elem(), reflect.ValueOf(&q.l.known).Elem(), "known.")
	delete(changed, "known")
}
