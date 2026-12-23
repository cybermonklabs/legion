package capabilitycensus

import (
	"crypto/sha256"
	"encoding/hex"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/lint/internal/program"
)

// builtCode is the program's code that a built-statement stop pins (Census.Built): each declared
// function's text by its program.TextName, each package-level constant or variable by name, the
// package-level variables a function of the module assigns, each call that hands a function
// text, by the function called; how the module's composite literals set each string field and
// the fields it stores into; each package-level map of strings and the maps it writes; each
// exported function the module calls or takes as a value; and the code hash of each declared
// function that keeps no text (program.Package.Hashes), which a stop's code pin reads (Facts.Code).
// It keeps, once read, what the walk of the writes reads of each statement built at run time:
// its code (writesWalk.builder), by its site and the functions its entry pins; the texts it
// builds (builtTexts), and past maxBuiltTexts what it joins (builtJoins), by the text the
// statement sends; and whether each string literal of that code reads as a write, a lock or a
// transaction's begin or end.
type builtCode struct {
	funcs     map[string]*program.TextFunc
	decls     map[string]*program.TextDeclaration
	hashes    map[string]string
	assigned  map[string]bool
	taken     map[string]bool
	callers   map[string][]textCall
	fields    map[string][]program.FieldLiteral
	stored    map[string]bool
	maps      map[string]*program.TextMap
	mapWrites map[string]bool
	called    map[string]bool
	built     map[builtKey]builtText
	rendered  map[*program.Text]rendering
	joins     map[*program.Text][]string
	takes     map[string]bool
}

// textCall is a call that hands a function text: the code that makes it, its line in a closure
// ("func <name> <code>", or "decl <name> <code>" for a package-level declaration's value), the
// function that makes it (a stand-in holding the declaration's name for a declaration's value,
// whose text reads no parameter), and the call.
type textCall struct {
	line   string
	caller *program.TextFunc
	call   program.Text
}

func newBuiltCode(prog *program.Program) *builtCode {
	code := &builtCode{funcs: map[string]*program.TextFunc{}, decls: map[string]*program.TextDeclaration{}, hashes: map[string]string{},
		assigned: map[string]bool{}, taken: map[string]bool{}, callers: map[string][]textCall{}, fields: map[string][]program.FieldLiteral{},
		stored: map[string]bool{}, maps: map[string]*program.TextMap{}, mapWrites: map[string]bool{}, called: map[string]bool{},
		built: map[builtKey]builtText{}, rendered: map[*program.Text]rendering{}, joins: map[*program.Text][]string{}, takes: map[string]bool{}}
	for _, pkg := range prog.Packages {
		for index := range pkg.Texts {
			fn := &pkg.Texts[index]
			code.funcs[fn.Name] = fn
			for _, call := range fn.Calls {
				code.callers[call.Name] = append(code.callers[call.Name], textCall{line: "func " + fn.Name + " " + fn.Code, caller: fn, call: call})
			}
		}
		for index := range pkg.Declarations {
			declared := &pkg.Declarations[index]
			code.decls[declared.Name] = declared
			holder := &program.TextFunc{Name: declared.Name, Code: declared.Code}
			var calls func(text program.Text)
			calls = func(text program.Text) {
				if text.Kind == program.TextCall {
					code.callers[text.Name] = append(code.callers[text.Name], textCall{line: "decl " + declared.Name + " " + declared.Code, caller: holder, call: text})
				}
				for _, each := range text.Of {
					calls(each)
				}
			}
			calls(declared.Value)
		}
		for _, fn := range pkg.Functions {
			for _, variable := range fn.Assigns {
				code.assigned[pkg.Strings[variable]] = true
			}
		}
		for _, each := range pkg.Hashes {
			code.hashes[each.Name] = each.Code
		}
		for _, name := range pkg.Taken {
			code.taken[name] = true
			code.called[name] = true
		}
		for _, literal := range pkg.FieldLiterals {
			code.fields[literal.Field] = append(code.fields[literal.Field], literal)
		}
		for _, field := range pkg.FieldStores {
			code.stored[field] = true
		}
		for index := range pkg.Maps {
			code.maps[pkg.Maps[index].Name] = &pkg.Maps[index]
		}
		for _, name := range pkg.MapWrites {
			code.mapWrites[name] = true
		}
		for _, name := range pkg.CalledExported {
			code.called[name] = true
		}
	}
	return code
}

// textName is n's name as program.TextName gives it, "<path>.F" or "<path>.Recv.M" (a summary's
// Function.Name holds the receiver already); "" for a function literal.
func textName(n *node) string {
	switch {
	case n.object != nil:
		return program.TextName(n.object)
	case n.fn != nil && n.lit == nil && n.fn.Function.Name != "":
		return n.fn.Package.Path + "." + n.fn.Function.Name
	}
	return ""
}

// statements is the hash of the code that builds each statement of n's QueryRows that is no
// constant (program.TextFunc.Built), in the body's order, with the leaves of its text that no
// hash holds (closure).
func (code *builtCode) statements(n *node) (hashes []string, others [][]string) {
	fn := code.funcs[textName(n)]
	if fn == nil {
		return nil, nil
	}
	for _, text := range fn.Built {
		hash, unread := code.closure(fn, text)
		hashes, others = append(hashes, hash), append(others, unread)
	}
	return hashes, others
}

// closure is the hash of the code that builds text, a statement of in's: the first 16
// hexadecimal digits of the SHA-256 of the sorted lines "func <name> <code>" and "decl <name>
// <code>" of in and of what follow reaches from text; and each leaf of the text no hash holds,
// which makes the statement unpinnable.
func (code *builtCode) closure(in *program.TextFunc, text program.Text) (string, []string) {
	lines := map[string]bool{"func " + in.Name + " " + in.Code: true}
	others := code.follow(in, text, lines)
	return linesHash(lines), others
}

// functionCode is the hash a stop's code pin reads the declared function name by, its
// program.TextName: its code and the code that builds each statement its QueryRows build at run
// time (funcCode), its code alone where the program keeps no text of it; "" where the program
// holds no such function.
func (code *builtCode) functionCode(name string) string {
	if fn := code.funcs[name]; fn != nil {
		return code.funcCode(fn)
	}
	if hash, ok := code.hashes[name]; ok {
		return code.funcCode(&program.TextFunc{Name: name, Code: hash})
	}
	return ""
}

// funcCode is the hash of fn's code and of the code that builds each statement its QueryRows
// build at run time, as closure hashes it, whatever leaves their text takes.
func (code *builtCode) funcCode(fn *program.TextFunc) string {
	lines := map[string]bool{"func " + fn.Name + " " + fn.Code: true}
	for _, text := range fn.Built {
		code.follow(fn, text, lines)
	}
	return linesHash(lines)
}

// pinned is the hash a stop's code pin (Facts.Code) reads name by, the census's name of a
// function or a package-level declaration: a function's as functionCode hashes it, and a
// declaration's code and the code its value's text is built from, as closure hashes a statement's.
// found is false unless exactly one function or declaration of the program goes by name.
func (code *builtCode) pinned(name string) (hash string, found bool) {
	var hashes []string
	for full := range code.funcs {
		if shortName(full) == name {
			hashes = append(hashes, code.functionCode(full))
		}
	}
	for full := range code.hashes {
		if shortName(full) == name {
			hashes = append(hashes, code.functionCode(full))
		}
	}
	for full, declared := range code.decls {
		if shortName(full) == name {
			lines := map[string]bool{"decl " + declared.Name + " " + declared.Code: true}
			code.follow(&program.TextFunc{Name: declared.Name, Code: declared.Code}, declared.Value, lines)
			hashes = append(hashes, linesHash(lines))
		}
	}
	if len(hashes) != 1 {
		return "", false
	}
	return hashes[0], true
}

// linesHash is the first 16 hexadecimal digits of the SHA-256 of lines, sorted.
func linesHash(lines map[string]bool) string {
	sum := sha256.Sum256([]byte(strings.Join(slices.Sorted(maps.Keys(lines)), "\n")))
	return hex.EncodeToString(sum[:8])
}

// follow adds to lines the line of each function and package-level declaration text's value, a
// statement of in's, is followed into, of each function a followed function's string result
// takes, and of each caller that hands a followed parameter its value; and answers each leaf of
// the text no hash holds. A parameter of a function no call of the module names feeds no value,
// since the closure is read again on each run and a test's call serves nothing; one of a function
// the module takes as a value (Package.Taken) is unpinnable. A package-level variable is admitted
// only while no function of the module assigns it, a string field and an element of a
// package-level map as field and element say.
func (code *builtCode) follow(in *program.TextFunc, text program.Text, lines map[string]bool) []string {
	var others []string
	seen := map[string]bool{}
	// frame is the function a text is read in and, for a builder the follow entered through a
	// call, that call's arguments, read in the caller's frame; the stopped function's frame has
	// none, so its parameters go to every call site of it.
	type frame struct {
		fn     *program.TextFunc
		args   []program.Text
		caller *frame
		depth  int
	}
	var visit func(at *frame, text program.Text)
	visit = func(at *frame, text program.Text) {
		switch text.Kind {
		case program.TextDecl:
			declared := code.decls[text.Name]
			if declared == nil {
				others = append(others, "the declaration "+text.Name+", which the census holds no summary of")
				return
			}
			lines["decl "+declared.Name+" "+declared.Code] = true
			if seen["decl "+declared.Name] {
				return
			}
			seen["decl "+declared.Name] = true
			if declared.Var && code.assigned[declared.Name] {
				others = append(others, "the package-level variable "+declared.Name+", which a function of the module assigns")
			}
			visit(&frame{fn: &program.TextFunc{Name: declared.Name}}, declared.Value)
		case program.TextCall:
			callee := code.funcs[text.Name]
			if callee == nil {
				others = append(others, "a call of "+text.Name+", whose result the census holds no text of")
				return
			}
			lines["func "+callee.Name+" "+callee.Code] = true
			if at.depth > 32 {
				others = append(others, "a call of "+callee.Name+" nested deeper than the census follows")
				return
			}
			entered := &frame{fn: callee, args: text.Of, caller: at, depth: at.depth + 1}
			for _, returned := range callee.Returns {
				visit(entered, returned)
			}
		case program.TextParam:
			if at.caller != nil {
				if text.Value >= len(at.args) {
					others = append(others, "parameter "+strconv.Itoa(text.Value)+" of "+at.fn.Name+", which a call spreads")
					return
				}
				visit(at.caller, at.args[text.Value])
				return
			}
			key := "param " + at.fn.Name + " " + strconv.Itoa(text.Value)
			if seen[key] {
				return
			}
			seen[key] = true
			if code.taken[at.fn.Name] {
				others = append(others, "parameter "+strconv.Itoa(text.Value)+" of "+at.fn.Name+", a function the module takes as a value, whose calls no hash holds")
			}
			for _, each := range code.callers[at.fn.Name] {
				lines[each.line] = true
				if text.Value >= len(each.call.Of) {
					others = append(others, "parameter "+strconv.Itoa(text.Value)+" of "+at.fn.Name+", which a call of "+each.caller.Name+" spreads")
					continue
				}
				visit(&frame{fn: each.caller}, each.call.Of[text.Value])
			}
		case program.TextPure, program.TextAll, program.TextJoin:
			for _, each := range text.Of {
				visit(at, each)
			}
		case program.TextOther:
			others = append(others, text.Name+" in "+at.fn.Name)
		case program.TextField:
			if other := code.field(text.Name, lines); other != "" {
				others = append(others, other+" in "+at.fn.Name)
			}
		case program.TextElem:
			if other := code.element(text.Name, lines); other != "" {
				others = append(others, other+" in "+at.fn.Name)
			}
		}
	}
	visit(&frame{fn: in}, text)
	slices.Sort(others)
	return slices.Compact(others)
}

// field adds to lines the values the module's composite literals set name, a string field, to,
// where no function stores into it and each sets it to a constant; and answers why it cannot
// otherwise.
func (code *builtCode) field(name string, lines map[string]bool) string {
	if code.stored[name] {
		return "the field " + name + ", which a function of the module stores into"
	}
	var values []string
	for _, literal := range code.fields[name] {
		if !literal.Constant {
			return "the field " + name + ", which a composite literal of the module sets to a value built at run time"
		}
		values = append(values, strconv.Quote(literal.Text))
	}
	slices.Sort(values)
	lines["field "+name+" "+strings.Join(slices.Compact(values), ",")] = true
	return ""
}

// element adds to lines the declaration of name, a package-level map of strings, where its
// literal holds only constants and no function writes it or hands it on; and answers why it
// cannot otherwise.
func (code *builtCode) element(name string, lines map[string]bool) string {
	declared := code.maps[name]
	switch {
	case declared == nil:
		return "an element of the map " + name + ", whose declaration the census holds no summary of"
	case !declared.Constant:
		return "an element of the map " + name + ", whose literal holds a value built at run time"
	case code.mapWrites[name]:
		return "an element of the map " + name + ", which a function of the module writes or hands on"
	}
	lines["map "+name+" "+declared.Code] = true
	return ""
}

// builtHash is the hash of the code that builds the statement of v, a read of one row whose
// statement n's QueryRow builds at run time ("built <index>"), where a built-statement or a
// same-read stop of n can pin it: no leaf of its text is one no hash holds. ok is false for any
// other read, and where n has no such stop.
func (r *reader) builtHash(n *node, v value) (hash string, ok bool) {
	index, built := strings.CutPrefix(v.name, "built ")
	if !built || len(r.built[n.name]) == 0 && len(r.sameRead[n.name]) == 0 {
		return "", false
	}
	at, err := strconv.Atoi(index)
	if err != nil {
		return "", false
	}
	if r.code == nil {
		r.code = newBuiltCode(r.prog)
	}
	hashes, others := r.code.statements(n)
	if at >= len(hashes) || len(others[at]) > 0 {
		return "", false
	}
	return hashes[at], true
}

// staleBuilt is the fault of each built-statement stop that holds none of its function's
// statements built at run time, at the function: where a statement's text takes a leaf no hash
// holds, the stop cannot pin it; where the code that builds it hashes otherwise, it was edited
// after its pin and must be read again.
func (c *checker) staleBuilt(built map[string]map[string]string) []finding {
	if len(built) == 0 {
		return nil
	}
	code := newBuiltCode(c.prog)
	var faults []finding
	for _, name := range slices.Sorted(maps.Keys(built)) {
		var hashes []string
		var unpinnable []string
		for _, n := range c.named[name] {
			pinned, others := code.statements(n)
			for index, hash := range pinned {
				if len(others[index]) > 0 {
					unpinnable = append(unpinnable, others[index]...)
					continue
				}
				hashes = append(hashes, hash)
			}
		}
		fault := func(message string) {
			if named := c.named[name]; len(named) > 0 {
				faults = append(faults, c.findingAt(named[0], checkStop, message))
				return
			}
			faults = append(faults, c.staleAt(name, checkStop, message))
		}
		for _, hash := range slices.Sorted(maps.Keys(built[name])) {
			switch {
			case slices.Contains(hashes, hash):
			case len(unpinnable) > 0:
				fault("its built-statement stop " + hash + " cannot pin a statement it builds at run time, whose text takes " + strings.Join(unpinnable, "; ") +
					", which no hash of code holds: build the text from constants, package-level declarations and functions of the module alone, or answer the read from the judge")
			default:
				now := "none"
				if len(hashes) > 0 {
					now = strings.Join(hashes, ", ")
				}
				fault("its built-statement stop pins the code that builds its statement as " + hash + ", and that code now hashes to " + now +
					": read again each function and declaration the statement's text is built from, and pin its hash (capabilitycensus.Stops) where the stop's reason holds for it, or take the stop off")
			}
		}
	}
	return faults
}

// staleSiteCode is the fault of each site stop that pins the code that builds its function's
// statements (SiteStop.Code) where that code now hashes otherwise (codesOf), at the function: its
// reason leans on how the function builds them, so an edit of that code fails the stop until it
// is read again. A site stop keyed by a function literal pins the literal's own code, and one that
// pins none is a fault too.
func (c *checker) staleSiteCode(sites map[string]map[string]SiteStop) []finding {
	var faults []finding
	for _, name := range slices.Sorted(maps.Keys(sites)) {
		_, literal := literalIn(name)
		for _, key := range slices.Sorted(maps.Keys(sites[name])) {
			stop := sites[name][key]
			if stop.Code == "" && !literal || len(c.named[name]) == 0 {
				continue
			}
			now := c.codesOf(name)
			if stop.Code != "" && slices.Contains(now, stop.Code) {
				continue
			}
			named := key
			if key == "" {
				named = unreadable.String()
			}
			message := "its site stop of " + named + " pins the code that builds its statements as " + stop.Code + ", and that code now hashes to " + orNone(now) +
				": read again the function and each function and declaration its statements' text is built from, and pin its hash (capabilitycensus.Stops) " +
				"where the stop's reason holds for it, or take the stop off"
			if literal {
				message = "its site stop of " + named + literalPinFault(stop.Code, now, "SiteStop.Code")
			}
			faults = append(faults, c.findingAt(c.named[name][0], checkStop, message))
		}
	}
	return faults
}

// codesOf is the hash of the code of each function the census names name, once each, as a site
// stop (SiteStop.Code) and an UnreadWrites pin hold it: a literal's own code (literalCode), and a
// declared function's as a stop's code pin reads it (builtCode.functionCode).
func (c *checker) codesOf(name string) []string {
	var hashes []string
	for _, n := range c.named[name] {
		hash := c.literalCode(n)
		if hash == "" {
			if c.code == nil {
				c.code = newBuiltCode(c.prog)
			}
			hash = c.code.functionCode(textName(n))
		}
		if hash != "" && !slices.Contains(hashes, hash) {
			hashes = append(hashes, hash)
		}
	}
	return hashes
}

// literalStops is the fault of each same-read stop keyed by a function literal whose code pin
// (SameReadStop.Code) the literal at that place does not hash to, of each that pins code and is
// keyed by a declared function, of each walk, route, one-row and built-statement stop keyed by a
// literal, which has no pin of the literal's code, and of each literal an entry of Census.Callbacks
// runs whose code pin (Callback.Code) it does not hash to, or each pin of a literal the entry does
// not run: a literal's name is its place in its function (literalName), so where an edit moves
// another literal to that place, an unpinned entry would hand that literal its reason.
func (c *checker) literalStops(table Census) []finding {
	var faults []finding
	fault := func(name, message string) {
		if named := c.named[name]; len(named) > 0 {
			faults = append(faults, c.findingAt(named[0], checkStop, message))
			return
		}
		faults = append(faults, c.staleAt(name, checkStop, message))
	}
	unpinned := func(names []string, stop string) {
		for _, name := range names {
			if _, literal := literalIn(name); literal {
				fault(name, "its "+stop+" names a function literal by its place, and no pin of that stop holds the literal's code: a literal an edit moves "+
					"to that place would take the stop's reason, so stop the function that declares it, or answer the refusal from the judge")
			}
		}
	}
	unpinned(slices.Sorted(maps.Keys(table.Walk)), "walk stop")
	for _, route := range slices.Sorted(maps.Keys(table.Routes)) {
		unpinned(slices.Sorted(maps.Keys(table.Routes[route])), "route stop on "+route)
	}
	unpinned(slices.Sorted(maps.Keys(table.OneRow)), "one-row stop")
	unpinned(slices.Sorted(maps.Keys(table.Built)), "built-statement stop")
	for _, name := range slices.Sorted(maps.Keys(table.SameRead)) {
		_, literal := literalIn(name)
		now := c.literalCodes(name)
		for _, hash := range slices.Sorted(maps.Keys(table.SameRead[name])) {
			pin := table.SameRead[name][hash].Code
			switch {
			case !literal && pin != "":
				fault(name, "its same-read stop of the statement "+hash+" pins the code "+pin+", which only a stop keyed by a function literal pins: take the pin off")
			case literal && len(c.named[name]) > 0 && (pin == "" || !slices.Contains(now, pin)):
				fault(name, "its same-read stop of the statement "+hash+literalPinFault(pin, now, "SameReadStop.Code"))
			}
		}
	}
	for _, outside := range slices.Sorted(maps.Keys(table.Callbacks)) {
		entry := table.Callbacks[outside]
		for _, name := range entry.Runs {
			if _, literal := literalIn(name); !literal || len(c.named[name]) == 0 {
				continue
			}
			if now, pin := c.literalCodes(name), entry.Code[name]; pin == "" || !slices.Contains(now, pin) {
				faults = append(faults, c.findingAt(c.named[name][0], checkUnread, "the entry of Census.Callbacks of "+outside+literalPinFault(pin, now, "Callback.Code")))
			}
		}
		for _, name := range slices.Sorted(maps.Keys(entry.Code)) {
			if !slices.Contains(entry.Runs, name) {
				faults = append(faults, c.staleAt(outside, checkUnread, "Census.Callbacks pins the code of "+name+", which its entry does not run: take the pin off"))
			}
		}
	}
	return faults
}

// literalPinFault ends the fault of an entry that names a function literal whose code pin, pin (""
// for none), the literal at its place, which hashes to now, does not match; field is where the pin
// is written.
func literalPinFault(pin string, now []string, field string) string {
	if len(now) == 0 {
		return " names a function literal by its place, and the census holds no code of it to pin: name the function that declares it, or " +
			"answer the refusal from the judge"
	}
	pinned := " pins no code of it"
	if pin != "" {
		pinned = " pins its code as " + pin
	}
	return " names a function literal by its place and" + pinned + ", and the literal there now hashes to " + strings.Join(now, ", ") + ": a literal an " +
		"edit moves to that place would take the entry's reason, so read the literal there again and pin its hash (" + field + ", capabilitycensus.Stops) " +
		"where the entry's reason holds for it, or take the entry off"
}

// literalCodes is the hash of the code of each function literal the census names name.
func (c *checker) literalCodes(name string) []string {
	var hashes []string
	for _, n := range c.named[name] {
		if hash := c.literalCode(n); hash != "" {
			hashes = append(hashes, hash)
		}
	}
	return hashes
}

// literalCode is the hash of n's code where n is a function literal (program.LiteralCode), which an
// entry keyed by the literal pins: a literal of package api's from its syntax, any other's from its
// summary (program.Function.Code); "" for a declared function.
func (c *checker) literalCode(n *node) string {
	switch {
	case n.lit != nil:
		return program.LiteralCode(c.pass.Fset, n.lit)
	case n.fn != nil && n.fn.Function.Name == "":
		return n.fn.Function.Code
	}
	return ""
}
