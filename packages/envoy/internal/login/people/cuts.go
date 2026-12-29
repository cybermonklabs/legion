package people

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/accesswire"
	"github.com/sjawhar/envoy/internal/cipher/ends"
	"github.com/sjawhar/envoy/internal/login/people/rights"
)

type Authority struct {
	Session string
	ID string
	Subject rights.Subject
}

type Path struct {
	Session string
	ID string
}

type Authorities struct {
	Held []Authority
	Legacy []Path
}

type AuthorityReader func(context.Context, pgx.Tx) (Authorities, error)

type Resolved struct {
	Row ends.Row
	Holds func(string, []string) bool
}

type Resolution struct {
	Rows []Resolved
}

func (s Store) Resolve(ctx context.Context, rows []ends.Row, keys accesswire.Keys, read AuthorityReader, label func(string, string) string) (Resolution, error) {
	return Resolution{}, nil
}
