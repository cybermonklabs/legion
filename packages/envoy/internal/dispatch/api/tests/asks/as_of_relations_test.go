//go:build testhooks

package asks_test

import (
	"context"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asof"
)

type asOfProbeRead struct {
	route, caller, target string
}

type probedRead struct{}

type probedStatementKey struct{}

type probedStatement struct {
	sql   string
	args  []any
	read  asOfProbeRead
	atCut bool
	err   error
}

type relationProbe struct {
	mu         sync.Mutex
	statements []*probedStatement
}

func newRelationProbe() *relationProbe { return &relationProbe{} }

var firstInlineMember = regexp.MustCompile(`(?is)^(?:\s|--[^\n]*|/\*.*?\*/)*with\s+(?:recursive\s+)?(\w+)\s+as\s+not\s+materialized\s+\(`)

func startsWithAShadow(sql string) bool {
	member := firstInlineMember.FindStringSubmatch(sql)
	if member == nil {
		return false
	}
	read := "select 1 from " + member[1]
	bound, err := asof.Bind(read, asof.CutAt(time.Time{}))
	return err == nil && bound != read
}

func (p *relationProbe) Record(ctx context.Context, sql string, args []any) *probedStatement {
	read, marked := ctx.Value(probedRead{}).(asOfProbeRead)
	if !marked && !startsWithAShadow(sql) {
		return nil
	}
	_, atCut := asof.CutFrom(ctx)
	statement := &probedStatement{sql: sql, args: args, read: read, atCut: atCut}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.statements = append(p.statements, statement)
	return statement
}

func (p *relationProbe) Ended(statement *probedStatement, err error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	statement.err = err
}

func (p *relationProbe) Recorded() []probedStatement {
	p.mu.Lock()
	defer p.mu.Unlock()
	return probedCopies(p.statements)
}

func probedCopies(statements []*probedStatement) []probedStatement {
	copies := make([]probedStatement, len(statements))
	for index, statement := range statements {
		copies[index] = *statement
	}
	return copies
}

func (p *relationProbe) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if statement := p.Record(ctx, data.SQL, data.Args); statement != nil {
		return context.WithValue(ctx, probedStatementKey{}, statement)
	}
	return ctx
}

func (p *relationProbe) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryEndData) {
	if statement, ok := ctx.Value(probedStatementKey{}).(*probedStatement); ok {
		p.Ended(statement, data.Err)
	}
}

func (p *relationProbe) TraceBatchStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceBatchStartData) context.Context {
	return ctx
}

func (p *relationProbe) TraceBatchQuery(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchQueryData) {
	if statement := p.Record(ctx, data.SQL, data.Args); statement != nil {
		p.Ended(statement, data.Err)
	}
}

func (p *relationProbe) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

var statementStart = regexp.MustCompile(`(?s)^(?:\s|--[^\n]*|/\*.*?\*/)*([A-Za-z]+|\()`)

func planned(sql string) bool {
	match := statementStart.FindStringSubmatch(sql)
	return match != nil && slices.Contains([]string{"select", "with", "values", "table", "("}, strings.ToLower(match[1])) &&
		!apitest.SettingSelect.MatchString(sql)
}
