package pgx

import "context"

type Identifier []string
type Batch struct{}

func (*Batch) Queue(query string, args ...any) {}

type Tx interface {
	CopyFrom(context.Context, Identifier, []string, any) (int64, error)
}
