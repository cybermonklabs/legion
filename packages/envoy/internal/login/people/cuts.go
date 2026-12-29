package people

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cipher/ends"
	"github.com/sjawhar/envoy/internal/cipher/logindb"
	"github.com/sjawhar/envoy/internal/fold"
	"github.com/sjawhar/envoy/internal/login/people/rights"
)

// IsCutKind reports whether a row of kind names a loss in Dispatch's list, or the loss of the contact with
// Dispatch. Such a row names an event and no record that has ended.
func IsCutKind(kind string) bool {
	switch kind {
	case KindHold, KindMember, KindProject, KindPreparation, KindReconcile, KindContact:
		return true
	}
	return false
}

// Authority is a session's stored list: the label of each connection that it let in is made of ID, and
// Subject is what it let them in with.
type Authority struct {
	Session string
	ID      string
	Subject rights.Subject
}

// Path is a session's stored path on which the listener, and not the hub, holds the session to its
// projects. The label of each connection by it is made of ID.
type Path struct {
	Session string
	ID      string
	Member  rights.Member
}

// Authorities are the stored lists and those paths.
type Authorities struct {
	Held   []Authority
	Legacy []Path
}

// AuthorityReader reads the Authorities in the transaction that has read the applied list, so that all are
// of one moment.
type AuthorityReader func(ctx context.Context, tx pgx.Tx) (Authorities, error)

// Resolved is one open row with the connections that still act on what it says is lost: Holds says so of
// the connection of user that carries labels.
type Resolved struct {
	Row   ends.Row
	Holds func(user string, labels []string) bool
}

// Resolution is the open rows as one state of the applied list judges them.
type Resolution struct {
	Rows  []Resolved
	hash  string
	epoch int64
}

type resolving struct {
	now             State
	held            map[string]*admittedAuthority
	legacy          map[string]string
	onHold, limited map[string]bool
	label           func(kind, id string) string
}

// Resolve answers those of rows that IsCutKind, each with its connections.
//
// A row names an event, and a person can have the right again while it is open. So a connection is judged
// by the list that is applied now, and the row says only what to judge: the person of a hold or of a
// membership, the project, or every right at once.
//
// A connection is known by the label of its list. Its list says what it holds only while the session's
// stored list still has that id. Each other connection counts as one with every project and as a full
// member's, on a path that is not the listener's unless the label of its path says so.
//
// Where no applied list counts, Resolve answers why, and the rows stay open: nothing then says whose right
// stands.
func (s Store) Resolve(ctx context.Context, rows []ends.Row, access *Access, read AuthorityReader, label func(kind, id string) string) (Resolution, error) {
	var now State
	var authorities Authorities
	err := logindb.InTx(ctx, s.Pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) (bool, error) {
		reading := access.Reading()
		if err := tx.QueryRow(ctx, SelectReading(s.Schema, "$1"), reading.Known()).Scan(reading.Into()...); err != nil {
			return false, unread(err)
		}
		now = *reading.State()
		switch {
		case now.Unread != nil:
			return false, now.Unread
		case now.Hash == "":
			return false, rights.ErrNoList
		}
		var err error
		authorities, err = read(ctx, tx)
		return false, err
	})
	if err != nil {
		return Resolution{}, fmt.Errorf("people: resolve the losses of Dispatch's access list: %w", err)
	}
	r := resolving{
		now: now, held: make(map[string]*admittedAuthority, len(authorities.Held)), legacy: make(map[string]string, len(authorities.Legacy)),
		onHold: map[string]bool{}, limited: map[string]bool{}, label: label,
	}
	held := make([]admittedAuthority, len(authorities.Held))
	for i := range authorities.Held {
		one := &authorities.Held[i]
		held[i] = admittedAuthority{user: "session/" + one.Session, subject: one.Subject}
		r.held[label("list", one.ID)] = &held[i]
	}
	for _, path := range authorities.Legacy {
		r.legacy[label("path", path.ID)] = "session/" + path.Session
	}
	for _, person := range now.Source.List.OnHold {
		r.onHold[label("person", person)] = true
	}
	for _, person := range now.Source.List.Limited {
		r.limited[label("person", person)] = true
	}
	resolved := Resolution{hash: now.Hash, epoch: now.Epoch}
	for _, row := range rows {
		if IsCutKind(row.Kind) {
			resolved.Rows = append(resolved.Rows, Resolved{Row: row, Holds: r.lost(row)})
		}
	}
	return resolved, nil
}

type admittedAuthority struct {
	user    string
	subject rights.Subject
}

type connection struct {
	list            *admittedAuthority
	oldPath         bool
	onHold, limited bool
}

func (r resolving) connection(user string, labels []string) connection {
	var c connection
	for _, label := range labels {
		if held, known := r.held[label]; known && user == held.user {
			c.list = held
		}
		c.oldPath = c.oldPath || r.legacy[label] == user
		c.onHold = c.onHold || r.onHold[label]
		c.limited = c.limited || r.limited[label]
	}
	return c
}

func (r resolving) losses(subject rights.Subject) rights.Loss {
	return rights.View{}.Losses(r.now.Source.Rights, subject)
}

func (r resolving) lost(row ends.Row) func(user string, labels []string) bool {
	switch row.Kind {
	case KindHold:
		return r.ofPerson(row.Record, r.onHold, func(connection) bool { return true })
	case KindMember:
		return r.ofPerson(row.Record, r.limited, func(c connection) bool { return c.list == nil || c.list.subject.Member != rights.MemberLimited })
	case KindContact:
		lost := !r.now.Usable && row.Record == strconv.FormatInt(r.now.Epoch, 10)
		return func(user string, labels []string) bool {
			switch c := r.connection(user, labels); {
			case !lost:
				return false
			case c.list != nil:
				return r.now.Source.Rights.Dependent(c.list.subject)
			default:
				return !c.oldPath || c.limited || c.onHold
			}
		}
	case KindReconcile:
		return func(user string, labels []string) bool {
			switch c := r.connection(user, labels); {
			case c.list != nil:
				return r.losses(c.list.subject).Any()
			default:
				return !c.oldPath || c.onHold
			}
		}
	}
	project, _, _ := strings.Cut(row.Record, " ")
	named := map[string]bool{}
	for i := range r.now.Source.List.Projects {
		if one := &r.now.Source.List.Projects[i]; one.Key == project {
			for _, person := range one.Named {
				named[r.label("person", person)] = r.now.Source.List.Sees(person, project)
			}
		}
	}
	return func(user string, labels []string) bool {
		switch c := r.connection(user, labels); {
		case c.oldPath:
			return false
		case c.list == nil:
			return !slices.ContainsFunc(labels, func(label string) bool { return named[label] })
		case !slices.Contains(c.list.subject.Granted, project):
			return false
		default:
			subject := c.list.subject
			subject.Granted, subject.Member = []string{project}, rights.MemberUnknown
			return r.losses(subject).Any()
		}
	}
}

func (r resolving) ofPerson(person string, stands map[string]bool, belongs func(connection) bool) func(user string, labels []string) bool {
	label := r.label("person", person)
	if !stands[label] {
		return func(string, []string) bool { return false }
	}
	return func(user string, labels []string) bool {
		c := r.connection(user, labels)
		theirs := slices.Contains(labels, label) || c.list != nil && fold.EqualASCII(c.list.subject.Person, person)
		return theirs && belongs(c)
	}
}

// FinishCuts closes those of the rows numbers that resolved has, once each server of the hub has answered
// that it holds none of their connections. That says something only of the rights by which they were
// looked for, so with another list or another contact the rows stay open, and the next look asks again.
// It changes no session's list, and lets no sign-in in.
func (s Store) FinishCuts(ctx context.Context, resolved Resolution, numbers []int64) error {
	var own []int64
	for _, row := range resolved.Rows {
		if slices.Contains(numbers, row.Row.Number) {
			own = append(own, row.Row.Number)
		}
	}
	if len(own) == 0 {
		return nil
	}
	return logindb.InTx(ctx, s.Pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) (bool, error) {
		var same bool
		err := tx.QueryRow(ctx, `select `+countedHash+` = $1 and epoch = $2 from `+s.table()+` for share`, resolved.hash, resolved.epoch).Scan(&same)
		if errors.Is(err, pgx.ErrNoRows) || err == nil && !same {
			return false, nil
		}
		if err != nil {
			return false, unread(err)
		}
		return true, ends.Store{Schema: s.Schema}.FinishIn(ctx, tx, own)
	})
}
