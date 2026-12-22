package program

import (
	"cmp"
	"fmt"
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/lint/internal/report"
	"github.com/sjawhar/envoy/internal/lint/internal/sqltext"
)

// ReadKind is how a value the capability census reads at a sink is read where it meets it: the
// status a WritesStatus site writes, the code a status is the status of, or an error or a code a
// function hands a refusal writer or returns.
type ReadKind uint8

const (
	// ReadNone is an argument of a named call that holds no status: one of another type than an
	// integer.
	ReadNone ReadKind = iota
	// ReadConstant is the integer constant Value.
	ReadConstant
	// ReadParam is the function's parameter Value, which its body never assigns or takes the
	// address of; for a func value, Value -1 is the receiver of a method of a func type.
	ReadParam
	// ReadCode is CodePackage's variable Name.
	ReadCode
	// ReadCodeStatus is the status of the code Of[0] reads, which a method of CodePackage's Code
	// that takes nothing and answers an integer answers.
	ReadCodeStatus
	// ReadResult is result Value of a call. For a status, Name is the function called ("api.F",
	// "api.T.M"), and Of reads its first argument of CodePackage's Code and its first int one,
	// ReadNone where it has none. For an error, a code or a func value, the call is a static call of
	// a function of the module, or a call of a method of a named interface of the module, whose Name
	// is InterfaceResult and the interface as types.TypeString writes it, and whose Of[0] is the
	// call as an unread origin, which the capability census reads where a type outside the module
	// can be the interface's value (Conversion).
	ReadResult
	// ReadEither is one of the values Of reads: a local the body gives more than one value.
	ReadEither
	// ReadNil is nil, or the zero value an error or a code takes where it is declared with none.
	ReadNil
	// ReadBuilt is a value of the named error type Name, built or converted to.
	ReadBuilt
	// ReadVar is the package-level variable Name.
	ReadVar
	// ReadNotFound is the error of a pgx read of one row: the Scan of a row a QueryRow on a
	// DatabaseReceivers type or a pgx.BatchResults answers, or pgx.CollectOneRow's or
	// pgx.CollectExactlyOneRow's, which is pgx.ErrNoRows where no row is found. Name is what a
	// stop pins a Scan's statement by (Sink.rowPin): its hash (statementHash), or "built <index>"
	// for one the function builds at run time (Sink.Built); empty where neither can.
	ReadNotFound
	// ReadField is a status read off the field Name, "<path>.<type>.<field>" (the capability census
	// follows a field a ResponseWriter wrapper keeps its own WriteHeader's status in).
	ReadField
	// ReadDatabase is the database's own error (databaseError): a statement method's of a
	// DatabaseReceivers type, a pgx.BatchResults' Exec, Query and Close, a pgx.Rows' or a
	// pgx.CollectableRow's Err and Scan, and pgx.CollectRows', pgx.ForEachRow's and
	// pgx.BeginTxFunc's. It is a refusal only through a mapping a writer or the write names.
	ReadDatabase
	// ReadParamCall is result Result of a call of the function's func parameter Value (-1 its
	// receiver), which the body never assigns: the capability census's reading of a ReadFuncCall
	// through that parameter, which it follows into the returns of each function a call of the
	// function gives there.
	ReadParamCall
	// ReadVariadic is an element of the function's variadic parameter Value, which a range over it
	// reads: the census follows each argument a call of the function lists there.
	ReadVariadic
	// ReadCallback is result Result of the function that argument Value of Call passes, a function
	// a collector of pgx calls back (pgx.CollectRows and the others), or a function callbackErrors
	// names calls: the capability census follows that function's returns.
	ReadCallback
	// ReadHook is the error of each function hook Value of Call, a call of a method hookErrors
	// names, runs: the functions of the module its receiver holds there (CallSite.Hooks), whose
	// returns the capability census follows.
	ReadHook
	// ReadRowParam is the error of the Scan into inert destinations of the function's pgx.Row
	// parameter Value, which the body never assigns: a read of one row (ReadNotFound, At the Scan)
	// where a call of the function passes a row a QueryRow answers, which the capability census
	// reads at each call site (Call.Rows), and unread where it passes any other row. Variadic, where
	// set, is the index+1 of the function's variadic parameter whose arguments the destinations
	// take, inert only where the call gives inert ones (Call.InertVariadic).
	ReadRowParam
	// ReadOutside is the error of a call outside the module that the capability census may read as
	// carrying no error a writer maps: Name is "<path>.<function>" (a method by its type, and a
	// method of a package-level variable by the variable), and Value is 1 where the call meets the
	// condition of its form: fmt.Errorf's format that wrapOperands reads and that holds no %w,
	// errors.New and context.Context's Err always, and any other function, or method of a
	// package-level variable of an inert type, where every argument is inert (inert). As a func
	// value (FuncOrigins), it is result Result of Call, a call of a function outside the module (a
	// context's cancel function; in a Read, Call is the call's index + 1 in Calls where the summary
	// keeps it, as it keeps a call of an interface's method), which runs that code and what it can
	// run of the module through the call's arguments: Of reads each argument of a func type, an
	// interface type or a named type of the module with methods (ReadArgument).
	ReadOutside
	// ReadArgument is argument Value of a call that runs a function outside the module, one whose
	// value can run code of the module: Of reads one of a func type as a func value; one of an
	// interface type or of a named type of the module with methods can run the methods of each
	// type of the module that can be its value. In an Origin, Expr is the argument; in a Read,
	// Strings[Name] is its type, "<path>.<name>" for a named type of the module, and Interface,
	// for an interface, the index + 1 in Interfaces of that interface.
	ReadArgument
	// ReadFuncCall is result Result of Call, a call through a func value, which Of reads as a func
	// value (FuncOrigins); Name is the call as an unread origin names it, which the capability
	// census reads where it cannot follow the func value.
	ReadFuncCall
	// ReadFunc is a function a func value names: a function literal or a function expression
	// (Origin's Expr), a method value of an interface among them; in a Read, Value is the function
	// as a Value's Func names it, or, where Interface is set, the method's index in
	// Interfaces[Interface-1].Methods, which each type of the module that implements it runs.
	ReadFunc
	// ReadCapture is a variable a function literal captures, which the function that declares it
	// never assigns after the literal: Of reads it as a func value in that function's frame
	// (Sink.Captured), which is Functions[Value-1] in a Read; Var in an Origin.
	ReadCapture
	// ReadStored is a func value held in a package-level variable or a field, or an element of a
	// slice, an array or a map of them held there, at any depth (m.viewers[id][key]): Var in an
	// Origin, and in a Read Strings[Name], the variable's or the field's key (Store).
	ReadStored
	// ReadInert is a func value that runs nothing a rule reads: a function or a literal of the
	// module the summary keeps none of, since it keeps each one that can, or a function outside
	// the module, which runs no function of the module but those its call passes, each of which
	// the census enters at that call. In a Read, Strings[Name] is a literal's Ref, "<path>.<name>"
	// (literalRef), which Package.Unkept or Package.Idle lists with what it runs outside the
	// module, and empty for any other value.
	ReadInert
	// ReadUnread is any other value: a field, an element, a map's value, a pointee, a local whose
	// address is taken or that a function literal assigns, a captured variable (but a func value),
	// a range's variable over anything but a slice or an array literal or a variadic parameter (but
	// a func value), a type switch's variable, a channel receive, recover, a type assertion, and
	// the result of a call of a method of an interface that is no named interface of the module and
	// of a method of a kept value outside the module, but a wrap of errors and the database's own.
	// Name says which (unreadOf).
	ReadUnread
)

// Read is how a value is read (ReadKind), as the summary keeps it: Name is Strings[Name], and
// Call, for a ReadResult of an error or a code and for a ReadCallback, the index + 1 in Calls of
// its call; In, for a ReadResult whose call a function literal the reading function holds makes
// (a value the literal assigns to a variable of the reading function), the index + 1 in
// Functions of that literal, whose Calls Call indexes. Result is the result a ReadParamCall or a
// ReadCallback reads, and Ended marks a value whose pgx.ErrNoRows the body tests with errors.Is
// and leaves on every path to it. Interface is the index + 1 in Interfaces of the interface of a
// ReadArgument or of a ReadFunc's method.
type Read struct {
	Kind      ReadKind
	Value     int
	Name      int
	Call      int
	In        int
	Result    int
	Variadic  int
	Ended     bool
	Interface int
	Of        []Read
}

// Returned is where one result of a function, an error or a code, comes from at its returns.
type Returned struct {
	Result int
	From   []Read
}

// Origin is a Read as the syntax gives it: Name is the name itself, Call the call a ReadResult
// reads a result of, At, for a ReadNotFound, the read's call, Expr a ReadFunc's function
// expression or a ReadArgument's argument, and Var the variable of a ReadCapture or a ReadStored,
// or the field of a ReadUnread that reads an error off a field. Elements marks a ReadCapture of a
// slice, an array or a map of func values, read as its elements (Sink.CapturedElements).
type Origin struct {
	Kind     ReadKind
	Value    int
	Name     string
	Call     *ast.CallExpr
	At       token.Pos
	Result   int
	Variadic int
	Ended    bool
	Elements bool
	Expr     ast.Expr
	Var      *types.Var
	Of       []Origin
}

// InterfaceResult begins the Name of a ReadResult of a call of a method of an interface.
const InterfaceResult = "iface "

// StatusSite is one WritesStatus site of a body: a WriteHeader call on a value with
// net/http.ResponseWriter's methods, whose status Reads[0] reads (Name empty); a call of a
// function outside the module that hands such a value to a parameter declared
// net/http.ResponseWriter, a call of a method of net/http.ResponseController, or one of
// net/http.Hijacker's Hijack, by Name, the function's package path and its name there
// ("net/http.Error", "net/http.Handler.ServeHTTP"), with Reads reading each argument; or a store
// to an int field of such a value, a status the value can write back, by Name
// "store <path>.<type>.<field>", with Reads[0] reading the value stored (unread for an increment
// or an address taken).
type StatusSite struct {
	At    token.Pos
	Name  string
	Reads []Origin
}

// Returns is where one result of a function, an error or a code, comes from at its returns.
type Returns struct {
	Result int
	From   []Origin
}

// Sink reads one function body as the capability census reads what it hands a sink: each
// WritesStatus site, where a status, a code or an error it holds comes from, and where each result
// it returns comes from. A value is followed to a constant, CodePackage's variable, nil, an error
// built or converted to, a package-level variable, a pgx read of one row, a parameter the body
// never assigns, a call's result, through a local the body gives each value it holds and whose
// address it never takes, through a range's variable over a slice or an array literal to each
// element, and through a wrap of errors to what it wraps (fmt.Errorf's %w operands, errors.Join's
// operands); any other value is unread.
type Sink struct {
	info     *types.Info
	body     *ast.BlockStmt
	params   []*types.Var
	results  []*types.Var
	recv     *types.Var
	variadic bool
	locals   map[*types.Var]*assignments
	returned []Returns
	read     bool
	// funcReturned is FuncReturns, once read.
	funcReturned *[]Returns
	// loops are the body's for and range statements, and jumps whether it holds a goto (reaches).
	loops []ast.Node
	jumps bool
	// bodies, where ReadBodies sets it, answers the body of a function of the package.
	bodies func(*types.Func) *ast.BlockStmt
	// built is the statement of each QueryRow of the body that Built reads, once read.
	built *[]ast.Expr
}

// assignments are the values a local takes in the body, or unread where it takes one the census
// cannot follow.
type assignments struct {
	values []assigned
	unread bool
}

// assigned is one value of a local: an expression, result index of a call, the zero value, an
// element of the variadic parameter variadic - 1, which a range over it gives, or, for a func
// value, an element of the slice, array or map element, which a range over it gives.
type assigned struct {
	value    ast.Expr
	call     *ast.CallExpr
	result   int
	zero     bool
	variadic int
	element  ast.Expr
}

// NewSink reads body, the body of a function of signature sig.
func NewSink(info *types.Info, body *ast.BlockStmt, sig *types.Signature) *Sink {
	s := &Sink{info: info, body: body}
	if sig != nil {
		s.params = slices.Collect(sig.Params().Variables())
		s.results = slices.Collect(sig.Results().Variables())
		s.recv = sig.Recv()
		s.variadic = sig.Variadic()
	}
	return s
}

// Sites is each WritesStatus site of the body, but its function literals', in source order.
func (s *Sink) Sites() []StatusSite {
	var sites []StatusSite
	store := func(target ast.Expr, read Origin) {
		if name := s.statusField(target); name != "" {
			sites = append(sites, StatusSite{At: target.Pos(), Name: "store " + name, Reads: []Origin{read}})
		}
	}
	ast.Inspect(s.body, func(visited ast.Node) bool {
		switch x := visited.(type) {
		case *ast.FuncLit:
			return false
		case *ast.CallExpr:
			if site, ok := s.site(x); ok {
				sites = append(sites, site)
			}
		case *ast.AssignStmt:
			for index, target := range x.Lhs {
				if (x.Tok == token.ASSIGN || x.Tok == token.DEFINE) && len(x.Lhs) == len(x.Rhs) {
					store(target, s.status(x.Rhs[index]))
				} else {
					store(target, s.unreadOf(target))
				}
			}
		case *ast.IncDecStmt:
			store(x.X, s.unreadOf(x.X))
		case *ast.UnaryExpr:
			if x.Op == token.AND {
				store(x.X, s.unreadOf(x.X))
			}
		case *ast.CompositeLit:
			if RespondsAsWriter(s.info.TypeOf(x)) {
				for _, element := range x.Elts {
					if pair, ok := element.(*ast.KeyValueExpr); ok {
						if key, ok := pair.Key.(*ast.Ident); ok && isInt(s.info.TypeOf(pair.Value)) {
							sites = append(sites, StatusSite{At: key.Pos(), Name: "store " + namedName(s.info.TypeOf(x)) + "." + key.Name,
								Reads: []Origin{s.status(pair.Value)}})
						}
					}
				}
			}
		}
		return true
	})
	return sites
}

// statusField is "<path>.<type>.<field>" where target is an int field of a value with
// net/http.ResponseWriter's methods, and "" for any other target.
func (s *Sink) statusField(target ast.Expr) string {
	selector, ok := ast.Unparen(target).(*ast.SelectorExpr)
	if !ok {
		return ""
	}
	selection, ok := s.info.Selections[selector]
	if !ok || selection.Kind() != types.FieldVal || !isInt(selection.Type()) || !RespondsAsWriter(selection.Recv()) {
		return ""
	}
	if name := namedName(selection.Recv()); name != "" {
		return name + "." + selector.Sel.Name
	}
	return ""
}

func (s *Sink) site(c *ast.CallExpr) (StatusSite, bool) {
	fn := calledFunc(s.info, c)
	if fn == nil || fn.Pkg() == nil {
		return StatusSite{}, false
	}
	sig := fn.Signature()
	if fn.Name() == "WriteHeader" && sig.Recv() != nil && len(c.Args) == 1 {
		if selector, ok := ast.Unparen(c.Fun).(*ast.SelectorExpr); ok && RespondsAsWriter(s.info.TypeOf(selector.X)) {
			return StatusSite{At: c.Pos(), Reads: []Origin{s.status(c.Args[0])}}, true
		}
	}
	if report.InModule(fn.Pkg().Path()) {
		return StatusSite{}, false
	}
	name := fn.Pkg().Path() + "." + functionName(fn)
	recv := ""
	if sig.Recv() != nil {
		recv = namedName(sig.Recv().Type())
	}
	takesWriter := false
	for param := range sig.Params().Variables() {
		takesWriter = takesWriter || namedName(param.Type()) == "net/http.ResponseWriter"
	}
	if !takesWriter && recv != "net/http.ResponseController" && name != "net/http.Hijacker.Hijack" {
		return StatusSite{}, false
	}
	site := StatusSite{At: c.Pos(), Name: name, Reads: make([]Origin, len(c.Args))}
	for index, argument := range c.Args {
		if isInt(s.info.TypeOf(argument)) {
			site.Reads[index] = s.status(argument)
		}
	}
	return site, true
}

// RespondsAsWriter reports whether a value of t has net/http.ResponseWriter's methods, Header,
// Write and WriteHeader, by itself or through its pointer.
func RespondsAsWriter(t types.Type) bool {
	if t == nil {
		return false
	}
	for _, each := range []types.Type{t, types.NewPointer(t)} {
		set := types.NewMethodSet(each)
		if set.Lookup(nil, "Header") != nil && set.Lookup(nil, "Write") != nil && set.Lookup(nil, "WriteHeader") != nil {
			return true
		}
	}
	return false
}

// Origins is where expression, an error or a code of the body, comes from.
func (s *Sink) Origins(expression ast.Expr) []Origin {
	if isCode(s.info.TypeOf(expression)) {
		return s.values(expression, readsCode, map[*types.Var]bool{})
	}
	return s.values(expression, readsError, map[*types.Var]bool{})
}

// FuncOrigins is where expression, a func value of the body, comes from: a function literal or a
// function expression, an interface's method value among them (ReadFunc), nil, a parameter the
// body never assigns or the receiver of a method of a func type (ReadParam), a call's result
// (ReadResult, ReadOutside, ReadFuncCall), a capture (ReadCapture), a package-level variable or a
// field, or an element of a slice, an array or a map held in one, and a context's value under a
// key type, asserted (ReadStored with no Var, its Name the key, contextLoad), through a local the
// body gives each value it holds, a slice it builds, a range over such a slice and a conversion;
// any other value is unread.
func (s *Sink) FuncOrigins(expression ast.Expr) []Origin {
	return s.values(expression, readsFunc, map[*types.Var]bool{})
}

// Spread is the call whose results c, a call of the body, passes as its arguments (f(g())), nil
// for any other call.
func (s *Sink) Spread(c *ast.CallExpr) *ast.CallExpr {
	if len(c.Args) != 1 {
		return nil
	}
	inner, ok := ast.Unparen(c.Args[0]).(*ast.CallExpr)
	if !ok {
		return nil
	}
	if _, tuple := s.info.TypeOf(inner).(*types.Tuple); !tuple {
		return nil
	}
	return inner
}

// ResultOrigins is where result index of c, a call of the body, comes from, as the error or the
// code it is.
func (s *Sink) ResultOrigins(c *ast.CallExpr, index int) []Origin {
	as := readsError
	if tuple, ok := s.info.TypeOf(c).(*types.Tuple); ok && index < tuple.Len() && isCode(tuple.At(index).Type()) {
		as = readsCode
	}
	return []Origin{s.result(c, index, as, map[*types.Var]bool{})}
}

// Returns is where each result of the function that is an error or a code comes from at each of
// the body's returns, but its function literals'.
func (s *Sink) Returns() []Returns {
	if s.read {
		return s.returned
	}
	s.read = true
	var returned []Returns
	defer func() { s.returned = returned }()
	for index, result := range s.results {
		as := readsError
		switch {
		case isCode(result.Type()):
			as = readsCode
		case !types.Implements(result.Type(), errorInterface):
			continue
		}
		if from := s.returnedAs(index, as); len(from) > 0 {
			returned = append(returned, Returns{Result: index, From: from})
		}
	}
	return returned
}

// FuncReturns is where each result of the function of a func type comes from at each of the
// body's returns, but its function literals', as a func value.
func (s *Sink) FuncReturns() []Returns {
	if s.funcReturned != nil {
		return *s.funcReturned
	}
	var returned []Returns
	for index, result := range s.results {
		if _, isFunc := result.Type().Underlying().(*types.Signature); !isFunc {
			continue
		}
		if from := s.returnedAs(index, readsFunc); len(from) > 0 {
			returned = append(returned, Returns{Result: index, From: from})
		}
	}
	s.funcReturned = &returned
	return returned
}

// returnedAs is where result index comes from at each of the body's returns, but its function
// literals', read as as reads it, each origin once.
func (s *Sink) returnedAs(index int, as valueKind) []Origin {
	var from []Origin
	add := func(origins ...Origin) {
		for _, origin := range origins {
			if !slices.ContainsFunc(from, func(held Origin) bool { return sameOrigin(held, origin) }) {
				from = append(from, origin)
			}
		}
	}
	ast.Inspect(s.body, func(visited ast.Node) bool {
		switch x := visited.(type) {
		case *ast.FuncLit:
			return false
		case *ast.ReturnStmt:
			switch {
			case len(x.Results) == len(s.results):
				add(s.values(x.Results[index], as, map[*types.Var]bool{})...)
			case len(x.Results) == 1:
				if c, ok := ast.Unparen(x.Results[0]).(*ast.CallExpr); ok {
					add(s.result(c, index, as, map[*types.Var]bool{}))
				} else {
					add(Origin{Kind: ReadUnread})
				}
			case len(x.Results) == 0:
				add(s.local(s.results[index], x.Pos(), as, map[*types.Var]bool{})...)
			default:
				add(Origin{Kind: ReadUnread})
			}
		}
		return true
	})
	return from
}

// StatusReturns is where result index of the function, an integer, comes from at each of the
// body's returns, but its function literals', read as a status.
func (s *Sink) StatusReturns(index int) []Origin {
	if index >= len(s.results) || !isInt(s.results[index].Type()) {
		return []Origin{{Kind: ReadUnread}}
	}
	var from []Origin
	ast.Inspect(s.body, func(visited ast.Node) bool {
		switch x := visited.(type) {
		case *ast.FuncLit:
			return false
		case *ast.ReturnStmt:
			switch {
			case len(x.Results) == len(s.results):
				from = append(from, s.values(x.Results[index], readsStatus, map[*types.Var]bool{})...)
			case len(x.Results) == 0:
				from = append(from, s.local(s.results[index], x.Pos(), readsStatus, map[*types.Var]bool{})...)
			default:
				from = append(from, Origin{Kind: ReadUnread})
			}
		}
		return true
	})
	return from
}

// sameOrigin reports whether x and y are one origin.
func sameOrigin(x, y Origin) bool {
	if x.Kind != y.Kind || x.Value != y.Value || x.Name != y.Name || x.Call != y.Call || x.At != y.At || x.Result != y.Result || x.Variadic != y.Variadic || x.Ended != y.Ended ||
		x.Elements != y.Elements || x.Expr != y.Expr || x.Var != y.Var || len(x.Of) != len(y.Of) {
		return false
	}
	for index := range x.Of {
		if !sameOrigin(x.Of[index], y.Of[index]) {
			return false
		}
	}
	return true
}

// valueKind is what a value Sink follows is: a status, a code, an error or a func value.
type valueKind uint8

const (
	readsStatus valueKind = iota
	readsCode
	readsError
	readsFunc
)

// StatusOf is where expression, a status, comes from.
func (s *Sink) StatusOf(expression ast.Expr) Origin {
	return s.status(expression)
}

// CodeOf is where expression, a code, comes from.
func (s *Sink) CodeOf(expression ast.Expr) Origin {
	return s.code(expression)
}

func (s *Sink) status(expression ast.Expr) Origin {
	return either(s.values(expression, readsStatus, map[*types.Var]bool{}))
}

func (s *Sink) code(expression ast.Expr) Origin {
	return either(s.values(expression, readsCode, map[*types.Var]bool{}))
}

// either is origins as one: the one it holds, or each of them, or none.
func either(origins []Origin) Origin {
	switch len(origins) {
	case 0:
		return Origin{Kind: ReadNone}
	case 1:
		return origins[0]
	}
	return Origin{Kind: ReadEither, Of: origins}
}

func (s *Sink) values(expression ast.Expr, as valueKind, seen map[*types.Var]bool) []Origin {
	if as == readsFunc {
		return s.funcValues(expression, seen)
	}
	if as == readsStatus {
		if value := s.info.Types[expression].Value; value != nil {
			if number, ok := intValue(value); ok {
				return []Origin{{Kind: ReadConstant, Value: number}}
			}
		}
	}
	unread := []Origin{s.unreadOf(expression)}
	switch x := ast.Unparen(expression).(type) {
	case *ast.Ident:
		switch object := s.info.Uses[x].(type) {
		case *types.Nil:
			return []Origin{{Kind: ReadNil}}
		case *types.Var:
			origins := s.variable(object, x.Pos(), as, seen)
			ended := as == readsError && s.endsNoRows(object, x)
			for index := range origins {
				origins[index].Ended = origins[index].Ended || ended
				if origins[index].Kind == ReadUnread && origins[index].Name == "" {
					origins[index].Name = s.unreadOf(x).Name
				}
			}
			return origins
		}
	case *ast.SelectorExpr:
		if selection, selected := s.info.Selections[x]; selected {
			field, isField := selection.Obj().(*types.Var)
			isField = isField && selection.Kind() == types.FieldVal
			if isField && as == readsStatus {
				if recv := namedName(selection.Recv()); recv != "" {
					return []Origin{{Kind: ReadField, Name: recv + "." + field.Name()}}
				}
			}
			if isField && as == readsError {
				unread[0].Var = field
			}
			return unread
		}
		if variable, ok := s.info.Uses[x.Sel].(*types.Var); ok {
			return s.variable(variable, x.Pos(), as, seen)
		}
	case *ast.UnaryExpr:
		if x.Op != token.AND || as != readsError {
			break
		}
		switch operand := ast.Unparen(x.X).(type) {
		case *ast.CompositeLit:
			return s.values(operand, as, seen)
		case *ast.Ident:
			// The address of a variable of a named error type is a value of that type alone, whatever
			// the variable holds.
			if name := errorTypeName(s.info.TypeOf(x)); name != "" {
				return []Origin{{Kind: ReadBuilt, Name: name}}
			}
		}
	case *ast.CompositeLit:
		if name := errorTypeName(s.info.TypeOf(x)); name != "" && as == readsError {
			return []Origin{s.builtError(x, name, seen)}
		}
	case *ast.CallExpr:
		if value, ok := s.info.Types[x.Fun]; ok && value.IsType() {
			switch {
			case as == readsError && errorTypeName(value.Type) != "":
				return []Origin{{Kind: ReadBuilt, Name: errorTypeName(value.Type)}}
			case as == readsError && len(x.Args) == 1 && types.IsInterface(value.Type):
				// A conversion to an interface keeps its operand's dynamic value.
				return s.values(x.Args[0], as, seen)
			case as == readsStatus && len(x.Args) == 1:
				return s.values(x.Args[0], as, seen)
			}
			return unread
		}
		return []Origin{s.result(x, 0, as, seen)}
	}
	return unread
}

// builtError is lit, a composite literal of the named error type name, as a ReadBuilt. Where the type's
// matching methods are of the forms unwraps reads, Value is 1 and Of holds what they match: the
// value lit gives the field Unwrap returns (nil where lit leaves it out), and each package-level
// error Is answers true for, as a ReadVar; with Value 0 the census reads the type's methods
// itself.
func (s *Sink) builtError(lit *ast.CompositeLit, name string, seen map[*types.Var]bool) Origin {
	origin := Origin{Kind: ReadBuilt, Name: name}
	named, _ := types.Unalias(s.info.TypeOf(lit)).(*types.Named)
	if named == nil {
		return origin
	}
	field, targets, ok := s.unwraps(named)
	if !ok || field == nil && len(targets) == 0 {
		return origin
	}
	origin.Value = 1
	if field != nil {
		value := []Origin{{Kind: ReadNil}}
		structure, _ := named.Underlying().(*types.Struct)
		for index, element := range lit.Elts {
			pair, keyed := element.(*ast.KeyValueExpr)
			switch {
			case keyed:
				if key, ok := pair.Key.(*ast.Ident); ok && s.info.Uses[key] == field {
					value = s.values(pair.Value, readsError, seen)
				}
			case structure != nil && index < structure.NumFields() && structure.Field(index) == field:
				value = s.values(element, readsError, seen)
			}
		}
		origin.Of = append(origin.Of, value...)
	}
	for _, target := range targets {
		origin.Of = append(origin.Of, Origin{Kind: ReadVar, Name: objectName(target)})
	}
	return origin
}

// unwraps reads named's Unwrap, Is and As methods from the bodies of the package: field is the
// field of its receiver Unwrap returns, where its body is that one return; targets are the
// package-level variables Is answers true for, where its body is one return of target == V
// comparisons joined by ||. ok is false where named has an As, an Unwrap or an Is of any other
// form, or one whose body the sink cannot read.
func (s *Sink) unwraps(named *types.Named) (field *types.Var, targets []*types.Var, ok bool) {
	method := func(name string) (*types.Func, *ast.BlockStmt, bool) {
		object, _, _ := types.LookupFieldOrMethod(types.NewPointer(named), true, named.Obj().Pkg(), name)
		fn, isFunc := object.(*types.Func)
		if !isFunc {
			return nil, nil, true
		}
		if s.bodies == nil {
			return fn, nil, false
		}
		body := s.bodies(fn)
		return fn, body, body != nil && len(body.List) == 1
	}
	returned := func(body *ast.BlockStmt) ast.Expr {
		if result, isReturn := body.List[0].(*ast.ReturnStmt); isReturn && len(result.Results) == 1 {
			return ast.Unparen(result.Results[0])
		}
		return nil
	}
	if fn, _, _ := method("As"); fn != nil {
		return nil, nil, false
	}
	if fn, body, read := method("Unwrap"); fn != nil {
		if !read {
			return nil, nil, false
		}
		selector, isSelector := returned(body).(*ast.SelectorExpr)
		if !isSelector {
			return nil, nil, false
		}
		receiver, isIdent := ast.Unparen(selector.X).(*ast.Ident)
		if !isIdent || fn.Signature().Recv() == nil || s.info.Uses[receiver] != fn.Signature().Recv() {
			return nil, nil, false
		}
		if field, _ = s.info.Uses[selector.Sel].(*types.Var); field == nil || !field.IsField() {
			return nil, nil, false
		}
	}
	if fn, body, read := method("Is"); fn != nil {
		if !read || fn.Signature().Params().Len() != 1 {
			return nil, nil, false
		}
		param := fn.Signature().Params().At(0)
		var comparisons func(expression ast.Expr) bool
		comparisons = func(expression ast.Expr) bool {
			binary, isBinary := ast.Unparen(expression).(*ast.BinaryExpr)
			switch {
			case !isBinary:
				return false
			case binary.Op == token.LOR:
				return comparisons(binary.X) && comparisons(binary.Y)
			case binary.Op != token.EQL:
				return false
			}
			left, isIdent := ast.Unparen(binary.X).(*ast.Ident)
			if !isIdent || s.info.Uses[left] != param {
				return false
			}
			target := s.objectVar(binary.Y)
			if target == nil || !packageLevel(target) {
				return false
			}
			targets = append(targets, target)
			return true
		}
		if expression := returned(body); expression == nil || !comparisons(expression) {
			return nil, nil, false
		}
	}
	return field, targets, true
}

// unreadOf is expression as an unread origin, named by what it is and its type ("field
// api.server.lastErr error", "call errors.New error", "recover any").
func (s *Sink) unreadOf(expression ast.Expr) Origin {
	what := "value"
	switch x := ast.Unparen(expression).(type) {
	case *ast.Ident:
		what = "local " + x.Name
		if variable, ok := s.info.Uses[x].(*types.Var); ok && packageLevel(variable) {
			what = "var " + variable.Pkg().Name() + "." + variable.Name()
		} else if ok && (variable.Pos() < s.body.Pos() || variable.Pos() >= s.body.End()) && !slices.Contains(s.params, variable) {
			what = "capture " + x.Name
		}
	case *ast.SelectorExpr:
		what = "field " + x.Sel.Name
		if selection, ok := s.info.Selections[x]; ok {
			recv := selection.Recv()
			if pointer, ok := recv.(*types.Pointer); ok {
				recv = pointer.Elem()
			}
			if named, ok := recv.(*types.Named); ok && named.Obj().Pkg() != nil {
				what = "field " + named.Obj().Pkg().Name() + "." + named.Obj().Name() + "." + x.Sel.Name
			}
		}
	case *ast.IndexExpr, *ast.IndexListExpr:
		what = "element"
	case *ast.StarExpr:
		what = "pointee"
	case *ast.TypeAssertExpr:
		what = "assertion"
	case *ast.UnaryExpr:
		if x.Op == token.ARROW {
			what = "receive"
		}
	case *ast.CallExpr:
		what = "call " + types.ExprString(x.Fun)
		if fn := calledFunc(s.info, x); fn != nil && fn.Pkg() != nil {
			what = "call " + strings.TrimPrefix(fn.Pkg().Path(), report.ModulePath+"/") + "." + functionName(fn)
		} else if ident, ok := ast.Unparen(x.Fun).(*ast.Ident); ok && ident.Name == "recover" {
			what = "recover"
		}
	}
	if t := s.info.TypeOf(expression); t != nil {
		what += " " + typeText(t)
	}
	return Origin{Kind: ReadUnread, Name: what}
}

// endsNoRows reports whether use, a read of variable, follows on every path a test
// errors.Is(variable, pgx.ErrNoRows), alone in its if's condition, whose body leaves (a return, a
// branch, a panic) and that has no else, or lies in the else of such a test, or in the body of an
// if whose condition is, or holds as a conjunct of &&, !errors.Is(variable, pgx.ErrNoRows): the
// value there is no not-found. A case of a switch with no tag reads as such an if: its one
// expression as the condition, and each case before it as an if it lies in the else of. variable
// must hold the value the test read: it holds one value alone (a parameter the body never assigns,
// or a local it assigns once), or nothing after the test assigns it or takes its address: no
// statement after the test in its block, nor the else, nor the guarded body before the use. A
// shadow is another variable. An == test excludes nothing, since it does not unwrap.
func (s *Sink) endsNoRows(variable *types.Var, use ast.Node) bool {
	held := s.assignmentsOf(variable)
	if held.unread {
		return false
	}
	single := len(held.values) == 1
	if slices.Contains(s.params, variable) {
		single = len(held.values) == 0
	}
	var path []ast.Node
	ast.Inspect(s.body, func(visited ast.Node) bool {
		if visited == nil || len(path) > 0 && path[len(path)-1] == use {
			return false
		}
		if visited.Pos() > use.Pos() || visited.End() < use.End() {
			return false
		}
		path = append(path, visited)
		return visited != use
	})
	for depth, enclosing := range path {
		var list []ast.Stmt
		switch block := enclosing.(type) {
		case *ast.BlockStmt:
			list = block.List
		case *ast.CaseClause:
			if depth+1 < len(path) && depth >= 2 && s.caseExcludesNoRows(path[depth-2], block, variable) && (single || !s.assignedBefore(variable, block, use.Pos())) {
				return true
			}
			list = block.Body
		case *ast.CommClause:
			list = block.Body
		case *ast.IfStmt:
			if depth+1 < len(path) && block.Else != nil && path[depth+1] == block.Else && s.testsNoRows(block.Cond, variable) &&
				(single || !s.assignedBefore(variable, block.Else, block.Else.End())) {
				return true
			}
			if depth+1 < len(path) && path[depth+1] == block.Body && s.excludesNoRows(block.Cond, variable) && !s.assignedBefore(variable, block.Body, use.Pos()) {
				return true
			}
			continue
		default:
			continue
		}
		if depth+1 >= len(path) {
			continue
		}
		for index, statement := range list {
			if statement == path[depth+1] {
				break
			}
			if s.leavesOnNoRows(statement, variable) &&
				(single || !slices.ContainsFunc(list[index+1:], func(each ast.Stmt) bool { return s.assignedBefore(variable, each, each.End()) })) {
				return true
			}
		}
	}
	return false
}

// caseExcludesNoRows reports whether clause, a case of statement, holds no not-found of variable:
// statement is a switch with no tag, and clause's one expression excludes it (excludesNoRows), or
// a case before clause tests it alone (testsNoRows), so clause runs only where that test failed.
func (s *Sink) caseExcludesNoRows(statement ast.Node, clause *ast.CaseClause, variable *types.Var) bool {
	switched, ok := statement.(*ast.SwitchStmt)
	if !ok || switched.Tag != nil {
		return false
	}
	if len(clause.List) == 1 && s.excludesNoRows(clause.List[0], variable) {
		return true
	}
	for _, each := range switched.Body.List {
		earlier := each.(*ast.CaseClause)
		if earlier == clause {
			break
		}
		if len(earlier.List) == 1 && s.testsNoRows(earlier.List[0], variable) {
			return true
		}
	}
	return false
}

// assignedBefore reports whether body assigns variable, or takes its address, before the place
// before.
func (s *Sink) assignedBefore(variable *types.Var, body ast.Node, before token.Pos) bool {
	found := false
	target := func(expression ast.Expr) {
		if ident, ok := ast.Unparen(expression).(*ast.Ident); ok && ident.Pos() < before && s.info.ObjectOf(ident) == variable {
			found = true
		}
	}
	ast.Inspect(body, func(visited ast.Node) bool {
		switch x := visited.(type) {
		case *ast.AssignStmt:
			for _, each := range x.Lhs {
				target(each)
			}
		case *ast.IncDecStmt:
			target(x.X)
		case *ast.UnaryExpr:
			if x.Op == token.AND {
				target(x.X)
			}
		case *ast.RangeStmt:
			if x.Key != nil {
				target(x.Key)
			}
			if x.Value != nil {
				target(x.Value)
			}
		}
		return !found
	})
	return found
}

// leavesOnNoRows reports whether statement is an if with no else whose condition is
// errors.Is(variable, pgx.ErrNoRows) alone and whose body leaves.
func (s *Sink) leavesOnNoRows(statement ast.Stmt, variable *types.Var) bool {
	branch, ok := statement.(*ast.IfStmt)
	if !ok || branch.Else != nil || len(branch.Body.List) == 0 || !s.testsNoRows(branch.Cond, variable) {
		return false
	}
	switch last := branch.Body.List[len(branch.Body.List)-1].(type) {
	case *ast.ReturnStmt, *ast.BranchStmt:
		return true
	case *ast.ExprStmt:
		if c, ok := last.X.(*ast.CallExpr); ok {
			if ident, ok := ast.Unparen(c.Fun).(*ast.Ident); ok && ident.Name == "panic" {
				return true
			}
		}
	}
	return false
}

// testsNoRows reports whether condition holds wherever variable is pgx.ErrNoRows by errors.Is:
// errors.Is(variable, pgx.ErrNoRows); a disjunction (||) one of whose operands does; or a call
// of a function of the package (ReadBodies) whose body is one return of such a test of the
// parameter the call hands variable to.
func (s *Sink) testsNoRows(condition ast.Expr, variable *types.Var) bool {
	return s.testsNoRowsIn(condition, variable, map[*types.Func]bool{})
}

func (s *Sink) testsNoRowsIn(condition ast.Expr, variable *types.Var, seen map[*types.Func]bool) bool {
	switch x := ast.Unparen(condition).(type) {
	case *ast.BinaryExpr:
		return x.Op == token.LOR && (s.testsNoRowsIn(x.X, variable, seen) || s.testsNoRowsIn(x.Y, variable, seen))
	case *ast.CallExpr:
		fn := calledFunc(s.info, x)
		if errorsTest(fn) == "Is" {
			if len(x.Args) != 2 {
				return false
			}
			if ident, ok := ast.Unparen(x.Args[0]).(*ast.Ident); !ok || s.info.Uses[ident] != variable {
				return false
			}
			sentinel := s.objectVar(x.Args[1])
			return sentinel != nil && packageLevel(sentinel) && objectName(sentinel) == pgxPath+".ErrNoRows"
		}
		if fn == nil || s.bodies == nil || seen[fn] {
			return false
		}
		seen[fn] = true
		body := s.bodies(fn)
		if body == nil || len(body.List) != 1 {
			return false
		}
		returned, ok := body.List[0].(*ast.ReturnStmt)
		if !ok || len(returned.Results) != 1 {
			return false
		}
		for index, argument := range x.Args {
			if ident, ok := ast.Unparen(argument).(*ast.Ident); ok && s.info.Uses[ident] == variable && index < fn.Signature().Params().Len() &&
				s.testsNoRowsIn(returned.Results[0], fn.Signature().Params().At(index), seen) {
				return true
			}
		}
	}
	return false
}

// ReadBodies lets the sink read the body of each function of its package, which body answers (nil
// for one it does not hold), so a test of pgx.ErrNoRows through a helper counts (testsNoRows).
func (s *Sink) ReadBodies(body func(*types.Func) *ast.BlockStmt) {
	s.bodies = body
}

// excludesNoRows reports whether condition is !errors.Is(variable, pgx.ErrNoRows), or a
// conjunction of && that holds it as a conjunct, true only where variable is no not-found.
func (s *Sink) excludesNoRows(condition ast.Expr, variable *types.Var) bool {
	switch x := ast.Unparen(condition).(type) {
	case *ast.UnaryExpr:
		return x.Op == token.NOT && s.testsNoRows(x.X, variable)
	case *ast.BinaryExpr:
		return x.Op == token.LAND && (s.excludesNoRows(x.X, variable) || s.excludesNoRows(x.Y, variable))
	}
	return false
}

// objectVar is the variable an identifier or a selector's name denotes.
func (s *Sink) objectVar(expression ast.Expr) *types.Var {
	switch e := ast.Unparen(expression).(type) {
	case *ast.Ident:
		variable, _ := s.info.Uses[e].(*types.Var)
		return variable
	case *ast.SelectorExpr:
		variable, _ := s.info.Uses[e.Sel].(*types.Var)
		return variable
	}
	return nil
}

// variable is where variable, read in the body at at, comes from.
func (s *Sink) variable(variable *types.Var, at token.Pos, as valueKind, seen map[*types.Var]bool) []Origin {
	unread := []Origin{{Kind: ReadUnread}}
	switch {
	case packageLevel(variable) && as == readsFunc:
		return []Origin{{Kind: ReadStored, Var: variable}}
	case packageLevel(variable) && as == readsError:
		return []Origin{{Kind: ReadVar, Name: objectName(variable)}}
	case packageLevel(variable) && as == readsCode && variable.Pkg().Path() == CodePackage:
		return []Origin{{Kind: ReadCode, Name: objectName(variable)}}
	case packageLevel(variable):
		return unread
	case slices.Contains(s.params, variable):
		param := []Origin{{Kind: ReadParam, Value: slices.Index(s.params, variable)}}
		if held := s.assignmentsOf(variable); held.unread || len(held.values) > 0 {
			if held.unread {
				return unread
			}
			return append(param, s.local(variable, at, as, seen)...)
		}
		return param
	case slices.Contains(s.results, variable):
		return append(s.zero(as), s.local(variable, at, as, seen)...)
	case as == readsFunc && variable == s.recv:
		if held := s.assignmentsOf(variable); held.unread || len(held.values) > 0 {
			return unread
		}
		return []Origin{{Kind: ReadParam, Value: -1}}
	case variable.Pos() < s.body.Pos() || variable.Pos() >= s.body.End():
		if as == readsFunc || as == readsError {
			return []Origin{{Kind: ReadCapture, Var: variable}}
		}
		return unread
	}
	return s.local(variable, at, as, seen)
}

// zero is the origin of the zero value of what as names.
func (*Sink) zero(as valueKind) []Origin {
	if as == readsStatus {
		return []Origin{{Kind: ReadConstant}}
	}
	return []Origin{{Kind: ReadNil}}
}

// local is where variable, a local, a named result or an assigned parameter of the function, read
// at at, comes from: each value the body gives it that can reach at (reaches). A named result the
// body never assigns is its zero value alone.
func (s *Sink) local(variable *types.Var, at token.Pos, as valueKind, seen map[*types.Var]bool) []Origin {
	if seen[variable] {
		return nil
	}
	seen[variable] = true
	held := s.assignmentsOf(variable)
	if held.unread || (len(held.values) == 0 && !slices.Contains(s.results, variable) && !slices.Contains(s.params, variable)) {
		return []Origin{{Kind: ReadUnread}}
	}
	var origins []Origin
	for _, each := range held.values {
		switch {
		case each.zero:
			origins = append(origins, s.zero(as)...)
		case each.variadic > 0 && s.unassigned(each.variadic-1):
			origins = append(origins, Origin{Kind: ReadVariadic, Value: each.variadic - 1})
		case each.variadic > 0:
			origins = append(origins, Origin{Kind: ReadUnread, Name: "element of an assigned variadic parameter"})
		case each.call != nil && s.reaches(each.call.End(), at):
			origins = append(origins, s.result(each.call, each.result, as, seen))
		case each.value != nil && s.reaches(each.value.End(), at):
			origins = append(origins, s.values(each.value, as, seen)...)
		case each.element != nil && as == readsFunc:
			origins = append(origins, s.elements(each.element, seen)...)
		case each.element != nil:
			origins = append(origins, Origin{Kind: ReadUnread})
		}
	}
	return origins
}

// reaches reports whether a value an assignment of the body gives once end has passed can be the
// value a read at at sees: end comes before at, or a for or range statement holds both, whose
// next pass reads what this one assigned. In a body with a goto every value reaches every read,
// since the reading follows no jump.
func (s *Sink) reaches(end, at token.Pos) bool {
	if end <= at {
		return true
	}
	if s.loops == nil {
		s.loops = []ast.Node{}
		ast.Inspect(s.body, func(visited ast.Node) bool {
			switch x := visited.(type) {
			case *ast.FuncLit:
				return false
			case *ast.ForStmt, *ast.RangeStmt:
				s.loops = append(s.loops, x)
			case *ast.BranchStmt:
				s.jumps = s.jumps || x.Tok == token.GOTO
			}
			return true
		})
	}
	return s.jumps || slices.ContainsFunc(s.loops, func(loop ast.Node) bool { return loop.Pos() <= at && end <= loop.End() })
}

// result is where result index of c, a call of the body, comes from. A wrap of errors is followed
// to what it wraps: fmt.Errorf to its %w operands, and errors.Join to each operand; an error of a
// call outside the module is ReadOutside where its form may carry no mapped error (outside), and
// the error of the function it calls back where callbackErrors names it (callback); a call through
// a func value is followed through that value (ReadFuncCall).
func (s *Sink) result(c *ast.CallExpr, index int, as valueKind, seen map[*types.Var]bool) Origin {
	fn := calledFunc(s.info, c)
	if fn == nil {
		if value := s.info.Types[c.Fun]; as != readsStatus && value.IsValue() && !value.IsBuiltin() {
			if _, isFunc := value.Type.Underlying().(*types.Signature); isFunc {
				return Origin{Kind: ReadFuncCall, Result: index, Call: c, Name: s.unreadOf(c).Name, Of: s.FuncOrigins(c.Fun)}
			}
		}
		return s.unreadOf(c)
	}
	if fn.Pkg() == nil {
		return s.unreadOf(c)
	}
	sig := fn.Signature()
	switch as {
	case readsError:
		if collected, ok := s.collected(c, fn); ok {
			return collected
		}
		if at, ok := callbackErrors[fn.FullName()]; ok && at < len(c.Args) {
			return s.callback(c, at)
		}
		if hooks, ok := hookErrors[fn.FullName()]; ok {
			origins := []Origin{s.unreadOf(c)}
			for hook := range hooks {
				origins = append(origins, Origin{Kind: ReadHook, Value: hook, Call: c})
			}
			return either(origins)
		}
		if read, ok := guardedReads[fn.FullName()]; ok {
			return s.guardedRead(c, fn, read, index)
		}
		if row, ok := s.oneRow(c, fn, index); ok {
			return row
		}
		if s.databaseError(c, fn) {
			return Origin{Kind: ReadDatabase}
		}
		if wrapped, ok := s.wrapped(c, fn); ok {
			var origins []Origin
			for _, operand := range wrapped {
				origins = append(origins, s.values(operand, as, seen)...)
			}
			if len(origins) == 0 {
				return Origin{Kind: ReadUnread}
			}
			return either(origins)
		}
		if outside, ok := s.outside(c, fn); ok {
			return outside
		}
	case readsStatus:
		if sig.Recv() != nil && isCode(sig.Recv().Type()) && sig.Params().Len() == 0 {
			if selector, ok := ast.Unparen(c.Fun).(*ast.SelectorExpr); ok {
				return Origin{Kind: ReadCodeStatus, Of: []Origin{either(s.values(selector.X, readsCode, maps.Clone(seen)))}}
			}
		}
		code, status := Origin{Kind: ReadNone}, Origin{Kind: ReadNone}
		for _, argument := range c.Args {
			switch t := s.info.TypeOf(argument); {
			case code.Kind == ReadNone && isCode(t):
				code = either(s.values(argument, readsCode, maps.Clone(seen)))
			case status.Kind == ReadNone && types.Identical(t, types.Typ[types.Int]):
				status = either(s.values(argument, readsStatus, maps.Clone(seen)))
			}
		}
		return Origin{Kind: ReadResult, Value: index, Name: guardName(fn), Call: c, Of: []Origin{code, status}}
	}
	if !report.InModule(fn.Pkg().Path()) {
		if as == readsFunc {
			return Origin{Kind: ReadOutside, Name: guardName(fn), Call: c, Result: index, Of: s.passed(c, seen)}
		}
		return s.unreadOf(c)
	}
	if sig.Recv() != nil && types.IsInterface(sig.Recv().Type()) {
		key := s.moduleInterface(c)
		if key == "" {
			return s.unreadOf(c)
		}
		return Origin{Kind: ReadResult, Value: index, Call: c, Name: InterfaceResult + key, Of: []Origin{s.unreadOf(c)}}
	}
	return Origin{Kind: ReadResult, Value: index, Call: c}
}

// passed is each argument of c, a call that runs a function outside the module, whose value can
// run code of the module (ReadArgument): one of a func type, read as a func value (a spread
// slice's elements, Elements marked), and one of an interface type or of a named type of the
// module with methods (a spread slice's by its elements' type).
func (s *Sink) passed(c *ast.CallExpr, seen map[*types.Var]bool) []Origin {
	var origins []Origin
	for index, argument := range c.Args {
		t := s.info.TypeOf(argument)
		spread := c.Ellipsis.IsValid() && index == len(c.Args)-1
		if slice, ok := t.Underlying().(*types.Slice); ok && spread {
			t = slice.Elem()
		}
		switch _, isFunc := t.Underlying().(*types.Signature); {
		case isFunc && spread:
			origins = append(origins, Origin{Kind: ReadArgument, Value: index, Expr: argument, Elements: true, Of: s.elements(argument, maps.Clone(seen))})
		case isFunc:
			origins = append(origins, Origin{Kind: ReadArgument, Value: index, Expr: argument, Of: s.values(argument, readsFunc, maps.Clone(seen))})
		case types.IsInterface(t) || ModuleMethods(t):
			origins = append(origins, Origin{Kind: ReadArgument, Value: index, Expr: argument, Elements: spread})
		}
	}
	return origins
}

// Passed is each argument of c, a call through a func value of the body that can run a function
// outside the module, whose value can run code of the module (passed, Call.Arguments).
func (s *Sink) Passed(c *ast.CallExpr) []Origin {
	return s.passed(c, map[*types.Var]bool{})
}

// ModuleMethods reports whether t, or the type it points to, is a named type of the module that is
// no interface and has a method.
func ModuleMethods(t types.Type) bool {
	if moduleTypeKey(t) == "" {
		return false
	}
	if pointer, ok := types.Unalias(t).(*types.Pointer); ok {
		t = pointer.Elem()
	}
	return types.NewMethodSet(types.NewPointer(t)).Len() > 0
}

// moduleInterface is the interface c, a call of an interface method, calls it through, as
// types.TypeString writes it, where that is a named interface of the module with no type
// arguments; "" for any other.
func (s *Sink) moduleInterface(c *ast.CallExpr) string {
	selector, ok := ast.Unparen(c.Fun).(*ast.SelectorExpr)
	if !ok {
		return ""
	}
	return ModuleInterface(s.info.TypeOf(selector.X))
}

// ModuleInterface is t as types.TypeString writes it, where t is a named interface of the module
// with no type arguments; "" for any other type.
func ModuleInterface(t types.Type) string {
	named, ok := types.Unalias(t).(*types.Named)
	if !ok || !types.IsInterface(named) || named.TypeArgs().Len() > 0 || named.Obj().Pkg() == nil || !report.InModule(named.Obj().Pkg().Path()) {
		return ""
	}
	return types.TypeString(named, nil)
}

// outside is the error of c, a call of fn outside the module, as ReadOutside: a package-level
// function, a method of a package-level variable of a package outside the module, or
// context.Context's Err; ok is false for any other call.
func (s *Sink) outside(c *ast.CallExpr, fn *types.Func) (Origin, bool) {
	if report.InModule(fn.Pkg().Path()) {
		return Origin{}, false
	}
	name := fn.Pkg().Path() + "." + fn.Name()
	inert := true
	recv := fn.Signature().Recv()
	switch {
	case recv == nil:
	case name == "context.Err" && namedName(recv.Type()) == "context.Context":
		return Origin{Kind: ReadOutside, Name: "context.Context.Err", Value: 1}, true
	default:
		selector, ok := ast.Unparen(c.Fun).(*ast.SelectorExpr)
		if !ok {
			return Origin{}, false
		}
		variable := s.objectVar(selector.X)
		if variable == nil || !packageLevel(variable) || report.InModule(variable.Pkg().Path()) {
			return Origin{}, false
		}
		name = objectName(variable) + "." + fn.Name()
		inert = Inert(variable.Type())
	}
	switch name {
	case "fmt.Errorf":
		wraps, ok := wrapOperands(s.info, c)
		inert = ok && len(wraps) == 0
	case "errors.New":
	default:
		for _, argument := range c.Args {
			inert = inert && Inert(s.info.TypeOf(argument))
		}
	}
	if inert {
		return Origin{Kind: ReadOutside, Name: name, Value: 1}, true
	}
	return Origin{Kind: ReadOutside, Name: name}, true
}

// Inert reports whether no value of t can reach code of the module: followed through pointers,
// fields, elements, map keys and values and type arguments, it holds no func type, no interface
// type and no type the module declares with a method, of its own or promoted, on it or its pointer,
// that returns an error. A type outside the module that holds none of those runs no code of the
// module, whatever its methods.
func Inert(t types.Type) bool {
	return inert(t, map[types.Type]bool{})
}

func inert(t types.Type, seen map[types.Type]bool) bool {
	if t == nil {
		return false
	}
	if seen[t] {
		return true
	}
	seen[t] = true
	if named, ok := t.(*types.Named); ok {
		if named.Obj().Pkg() != nil && report.InModule(named.Obj().Pkg().Path()) && returnsError(named) {
			return false
		}
		for argument := range named.TypeArgs().Types() {
			if !inert(argument, seen) {
				return false
			}
		}
	}
	switch u := t.Underlying().(type) {
	case *types.Basic:
		return true
	case *types.Pointer:
		return inert(u.Elem(), seen)
	case *types.Slice:
		return inert(u.Elem(), seen)
	case *types.Array:
		return inert(u.Elem(), seen)
	case *types.Chan:
		return inert(u.Elem(), seen)
	case *types.Map:
		return inert(u.Key(), seen) && inert(u.Elem(), seen)
	case *types.Struct:
		for field := range u.Fields() {
			if !inert(field.Type(), seen) {
				return false
			}
		}
		return true
	}
	return false
}

// returnsError reports whether a method of named or of its pointer, its own or promoted, returns
// an error.
func returnsError(named *types.Named) bool {
	for _, each := range []types.Type{named, types.NewPointer(named)} {
		set := types.NewMethodSet(each)
		for selection := range set.Methods() {
			for result := range selection.Type().(*types.Signature).Results().Variables() {
				if types.Identical(result.Type(), errorType) {
					return true
				}
			}
		}
	}
	return false
}

// pgxType reports whether t is one of pgx's types names names.
func pgxType(t types.Type, names ...string) bool {
	name, found := strings.CutPrefix(namedName(t), pgxPath+".")
	return found && slices.Contains(names, name)
}

// collected is the error of c, a call of fn, where fn is one of pgx's collectors or
// pgx.BeginTxFunc: the database's own (pgx.CollectRows, pgx.BeginTxFunc, and pgx.ForEachRow where
// its destinations are a literal of inert ones), or a read of one row (pgx.CollectOneRow,
// pgx.CollectExactlyOneRow), either way with the error of the function it calls back (callback);
// ok is false for any other call.
func (s *Sink) collected(c *ast.CallExpr, fn *types.Func) (Origin, bool) {
	if fn.Pkg().Path() != pgxPath || fn.Signature().Recv() != nil || len(c.Args) < 2 {
		return Origin{}, false
	}
	own := Origin{Kind: ReadDatabase}
	switch fn.Name() {
	case "CollectOneRow", "CollectExactlyOneRow":
		own = Origin{Kind: ReadNotFound, At: c.Pos()}
	case "CollectRows", "BeginTxFunc":
	case "ForEachRow":
		elements, ok := s.literalElements(c.Args[1])
		if !ok || slices.ContainsFunc(elements, func(element ast.Expr) bool { return !Inert(s.info.TypeOf(element)) }) {
			return s.unreadOf(c), true
		}
	default:
		return Origin{}, false
	}
	return either([]Origin{own, s.callback(c, len(c.Args)-1)}), true
}

// callbackErrors are the functions outside the module whose error is the error of the function
// argument at the index they call, and none of their own (result): ygo's Doc.TransactE returns what
// fn returns, after its observers, and re-raises fn's panic (crdt/doc.go transactInternal, read at
// cybermonklabs/ygo v1.55.1-legion.26, the version go.mod's replace requires).
var callbackErrors = map[string]int{"(*github.com/reearth/ygo/crdt.Doc).TransactE": 0}

// hookErrors are the methods outside the module that run functions of the module their receiver
// holds and answer those functions' errors beside their own (ReadHook), by FullName: ygo's
// websocket.Server.Apply answers its OnInject hook's refusal wrapped in ErrInjectRefused, and the
// failure of its room's load as it stands, which its persistence adapter's LoadDoc or
// LoadDocContext and its OnLoadDocument hook make, each wrapped with %w (provider/websocket
// inject.go Apply, server.go getOrCreateRoom, loadRoom and loadRoomDoc, read at cybermonklabs/ygo
// v1.55.1-legion.26, the version go.mod's replace requires).
var hookErrors = map[string][]Hook{
	"(*github.com/reearth/ygo/provider/websocket.Server).Apply": {
		{Field: "OnInject"},
		{Field: "OnLoadDocument"},
		{Interface: "PersistenceAdapter", Method: "LoadDoc", Result: 1},
		{Interface: "PersistenceAdapterLoadContext", Method: "LoadDocContext", Result: 1},
	},
}

// Hook is one function a method of hookErrors runs: the func the receiver's struct field Field
// holds, or the method Method of each type of the closure that implements the interface Interface
// of the method's own package; its result Result is its error.
type Hook struct {
	Field, Interface, Method string
	Result                   int
}

// hooked reports whether c calls a method hookErrors names.
func hooked(info *types.Info, c *ast.CallExpr) bool {
	fn := calledFunc(info, c)
	if fn == nil {
		return false
	}
	_, ok := hookErrors[fn.FullName()]
	return ok
}

// guardedReads are the functions of the module that run the statement their caller gives them
// behind an owner lock they take first, and scan its one row into the destinations their caller
// gives them, answering Scan's error as it is: by FullName, the index of the statement parameter
// and of the variadic destinations (store/ownerlock.go). The row is scanned by a method of a
// guardedScanners type, whose Scan is the database's own error, since each call reads it.
var guardedReads = map[string]guardedParams{
	report.ModulePath + "/internal/dispatch/store.LockOwnerAndRead":  {statement: 3, dest: 5},
	report.ModulePath + "/internal/dispatch/store.LockOwnersAndRead": {statement: 3, dest: 5},
}

// guardedScanners are the types whose method scans the row of the statement one of guardedReads
// runs into the destinations its caller gave (store's guardedRead.scan).
var guardedScanners = map[string]bool{report.ModulePath + "/internal/dispatch/store.guardedRead": true}

// guardedParams are where a function of guardedReads takes its statement and its destinations.
type guardedParams struct {
	statement, dest int
}

// guardedRead is where result index of c, a call of a function of guardedReads, comes from: the
// function's own error (ReadResult), and the read of one row of the statement c gives it, read as
// a QueryRow's Scan is (readOf): the database's own where the statement answers exactly one row,
// and otherwise a read of one row (ReadNotFound) whose Name is what a stop pins the statement by
// (rowPin), at c. A call that hands on its own function's statement parameter (handsOn) leaves the
// row's not-found to that function's callers. Destinations of any but an inert type, as
// scanDestinations reads them, leave the read unread.
func (s *Sink) guardedRead(c *ast.CallExpr, fn *types.Func, read guardedParams, index int) Origin {
	own := Origin{Kind: ReadResult, Value: index, Call: c}
	if s.handsOn(c, fn, read) {
		return own
	}
	destinations := c.Args[min(read.dest, len(c.Args)):]
	inert, variadic := s.scanDestinations(&ast.CallExpr{Args: destinations, Ellipsis: c.Ellipsis})
	if !inert || variadic > 0 {
		return either([]Origin{own, s.unreadOf(c)})
	}
	if one, pin := s.rowPin(c); !one {
		return either([]Origin{{Kind: ReadNotFound, Name: pin, At: c.Pos()}, own})
	}
	return own
}

// handsOn reports whether c, a call of fn, a function of guardedReads, hands it the statement
// parameter of the body's own function, itself one of guardedReads, which never assigns it: the
// read is of the statement that function's callers give it.
func (s *Sink) handsOn(c *ast.CallExpr, fn *types.Func, read guardedParams) bool {
	if read.statement >= len(c.Args) {
		return false
	}
	statement, ok := ast.Unparen(c.Args[read.statement]).(*ast.Ident)
	if !ok {
		return false
	}
	variable, _ := s.info.Uses[statement].(*types.Var)
	for name, caller := range guardedReads {
		owner, _ := fn.Pkg().Scope().Lookup(name[strings.LastIndexByte(name, '.')+1:]).(*types.Func)
		if owner != nil && owner.FullName() == name && caller.statement < owner.Signature().Params().Len() &&
			variable == owner.Signature().Params().At(caller.statement) && slices.Contains(s.params, variable) && s.unassigned(caller.statement) {
			return true
		}
	}
	return false
}

// guardedStatement reports whether c is a read guardedRead reads as one of one row whose statement
// is c's own: a call of a function of guardedReads that hands on no statement parameter (handsOn).
// A stop pins its statement as a QueryRow's (RowStatements, Built).
func (s *Sink) guardedStatement(c *ast.CallExpr) bool {
	fn := calledFunc(s.info, c)
	if fn == nil {
		return false
	}
	read, ok := guardedReads[fn.FullName()]
	return ok && !s.handsOn(c, fn, read)
}

// callback is where the error of the function argument at of c, a call of a pgx collector or of
// a function callbackErrors names, passes comes from: pgx's own row-to functions scan into the
// type they are instantiated with, so their error is the database's own where that type is inert;
// any other func value is followed as ReadCallback, as a func value (FuncOrigins).
func (s *Sink) callback(c *ast.CallExpr, at int) Origin {
	argument := c.Args[at]
	unread := Origin{Kind: ReadUnread, Name: "callback " + types.ExprString(argument)}
	signature, _ := s.info.TypeOf(argument).Underlying().(*types.Signature)
	if signature == nil {
		return unread
	}
	result := -1
	for index := range signature.Results().Len() {
		if types.Identical(signature.Results().At(index).Type(), errorType) {
			result = index
		}
	}
	if result < 0 {
		return unread
	}
	if _, fn := s.FuncValue(argument); fn != nil && fn.Pkg() != nil && fn.Pkg().Path() == pgxPath {
		for index := range signature.Results().Len() {
			if index != result && !Inert(signature.Results().At(index).Type()) {
				return unread
			}
		}
		return Origin{Kind: ReadDatabase}
	}
	return Origin{Kind: ReadCallback, Value: at, Result: result, Call: c}
}

// oneRow is the error of c, a call of fn, where c is the Scan into inert destinations of a row
// (scanDestinations; a destination's own Scan error comes back wrapped): the database's own where
// a QueryRow on a DatabaseReceivers type or a pgx.BatchResults answers the row (rowRead) with a
// statement that answers exactly one row, and otherwise there a read of one row (ReadNotFound)
// whose Name is what a one-row stop pins its statement by (rowPin); for a local the body gives
// such a row on each path, the read of each (ReadEither), each pinned on its own; ReadRowParam where
// it is the function's own pgx.Row parameter, with the variadic parameter its destinations take
// from its callers; and unread for a pgx.Row of any other origin; ok is false for any other call,
// and for destinations of the function's variadic parameter where the row is not its parameter.
func (s *Sink) oneRow(c *ast.CallExpr, fn *types.Func, index int) (Origin, bool) {
	selector, ok := ast.Unparen(c.Fun).(*ast.SelectorExpr)
	if !ok || fn.Name() != "Scan" || fn.Signature().Recv() == nil {
		return Origin{}, false
	}
	if s.recv != nil && guardedScanners[namedName(s.recv.Type())] && s.rowRead(selector.X) {
		return Origin{Kind: ReadDatabase}, true
	}
	inert, variadic := s.scanDestinations(c)
	if !inert {
		return Origin{}, false
	}
	param := s.rowParam(selector.X)
	if variadic > 0 && param < 0 {
		return Origin{}, false
	}
	if s.rowRead(selector.X) {
		return s.readOf(selector.X, c), true
	}
	if reads := s.rowReadsOf(selector.X); len(reads) > 0 {
		either := Origin{Kind: ReadEither}
		for _, read := range reads {
			either.Of = append(either.Of, s.readOf(read, c))
		}
		return either, true
	}
	if !pgxType(s.info.TypeOf(selector.X), "Row") {
		return Origin{}, false
	}
	if param >= 0 {
		return Origin{Kind: ReadRowParam, Value: param, At: c.Pos(), Variadic: variadic}, true
	}
	return Origin{Kind: ReadUnread, Name: "row " + types.ExprString(selector.X)}, true
}

// readOf is the error of scan, a Scan of row, a row a QueryRow rowRead reads answers: the
// database's own where its statement answers exactly one row, and otherwise a read of one row
// (ReadNotFound) whose Name is what a stop pins its statement by (rowPin).
func (s *Sink) readOf(row ast.Expr, scan *ast.CallExpr) Origin {
	if one, pin := s.rowPin(row); !one {
		return Origin{Kind: ReadNotFound, Name: pin, At: scan.Pos()}
	}
	return Origin{Kind: ReadDatabase}
}

// rowReadsOf is each call that gives expression, a local of the body, its row where the body
// gives it no value but a row of a QueryRow rowRead reads, two of them at least, on its paths, and
// otherwise none: a declaration with no value leaves a nil row, whose Scan answers no error.
func (s *Sink) rowReadsOf(expression ast.Expr) []ast.Expr {
	variable := s.localOf(expression)
	if variable == nil {
		return nil
	}
	held := s.assignmentsOf(variable)
	if held.unread {
		return nil
	}
	var reads []ast.Expr
	for _, each := range held.values {
		switch {
		case each.zero:
		case each.value != nil && s.rowRead(each.value):
			reads = append(reads, each.value)
		default:
			return nil
		}
	}
	if len(reads) < 2 {
		return nil
	}
	return reads
}

// rowRead reports whether expression is a row a QueryRow on a DatabaseReceivers type or a
// pgx.BatchResults answers: the call itself, or a local the body gives that row alone.
func (s *Sink) rowRead(expression ast.Expr) bool {
	read := s.answeredBy(expression)
	if read == nil || read.Name() != "QueryRow" || read.Signature().Recv() == nil {
		return false
	}
	query, _ := ast.Unparen(s.statementOf(expression).Fun).(*ast.SelectorExpr)
	return query != nil && (s.onDatabase(query.X, read) || pgxType(s.info.TypeOf(query.X), "BatchResults"))
}

// rowParam is the index of the function's own pgx.Row parameter expression names, which the body
// never assigns; -1 for any other expression.
func (s *Sink) rowParam(expression ast.Expr) int {
	ident, ok := ast.Unparen(expression).(*ast.Ident)
	if !ok {
		return -1
	}
	variable, ok := s.info.Uses[ident].(*types.Var)
	if !ok || !pgxType(variable.Type(), "Row") {
		return -1
	}
	index := slices.Index(s.params, variable)
	if index < 0 {
		return -1
	}
	if held := s.assignmentsOf(variable); held.unread || len(held.values) > 0 {
		return -1
	}
	return index
}

// RowOrigin is where expression, a pgx.Row a call is given, comes from: read where a QueryRow on a
// DatabaseReceivers type or a pgx.BatchResults answers it, always where that QueryRow's statement
// answers exactly one row, and else hash, what a stop of the calling function pins that statement
// by (rowPin); and param the index of the function's own pgx.Row parameter it is, which the body
// never assigns, or -1. Each Scan the census follows the row to takes the stop.
func (s *Sink) RowOrigin(expression ast.Expr) (read, always bool, param int, hash string) {
	read = s.rowRead(expression)
	if read {
		always, hash = s.rowPin(expression)
	}
	return read, always, s.rowParam(expression), hash
}

// rowPin is rowStatement's reading of the statement of the QueryRow that answers expression, with
// pin the statement's hash, or "built <index>" for a statement that is no constant (Built), which
// a built-statement stop pins by the code that builds it.
func (s *Sink) rowPin(expression ast.Expr) (one bool, pin string) {
	one, statement := s.rowStatement(expression)
	pin = statement.Hash
	if !one && pin == "" {
		if c := s.statementOf(expression); c != nil {
			pin = s.builtName(c)
		}
	}
	return one, pin
}

// inertDestinations reports whether each destination of c, a Scan, is inert, taking none of its
// function's variadic parameter's arguments (scanDestinations).
func (s *Sink) inertDestinations(c *ast.CallExpr) bool {
	inert, variadic := s.scanDestinations(c)
	return inert && variadic == 0
}

// scanDestinations reads the destinations of c, a Scan: inert where each argument is of an inert
// type; where c spreads the function's own variadic parameter, as the module's implementations of
// pgx's rows do, since those are the destinations of the Scan that calls the implementation, which
// that Scan's own reading holds to inert ones; and where c spreads a slice the body builds
// (builtDestinations). variadic is the index+1 of the function's variadic parameter whose
// arguments that slice takes, inert only where each call gives inert ones, and 0 where it takes
// none.
func (s *Sink) scanDestinations(c *ast.CallExpr) (inert bool, variadic int) {
	if !c.Ellipsis.IsValid() {
		return !slices.ContainsFunc(c.Args, func(destination ast.Expr) bool { return !Inert(s.info.TypeOf(destination)) }), 0
	}
	if len(c.Args) != 1 {
		return false, 0
	}
	if s.VariadicParam(c.Args[0]) >= 0 {
		return true, 0
	}
	return s.builtDestinations(c.Args[0], map[*types.Var]bool{})
}

// builtDestinations reads a slice of Scan destinations the body builds: a slice literal of the
// addresses of locals of inert types, or of their fields (localAddress); make's empty slice; an
// append of such addresses to such a slice, or of a spread of such a slice or of the function's own
// variadic parameter (variadic, its index+1); a local the body gives only such slices; and a call
// of a method of the package on a local receiver whose every return is a slice literal of the
// addresses of the receiver's fields of inert types (methodDestinations). Any other slice is not
// read.
func (s *Sink) builtDestinations(expression ast.Expr, seen map[*types.Var]bool) (inert bool, variadic int) {
	expression = ast.Unparen(expression)
	if elements, ok := s.literalElements(expression); ok {
		return !slices.ContainsFunc(elements, func(element ast.Expr) bool { return !s.localAddress(element) }), 0
	}
	if variable := s.localOf(expression); variable != nil {
		if seen[variable] {
			return true, 0
		}
		seen[variable] = true
		held := s.assignmentsOf(variable)
		if held.unread {
			return false, 0
		}
		for _, each := range held.values {
			if each.zero {
				continue
			}
			if each.value == nil {
				return false, 0
			}
			ok, from := s.builtDestinations(each.value, seen)
			if !ok {
				return false, 0
			}
			variadic = max(variadic, from)
		}
		return true, variadic
	}
	c, ok := expression.(*ast.CallExpr)
	if !ok {
		return false, 0
	}
	switch s.builtin(c) {
	case "make":
		return true, 0
	case "append":
		if len(c.Args) == 0 {
			return false, 0
		}
		inert, variadic = s.builtDestinations(c.Args[0], seen)
		rest := c.Args[1:]
		switch {
		case !inert:
			return false, 0
		case c.Ellipsis.IsValid() && len(rest) == 1:
			if index := s.VariadicParam(rest[0]); index >= 0 {
				return true, index + 1
			}
			more, from := s.builtDestinations(rest[0], seen)
			return more, max(variadic, from)
		}
		return !slices.ContainsFunc(rest, func(element ast.Expr) bool { return !s.localAddress(element) }), variadic
	}
	return s.methodDestinations(c), 0
}

// builtin is the name of the builtin function c calls; "" for any other call.
func (s *Sink) builtin(c *ast.CallExpr) string {
	ident, ok := ast.Unparen(c.Fun).(*ast.Ident)
	if !ok {
		return ""
	}
	if called, ok := s.info.Uses[ident].(*types.Builtin); ok {
		return called.Name()
	}
	return ""
}

// localAddress reports whether element is the address of a local of the body of an inert type,
// or of a field of one.
func (s *Sink) localAddress(element ast.Expr) bool {
	root, ok := s.addressRoot(element)
	return ok && s.localOf(root) != nil
}

// addressRoot is the variable element, the address of a variable or of a field of one, takes the
// address in, where element's type is inert.
func (s *Sink) addressRoot(element ast.Expr) (*ast.Ident, bool) {
	unary, ok := ast.Unparen(element).(*ast.UnaryExpr)
	if !ok || unary.Op != token.AND || !Inert(s.info.TypeOf(element)) {
		return nil, false
	}
	x := ast.Unparen(unary.X)
	for {
		selector, ok := x.(*ast.SelectorExpr)
		if !ok {
			break
		}
		if selection, ok := s.info.Selections[selector]; !ok || selection.Kind() != types.FieldVal {
			return nil, false
		}
		x = ast.Unparen(selector.X)
	}
	ident, ok := x.(*ast.Ident)
	return ident, ok
}

// methodDestinations reports whether c calls, with no argument, a method of the package on a
// local receiver or the address of one, whose every return is a slice literal of the addresses of
// its receiver's fields of inert types.
func (s *Sink) methodDestinations(c *ast.CallExpr) bool {
	selector, ok := ast.Unparen(c.Fun).(*ast.SelectorExpr)
	if !ok || s.bodies == nil || len(c.Args) > 0 {
		return false
	}
	fn, ok := s.info.Uses[selector.Sel].(*types.Func)
	if !ok || fn.Signature().Recv() == nil {
		return false
	}
	receiver := ast.Unparen(selector.X)
	if unary, ok := receiver.(*ast.UnaryExpr); ok && unary.Op == token.AND {
		receiver = ast.Unparen(unary.X)
	}
	body := s.bodies(fn)
	if s.localOf(receiver) == nil || body == nil {
		return false
	}
	returns, fields := 0, true
	ast.Inspect(body, func(visited ast.Node) bool {
		switch x := visited.(type) {
		case *ast.FuncLit:
			return false
		case *ast.ReturnStmt:
			returns++
			elements, ok := []ast.Expr(nil), len(x.Results) == 1
			if ok {
				elements, ok = s.literalElements(x.Results[0])
			}
			fields = fields && ok && !slices.ContainsFunc(elements, func(element ast.Expr) bool {
				root, ok := s.addressRoot(element)
				return !ok || s.info.Uses[root] != fn.Signature().Recv()
			})
		}
		return true
	})
	return returns > 0 && fields
}

// InertVariadic reports whether each argument c gives its callee's variadic parameter is of an
// inert type, or, where c spreads a slice, whether the body builds that slice of the addresses of
// inert locals (builtDestinations), or spreads its own variadic parameter, alone or appended; false
// where the callee takes no variadic parameter. forwards is the index+1 of the body's own variadic
// parameter the spread takes, whose arguments each call of the body gives in turn; 0 for none.
func (s *Sink) InertVariadic(c *ast.CallExpr) (inert bool, forwards int) {
	fn := calledFunc(s.info, c)
	if fn == nil || !fn.Signature().Variadic() {
		return false, 0
	}
	first := fn.Signature().Params().Len() - 1
	if len(c.Args) < first {
		return false, 0
	}
	rest := c.Args[first:]
	if c.Ellipsis.IsValid() {
		if len(rest) != 1 {
			return false, 0
		}
		if index := s.VariadicParam(rest[0]); index >= 0 {
			return true, index + 1
		}
		return s.builtDestinations(rest[0], map[*types.Var]bool{})
	}
	return !slices.ContainsFunc(rest, func(argument ast.Expr) bool { return !Inert(s.info.TypeOf(argument)) }), 0
}

// databaseError reports whether c, a call of fn, answers the database's own error (ReadDatabase):
// a statement method on a DatabaseReceivers type; a pgx.BatchResults' Exec, Query and Close; and
// the Err, or the Scan into inert destinations, of a pgx.Rows, of a pgx.CollectableRow, or of the
// rows a Query on a DatabaseReceivers type answers. None of them answers pgx.ErrNoRows.
func (s *Sink) databaseError(c *ast.CallExpr, fn *types.Func) bool {
	selector, ok := ast.Unparen(c.Fun).(*ast.SelectorExpr)
	if !ok || fn.Signature().Recv() == nil {
		return false
	}
	receiver := s.info.TypeOf(selector.X)
	switch {
	case pgxType(receiver, "BatchResults"):
		return fn.Name() == "Exec" || fn.Name() == "Query" || fn.Name() == "Close"
	case slices.Contains(databaseStatements, fn.Name()):
		return s.onDatabase(selector.X, fn)
	case fn.Name() != "Scan" && fn.Name() != "Err", fn.Name() == "Scan" && !s.inertDestinations(c):
		return false
	case pgxType(receiver, "Rows", "CollectableRow"):
		return true
	}
	query := s.statementOf(selector.X)
	read := s.answeredBy(selector.X)
	return read != nil && read.Name() == "Query" && s.onDatabase(ast.Unparen(query.Fun).(*ast.SelectorExpr).X, read)
}

// onDatabase reports whether x, the receiver of a call of fn, is a DatabaseReceivers type's, by its
// own type or by the type that declares fn.
func (s *Sink) onDatabase(x ast.Expr, fn *types.Func) bool {
	return slices.Contains(DatabaseReceivers, namedName(fn.Signature().Recv().Type())) ||
		slices.Contains(DatabaseReceivers, namedName(s.info.TypeOf(x)))
}

// answeredBy is the method whose result expression is, called in place or held in a local the body
// gives that result alone; nil for any other expression.
func (s *Sink) answeredBy(expression ast.Expr) *types.Func {
	c := s.statementOf(expression)
	if c == nil {
		return nil
	}
	if _, ok := ast.Unparen(c.Fun).(*ast.SelectorExpr); !ok {
		return nil
	}
	return calledFunc(s.info, c)
}

// statementOf is the call expression is, or the call whose result a local the body gives one
// value alone holds.
func (s *Sink) statementOf(expression ast.Expr) *ast.CallExpr {
	expression = ast.Unparen(expression)
	if ident, ok := expression.(*ast.Ident); ok {
		variable, ok := s.info.Uses[ident].(*types.Var)
		if !ok || packageLevel(variable) {
			return nil
		}
		held := s.assignmentsOf(variable)
		if held.unread || len(held.values) != 1 {
			return nil
		}
		if held.values[0].call != nil {
			return held.values[0].call
		}
		expression = ast.Unparen(held.values[0].value)
	}
	c, _ := expression.(*ast.CallExpr)
	return c
}

// DatabaseReceivers are the types whose statement methods read and write the stored rows, by
// "<path>.<name>": the server's queryers, the store's pool, and pgx's connections, pools and
// transactions. The capability census reads their Query, QueryRow and SendBatch as reads of the
// stored rows, and the error of a statement method of one as the database's own (ReadDatabase).
var DatabaseReceivers = []string{
	report.ModulePath + "/internal/dispatch/api.queryer", report.ModulePath + "/internal/dispatch/store.Queryer",
	report.ModulePath + "/internal/dispatch/store.Pool",
	pgxPath + ".Tx", pgxPath + ".Conn", pgxPath + "/pgxpool.Pool", pgxPath + "/pgxpool.Conn", pgxPath + "/pgxpool.Tx",
}

// databaseStatements are the methods of a DatabaseReceivers type whose error is the database's own.
var databaseStatements = []string{"Begin", "BeginCurrent", "BeginTx", "Commit", "CopyFrom", "Exec", "Query", "Rollback", "SendBatch"}

// wrapped is each operand c, a call of fn, wraps where fn wraps errors: fmt.Errorf's %w operands
// (wrapOperands), and errors.Join's operands. ok is false for any other function, for a format
// wrapOperands does not read, holds no %w or holds one with no argument left, and for errors.Join
// given a slice.
func (s *Sink) wrapped(c *ast.CallExpr, fn *types.Func) ([]ast.Expr, bool) {
	switch {
	case fn.Pkg().Path() == "errors" && fn.Name() == "Join" && fn.Signature().Recv() == nil:
		if c.Ellipsis.IsValid() {
			return nil, false
		}
		return c.Args, true
	case fn.Pkg().Path() == "fmt" && fn.Name() == "Errorf":
		wraps, ok := wrapOperands(s.info, c)
		if !ok {
			return nil, false
		}
		var operands []ast.Expr
		for _, at := range wraps {
			if at+1 >= len(c.Args) {
				return nil, false
			}
			operands = append(operands, c.Args[at+1])
		}
		return operands, len(operands) > 0
	}
	return nil, false
}

// wrapOperands is the index, among the arguments after the format of c, a call of fmt.Errorf, of
// each argument a %w verb of the format takes, as fmt reads the format (sqltext.Printf); a %w
// with no argument left takes the argument count, which names none. ok is false for a format that
// is no constant, for a spread call, whose argument count is unknown, and for a format with a
// directive that does not parse (fmt's BADINDEX and NOVERB): fmt reads on past such a directive by
// the rules of its error recovery, a bad index taking no argument, and the census does not take
// those rules as what the format wraps.
func wrapOperands(info *types.Info, c *ast.CallExpr) (wraps []int, ok bool) {
	if len(c.Args) == 0 || c.Ellipsis.IsValid() {
		return nil, false
	}
	value := info.Types[c.Args[0]].Value
	if value == nil || value.Kind() != constant.String {
		return nil, false
	}
	format := constant.StringVal(value)
	reading := sqltext.NewPrintf(len(c.Args) - 1)
	for at := 0; at < len(format); at++ {
		if format[at] != '%' {
			continue
		}
		verb, end, argument := reading.Directive(format, at)
		at = end - 1
		switch {
		case argument < 0 && verb != '%':
			return wraps, true
		case verb == 'w':
			wraps = append(wraps, argument)
		}
	}
	return wraps, true
}

// variadicParam is the index of the variadic parameter expression names; -1 for any other
// expression.
func (s *Sink) variadicParam(expression ast.Expr) int {
	ident, ok := ast.Unparen(expression).(*ast.Ident)
	if !ok || !s.variadic {
		return -1
	}
	if variable, ok := s.info.Uses[ident].(*types.Var); !ok || len(s.params) == 0 || s.params[len(s.params)-1] != variable {
		return -1
	}
	return len(s.params) - 1
}

// unassigned reports whether the body never assigns the parameter index or takes its address.
func (s *Sink) unassigned(index int) bool {
	held := s.assignmentsOf(s.params[index])
	return !held.unread && len(held.values) == 0
}

// VariadicParam is the index of the variadic parameter expression names, which the body never
// assigns; -1 for any other expression.
func (s *Sink) VariadicParam(expression ast.Expr) int {
	if index := s.variadicParam(expression); index >= 0 && s.unassigned(index) {
		return index
	}
	return -1
}

// SpreadElements is each element of a slice that expression, spread into a variadic call, holds
// where it is a slice literal or a local the body assigns once from one; ok is false for any other
// slice.
func (s *Sink) SpreadElements(expression ast.Expr) ([]ast.Expr, bool) {
	if elements, ok := s.literalElements(expression); ok {
		return elements, true
	}
	if variable := s.localOf(expression); variable != nil {
		if held := s.assignmentsOf(variable); !held.unread && len(held.values) == 1 && held.values[0].value != nil {
			return s.literalElements(held.values[0].value)
		}
	}
	return nil, false
}

// FuncValue is the function expression names, a func value passed to a call: a function literal
// (lit), a named function or a method of a concrete type (fn), either read through a local the
// body assigns once; both nil for any other func value.
func (s *Sink) FuncValue(expression ast.Expr) (lit *ast.FuncLit, fn *types.Func) {
	switch x := ast.Unparen(expression).(type) {
	case *ast.IndexExpr:
		if s.generic(x.X) {
			return s.FuncValue(x.X)
		}
	case *ast.IndexListExpr:
		if s.generic(x.X) {
			return s.FuncValue(x.X)
		}
	case *ast.FuncLit:
		return x, nil
	case *ast.Ident:
		if named, ok := s.info.Uses[x].(*types.Func); ok {
			return nil, named
		}
		if variable := s.localOf(x); variable != nil {
			if held := s.assignmentsOf(variable); !held.unread && len(held.values) == 1 && held.values[0].value != nil {
				return s.FuncValue(held.values[0].value)
			}
		}
	case *ast.SelectorExpr:
		selection, ok := s.info.Selections[x]
		if !ok {
			if named, ok := s.info.Uses[x.Sel].(*types.Func); ok {
				return nil, named
			}
			return nil, nil
		}
		method, ok := selection.Obj().(*types.Func)
		if ok && selection.Kind() != types.FieldVal && !types.IsInterface(selection.Recv()) {
			return nil, method
		}
	}
	return nil, nil
}

// funcValues is where expression, a func value of the body, comes from (FuncOrigins).
func (s *Sink) funcValues(expression ast.Expr, seen map[*types.Var]bool) []Origin {
	unread := []Origin{s.unreadOf(expression)}
	switch x := ast.Unparen(expression).(type) {
	case *ast.FuncLit:
		return []Origin{{Kind: ReadFunc, Expr: x}}
	case *ast.Ident:
		switch object := s.info.Uses[x].(type) {
		case *types.Nil:
			return []Origin{{Kind: ReadNil}}
		case *types.Func:
			return []Origin{{Kind: ReadFunc, Expr: x}}
		case *types.Var:
			origins := s.variable(object, x.Pos(), readsFunc, seen)
			for index := range origins {
				if origins[index].Kind == ReadUnread && origins[index].Name == "" {
					origins[index].Name = unread[0].Name
				}
			}
			return origins
		}
	case *ast.SelectorExpr:
		selection, ok := s.info.Selections[x]
		if !ok {
			switch object := s.info.Uses[x.Sel].(type) {
			case *types.Func:
				return []Origin{{Kind: ReadFunc, Expr: x}}
			case *types.Var:
				return s.variable(object, x.Pos(), readsFunc, seen)
			}
			return unread
		}
		switch {
		case selection.Kind() == types.FieldVal:
			return []Origin{{Kind: ReadStored, Var: selection.Obj().(*types.Var)}}
		case types.IsInterface(selection.Recv()) && selection.Kind() != types.MethodVal:
			return unread
		}
		return []Origin{{Kind: ReadFunc, Expr: x}}
	case *ast.IndexExpr:
		if s.generic(x.X) {
			return s.funcValues(x.X, seen)
		}
		return s.elements(x.X, seen)
	case *ast.IndexListExpr:
		if s.generic(x.X) {
			return s.funcValues(x.X, seen)
		}
	case *ast.CallExpr:
		if value, ok := s.info.Types[x.Fun]; ok && value.IsType() {
			if len(x.Args) == 1 {
				return s.funcValues(x.Args[0], seen)
			}
			return unread
		}
		return []Origin{s.result(x, 0, readsFunc, seen)}
	case *ast.StarExpr:
		if origins := s.pointees(x.X, map[*types.Var]bool{}); origins != nil {
			return origins
		}
	case *ast.TypeAssertExpr:
		if c, ok := ast.Unparen(x.X).(*ast.CallExpr); ok && x.Type != nil {
			if key := contextLoad(s.info, c); key != "" {
				return []Origin{{Kind: ReadStored, Name: key}}
			}
		}
	}
	return unread
}

// pointees is what expression, a pointer to a func value, points at, where every value the body
// gives it is a Load of a package-level variable or a field of a sync/atomic.Pointer (atomicLoad):
// what that variable or field holds (ReadStored), which the writes of its Store, Swap and
// CompareAndSwap give it (readStores); through a local the body gives such pointers alone, a nil
// pointer among them, whose dereference answers nothing. It is nil where any value is another.
func (s *Sink) pointees(expression ast.Expr, seen map[*types.Var]bool) []Origin {
	switch x := ast.Unparen(expression).(type) {
	case *ast.CallExpr:
		pointer := atomicLoad(s.info, x)
		if pointer == nil {
			return nil
		}
		if variable := storeVar(s.info, pointer); variable != nil && (packageLevel(variable) || variable.IsField()) {
			return []Origin{{Kind: ReadStored, Var: variable}}
		}
	case *ast.Ident:
		variable, ok := s.info.Uses[x].(*types.Var)
		if !ok || packageLevel(variable) || seen[variable] {
			return nil
		}
		seen[variable] = true
		held := s.assignmentsOf(variable)
		if held.unread || len(held.values) == 0 {
			return nil
		}
		origins := []Origin{}
		for _, each := range held.values {
			switch {
			case each.zero:
			case each.value != nil:
				more := s.pointees(each.value, seen)
				if more == nil {
					return nil
				}
				origins = append(origins, more...)
			default:
				return nil
			}
		}
		return origins
	}
	return nil
}

// elements is where each element of expression, a slice, an array or a map of func values of the
// body, comes from: each element of a literal, an append or a slicing; none of a make's, whose
// elements are nil until an append; through a variable (elementsOf); a field or a package-level
// variable, or an element of one of a nested slice or map type (ReadStored); and what slices.Clone
// or slices.Clip copies (copiedSlice). Any other is unread.
func (s *Sink) elements(expression ast.Expr, seen map[*types.Var]bool) []Origin {
	unread := []Origin{s.unreadOf(expression)}
	switch x := ast.Unparen(expression).(type) {
	case *ast.CompositeLit:
		var origins []Origin
		for _, element := range x.Elts {
			if pair, ok := element.(*ast.KeyValueExpr); ok {
				element = pair.Value
			}
			origins = append(origins, s.funcValues(element, seen)...)
		}
		return origins
	case *ast.Ident:
		variable, ok := s.info.Uses[x].(*types.Var)
		if !ok {
			if _, isNil := s.info.Uses[x].(*types.Nil); isNil {
				return []Origin{{Kind: ReadNil}}
			}
			return unread
		}
		return s.elementsOf(variable, unread, seen)
	case *ast.SelectorExpr:
		if selection, ok := s.info.Selections[x]; ok && selection.Kind() == types.FieldVal {
			return []Origin{{Kind: ReadStored, Var: selection.Obj().(*types.Var)}}
		}
		if variable, ok := s.info.Uses[x.Sel].(*types.Var); ok && packageLevel(variable) {
			return []Origin{{Kind: ReadStored, Var: variable}}
		}
	case *ast.IndexExpr:
		if root := storedRoot(s.info, x); root != nil && (root.IsField() || packageLevel(root)) && nested(root.Type()) {
			return []Origin{{Kind: ReadStored, Var: root}}
		}
	case *ast.SliceExpr:
		return s.elements(x.X, seen)
	case *ast.CallExpr:
		if copied := copiedSlice(s.info, x); copied != nil {
			return s.elements(copied, seen)
		}
		if s.builtin(x) == "make" {
			return []Origin{{Kind: ReadNil}}
		}
		if s.builtin(x) != "append" || len(x.Args) == 0 {
			return unread
		}
		origins := s.elements(x.Args[0], seen)
		if x.Ellipsis.IsValid() {
			if len(x.Args) != 2 {
				return unread
			}
			return append(origins, s.elements(x.Args[1], seen)...)
		}
		for _, element := range x.Args[1:] {
			origins = append(origins, s.funcValues(element, seen)...)
		}
		return origins
	}
	return unread
}

// elementsOf is where each element of variable comes from (elements): a package-level variable
// (ReadStored), the function's own variadic parameter, which the body never assigns
// (ReadVariadic), a variable a function literal captures, read in the function that declares it
// (ReadCapture, CapturedElements), and each value the body gives a local; unread, as unread names
// it, for any other parameter, and for a local the body writes an element of by its index.
func (s *Sink) elementsOf(variable *types.Var, unread []Origin, seen map[*types.Var]bool) []Origin {
	last := len(s.params) - 1
	switch {
	case packageLevel(variable):
		return []Origin{{Kind: ReadStored, Var: variable}}
	case s.variadic && last >= 0 && s.params[last] == variable && s.unassigned(last):
		return []Origin{{Kind: ReadVariadic, Value: last}}
	case variable.Pos() < s.body.Pos() || variable.Pos() >= s.body.End():
		if slices.Contains(s.params, variable) || slices.Contains(s.results, variable) || variable == s.recv {
			return unread
		}
		return []Origin{{Kind: ReadCapture, Var: variable, Elements: true}}
	case seen[variable]:
		return nil
	}
	seen[variable] = true
	held := s.assignmentsOf(variable)
	if held.unread {
		return unread
	}
	var origins []Origin
	for _, each := range held.values {
		switch {
		case each.zero:
		case each.value != nil:
			origins = append(origins, s.elements(each.value, seen)...)
		default:
			return unread
		}
	}
	return origins
}

// SpreadFuncs is where each element of expression, a slice of func values spread into a variadic
// call, comes from (elements).
func (s *Sink) SpreadFuncs(expression ast.Expr) []Origin {
	return s.elements(expression, map[*types.Var]bool{})
}

// copiedSlice is the slice c copies, a call of slices.Clone or slices.Clip, which holds the
// elements its argument does; nil for any other call.
func copiedSlice(info *types.Info, c *ast.CallExpr) ast.Expr {
	fun := ast.Unparen(c.Fun)
	if instance, ok := fun.(*ast.IndexExpr); ok {
		fun = ast.Unparen(instance.X)
	}
	selector, ok := fun.(*ast.SelectorExpr)
	if !ok || len(c.Args) != 1 {
		return nil
	}
	fn, ok := info.Uses[selector.Sel].(*types.Func)
	if !ok || fn.Pkg() == nil || fn.Pkg().Path() != "slices" || fn.Name() != "Clone" && fn.Name() != "Clip" {
		return nil
	}
	return c.Args[0]
}

// Captured is where variable, a parameter, the receiver or a local of the body that a function
// literal at at captures, comes from as a func value (FuncOrigins); ok is false where the body
// assigns it at or after at in a function literal, or takes its address. Where the body's own
// statements assign it at or after at, the literal can run after any of its values, so every
// value the body gives it counts, a call's result as that call's, as the body's own reads count
// them; otherwise the values before at. The one assignment at at it reads is of that literal
// itself (var walk func(); walk = func() { walk() }): the literal runs only once the assignment
// is done, so the variable holds it then.
func (s *Sink) Captured(variable *types.Var, at token.Pos) ([]Origin, bool) {
	held := s.assignmentsOf(variable)
	if held.unread {
		return nil, false
	}
	var own *ast.FuncLit
	readAt := at
	for _, each := range held.values {
		var assigned ast.Node
		switch {
		case each.value != nil:
			assigned = each.value
		case each.call != nil:
			assigned = each.call
		case each.element != nil:
			assigned = each.element
		}
		if lit, ok := ast.Unparen(each.value).(*ast.FuncLit); ok && lit.Pos() == at && own == nil {
			own = lit
			continue
		}
		if assigned == nil || assigned.End() <= at {
			continue
		}
		if inFuncLit(s.body, assigned.Pos()) {
			return nil, false
		}
		readAt = s.body.End()
	}
	origins := s.variable(variable, readAt, readsFunc, map[*types.Var]bool{})
	if own != nil {
		origins = append(origins, Origin{Kind: ReadFunc, Expr: own})
	}
	return origins, true
}

// inFuncLit reports whether at, a place in root, is inside a function literal root holds.
func inFuncLit(root ast.Node, at token.Pos) bool {
	inside := false
	ast.Inspect(root, func(visited ast.Node) bool {
		if inside || visited == nil || at < visited.Pos() || at >= visited.End() {
			return false
		}
		if _, literal := visited.(*ast.FuncLit); literal {
			inside = true
			return false
		}
		return true
	})
	return inside
}

// CapturedError is where variable, a parameter, a named result or a local of the body that a
// function literal captures as an error, comes from: every value the body gives it, in its own
// statements and in its literals', since the literal can run after any of them; ok is false where
// the body gives it a value it cannot follow or takes its address.
func (s *Sink) CapturedError(variable *types.Var) ([]Origin, bool) {
	if s.assignmentsOf(variable).unread {
		return nil, false
	}
	return s.variable(variable, s.body.End(), readsError, map[*types.Var]bool{}), true
}

// CapturedElements is where each element of variable, a slice, an array or a map of func values
// of the body that a function literal at at captures, comes from (elementsOf); ok is false where
// Captured's would be.
func (s *Sink) CapturedElements(variable *types.Var, at token.Pos) ([]Origin, bool) {
	held := s.assignmentsOf(variable)
	if held.unread {
		return nil, false
	}
	for _, each := range held.values {
		switch {
		case each.value != nil && each.value.End() > at, each.call != nil && each.call.End() > at, each.element != nil && each.element.End() > at:
			return nil, false
		}
	}
	return s.elementsOf(variable, []Origin{{Kind: ReadUnread, Name: "elements of " + variable.Name()}}, map[*types.Var]bool{}), true
}

// FuncReceiver is the receiver c, a call of a method of a func type, calls it on; nil for any
// other call.
func FuncReceiver(info *types.Info, c *ast.CallExpr) ast.Expr {
	selector, ok := ast.Unparen(c.Fun).(*ast.SelectorExpr)
	if !ok {
		return nil
	}
	selection, ok := info.Selections[selector]
	if !ok || selection.Kind() != types.MethodVal {
		return nil
	}
	if _, isFunc := selection.Recv().Underlying().(*types.Signature); !isFunc {
		return nil
	}
	return selector.X
}

// generic reports whether expression names a generic function an index instantiates.
func (s *Sink) generic(expression ast.Expr) bool {
	var ident *ast.Ident
	switch x := ast.Unparen(expression).(type) {
	case *ast.Ident:
		ident = x
	case *ast.SelectorExpr:
		ident = x.Sel
	default:
		return false
	}
	_, instantiated := s.info.Instances[ident]
	return instantiated
}

// localOf is the local of the body expression names, nil for any other expression.
func (s *Sink) localOf(expression ast.Expr) *types.Var {
	ident, ok := ast.Unparen(expression).(*ast.Ident)
	if !ok {
		return nil
	}
	variable, ok := s.info.Uses[ident].(*types.Var)
	if !ok || packageLevel(variable) || variable.Pos() < s.body.Pos() || variable.Pos() >= s.body.End() {
		return nil
	}
	return variable
}

// literalElements is each element of expression where it is a slice or an array literal.
func (s *Sink) literalElements(expression ast.Expr) ([]ast.Expr, bool) {
	literal, ok := ast.Unparen(expression).(*ast.CompositeLit)
	if !ok {
		return nil, false
	}
	switch s.info.TypeOf(literal).Underlying().(type) {
	case *types.Slice, *types.Array:
	default:
		return nil, false
	}
	elements := make([]ast.Expr, len(literal.Elts))
	for index, element := range literal.Elts {
		if pair, ok := element.(*ast.KeyValueExpr); ok {
			element = pair.Value
		}
		elements[index] = element
	}
	return elements, true
}

// assignmentsOf is each value the body gives variable, read once for every variable of the body.
func (s *Sink) assignmentsOf(variable *types.Var) *assignments {
	if s.locals == nil {
		s.readLocals()
	}
	if held := s.locals[variable]; held != nil {
		return held
	}
	return &assignments{}
}

// readLocals reads each value the body gives each variable in its own statements and in those of
// its function literals, an assignment or a declaration, a func value a comma-ok index of a map
// gives as that element and the value a comma-ok assertion of a context's value under a key type
// gives (contextLoad) among them, and the error errors.As reads a variable's value from; and
// marks unread each it gives one the census cannot follow: a range's key or value, an increment,
// an assignment that computes, an address taken but errors.As's and a sync/atomic.Pointer's
// Store's, and a literal's range of a variable.
func (s *Sink) readLocals() {
	s.locals = map[*types.Var]*assignments{}
	held := func(expression ast.Expr) *assignments {
		ident, ok := ast.Unparen(expression).(*ast.Ident)
		if !ok {
			return nil
		}
		variable, _ := s.info.ObjectOf(ident).(*types.Var)
		if variable == nil || packageLevel(variable) {
			return nil
		}
		if s.locals[variable] == nil {
			s.locals[variable] = &assignments{}
		}
		return s.locals[variable]
	}
	tuple := func(each *assignments, values []ast.Expr, index int, target ast.Expr) {
		if c, ok := ast.Unparen(values[0]).(*ast.CallExpr); ok && len(values) == 1 {
			each.values = append(each.values, assigned{call: c, result: index})
			return
		}
		if element, ok := ast.Unparen(values[0]).(*ast.IndexExpr); ok && len(values) == 1 && index == 0 {
			if _, isFunc := s.info.TypeOf(target).Underlying().(*types.Signature); isFunc {
				each.values = append(each.values, assigned{value: element})
				return
			}
		}
		if assertion, ok := ast.Unparen(values[0]).(*ast.TypeAssertExpr); ok && len(values) == 1 && index == 0 {
			if c, ok := ast.Unparen(assertion.X).(*ast.CallExpr); ok && contextLoad(s.info, c) != "" {
				each.values = append(each.values, assigned{value: assertion})
				return
			}
		}
		each.unread = true
	}
	asTargets := map[*ast.UnaryExpr]bool{}
	var visit func(root ast.Node, lit *ast.FuncLit)
	visit = func(root ast.Node, lit *ast.FuncLit) {
		ast.Inspect(root, func(visited ast.Node) bool {
			switch x := visited.(type) {
			case *ast.FuncLit:
				visit(x.Body, x)
				return false
			case *ast.AssignStmt:
				for index, target := range x.Lhs {
					if element, ok := ast.Unparen(target).(*ast.IndexExpr); ok && s.info.TypeOf(element.X) != nil && funcElement(s.info.TypeOf(element.X)) != nil {
						if each := held(element.X); each != nil {
							each.unread = true
						}
					}
					each := held(target)
					switch {
					case each == nil:
					case x.Tok != token.ASSIGN && x.Tok != token.DEFINE:
						each.unread = true
					case len(x.Lhs) == len(x.Rhs):
						each.values = append(each.values, assigned{value: x.Rhs[index]})
					default:
						tuple(each, x.Rhs, index, target)
					}
				}
			case *ast.ValueSpec:
				for index, name := range x.Names {
					each := held(name)
					switch {
					case each == nil:
					case len(x.Values) == 0:
						each.values = append(each.values, assigned{zero: true})
					case len(x.Values) == len(x.Names):
						each.values = append(each.values, assigned{value: x.Values[index]})
					default:
						tuple(each, x.Values, index, name)
					}
				}
			case *ast.RangeStmt:
				if each := held(x.Key); each != nil {
					each.unread = true
				}
				if each := held(x.Value); each != nil {
					elements, ok := s.literalElements(x.X)
					variadic := s.variadicParam(x.X)
					_, isFunc := s.info.TypeOf(x.Value).Underlying().(*types.Signature)
					switch {
					case lit == nil && !ok && variadic < 0 && isFunc && x.Tok == token.DEFINE:
						each.values = append(each.values, assigned{element: x.X})
					case lit != nil || !ok && variadic < 0:
						each.unread = true
					case variadic >= 0:
						each.values = append(each.values, assigned{variadic: variadic + 1})
					}
					for _, element := range elements {
						each.values = append(each.values, assigned{value: element})
					}
				}
			case *ast.IncDecStmt:
				if each := held(x.X); each != nil {
					each.unread = true
				}
			case *ast.CallExpr:
				// errors.As gives its target an error of its first argument's chain.
				if fn := calledFunc(s.info, x); fn != nil && fn.Pkg() != nil && fn.Pkg().Path() == "errors" && fn.Name() == "As" && len(x.Args) == 2 {
					if target, ok := ast.Unparen(x.Args[1]).(*ast.UnaryExpr); ok && target.Op == token.AND {
						if each := held(target.X); each != nil {
							asTargets[target] = true
							each.values = append(each.values, assigned{value: x.Args[0]})
						}
					}
				}
				// A sync/atomic.Pointer's Store keeps the variable's address, whose value its Load reads
				// back (pointees), where the body assigns the variable nothing else.
				if _, value, ok := atomicStore(s.info, x); ok && value != nil {
					for _, argument := range x.Args {
						if address, ok := ast.Unparen(argument).(*ast.UnaryExpr); ok && address.Op == token.AND && address.X == value {
							asTargets[address] = true
						}
					}
				}
			case *ast.UnaryExpr:
				if x.Op == token.AND && !asTargets[x] {
					if each := held(x.X); each != nil {
						each.unread = true
					}
				}
			}
			return true
		})
	}
	visit(s.body, nil)
}

// pgxPath is the path of pgx, whose reads of one row answer pgx.ErrNoRows where no row is found.
const pgxPath = "github.com/jackc/pgx/v5"

// calledFunc is the function or method c names, as the type information resolves it, without the
// type arguments it is instantiated with; nil for a call through a value, a conversion or a
// builtin.
func calledFunc(info *types.Info, c *ast.CallExpr) *types.Func {
	var object types.Object
	switch fun := withoutInstance(c.Fun).(type) {
	case *ast.Ident:
		object = info.Uses[fun]
	case *ast.SelectorExpr:
		if selection, ok := info.Selections[fun]; ok {
			object = selection.Obj()
		} else {
			object = info.Uses[fun.Sel]
		}
	}
	fn, _ := object.(*types.Func)
	if fn == nil {
		return nil
	}
	return fn.Origin()
}

func isCode(t types.Type) bool {
	return t != nil && namedName(t) == CodePackage+".Code"
}

func isInt(t types.Type) bool {
	if t == nil {
		return false
	}
	basic, ok := t.Underlying().(*types.Basic)
	return ok && basic.Info()&types.IsInteger != 0
}

// intValue is a constant's value as an int, where it is an integer that fits one.
func intValue(value constant.Value) (int, bool) {
	if value.Kind() != constant.Int {
		return 0, false
	}
	number, exact := constant.Int64Val(value)
	return int(number), exact
}

// readStatus reads n's WritesStatus sites, where each result it returns that is an error, a code
// or a func value comes from, and the package-level variables it changes; recordCalls reads its
// calls' error and func arguments through the same sink.
func (b *builder) readStatus(n *node) {
	n.sink = NewSink(b.pass.TypesInfo, n.body, n.sig)
	n.sink.ReadBodies(b.bodyOf)
	n.statuses = n.sink.Sites()
	n.returns = n.sink.Returns()
	n.funcReturns = n.sink.FuncReturns()
	n.assigns = n.sink.Assigned()
}

// bodyOf is the body of fn, a declared function of the package; nil for any other.
func (b *builder) bodyOf(fn *types.Func) *ast.BlockStmt {
	if n := b.declared[fn]; n != nil {
		return n.body
	}
	return nil
}

// Assigned is each package-level variable the body, but its function literals, assigns, takes
// the address of, or stores through: a target, an operand of & or the receiver of a call of a
// pointer method on a variable that is no pointer, rooted at the variable through fields,
// elements, pointees, slices and type assertions. A variable of a package outside the module
// counts only where the body can hand it code of the module: through &, or by a value or a
// pointer method's argument that is neither nil nor Inert. So syscall.ForkLock.RLock() and
// `flagSnapshot = nil` change no such variable, and `http.DefaultTransport = f` does.
func (s *Sink) Assigned() []*types.Var {
	var assigned []*types.Var
	carries := func(value types.TypeAndValue) bool {
		return !value.IsNil() && (value.Type == nil || !Inert(value.Type))
	}
	add := func(expression ast.Expr, carried bool) {
		variable := s.rootVar(expression)
		if variable == nil || slices.Contains(assigned, variable) || !carried && !report.InModule(variable.Pkg().Path()) {
			return
		}
		assigned = append(assigned, variable)
	}
	ast.Inspect(s.body, func(visited ast.Node) bool {
		switch x := visited.(type) {
		case *ast.FuncLit:
			return false
		case *ast.AssignStmt:
			for index, target := range x.Lhs {
				if len(x.Rhs) == len(x.Lhs) {
					add(target, carries(s.info.Types[x.Rhs[index]]))
					continue
				}
				tuple, _ := s.info.TypeOf(x.Rhs[0]).(*types.Tuple)
				add(target, tuple == nil || index >= tuple.Len() || carries(types.TypeAndValue{Type: tuple.At(index).Type()}))
			}
		case *ast.RangeStmt:
			if x.Tok == token.ASSIGN {
				for _, target := range []ast.Expr{x.Key, x.Value} {
					if target != nil {
						add(target, carries(types.TypeAndValue{Type: s.info.TypeOf(target)}))
					}
				}
			}
		case *ast.IncDecStmt:
			add(x.X, false)
		case *ast.UnaryExpr:
			if x.Op == token.AND {
				add(x.X, true)
			}
		case *ast.CallExpr:
			selector, ok := ast.Unparen(x.Fun).(*ast.SelectorExpr)
			if !ok {
				break
			}
			fn, ok := s.info.Uses[selector.Sel].(*types.Func)
			if !ok || fn.Signature().Recv() == nil {
				break
			}
			if _, pointer := fn.Signature().Recv().Type().(*types.Pointer); !pointer {
				break
			}
			if t := s.info.TypeOf(selector.X); t != nil {
				if _, isPointer := t.Underlying().(*types.Pointer); !isPointer {
					add(selector.X, slices.ContainsFunc(x.Args, func(argument ast.Expr) bool { return carries(s.info.Types[argument]) }))
				}
			}
		}
		return true
	})
	return assigned
}

// rootVar is the package-level variable expression reaches through fields, elements, pointees,
// slices and type assertions; nil where it roots at anything else.
func (s *Sink) rootVar(expression ast.Expr) *types.Var {
	for {
		switch x := ast.Unparen(expression).(type) {
		case *ast.Ident:
			if variable, ok := s.info.Uses[x].(*types.Var); ok && packageLevel(variable) {
				return variable
			}
			return nil
		case *ast.SelectorExpr:
			if variable, ok := s.info.Uses[x.Sel].(*types.Var); ok && packageLevel(variable) {
				return variable
			}
			expression = x.X
		case *ast.IndexExpr:
			expression = x.X
		case *ast.IndexListExpr:
			expression = x.X
		case *ast.StarExpr:
			expression = x.X
		case *ast.SliceExpr:
			expression = x.X
		case *ast.TypeAssertExpr:
			expression = x.X
		default:
			return nil
		}
	}
}

// recordContexts writes each type the package's files declare that implements context.Context
// with an Err of its own (declaresErr).
func (b *builder) recordContexts() {
	for _, file := range b.sources {
		for _, declared := range file.Decls {
			general, ok := declared.(*ast.GenDecl)
			if !ok || general.Tok != token.TYPE {
				continue
			}
			for _, spec := range general.Specs {
				object, ok := b.pass.TypesInfo.Defs[spec.(*ast.TypeSpec).Name].(*types.TypeName)
				if ok && !types.IsInterface(object.Type()) && implementsContext(object.Type()) && declaresErr(object) {
					b.pkg.Contexts = append(b.pkg.Contexts, b.str(objectName(object)))
				}
			}
		}
	}
}

// recordRows writes each type of the module whose value the package's files hand on as a pgx.Row
// or a pgx.CollectableRow: as an argument, a result, a value assigned or declared, an element or
// a field of a composite literal, or the operand of a conversion.
func (b *builder) recordRows() {
	info := b.pass.TypesInfo
	recorded := map[string]bool{}
	hand := func(target types.Type, value ast.Expr) {
		if target == nil || !pgxType(target, "Row", "CollectableRow") {
			return
		}
		t := info.TypeOf(value)
		if pointer, ok := t.(*types.Pointer); ok {
			t = pointer.Elem()
		}
		named, ok := t.(*types.Named)
		if !ok || types.IsInterface(named) || named.Obj().Pkg() == nil || !report.InModule(named.Obj().Pkg().Path()) {
			return
		}
		if name := objectName(named.Obj()); !recorded[name] {
			recorded[name] = true
			b.pkg.Rows = append(b.pkg.Rows, b.str(name))
		}
	}
	var visit func(body ast.Node, results *types.Tuple)
	visit = func(body ast.Node, results *types.Tuple) {
		ast.Inspect(body, func(visited ast.Node) bool {
			switch x := visited.(type) {
			case *ast.FuncLit:
				if signature, ok := info.TypeOf(x).(*types.Signature); ok {
					visit(x.Body, signature.Results())
				}
				return false
			case *ast.CallExpr:
				if info.Types[x.Fun].IsType() && len(x.Args) == 1 {
					hand(info.TypeOf(x.Fun), x.Args[0])
					break
				}
				signature, ok := info.TypeOf(x.Fun).(*types.Signature)
				if !ok {
					break
				}
				for index, argument := range x.Args {
					switch params := signature.Params(); {
					case signature.Variadic() && index >= params.Len()-1 && !x.Ellipsis.IsValid():
						if slice, ok := params.At(params.Len() - 1).Type().(*types.Slice); ok {
							hand(slice.Elem(), argument)
						}
					case index < params.Len():
						hand(params.At(index).Type(), argument)
					}
				}
			case *ast.ReturnStmt:
				if results != nil && len(x.Results) == results.Len() {
					for index, result := range x.Results {
						hand(results.At(index).Type(), result)
					}
				}
			case *ast.AssignStmt:
				if len(x.Lhs) == len(x.Rhs) {
					for index, target := range x.Lhs {
						hand(info.TypeOf(target), x.Rhs[index])
					}
				}
			case *ast.ValueSpec:
				if x.Type != nil {
					for _, value := range x.Values {
						hand(info.TypeOf(x.Type), value)
					}
				}
			case *ast.CompositeLit:
				switch u := info.TypeOf(x).Underlying().(type) {
				case *types.Struct:
					for index, element := range x.Elts {
						if pair, ok := element.(*ast.KeyValueExpr); ok {
							if key, ok := pair.Key.(*ast.Ident); ok {
								if field, ok := info.Uses[key].(*types.Var); ok {
									hand(field.Type(), pair.Value)
								}
							}
						} else if index < u.NumFields() {
							hand(u.Field(index).Type(), element)
						}
					}
				case *types.Slice:
					for _, element := range x.Elts {
						hand(u.Elem(), element)
					}
				}
			}
			return true
		})
	}
	for _, file := range b.sources {
		for _, declared := range file.Decls {
			switch x := declared.(type) {
			case *ast.FuncDecl:
				if fn, ok := info.Defs[x.Name].(*types.Func); ok && x.Body != nil {
					visit(x.Body, fn.Signature().Results())
				}
			case *ast.GenDecl:
				visit(x, nil)
			}
		}
	}
}

// declaresErr reports whether the type object names declares an Err method itself, on the type or
// its pointer: a type that only embeds a context takes that context's Err, which answers
// context.Canceled or context.DeadlineExceeded.
func declaresErr(object *types.TypeName) bool {
	named, ok := object.Type().(*types.Named)
	if !ok {
		return false
	}
	for index := range named.NumMethods() {
		if named.Method(index).Name() == "Err" {
			return true
		}
	}
	return false
}

// implementsContext reports whether t or its pointer has context.Context's methods, by their
// names and the number of their parameters and results.
func implementsContext(t types.Type) bool {
	set := types.NewMethodSet(types.NewPointer(t))
	for name, arity := range map[string][2]int{"Deadline": {0, 2}, "Done": {0, 1}, "Err": {0, 1}, "Value": {1, 1}} {
		selection := set.Lookup(nil, name)
		if selection == nil {
			return false
		}
		signature := selection.Type().(*types.Signature)
		if signature.Params().Len() != arity[0] || signature.Results().Len() != arity[1] {
			return false
		}
	}
	return true
}

// recordSentinels writes each package-level variable of type error that the package's files
// declare with a value, and where that value comes from by the declaration alone.
func (b *builder) recordSentinels() {
	sink := NewSink(b.pass.TypesInfo, &ast.BlockStmt{}, nil)
	for _, file := range b.sources {
		for _, declared := range file.Decls {
			general, ok := declared.(*ast.GenDecl)
			if !ok || general.Tok != token.VAR {
				continue
			}
			for _, spec := range general.Specs {
				value, ok := spec.(*ast.ValueSpec)
				if !ok || len(value.Values) != len(value.Names) {
					continue
				}
				for index, name := range value.Names {
					variable, ok := b.pass.TypesInfo.Defs[name].(*types.Var)
					if !ok || !types.Identical(variable.Type(), errorType) {
						continue
					}
					b.pkg.Sentinels = append(b.pkg.Sentinels, Sentinel{Var: b.str(objectName(variable)), From: b.declaredReads(sink.Origins(value.Values[index]))})
				}
			}
		}
	}
}

// declaredReads writes origins read off a declaration, where a result of a call is unread, named
// by its call.
func (b *builder) declaredReads(origins []Origin) []Read {
	reads := make([]Read, len(origins))
	for index, origin := range origins {
		read := Read{Kind: origin.Kind, Value: origin.Value, Name: b.str(origin.Name), Result: origin.Result, Variadic: origin.Variadic, Ended: origin.Ended, Of: b.declaredReads(origin.Of)}
		switch origin.Kind {
		case ReadResult:
			read = Read{Kind: ReadUnread, Name: b.str("call " + types.ExprString(origin.Call.Fun))}
		case ReadFuncCall:
			read = Read{Kind: ReadUnread, Name: b.str(origin.Name)}
		}
		reads[index] = read
	}
	return reads
}

// recordStatus writes n's WritesStatus sites beside census, its other census sites, in the order of
// the body's source, and where each result it returns comes from, each name in Strings and each
// call by its place in n's recorded calls. A result whose every origin is nil is left out; an
// unread origin is kept by its name, which a Holds stop's holdings name (the capability census's
// "<function> returns <origin> <type>").
func (b *builder) recordStatus(n *node, census []CensusSite) ([]CensusSite, []Returned) {
	if len(n.statuses) > 0 {
		for _, site := range n.statuses {
			census = append(census, CensusSite{At: b.pos(site.At), Kind: WritesStatus, Name: b.str(site.Name), Status: b.reads(n, site.Reads)})
		}
		slices.SortStableFunc(census, func(x, y CensusSite) int {
			return cmp.Or(cmp.Compare(x.At.Line, y.At.Line), cmp.Compare(x.At.Column, y.At.Column))
		})
	}
	var returned []Returned
	for _, each := range n.returns {
		if slices.ContainsFunc(each.From, func(origin Origin) bool { return origin.Kind != ReadNil }) {
			returned = append(returned, Returned{Result: each.Result, From: b.reads(n, each.From)})
		}
	}
	return census, returned
}

// reads writes origins as the summary keeps them: a result of an error or a code read off a call
// the summary keeps none of is unread, named by its call, since nothing names the function the
// call runs.
func (b *builder) reads(n *node, origins []Origin) []Read {
	if len(origins) == 0 {
		return nil
	}
	reads := make([]Read, len(origins))
	for index, origin := range origins {
		read := Read{Kind: origin.Kind, Value: origin.Value, Name: b.str(origin.Name), Result: origin.Result, Variadic: origin.Variadic, Ended: origin.Ended, Of: b.reads(n, origin.Of)}
		switch {
		case origin.Kind == ReadResult && (origin.Name == "" || strings.HasPrefix(origin.Name, InterfaceResult)):
			unread := Read{Kind: ReadUnread, Name: b.str("call " + types.ExprString(origin.Call.Fun))}
			if origin.Name != "" {
				unread = read.Of[0]
			}
			read = unread
			for _, c := range n.calls {
				if c.expr == origin.Call && c.index >= 0 {
					read = Read{Kind: ReadResult, Value: origin.Value, Name: b.str(origin.Name), Call: c.index + 1, Ended: origin.Ended, Of: b.reads(n, origin.Of)}
				}
			}
			if holder, c := b.heldCall(n, origin.Call); c != nil {
				read = Read{Kind: ReadResult, Value: origin.Value, Name: b.str(origin.Name), Call: c.index + 1, In: holder.index + 1, Ended: origin.Ended, Of: b.reads(n, origin.Of)}
			}
		case origin.Kind == ReadFunc:
			read = Read{Kind: ReadUnread, Name: b.str("function the summary keeps none of")}
			for _, t := range b.functionValue(origin.Expr) {
				switch value, ok := b.value(t); {
				case ok && value.Func != 0:
					read = Read{Kind: ReadFunc, Value: value.Func}
				case ok && value.Interface > 0 && value.Method >= 0:
					read = Read{Kind: ReadFunc, Value: value.Method, Interface: value.Interface}
				case !ok:
					read = Read{Kind: ReadInert, Name: b.str(b.inertName(t))}
				}
			}
		case origin.Kind == ReadArgument:
			if name, iface, typed := b.argumentType(origin.Expr, origin.Elements); typed {
				read.Name, read.Interface = name, iface
			}
		case origin.Kind == ReadCapture:
			read = b.capture(n, origin.Var, origin.Elements)
		case origin.Kind == ReadStored && origin.Var == nil:
			read = Read{Kind: ReadStored, Name: b.str(origin.Name)}
		case origin.Kind == ReadStored:
			read = Read{Kind: ReadUnread, Name: b.str("stored " + origin.Var.Name())}
			if key := b.keyer.Key(origin.Var.Origin()); key != "" {
				read = Read{Kind: ReadStored, Name: b.str(key)}
			}
		case origin.Kind == ReadFuncCall, origin.Kind == ReadOutside && origin.Call != nil:
			for _, c := range n.calls {
				if c.expr == origin.Call && c.index >= 0 {
					read.Call = c.index + 1
				}
			}
		case origin.Call != nil && origin.Kind == ReadCallback:
			for _, c := range n.calls {
				if c.expr == origin.Call && c.index >= 0 {
					read.Call = c.index + 1
				}
			}
			if read.Call == 0 && origin.Kind == ReadCallback {
				read.Kind, read.Name = ReadUnread, b.str("callback "+types.ExprString(origin.Call.Args[origin.Value]))
			}
		case origin.Kind == ReadHook:
			for _, c := range n.calls {
				if c.expr == origin.Call && c.index >= 0 {
					read.Call = c.index + 1
				}
			}
			if read.Call == 0 {
				read.Kind, read.Name = ReadUnread, b.str(fmt.Sprintf("hook %d of call %s", origin.Value, types.ExprString(origin.Call.Fun)))
			}
		}
		reads[index] = read
	}
	return reads
}

// heldCall is expression, a call one of the function literals n holds makes, as the summary keeps
// it, with that literal; nil where n's own body makes it, where no literal n holds makes it, and
// where the summary keeps neither the literal nor the call.
func (b *builder) heldCall(n *node, expression *ast.CallExpr) (*node, *call) {
	if n.body == nil || expression.Pos() < n.body.Pos() || expression.End() > n.body.End() {
		return nil, nil
	}
	for _, each := range b.nodes {
		if each == n || !each.recorded {
			continue
		}
		holder := each.within
		for holder != nil && holder != n {
			holder = holder.within
		}
		if holder == nil {
			continue
		}
		for _, c := range each.calls {
			if c.expr == expression && c.index >= 0 {
				return each, c
			}
		}
	}
	return nil, nil
}

// capture is variable, which the function literal n captures, read in the frame of the function
// that declares it: as a func value (Sink.Captured), with elements as the elements it holds
// (Sink.CapturedElements), or as an error (Sink.CapturedError), by its type; unread where that
// function is not kept, or where it cannot read the variable there.
func (b *builder) capture(n *node, variable *types.Var, elements bool) Read {
	unread := Read{Kind: ReadUnread, Name: b.str("capture " + variable.Name())}
	declaring := n.within
	for declaring != nil && !declares(declaring.body, declaring.sig, variable) {
		declaring = declaring.within
	}
	if declaring == nil || !declaring.recorded || declaring.sink == nil {
		return unread
	}
	var origins []Origin
	var ok bool
	switch _, isFunc := variable.Type().Underlying().(*types.Signature); {
	case elements:
		origins, ok = declaring.sink.CapturedElements(variable, n.at)
	case isFunc:
		origins, ok = declaring.sink.Captured(variable, n.at)
	default:
		origins, ok = declaring.sink.CapturedError(variable)
	}
	if !ok {
		return unread
	}
	return Read{Kind: ReadCapture, Value: declaring.index + 1, Of: b.reads(declaring, origins)}
}

// declares reports whether variable is a local of body or a parameter, a result or the receiver of
// sig.
func declares(body *ast.BlockStmt, sig *types.Signature, variable *types.Var) bool {
	if body != nil && body.Pos() <= variable.Pos() && variable.Pos() < body.End() {
		return true
	}
	if sig == nil {
		return false
	}
	return sig.Recv() == variable || slices.Contains(slices.Collect(sig.Params().Variables()), variable) ||
		slices.Contains(slices.Collect(sig.Results().Variables()), variable)
}

// Writing is what a WritesStatus site of the package says: "status <what it calls> <how it reads
// each status>", WriteHeader for a call of it (StatusSite), and for each argument that holds none,
// "-".
func (p *Package) Writing(site CensusSite) string {
	name := strings.Replace(p.Strings[site.Name], report.ModulePath+"/", "", 1)
	if name == "" {
		name = "WriteHeader"
	}
	text := "status " + name
	for _, read := range site.Status {
		text += " " + p.readText(read)
	}
	return text
}

// ReturnedText is where one result of a function of the package comes from: "returns <result>
// <each origin>", " or " between two.
func (p *Package) ReturnedText(returned Returned) string {
	from := make([]string, len(returned.From))
	for index, read := range returned.From {
		from[index] = p.readText(read)
	}
	return "returns " + strconv.Itoa(returned.Result) + " " + strings.Join(from, " or ")
}

func (p *Package) readText(read Read) string {
	name := strings.TrimPrefix(p.Strings[read.Name], report.ModulePath+"/")
	of := func() string {
		texts := make([]string, len(read.Of))
		for index, each := range read.Of {
			texts[index] = p.readText(each)
		}
		return strings.Join(texts, " ")
	}
	switch read.Kind {
	case ReadNone:
		return "-"
	case ReadConstant:
		return strconv.Itoa(read.Value)
	case ReadParam:
		return "param " + strconv.Itoa(read.Value)
	case ReadCode:
		return "code " + name
	case ReadCodeStatus:
		return "(status of " + of() + ")"
	case ReadResult:
		if read.Call > 0 {
			return fmt.Sprintf("(result %d of call %d)", read.Value, read.Call-1)
		}
		return fmt.Sprintf("(result %d of %s %s)", read.Value, name, of())
	case ReadEither:
		return "(either " + of() + ")"
	case ReadNil:
		return "nil"
	case ReadBuilt:
		return "built " + name
	case ReadVar:
		return "var " + name
	case ReadField:
		return "field " + name
	case ReadNotFound:
		if name != "" {
			return "notfound " + name
		}
		return "notfound"
	case ReadDatabase:
		return "database"
	case ReadRowParam:
		return "notfound row of param " + strconv.Itoa(read.Value)
	case ReadCallback:
		return fmt.Sprintf("(result %d of the function argument %d of call %d passes)", read.Result, read.Value, read.Call-1)
	case ReadHook:
		return fmt.Sprintf("(error of hook %d of call %d)", read.Value, read.Call-1)
	case ReadParamCall:
		return fmt.Sprintf("(result %d of a call of param %d)", read.Result, read.Value)
	case ReadFuncCall:
		return fmt.Sprintf("(result %d of a call of %s)", read.Result, of())
	case ReadFunc:
		if read.Interface > 0 {
			return fmt.Sprintf("method %d of interface %d", read.Value, read.Interface-1)
		}
		return "func " + strconv.Itoa(read.Value)
	case ReadCapture:
		return fmt.Sprintf("(capture in function %d of %s)", read.Value-1, of())
	case ReadStored:
		return "stored " + name
	case ReadVariadic:
		return "element of param " + strconv.Itoa(read.Value)
	case ReadOutside:
		switch {
		case read.Value == 1:
			return "inert " + name
		case len(read.Of) > 0:
			return "(outside " + name + " passing " + of() + ")"
		}
		return "outside " + name
	case ReadArgument:
		if len(read.Of) > 0 {
			return fmt.Sprintf("(argument %d %s)", read.Value, of())
		}
		return fmt.Sprintf("(argument %d %s)", read.Value, name)
	case ReadInert:
		return "inert"
	case ReadUnread:
		if name != "" {
			return "(unread " + name + ")"
		}
	}
	return "unread"
}
