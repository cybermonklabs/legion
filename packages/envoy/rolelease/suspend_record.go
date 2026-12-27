package rolelease

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
)

// SuspendState is the state of a suspended session's record.
type SuspendState string

// The states of a suspend record. Incomplete is one whose leases are not all written again yet. Complete
// says which roles the session holds. Lost is one for which a recovery had to give a role a vacant lease:
// nobody knows whether another session's take was committed, so the session is woken.
const (
	SuspendIncomplete SuspendState = "incomplete"
	SuspendComplete   SuspendState = "complete"
	SuspendLost       SuspendState = "lost"
)

// MaxSuspendedRoles is the most roles that one suspend record names. A session that holds more gets no
// answer that none waits.
const MaxSuspendedRoles = 256

// SuspendedRole is one role that the session holds, with what its lease keeps of the holder but the
// hand-back mark: the process, the pair, the time of the claim, and the live-push context with what it
// sees, by the rule of Holder. Leaving is the mark of a take that has not committed its lease yet.
type SuspendedRole struct {
	Role             string
	ClientInstanceID string
	Pair             Pair
	ClaimedAt        time.Time
	LivePushContext  string
	Context          *HolderScope
	Leaving          bool
}

// SuspendForm is one making of a suspend record: the suspend mark that it answers for, by its owner,
// binding generation and N, and the session's roles in the order of their keys.
type SuspendForm struct {
	Owner             string
	BindingGeneration uint64
	N                 uint64
	Roles             []SuspendedRole
}

// SuspendRecord is the record of a suspended session at suspended.<sid> of envoy_role_succession, a bucket
// apart from the leases, so that it can give the roles back after a loss of them. Form is the latest
// making. Last is the last complete one, kept while Form is made again. Vacated names, exactly on a lost
// record, each role that a recovery left vacant because of this record, in the order of their keys. Neither
// form need name such a role. MadeAt is when Form was made, the record's own time. AbsentSince is the note
// that the session's mark first read absent then with no end ever read, zero for none.
type SuspendRecord struct {
	Session     string
	State       SuspendState
	Form        SuspendForm
	Last        *SuspendForm
	Vacated     []string
	MadeAt      time.Time
	AbsentSince time.Time
}

// LastComplete returns the last form of the record that was complete, the only one that proves a lease of
// its roles, or nil for a record that never had one. A lost record that keeps no earlier form was complete
// when it was lost.
func (r SuspendRecord) LastComplete() *SuspendForm {
	if r.Last != nil || r.State == SuspendIncomplete {
		return r.Last
	}
	return &r.Form
}

type suspendWire struct {
	Session     *string          `json:"session,omitzero"`
	State       *string          `json:"state,omitzero"`
	Form        *suspendFormWire `json:"form,omitzero"`
	Last        *suspendFormWire `json:"last_complete,omitzero"`
	MadeAt      *string          `json:"made_at,omitzero"`
	AbsentSince *string          `json:"absent_since,omitzero"`
}

type suspendFormWire struct {
	Owner             *string              `json:"owner,omitzero"`
	BindingGeneration *uint64              `json:"binding_generation,omitzero"`
	N                 *uint64              `json:"n,omitzero"`
	Roles             *[]suspendedRoleWire `json:"roles,omitzero"`
}

type suspendedRoleWire struct {
	Role             *string          `json:"role,omitzero"`
	ClientInstanceID *string          `json:"client_instance_id,omitzero"`
	Generation       *uint64          `json:"holder_generation,omitzero"`
	Epoch            *uint64          `json:"holder_epoch,omitzero"`
	ClaimedAt        *string          `json:"claimed_at,omitzero"`
	LivePushContext  *string          `json:"live_push_context,omitzero"`
	Context          *holderScopeWire `json:"context,omitzero"`
	Leaving          *bool            `json:"leaving,omitzero"`
}

type holderScopeWire struct {
	Scope    *string   `json:"scope,omitzero"`
	ReadOnly *bool     `json:"read_only,omitzero"`
	Projects *[]string `json:"projects,omitzero"`
}

// EncodeSuspendRecord encodes the record stored at key. It refuses a record that DecodeSuspendRecord
// would refuse.
func EncodeSuspendRecord(key string, record SuspendRecord) ([]byte, error) {
	wire := suspendWire{
		Session: new(record.Session), State: new(string(record.State)), Form: suspendFormToWire(&record.Form), Last: suspendFormToWire(record.Last),
		MadeAt: new(formatFixedTime(record.MadeAt)),
	}
	if !record.AbsentSince.IsZero() {
		wire.AbsentSince = new(formatFixedTime(record.AbsentSince))
	}
	data, err := encodeCanonical(wire)
	if err != nil {
		return nil, err
	}
	if _, err := DecodeSuspendRecord(key, data); err != nil {
		return nil, err
	}
	return data, nil
}

func suspendFormToWire(form *SuspendForm) *suspendFormWire {
	if form == nil {
		return nil
	}
	roles := make([]suspendedRoleWire, len(form.Roles))
	for n, r := range form.Roles {
		roles[n] = suspendedRoleWire{
			Role: new(r.Role), ClientInstanceID: new(r.ClientInstanceID), Generation: new(r.Pair.Generation), Epoch: new(r.Pair.Count),
			ClaimedAt: new(formatFixedTime(r.ClaimedAt)), LivePushContext: new(r.LivePushContext),
		}
		if s := r.Context; s != nil {
			roles[n].Context = &holderScopeWire{Scope: new(s.Scope), ReadOnly: new(s.ReadOnly), Projects: new(append([]string{}, s.Projects...))}
		}
		if r.Leaving {
			roles[n].Leaving = new(true)
		}
	}
	return &suspendFormWire{Owner: new(form.Owner), BindingGeneration: new(form.BindingGeneration), N: new(form.N), Roles: &roles}
}

// DecodeSuspendRecord strictly decodes the record stored at key, whose session is its own. It refuses a
// complete record that keeps an earlier form.
func DecodeSuspendRecord(key string, data []byte) (SuspendRecord, error) {
	info, err := keyOf(KindSuspended, key)
	if err != nil {
		return SuspendRecord{}, err
	}
	var wire suspendWire
	if err := decodeStrict(KindSuspended, key, data, &wire); err != nil {
		return SuspendRecord{}, err
	}
	c := recordCheck{kind: KindSuspended, key: key}
	record := SuspendRecord{
		Session: c.text("session", wire.Session),
		State:   SuspendState(c.text("state", wire.State)),
		MadeAt:  c.time("made_at", wire.MadeAt),
	}
	if wire.AbsentSince != nil {
		record.AbsentSince = c.time("absent_since", wire.AbsentSince)
	}
	if c.present("form", wire.Form != nil) {
		record.Form = suspendFormFromWire(&c, "form", record.Session, *wire.Form)
	}
	if wire.Last != nil {
		last := suspendFormFromWire(&c, "last_complete", record.Session, *wire.Last)
		record.Last = &last
	}
	switch {
	case c.err != nil:
	case record.Session != info.Session:
		c.fail("member \"session\" is %q, and the key's session %q", record.Session, info.Session)
	case record.State != SuspendIncomplete && record.State != SuspendComplete && record.State != SuspendLost:
		c.fail("member \"state\" is %q, none of %q, %q and %q", record.State, SuspendIncomplete, SuspendComplete, SuspendLost)
	case record.State == SuspendComplete && record.Last != nil:
		c.fail("a complete record keeps an earlier form")
	}
	if c.err != nil {
		return SuspendRecord{}, c.err
	}
	return record, nil
}

func suspendFormFromWire(c *recordCheck, member, session string, w suspendFormWire) SuspendForm {
	form := SuspendForm{
		Owner:             c.text(member+".owner", w.Owner),
		BindingGeneration: c.counter(member+".binding_generation", w.BindingGeneration, 0),
		N:                 c.counter(member+".n", w.N, 1),
		Roles:             []SuspendedRole{},
	}
	if c.err != nil || !c.present(member+".roles", w.Roles != nil) {
		return form
	}
	if _, err := native.MarkSubject(form.Owner, session); err != nil {
		c.fail("member %q is %q, no owner of a mark: %w", member+".owner", form.Owner, err)
	}
	if len(*w.Roles) > MaxSuspendedRoles {
		c.fail("member %q names %d roles, more than %d", member+".roles", len(*w.Roles), MaxSuspendedRoles)
		return form
	}
	for n, r := range *w.Roles {
		at := fmt.Sprintf("%s.roles.%d", member, n)
		role := SuspendedRole{
			Role:            c.text(at+".role", r.Role),
			Pair:            c.pair(at, r.Generation, r.Epoch),
			ClaimedAt:       c.time(at+".claimed_at", r.ClaimedAt),
			LivePushContext: c.text(at+".live_push_context", r.LivePushContext),
			Leaving:         c.flag(at+".leaving", r.Leaving),
		}
		if c.present(at+".client_instance_id", r.ClientInstanceID != nil) {
			role.ClientInstanceID = *r.ClientInstanceID
		}
		if s := r.Context; s != nil {
			role.Context = &HolderScope{Scope: c.text(at+".context.scope", s.Scope)}
			if c.present(at+".context.read_only", s.ReadOnly != nil) {
				role.Context.ReadOnly = *s.ReadOnly
			}
			if c.present(at+".context.projects", s.Projects != nil) {
				role.Context.Projects = *s.Projects
			}
		}
		if c.err != nil {
			return form
		}
		switch err := checkHolderContext(session, role.LivePushContext, role.Context); {
		case !isRoleKeyToken(role.Role):
			c.fail("member %q is %q, no role key", at+".role", role.Role)
		case n > 0 && role.Role <= form.Roles[n-1].Role:
			c.fail("member %q names role %s twice or out of order", member+".roles", role.Role)
		case !isClientInstanceID(role.ClientInstanceID):
			c.fail("member %q is no client instance id", at+".client_instance_id")
		case role.Pair == FirstPair(role.Pair.Generation, false):
			c.fail("member %q is the pair of a vacant lease", at)
		case err != nil:
			c.fail("member %q: %w", at, err)
		}
		form.Roles = append(form.Roles, role)
	}
	return form
}

// HeldSuspendRecord is a suspend record as a listing held it.
type HeldSuspendRecord struct {
	SuspendRecord
	Key      string
	Revision uint64
}

// SuspendRecords are all suspend records as one whole listing held them at Through. The zero value was
// never read and answers nothing.
type SuspendRecords struct {
	Through uint64
	records []HeldSuspendRecord
	read    bool
}

// SuspendRecordFilter is the filter of a listing that holds every suspend record.
const SuspendRecordFilter = "suspended.>"

// ReadSuspendRecords reads the suspend records from a whole listing of envoy_role_succession that was asked
// for SuspendRecordFilter. A record that does not decode refuses the read: nobody could tell which roles it
// gives back.
func ReadSuspendRecords(listing Listing) (SuspendRecords, error) {
	if err := listing.whole(SuspendRecordFilter); err != nil {
		return SuspendRecords{}, err
	}
	out := SuspendRecords{Through: listing.LastSequence, read: true}
	for _, e := range listing.Entries {
		info, err := ParseKey(e.Key)
		switch {
		case err != nil:
			return SuspendRecords{}, err
		case e.Deleted || info.Kind != KindSuspended:
			continue
		}
		record, err := DecodeSuspendRecord(e.Key, e.Value)
		if err != nil {
			return SuspendRecords{}, err
		}
		out.records = append(out.records, HeldSuspendRecord{SuspendRecord: record, Key: e.Key, Revision: e.Revision})
	}
	slices.SortFunc(out.records, func(a, b HeldSuspendRecord) int {
		return strings.Compare(a.Session, b.Session)
	})
	return out, nil
}

// All returns every record in the order of the sessions.
func (r SuspendRecords) All() ([]HeldSuspendRecord, error) {
	if !r.read {
		return nil, fmt.Errorf("%w: the suspend records were not read", ErrIncompleteEvidence)
	}
	return slices.Clone(r.records), nil
}
