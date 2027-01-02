package pgchannels

import (
	"bytes"
	"cmp"
	"fmt"
	"go/ast"
	"go/parser"
	"go/printer"
	"go/token"
	"maps"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

type call struct {
	where, channel, payload string
}

// unreadStatement stands for the channel of a NOTIFY. The statement takes no parameter, so a key in it
// is part of a text that is put together at run time.
const unreadStatement = "{NOTIFY}"

func (c call) String() string {
	return fmt.Sprintf("%s sends %s on %s", c.where, cmp.Or(c.payload, "nothing"), c.channel)
}

var (
	notifyCall      = regexp.MustCompile(`(?i)pg_notify"?\s*\(`)
	notifyStatement = regexp.MustCompile(`(?im)(?:^|[;'$]|\b(?:begin|then|else|loop)\b)\s*(notify\s+(?:"[^"\n]+"|\{[^;\n]*?\}|[\w%$\[\]]+)*)\s*(?:[,;'$]|$)`)
	sqlParameter    = regexp.MustCompile(`\$(\d+)`)
	sqlLiteral      = regexp.MustCompile(`^'([a-z_0-9]*)'$`)
	castLiteral     = regexp.MustCompile(`^('[^']*')::text$`)
	stringConstant  = regexp.MustCompile(`(?m)^\s*(?:const\s+)?([A-Za-z]\w*)\s*(?:string\s*)?=\s*"([a-z_0-9]+)"$`)
	channelName     = regexp.MustCompile(`Channel$`)
)

func callsIn(where, sql string, argument func(n int) string) []call {
	var calls []call
	for _, at := range notifyCall.FindAllStringIndex(sql, -1) {
		arguments := sqlArguments(sql[at[1]:])
		if len(arguments) != 2 {
			calls = append(calls, call{where, "{unread}", sql[at[0]:]})
			continue
		}
		for i, text := range arguments {
			arguments[i] = sqlParameter.ReplaceAllStringFunc(strings.Join(strings.Fields(text), " "), func(parameter string) string {
				n, _ := strconv.Atoi(parameter[1:])
				return argument(n)
			})
			arguments[i] = castLiteral.ReplaceAllString(arguments[i], "$1")
		}
		channel, payload := arguments[0], arguments[1]
		if literal := sqlLiteral.FindStringSubmatch(channel); literal != nil {
			channel = literal[1]
		}
		if payload == "''" {
			payload = ""
		}
		calls = append(calls, call{where, channel, payload})
	}
	for _, statement := range notifyStatement.FindAllStringSubmatch(sql, -1) {
		calls = append(calls, call{where, unreadStatement, statement[1]})
	}
	return calls
}

func sqlArguments(sql string) []string {
	var arguments []string
	depth, from, quoted := 0, 0, false
	for i, letter := range sql {
		switch {
		case letter == '\'':
			quoted = !quoted
		case quoted:
		case letter == '(':
			depth++
		case letter == ',' && depth == 0:
			arguments = append(arguments, sql[from:i])
			from = i + 1
		case letter == ')' && depth == 0:
			return append(arguments, sql[from:i])
		case letter == ')':
			depth--
		}
	}
	return nil
}

type sources struct {
	files     map[string][]byte
	constants map[string]map[string]string
}

func readSources(files map[string][]byte) *sources {
	s := &sources{files: files, constants: map[string]map[string]string{}}
	for name, text := range files {
		s.readConstants(name, text)
	}
	return s
}

func (s *sources) readConstants(name string, text []byte) {
	directory := path.Dir(name)
	for _, constant := range stringConstant.FindAllSubmatch(text, -1) {
		if s.constants[directory] == nil {
			s.constants[directory] = map[string]string{}
		}
		s.constants[directory][string(constant[1])] = string(constant[2])
	}
}

func (s *sources) with(changed string, text []byte) *sources {
	next := &sources{files: maps.Clone(s.files), constants: maps.Clone(s.constants)}
	next.files[changed] = text
	delete(next.constants, path.Dir(changed))
	for name, text := range next.files {
		if path.Dir(name) == path.Dir(changed) {
			next.readConstants(name, text)
		}
	}
	return next
}

func (s *sources) channelConstants() []string {
	channels := map[string]bool{}
	for _, constants := range s.constants {
		for name, value := range constants {
			if channelName.MatchString(name) {
				channels[value] = true
			}
		}
	}
	return slices.Sorted(maps.Keys(channels))
}

type goPackage struct {
	*sources
	directory string
	set       *token.FileSet
	files     map[string]*ast.File
	uses      map[string][]*ast.CallExpr
	inFile    map[ast.Node]*ast.File
}

func (s *sources) calls() ([]call, error) {
	directories := map[string]bool{}
	for name, text := range s.files {
		if bytes.Contains(bytes.ToLower(text), []byte("notify")) || bytes.Contains(text, []byte(laneSwitch+"(")) {
			directories[path.Dir(name)] = true
		}
	}
	var calls []call
	for _, directory := range slices.Sorted(maps.Keys(directories)) {
		found, err := s.packageCalls(directory)
		if err != nil {
			return nil, err
		}
		calls = append(calls, found...)
	}
	return calls, nil
}

func (s *sources) packageCalls(directory string) ([]call, error) {
	p := &goPackage{sources: s, directory: directory, set: token.NewFileSet(), files: map[string]*ast.File{}, uses: map[string][]*ast.CallExpr{}, inFile: map[ast.Node]*ast.File{}}
	for name, text := range s.files {
		if path.Dir(name) != directory {
			continue
		}
		file, err := parser.ParseFile(p.set, name, text, parser.SkipObjectResolution)
		if err != nil {
			return nil, err
		}
		p.files[name] = file
		ast.Inspect(file, func(node ast.Node) bool {
			if used, ok := node.(*ast.CallExpr); ok {
				p.inFile[used] = file
				for _, argument := range used.Args {
					if name, ok := argument.(*ast.Ident); ok {
						p.uses[name.Name] = append(p.uses[name.Name], used)
					}
				}
			}
			return true
		})
	}
	var calls []call
	for _, name := range slices.Sorted(maps.Keys(p.files)) {
		calls = append(calls, p.callsOf(name, p.files[name])...)
	}
	return calls, nil
}

func (p *goPackage) callsOf(name string, file *ast.File) []call {
	var calls []call
	var parents []ast.Node
	add := func(sql string, in *ast.CallExpr, at int) {
		calls = append(calls, callsIn(name, sql, func(n int) string {
			if in == nil || at+n >= len(in.Args) {
				return fmt.Sprintf("{$%d}", n)
			}
			from := cmp.Or(p.inFile[in], file)
			if value, constant := p.constant(from, in.Args[at+n]); constant {
				return "'" + value + "'"
			}
			return "{" + p.print(in.Args[at+n]) + "}"
		})...)
	}
	ast.Inspect(file, func(node ast.Node) bool {
		if node == nil {
			parents = parents[:len(parents)-1]
			return true
		}
		parents = append(parents, node)
		if called, ok := node.(*ast.CallExpr); ok && calledName(called) == laneSwitch {
			for _, wake := range called.Args[min(laneSwitchWakes, len(called.Args)):] {
				calls = append(calls, call{name, p.text(file, wake), ""})
			}
		}
		expression, ok := node.(ast.Expr)
		if !ok || !isText(expression) {
			return true
		}
		sql := p.text(file, expression)
		parents = parents[:len(parents)-1]
		if !notifyCall.MatchString(sql) && !notifyStatement.MatchString(sql) {
			return false
		}
		switch parent := parents[len(parents)-1].(type) {
		case *ast.CallExpr:
			add(sql, parent, slices.Index(parent.Args, expression))
		case *ast.ValueSpec:
			users := p.uses[parent.Names[slices.Index(parent.Values, expression)].Name]
			for _, user := range users {
				at := slices.IndexFunc(user.Args, func(argument ast.Expr) bool {
					used, ok := argument.(*ast.Ident)
					return ok && used.Name == parent.Names[slices.Index(parent.Values, expression)].Name
				})
				add(sql, user, at)
			}
			if len(users) == 0 {
				add(sql, nil, 0)
			}
		default:
			add(sql, nil, 0)
		}
		return false
	})
	return calls
}

// laneSwitch is cievents.SetServing, which notifies each channel that its caller names from argument
// laneSwitchWakes on.
const (
	laneSwitch      = "SetServing"
	laneSwitchWakes = 4
)

func calledName(called *ast.CallExpr) string {
	switch function := called.Fun.(type) {
	case *ast.Ident:
		return function.Name
	case *ast.SelectorExpr:
		return function.Sel.Name
	}
	return ""
}

func isText(expression ast.Expr) bool {
	switch e := expression.(type) {
	case *ast.BasicLit:
		return e.Kind == token.STRING
	case *ast.BinaryExpr:
		return e.Op == token.ADD && (isText(e.X) || isText(e.Y))
	}
	return false
}

func (p *goPackage) text(file *ast.File, expression ast.Expr) string {
	switch e := expression.(type) {
	case *ast.BasicLit:
		if text, err := strconv.Unquote(e.Value); err == nil {
			return text
		}
	case *ast.BinaryExpr:
		return p.text(file, e.X) + p.text(file, e.Y)
	}
	if value, constant := p.constant(file, expression); constant {
		return value
	}
	return "{" + p.print(expression) + "}"
}

func (p *goPackage) constant(file *ast.File, expression ast.Expr) (string, bool) {
	directory, name := p.directory, ""
	switch e := expression.(type) {
	case *ast.Ident:
		name = e.Name
	case *ast.SelectorExpr:
		from, ok := e.X.(*ast.Ident)
		if !ok {
			return "", false
		}
		name, directory = e.Sel.Name, ""
		for _, imported := range file.Imports {
			at, _ := strconv.Unquote(imported.Path.Value)
			if imported.Name != nil && imported.Name.Name == from.Name || imported.Name == nil && path.Base(at) == from.Name {
				directory = strings.Replace(at, "github.com/sjawhar/envoy", "packages/envoy", 1)
				if moved := strings.Replace(at, "github.com/sjawhar/envoy/internal/dispatch", "dispatch/internal", 1); p.constants[moved] != nil {
					directory = moved
				}
			}
		}
	}
	value, ok := p.constants[directory][name]
	return value, ok
}

func (p *goPackage) print(expression ast.Expr) string {
	var text bytes.Buffer
	_ = printer.Fprint(&text, p.set, expression)
	return text.String()
}
