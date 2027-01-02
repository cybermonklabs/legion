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

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/rolemove"
	"github.com/sjawhar/envoy/internal/rolemove/atleader"
	"github.com/sjawhar/envoy/internal/rolerecord"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
	"github.com/sjawhar/envoy/topology"
)

const idHeader = "Envoy-Role-Message-Id"

const lowestSequence = 1

type mailRead struct {
	mailbox    string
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
	read.mailbox = mailbox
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
			read.unreadable = append(read.unreadable, rolemove.Unreadable{
				Role: role, StoredID: id, Store: at, Sequence: lowestSequence, Subject: subject, LeaderAlone: listed.Servers > 1,
			})
		}
	}
	slices.SortFunc(read.cutoff.Values, func(a, b rolemove.CutoffValue) int { return cmp.Compare(a.Revision, b.Revision) })
	read.position.Read = len(read.messages)
	read.position.Listed = len(read.messages) + len(read.unreadable)
	return read, nil
}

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
		return m, true, fmt.Errorf("the copy %s for the role %s is from Dispatch, and ENVOY_DISPATCH_IDENTITY says that this stack has none. Correct that setting", id, role.Key())
	}
	m = rolemove.Message{Role: role, First: f.At, Record: record, StoredID: id, Subject: f.Subject, Sequence: f.Seq, At: f.At, Frame: f.Data}
	if record.Move > 0 {
		m.Name = f.Header.Get(native.RoleMoveNameHeader)
	}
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

func (s *Side) outcomesOf(ctx context.Context, mail []mailRead, sent []rolemove.Sent) (ended []string, err error) {
	wanted := map[string]bool{}
	for _, read := range mail {
		for _, m := range read.messages {
			wanted[m.StoredID] = true
		}
		for _, u := range read.unreadable {
			wanted[u.StoredID] = true
		}
	}
	for _, name := range sent {
		wanted[name.ID] = true
	}
	if err := s.noted.bringUp(ctx, wanted, s.outcome); err != nil {
		return nil, err
	}
	byName := map[rolemove.Sent]bool{}
	for _, read := range mail {
		for i := range read.messages {
			m := &read.messages[i]
			if m.Outcome = s.noted.known[m.StoredID].outcome; m.Outcome.EndedIn(read.mailbox) {
				byName[rolemove.Sent{Role: m.Role, ID: cmp.Or(m.Name, rolelease.CopyID(m.Record.From, m.ID, m.Role))}] = true
			}
		}
		for i := range read.unreadable {
			u := &read.unreadable[i]
			outcome := s.noted.known[u.StoredID].outcome
			u.Ended = outcome.EndedIn(read.mailbox)
			if outcome != nil && outcome.Sent != nil {
				u.ID, u.From = outcome.Sent.DedupeKey, outcome.Sent.From.Session
			}
		}
	}
	for _, name := range sent {
		mailbox := mail[topology.RoleMailStreamOf(name.Role.Project, name.Role.Name)].mailbox
		if byName[name] || s.noted.known[name.ID].outcome.EndedIn(mailbox) {
			ended = append(ended, name.ID)
		}
	}
	return ended, nil
}

type noted struct {
	outcome  *rolelease.Outcome
	revision uint64
	at       time.Time
	spoiled  bool
}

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
	return notedIn(f), nil
}

func notedIn(f atleader.Found) noted {
	found := noted{revision: f.Seq, at: f.At}
	if deletion(f) {
		return found
	}
	if said, err := rolelease.DecodeOutcome(f.Data); err == nil {
		found.outcome = &said
	}
	return found
}
