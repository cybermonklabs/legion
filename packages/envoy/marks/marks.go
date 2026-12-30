// Package marks holds the rules on a suspended session's mark that more than one part applies: what a reader concludes
// from the store of marks, when mail waits, which owners set marks, and what an owner does with what it finds. It reads
// no store and no clock.
package marks

import (
	"cmp"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/listenerwire/native"
)

// Standing is what a reader concludes about the mark on a session.
type Standing int

const (
	// Absent is no mark.
	Absent Standing = iota
	// Stands is a mark whose agent is suspended.
	Stands
	// Ended is a mark that its owner, an operator, the session or a move has ended.
	Ended
	// Unknown is a mark that cannot be decoded or that the server cannot read, or a missing one in a
	// store in which its owner has not yet put its marks right.
	Unknown
)

func (s Standing) String() string {
	switch s {
	case Absent:
		return "absent"
	case Stands:
		return "stands"
	case Ended:
		return "ended"
	case Unknown:
		return "unknown"
	default:
		return fmt.Sprintf("Standing(%d)", int(s))
	}
}

// Counts reports whether the session keeps its roles and its list of topics. An unknown mark counts,
// since after a loss of the store the owner may still have the agent suspended.
func (s Standing) Counts() bool { return s == Stands || s == Unknown }

// Judge concludes from one reading of the store of marks under the owner that the session's checked
// token names, empty for a session without one. store is the store's identity, and complete and mark
// are the stored values, nil where the key is missing. The reader has read complete before mark,
// both at the store's leader and on one connection. It returns the mark beside the conclusion, the
// zero Mark where there is none that it can decode.
//
// A mark that is there says itself whether it stands, also in a store that started empty after a
// loss, since that store holds no older value. owners decides only about a missing one. A value that
// this release cannot decode may be a later release's, so it never reads as a missing mark, and as a
// complete it names no store.
func Judge(owners Owners, owner, store string, complete, mark []byte) (Standing, native.Mark) {
	if owner == "" {
		return Absent, native.Mark{}
	}
	if mark != nil {
		m, err := native.DecodeMark(mark)
		switch {
		case err != nil:
			return Unknown, native.Mark{}
		case m.State == native.MarkStateStands:
			return Stands, m
		default:
			return Ended, m
		}
	}
	if owners.Has(owner) {
		if !IsCompleteIn(store, complete) {
			return Unknown, native.Mark{}
		}
	}
	return Absent, native.Mark{}
}

// IsCompleteIn reports whether complete, the stored value or nil, says that the owner has put its marks
// right in the store with this identity.
func IsCompleteIn(store string, complete []byte) bool {
	c, err := native.DecodeComplete(complete)
	return err == nil && c.Store == store
}

// Copy names one copy: its number, and the identity of the mailbox that numbers it. The zero Copy is
// a copy or a place that does not exist.
type Copy struct {
	Number  uint64
	Mailbox string
}

// Waits reports whether mail waits for a session: its mailbox still holds newest, the session's
// newest copy, and newest is above place, the copy up to which the session has handled its mail.
// firstHeld is the oldest copy that the mailbox holds. A place, or a newest copy, that names a
// mailbox other than firstHeld's is one of a lost mailbox, and then mail always waits, since nobody
// can say what was lost.
func Waits(newest, place, firstHeld Copy) bool {
	for _, known := range []Copy{newest, place} {
		if known != (Copy{}) && known.Mailbox != firstHeld.Mailbox {
			return true
		}
	}
	return newest.Number > place.Number && newest.Number >= firstHeld.Number
}

// Ends reports whether what the store of marks holds under the key of a session ends the mark with id. complete and mark
// are the stored values, or nil, and store is the identity of that store.
//
// Only an end that names id does, since no id is used twice. Everything else says nothing about it: another mark or its
// end, or no value at all, which is also what servers show that have lost the last write of a key. So a service keeps
// its answer to a mark until Ends says that the mark is over. Until then the mark counts as standing for that answer,
// and mail that comes turns it to "mail waits". A mark with another id gets no answer meanwhile: its owner starts no
// suspend before both answers to the last one are gone, and one that it writes again after a loss starts its agent
// without an answer.
//
// Where an operator says that the owner is gone (native.Complete.IsOwnerGone), each mark of that owner is over that
// does not stand. A caller whose server cannot read the value of the key does not ask.
func Ends(id, store string, complete, mark []byte) bool {
	if mark != nil {
		found, err := native.DecodeMark(mark)
		if err != nil || found.State == native.MarkStateStands {
			return false
		}
		if found.ID == id {
			return true
		}
	}
	return IsOwnerGoneIn(store, complete)
}

// IsOwnerGoneIn reports whether complete, the stored value or nil, says for this store that the owner never comes back.
// Each mark of that owner that does not stand is over then (Ends).
func IsOwnerGoneIn(store string, complete []byte) bool {
	written, err := native.DecodeComplete(complete)
	return err == nil && written.IsOwnerGone && store != "" && written.Store == store
}

// MayOwnerBeGoneIn reports whether complete says that (IsOwnerGoneIn), or can say it, since nobody can decode it. While it
// does, a service writes no first "nothing waits", so that no agent of an owner that runs after all freezes: the servers can
// lose its mark, and then both answers go (Ends). An answer that is there stays. A caller whose server cannot read the value
// of the key writes none either.
func MayOwnerBeGoneIn(store string, complete []byte) bool {
	_, err := native.DecodeComplete(complete)
	return complete != nil && err != nil || IsOwnerGoneIn(store, complete)
}

// AnswerID is the id of the mark that a stored answer is about, empty where it carries none. It asks for nothing else in the
// value, since a decoder refuses each form that a later release may write: such an answer still goes only with the end of its
// mark (Ends), also in a service that cannot read it. So each later form keeps its id at the top of the object.
func AnswerID(stored []byte) string {
	var fields map[string]json.RawMessage
	var id string
	if json.Unmarshal(stored, &fields) != nil || json.Unmarshal(fields["id"], &id) != nil {
		return ""
	}
	if digits, err := hex.DecodeString(id); err != nil || len(digits) != 16 || strings.ToLower(id) != id {
		return ""
	}
	return id
}

// AnsweredMark reads what is stored under the key of an answer of kind. isLeft says that the owner cannot suspend the
// agent again yet, and keeps its record: an answer is there, and id is the mark that it is about (AnswerID), or empty where
// the value names none. The role service writes a "nothing waits" under native.UndecodableMarkID before it knows of a mark,
// and removes that by itself. Under fan-out's key that id is damage.
func AnsweredMark(kind string, stored []byte) (id string, isLeft bool) {
	if stored == nil {
		return "", false
	}
	if id = AnswerID(stored); id != native.UndecodableMarkID {
		return id, true
	}
	answer, err := native.DecodeAnswer(stored)
	return "", kind != native.MarkKindRoles || err != nil || answer != (native.Answer{ID: native.UndecodableMarkID, State: native.AnswerStateNone})
}

// DecodeAnswer decodes the stored answer of kind. One of fan-out's names a mark, and "nothing waits" also the copy up to
// which that holds: nobody may freeze an agent without it.
func DecodeAnswer(kind string, stored []byte) (native.Answer, error) {
	answer, err := native.DecodeAnswer(stored)
	switch {
	case err != nil || kind != native.MarkKindMail:
		return answer, err
	case answer.ID == native.UndecodableMarkID:
		return native.Answer{}, errors.New("marks: the answer about mail names no mark")
	case answer.State == native.AnswerStateNone && answer.UpTo == nil:
		return native.Answer{}, errors.New("marks: the answer about mail names no copy up to which nothing waits")
	}
	return answer, nil
}

// Left is what one look has found under the keys of a session's two answers.
type Left struct{ Mail, Roles Found }

// Equal reports whether two looks have found the same.
func (l Left) Equal(other Left) bool { return l.Mail.Equal(other.Mail) && l.Roles.Equal(other.Roles) }

// IsNone reports whether a look has found no answer to a mark.
func (l Left) IsNone() bool {
	return !l.Mail.isAnswer(native.MarkKindMail) && !l.Roles.isAnswer(native.MarkKindRoles)
}

func (f Found) isAnswer(kind string) bool {
	_, isLeft := AnsweredMark(kind, f.Data)
	return isLeft
}

// Drain is what a look at both answers says (Left.Judge).
type Drain int

const (
	// DrainAgain is a second look after SecondLookAfter: the keys show no answer, or none to the mark whose end is there.
	DrainAgain Drain = iota
	// DrainLeft is an answer that is left.
	DrainLeft
	// DrainDone is none.
	DrainDone
)

// Judge judges whether both answers to a session's marks are gone. An owner asks before the first mark of a suspend, and
// before an agent whose mark is over is at rest. before is the look at least SecondLookAfter ago for which it was told
// DrainAgain, else nil. Only a second look that finds the same proves it. A server that is behind shows no answer yet, or
// the removal of an earlier one, and one that cannot read an answer shows a key that never held any.
//
// owed is the mark whose end the owner has written, empty for none. An answer to it is proven gone in the same way, also
// where one to another mark is left: the end of that other one would take the place of an end that its service still needs.
func (l Left) Judge(before *Left, owed string) Drain {
	mail, isMailLeft := AnsweredMark(native.MarkKindMail, l.Mail.Data)
	roles, isRolesLeft := AnsweredMark(native.MarkKindRoles, l.Roles.Data)
	isLeft, isSame := isMailLeft || isRolesLeft, before != nil && l.Equal(*before)
	switch {
	case isLeft && (isSame || owed != "" && (mail == owed || roles == owed)):
		return DrainLeft
	case isSame:
		return DrainDone
	default:
		return DrainAgain
	}
}

// MarkID is a mark that an answer is left of: the first of ids that one is of, else any. It is empty where no answer
// names its mark.
func (l Left) MarkID(ids ...string) string {
	mail, _ := AnsweredMark(native.MarkKindMail, l.Mail.Data)
	roles, _ := AnsweredMark(native.MarkKindRoles, l.Roles.Data)
	for _, id := range ids {
		if id != "" && (id == mail || id == roles) {
			return id
		}
	}
	return cmp.Or(mail, roles)
}

// NewID returns the id of a new mark from random, which never fails. It is never native.UndecodableMarkID.
func NewID(random io.Reader) string {
	id := make([]byte, 16)
	for {
		if _, err := io.ReadFull(random, id); err != nil {
			panic(fmt.Sprintf("marks: read a random id: %v", err))
		}
		if text := hex.EncodeToString(id); text != native.UndecodableMarkID {
			return text
		}
	}
}

// Owners is the owners that set marks on a stack: the parsed value of ENVOY_MARK_OWNERS.
type Owners map[string]struct{}

// ParseOwners reads the owner tokens of ENVOY_MARK_OWNERS, separated by commas. The empty value names
// no owner.
func ParseOwners(value string) (Owners, error) {
	owners := Owners{}
	if value == "" {
		return owners, nil
	}
	for _, owner := range strings.Split(value, ",") {
		if _, err := native.CompleteKey(owner); err != nil {
			return nil, fmt.Errorf("marks: %q is no owner token", owner)
		}
		if owners.Has(owner) {
			return nil, fmt.Errorf("marks: owner %s is named two times", owner)
		}
		owners[owner] = struct{}{}
	}
	return owners, nil
}

// Has reports whether owner sets marks on the stack.
func (o Owners) Has(owner string) bool {
	_, ok := o[owner]
	return ok
}

// Sorted returns the owners in the order of their names, for a caller that keeps the list or compares two of them.
func (o Owners) Sorted() []string { return slices.Sorted(maps.Keys(o)) }
