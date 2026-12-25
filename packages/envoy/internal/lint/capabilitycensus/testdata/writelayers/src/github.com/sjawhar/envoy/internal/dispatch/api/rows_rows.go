package api

import (
	"context"
	"encoding/json/jsontext"
	"io"

	"github.com/jackc/pgx/v5"
)

// stashRow is the row stash answers. Its Scan runs a hook no walk can follow and writes, so a
// walk that reaches it reports both.
type stashRow struct {
	key  string
	hook func()
}

func (r stashRow) Scan(dest ...any) error {
	r.hook()
	_, err := sharedPool.Exec(context.Background(), `insert into stash_reads (key) values ($1)`, r.key)
	return err
}

// stash answers a stashRow. No route runs it, so the type gate admits what it converts on every
// walk.
func stash(key string) pgx.Row {
	_, _ = sharedPool.Exec(context.Background(), `update stash set seen = true where key = $1`, key)
	return stashRow{key: key}
}

// poolQueryer is a queryer over the server's pool. Its QueryRow runs a hook no walk can follow,
// so a walk that reaches it reports.
type poolQueryer struct{ hook func() }

func (p poolQueryer) Exec(ctx context.Context, sql string, args ...any) (pgx.CommandTag, error) {
	return sharedPool.Exec(ctx, sql, args...)
}

func (p poolQueryer) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	return sharedPool.Query(ctx, sql, args...)
}

func (p poolQueryer) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	p.hook()
	return sharedPool.QueryRow(ctx, sql, args...)
}

// pooled marks key's pool seen and makes a poolQueryer. No route runs it.
func pooled(key string) queryer {
	_, _ = sharedPool.Exec(context.Background(), `update pools set seen = true where key = $1`, key)
	return poolQueryer{}
}

// scanStep reads a step's count on q, which the judge hands it: the check's transaction, which
// is never a poolQueryer and whose rows are its own and never a stashRow, so no walk enters
// poolQueryer's QueryRow or stashRow's Scan from here.
func scanStep(ctx context.Context, q queryer, key string) error {
	var decoder jsontext.Decoder
	decoder.Reset(stepJSONReader{})
	_ = decoder.StackDepth()
	var count int
	return q.QueryRow(ctx, `select count(*) from steps where key = $1`, key).Scan(&count)
}

type stepJSONReader struct{}

func (stepJSONReader) Read(p []byte) (int, error) {
	if _, err := sharedPool.Exec(context.Background(), `insert into step_json_reads (read_at) values (now())`); err != nil {
		return 0, err
	}
	return 0, io.EOF
}
