package program

import (
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/lint/internal/report"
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
