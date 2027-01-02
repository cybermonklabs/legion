package serviceside

import (
	"cmp"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nats-io/nats.go"
	"golang.org/x/sync/errgroup"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/rolemove"
	"github.com/sjawhar/envoy/internal/rolemove/atleader"
	"github.com/sjawhar/envoy/internal/rolerecord"
	"github.com/sjawhar/envoy/rolelease"
	"github.com/sjawhar/envoy/topology"
)

// idHeader has the id that the sender gave to a message that a mover copied. The text of one that was never an envelope
// names another id, or none.
const idHeader = "Envoy-Role-Message-Id"

// lowestSequence is the number of a copy that nobody can read, since its own is unknown. An end that names a lower
// number still counts for the copy (rolelease.Outcome.EndFor).
const lowestSequence = 1

type mailRead struct {
	cutoff     rolemove.CutoffRead
	position   rolemove.Position
	messages   []rolemove.Message
	unreadable []rolemove.Unreadable
}

func cutoffsIn(number topology.RoleMailStream, group contracts.CutoffGroup) string {
	return contracts.RoleMailboxCutoffFilter(uint64(number), group, uint64(number))
}

func copyIn(number topology.RoleMailStream, subject string) (role rolelease.Role, id string, ok bool) {
	name, under := strings.CutPrefix(subject, number.Prefix())
	parts := strings.Split(name, ".")
	if !under || len(parts) != 3 || contracts.IsRoleMailboxCutoff(subject) {
		return role, "", false
	}
	role, err := rolelease.NewRole(parts[0], parts[1])
	return role, parts[2], err == nil && topology.RoleMailStreamOf(role.Project, role.Name) == number
}

func (s *Side) readMail(ctx context.Context, number topology.RoleMailStream, q question) (read mailRead, err error) {
	shelf := s.mail[number]
	at := rolemove.Store{Kind: rolemove.StoreMailbox, Number: uint8(number)}
	cutoffs := cutoffsIn(number, s.group)
	ours := func(subject string) bool { return bus.SubjectContains(cutoffs, subject) }
	listed, lost, err := shelf.catchUp(ctx, func() bool {
		if q.after[at] == 0 {
			return true
		}
		for subject, values := range shelf.held {
			if ours(subject) && values[0].Seq >= q.after[at] {
				return true
			}
		}
		return false
	})
	if err != nil {
		return read, err
	}
	mailbox := listed.Metadata[bus.StreamIDMetadataKey]
	if mailbox == "" {
		return read, fmt.Errorf("the stream %s has no identity", shelf.from.Name)
	}
	read.cutoff = rolemove.CutoffRead{Store: at, Keeps: 1}
	read.position = rolemove.Position{Store: at, Sequence: shelf.last, At: shelf.lastAt}
	for subject, values := range shelf.held {
		f := values[0]
		if ours(subject) {
			read.cutoff.Values = append(read.cutoff.Values, cutoffValue(f))
			continue
		}
		role, id, ok := copyIn(number, subject)
		if !ok || !q.asks(role) {
			continue
		}
		m, ours, err := s.message(f, role, id)
		if err != nil {
			return read, err
		}
		if !ours {
			continue
		}
		m.Store, m.Mailbox = at, mailbox
		read.messages = append(read.messages, m)
	}
	for _, subject := range lost {
		role, id, ok := copyIn(number, subject)
		switch {
		case ours(subject):
			return read, fmt.Errorf("the leader of %s lists the cutoff %s and cannot read it", shelf.from.Name, subject)
		case ok && q.asks(role):
			read.unreadable = append(read.unreadable, rolemove.Unreadable{Role: role, StoredID: id, Store: at, Sequence: lowestSequence, Subject: subject})
		}
	}
	slices.SortFunc(read.cutoff.Values, func(a, b rolemove.CutoffValue) int { return cmp.Compare(a.Revision, b.Revision) })
	read.position.Read = len(read.messages)
	read.position.Listed = len(read.messages) + len(read.unreadable)
	return read, s.outcomes(ctx, mailbox, read)
}

// cutoffValue reads a cutoff as the role service does: each one of a mover was written on a condition, and a text of the
// server that somebody aimed at the subject was not.
func cutoffValue(f atleader.Found) rolemove.CutoffValue {
	said := contracts.ReadCutoff(f.Data)
	if f.Header.Get(nats.ExpectedLastSubjSeqHdr) == "" {
		said = contracts.CutoffRecord{}
	}
	return rolemove.CutoffValue{Number: said.Number, Revision: f.Seq, At: f.At, Foreign: !said.Ours, Subject: f.Subject}
}

func (s *Side) message(f atleader.Found, role rolelease.Role, id string) (m rolemove.Message, ours bool, err error) {
	meta := map[string]string{}
	for name := range f.Header {
		meta[name] = f.Header.Get(name)
	}
	record, ours, err := rolerecord.OfMeta(meta)
	if !ours {
		return m, false, nil
	}
	if err != nil {
		return m, true, fmt.Errorf("the copy %s for the role %s: %w", id, role.Key(), err)
	}
	if record.From.Kind == rolelease.CallerDispatch && s.dispatch == "" {
		return m, true, fmt.Errorf("the copy %s for the role %s is from Dispatch, and the options say that this stack has none", id, role.Key())
	}
	m = rolemove.Message{Role: role, First: f.At, Record: record, StoredID: id, Subject: f.Subject, Sequence: f.Seq, At: f.At, Frame: f.Data}
	if millis, err := strconv.ParseInt(f.Header.Get(bus.KeptSinceHeader), 10, 64); err == nil && millis > 0 {
		m.First = time.UnixMilli(millis)
	}
	if named, err := base64.StdEncoding.DecodeString(f.Header.Get(idHeader)); err == nil && len(named) > 0 {
		m.ID = string(named)
		return m, true, nil
	}
	item, err := rolerecord.Text(f.Data)
	if err == nil && item.DedupeKey == "" {
		err = errors.New("it names no id")
	}
	if err != nil {
		return m, true, fmt.Errorf("the text of the copy %s for the role %s: %w", id, role.Key(), err)
	}
	m.ID = item.DedupeKey
	return m, true, nil
}

// outcomes asks for the outcome of each message, since the service can end one at any moment before the stop.
func (s *Side) outcomes(ctx context.Context, mailbox string, read mailRead) error {
	asks, ctx := errgroup.WithContext(ctx)
	asks.SetLimit(atOnce)
	for i := range read.messages {
		asks.Go(func() error {
			noted, err := s.outcome(ctx, read.messages[i].StoredID)
			read.messages[i].Outcome = noted.outcome
			return err
		})
	}
	for i := range read.unreadable {
		asks.Go(func() error {
			u := &read.unreadable[i]
			noted, err := s.outcome(ctx, u.StoredID)
			u.Ended = noted.outcome.EndedIn(mailbox)
			if noted.outcome != nil && noted.outcome.Sent != nil {
				u.ID, u.From = noted.outcome.Sent.DedupeKey, noted.outcome.Sent.From.Session
			}
			return err
		})
	}
	return asks.Wait()
}

type noted struct {
	outcome  *rolelease.Outcome
	revision uint64
	at       time.Time
	spoiled  bool
}

// outcome is what the service noted of a send. One that nobody can read counts as none: its message goes along then and
// can come twice, and else the group would stand still until the value is gone.
func (s *Side) outcome(ctx context.Context, id string) (noted, error) {
	subject := outcomeSubjects + id
	f, err := s.ended.Last(ctx, subject)
	if atleader.NoMessage(err) {
		listed, err := s.ended.Count(ctx, subject)
		if err != nil {
			return noted{}, err
		}
		return noted{spoiled: listed.Subjects[subject] > 0}, nil
	}
	if err != nil {
		return noted{}, fmt.Errorf("read the outcome of the copy %s: %w", id, err)
	}
	found := noted{revision: f.Seq, at: f.At}
	if deletion(f) {
		return found, nil
	}
	if said, err := rolelease.DecodeOutcome(f.Data); err == nil {
		found.outcome = &said
	}
	return found, nil
}
