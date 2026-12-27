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
// containing a selector x.F whose declaration is in F. Where x's type is
// shown, a selector's declaration is the field that gives x.F its shown type
// (below); where it is not, it is the one field of that name among the
// directory types declared as structs, and none where several declare it. A
// literal's key is found the same way in the literal's struct type, the type
// an array, slice or map literal elides for it included. A selector on an
// imported package names no field. Field assignment takes the corresponding
// right-hand expression, or the only expression.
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
// Multi-result declarations use the corresponding result type, and the first
// of two names given one type assertion's value the asserted type. A range
// variable uses the ranged slice, array, map or channel's key/element type.
// A field x.F, where x's type is shown, uses the type of its declaration: the
// field of that name in the struct of x's type, or in a struct type that one
// embeds. A struct type is a directory type declared as one, a local type
// declared as one, or a struct type written out. Where x's type is not shown,
// x.F uses the one type that every field named F of the directory types
// declared as structs gives, when they agree on one named type. A type
// assertion x.(T) has type T. An index uses its collection's element type. A
// call uses T for new(T), make(T, ...) or conversion to a directory type T,
// otherwise its uniquely resolved directory declaration's result type.
// T{...} and &T{...} have type T. Pointers, parentheses and type arguments
// are removed. An imported pkg.T names no directory receiver.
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
// the constants selected beside a resolved read of the client's field.
// Duration fields retain the direct return/assignment/cmp.Or rule.
// A policy-valued field is followed through local values, selected fields,
// receiver-resolved directory methods and their returned values. Only an
// actual cmp.Or alternative or a guarded return's following fallback return
// establishes a constant. A guard must compare the returned identifier with
// literal zero using > or !=, with swapped operands and equivalent negations
// supported. Reversed, arithmetic and unrelated predicates prove no default.
// A recognized positive policy guard without an immediately following fallback
// return is unresolved. Assignment-form defaults such as
// "if w == 0 { w = d }" are not recognized or reported by this policy resolver.
// A policy receiver's method may substitute its actual production-default
// argument in that same rule. A directly passed identifier declared as
// time.Duration is a scalar copy, not a mutation of the caller's value.
// Taking its address, including a local pointer binding or a closure/loop path,
// invalidates resolution even after a later unconditional assignment.
// Captured or conditional writes still invalidate resolution; an unexposed
// value's last unconditional assignment still replaces an entry binding.
// Calls and fields of an unknown receiver, locally shadowed functions/constants,
// unrelated caller statements and alternative receivers supply no provenance.
// Policy-valued first results join every explicit and bare return path:
// a bare return reads the first named result at that return's position.
// The target operation field, its client's fallback end and an empty policy
// are one compatible family. A result branch supplying another span/end
// invalidates that provenance. Unknown named results remain unknown; named
// results with defer are unknown because deferred calls can replace them.
// A multi-result assignment resolves the first call result only, never a
// later result as though it were the first.
// Receiver/formal field selections substitute actual arguments before matching
// declarations. A visible preceding direct field write invalidates that field.
// Aliased field writes and mutations inside unrelated callees are not followed.
// Duration projection methods may retain their terminal constants/floor
// expressions, but cannot turn a foreign policy receiver into family evidence.
// Function/result recursion stops at depth 12 and revisiting a declaration.
// Exceeding the policy fallback scan's depth bound makes that family unresolved;
// revisiting an active declaration still stops the recursion cycle.
// Policy defaults sort by file path, then numeric source line.
// The census and -defaults exit 2 when a D5, D6 or D7 span has no constant,
// or a recognized policy fallback slot cannot resolve to one.
//
// A D6 or D7 function is one of the bus's non-test files whose body names the
// constant, or, until none is added, calls such a function: by its bare name,
// or as a method of that name on the type its receiver resolves to. Its
// default is the constant, read as connectTimeout's is.
// D6 keeps the logical span name publishBound. The scanned commit must declare
// exactly one named duration constant spelled publishBound or PublishBound.
// Source lookup and armed-function discovery use that declaration's name;
// its value and location retain the source spelling. Neither recognized spelling,
// or both, makes the census and -defaults exit 2.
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
// and bus.WithRequestWaitUntil for requestWait, bus.WithStartHangGuard and
// bus.WithStartHangGuardUntil for startGuard, bus.WithBucketReadTimeout and
// bus.WithBucketReadTimeoutUntil for bucketReadTimeout, bus.WithCloseSettleBound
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
// When bus.WithFallbackWaitUntil exists at the scanned commit, it and
// option-returning wrappers join the requestWait/startGuard/bucketReadTimeout
// setter inventory. The old left/set/unseen prefix and its footer counts
// remain syntactic presence evidence, not final policy or verdict classes.
// Those three spans additionally append "|effective:E" to their flag.
// E is deployed, or origin-kind:source, where origin is explicit, fallback
// or clock; kind is span, until, unbounded or unseen. Source spells the
// actual setter, or the unresolved expression, in its defining file.
// Explicit operation policy wins over fallback regardless of option order.
// Each slot otherwise takes its last visible write. Zero clears its own
// slot only; request spans use nonzero, start/bucket spans use positive.
// Explicit unbounded is not zero and adds no expiry of its own.
//
// Effective evidence expands option returns with formal/actual entry bindings,
// append, full slices, literals and unconditional local assignments preceding
// the use. A later unconditional assignment replaces an entry binding.
// A branch-dependent assignment, captured local, loop-carried value, partial
// slice, opaque parameter, recursive wrapper or unresolved mutation is unseen.
// An option closure's direct field writes are compared with the fields written
// by the span's own setters, fallback setter and applicable clock setter.
// A possible matching write makes that slot unseen; proven unrelated writes
// leave its known policy intact. Other uses of the closure's options parameter
// are opaque and make the policy unseen. Literal integer-duration
// arithmetic, local/constants, empty clock.Deadline and explicit
// clock.DeadlineAt(..., false) are understood; a bounded DeadlineAt is proven
// only with a literal, nonzero UTC time.Date (years 2-9999, days 1-28).
// External GiveUpDeadline, Context and MaxWait helper values remain unseen:
// their names prove no deadline value. WithClock contributes only clock-unseen
// evidence for startGuard/bucketReadTimeout, not an operation policy.
//
// bus.JetStreamUntil is a declaration-gated D1 constructor root. Functions
// returning its first result, including jetStreamUntilTheGiveUp and
// bustest.JetStream, inherit D1 by resolved return/local provenance, with their
// actual option and end arguments substituted. A declaration-backed possible
// constructor assignment keeps its D1 inventory when its returned value is
// uncertain, but its effective policy and retained end are unseen.
// P6's duration-parameter rule is unchanged.
// Each outer constructor call retains D1's pinned native default provenance
// and adds "|effective-native:E|retained:R|covered:C". E describes native
// options; R is unset or kind:source for the separately retained end.
// C is native, explicit-span, retained-noEnd or unseen, describing the covered
// handle's timeout selection. An explicit native wait and a retained end are
// not the same constraint. No retained handle-flow, lifetime or verdict
// classification is inferred.
// These roots, setters and qualifiers are absent when the new declarations
// are absent. Record kinds, IDs, source text, owners and historical flags
// otherwise keep their meaning.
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
