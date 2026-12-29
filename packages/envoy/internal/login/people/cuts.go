package people

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/accesswire"
	"github.com/sjawhar/envoy/internal/cipher/ends"
	"github.com/sjawhar/envoy/internal/cipher/logindb"
	"github.com/sjawhar/envoy/internal/fold"
	"github.com/sjawhar/envoy/internal/login/people/rights"
)

// Authority binds an admitted subject to the current held-list id.
type Authority struct {
	Session string
	ID      string
	Subject rights.Subject
}

// Path positively identifies a legacy path by its connection label.
type Path struct {
	Session string
	ID      string
}

// Authorities contains current held lists and positively identified legacy paths.
type Authorities struct {
	Held   []Authority
	Legacy []Path
}

// AuthorityReader reads authority within the applied list's transaction.
type AuthorityReader func(context.Context, pgx.Tx) (Authorities, error)

// Resolved binds one distinct event to a pure connection matcher.
type Resolved struct {
	Row   ends.Row
	Holds func(string, []string) bool
}

// Resolution retains the source snapshot that judged its distinct events.
type Resolution struct {
	Rows  []Resolved
	state State
}

// IsCutKind identifies semantic Dispatch events, not permanently ended credentials.
func IsCutKind(kind string) bool {
	switch kind {
	case KindHold, KindMember, KindProject, KindPreparation, KindReconcile, KindContact:
		return true
	}
	return false
}

// Resolve reads rights, contact and current authority in one snapshot. A missing or superseded list id
// establishes no project absence; only the matching current id supplies admitted authority.
func (s Store) Resolve(ctx context.Context, rows []ends.Row, keys accesswire.Keys, read AuthorityReader, label func(string, string) string) (Resolution, error) {
	var resolved Resolution
	var authority Authorities
	err := logindb.InTx(ctx, s.Pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) (bool, error) {
		reading := (&Access{Keys: keys, CutOn: s.CutOn}).Reading()
		if err := tx.QueryRow(ctx, SelectReading(s.Schema, "$1"), reading.Known()).Scan(reading.Into()...); err != nil {
			return false, unread(err)
		}
		resolved.state = *reading.State()
		switch {
		case resolved.state.Unread != nil:
			return false, resolved.state.Unread
		case resolved.state.Hash == "":
			return false, rights.ErrNoList
		}
		var err error
		authority, err = read(ctx, tx)
		return false, err
	})
	if err != nil {
		return Resolution{}, err
	}
	list, err := accesswire.Open(resolved.state.Source.Record, resolved.state.Source.Body)
	if err != nil {
		return Resolution{}, fmt.Errorf("people: resolve against the applied list: %w", err)
	}
	held := make(map[string]Authority, len(authority.Held))
	for _, one := range authority.Held {
		held[label("list", one.ID)] = one
	}
	legacy := make(map[string]string, len(authority.Legacy))
	for _, path := range authority.Legacy {
		legacy[label("path", path.ID)] = "session/" + path.Session
	}
	for _, row := range rows {
		if IsCutKind(row.Kind) {
			resolved.Rows = append(resolved.Rows, Resolved{Row: row, Holds: resolved.matcher(row, list, held, legacy, label)})
		}
	}
	return resolved, nil
}

func (r Resolution) matcher(row ends.Row, list accesswire.List, held map[string]Authority, legacy map[string]string, label func(string, string) string) func(string, []string) bool {
	project, _, _ := strings.Cut(row.Record, " ")
	personLabel := label("person", row.Record)
	active := true
	switch row.Kind {
	case KindHold:
		active = slices.Contains(list.OnHold, row.Record)
	case KindMember:
		active = slices.Contains(list.Limited, row.Record)
	case KindContact:
		active = row.Record == strconv.FormatInt(r.state.Epoch, 10) && !r.state.Usable
	}
	named := map[string]bool{}
	if row.Kind == KindProject || row.Kind == KindPreparation {
		for _, one := range list.Projects {
			if one.Key == project {
				for _, person := range one.Named {
					if list.Sees(person, project) {
						named[label("person", person)] = true
					}
				}
			}
		}
	}
	limited := map[string]bool{}
	for _, person := range list.Limited {
		limited[label("person", person)] = true
	}
	return func(user string, labels []string) bool {
		if !active {
			return false
		}
		var current *Authority
		oldPath := false
		for _, carried := range labels {
			oldPath = oldPath || legacy[carried] == user
			if one, ok := held[carried]; ok && user == "session/"+one.Session {
				current = &one
			}
		}
		switch row.Kind {
		case KindHold:
			return slices.Contains(labels, personLabel) || current != nil && fold.EqualASCII(current.Subject.Person, row.Record)
		case KindMember:
			if current != nil {
				return fold.EqualASCII(current.Subject.Person, row.Record) && current.Subject.Member != rights.MemberLimited
			}
			return slices.Contains(labels, personLabel)
		case KindProject, KindPreparation:
			if oldPath {
				return false
			}
			if current == nil {
				return !slices.ContainsFunc(labels, func(carried string) bool { return named[carried] })
			}
			subject := current.Subject
			if !slices.Contains(subject.Granted, project) {
				return false
			}
			subject.Granted, subject.Member = []string{project}, rights.MemberUnknown
			return (rights.View{}).Losses(r.state.Source.Rights, subject).Any()
		case KindContact:
			if oldPath {
				return slices.ContainsFunc(labels, func(carried string) bool { return limited[carried] })
			}
			return current == nil || r.state.Source.Rights.Dependent(current.Subject)
		default:
			if current != nil {
				return (rights.View{}).Losses(r.state.Source.Rights, current.Subject).Any()
			}
			if !oldPath {
				return true
			}
			for _, person := range slices.Concat(list.OnHold, list.Limited) {
				if slices.Contains(labels, label("person", person)) {
					return true
				}
			}
			return false
		}
	}
}

// FinishCuts finishes only events present in resolved, and only while its rights hash and contact epoch
// still stand. It writes no held authority and provides no admission permission.
func (s Store) FinishCuts(ctx context.Context, resolved Resolution, numbers []int64) error {
	own := make([]int64, 0, min(len(numbers), len(resolved.Rows)))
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
		err := tx.QueryRow(ctx, `select `+countedHash+` = $1 and epoch = $2 from `+s.table()+` for share`, resolved.state.Hash, resolved.state.Epoch).Scan(&same)
		if errors.Is(err, pgx.ErrNoRows) || err == nil && !same {
			return false, nil
		}
		if err != nil {
			return false, unread(err)
		}
		return true, (ends.Store{Schema: s.Schema}).FinishIn(ctx, tx, own)
	})
}
