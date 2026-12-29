package people

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/accesswire"
	"github.com/sjawhar/envoy/internal/cipher/ends"
	"github.com/sjawhar/envoy/internal/cipher/logindb"
	"github.com/sjawhar/envoy/internal/login/people/rights"
)

type Authority struct {
	Session string
	ID      string
	Subject rights.Subject
}

type Path struct {
	Session string
	ID      string
}

type Authorities struct {
	Held   []Authority
	Legacy []Path
}

type AuthorityReader func(context.Context, pgx.Tx) (Authorities, error)

type Resolved struct {
	Row   ends.Row
	Holds func(string, []string) bool
}

type Resolution struct {
	Rows  []Resolved
	state State
}

func IsCutKind(kind string) bool {
	switch kind {
	case KindHold, KindMember, KindProject, KindPreparation, KindReconcile, KindContact:
		return true
	}
	return false
}

func (s Store) Resolve(ctx context.Context, rows []ends.Row, keys accesswire.Keys, read AuthorityReader, label func(string, string) string) (Resolution, error) {
	var resolved Resolution
	var authority Authorities
	err := logindb.InTx(ctx, s.Pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) (bool, error) {
		reading := (&Access{Keys: keys, CutOn: s.CutOn}).Reading()
		if err := tx.QueryRow(ctx, SelectReading(s.Schema, "$1"), reading.Known()).Scan(reading.Into()...); err != nil {
			return false, unread(err)
		}
		resolved.state = *reading.State()
		if resolved.state.Unread != nil {
			return false, resolved.state.Unread
		}
		var err error
		authority, err = read(ctx, tx)
		return false, err
	})
	if err != nil {
		return Resolution{}, err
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
		if !IsCutKind(row.Kind) {
			continue
		}
		match, err := resolved.matcher(row, held, legacy, label)
		if err != nil {
			return Resolution{}, err
		}
		resolved.Rows = append(resolved.Rows, Resolved{Row: row, Holds: match})
	}
	return resolved, nil
}

func (r Resolution) matcher(row ends.Row, held map[string]Authority, legacy map[string]string, label func(string, string) string) (func(string, []string) bool, error) {
	list, err := accesswire.Open(r.state.Source.Record, r.state.Source.Body)
	if err != nil {
		return nil, fmt.Errorf("people: resolve a cut against the applied list: %w", err)
	}
	project := row.Record
	if row.Kind == KindPreparation {
		var revision string
		project, revision, _ = strings.Cut(row.Record, " ")
		if revision == "" {
			return nil, fmt.Errorf("people: a preparation cut has no revision")
		}
	}
	personLabel := label("person", row.Record)
	active := true
	switch row.Kind {
	case KindHold:
		active = slices.Contains(list.OnHold, row.Record)
	case KindMember:
		active = slices.Contains(list.Limited, row.Record)
	case KindContact:
		active = !r.state.Usable
	}
	return func(user string, labels []string) bool {
		if !active {
			return false
		}
		var current *Authority
		for _, carried := range labels {
			if one, ok := held[carried]; ok && user == "session/"+one.Session {
				current = &one
				break
			}
		}
		switch row.Kind {
		case KindHold:
			return slices.Contains(labels, personLabel) || current != nil && strings.EqualFold(current.Subject.Person, row.Record)
		case KindMember:
			if current != nil {
				return strings.EqualFold(current.Subject.Person, row.Record) && current.Subject.Member != rights.MemberLimited
			}
			return slices.Contains(labels, personLabel)
		case KindProject, KindPreparation:
			for _, carried := range labels {
				if legacy[carried] == user {
					return false
				}
			}
			if current == nil {
				return true
			}
			subject := current.Subject
			if !slices.Contains(subject.Granted, project) {
				return false
			}
			subject.Granted, subject.Member = []string{project}, rights.MemberUnknown
			return r.state.Source.Rights.Check(subject) != nil
		case KindContact:
			return current == nil || r.state.Source.Rights.Dependent(current.Subject)
		default:
			return current == nil || r.state.Check(current.Subject) != nil
		}
	}, nil
}

func (s Store) FinishCuts(ctx context.Context, resolved Resolution, numbers []int64) error {
	return nil
}
