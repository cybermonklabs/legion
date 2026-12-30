package people

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"hash/maphash"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"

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
	seed                maphash.Seed
	remembered          [256]atomic.Pointer[asked]
}

type asked struct {
	user   string
	labels []string
	connection
}

type owner struct {
	person string
	member rights.Member
}

const unnamed = "somebody whom the list does not name"

// Resolve judges open events against current rights, not the rights at the event's creation, and leaves
// out each row of a kind that is not Dispatch's (IsCutKind). A missing or superseded list supplies no
// narrower project scope. An absent member label counts as full, but neither it nor a member label
// without a person invents a represented identity. A hold label names a person by whose hold alone the
// connection is judged (rights.Subject.HoldPerson). A look asks every row about one connection before the
// next, and goes through the lists of several servers at the same time. So the predicates of one
// resolution, and of no other, remember the last connections that they were asked about.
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
	r := &resolving{
		now: now, held: make(map[string]admitted, len(authorities.Held)), noList: label("list", NoList), legacy: make(map[string]string, len(authorities.Legacy)),
		people: map[string]string{}, holdPersons: map[string]string{}, isPersonLabel: isPersonLabel, seed: maphash.MakeSeed(),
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
	judged          rights.Member
	loss            rights.Loss
}

func (c *connection) unknown() bool { return !c.listed && !c.oldPath }

func (r *resolving) connection(user string, labels []string) *connection {
	slot := &r.remembered[maphash.String(r.seed, user)%uint64(len(r.remembered))]
	if last := slot.Load(); last != nil && last.user == user && slices.Equal(last.labels, labels) {
		return &last.connection
	}
	now := &asked{user: user, labels: slices.Clone(labels), connection: r.read(user, labels)}
	slot.Store(now)
	return &now.connection
}

func (r *resolving) read(user string, labels []string) connection {
	var c connection
	var own rights.Subject
	for _, label := range labels {
		if held, known := r.held[label]; known && user == held.user {
			c.subject, c.listed = held.subject, true
		}
		if r.isPersonLabel(label) {
			own.Person = cmp.Or(r.people[label], unnamed)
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
	c.judged = r.now.Source.Rights.Judged(c.subject).Member
	c.loss = r.now.Source.Rights.Losses(c.subject)
	return c
}

func (r *resolving) lost(row ends.Row) func(string, []string) bool {
	var judge func(*connection) bool
	switch row.Kind {
	case KindHold:
		judge = func(c *connection) bool {
			return c.loss.Hold && (fold.EqualASCII(c.subject.Person, row.Record) || fold.EqualASCII(c.subject.HoldPerson, row.Record))
		}
	case KindMember:
		judge = func(c *connection) bool {
			return c.judged != c.subject.Member && fold.EqualASCII(c.subject.Person, row.Record)
		}
	case KindContact:
		lost := !r.now.Usable && row.Record == strconv.FormatInt(r.now.Epoch, 10)
		judge = func(c *connection) bool {
			return lost && (c.unknown() || c.loss.Hold || r.now.Source.Rights.Dependent(c.subject))
		}
	case KindReconcile:
		judge = func(c *connection) bool { return c.unknown() || c.loss.Any() }
	case KindProject, KindPreparation:
		project, _, _ := strings.Cut(row.Record, " ")
		judge = r.lostProject(project)
	default:
		return nil
	}
	return func(user string, labels []string) bool { return judge(r.connection(user, labels)) }
}

func (r *resolving) lostProject(project string) func(*connection) bool {
	people := []string{unnamed}
	for _, one := range r.now.Source.List.Projects {
		if one.Key == project {
			people = append(people, one.Named...)
		}
	}
	unlisted := make(map[owner]bool, 3*len(people))
	for _, person := range people {
		for _, member := range []rights.Member{rights.MemberUnknown, rights.MemberFull, rights.MemberLimited} {
			loss := r.now.Source.Rights.Losses(rights.Subject{Person: person, Member: member, Granted: []string{project}})
			unlisted[owner{person, member}] = len(loss.Projects) != 0
		}
	}
	return func(c *connection) bool {
		switch {
		case c.oldPath:
			return false
		case c.listed:
			return slices.Contains(c.loss.Projects, project) || c.loss.Hold && slices.Contains(c.subject.Granted, project)
		case c.subject.Person == "", c.loss.Hold:
			return true
		}
		lost, named := unlisted[owner{c.subject.Person, c.judged}]
		if !named {
			lost = unlisted[owner{unnamed, c.judged}]
		}
		return lost
	}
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
