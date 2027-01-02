// Package signkey judges a slice's note of a sign of a loss: which store the note is about, and
// whether what one server shows proves the noted message. It is pure and has no NATS dependency, so
// that the operator's command can use it without the service.
package signkey

import (
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/catchup/listentry"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// EndedAge is the age from which a message below its store's first number has ended by age: the 72
// hours for which the stores keep every message, less an hour for the clocks.
const EndedAge = 71 * time.Hour

// Subject is the subject of slice's note in the stream of native.FanoutBucket.
func Subject(slice int) (string, error) {
	key, err := native.FanoutSignKey(slice)
	if err != nil {
		return "", err
	}
	return "$KV." + native.FanoutBucket + "." + key, nil
}

// Store is the store that a note is about.
type Store int

const (
	// Unsettled is a store identity of which nothing proves whether it counts.
	Unsettled Store = iota
	// Earlier is an identity that a store had before the present one: its note counts for nothing.
	Earlier
	// Log is the present log.
	Log
	// Mailboxes is the present mailboxes.
	Mailboxes
)

// Identities is what the hub shows of its stores' present identities. LogStream is the log's stream
// id. The other three are of the newest session copy: the complete identities under which fan-out
// wrote it, and when the mailboxes stored it. They are zero where the mailboxes hold none.
type Identities struct {
	LogStream string
	LogID     string
	MailboxID string
	CopiedAt  time.Time
}

// StoreOf says which store note is about; notedAt is when the bucket stored the note. Every slice
// stops while a note under a present identity stands, so a copy that is newer than the note and names
// neither of its identities proves the note an earlier one's. A copy from before the note proves
// nothing against it.
func (i Identities) StoreOf(note native.FanoutSign, notedAt time.Time) Store {
	copied := StreamOf(i.LogID) == i.LogStream && i.MailboxID != ""
	switch {
	case copied && note.Store == i.LogID:
		return Log
	case copied && note.Store == i.MailboxID:
		return Mailboxes
	case copied && i.CopiedAt.After(notedAt):
		return Earlier
	case StreamOf(note.Store) == i.LogStream:
		return Log
	case copied && StreamOf(note.Store) == StreamOf(i.MailboxID):
		return Mailboxes
	}
	return Unsettled
}

// StreamOf is the part of a store identity that its stream carries.
func StreamOf(storeID string) string {
	stream, _, _ := strings.Cut(storeID, ".")
	return stream
}

// Message is a stored message, with the time at which its store took it.
type Message struct {
	Subject  string
	Header   map[string][]string
	Data     []byte
	StoredAt time.Time
}

// Shown is what one server shows of a note while it leads the note's stream. Standing is the message
// at the noted number, nil for none. First is the number of the store's first message, 0 for a store
// that shows none. At is the hub's clock, by which the age counts. Start and Sum are for the note of a
// stored place alone: the message at the note's LookSeq, nil for none, and the Sum of every message
// that stands above LookSeq and up to Seq.
type Shown struct {
	Standing *Message
	First    uint64
	At       time.Time
	Start    *Message
	Sum      Sum
}

// Answer is what one server's showing says of a note. Its zero value says nothing.
type Answer int

const (
	// Unknown proves nothing.
	Unknown Answer = iota
	// Right is the noted message at its number.
	Right
	// Wrong is another message at the number, or none that age explains.
	Wrong
	// EndedByAge is a number that the store passed when its message was old enough.
	EndedByAge
)

// String is the answer in words, for the command's report.
func (a Answer) String() string {
	return [...]string{"unknown", "the right message", "not the right message", "ended by age"}[a]
}

// Judge judges what one server shows of note, whose store is Log or Mailboxes. Stored times count in whole
// milliseconds. The note of a stored place is Right only where the time at its start, the time at its number
// and the sum between them all agree. A mailbox entry counts by its id alone, since the writer of its note
// knows only its own clock, and a list entry by its write id, since its time can come from the session's record.
func Judge(store Store, note native.FanoutSign, shown Shown) Answer {
	switch {
	case note.LookSum != "":
		return judgePlace(note, shown)
	case shown.Standing == nil:
		return absent(note.Seq, note.StoredAt, shown)
	case isNoted(store, note, *shown.Standing):
		return Right
	}
	return Wrong
}

func judgePlace(note native.FanoutSign, shown Shown) Answer {
	start, place := Right, stands(shown.Standing, note.Seq, note.StoredAt, shown)
	if note.LookAt != 0 {
		start = stands(shown.Start, note.LookSeq, note.LookAt, shown)
	}
	switch {
	case start == Wrong || place == Wrong:
		return Wrong
	case start == Unknown || place == Unknown:
		return Unknown
	case place == EndedByAge || shown.First > note.LookSeq+1:
		return EndedByAge
	case shown.Sum.String() != note.LookSum:
		return Wrong
	}
	return Right
}

func stands(standing *Message, seq, storedAt uint64, shown Shown) Answer {
	switch {
	case standing == nil:
		return absent(seq, storedAt, shown)
	case standing.isStoredAt(storedAt):
		return Right
	}
	return Wrong
}

func absent(seq, storedAt uint64, shown Shown) Answer {
	switch {
	case shown.At.Sub(time.UnixMilli(int64(storedAt))) < EndedAge:
		return Wrong
	case shown.First == 0:
		return Unknown
	case seq < shown.First:
		return EndedByAge
	}
	return Wrong
}

func (m Message) isStoredAt(at uint64) bool { return m.StoredAt.UnixMilli() == int64(at) }

func isNoted(store Store, note native.FanoutSign, standing Message) bool {
	switch {
	case store == Mailboxes:
		return isNotedCopy(note, standing)
	case note.WriteID != "":
		return listentry.WriteOf(standing.Subject, standing.Header) == note.WriteID
	case !standing.isStoredAt(note.StoredAt):
		return false
	case note.PublicationDigest == "":
		return true
	}
	publication, _ := native.SourcePublicationID(only(standing.Header, native.HeaderNatsMsgID), note.Store, note.Seq)
	digest, err := native.ComputePublicationDigest(native.StatedSender(standing.Data), publication, standing.Subject)
	return err == nil && digest.String() == note.PublicationDigest
}

// isNotedCopy takes the message's id as well as its publication digest, since a gap entry and a
// project_removed word have no publication digest.
func isNotedCopy(note native.FanoutSign, standing Message) bool {
	if only(standing.Header, native.HeaderMessageID) == note.PublicationDigest {
		return true
	}
	body, err := native.DecodeCopyBody(only(standing.Header, native.HeaderKind), standing.Data)
	return err == nil && body.PublicationDigest == note.PublicationDigest
}

func only(header map[string][]string, name string) string {
	if values := header[name]; len(values) > 0 {
		return values[0]
	}
	return ""
}
