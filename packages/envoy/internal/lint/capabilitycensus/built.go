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
// package-level variables a function of the module assigns, and each call that hands a function
// text, by the function called.
type builtCode struct {
	funcs    map[string]*program.TextFunc
	decls    map[string]*program.TextDeclaration
	assigned map[string]bool
	taken    map[string]bool
	callers  map[string][]textCall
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
	code := &builtCode{funcs: map[string]*program.TextFunc{}, decls: map[string]*program.TextDeclaration{}, assigned: map[string]bool{},
		taken: map[string]bool{}, callers: map[string][]textCall{}}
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
		for _, name := range pkg.Taken {
			code.taken[name] = true
		}
	}
	return code
}

// textName is n's name as program.TextName gives it; "" for a function literal.
func textName(n *node) string {
	switch {
	case n.object != nil:
		return program.TextName(n.object)
	case n.fn != nil && n.lit == nil && n.fn.Function.Declaring == 0:
		name := n.fn.Package.Path + "."
		if receiver := strings.TrimPrefix(n.fn.Function.Receiver, "*"); receiver != "" {
			name += receiver + "."
		}
		return name + n.fn.Function.Name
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
// <code>" of in, of each function and package-level declaration the text's value is followed
// into, of each function a followed function's string result takes, and of each caller that
// hands a followed parameter its value; and each leaf of the text no hash holds, which makes the
// statement unpinnable. A parameter of a function no call of the module names feeds no value,
// since the closure is read again on each run and a test's call serves nothing; one of a function
// the module takes as a value (Package.Taken) is unpinnable. A package-level variable is admitted
// only while no function of the module assigns it.
func (code *builtCode) closure(in *program.TextFunc, text program.Text) (string, []string) {
	lines := map[string]bool{"func " + in.Name + " " + in.Code: true}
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
		case program.TextPure, program.TextAll:
			for _, each := range text.Of {
				visit(at, each)
			}
		case program.TextOther:
			others = append(others, text.Name+" in "+at.fn.Name)
		}
	}
	visit(&frame{fn: in}, text)
	sum := sha256.Sum256([]byte(strings.Join(slices.Sorted(maps.Keys(lines)), "\n")))
	slices.Sort(others)
	return hex.EncodeToString(sum[:8]), slices.Compact(others)
}

// builtPinned reports whether a built-statement stop of n holds v, a read of one row whose
// statement n's QueryRow builds at run time ("built <index>"): the stop pins the hash of the code
// that builds it, and no leaf of its text is one no hash holds.
func (r *reader) builtPinned(n *node, v value) bool {
	index, built := strings.CutPrefix(v.name, "built ")
	if !built || len(r.built[n.name]) == 0 {
		return false
	}
	at, err := strconv.Atoi(index)
	if err != nil {
		return false
	}
	if r.code == nil {
		r.code = newBuiltCode(r.prog)
	}
	hashes, others := r.code.statements(n)
	if at >= len(hashes) || len(others[at]) > 0 {
		return false
	}
	_, ok := r.built[n.name][hashes[at]]
	return ok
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
