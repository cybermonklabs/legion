package third

// The input is an observation, not a proposed library action. Times are
// milliseconds. IDs identify individual tries; Number identifies a read whose
// tries share a place. Claim identifies the host/library claim across tries.
type Kind uint8

const (
	CallOut Kind = iota
	Answer
	MailEnd
	RightsChange
	// Unsent is a call that could not be sent. Nobody has heard of it, so it says nothing and is no later try.
	Unsent
)

type Operation uint8

const (
	Claim Operation = iota
	Read
	Release
)

type Result uint8

const (
	Held Result = iota
	Refused
	Lease
	Released
	NoLease
	Done
	Superseded
	ClaimAgain
	Unavailable
	NotAllowed
)

type HolderKind uint8

const (
	Unknown HolderKind = iota
	Self
	SameSession
	OtherSession
	HiddenSession
	Nobody
)

type Holder struct {
	Kind HolderKind
	Name string
}
type Event struct {
	Kind                   Kind
	Time                   int64
	ID, Number, Claim, Try int
	Op                     Operation
	Force                  bool
	Rights, Epoch          int
	Result                 Result
	Holder                 Holder
	// Ending forbids leaving out an older read answer (rules 2 and 16).
	Ending bool
}

const mostEpochs = 32

type question struct {
	Valid                       bool
	Event                       Event
	RestoreRelease              bool
	Order, High, Own, EndSerial int
	Holder                      Holder
}
type Belief struct {
	High int
	// Own records epochs observed for this process. Over is the subset ended.
	Own, Over              uint64
	Holder                 Holder
	HolderEpoch            int
	Dead                   uint64
	FreedAt                [mostEpochs]int
	LatestClaimID          int
	LastQuestion           int
	LastWasRefusal         bool
	RefusalArrived         int
	NamedBy                int // when the refusal came that has named the holder, or 0 if another answer has
	EndedAt                [mostEpochs]int
	Calls                  [8]question
	LatestClaim            [8]int
	LatestRead             [8]int
	LastMailEnd, EndSerial int
	// HeldQuestion is the last question whose answer named the highest epoch as this process's own.
	HeldQuestion int
}
type Value struct {
	Rights, Order int
	Beliefs       []Belief
	// LeavesOut leaves out the answer to a read without an epoch, if a newer read has gone out. Rule 2 lets a library do
	// so. Without it each answer counts.
	LeavesOut bool
	// Forks keeps each belief that the list calls right, where it calls two right. Without it only the first one stays:
	//   - the answer to a read counts or is left out, if a newer read has gone out (rule 2);
	//   - a released epoch is known, and a read that went out before that names a holder under it: nobody, or that holder;
	//   - no_lease or released after a superseded, with a renewal after that question that was answered held: nobody, or
	//     unknown.
	Forks bool
}

// Next gives the state after e. It changes nothing in v.
func Next(v Value, e Event) Value {
	v.Order++
	states := v.Beliefs
	if len(states) == 0 {
		states = []Belief{{}}
	}
	v.Beliefs = make([]Belief, 0, len(states))
	if e.Kind == RightsChange {
		v.Rights = e.Rights
	}
	for _, before := range states {
		first, hasOther, mayOmit := v.after(before, e, false)
		switch {
		case mayOmit && v.LeavesOut && e.Epoch == 0:
			v.keeps(before)
			if v.Forks {
				v.keeps(first)
			}
		default:
			v.keeps(first)
			if v.Forks && mayOmit {
				v.keeps(before)
			}
		}
		if v.Forks && hasOther {
			other, _, _ := v.after(before, e, true)
			v.keeps(other)
		}
	}
	return v
}

func (v *Value) keeps(b Belief) {
	for _, old := range v.Beliefs {
		if old == b {
			return
		}
	}
	v.Beliefs = append(v.Beliefs, b)
}

// after gives one belief after e. hasOther says that the list calls a second form right, which other then takes, and
// mayOmit that it lets a library leave this answer out.
func (v *Value) after(before Belief, e Event, other bool) (s Belief, hasOther, mayOmit bool) {
	s = before
	switch e.Kind {
	case CallOut:
		q := question{Valid: true, Event: e, Order: v.Order, High: s.High, Holder: s.Holder, EndSerial: s.EndSerial}
		if s.Holder.Kind == Self && s.HolderEpoch > 0 && s.Over&(uint64(1)<<s.HolderEpoch) == 0 {
			q.Own = s.HolderEpoch
		}
		if e.Op == Release && e.Epoch > 0 && s.Over&(uint64(1)<<e.Epoch) != 0 {
			q.RestoreRelease = true
		}
		s.Calls[e.ID] = q
		if e.Op == Claim {
			s.LatestClaim[e.Claim] = e.ID
		}
		if e.Op == Claim {
			s.LatestClaimID = e.ID
		}
		if e.Op == Read {
			number := e.Number
			if number == 0 {
				number = e.ID
			}
			s.LatestRead[number] = e.ID
		}
	case MailEnd:
		// Rule 2's exception preserves mail endings even under old rights.
		bit := uint64(1) << e.Epoch
		if s.Own&bit != 0 && s.Over&bit == 0 {
			s.Dead |= bit
			s.Over |= bit
			s.EndedAt[e.Epoch] = v.Order
			s.EndSerial++
			if s.Holder.Kind == Self && s.HolderEpoch == e.Epoch {
				s.Holder = Holder{}
				if e.Result == ClaimAgain {
					s.Holder = Holder{Kind: Nobody}
				}
				s.HolderEpoch = 0
				s.LastQuestion = 0
				s.LastWasRefusal = false
			}
		}
		s.LastMailEnd = v.Order
	case Answer:
		q := s.Calls[e.ID]
		if !q.Valid || q.Event.Rights != v.Rights || e.Result == Unavailable || e.Result == NotAllowed {
			return s, false, false
		}
		if q.Event.Op == Read && !e.Ending {
			number := q.Event.Number
			if number == 0 {
				number = q.Event.ID
			}
			mayOmit = s.LatestRead[number] != q.Event.ID
			// An old read may be omitted beside the read after a mail ending.
			if q.Order < s.LastMailEnd {
				for _, other := range s.Calls {
					if other.Valid && other.Event.Op == Read && other.Order > s.LastMailEnd {
						mayOmit = true
					}
				}
			}
		}
		h := e.Holder
		epoch := e.Epoch
		observe := false
		refusal := false
		// crosses says that the library has heard of the epoch's release, or heard of it again, since this read went out.
		// Then both forms are right for a holder that it names under that epoch.
		crosses := false
		end := func(n int) {
			if n <= 0 || n >= len(s.EndedAt) {
				return
			}
			bit := uint64(1) << n
			s.Dead |= bit
			if s.Own&bit != 0 && s.Over&bit == 0 {
				s.Over |= bit
				s.EndedAt[n] = v.Order
				s.EndSerial++
			}
		}
		switch q.Event.Op {
		case Claim:
			if e.Result == Held {
				s.Own |= uint64(1) << epoch
				if s.Dead&(uint64(1)<<epoch) != 0 {
					end(epoch)
				}
				// Rules 2 and 8: an ended own epoch cannot be resurrected.
				if epoch > s.High {
					observe = true
					h = Holder{Kind: Self}
				}
				if epoch < s.High {
					end(epoch)
					if q.High == s.High && s.Holder.Kind == Self {
						// This claim asked whether the hold still stands, and a hold that stands is answered with its own epoch.
						end(s.High)
						s.Holder = Holder{Kind: Nobody}
						s.HolderEpoch = 0
						s.LastQuestion = 0
						s.LastWasRefusal = false
					}
				}
				if epoch == s.High && s.Holder.Kind == Nobody {
					end(epoch)
				}
				if epoch == s.High && s.Over&(uint64(1)<<epoch) == 0 {
					observe = true
					h = Holder{Kind: Self}
				}
			}
			if e.Result == Refused {
				if h.Kind == Unknown {
					h = Holder{Kind: HiddenSession}
				}
				foreign := h.Kind != Self
				if h.Kind == Self {
					break
				}
				if foreign && q.Own > 0 && s.High <= q.High {
					end(q.Own)
				}
				if s.LatestClaimID != e.ID {
					// Earlier-try refusals end an own epoch, but name no new holder.
					if foreign && q.Own > 0 && s.High <= q.High && s.Holder.Kind == Self {
						s.Holder = Holder{}
						s.HolderEpoch = 0
						s.LastQuestion = 0
						s.LastWasRefusal = false
					}
					break
				}
				refusal = true
				epoch = 0
				observe = s.High <= q.High
			}
		case Read:
			if (e.Result == Lease || e.Result == Released) && epoch < s.High && q.High == s.High {
				// The read went out after the higher epoch was known, so the service goes by an older lease. It says who
				// holds then, but a hold of this process stands until a claim is answered, and what is over stays over.
				// Against a refusal it counts only if it went out after that had come.
				if s.Holder.Kind != Self && (h.Kind != Self || e.Result == Released) && q.Order > s.NamedBy && (e.Result == Released || q.Order >= s.FreedAt[epoch] || other) {
					observe = true
					if e.Result == Released {
						h = Holder{Kind: Nobody}
					}
				}
				if e.Holder.Kind == Self {
					s.Own |= uint64(1) << epoch
				}
				if e.Result == Released {
					s.FreedAt[epoch] = v.Order
				}
				crosses = e.Result == Lease && q.Order < s.FreedAt[epoch]
				hasOther = crosses
				end(epoch)
				break
			}
			if e.Result == Lease || e.Result == Released {
				observe = epoch >= s.High
				if e.Result == Released && h.Kind == Self {
					// The lease is this process's own, and it has handed it back.
					s.Own |= uint64(1) << epoch
				}
				if e.Result == Released {
					h = Holder{Kind: Nobody}
					end(epoch)
				}
				if e.Result == Released {
					s.FreedAt[epoch] = v.Order
					if epoch == s.High && s.Holder.Kind == Unknown && q.Order < s.HeldQuestion {
						observe, hasOther = !other, true
					}
				} else if q.Order < s.FreedAt[epoch] {
					crosses, hasOther = true, true
					observe = observe && other
				}
				if h.Kind == Self {
					s.Own |= uint64(1) << epoch
					if s.Dead&(uint64(1)<<epoch) != 0 {
						end(epoch)
					}
					if s.Over&(uint64(1)<<epoch) != 0 {
						observe = false
					}
				}
			}
			if e.Result == NoLease {
				// Rule 8: this does not end an epoch learned after the read went out.
				if s.High <= q.High {
					end(q.High)
					hasOther = s.Holder.Kind == Unknown && q.Order < s.HeldQuestion
					observe = !hasOther || !other
					h = Holder{Kind: Nobody}
					epoch = 0
				}
			}
		case Release:
			if e.Result == Done {
				// Only the release that ends the epoch, or rule 8's release of a restored one, says that nobody holds.
				// A higher epoch that was learned since this release went out is newer than what it did.
				observe = s.High == q.High && (s.Over&(uint64(1)<<q.Event.Epoch) == 0 || q.RestoreRelease)
				end(q.Event.Epoch)
				epoch = q.Event.Epoch
				h = Holder{Kind: Nobody}
			}
			if e.Result == Superseded || e.Result == ClaimAgain {
				end(q.Event.Epoch)
				if s.Holder.Kind == Self && s.HolderEpoch == q.Event.Epoch {
					s.Holder = Holder{}
					if e.Result == ClaimAgain {
						s.Holder = Holder{Kind: Nobody}
					}
					s.HolderEpoch = 0
					s.LastQuestion = 0
					s.LastWasRefusal = false
				}
			}
		}
		if epoch > s.High && (e.Result == Held || e.Result == Lease || e.Result == Released) {
			// A higher epoch always counts; every lower own epoch is over.
			for n := 1; n < epoch; n++ {
				end(n)
			}
			s.High = epoch
		}
		if observe {
			isNews := refusal && h != q.Holder
			endsOwn := before.Holder.Kind == Self && s.Over != before.Over
			take := q.Order >= s.LastQuestion
			switch {
			case epoch > before.High, e.Result == Done, endsOwn:
				take = true
			case isNews:
				take = !s.LastWasRefusal || take
			case s.LastWasRefusal && q.Order < s.RefusalArrived:
				// A refusal that names a new holder outranks each question that was out when it came (rule 2, K13's eleventh).
				take = false
			case (e.Result == Released || crosses && s.Holder.Kind == Nobody) && s.HolderEpoch == epoch:
				take = true
			}
			if take && h.Kind == Self {
				s.HeldQuestion = q.Order
			} else if epoch > before.High {
				s.HeldQuestion = 0
			}
			if take {
				s.Holder = h
				s.HolderEpoch = epoch
				// What was asked about lower epochs is no measure for the answers about this one.
				// Nor is what named an own epoch that this answer has ended.
				if epoch > before.High || endsOwn {
					s.LastQuestion = 0
				}
				s.LastQuestion = max(s.LastQuestion, q.Order)
				// Only a read or the answer to a claim says who has the role (rule 8). An ordinary release ends the epoch and
				// is no question about the holder.
				if e.Result == Done && !q.RestoreRelease {
					s.LastQuestion = 0
				}
				s.LastWasRefusal = isNews
			}
			if take {
				s.NamedBy = 0
			}
			if take && refusal {
				s.NamedBy = v.Order
			}
			if take && isNews {
				s.RefusalArrived = v.Order
			}
		}
		if s.Holder.Kind == Self && s.Over&(uint64(1)<<s.HolderEpoch) != 0 {
			s.Holder = Holder{}
			s.HolderEpoch = 0
		}
	}
	return s, hasOther, mayOmit
}
