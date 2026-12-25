package pool

import "context"

const ReadOnly = "read only"

type TxOptions struct{ AccessMode string }

type Pool struct{}

func (*Pool) Exec(ctx context.Context, sql string, args ...any) error     { return nil }
func (*Pool) Query(ctx context.Context, sql string, args ...any) error    { return nil }
func (*Pool) QueryRow(ctx context.Context, sql string, args ...any) error { return nil }
func (*Pool) Begin(ctx context.Context) error                             { return nil }
func (*Pool) BeginTx(ctx context.Context, options TxOptions) error        { return nil }
func (*Pool) SendBatch(ctx context.Context, batch any) error              { return nil }
func (*Pool) CopyFrom(ctx context.Context, table string) error            { return nil }
