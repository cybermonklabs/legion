// Command spancensus prints, at one commit of cybermonklabs/legion, the census
// of fixed spans in the bus's test files.
//
//	go run . -repo <path> -commit <sha>            the census
//	go run . -repo <path> -commit <sha> -wrappers  the span-taking helpers (P6)
//	go run . -repo <path> -commit <sha> -defaults  the default-bearing APIs (D1-D5)
//
// It reads the commit through git ls-tree and one git cat-file --batch
// process, and changes nothing in the repository. Each mode exits 2 when
// packages/envoy/go.mod at the commit requires a nats.go other than
// v1.56.1-0.20261214110948-3817e088bf1f, whose lines P23 and the defaults
// D1 through D4 name, and, before it prints anything, when a .go file of a
// scope directory, test or not, does not parse: each such file's error goes
// to stderr.
//
// THE RULE, as this program applies it:
//
// Scope. Every _test.go file under packages/envoy/internal/bus/, at any depth.
// A package is its directory. Its declarations are read from every .go file
// in that directory, test or not, without filtering by build constraints.
//
// Census columns, separated by tabs:
//
//	file line kind ids flag function place owner text
//
// text is the source line with leading and trailing whitespace removed and
// each tab replaced by a space. The id is the tuple (file, function, text,
// place), using the source text before any [span: ...] annotation. function
// is the enclosing declaration's Name, or Recv.Name for a method, with pointer
// and type arguments removed from Recv. Function literals belong to their
// enclosing declaration. Outside a function declaration it is <package>.
// place is the line's 1-based ordinal among all equal cleaned source lines
// of that function in that file, not just matched lines. A pattern and a
// helper call on the same source line share its id. Several helper calls on
// one source line also share its id and remain separate census records, and
// so do a line's default and form records.
// Records sort by file, line, kind (pattern, call, default, form), then
// column. The "# counts" footer gives totals by kind, pattern id and call
// flag, plus the number of helpers, then the totals of default and form
// records, by D and F id, the number of setters, and the defaults by state.
//
// Pattern lines (kind pattern, flag "-"). Each scope line matching one or
// more of these Go RE2 expressions, or the syntax rules P9 and P23:
//
//	P1   time\.Now\(\)\.(Before|After)\(
//	P1s  ^[[:space:]]*for[^{]*time\.(Since|Until)\(
//	P1i  ^[[:space:]]*(\}[[:space:]]*else[[:space:]]+)?if[^{]*time\.Since\([^)]*\)[[:space:]]*[<>]
//	P2   =[[:space:]]*time\.(After|NewTimer)\(
//	P3   testwait\.Eventually\(
//	P4   storetest\.AwaitQuiet\(
//	P1d  \.(Before|After)\([[:alnum:]_.]*([dD]eadline|[gG]iveUp)\)
//	P1e  :=[[:space:]]*time\.Since\([^)]*\);
//	P1q  (&&|\|\||return)[^;{]*time\.Since\([^)]*\)[[:space:]]*[<>]
//	P5   testwait\.(Holds|HoldsOnChange|WithinPolling)\(
//	P7   testwait\.(Quiet|Within|Span)\(
//	P8   context\.WithTimeout\(
//	P9   an elapsed-time check, read from the syntax tree (below)
//	P10  roomWait\(
//	P11  \.Set(Read|Write)?Deadline\(
//	P12  \.HoldRoomPersistence\(
//	P13  time\.Now\(\)\.Add\(
//	P14  time\.AfterFunc\(
//	P15  time\.Sleep\(
//	P16  testwait\.Pause\(
//	P17  testwait\.Bounded\(
//	P18  context\.WithDeadline\(
//	P19  NextMsg\(
//	P20  ReadyForConnections\(
//	P21  FlushTimeout\(
//	P22  MaxWait\(
//	P23  a nats.go request with a timeout argument (below)
//	OLD  case[[:space:]]*<-[[:space:]]*time\.After\(
//
// ids lists matches in that order. owner is "INFRA-8086 rows 1127 and 1128"
// for every OLD line, and "-" otherwise. Expressions match text, including
// comments and strings, and do not require a word boundary.
//
// P9. In a function of a scope file, E contains calls x.Sub(...) (any
// receiver), time.Since(...) and time.Until(...), and calls of directory
// functions or methods whose returned expressions contain a member of E.
// The returning declarations are read from all .go files of the directory.
// Their set grows until no declaration is added. A named result returned
// bare counts when it is assigned from E. A function literal's returns do
// not count as returns of its enclosing declaration. Calls are resolved
// within the calling file's package clause. For methods the receiver's
// shown type selects the declaration, including embedded directory methods.
// If the type is unknown, any elapsed-returning candidate makes the call E.
// Imported functions and methods are not followed.
//
// E also contains identifiers assigned (:=, =, var) from an expression
// containing one of those calls. An indexed assignment, including nested
// indexes, marks its base identifier, so a slice of elapsed results counts.
// All targets of a single multi-result call count, not just its elapsed
// result. Assignments from another E identifier alone are not followed.
// An identifier means its go/parser object, or its name when unresolved.
// A selector's selected name is not an identifier here. time.Since and
// time.Until require time not to be a local name. x.Sub and x.Add below
// require only the selector name, not the receiver's type.
//
// P9 marks a line containing (i) <, >, <= or >= with an operand containing E,
// or (ii) a method Before or After with an argument containing an x.Add(...)
// call or an identifier assigned from an expression containing x.Add(...).
// For (ii), a selector on an imported package name does not count.
// The marked line holds the comparison operator or the method's name.
// Each top-level declaration, and each outer function literal in a
// package-level declaration, is scanned with the function literals inside it.
//
// P9 also follows struct fields by their declaration. F contains every field
// declaration set by x.F = v or a keyed composite literal T{F: v} from a value
// containing E in a scope function. Comparison (i) also counts an operand
// containing a selector x.F whose declaration is in F. A selector's
// declaration is the field of that name in the struct of x's shown type, read
// as a call's receiver below, or in a directory struct it embeds; where x's
// type is not shown, it is the one field of that name among the directory's
// named struct types, and none where several declare it. A literal's key is
// the field of the literal's struct type, the type an array, slice or map
// literal elides for it included. A struct type is a directory type declared
// as one, a local type declared as one, or a struct type written out. A
// selector on an imported package names no field. Field assignment takes the
// corresponding right-hand expression, or the only expression.
//
// P23. At the nats.go version pinned by packages/envoy/go.mod,
// v1.56.1-0.20261214110948-3817e088bf1f, these exported request methods take
// a time.Duration timeout:
//
//	(*Conn).Request(subj string, data []byte, timeout time.Duration)
//	(*Conn).RequestMsg(msg *Msg, timeout time.Duration)
//	(*EncodedConn).Request(subject string, v any, vPtr any, timeout time.Duration)
//
// A call counts when its receiver's shown type is the corresponding type
// imported from github.com/nats-io/nats.go and its argument count matches.
// Import aliases, directory type aliases and embedded connections count.
// A directory method overriding the name does not count. Direct method
// expressions count with their extra receiver argument. Callee parentheses
// and type arguments are removed. The line is the selector's method name.
// RequestWithContext, RequestMsgWithContext and PublishRequest do not count:
// their signatures take no time.Duration timeout. No argument value has to
// be a literal. A receiver whose type is not shown is not recognized.
//
// Helpers (P6). A function or method declaration in scope with at least one
// parameter written time.Duration, not ...time.Duration, whose body holds
// any P1 through P23 line (including P1's variants and P7, P8 and P9).
// OLD alone does not qualify. This rule is structural and overinclusive:
// it does not prove that a duration parameter reaches the matched operation.
// Every time.Duration parameter is a span parameter. A helper's name is
// Name or Recv.Name. -wrappers prints one line per helper: its directory
// under packages/envoy/, name, file:line of func, and span parameter names,
// followed by "# counts wrappers=N".
//
// Call sites (kind call). Calls in scope files of the helper's directory.
// Parentheses and type arguments are removed from the callee. A bare
// identifier names functions of that name in the file's package clause,
// unless go/parser resolves it to something other than a function.
// A selector X.Name names directory methods of that name, unless X is an
// unresolved identifier that is not a package-level variable.
// With one candidate, it is used. With several methods, X's shown type
// chooses its method, including a promoted method from a directory type.
// A shown type with no candidate produces no call record.
// Unknown types, or multiple bare candidates, produce a record whose ids
// lists helper candidates and whose flag is ambiguous:<all candidates>.
//
// The shown type of an identifier comes from its parameter, receiver,
// result or var declaration, or the value in its var or := declaration.
// Multi-result declarations use the corresponding result type. A range
// variable uses the ranged slice, array, map or channel's key/element type.
// A field uses its directory struct's declared type, with embedded structs,
// or, when its receiver's type is unknown, all same-named fields agreeing
// on one type. An index uses its collection's element type. A call uses T
// for new(T), make(T, ...) or conversion to a directory type T, otherwise
// its uniquely resolved directory declaration's result type. T{...} and
// &T{...} have type T. Pointers, parentheses and type arguments are removed.
// An imported pkg.T names no directory receiver.
//
// ids is the helper name. line is where the call starts. Span arguments
// occupy the helper's time.Duration parameter positions. Missing ones are
// skipped. For a multiline call, text ends in " [span: A]", where A joins
// span arguments' whitespace-collapsed source text with "; ".
//
// Own span flags, first applicable:
//
//	own:a:V    A span argument contains time.Now, time.Since or time.Until,
//	           or an identifier the enclosing top-level function assigns
//	           from one, including assignments inside function literals.
//	           =, :=, op= and var assignments count. V is the first clock
//	           call's time.Name or the identifier, in argument/source order.
//	deadline:S A span argument contains t.Deadline, testwait.Remaining,
//	           testwait.Context or testwait.Margin. t may also be a selector's
//	           last name. S is the first such selector in argument/source order.
//	-          Neither applies.
//
// There is no own:b. An elapsed check that P9 sees is its own census line.
// Known non-matches: aliases or multiline spellings of regex forms, generic
// calls not spelling the listed text, indirect calls and method values,
// cross-package elapsed results, elapsed values passed through maps,
// channels, unkeyed literals, op=, chains of local copies or fields copied
// into locals, and fields of a receiver whose type is not shown where several
// directory structs declare the name. Indexed assignments are followed by
// base name, so unrelated indexes and other results of a multi-result call
// can give false matches.
// P9 is not a type check. P23 cannot see an opaque imported factory's
// connection result or a request dispatched through an interface. Pacing
// tickers and span-bearing APIs not in the pattern set or the default table
// are not listed.
//
// Defaults (kind default). One record for each call, in a scope file, of an
// API that arms a span of its own where its caller sets none:
//
//	D1  (*nats.Conn).JetStream  wait            defaultRequestWait 5 s, js.go:303
//	D2  (*nats.Conn).Flush      timeout         10 s, nats.go:6412
//	D3  jetstream.New, jetstream.NewWithAPIPrefix, jetstream.NewWithDomain
//	                            DefaultTimeout  defaultAPITimeout 5 s,
//	                                            jetstream/jetstream.go:461
//	D4  nats.Connect            Timeout         DefaultTimeout 2 s, nats.go:59
//	D5  bus.Connect, bus.ConnectOwningStream, bus.ConnectSessionConsumers,
//	    bus.ConnectRoleLane
//	                            requestWait, startGuard, bucketReadTimeout,
//	                            closeSettleBound, connectTimeout
//	D5  bus.Dial                connectTimeout
//	D6  each bus function that arms publishBound
//	D7  each bus function that arms sessionPullFlushBound
//
// The nats.go lines are the pinned version's. The defaults of a D5 span are
// read at the commit from the non-test files of packages/envoy/internal/bus,
// each a constant that is a named duration (as F2 reads one): connectTimeout
// is the constant of that name, which no option sets; any other span's are
// the constants that a function reading the client's field of the span's
// name returns, passes to cmp.Or beside that field, or assigns. The census
// and -defaults exit 2 when a D5, D6 or D7 span has none.
//
// A D6 or D7 function is one of the bus's non-test files whose body names the
// constant, or, until none is added, calls such a function: by its bare name,
// or as a method of that name on the type its receiver resolves to. Its
// default is the constant, read as connectTimeout's is.
//
// A function counts when its callee is a selector on its package's import,
// alias included, or, in a file of that package, its bare name. A method
// counts when its receiver's shown type is nats.go's Conn, as P23 reads it,
// and Flush only with no argument. A receiver whose type is not shown counts
// when no directory method has the name and, for JetStream, every argument
// is a call or the spread one. A D6 or D7 method counts when its receiver's
// shown type is the method's, or, with no type shown, when it is the one
// method of that name that takes as many arguments as the call passes, of
// the D6 and D7 methods, the scope directories and the bus. ids is the D id.
// The line is that of the name the call spells.
//
// A call's options are its arguments after the API's fixed parameters. The
// flag joins with ";", for each span of the API in the order above,
// name=set:S when an option is a call of a setter S of the span, S as the
// source spells the callee, else name=unseen:U when the content of an option
// U cannot be seen, else name=left; a span with no setter, D2's timeout,
// D5's connectTimeout, D6's and D7's, is always left. A span's setters are nats.MaxWait,
// nats.Context and testnats.MaxWait for D1, jetstream.WithDefaultTimeout and
// testnats.RequestTimeout for D3, nats.Timeout for D4, bus.WithRequestWait
// for requestWait, bus.WithStartHangGuard for startGuard,
// bus.WithBucketReadTimeout for bucketReadTimeout, bus.WithCloseSettleBound
// for closeSettleBound, bus.WithClock for startGuard and bucketReadTimeout,
// which it sets only where the test holds the clock it gives, and each
// function of a scope directory whose one result is the API's option type
// (nats.JSOpt, jetstream.JetStreamOpt, nats.Option, bus.ConnectOption), or a
// slice of it, and that returns an expression holding a call of a setter,
// until no function is added. Options are read through append, slicing,
// composite literals, parentheses and the arguments that a call of a
// function of a scope directory that is no setter passes in its last
// parameter, where that parameter is ...<option type>; any other call is one
// option that sets nothing, or, spread, unseen. A local identifier is read
// through every value its enclosing top-level declaration assigns or
// declares it with. A parameter, a range variable, a package-level name, and
// any other selector or index, are unseen.
//
// -defaults prints, separated by tabs, a line for each API, span and
// default: D id, API, span, the default's name and value as its source
// spells them, file:line, and the span's setters. Then a line for each
// setter: "setter", its name, its file:line ("-" outside the scope
// directories) and its spans as Did.span. Then "# counts defaults=N
// setters=M".
//
// Forms (kind form). Each scope line that carries no pattern or call record
// and that holds, read from the syntax tree:
//
//	F1  a selector time.<Unit>, Nanosecond through Hour, time not a local name
//	F2  a use of a named duration
//
// A named duration is a directory-level constant or variable, or a local of
// the same top-level declaration declared by var, const or :=, that is typed
// time.Duration or valued with a duration expression: F1 or another named
// duration, alone, under +, -, *, / or %, negated, converted to
// time.Duration, or among the arguments of min or max; until no name is
// added. A use is an identifier of one, or a selector of a directory-level
// one on the directory's own package, other than the identifier that
// declares it, a method's name, an import's name and a composite literal's
// key. ids lists F1 and F2 as the line holds them. The flag lists, in source
// order and once each, the selector or name of each match.
//
// Neither kind is a type check: a receiver whose type is not shown may be
// another type's, and a directory-level name is matched by its name alone. A
// struct field, a parameter, an imported package's constant and a duration
// computed from a clock are no named duration.
package main

import (
	"bufio"
	"flag"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"os"
	"os/exec"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

type pattern struct {
	id string
	re *regexp.Regexp
}

func compile(s string) *regexp.Regexp {
	r := regexp.MustCompile(s)
	r.Longest() // POSIX leftmost-longest, as git grep -E reports a match
	return r
}

var patterns = []pattern{
	{"P1", compile(`time\.Now\(\)\.(Before|After)\(`)},
	{"P1s", compile(`^[[:space:]]*for[^{]*time\.(Since|Until)\(`)},
	{"P1i", compile(`^[[:space:]]*(\}[[:space:]]*else[[:space:]]+)?if[^{]*time\.Since\([^)]*\)[[:space:]]*[<>]`)},
	{"P2", compile(`=[[:space:]]*time\.(After|NewTimer)\(`)},
	{"P3", compile(`testwait\.Eventually\(`)},
	{"P4", compile(`storetest\.AwaitQuiet\(`)},
	{"P1d", compile(`\.(Before|After)\([[:alnum:]_.]*([dD]eadline|[gG]iveUp)\)`)},
	{"P1e", compile(`:=[[:space:]]*time\.Since\([^)]*\);`)},
	{"P1q", compile(`(&&|\|\||return)[^;{]*time\.Since\([^)]*\)[[:space:]]*[<>]`)},
	{"P5", compile(`testwait\.(Holds|HoldsOnChange|WithinPolling)\(`)},
	{"P7", compile(`testwait\.(Quiet|Within|Span)\(`)},
	{"P8", compile(`context\.WithTimeout\(`)},
	{"P9", nil},
	{"P10", compile(`roomWait\(`)},
	{"P11", compile(`\.Set(Read|Write)?Deadline\(`)},
	{"P12", compile(`\.HoldRoomPersistence\(`)},
	{"P13", compile(`time\.Now\(\)\.Add\(`)},
	{"P14", compile(`time\.AfterFunc\(`)},
	{"P15", compile(`time\.Sleep\(`)},
	{"P16", compile(`testwait\.Pause\(`)},
	{"P17", compile(`testwait\.Bounded\(`)},
	{"P18", compile(`context\.WithDeadline\(`)},
	{"P19", compile(`NextMsg\(`)},
	{"P20", compile(`ReadyForConnections\(`)},
	{"P21", compile(`FlushTimeout\(`)},
	{"P22", compile(`MaxWait\(`)},
	{"P23", nil},
	{"OLD", compile(`case[[:space:]]*<-[[:space:]]*time\.After\(`)},
}

var scopeDirs = []string{"packages/envoy/internal/bus/"}

const envoyPrefix = "packages/envoy/"

var (
	clockFuncs   = map[string]bool{"Now": true, "Since": true, "Until": true}
	elapsedFuncs = map[string]bool{"Since": true, "Until": true}
	testwaitDl   = map[string]bool{"Remaining": true, "Context": true, "Margin": true}
)

type srcFile struct {
	path      string
	dir       string
	scope     bool
	src       []byte
	lines     []string
	ids       [][]string
	functions []string
	ordinals  []int
	ast       *ast.File
	tf        *token.File
	pkgName   string
}

type funcDecl struct {
	name, recv string
	pkgName    string
	fd         *ast.FuncDecl
	f          *srcFile
	durPos     []int
	durNames   []string
	wrapper    bool
}

func (d *funcDecl) qual() string {
	if d.recv != "" {
		return d.recv + "." + d.name
	}
	return d.name
}

type varRef struct {
	spec    *ast.ValueSpec
	i       int
	f       *srcFile
	isConst bool
}

type pkgIndex struct {
	dir           string
	files         []*srcFile
	funcs         map[string][]*funcDecl
	types         map[string]*ast.TypeSpec
	vars          map[string]varRef
	fields        map[string][]ast.Expr
	clockCache    map[*ast.FuncDecl]map[*ast.Object]bool
	elapsedFields map[fieldKey]bool
	elapsedFuncs  map[*funcDecl]bool
}

type entry struct {
	file            string
	line, kind, col int
	ids, flag, text string
}

var kindNames = []string{"pattern", "call", "default", "form"}

func main() {
	repo := flag.String("repo", ".", "path of a clone of cybermonklabs/legion")
	commit := flag.String("commit", "", "commit to read the census at")
	wrappersMode := flag.Bool("wrappers", false, "print the wrappers (P6) instead of the census")
	defaultsMode := flag.Bool("defaults", false, "print the default-bearing APIs (D1-D5) and their setters instead of the census")
	flag.Parse()
	if *commit == "" {
		fail("census: -commit is required")
	}
	if *wrappersMode && *defaultsMode {
		fail("census: -wrappers and -defaults are two modes: give one")
	}

	names := lsTree(*repo, *commit)
	var paths []string
	for _, n := range names {
		if strings.HasSuffix(n, ".go") && inScopeDir(n) {
			paths = append(paths, n)
		}
	}
	blobs := catFile(*repo, *commit, append(paths[:len(paths):len(paths)], goModPath))
	if pin := natsPin(blobs[goModPath]); pin != natsVersion {
		if pin == "" {
			pin = "no version"
		}
		fmt.Fprintf(os.Stderr, "census: %s at %s requires %s %s, not %s, the version whose lines P23 and the defaults D1-D4 name\n",
			goModPath, *commit, natsPath, pin, natsVersion)
		os.Exit(2)
	}

	fset := token.NewFileSet()
	pkgs := map[string]*pkgIndex{}
	var dirs []string
	parseFailed := false
	for _, p := range paths {
		f := &srcFile{path: p, dir: path.Dir(p), scope: strings.HasSuffix(p, "_test.go"), src: blobs[p]}
		af, err := parser.ParseFile(fset, p, f.src, 0)
		if err != nil {
			fmt.Fprintf(os.Stderr, "census: parse error: %v\n", err)
			parseFailed = true
			continue
		}
		f.ast = af
		f.tf = fset.File(af.Pos())
		f.pkgName = af.Name.Name
		pk := pkgs[f.dir]
		if pk == nil {
			pk = &pkgIndex{dir: f.dir, funcs: map[string][]*funcDecl{}, types: map[string]*ast.TypeSpec{},
				vars: map[string]varRef{}, fields: map[string][]ast.Expr{}, clockCache: map[*ast.FuncDecl]map[*ast.Object]bool{}}
			pkgs[f.dir] = pk
			dirs = append(dirs, f.dir)
		}
		pk.files = append(pk.files, f)
	}
	if parseFailed {
		os.Exit(2)
	}
	sort.Strings(dirs)
	for _, d := range dirs {
		pk := pkgs[d]
		pk.index()
		pk.elapsedFuncs = pk.elapsedFunctions()
		pk.elapsedFields = pk.elapsedFieldDecls()
		for _, f := range pk.files {
			if f.scope {
				f.matchLines(map[string]map[int]bool{"P9": pk.p9Lines(f), "P23": pk.p23Lines(f)})
			}
		}
		pk.markWrappers()
	}

	if *wrappersMode {
		n := 0
		for _, d := range dirs {
			var ws []*funcDecl
			for _, list := range pkgs[d].funcs {
				for _, fd := range list {
					if fd.wrapper {
						ws = append(ws, fd)
					}
				}
			}
			sort.Slice(ws, func(i, j int) bool {
				if ws[i].f.path != ws[j].f.path {
					return ws[i].f.path < ws[j].f.path
				}
				return ws[i].fd.Pos() < ws[j].fd.Pos()
			})
			for _, w := range ws {
				fmt.Printf("%s\t%s\t%s:%d\t%s\n", strings.TrimPrefix(d, envoyPrefix), w.qual(),
					path.Base(w.f.path), w.f.tf.Line(w.fd.Pos()), strings.Join(w.durNames, ","))
				n++
			}
		}
		fmt.Printf("# counts wrappers=%d\n", n)
		return
	}

	table, err := newDefaultTable(dirs, pkgs)
	if err != nil {
		fmt.Fprintf(os.Stderr, "census: %v at %s\n", err, *commit)
		os.Exit(2)
	}
	if *defaultsMode {
		printDefaults(table)
		return
	}

	var out []entry
	for _, d := range dirs {
		pk := pkgs[d]
		names := pk.durationNames()
		for _, f := range pk.files {
			if !f.scope {
				continue
			}
			taken := map[int]bool{}
			for i, ids := range f.ids {
				if len(ids) > 0 {
					out = append(out, entry{file: f.path, line: i + 1, kind: 0, ids: strings.Join(ids, ","), flag: "-", text: clean(f.lines[i])})
					taken[i+1] = true
				}
			}
			calls := pk.calls(f)
			for _, e := range calls {
				taken[e.line] = true
			}
			out = append(out, calls...)
			out = append(out, pk.defaultCalls(f, table)...)
			out = append(out, pk.forms(f, names, taken)...)
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a.file != b.file {
			return a.file < b.file
		}
		if a.line != b.line {
			return a.line < b.line
		}
		if a.kind != b.kind {
			return a.kind < b.kind
		}
		return a.col < b.col
	})

	w := bufio.NewWriter(os.Stdout)
	kinds := map[int]int{}
	byID := map[string]int{}
	byFlag := map[string]int{}
	byState := map[string]int{}
	for _, e := range out {
		kind := kindNames[e.kind]
		switch e.kind {
		case 1:
			fl := e.flag
			if i := strings.Index(fl, ":"); i >= 0 && !strings.HasPrefix(fl, "own:") {
				fl = fl[:i]
			} else if strings.HasPrefix(fl, "own:") {
				fl = fl[:5]
			}
			byFlag[fl]++
		case 2:
			byID[e.ids]++
			for _, s := range strings.Split(e.flag, ";") {
				st, _, _ := strings.Cut(s[strings.Index(s, "=")+1:], ":")
				byState[st]++
			}
		default:
			for _, id := range strings.Split(e.ids, ",") {
				byID[id]++
			}
		}
		kinds[e.kind]++
		f := pkgs[path.Dir(e.file)].sourceFile(e.file)
		owner := "-"
		if e.kind == 0 && strings.Contains(","+e.ids+",", ",OLD,") {
			owner = "INFRA-8086 rows 1127 and 1128"
		}
		fmt.Fprintf(w, "%s\t%d\t%s\t%s\t%s\t%s\t%d\t%s\t%s\n", e.file, e.line, kind, e.ids, e.flag,
			f.functions[e.line-1], f.ordinals[e.line-1], owner, e.text)
	}
	nw := 0
	for _, d := range dirs {
		for _, list := range pkgs[d].funcs {
			for _, fd := range list {
				if fd.wrapper {
					nw++
				}
			}
		}
	}
	fmt.Fprintf(w, "# counts pattern=%d call=%d", kinds[0], kinds[1])
	for _, p := range patterns {
		fmt.Fprintf(w, " %s=%d", p.id, byID[p.id])
	}
	fmt.Fprintf(w, " wrappers=%d", nw)
	for _, fl := range []string{"own:a", "deadline", "-", "ambiguous"} {
		fmt.Fprintf(w, " flag:%s=%d", fl, byFlag[fl])
	}
	fmt.Fprintf(w, " default=%d form=%d", kinds[2], kinds[3])
	for _, id := range []string{"D1", "D2", "D3", "D4", "D5", "D6", "D7", "F1", "F2"} {
		fmt.Fprintf(w, " %s=%d", id, byID[id])
	}
	fmt.Fprintf(w, " setters=%d", countSetters(table))
	for _, st := range []string{"left", "set", "unseen"} {
		fmt.Fprintf(w, " default:%s=%d", st, byState[st])
	}
	fmt.Fprintln(w)
	w.Flush()
}

func fail(format string, args ...any) {
	fmt.Fprintf(os.Stderr, format+"\n", args...)
	os.Exit(1)
}

func inScopeDir(p string) bool {
	for _, d := range scopeDirs {
		if strings.HasPrefix(p, d) {
			return true
		}
	}
	return false
}

func lsTree(repo, commit string) []string {
	args := append([]string{"-C", repo, "ls-tree", "-r", "-z", "--name-only", commit, "--"}, scopeDirs...)
	cmd := exec.Command("git", args...)
	cmd.Stderr = os.Stderr
	b, err := cmd.Output()
	if err != nil {
		fail("census: git ls-tree: %v", err)
	}
	var names []string
	for _, n := range strings.Split(string(b), "\x00") {
		if n != "" {
			names = append(names, n)
		}
	}
	return names
}

func catFile(repo, commit string, paths []string) map[string][]byte {
	cmd := exec.Command("git", "-C", repo, "cat-file", "--batch")
	in, err := cmd.StdinPipe()
	if err != nil {
		fail("census: %v", err)
	}
	outPipe, err := cmd.StdoutPipe()
	if err != nil {
		fail("census: %v", err)
	}
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		fail("census: git cat-file: %v", err)
	}
	go func() {
		bw := bufio.NewWriter(in)
		for _, p := range paths {
			fmt.Fprintf(bw, "%s:%s\n", commit, p)
		}
		bw.Flush()
		in.Close()
	}()
	r := bufio.NewReaderSize(outPipe, 1<<20)
	blobs := make(map[string][]byte, len(paths))
	for _, p := range paths {
		hdr, err := r.ReadString('\n')
		if err != nil {
			fail("census: git cat-file: %v", err)
		}
		fs := strings.Fields(hdr)
		if len(fs) != 3 || fs[1] != "blob" {
			fail("census: git cat-file %s:%s: %q", commit, p, strings.TrimSpace(hdr))
		}
		size, err := strconv.Atoi(fs[2])
		if err != nil {
			fail("census: git cat-file: %q", hdr)
		}
		buf := make([]byte, size+1)
		if _, err := io.ReadFull(r, buf); err != nil {
			fail("census: git cat-file: %v", err)
		}
		blobs[p] = buf[:size]
	}
	if err := cmd.Wait(); err != nil {
		fail("census: git cat-file: %v", err)
	}
	return blobs
}

func (f *srcFile) matchLines(syntax map[string]map[int]bool) {
	s := string(f.src)
	s = strings.TrimSuffix(s, "\n")
	f.lines = strings.Split(s, "\n")
	f.ids = make([][]string, len(f.lines))
	for i, l := range f.lines {
		for _, p := range patterns {
			if p.re == nil && !syntax[p.id][i+1] || p.re != nil && !p.re.MatchString(l) {
				continue
			}
			f.ids[i] = append(f.ids[i], p.id)
		}
	}
	f.identities()
}

func clean(s string) string {
	return strings.ReplaceAll(strings.TrimSpace(s), "\t", " ")
}

func collapse(b []byte) string {
	return strings.Join(strings.Fields(string(b)), " ")
}

func baseName(e ast.Expr) string {
	switch e := e.(type) {
	case *ast.Ident:
		return e.Name
	case *ast.StarExpr:
		return baseName(e.X)
	case *ast.ParenExpr:
		return baseName(e.X)
	case *ast.IndexExpr:
		return baseName(e.X)
	case *ast.IndexListExpr:
		return baseName(e.X)
	case *ast.SelectorExpr:
		if x, ok := e.X.(*ast.Ident); ok {
			return x.Name + "." + e.Sel.Name
		}
	}
	return ""
}

func isDuration(e ast.Expr) bool {
	s, ok := e.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	x, ok := s.X.(*ast.Ident)
	return ok && x.Name == "time" && s.Sel.Name == "Duration"
}

func timeSel(e ast.Expr, names map[string]bool) bool {
	s, ok := e.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	x, ok := s.X.(*ast.Ident)
	return ok && x.Name == "time" && x.Obj == nil && names[s.Sel.Name]
}

func unwrapCallee(e ast.Expr) ast.Expr {
	for {
		switch x := e.(type) {
		case *ast.ParenExpr:
			e = x.X
		case *ast.IndexExpr:
			e = x.X
		case *ast.IndexListExpr:
			e = x.X
		default:
			return e
		}
	}
}

func (pk *pkgIndex) index() {
	for _, f := range pk.files {
		for _, decl := range f.ast.Decls {
			switch d := decl.(type) {
			case *ast.FuncDecl:
				fd := &funcDecl{name: d.Name.Name, pkgName: f.pkgName, fd: d, f: f}
				if d.Recv != nil && len(d.Recv.List) > 0 {
					fd.recv = baseName(d.Recv.List[0].Type)
				}
				pos := 0
				for _, field := range d.Type.Params.List {
					n := len(field.Names)
					if n == 0 {
						n = 1
					}
					if isDuration(field.Type) {
						for k := range n {
							fd.durPos = append(fd.durPos, pos+k)
							name := "_"
							if len(field.Names) > 0 {
								name = field.Names[k].Name
							}
							fd.durNames = append(fd.durNames, name)
						}
					}
					pos += n
				}
				pk.funcs[fd.name] = append(pk.funcs[fd.name], fd)
			case *ast.GenDecl:
				for _, spec := range d.Specs {
					switch s := spec.(type) {
					case *ast.TypeSpec:
						pk.types[s.Name.Name] = s
						if st, ok := s.Type.(*ast.StructType); ok {
							for _, field := range st.Fields.List {
								if len(field.Names) == 0 {
									n := baseName(field.Type)
									if i := strings.LastIndex(n, "."); i >= 0 {
										n = n[i+1:]
									}
									pk.fields[n] = append(pk.fields[n], field.Type)
								}
								for _, nm := range field.Names {
									pk.fields[nm.Name] = append(pk.fields[nm.Name], field.Type)
								}
							}
						}
					case *ast.ValueSpec:
						for i, nm := range s.Names {
							pk.vars[nm.Name] = varRef{spec: s, i: i, f: f, isConst: d.Tok == token.CONST}
						}
					}
				}
			}
		}
	}
}

func (pk *pkgIndex) isPackage(x ast.Expr) bool {
	id, ok := x.(*ast.Ident)
	if !ok || id.Obj != nil {
		return false
	}
	_, isVar := pk.vars[id.Name]
	return !isVar
}

func (pk *pkgIndex) typeOf(e ast.Expr, depth int) ast.Expr {
	if depth > 12 {
		return nil
	}
	switch e := e.(type) {
	case *ast.ParenExpr:
		return pk.typeOf(e.X, depth+1)
	case *ast.StarExpr:
		return pk.typeOf(e.X, depth+1)
	case *ast.UnaryExpr:
		if e.Op == token.AND {
			return pk.typeOf(e.X, depth+1)
		}
	case *ast.CompositeLit:
		return e.Type
	case *ast.Ident:
		if e.Obj != nil {
			return pk.typeOfObj(e, depth+1)
		}
		if v, ok := pk.vars[e.Name]; ok {
			return pk.typeOfSpec(v.spec, v.i, depth+1)
		}
	case *ast.SelectorExpr:
		if pk.isPackage(e.X) {
			return nil
		}
		if t := pk.typeOf(e.X, depth+1); t != nil {
			return pk.fieldType(baseName(t), e.Sel.Name, depth+1)
		}
		var found ast.Expr
		for _, ft := range pk.fields[e.Sel.Name] {
			n := baseName(ft)
			if n == "" || (found != nil && n != baseName(found)) {
				return nil
			}
			found = ft
		}
		return found
	case *ast.IndexExpr:
		return pk.elem(pk.typeOf(e.X, depth+1), 1)
	case *ast.CallExpr:
		return pk.resultType(e, 0, depth+1)
	}
	return nil
}

func (pk *pkgIndex) elem(t ast.Expr, i int) ast.Expr {
	for range 4 {
		switch x := t.(type) {
		case *ast.ParenExpr:
			t = x.X
			continue
		case *ast.StarExpr:
			t = x.X
			continue
		case *ast.Ident:
			if ts := pk.types[x.Name]; ts != nil {
				t = ts.Type
				continue
			}
		case *ast.ArrayType:
			if i == 1 {
				return x.Elt
			}
		case *ast.MapType:
			if i == 0 {
				return x.Key
			}
			return x.Value
		case *ast.ChanType:
			if i == 0 {
				return x.Value
			}
		}
		return nil
	}
	return nil
}

func (pk *pkgIndex) resultType(call *ast.CallExpr, i, depth int) ast.Expr {
	var d *funcDecl
	switch fn := unwrapCallee(call.Fun).(type) {
	case *ast.Ident:
		if (fn.Name == "new" || fn.Name == "make") && fn.Obj == nil && len(call.Args) >= 1 && i == 0 {
			return call.Args[0]
		}
		if _, ok := pk.types[fn.Name]; ok && i == 0 {
			return fn
		}
		var cands []*funcDecl
		for _, c := range pk.funcs[fn.Name] {
			if c.recv == "" {
				cands = append(cands, c)
			}
		}
		if len(cands) != 1 {
			return nil
		}
		d = cands[0]
	case *ast.SelectorExpr:
		if pk.isPackage(fn.X) {
			return nil
		}
		d = pk.method(baseName(pk.typeOf(fn.X, depth+1)), fn.Sel.Name, depth+1)
	}
	if d == nil || d.fd.Type.Results == nil {
		return nil
	}
	k := 0
	for _, field := range d.fd.Type.Results.List {
		n := len(field.Names)
		if n == 0 {
			n = 1
		}
		if i < k+n {
			return field.Type
		}
		k += n
	}
	return nil
}

func (pk *pkgIndex) typeOfObj(id *ast.Ident, depth int) ast.Expr {
	switch d := id.Obj.Decl.(type) {
	case *ast.Field:
		return d.Type
	case *ast.ValueSpec:
		for i, nm := range d.Names {
			if nm.Name == id.Name {
				return pk.typeOfSpec(d, i, depth)
			}
		}
	case *ast.AssignStmt:
		for i, l := range d.Lhs {
			li, ok := l.(*ast.Ident)
			if !ok || li.Name != id.Name {
				continue
			}
			if r, ok := d.Rhs[0].(*ast.UnaryExpr); ok && len(d.Rhs) == 1 && r.Op == token.RANGE {
				return pk.elem(pk.typeOf(r.X, depth), i)
			}
			if len(d.Lhs) == len(d.Rhs) {
				return pk.typeOf(d.Rhs[i], depth)
			}
			if r, ok := d.Rhs[0].(*ast.CallExpr); ok && len(d.Rhs) == 1 {
				return pk.resultType(r, i, depth)
			}
			return nil
		}
	}
	return nil
}

func (pk *pkgIndex) typeOfSpec(s *ast.ValueSpec, i, depth int) ast.Expr {
	if s.Type != nil {
		return s.Type
	}
	if len(s.Values) == len(s.Names) {
		return pk.typeOf(s.Values[i], depth)
	}
	if len(s.Values) == 1 {
		if c, ok := s.Values[0].(*ast.CallExpr); ok {
			return pk.resultType(c, i, depth)
		}
	}
	return nil
}

func (pk *pkgIndex) fieldType(t, name string, depth int) ast.Expr {
	if field := pk.declaredField(pk.namedStruct(t), name, depth); field != nil {
		return field.Type
	}
	return nil
}

// fieldKey is a field's declaration in its struct type: the field and the
// name it declares there, an embedded field's being its type's name.
type fieldKey struct {
	field *ast.Field
	name  string
}

// declaredField is the field of st that declares name, or else of a
// directory struct st embeds.
func (pk *pkgIndex) declaredField(st *ast.StructType, name string, depth int) *ast.Field {
	if depth > 12 || st == nil {
		return nil
	}
	for _, field := range st.Fields.List {
		if declares(field, name) {
			return field
		}
	}
	for _, field := range st.Fields.List {
		if len(field.Names) == 0 {
			if found := pk.declaredField(pk.namedStruct(baseName(field.Type)), name, depth+1); found != nil {
				return found
			}
		}
	}
	return nil
}

// declares reports whether field declares name: as one of its names or, an
// embedded field, as its type's name.
func declares(field *ast.Field, name string) bool {
	for _, nm := range field.Names {
		if nm.Name == name {
			return true
		}
	}
	if len(field.Names) > 0 {
		return false
	}
	short := baseName(field.Type)
	if i := strings.LastIndex(short, "."); i >= 0 {
		short = short[i+1:]
	}
	return short == name
}

func (pk *pkgIndex) namedStruct(t string) *ast.StructType {
	if ts := pk.types[t]; ts != nil {
		if st, ok := ts.Type.(*ast.StructType); ok {
			return st
		}
	}
	return nil
}

// structOf is the struct type that t names, through pointers, parentheses and
// type arguments: one written out, a local type declared as one, which only
// go/parser's object names, or a directory type declared as one.
func (pk *pkgIndex) structOf(t ast.Expr) *ast.StructType {
	for {
		switch x := t.(type) {
		case *ast.ParenExpr:
			t = x.X
		case *ast.StarExpr:
			t = x.X
		case *ast.IndexExpr:
			t = x.X
		case *ast.IndexListExpr:
			t = x.X
		case *ast.StructType:
			return x
		case *ast.Ident:
			if x.Obj != nil {
				if ts, ok := x.Obj.Decl.(*ast.TypeSpec); ok {
					st, _ := ts.Type.(*ast.StructType)
					return st
				}
			}
			return pk.namedStruct(x.Name)
		default:
			return nil
		}
	}
}

// fieldOf is the declaration of the field sel selects, as P9 reads it.
func (pk *pkgIndex) fieldOf(sel *ast.SelectorExpr) (fieldKey, bool) {
	if pk.isPackage(sel.X) {
		return fieldKey{}, false
	}
	name := sel.Sel.Name
	if t := pk.typeOf(sel.X, 0); t != nil {
		field := pk.declaredField(pk.structOf(t), name, 0)
		return fieldKey{field, name}, field != nil
	}
	var only *ast.Field
	for _, ts := range pk.types {
		st, ok := ts.Type.(*ast.StructType)
		if !ok {
			continue
		}
		for _, field := range st.Fields.List {
			if declares(field, name) {
				if only != nil {
					return fieldKey{}, false
				}
				only = field
			}
		}
	}
	return fieldKey{only, name}, only != nil
}

func (pk *pkgIndex) method(t, name string, depth int) *funcDecl {
	if depth > 12 || t == "" {
		return nil
	}
	for _, d := range pk.funcs[name] {
		if d.recv == t {
			return d
		}
	}
	ts := pk.types[t]
	if ts == nil {
		return nil
	}
	st, ok := ts.Type.(*ast.StructType)
	if !ok {
		return nil
	}
	for _, field := range st.Fields.List {
		if len(field.Names) == 0 {
			if d := pk.method(baseName(field.Type), name, depth+1); d != nil {
				return d
			}
		}
	}
	return nil
}

func anyWrapper(ds []*funcDecl) bool {
	for _, d := range ds {
		if d.wrapper {
			return true
		}
	}
	return false
}

func quals(ds []*funcDecl, onlyWrappers bool) string {
	var q []string
	for _, d := range ds {
		if !onlyWrappers || d.wrapper {
			q = append(q, d.qual())
		}
	}
	return strings.Join(q, ",")
}

func (pk *pkgIndex) resolve(f *srcFile, call *ast.CallExpr) (*funcDecl, []*funcDecl) {
	switch fn := unwrapCallee(call.Fun).(type) {
	case *ast.Ident:
		if fn.Obj != nil && fn.Obj.Kind != ast.Fun {
			return nil, nil
		}
		var cands []*funcDecl
		for _, d := range pk.funcs[fn.Name] {
			if d.recv == "" && d.pkgName == f.pkgName {
				cands = append(cands, d)
			}
		}
		if !anyWrapper(cands) {
			return nil, nil
		}
		if len(cands) == 1 {
			return cands[0], nil
		}
		return nil, cands
	case *ast.SelectorExpr:
		if pk.isPackage(fn.X) {
			return nil, nil
		}
		var cands []*funcDecl
		for _, d := range pk.funcs[fn.Sel.Name] {
			if d.recv != "" {
				cands = append(cands, d)
			}
		}
		if !anyWrapper(cands) {
			return nil, nil
		}
		if len(cands) == 1 {
			return cands[0], nil
		}
		if t := pk.typeOf(fn.X, 0); t != nil {
			if d := pk.method(baseName(t), fn.Sel.Name, 0); d != nil && d.wrapper {
				return d, nil
			}
			return nil, nil
		}
		return nil, cands
	}
	return nil, nil
}

func (pk *pkgIndex) calls(f *srcFile) []entry {
	var out []entry
	var stack []ast.Node
	ast.Inspect(f.ast, func(n ast.Node) bool {
		if n == nil {
			stack = stack[:len(stack)-1]
			return true
		}
		stack = append(stack, n)
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		w, cands := pk.resolve(f, call)
		if w == nil && cands == nil {
			return true
		}
		e := entry{file: f.path, line: f.tf.Line(call.Pos()), kind: 1, col: f.tf.Position(call.Pos()).Column}
		e.text = clean(f.lines[e.line-1])
		if w == nil {
			e.ids = quals(cands, true)
			e.flag = "ambiguous:" + quals(cands, false)
			out = append(out, e)
			return true
		}
		e.ids = w.qual()
		args := spanArgs(call, w)
		e.flag = pk.ownSpan(stack, args)
		if f.tf.Line(call.Lparen) != f.tf.Line(call.Rparen) && len(args) > 0 {
			var parts []string
			for _, a := range args {
				parts = append(parts, collapse(f.src[f.tf.Offset(a.Pos()):f.tf.Offset(a.End())]))
			}
			e.text += " [span: " + strings.Join(parts, "; ") + "]"
		}
		out = append(out, e)
		return true
	})
	return out
}

func spanArgs(call *ast.CallExpr, w *funcDecl) []ast.Expr {
	var args []ast.Expr
	for _, p := range w.durPos {
		if p < len(call.Args) {
			args = append(args, call.Args[p])
		}
	}
	return args
}

func (pk *pkgIndex) markWrappers() {
	for _, list := range pk.funcs {
		for _, fd := range list {
			f, body := fd.f, fd.fd.Body
			if !f.scope || len(fd.durPos) == 0 || body == nil {
				continue
			}
			for l := f.tf.Line(body.Lbrace); l <= f.tf.Line(body.Rbrace) && l <= len(f.ids); l++ {
				for _, id := range f.ids[l-1] {
					if id != "OLD" {
						fd.wrapper = true
						break
					}
				}
			}
		}
	}
}

func (pk *pkgIndex) ownSpan(stack []ast.Node, args []ast.Expr) string {
	var encl *ast.FuncDecl
	for _, n := range stack {
		if fd, ok := n.(*ast.FuncDecl); ok {
			encl = fd
			break
		}
	}
	objs := pk.clockObjects(encl)
	for _, a := range args {
		if s := clockIn(a, objs); s != "" {
			return "own:a:" + s
		}
	}
	for _, a := range args {
		if s := deadlineIn(a); s != "" {
			return "deadline:" + s
		}
	}
	return "-"
}

func hasClockCall(e ast.Node) bool {
	found := false
	ast.Inspect(e, func(n ast.Node) bool {
		if c, ok := n.(*ast.CallExpr); ok && timeSel(c.Fun, clockFuncs) {
			found = true
		}
		return !found
	})
	return found
}

func (pk *pkgIndex) clockObjects(fd *ast.FuncDecl) map[*ast.Object]bool {
	if fd == nil {
		return nil
	}
	if m, ok := pk.clockCache[fd]; ok {
		return m
	}
	m := map[*ast.Object]bool{}
	mark := func(lhs ast.Expr, rhs ast.Expr) {
		if id, ok := lhs.(*ast.Ident); ok && id.Obj != nil && rhs != nil && hasClockCall(rhs) {
			m[id.Obj] = true
		}
	}
	ast.Inspect(fd, func(n ast.Node) bool {
		switch s := n.(type) {
		case *ast.AssignStmt:
			for i, l := range s.Lhs {
				if len(s.Lhs) == len(s.Rhs) {
					mark(l, s.Rhs[i])
				} else if len(s.Rhs) == 1 {
					mark(l, s.Rhs[0])
				}
			}
		case *ast.ValueSpec:
			for i, nm := range s.Names {
				if len(s.Names) == len(s.Values) {
					mark(nm, s.Values[i])
				} else if len(s.Values) == 1 {
					mark(nm, s.Values[0])
				}
			}
		}
		return true
	})
	pk.clockCache[fd] = m
	return m
}

func inspectNoSel(e ast.Node, visit func(ast.Node) bool) {
	ast.Inspect(e, func(n ast.Node) bool {
		if n == nil {
			return false
		}
		if !visit(n) {
			return false
		}
		if s, ok := n.(*ast.SelectorExpr); ok {
			inspectNoSel(s.X, visit)
			return false
		}
		return true
	})
}

func clockIn(a ast.Expr, objs map[*ast.Object]bool) string {
	found := ""
	inspectNoSel(a, func(n ast.Node) bool {
		if found != "" {
			return false
		}
		switch x := n.(type) {
		case *ast.CallExpr:
			if timeSel(x.Fun, clockFuncs) {
				found = "time." + x.Fun.(*ast.SelectorExpr).Sel.Name
				return false
			}
		case *ast.Ident:
			if x.Obj != nil && objs[x.Obj] {
				found = x.Name
				return false
			}
		}
		return true
	})
	return found
}

func deadlineIn(a ast.Expr) string {
	found := ""
	ast.Inspect(a, func(n ast.Node) bool {
		if found != "" {
			return false
		}
		s, ok := n.(*ast.SelectorExpr)
		if !ok {
			return true
		}
		if s.Sel.Name == "Deadline" {
			switch x := s.X.(type) {
			case *ast.Ident:
				if x.Name == "t" {
					found = "t.Deadline"
				}
			case *ast.SelectorExpr:
				if x.Sel.Name == "t" {
					found = "t.Deadline"
				}
			}
		}
		if x, ok := s.X.(*ast.Ident); ok && x.Name == "testwait" && x.Obj == nil && testwaitDl[s.Sel.Name] {
			found = "testwait." + s.Sel.Name
		}
		return found == ""
	})
	return found
}

type varSet struct {
	objs  map[*ast.Object]bool
	names map[string]bool
}

func (s varSet) has(id *ast.Ident) bool {
	if id.Obj != nil {
		return s.objs[id.Obj]
	}
	return s.names[id.Name]
}

func isElapsedCall(c *ast.CallExpr) bool {
	sel, ok := c.Fun.(*ast.SelectorExpr)
	return ok && (sel.Sel.Name == "Sub" || timeSel(sel, elapsedFuncs))
}

func isAddCall(c *ast.CallExpr) bool {
	sel, ok := c.Fun.(*ast.SelectorExpr)
	return ok && sel.Sel.Name == "Add"
}

func holds(e ast.Node, is func(*ast.CallExpr) bool, vars varSet) bool {
	found := false
	inspectNoSel(e, func(n ast.Node) bool {
		if found {
			return false
		}
		switch x := n.(type) {
		case *ast.CallExpr:
			found = is(x)
		case *ast.Ident:
			found = vars.has(x)
		}
		return !found
	})
	return found
}

func holdsField(e ast.Node, names map[string]bool) bool {
	found := false
	ast.Inspect(e, func(n ast.Node) bool {
		if s, ok := n.(*ast.SelectorExpr); ok && names[s.Sel.Name] {
			found = true
		}
		return !found
	})
	return found
}

func functions(file *ast.File) []ast.Node {
	var fns []ast.Node
	for _, d := range file.Decls {
		switch d := d.(type) {
		case *ast.FuncDecl:
			if d.Body != nil {
				fns = append(fns, d)
			}
		case *ast.GenDecl:
			ast.Inspect(d, func(n ast.Node) bool {
				if fl, ok := n.(*ast.FuncLit); ok {
					fns = append(fns, fl)
					return false
				}
				return true
			})
		}
	}
	return fns
}

func (pk *pkgIndex) elapsedFieldDecls() map[fieldKey]bool {
	fields := map[fieldKey]bool{}
	for _, f := range pk.files {
		if !f.scope {
			continue
		}
		for _, fn := range functions(f.ast) {
			isElapsed := func(c *ast.CallExpr) bool { return pk.isElapsed(c, f) }
			elapsed := assignedFrom(fn, isElapsed)
			sets := func(v ast.Expr) bool { return v != nil && holds(v, isElapsed, elapsed) }
			elided := map[*ast.CompositeLit]ast.Expr{}
			ast.Inspect(fn, func(n ast.Node) bool {
				switch x := n.(type) {
				case *ast.AssignStmt:
					if x.Tok != token.ASSIGN {
						return true
					}
					for i, l := range x.Lhs {
						sel, ok := l.(*ast.SelectorExpr)
						if !ok {
							continue
						}
						var v ast.Expr
						if len(x.Lhs) == len(x.Rhs) {
							v = x.Rhs[i]
						} else if len(x.Rhs) == 1 {
							v = x.Rhs[0]
						}
						if !sets(v) {
							continue
						}
						if key, ok := pk.fieldOf(sel); ok {
							fields[key] = true
						}
					}
				case *ast.CompositeLit:
					t := x.Type
					if t == nil {
						t = elided[x]
					}
					pk.elide(x, t, elided)
					st := pk.structOf(t)
					for _, el := range x.Elts {
						kv, ok := el.(*ast.KeyValueExpr)
						if !ok {
							continue
						}
						k, ok := kv.Key.(*ast.Ident)
						if !ok || !sets(kv.Value) {
							continue
						}
						if field := pk.declaredField(st, k.Name, 0); field != nil {
							fields[fieldKey{field, k.Name}] = true
						}
					}
				}
				return true
			})
		}
	}
	return fields
}

// elide records in elided, for each element of lit written as a literal with
// its type elided, the type that t, lit's type, gives it: an array's or
// slice's element type, a map's key or value type. ast.Inspect visits lit
// before its elements, so an element finds its type recorded.
func (pk *pkgIndex) elide(lit *ast.CompositeLit, t ast.Expr, elided map[*ast.CompositeLit]ast.Expr) {
	mark := func(e, given ast.Expr) {
		if c, ok := e.(*ast.CompositeLit); ok && c.Type == nil && given != nil {
			elided[c] = given
		}
	}
	key, value := pk.elem(t, 0), pk.elem(t, 1)
	for _, el := range lit.Elts {
		if kv, ok := el.(*ast.KeyValueExpr); ok {
			mark(kv.Key, key)
			el = kv.Value
		}
		mark(el, value)
	}
}

func (pk *pkgIndex) holdsElapsedField(e ast.Node) bool {
	found := false
	ast.Inspect(e, func(n ast.Node) bool {
		if s, ok := n.(*ast.SelectorExpr); ok {
			key, ok := pk.fieldOf(s)
			found = ok && pk.elapsedFields[key]
		}
		return !found
	})
	return found
}

func assignedFrom(fn ast.Node, is func(*ast.CallExpr) bool) varSet {
	vars := varSet{map[*ast.Object]bool{}, map[string]bool{}}
	mark := func(lhs, rhs []ast.Expr) {
		for i, l := range lhs {
			var r ast.Expr
			if len(lhs) == len(rhs) {
				r = rhs[i]
			} else if len(rhs) == 1 {
				r = rhs[0]
			}
			for {
				index, ok := l.(*ast.IndexExpr)
				if !ok {
					break
				}
				l = index.X
			}
			id, ok := l.(*ast.Ident)
			if !ok || id.Name == "_" || r == nil || !holds(r, is, varSet{}) {
				continue
			}
			if id.Obj != nil {
				vars.objs[id.Obj] = true
			} else {
				vars.names[id.Name] = true
			}
		}
	}
	ast.Inspect(fn, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.AssignStmt:
			if x.Tok == token.ASSIGN || x.Tok == token.DEFINE {
				mark(x.Lhs, x.Rhs)
			}
		case *ast.GenDecl:
			if x.Tok == token.VAR {
				for _, spec := range x.Specs {
					vs := spec.(*ast.ValueSpec)
					names := make([]ast.Expr, len(vs.Names))
					for i, nm := range vs.Names {
						names[i] = nm
					}
					mark(names, vs.Values)
				}
			}
		}
		return true
	})
	return vars
}

func (pk *pkgIndex) p9Lines(f *srcFile) map[int]bool {
	lines := map[int]bool{}
	for _, fn := range functions(f.ast) {
		isElapsed := func(c *ast.CallExpr) bool { return pk.isElapsed(c, f) }
		elapsed := assignedFrom(fn, isElapsed)
		added := assignedFrom(fn, isAddCall)
		ast.Inspect(fn, func(n ast.Node) bool {
			switch x := n.(type) {
			case *ast.BinaryExpr:
				switch x.Op {
				case token.LSS, token.GTR, token.LEQ, token.GEQ:
					if holds(x.X, isElapsed, elapsed) || holds(x.Y, isElapsed, elapsed) ||
						pk.holdsElapsedField(x.X) || pk.holdsElapsedField(x.Y) {
						lines[f.tf.Line(x.OpPos)] = true
					}
				}
			case *ast.CallExpr:
				sel, ok := unwrapCallee(x.Fun).(*ast.SelectorExpr)
				if !ok || (sel.Sel.Name != "Before" && sel.Sel.Name != "After") || pk.isPackage(sel.X) {
					return true
				}
				for _, a := range x.Args {
					if holds(a, isAddCall, added) {
						lines[f.tf.Line(sel.Sel.Pos())] = true
					}
				}
			}
			return true
		})
	}
	return lines
}
