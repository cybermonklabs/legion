package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// queryCmd prints to out the SQL the Go file -source holds: the first Query call's of function
// -func, or constant -const's value, so a preflight EXPLAINs the code's own query by name.
func queryCmd(args []string, out io.Writer) error {
	fs := flag.NewFlagSet("query", flag.ContinueOnError)
	source := fs.String("source", "", "the Go file")
	fn := fs.String("func", "", "the function whose first Query call's SQL to print")
	name := fs.String("const", "", "the string constant whose value to print")
	if err := fs.Parse(args); err != nil {
		return err
	}
	var query string
	switch {
	case *source == "" || (*fn == "") == (*name == ""):
		return errors.New("query needs -source and one of -func or -const")
	case *fn != "":
		var err error
		if query, err = queryIn(*source, *fn, ""); err != nil {
			return err
		}
	default:
		file, err := parser.ParseFile(token.NewFileSet(), *source, nil, 0)
		if err != nil {
			return err
		}
		if query = stringValue(file, ast.NewIdent(*name)); query == "" {
			return fmt.Errorf("%s holds no string constant %s", *source, *name)
		}
	}
	_, err := fmt.Fprintln(out, query)
	return err
}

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
// second argument, a string literal or a constant of that file whose value is one (record.go names
// readGaveUp's query by the constant headGaveUp). It is an error where the file holds no such
// function or call, where the constant is not in it, or where the SQL does not name want.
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
				query = stringValue(file, call.Args[1])
			}
			return true
		})
		return false
	})
	if query == "" {
		return "", fmt.Errorf("%s: no Query call in %s naming a string literal or a constant of the file", path, fn)
	}
	if !strings.Contains(query, want) {
		return "", fmt.Errorf("%s: %s's query does not read %s", path, fn, want)
	}
	return query, nil
}

// stringValue is the string e holds: a string literal, or the value of a constant or variable of
// file declared as one; "" where e is neither.
func stringValue(file *ast.File, e ast.Expr) string {
	switch e := e.(type) {
	case *ast.BasicLit:
		if e.Kind == token.STRING {
			text, _ := strconv.Unquote(e.Value)
			return text
		}
	case *ast.Ident:
		for _, decl := range file.Decls {
			gen, ok := decl.(*ast.GenDecl)
			if !ok || gen.Tok != token.CONST && gen.Tok != token.VAR {
				continue
			}
			for _, spec := range gen.Specs {
				value, ok := spec.(*ast.ValueSpec)
				if !ok {
					continue
				}
				for i, name := range value.Names {
					if name.Name == e.Name && i < len(value.Values) {
						return stringValue(file, value.Values[i])
					}
				}
			}
		}
	}
	return ""
}

// The step's waits as production runs them (cievents.DefaultWaits and longestWait), the
// arguments of its query.
const (
	waitW       = 10 * time.Minute
	waitG       = 2 * time.Minute
	waitGJob    = 2 * time.Minute
	longestWait = 6 * time.Hour
)

// copyTTL is how long after storage a CI copy expires (contracts.GitHubCICopyTTL where the build
// has route D's receipts); the step's query takes the cutoff less it as $7 where it binds a seventh.
const copyTTL = 12 * time.Hour

// stepArgs are query's arguments at cutoff and now: the six every build's dueNeeds takes, and the
// copies' expiry cutoff where query binds a seventh.
func stepArgs(query string, cutoff, now time.Time) []any {
	args := []any{waitW.Microseconds(), waitG.Microseconds(), waitGJob.Microseconds(), cutoff, now, longestWait.Microseconds()}
	if strings.Contains(query, "$7") {
		args = append(args, cutoff.Add(-copyTTL))
	}
	return args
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
	rows, err := conn.Query(ctx, query, stepArgs(query, now, now)...)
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
