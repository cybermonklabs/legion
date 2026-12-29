package rolelease

import (
	"errors"
	"fmt"
	"reflect"
	"strings"
	"time"
)

// SuspendedRole is the key of a role whose holder is suspended. After a loss of the leases it stands for the
// lease. A session that is suspended again gets its key written anew for the new Mark, so that a late delete
// of the old one is refused. EndedAt is when a pass first found that the mark is gone without a word of its end.
type SuspendedRole struct {
	Role      Role
	Session   string
	Process   string
	Principal string
	Owner     string
	Sees      Visibility
	Epoch     uint64
	Mark      string
	EndedAt   time.Time
}

const suspendedPrefix = "suspended."

// SuspendedKeys is the filter of the keys of all suspended roles.
const SuspendedKeys = suspendedPrefix + ">"

// SuspendedKey is where the key of a role stands. There is one for each role, so the key of the
// present holder takes the place of a former one's.
func SuspendedKey(role Role) string { return suspendedPrefix + role.Key() }

// ParseSuspendedKey is the role of a key that SuspendedKeys lists.
func ParseSuspendedKey(key string) (Role, error) {
	return ParseRole(strings.TrimPrefix(key, suspendedPrefix))
}

// TidyKey says what to do with the key of a role, and gives the key to write. It serves the suspend of
// a session, the minute pass and the clean-up. While the holder's mark stands, the key names that mark
// and says what the lease says, or what it said before the lease was lost. A key goes when the lease
// names somebody else or nobody, or one live window after the mark has ended.
func TidyKey(f Facts) (SuspendedRole, Tidy) {
	if h := f.Named(); h != nil && f.Mark.Stands == Yes {
		want := f.keyOf(*h, f.Mark.ID)
		if f.Key != nil && reflect.DeepEqual(*f.Key, want) {
			return want, Keep
		}
		return want, Write
	}
	switch {
	case f.Key == nil:
		return SuspendedRole{}, Keep
	case !f.Lease.None() && (f.Lease.Holder == nil || f.Lease.Holder.Session != f.Key.Session), f.keepsKey() == No:
		return *f.Key, Delete
	case f.Mark.gone() && f.Key.EndedAt.IsZero():
		noted := *f.Key
		noted.EndedAt = f.Now
		return noted, Write
	}
	return *f.Key, Keep
}

func (f Facts) keyOf(h Holder, mark string) SuspendedRole {
	epoch := f.Lease.Epoch
	if f.Lease.None() {
		epoch = f.Key.Epoch
	}
	return SuspendedRole{Role: f.Lease.Role, Session: h.Session, Process: h.Process, Principal: h.Principal, Owner: h.Owner, Sees: h.Sees, Epoch: epoch, Mark: mark}
}

// Kept says that a loss of the leases would leave the role with its holder: its mark stands, so TidyKey has given it
// a key, or its key says what the lease says, under whichever mark, and no end of that mark was noted.
func (f Facts) Kept() bool {
	h := f.Named()
	return h != nil && (f.Mark.Stands == Yes || f.Key != nil && reflect.DeepEqual(*f.Key, f.keyOf(*h, f.Key.Mark)))
}

type suspendedWire struct {
	V         int       `json:"v"`
	Project   string    `json:"project"`
	Role      string    `json:"role"`
	Session   string    `json:"session"`
	Process   string    `json:"process"`
	Principal *string   `json:"principal"`
	Owner     string    `json:"owner"`
	Sees      *[]string `json:"sees"`
	Epoch     uint64    `json:"epoch"`
	Mark      string    `json:"mark"`
	EndedAt   *int64    `json:"mark_ended_at"`
}

func (s SuspendedRole) check() error {
	if _, err := NewRole(s.Role.Project, s.Role.Name); err != nil {
		return err
	}
	if s.Epoch == 0 || s.Epoch > maxEpoch || !markID.MatchString(s.Mark) {
		return fmt.Errorf("epoch %d and mark %q are none", s.Epoch, s.Mark)
	}
	return errors.Join(checkSession(s.Session, s.Process), checkOwner(s.Owner), checkProjects(s.Sees.Projects), checkTimes(s.EndedAt))
}

// EncodeSuspendedRole is the stored text of s.
func EncodeSuspendedRole(s SuspendedRole) ([]byte, error) {
	wire := suspendedWire{
		V: recordVersion, Project: s.Role.Project, Role: s.Role.Name, Session: s.Session, Process: s.Process, Principal: orNull(s.Principal), Owner: s.Owner, Epoch: s.Epoch, Mark: s.Mark, EndedAt: millis(s.EndedAt),
	}
	if s.Sees.Known {
		wire.Sees = &s.Sees.Projects
	}
	return encodeRecord("the key of a suspended role", s.check(), wire)
}

// DecodeSuspendedRole reads the key that stands at SuspendedKey(role). An error is never "no key": the
// role may be held.
func DecodeSuspendedRole(role Role, raw []byte) (SuspendedRole, error) {
	return decodeRecord("the key of the suspended role "+role.Key(), raw, func(wire suspendedWire) SuspendedRole {
		return SuspendedRole{
			Role: Role{Project: wire.Project, Name: wire.Role}, Session: wire.Session, Process: wire.Process, Principal: orZero(wire.Principal), Owner: wire.Owner,
			Sees: Visibility{Known: wire.Sees != nil, Projects: orZero(wire.Sees)}, Epoch: wire.Epoch, Mark: wire.Mark, EndedAt: instant(wire.EndedAt),
		}
	}, func(s SuspendedRole) ([]byte, error) {
		if s.Role != role {
			return nil, fmt.Errorf("it is the key of %s", s.Role.Key())
		}
		return EncodeSuspendedRole(s)
	})
}
