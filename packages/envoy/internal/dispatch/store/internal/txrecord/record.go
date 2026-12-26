package txrecord

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/internal/sqlclass"
)

type Statement struct {
	Name  string
	SQL   string
	Class sqlclass.Class
}

type Lock struct {
	Type       string `json:"type"`
	Mode       string `json:"mode"`
	Relation   string `json:"relation,omitempty"`
	RelKind    string `json:"relkind,omitempty"`
	Identity   string `json:"identity,omitempty"`
	Unresolved bool   `json:"unresolved,omitempty"`
}

type Observation struct {
	Command string `json:"command"`
	Rows    int64  `json:"rows"`
	XID     bool   `json:"xid"`
	Locks   []Lock `json:"locks,omitempty"`
}

type Oracle func(context.Context, pgx.Tx, bool, []Statement) error

type Census struct {
	Record     func(Statement, *Observation)
	Sample     func(context.Context, *pgx.Conn) (bool, []Lock, error)
	Release    func(*pgx.ConnConfig)
	Failed     func(Statement, error)
	Unobserved func(Statement, Unobserved)
}

type Unobserved string

const (
	UnobservedFailed Unobserved = "failed"
	UnobservedBare   Unobserved = "bare"
)

const OracleComment = "/* dispatch write oracle */"
const CensusComment = "/* dispatch class census */"
