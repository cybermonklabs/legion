package runtimeparts

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"example.com/pool"
	"github.com/jackc/pgx/v5"
)

func Numbers(ctx context.Context, p *pool.Pool, n int, s string) {
	p.Exec(ctx, "select 1 from runs limit "+strconv.FormatInt(int64(n), 10))       // want `sent join\(const number\(param\)\)`
	p.Exec(ctx, "select 1 from runs limit "+strconv.FormatUint(uint64(n), 8))      // want `sent join\(const number\(param\)\)`
	p.Exec(ctx, "select 1 from runs where key = "+strconv.FormatInt(int64(n), 16)) // want `sent join\(const other\)`
	p.Exec(ctx, fmt.Sprintf("select 1 from runs where key = '%s' limit %d", s, n)) // want `sent pure\(const param number\(param\)\)`
}

func Identifiers(ctx context.Context, p *pool.Pool, s string, id pgx.Identifier) {
	p.Exec(ctx, "delete from "+pgx.Identifier{"public", s}.Sanitize()) // want `sent join\(const ident\(const param\)\)`
	p.Exec(ctx, "delete from "+id.Sanitize())                          // want `sent join\(const ident\(other\)\)`
}

func Appended(ctx context.Context, p *pool.Pool, n int) {
	q := "select 1 from runs"
	if n > 0 {
		q += " where n > 0"
	}
	q += " limit 1"
	p.Exec(ctx, q) // want `sent join\(join\(const all\(const const\)\) const\)`
	r := "select 1"
	for range n {
		r += " union select 1"
	}
	p.Exec(ctx, r) // want `sent other`
}

func Joined(ctx context.Context, p *pool.Pool, n int) {
	parts := []string{"a = 1"}
	if n > 0 {
		parts = append(parts, "b = 2")
	}
	p.Exec(ctx, "select 1 from runs where "+strings.Join(parts, " and ")) // want `sent join\(const all\(pure\(const const\) pure\(const const const\)\)\)`
	var looped []string
	for range n {
		looped = append(looped, "c = 3")
	}
	p.Exec(ctx, "select 1 from runs where "+strings.Join(looped, " and ")) // want `sent join\(const other\)`
	sorted := []string{"d = 4"}
	if n > 1 {
		sorted = append(sorted, "e = 5")
	}
	slices.Sort(sorted)
	p.Exec(ctx, "select 1 from runs where "+strings.Join(sorted, " and ")) // want `sent join\(const other\)`
}
