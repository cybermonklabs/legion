//go:build ignore

package main

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/parser"
	"go/printer"
	"go/token"
	"go/types"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

var consumerCalls = []string{
	"CreateConsumer", "CreateOrUpdateConsumer", "UpdateConsumer", "AddConsumer",
	"CreatePushConsumer", "CreateOrUpdatePushConsumer", "OrderedConsumer", "PullSubscribe",
}

var consumeCalls = []string{"Consume", "Messages", "Fetch", "FetchNoWait", "FetchBytes", "Next"}

type consumer struct {
	File    string `json:"file"`
	Line    int    `json:"line"`
	Form    string `json:"form"`
	Durable string `json:"durable"`
	Filter  string `json:"filter"`
	PerRole bool   `json:"per_role"`
}

type delivery struct {
	File      string   `json:"file"`
	Listener  bool     `json:"in_the_listener"`
	Consumes  []string `json:"consumes"`
	Publishes []string `json:"publishes_to_agent_subject"`
}

func (r *runner) engineInventory(present []string) ([]consumer, []delivery) {
	consumers := []consumer{}
	deliveries := []delivery{}
	for _, file := range present {
		if path.Ext(file) != ".go" || strings.HasSuffix(file, "_test.go") {
			continue
		}
		src, err := os.ReadFile(filepath.Join(r.headTree, filepath.FromSlash(file)))
		if err != nil {
			r.finding("engine", "%s: cannot read it: %v", file, err)
			continue
		}
		fset := token.NewFileSet()
		parsed, err := parser.ParseFile(fset, file, src, parser.ParseComments|parser.SkipObjectResolution)
		if err != nil {
			r.finding("engine", "%s: cannot parse it: %v", file, err)
			continue
		}
		if buildConstraint(parsed) == "ignore" {
			continue
		}
		info := checkOpaque(fset, append([]*ast.File{parsed}, packageFiles(fset, r.headTree, file, parsed.Name.Name, parser.SkipObjectResolution)...), r.packageName)
		imports := map[string]string{}
		readsNATS := false
		for _, spec := range parsed.Imports {
			importPath, err := strconv.Unquote(spec.Path.Value)
			if err != nil {
				continue
			}
			if strings.HasPrefix(importPath, "github.com/nats-io/") {
				readsNATS = true
			}
			local := r.packageName(importPath)
			if spec.Name != nil {
				local = spec.Name.Name
			}
			imports[local] = importPath
		}
		text := func(expr ast.Expr) string {
			var buf bytes.Buffer
			if err := printer.Fprint(&buf, fset, expr); err != nil {
				return "?"
			}
			return buf.String()
		}
		inCall := map[*ast.CompositeLit]bool{}
		var found []consumer
		var consumes, publishes []string
		ast.Inspect(parsed, func(n ast.Node) bool {
			switch x := n.(type) {
			case *ast.CallExpr:
				sel, ok := x.Fun.(*ast.SelectorExpr)
				if !ok {
					return true
				}
				line := fset.Position(x.Pos()).Line
				name := sel.Sel.Name
				switch {
				case slices.Contains(consumerCalls, name):
					c := consumer{File: file, Line: line, Form: "call " + text(sel)}
					for _, arg := range x.Args {
						if lit := consumerConfig(info, arg); lit != nil {
							inCall[lit] = true
							c.Durable, c.Filter = configFields(lit, text)
						}
					}
					if name == "PullSubscribe" && len(x.Args) >= 2 {
						c.Filter, c.Durable = text(x.Args[0]), text(x.Args[1])
					}
					if c.Durable == "" && c.Filter == "" && len(x.Args) > 0 {
						c.Durable = "(the config " + text(x.Args[len(x.Args)-1]) + ")"
					}
					found = append(found, c)
				case name == "Durable" && imports[identName(sel.X)] == "github.com/nats-io/nats.go" && len(x.Args) == 1:
					found = append(found, consumer{File: file, Line: line, Form: "option " + text(sel), Durable: text(x.Args[0])})
				case slices.Contains(consumeCalls, name) && readsNATS:
					consumes = append(consumes, fmt.Sprintf("%s:%d: %s", file, line, text(sel)))
				case name == "AgentSubject" || name == "LegacyAgentSubject":
					publishes = append(publishes, fmt.Sprintf("%s:%d: %s", file, line, text(sel)))
				}
			case *ast.CompositeLit:
				if lit := consumerConfig(info, x); lit != nil && !inCall[lit] {
					form := "ConsumerConfig literal"
					if lit.Type != nil {
						form = text(lit.Type) + " literal"
					}
					c := consumer{File: file, Line: fset.Position(x.Pos()).Line, Form: form}
					c.Durable, c.Filter = configFields(lit, text)
					found = append(found, c)
				}
			case *ast.BasicLit:
				if x.Kind == token.STRING && strings.Contains(x.Value, "notifications.agent.") {
					publishes = append(publishes, fmt.Sprintf("%s:%d: %s", file, fset.Position(x.Pos()).Line, x.Value))
				}
			}
			return true
		})
		for _, c := range found {
			c.PerRole = namesARole(c.Durable)
			if c.PerRole {
				r.finding("engine", "%s:%d: %s creates a durable named per role: %s", c.File, c.Line, c.Form, c.Durable)
			}
			consumers = append(consumers, c)
		}
		if len(consumes) == 0 && len(publishes) == 0 {
			continue
		}
		d := delivery{File: file, Listener: under(file, listenerRoot), Consumes: emptyIfNil(consumes), Publishes: emptyIfNil(publishes)}
		if !d.Listener && len(consumes) > 0 && len(publishes) > 0 {
			r.finding("engine", "%s: a second delivery engine outside %s: it reads stored messages (%s) and publishes to a session's agent subject (%s)", file, listenerRoot, strings.Join(consumes, "; "), strings.Join(publishes, "; "))
		}
		deliveries = append(deliveries, d)
	}
	slices.SortFunc(consumers, func(a, b consumer) int {
		if n := strings.Compare(a.File, b.File); n != 0 {
			return n
		}
		if a.Line != b.Line {
			return a.Line - b.Line
		}
		return strings.Compare(a.Form, b.Form)
	})
	slices.SortFunc(deliveries, func(a, b delivery) int { return strings.Compare(a.File, b.File) })
	return consumers, deliveries
}

func emptyIfNil(list []string) []string {
	if list == nil {
		return []string{}
	}
	slices.Sort(list)
	return list
}

func identName(expr ast.Expr) string {
	if id, ok := expr.(*ast.Ident); ok {
		return id.Name
	}
	return ""
}

func consumerConfig(info *types.Info, expr ast.Expr) *ast.CompositeLit {
	if unary, ok := expr.(*ast.UnaryExpr); ok && unary.Op == token.AND {
		expr = unary.X
	}
	lit, ok := expr.(*ast.CompositeLit)
	if !ok {
		return nil
	}
	if named, ok := types.Unalias(info.TypeOf(lit)).(*types.Named); ok && named.Obj().Name() == "ConsumerConfig" {
		return lit
	}
	return nil
}

func configFields(lit *ast.CompositeLit, text func(ast.Expr) string) (string, string) {
	fields := map[string]string{}
	for _, element := range lit.Elts {
		if kv, ok := element.(*ast.KeyValueExpr); ok {
			fields[identName(kv.Key)] = text(kv.Value)
		}
	}
	durable := fields["Durable"]
	if durable == "" {
		durable = fields["Name"]
	}
	filter := fields["FilterSubject"]
	if filter == "" {
		filter = fields["FilterSubjects"]
	}
	return durable, filter
}

func namesARole(expr string) bool {
	return strings.Contains(strings.ToLower(expr), "role")
}
