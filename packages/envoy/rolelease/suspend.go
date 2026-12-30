package rolelease

import (
	"errors"
	"fmt"
)

// SuspendedRole is the key of a role whose holder is suspended. After a loss of the leases it stands
// for the lease.
type SuspendedRole struct {
	Role      Role
	Session   string
	Process   string
	Principal string
	Epoch     uint64
	// Mark is the number of the session's suspend mark.
	Mark uint64
}

const suspendedPrefix = "suspended."

// SuspendedKeys is the filter of the keys of all suspended roles.
const SuspendedKeys = suspendedPrefix + ">"

// SuspendedKey is where the key of a role stands. There is one for each role, so the key of the
// present holder takes the place of a former one's.
func SuspendedKey(role Role) string { return suspendedPrefix + role.Key() }

// TidyKey says what to do with the key of a role, and gives the key to write. It serves the suspend of
// a session, the minute pass and the clean-up. While the holder's mark stands, the key says what the
// lease says. A key goes when the lease names somebody else or nobody, or one live window after the
// mark has ended.
func TidyKey(f Facts) (SuspendedRole, Tidy) {
	if h := f.Lease.Holder; h != nil && f.Mark.Stands == Yes {
		want := SuspendedRole{
			Role: f.Lease.Role, Session: h.Session, Process: h.Process, Principal: h.Principal, Epoch: f.Lease.Epoch, Mark: f.Mark.Number,
		}
		if f.Key != nil && *f.Key == want {
			return want, Keep
		}
		return want, Write
	}
	switch {
	case f.Key == nil:
		return SuspendedRole{}, Keep
	case !f.Lease.None() && (f.Lease.Holder == nil || f.Lease.Holder.Session != f.Key.Session), f.Mark.keepsKey(f.Now) == No:
		return *f.Key, Delete
	}
	return *f.Key, Keep
}

// NoneWaits says whether the owner of a suspended session may hear that no message waits for one of its
// roles. A message of a private project that the mark does not list holds that back as little as it
// wakes the owner. The answer is Unknown without a standing mark.
func NoneWaits(mark Mark, mail []Unread, public Public) Answer {
	if mark.Stands != Yes {
		return Unknown
	}
	none := Yes
	for _, u := range mail {
		switch markSees(u.Mentions, mark.Sees, public) {
		case Yes:
			return No
		case Unknown:
			none = Unknown
		}
	}
	return none
}

type suspendedWire struct {
	V         int     `json:"v"`
	Project   string  `json:"project"`
	Role      string  `json:"role"`
	Session   string  `json:"session"`
	Process   string  `json:"process"`
	Principal *string `json:"principal"`
	Epoch     uint64  `json:"epoch"`
	Mark      uint64  `json:"mark"`
}

func (s SuspendedRole) check() error {
	if _, err := NewRole(s.Role.Project, s.Role.Name); err != nil {
		return err
	}
	if s.Epoch == 0 || s.Epoch > maxEpoch || s.Mark == 0 || s.Mark > maxEpoch {
		return errors.New("it has no epoch or no mark")
	}
	return checkSession(s.Session, s.Process)
}

// EncodeSuspendedRole is the stored text of s.
func EncodeSuspendedRole(s SuspendedRole) ([]byte, error) {
	return encodeRecord("the key of a suspended role", s.check(), suspendedWire{
		V: recordVersion, Project: s.Role.Project, Role: s.Role.Name, Session: s.Session, Process: s.Process, Principal: orNull(s.Principal), Epoch: s.Epoch, Mark: s.Mark,
	})
}

// DecodeSuspendedRole reads the key that stands at SuspendedKey(role). An error is never "no key": the
// role may be held.
func DecodeSuspendedRole(role Role, raw []byte) (SuspendedRole, error) {
	return decodeRecord("the key of the suspended role "+role.Key(), raw, func(wire suspendedWire) SuspendedRole {
		return SuspendedRole{
			Role: Role{Project: wire.Project, Name: wire.Role}, Session: wire.Session, Process: wire.Process, Principal: orZero(wire.Principal), Epoch: wire.Epoch, Mark: wire.Mark,
		}
	}, func(s SuspendedRole) ([]byte, error) {
		if s.Role != role {
			return nil, fmt.Errorf("it is the key of %s", s.Role.Key())
		}
		return EncodeSuspendedRole(s)
	})
}
