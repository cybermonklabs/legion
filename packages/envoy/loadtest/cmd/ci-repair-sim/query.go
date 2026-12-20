package main

import (
	"context"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// stepQuery is the repair step's query of its due needs, read from the source of RepairStep's
// dueNeeds (internal/dispatch/cievents/repair.go) at path, so the sampler and EXPLAIN run the
// query the step runs, never a copy that can drift from it.
func stepQuery(path string) (string, error) {
	return queryIn(path, "dueNeeds", "ci_repair_needs")
}

// gaveUpQuery is the query of the gave-up gaps of one head, read from the source of Head.readGaveUp
// (internal/dispatch/cievents/record.go) at path. Every read of a head runs it, so the run times it
// beside the step's own query.
func gaveUpQuery(path string) (string, error) {
	return queryIn(path, "readGaveUp", "ci_repair_needs")
}

// queryIn is the SQL of the first Query call in the function named fn of the Go file at path: its
// second argument, a string literal. It is an error where the file holds no such function or call,
// or where the SQL does not name want.
func queryIn(path, fn, want string) (string, error) {
	file, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
	if err != nil {
		return "", err
	}
	var query string
	ast.Inspect(file, func(n ast.Node) bool {
		decl, ok := n.(*ast.FuncDecl)
		if !ok || decl.Name.Name != fn || query != "" {
			return query == ""
		}
		ast.Inspect(decl.Body, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok || query != "" {
				return query == ""
			}
			if sel, ok := call.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "Query" && len(call.Args) >= 2 {
				if lit, ok := call.Args[1].(*ast.BasicLit); ok && lit.Kind == token.STRING {
					query, _ = strconv.Unquote(lit.Value)
				}
			}
			return true
		})
		return false
	})
	if query == "" {
		return "", fmt.Errorf("%s: no Query call with a string literal in %s", path, fn)
	}
	if !strings.Contains(query, want) {
		return "", fmt.Errorf("%s: %s's query does not read %s", path, fn, want)
	}
	return query, nil
}

// The step's waits as production runs them (cievents.DefaultWaits and longestWait), the
// arguments of its query.
const (
	waitW       = 10 * time.Minute
	waitG       = 2 * time.Minute
	waitGJob    = 2 * time.Minute
	longestWait = 6 * time.Hour
)

// stepArgs are the step query's arguments at cutoff and now.
func stepArgs(cutoff, now time.Time) []any {
	return []any{waitW.Microseconds(), waitG.Microseconds(), waitGJob.Microseconds(), cutoff, now, longestWait.Microseconds()}
}

// Backlog is one reading of the needs the step's query finds due: how many objects one pass would
// read (one an object, one need-9 object a head), the oldest due time among them, and by need.
type Backlog struct {
	At     time.Time      `json:"at"`
	Due    int            `json:"due"`
	Oldest *time.Time     `json:"oldest_due,omitempty"`
	ByNeed map[string]int `json:"by_need"`
	Error  string         `json:"error,omitempty"`
	Millis float64        `json:"query_ms"`
}

// readBacklog runs the step's query with the database's now as both the cutoff and the clock.
func readBacklog(ctx context.Context, conn interface {
	Query(context.Context, string, ...any) (pgx.Rows, error)
}, query string, now time.Time) Backlog {
	b := Backlog{At: now, ByNeed: map[string]int{}}
	start := time.Now()
	rows, err := conn.Query(ctx, query, stepArgs(now, now)...)
	if err != nil {
		b.Error = err.Error()
		return b
	}
	defer rows.Close()
	type key struct {
		kind, repo, name string
		id               int64
		attempt          int32
	}
	objects := map[key]bool{}
	heads := map[string]bool{}
	for rows.Next() {
		var kind, name, repo, sha string
		var id, suite int64
		var attempt, need, requests int32
		var origin, due time.Time
		var neverRead, canHold bool
		if err := rows.Scan(&kind, &id, &name, &repo, &sha, &suite, &attempt, &need, &origin, &due, &neverRead, &canHold, &requests); err != nil {
			b.Error = err.Error()
			return b
		}
		k := key{kind, strings.ToLower(repo), name, id, attempt}
		if need == 9 {
			head := strings.ToLower(repo) + "@" + sha
			if heads[head] || objects[k] {
				continue
			}
			heads[head] = true
		} else {
			if objects[k] {
				continue
			}
			objects[k] = true
		}
		b.Due++
		b.ByNeed[strconv.Itoa(int(need))]++
		if b.Oldest == nil || due.Before(*b.Oldest) {
			d := due.UTC()
			b.Oldest = &d
		}
	}
	if err := rows.Err(); err != nil {
		b.Error = err.Error()
	}
	b.Millis = float64(time.Since(start).Microseconds()) / 1000
	return b
}

var errNoQuery = errors.New("no repair source given, so the step's query is unknown")
