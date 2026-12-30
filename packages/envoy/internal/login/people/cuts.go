package people

import (
	"cmp"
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

// IsCutKind distinguishes repeatable rights-loss events from permanently ended credentials.
func IsCutKind(kind string) bool {
	switch kind {
	case KindHold, KindMember, KindProject, KindPreparation, KindReconcile, KindContact:
		return true
	}
	return false
}

// Authority identifies admitted project authority only while its list ID remains current.
// Membership belongs to each connection, not to this shared row.
type Authority struct {
	Session string
	ID      string
	Subject rights.Subject
}

// NoList is the id in the label of a connection whose session holds no list, since its program is too
// old for its session's path. The hub gives it no project's mail, so it is judged by its person alone, as
// on the old path. A stored list's id is 64 hexadecimal digits.
const NoList = "none"

// Path positively identifies listener-held project authority, which project cuts must exclude.
type Path struct {
	Session string
	ID      string
}

// Authorities contains held lists and positively identified legacy paths from one snapshot.
type Authorities struct {
	Held   []Authority
	Legacy []Path
}

// AuthorityReader must use tx so rights, held lists and paths describe one database snapshot.
type AuthorityReader func(context.Context, pgx.Tx) (Authorities, error)

// Resolved binds a distinct event to a pure connection predicate.
type Resolved struct {
	Row   ends.Row
	Holds func(user string, labels []string) bool
}

// Resolution retains the rights/contact proof needed to finish only its own events.
type Resolution struct {
	Rows  []Resolved
	hash  string
	epoch int64
}

type admitted struct {
	user    string
	subject rights.Subject
}

type resolving struct {
	now                 State
	held                map[string]admitted
	noList              string
	legacy              map[string]string
	people, holdPersons map[string]string
	members             map[string]rights.Member
	isPersonLabel       func(string) bool
}

// Resolve judges open events against current rights, not the rights at the event's creation, and leaves
// out each row of a kind that is not Dispatch's (IsCutKind). A missing or superseded list supplies no
// narrower project scope. An absent member label counts as full, but neither it nor a member label
// without a person invents a represented identity. A hold label names a person by whose hold alone the
// connection is judged (rights.Subject.HoldPerson).
func (s Store) Resolve(ctx context.Context, rows []ends.Row, access *Access, read AuthorityReader, label func(kind, id string) string, isPersonLabel func(string) bool) (Resolution, error) {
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
		return Resolution{}, fmt.Errorf("people: resolve Dispatch losses: %w", err)
	}
	r := resolving{
		now: now, held: make(map[string]admitted, len(authorities.Held)), noList: label("list", NoList), legacy: make(map[string]string, len(authorities.Legacy)),
		people: map[string]string{}, holdPersons: map[string]string{}, isPersonLabel: isPersonLabel,
		members: map[string]rights.Member{label("member", "full"): rights.MemberFull, label("member", "limited"): rights.MemberLimited},
	}
	for _, one := range authorities.Held {
		r.held[label("list", one.ID)] = admitted{user: "session/" + one.Session, subject: one.Subject}
	}
	for _, path := range authorities.Legacy {
		r.legacy[label("path", path.ID)] = "session/" + path.Session
	}
	list := now.Source.List
	for _, person := range list.OnHold {
		r.holdPersons[label("hold", person)] = person
	}
	listed := slices.Concat(list.OnHold, list.Limited)
	for i := range list.Projects {
		listed = append(listed, list.Projects[i].Named...)
	}
	slices.Sort(listed)
	for _, person := range slices.Compact(listed) {
		r.people[label("person", person)] = person
	}
	resolved := Resolution{hash: now.Hash, epoch: now.Epoch}
	for _, row := range rows {
		if holds := r.lost(row); holds != nil {
			resolved.Rows = append(resolved.Rows, Resolved{Row: row, Holds: holds})
		}
	}
	return resolved, nil
}

type connection struct {
	subject         rights.Subject
	listed, oldPath bool
}

func (c connection) unknown() bool { return !c.listed && !c.oldPath }

func (r resolving) connection(user string, labels []string) connection {
	var c connection
	var own rights.Subject
	for _, label := range labels {
		if held, known := r.held[label]; known && user == held.user {
			c.subject, c.listed = held.subject, true
		}
		if r.isPersonLabel(label) {
			own.Person = cmp.Or(r.people[label], label)
		}
		if person, known := r.holdPersons[label]; known {
			own.HoldPerson = person
		}
		if member, known := r.members[label]; known {
			own.Member = member
		}
		c.oldPath = c.oldPath || label == r.noList || r.legacy[label] == user
	}
	if own.Person != "" {
		c.subject.Member = own.Member
	}
	if !c.listed {
		c.subject.Person = own.Person
	}
	c.subject.HoldPerson = own.HoldPerson
	return c
}

func (r resolving) lost(row ends.Row) func(string, []string) bool {
	var judge func(connection) bool
	view := r.now.Source.Rights
	switch row.Kind {
	case KindHold:
		judge = func(c connection) bool {
			theirs := fold.EqualASCII(c.subject.Person, row.Record) || fold.EqualASCII(c.subject.HoldPerson, row.Record)
			return theirs && view.Losses(c.subject).Hold
		}
	case KindMember:
		judge = func(c connection) bool {
			return fold.EqualASCII(c.subject.Person, row.Record) && view.Judged(c.subject).Member != c.subject.Member
		}
	case KindContact:
		lost := !r.now.Usable && row.Record == strconv.FormatInt(r.now.Epoch, 10)
		judge = func(c connection) bool {
			return lost && (c.unknown() || view.Losses(c.subject).Hold || view.Dependent(c.subject))
		}
	case KindReconcile:
		judge = func(c connection) bool { return c.unknown() || view.Losses(c.subject).Any() }
	case KindProject, KindPreparation:
		project, _, _ := strings.Cut(row.Record, " ")
		judge = func(c connection) bool { return lostProject(view, c, project) }
	default:
		return nil
	}
	return func(user string, labels []string) bool { return judge(r.connection(user, labels)) }
}

func lostProject(view rights.View, c connection, project string) bool {
	switch {
	case c.oldPath, c.listed && !slices.Contains(c.subject.Granted, project):
		return false
	case !c.listed && c.subject.Person == "":
		return true
	}
	c.subject.Granted = []string{project}
	loss := view.Losses(c.subject)
	return loss.Hold || len(loss.Projects) != 0
}

// FinishCuts changes no held authority and has no admission authority. A changed rights hash or
// contact epoch invalidates its absence proof, and only events named by that proof can finish.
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
