package transform

import (
	"cmp"
	"fmt"
	"slices"
	"strings"

	"github.com/sjawhar/legion/tools/moves/internal/refuse"
)

// Specifier is one relative TypeScript or JavaScript module specifier found by ScanSpecifiers.
type Specifier struct {
	Start int           // byte offset of the literal token, opening quote included, in src
	End   int           // byte offset just past the closing quote in src
	Quote byte          // '\'', '"', or '`'
	Value string        // decoded string value of the literal
	Text  string        // raw source bytes of the literal token, quotes included
	Form  SpecifierForm // the construct that holds the literal
}

// SpecifierForm is the construct that holds a specifier, named as specifier-corpus writes it.
type SpecifierForm string

// The forms of a specifier.
const (
	FormImport       SpecifierForm = "import"        // import … from "s", import "s"
	FormExport       SpecifierForm = "export"        // export … from "s"
	FormImportCall   SpecifierForm = "import-call"   // import("s")
	FormImportType   SpecifierForm = "import-type"   // import("s") in a type
	FormImportEquals SpecifierForm = "import-equals" // import n = require("s")
	FormRequire      SpecifierForm = "require"       // require("s")
	FormNewURL       SpecifierForm = "new-url"       // new URL("s", import.meta.url)
	FormMockModule   SpecifierForm = "mock-module"   // mock.module("s", …)
)

// ScanSpecifiers scans a TypeScript or JavaScript source file and returns every relative module
// specifier of the forms above in source order. path selects the dialect by its suffix (.tsx,
// .jsx, .js, .mjs, and .cjs allow JSX; .ts, .mts, and .cts do not). A file that cannot be read
// to its end (an unterminated comment, string, template literal or template substitution, or an
// unclosed bracket at end of file) is refused with a *refuse.Refusal of kind "unscanned-module".
func ScanSpecifiers(path string, src []byte) ([]Specifier, error) {
	s := newTSScanner(path, src)
	if err := s.scan(); err != nil {
		return nil, err
	}
	// A matcher may record a call's argument before the import types in the call's type
	// arguments (require<typeof import("./a")>("./b")), and two matchers may record one
	// literal: the specifiers go out in source order, each once.
	slices.SortStableFunc(s.specs, func(a, b Specifier) int { return cmp.Compare(a.Start, b.Start) })
	return slices.CompactFunc(s.specs, func(a, b Specifier) bool { return a.Start == b.Start && a.End == b.End }), nil
}

func newTSScanner(path string, src []byte) *tsScanner {
	return &tsScanner{
		tsState: tsState{regexAllowed: true, stmtStart: true},
		path:    path,
		src:     src,
		jsx:     isJSXPath(path),
		js:      isJSPath(path),
	}
}

func isJSXPath(path string) bool {
	return strings.HasSuffix(path, ".tsx") || isJSPath(path)
}

// isJSPath reports whether path is a JavaScript file, in which TypeScript reads no type arguments
// in an expression.
func isJSPath(path string) bool {
	return strings.HasSuffix(path, ".jsx") ||
		strings.HasSuffix(path, ".js") ||
		strings.HasSuffix(path, ".mjs") ||
		strings.HasSuffix(path, ".cjs")
}

func isRelativeSpecifier(v string) bool {
	return v == "." || v == ".." || strings.HasPrefix(v, "./") || strings.HasPrefix(v, "../")
}

type bracketFrame struct {
	open             byte // '(', '[', '{', '$' (for ${)
	pos              int  // byte offset of opening delimiter
	parenHead        bool // for '(': opened after if/for/while/with or 'for await'
	fnParams         bool // for '(': opened the parameters of a function expression
	braceBlock       bool // for '{': opened a block rather than an object literal
	exprBody         bool // for '{': opened the body of a function or class expression
	isJSXExpr        bool // for '{': opened inside JSX
	typeBody         bool // interface / type-literal body
	prevTernaryDepth int  // saved outer ternaryDepth
	prevInType       bool // saved outer inType
	prevTypeAngle    int  // saved outer typeAngleDepth
	prevStmtStart    bool // saved outer stmtStart
	prevClassHead    bool // saved outer classHead
	prevClassExpr    bool // saved outer classExpr
	prevTypeHead     bool // saved outer typeHead
	inParenOfType    bool // '(' inside a type expression
	braceClassBody   bool // '{' opened a class body
}

// tsState is the scanner's position and the state it reads the next token in, which a trial
// scan of JSX saves and restores.
type tsState struct {
	pos            int
	regexAllowed   bool
	stmtStart      bool
	inType         bool
	typeExpr       bool // the type read at its level is that of an as or satisfies expression
	condPending    int  // conditional types of that type whose extends is read and ? is not
	condOpen       int  // conditional types of that type whose ? is read and : is not
	typeAngleDepth int
	classHead      bool
	classExpr      bool // the class whose head is read is a class expression
	nsHead         bool // a namespace's or module's name is read, up to its body's "{"
	decorDepth     int  // 1 + the bracket depth of the decorators read before a class or member, or 0
	decorExpr      bool // those decorators were read where an operand goes
	operandAngle   int  // 1 + the bracket depth of a "<" read where an operand goes, or 0
	memberStar     int  // end of the * that starts a generator member, or 0
	memberWord     int  // end of the name or modifier that starts a member, or of the ? after the name, or 0
	fnHead         bool // a function's head is read, up to its parameters' "("
	fnExpr         bool // that function is an expression
	fnBody         bool // a function expression's parameters are read, and its body's "{" is not
	declEnd        int  // end of the token that ends the import or export declaration read
	attrsAt        int  // 1 + the offset of the "{" of that declaration's import attributes, or 0
	typeHead       bool
	forAwait       bool
	prev           tsToken
	prevPrev       tsToken
	ternaryDepth   int
}

type scannerState struct {
	tsState
	specLen  int
	stackLen int
}

type tsScanner struct {
	tsState
	path       string
	src        []byte
	jsx        bool
	js         bool
	specs      []Specifier
	stack      []bracketFrame
	trialDepth int
	// jsxFailed holds the offset of each "<" whose JSX trial failed, which a restore keeps, so
	// that no "<" starts a second failed trial; jsxTrials counts the trials started.
	jsxFailed map[int]bool
	jsxTrials int
}

func (s *tsScanner) save() scannerState {
	return scannerState{s.tsState, len(s.specs), len(s.stack)}
}

func (s *tsScanner) restore(st scannerState) {
	s.tsState = st.tsState
	s.specs = s.specs[:st.specLen]
	s.stack = s.stack[:st.stackLen]
}

// push opens the bracket frame f, saving in it the outer state its closing bracket restores. A
// class's, an interface's or a type alias's head goes on after a bracket in it, which it does
// not hold the body of.
func (s *tsScanner) push(f bracketFrame) {
	f.prevInType = s.inType
	f.prevTypeAngle = s.typeAngleDepth
	f.prevTernaryDepth = s.ternaryDepth
	f.prevStmtStart = s.stmtStart
	f.prevClassHead = s.classHead
	f.prevClassExpr = s.classExpr
	f.prevTypeHead = s.typeHead
	s.classHead = false
	s.classExpr = false
	s.typeHead = false
	s.stack = append(s.stack, f)
}

// pop closes the innermost bracket frame and restores the outer state it saved; each caller sets
// regexAllowed and stmtStart itself.
func (s *tsScanner) pop() bracketFrame {
	f := s.stack[len(s.stack)-1]
	s.stack = s.stack[:len(s.stack)-1]
	s.inType = f.prevInType
	s.typeAngleDepth = f.prevTypeAngle
	s.ternaryDepth = f.prevTernaryDepth
	s.classHead = f.prevClassHead
	s.classExpr = f.prevClassExpr
	s.typeHead = f.prevTypeHead
	return f
}

// unterminated is the refusal of what, a comment or token starting at start that does not end;
// inside a trial scan of JSX it aborts the trial instead.
func (s *tsScanner) unterminated(start int, what string) error {
	if s.trialDepth > 0 {
		return errJSXAbort
	}
	return s.refuseAt(start, "unterminated "+what)
}

func (s *tsScanner) refuseAt(pos int, what string) error {
	line := lineAt(s.src, pos)
	return &refuse.Refusal{
		Kind:    "unscanned-module",
		Subject: refuse.Path(s.path),
		Reason:  fmt.Sprintf("%s starting at line %d", what, line),
		Next:    fmt.Sprintf("fix the syntax error in %s and run the command again", refuse.Path(s.path)),
	}
}

func lineAt(src []byte, pos int) int {
	if pos > len(src) {
		pos = len(src)
	}
	line := 1
	for i := 0; i < pos; i++ {
		switch src[i] {
		case '\n':
			line++
		case '\r':
			line++
			if i+1 < pos && src[i+1] == '\n' {
				i++
			}
		}
	}
	return line
}

func (s *tsScanner) scan() error {
	if len(s.src) >= 3 && s.src[0] == 0xEF && s.src[1] == 0xBB && s.src[2] == 0xBF {
		s.pos = 3
	}
	if s.pos+1 < len(s.src) && s.src[s.pos] == '#' && s.src[s.pos+1] == '!' {
		s.pos += 2
		for s.pos < len(s.src) && s.src[s.pos] != '\n' && s.src[s.pos] != '\r' {
			s.pos++
		}
	}
	if err := s.scanCode(false); err != nil {
		return err
	}
	if len(s.stack) > 0 {
		top := s.stack[len(s.stack)-1]
		if top.open == '$' {
			return s.refuseAt(top.pos, "unterminated template substitution")
		}
		return s.refuseAt(top.pos, fmt.Sprintf("unclosed %q", top.open))
	}
	return nil
}

func (s *tsScanner) scanCode(stopOnJSXClose bool) error {
	targetDepth := len(s.stack) - 1
	for {
		tok, err := s.nextToken()
		if err != nil {
			return err
		}
		if tok.kind == tokEOF {
			if stopOnJSXClose {
				return errJSXAbort
			}
			return nil
		}

		// Try JSX on '<' in JSX-capable files where an expression can start, which no type is.
		if tok.kind == tokLT && s.jsx && s.regexAllowed && !s.inAnyType() {
			if !s.isTSXGenericArrow(tok.end) {
				if s.tryScanJSX(tok.start) {
					s.prevPrev = s.prev
					s.prev = tsToken{kind: tokIdent, start: tok.start, end: s.pos}
					s.regexAllowed = false
					s.stmtStart = false
					continue
				}
			}
		}

		if tok.kind == tokRBrace && stopOnJSXClose && len(s.stack) == targetDepth+1 && s.stack[targetDepth].isJSXExpr {
			s.stmtStart = s.pop().prevStmtStart
			return nil
		}

		s.checkForms(tok)
		s.advanceState(tok)
	}
}
