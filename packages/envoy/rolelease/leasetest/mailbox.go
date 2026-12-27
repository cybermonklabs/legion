package leasetest

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
)

// DuplicateWindow is the fake mailbox's duplicate window, the 72 hours of ENVOY_MAILBOXES.
const DuplicateWindow = 72 * time.Hour

// MailboxCut is a copy of a fake mailbox at one moment, which Restore serves.
type MailboxCut struct {
	copies  map[uint64]rolelease.MailboxCopy
	lastSeq uint64
}

type storedID struct {
	sequence uint64
	storedAt time.Time
}

// Mailbox is a fake stream of copies. It stores each publication at the next sequence with the
// stored time that NextStoredAt names, or the bubble's clock, so stored times can fall as
// sequences rise. It holds expected-last-subject-sequence conditions, answers a message id seen
// within DuplicateWindow as a duplicate, also once its copy was deleted, refuses a send's copy at or after its stop time, and
// refuses every publication past a positive byte limit.
type Mailbox struct {
	mu            sync.Mutex
	name          string
	journal       *Journal
	streamID      string
	maxBytes      int64
	lastSeq       uint64
	copies        map[uint64]rolelease.MailboxCopy
	ids           map[string]storedID
	nextStoredAt  *time.Time
	duplicateOnce []uint64
	loseNext      int
}

// NewMailbox returns an empty stream named name with stream identity streamID that records its
// landed publications in journal, which can be nil.
func NewMailbox(name, streamID string, journal *Journal) *Mailbox {
	return &Mailbox{name: name, journal: journal, streamID: streamID, copies: map[uint64]rolelease.MailboxCopy{}, ids: map[string]storedID{}}
}

// CopyBytes is the stored size that a fake mailbox counts for a copy.
func CopyBytes(c rolelease.MailboxCopy) int64 {
	n := len(c.Subject) + len(c.Body)
	for _, h := range c.Headers {
		n += len(h.Name) + len(h.Value) + len(": \r\n")
	}
	return int64(n)
}

// SetMaxBytes sets the byte limit; 0 sets none.
func (m *Mailbox) SetMaxBytes(n int64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.maxBytes = n
}

// StoredBytes returns the bytes that the stored copies hold.
func (m *Mailbox) StoredBytes() int64 {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.storedLocked()
}

func (m *Mailbox) storedLocked() int64 {
	var n int64
	for _, c := range m.copies {
		n += CopyBytes(c)
	}
	return n
}

// NextStoredAt sets the stored time of the next copy that the mailbox stores.
func (m *Mailbox) NextStoredAt(t time.Time) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.nextStoredAt = &t
}

// DuplicateOnce answers the next publication as a duplicate of the copy at seq and stores
// nothing, whatever that copy holds.
func (m *Mailbox) DuplicateOnce(seq uint64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.duplicateOnce = append(m.duplicateOnce, seq)
}

// LoseNextAnswer stores the next publication and answers it ErrAnswerLost.
func (m *Mailbox) LoseNextAnswer() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.loseNext++
}

// Delete removes the copy at seq, as a delete under a retention descriptor does.
func (m *Mailbox) Delete(seq uint64) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.copies[seq]; !ok {
		return fmt.Errorf("%w: no copy at sequence %d", rolelease.ErrNotFound, seq)
	}
	delete(m.copies, seq)
	return nil
}

// Lose is the loss of the copy at seq with the part of the stream that held it: a stream that never
// had the copy holds no message id of it either.
func (m *Mailbox) Lose(seq uint64) error {
	if err := m.Delete(seq); err != nil {
		return err
	}
	m.Restart()
	return nil
}

// Restart restarts the server, which reads its message ids back from the copies that are stored: the
// id of a deleted copy is free again.
func (m *Mailbox) Restart() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.readIDs()
}

func (m *Mailbox) readIDs() {
	m.ids = map[string]storedID{}
	for _, seq := range slices.Sorted(maps.Keys(m.copies)) {
		if c := m.copies[seq]; c.MsgID != "" {
			m.ids[c.MsgID] = storedID{sequence: seq, storedAt: c.StoredAt}
		}
	}
}

// Stored returns every stored copy in sequence order.
func (m *Mailbox) Stored() []rolelease.MailboxCopy {
	m.mu.Lock()
	defer m.mu.Unlock()
	var copies []rolelease.MailboxCopy
	for _, seq := range slices.Sorted(maps.Keys(m.copies)) {
		copies = append(copies, cloneCopy(m.copies[seq]))
	}
	return copies
}

// Cut returns a copy of the mailbox as it is now.
func (m *Mailbox) Cut() MailboxCut {
	m.mu.Lock()
	defer m.mu.Unlock()
	return MailboxCut{copies: maps.Clone(m.copies), lastSeq: m.lastSeq}
}

// Restore replaces the mailbox's contents with cut under the new stream identity streamID, as a
// restore of a backup into a new stream does: sequences and stored times stay.
func (m *Mailbox) Restore(cut MailboxCut, streamID string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.streamID, m.lastSeq, m.copies = streamID, cut.lastSeq, map[uint64]rolelease.MailboxCopy{}
	for seq, c := range cut.copies {
		c.StreamID = streamID
		m.copies[seq] = c
	}
	m.readIDs()
}

// Recreate empties the mailbox under the new stream identity streamID; its sequences start again.
func (m *Mailbox) Recreate(streamID string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.streamID, m.lastSeq, m.copies, m.ids = streamID, 0, map[uint64]rolelease.MailboxCopy{}, map[string]storedID{}
}

// Info answers the stream identity and its first and last sequences.
func (m *Mailbox) Info(ctx context.Context) (rolelease.MailboxInfo, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	info := rolelease.MailboxInfo{StreamID: m.streamID, LastSequence: m.lastSeq, FirstSequence: m.lastSeq + 1}
	if len(m.copies) > 0 {
		info.FirstSequence = slices.Min(slices.Collect(maps.Keys(m.copies)))
	}
	return info, nil
}

// Get answers the copy at seq, or ErrNotFound.
func (m *Mailbox) Get(ctx context.Context, seq uint64) (rolelease.MailboxCopy, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	c, ok := m.copies[seq]
	if !ok {
		return rolelease.MailboxCopy{}, rolelease.ErrNotFound
	}
	return cloneCopy(c), nil
}

// Copies answers the copies on subject above after, at most limit of them, in sequence order.
func (m *Mailbox) Copies(ctx context.Context, subject string, after uint64, limit int) ([]rolelease.MailboxCopy, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var copies []rolelease.MailboxCopy
	for _, seq := range slices.Sorted(maps.Keys(m.copies)) {
		if c := m.copies[seq]; seq > after && c.Subject == subject && len(copies) < limit {
			copies = append(copies, cloneCopy(c))
		}
	}
	return copies, nil
}

// Publish stores publish, or answers why it stored nothing. A stored gap marker carries no
// publication id: a reader of the stream decodes one from a role copy's wrapper alone.
func (m *Mailbox) Publish(ctx context.Context, publish rolelease.Publish) (rolelease.Published, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	storedAt := time.Now().UTC()
	if m.nextStoredAt != nil {
		storedAt = *m.nextStoredAt
	}
	if len(m.duplicateOnce) > 0 {
		seq := m.duplicateOnce[0]
		m.duplicateOnce = m.duplicateOnce[1:]
		return rolelease.Published{StreamID: m.streamID, Sequence: seq, StoredAt: m.copies[seq].StoredAt, Duplicate: true}, nil
	}
	if held, ok := m.ids[publish.MsgID]; ok && storedAt.Sub(held.storedAt) < DuplicateWindow {
		return rolelease.Published{StreamID: m.streamID, Sequence: held.sequence, StoredAt: held.storedAt, Duplicate: true}, nil
	}
	if publish.Stopped(storedAt) {
		return rolelease.Published{}, fmt.Errorf("%w: stored at %s, stop at %s", rolelease.ErrCopyStopped, storedAt, publish.StopAt)
	}
	if expect := publish.ExpectLastSubjectSequence; expect != nil {
		if last := m.lastOnSubject(publish.Subject); last != *expect {
			return rolelease.Published{}, fmt.Errorf("%w: the last sequence of %s is %d, not %d", rolelease.ErrConditionFailed, publish.Subject, last, *expect)
		}
	}
	c := rolelease.MailboxCopy{
		StreamID: m.streamID, Sequence: m.lastSeq + 1, StoredAt: storedAt, Subject: publish.Subject, MsgID: publish.MsgID,
		PublicationID: publish.PublicationID, Headers: slices.Clone(publish.Headers), Body: slices.Clone(publish.Body),
	}
	for _, h := range publish.Headers {
		switch h.Name {
		case native.HeaderPublicationDigest:
			c.Digest, _ = native.ParsePublicationDigest(h.Value)
		case native.HeaderMarker:
			c.PublicationID = ""
		}
	}
	if m.maxBytes > 0 && m.storedLocked()+CopyBytes(c) > m.maxBytes {
		return rolelease.Published{}, fmt.Errorf("%w: the copy of %d bytes passes the limit of %d", rolelease.ErrStoreFull, CopyBytes(c), m.maxBytes)
	}
	m.nextStoredAt = nil
	m.lastSeq = c.Sequence
	m.copies[c.Sequence] = c
	if c.MsgID != "" {
		m.ids[c.MsgID] = storedID{sequence: c.Sequence, storedAt: c.StoredAt}
	}
	m.journal.land(Landed{Store: m.name, Kinds: []rolelease.WriteKind{publish.Kind}, Class: publish.Class, Subject: c.Subject, MsgID: c.MsgID, Sequence: c.Sequence})
	if m.loseNext > 0 {
		m.loseNext--
		return rolelease.Published{}, rolelease.ErrAnswerLost
	}
	return rolelease.Published{StreamID: m.streamID, Sequence: c.Sequence, StoredAt: storedAt}, nil
}

func (m *Mailbox) lastOnSubject(subject string) uint64 {
	var last uint64
	for seq, c := range m.copies {
		if c.Subject == subject && seq > last {
			last = seq
		}
	}
	return last
}

func cloneCopy(c rolelease.MailboxCopy) rolelease.MailboxCopy {
	c.Headers, c.Body = slices.Clone(c.Headers), slices.Clone(c.Body)
	return c
}
