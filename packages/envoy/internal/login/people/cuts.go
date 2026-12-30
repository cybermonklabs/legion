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
// old for its session's path: the listener judges its mail, as on the old path. A stored list's id is 64
// hexadecimal digits.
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

type resolving struct {
	now             State
	held            map[string]*admittedAuthority
	legacy          map[string]string
	onHold, limited map[string]bool
	members         map[string]rights.Member
	label           func(kind, id string) string
	isPersonLabel   func(string) bool
}

// Resolve judges open events against current rights, not the rights at the event's creation.
// A missing or superseded list supplies no narrower project scope. An absent member label counts
// as full, but neither it nor a member label without a person invents a represented identity.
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
		now: now, held: make(map[string]*admittedAuthority, len(authorities.Held)), legacy: make(map[string]string, len(authorities.Legacy)),
		onHold: map[string]bool{}, limited: map[string]bool{}, label: label, isPersonLabel: isPersonLabel,
		members: map[string]rights.Member{label("member", "full"): rights.MemberFull, label("member", "limited"): rights.MemberLimited},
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
	personLabel     string
	member          rights.Member
	oldPath         bool
	onHold, limited bool
}

func (r resolving) connection(user string, labels []string) connection {
	var c connection
	for _, label := range labels {
		if held, known := r.held[label]; known && user == held.user {
			c.list = held
		}
		if r.isPersonLabel(label) {
			c.personLabel = label
		}
		if member, known := r.members[label]; known {
			c.member = member
		}
		c.oldPath = c.oldPath || r.legacy[label] == user
		c.onHold = c.onHold || r.onHold[label]
		c.limited = c.limited || r.limited[label]
	}
	if c.personLabel == "" {
		c.member = rights.MemberUnknown
	}
	return c
}

type memberResult struct{ full, limited bool }

func (m memberResult) forKind(member rights.Member) bool {
	if member == rights.MemberLimited {
		return m.limited
	}
	return m.full
}

func (r resolving) heldResults(judge func(rights.Subject) bool) map[*admittedAuthority]memberResult {
	results := make(map[*admittedAuthority]memberResult, len(r.held))
	for _, held := range r.held {
		subject := held.subject
		subject.Member = rights.MemberFull
		full := judge(subject)
		subject.Member = rights.MemberLimited
		results[held] = memberResult{full: full, limited: judge(subject)}
	}
	return results
}

func (r resolving) losses(subject rights.Subject) rights.Loss {
	return r.now.Source.Rights.Losses(subject)
}

func (r resolving) lost(row ends.Row) func(string, []string) bool {
	switch row.Kind {
	case KindHold:
		return r.ofPerson(row.Record, r.onHold, func(connection) bool { return true })
	case KindMember:
		return r.ofPerson(row.Record, r.limited, func(c connection) bool { return c.member != rights.MemberLimited })
	case KindContact:
		lost := !r.now.Usable && row.Record == strconv.FormatInt(r.now.Epoch, 10)
		held := r.heldResults(r.now.Source.Rights.Dependent)
		return func(user string, labels []string) bool {
			switch c := r.connection(user, labels); {
			case !lost:
				return false
			case c.list != nil:
				return held[c.list].forKind(c.member)
			default:
				return !c.oldPath || c.member == rights.MemberLimited || c.limited || c.onHold
			}
		}
	case KindReconcile:
		held := r.heldResults(func(subject rights.Subject) bool { return r.losses(subject).Any() })
		return func(user string, labels []string) bool {
			switch c := r.connection(user, labels); {
			case c.list != nil:
				return held[c.list].forKind(c.member)
			default:
				return !c.oldPath || c.onHold || c.limited && c.member != rights.MemberLimited
			}
		}
	}
	project, _, _ := strings.Cut(row.Record, " ")
	granted := []string{project}
	projectLost := func(subject rights.Subject) bool {
		subject.Granted = granted
		loss := r.losses(subject)
		return loss.Hold || len(loss.Projects) != 0
	}
	held := r.heldResults(func(subject rights.Subject) bool {
		return slices.Contains(subject.Granted, project) && projectLost(subject)
	})
	people := make(map[string]memberResult)
	remember := func(person string) {
		people[r.label("person", person)] = memberResult{
			full:    projectLost(rights.Subject{Person: person, Member: rights.MemberFull}),
			limited: projectLost(rights.Subject{Person: person, Member: rights.MemberLimited}),
		}
	}
	for _, person := range r.now.Source.List.OnHold {
		remember(person)
	}
	for _, person := range r.now.Source.List.Limited {
		remember(person)
	}
	for _, one := range r.now.Source.List.Projects {
		if one.Key == project {
			for _, person := range one.Named {
				remember(person)
			}
		}
	}
	fullDefault := projectLost(rights.Subject{})
	return func(user string, labels []string) bool {
		c := r.connection(user, labels)
		switch {
		case c.oldPath:
			return false
		case c.list != nil:
			return held[c.list].forKind(c.member)
		case c.personLabel == "":
			return true
		}
		if loss, known := people[c.personLabel]; known {
			return loss.forKind(c.member)
		}
		return c.member == rights.MemberLimited || fullDefault
	}
}

func (r resolving) ofPerson(person string, stands map[string]bool, belongs func(connection) bool) func(string, []string) bool {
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
