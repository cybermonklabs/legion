package capabilitycensus

import (
	"cmp"
	_ "embed"
	"slices"
	"strings"
)

// Census is where the rule stops, each stop with its reason: a stop is a function, a refusal or a
// (route, function) pair the census does not count, because no step can meet it or no read can
// judge it. A stop holds only what its reason was written for: a site stop the refusals it counts,
// and a walk, a route or a writer stop the lines Held pins for it, so a refusal or a caller added
// beneath one cannot pass unseen.
type Census struct {
	// Walk are the functions of the server the walk does not enter, by name ("api.server.asOfGate").
	Walk map[string]WalkStop
	// Sites are the refusals the census does not count, by the function that makes them, a
	// literal by its place in the function that declares it ("the function literal #2 in
	// api.server.commentActionAs", literalName), and their code; an access predicate's not-found
	// is keyed by the predicate's name, and a function that resolves a path value by "" for each
	// code it makes. A stop holds only as many refusals of its code as it counts, each one whose
	// code the function's own body names: a refusal whose code a parameter brings is counted as
	// any other.
	Sites map[string]map[string]SiteStop
	// OneRow are the reads of one row whose statement answers exactly one row though no shape the
	// summary reads admits it (program's oneRowStatement): by the function whose body runs the
	// statement's QueryRow, whether its own Scan reads the row or a function it hands the row to
	// does, and the hash of the statement (program.Function.RowStatements, which the summary
	// prints as "notfound <hash>"). Such a read's not-found is the database's own error, which
	// makes no refusal. Only a SELECT and an INSERT ... RETURNING of one VALUES row with no ON
	// CONFLICT can take one. A stop whose hash none of its function's statements has, as after an
	// edit of the statement, that pins a statement of another form, or that names another table
	// than its INSERT inserts into, is a fault at the function.
	OneRow map[string]map[string]OneRowStop
	// Built are the reads of one row whose statement a function's QueryRow builds at run time and
	// which answers exactly one row: by that function and the hash of the code that builds the
	// statement (builtCode.closure), each with why the built statement answers one row. Such a
	// read's not-found is the database's own error. A stop that cannot pin its statement, since its
	// text takes a value no hash of code holds, or whose hash the code no longer has, is a fault at
	// the function.
	Built map[string]map[string]string
	// SameRead are the reads of one row whose row an earlier read reads first and refuses where it
	// is missing: by the function whose body runs the later read's QueryRow and the hash of its
	// statement, whatever statement it is (an UPDATE ... RETURNING among them), or of the code
	// that builds it at run time, each naming the earlier reads, one of which each route's judge
	// reaches. Such a read's not-found is the database's own error. A stop is a fault at the
	// function where a statement it pins is no longer its function's, where it pins a statement
	// built at run time and an earlier read is neither the same function nor one whose statement
	// the same code builds, and where a route's walk runs the later read and its judge reaches
	// none of the earlier ones.
	SameRead map[string]map[string]SameReadStop
	// Routes are the (route, function) pairs the census does not count on that route, by the route
	// ("<METHOD> <pattern>") and the function.
	Routes map[string]map[string]RouteStop
	// AtCalls are the rules each ruleAtCallOf call of package api names at-call, by site (the
	// declared function whose body makes the call, the form "ruleAtCallOf", and the call's ordinal
	// among that function's ruleAtCallOf calls, literals' among them): first the predicate whose
	// rule the at-call answers, which must make a refusal of the code the call passes, then each
	// rule the write meets after it at that point, which keeps its own codes. Each counts as
	// reached from the judge that makes the call, and Held pins what it holds. A call with no
	// entry, an entry that names no call, and an entry that names no rule or a name that is no
	// function of package api or of a package it imports, are faults.
	AtCalls map[SiteKey][]string
	// AtCallReasons are, by the census's name of each rule an entry of AtCalls names, why that
	// rule cannot be judged before the call: what it reads or writes that only the call itself
	// reads or writes. An entry of AtCalls that names a rule with no reason here, and a reason
	// of a rule no entry names, are faults.
	AtCallReasons map[string]string
	// Callbacks are, by a function outside the module ("<import path>.<name>", a method as
	// "<type>.<method>"), the func parameter it hands the callback a call of it passes (Arg, the
	// callback's index among the call's arguments; Param, that parameter's index in the callback),
	// with the functions of the module a call of that parameter runs, by the census's name, and why
	// it runs those alone. The walks read each call of the parameter in a function literal passed
	// there as running them; an entry naming a function the program does not hold is a fault.
	Callbacks map[string]Callback
	// Undeleted are the tables no statement of the module deletes a row of, each with the stops
	// ("route <METHOD> <pattern> <function>") and the verdict-matrix states ("state <key>") whose
	// reasons lean on that, as a later read of a row an earlier read found cannot miss it: the pass
	// of each package of the server's code (serverCode) holds its non-test files to the list
	// (factFaults), and package schemaclaims holds the migrated schema to deleting none of their
	// rows by a foreign key's delete action, a trigger or a rule (DeletedTables).
	Undeleted map[string][]string
	// UnreadDeletes are the functions of the module that delete or truncate rows of a table they
	// name at run time, which the census cannot read, by the census's name of the function, each
	// with why no table it can name is one Stops limits the deletes of and the code that reason
	// reads (UnreadDelete). While Stops limits a delete, any other such statement fails its
	// package's pass (unreadDeleteFaults).
	UnreadDeletes map[string]UnreadDelete
	// Held pins what each stop holds, one line per item: "<stop>\t<item>\t<count>", where the stop
	// is "walk <name>", "route <METHOD pattern> <name>", "writer <name>", "atcall <rule>" (a rule a
	// judge names with ruleAtCallOf, which counts as reached), "notfound <name>", "returns <name>",
	// "value <name>" (an entry of ValueMethods, whose items its doc gives), "unread <kind>" (an
	// origin pin, below) or "readfirst <route>" (a read-first line, below). The item is
	// "<function> <code>", the refusals of that code the function makes in or
	// beneath the stop, a status it writes (sink.go) among them; beneath a route stop, a func
	// parameter of the stopped function runs what the route's own calls of it pass, and what every
	// call of the program passes only where the route reaches it by a call whose arguments the walk
	// does not read (a stored or a startup value). A route stop and an at-call rule hold no read's
	// not-found: the not-found stop of their function ("notfound <name>") holds the reads'
	// not-founds beneath it, once for it whatever routes stop at it or name it at-call, and
	// nothing else. A walk, a writer and a not-found stop hold a read's not-found only where it
	// reaches a writer through the stop (a function beneath the stop hands the writer the read's
	// error, or the stop's own function returns it), once for each place it is read. Other items
	// are "caller <function>", the calls of the stopped function a function makes: anywhere in the
	// program for a walk stop, in the route's walk for a route stop, and none for a writer, which is
	// called wherever a refusal is written, or for an at-call rule; "<function> tests <form>
	// <sentinel or type>", the tests of an error a function makes against a package-level error or
	// a type an error writer maps to a refusal (errors.Is, errors.As, ==, !=, a type switch's case,
	// a type assertion), for each walk or route stop that a route's walk or routeLayers' reaches
	// from the function, where what it tests maps to a code a refusal the stop holds carries, or the
	// stop holds a refusal whose code the census cannot read; or, for a Drops stop alone,
	// "<function> leaves <how> <type> <target>", each panic and each channel send of a value that
	// can hold an error in the stopped function's own body (leaves), and "<function> writes
	// <table>" or "<function> writes unread", each write beneath it and each statement there whose
	// SQL the census cannot read (writes.go). The returns of the function of
	// a Holds walk or route stop ("returns <name>") hold "<holder> returns <origin>", each origin
	// the follow reaches from an error the function returns that the census reads as a code, by the
	// function whose own body holds it, once whatever routes stop at it (stopReturns). An origin pin
	// is "unread <kind>\t<holder> <origin>\t<stops>": each origin the census reads as an unread code
	// that a function of a site stop of that code (Sites[f][""]) hands a writer, by the function
	// whose own body holds it, pinned once under its kind (Origins) with the number of such site
	// stops it reaches. A read-first line is "readfirst <route>\t<checks>\t1": the read checks the
	// READ-FIRST rule finds first on a route that sets HidesRow ("<function> <check>", " or "
	// between alternative paths), and on api.server.answerHeldKey. Later workers have independent
	// ordering obligations; their checks do not replace or extend a route's first checks.
	Held string
	// Origins are the kinds of the unread origins the origin pins hold (originKind), each with why
	// an origin of the kind carries no error a writer maps, or the refusal the judge reaches for
	// it: one reason for every pin of the kind. A kind the census holds that names no reason, and a
	// reason of a kind it holds none of, are faults. A table with no Origins pins no origin.
	Origins map[string]string
	// StatusAnswerers are the functions whose int result is the status of the code they are given:
	// a status a WritesStatus site writes off one is the refusal of that code, its first argument
	// of apicode.Code, at the status of its first int argument where the code's status is the
	// call's (sink.go). Each is named by the census's name for it, with its reason.
	StatusAnswerers map[string]string
	// StatusReaders are the functions outside the module that take the ResponseWriter and write a
	// status the census reads: by its argument, or the statuses it writes itself; by the
	// function's package path and its name there ("net/http.Error").
	StatusReaders map[string]StatusReader
	// NoStatus are the functions outside the module that take the ResponseWriter, or are methods
	// of net/http.ResponseController, and write no status, each with its reason.
	NoStatus map[string]string
	// ServeHTTP are the calls of a handler's ServeHTTP outside the module, through http.Handler or
	// on a type of another module, that write no status the census must read, by site, each with
	// its reason; any other is a status the census cannot read.
	ServeHTTP map[SiteKey]string
	// RowIndependent are the functions a route that sets HidesRow, or one of its shared workers,
	// may call before its own read check (readFirst), by the census's name for each, with why it
	// depends on no stored row: it reads the request's shape, or the caller's class and scopes; one
	// handed the http.ResponseWriter answers only a refusal. A method of the module that a call
	// outside it runs on a value it is handed (fmt.Sprint runs String) counts as called there. A
	// field ("<package>.<type>.<field>") is a flag that a condition reads, and "<function> under
	// <flag>" admits the function only in a branch whose condition holds the flag as a conjunct.
	RowIndependent map[string]string
	// WriterReads are the functions an error writer (api.handlerErrorWriters) calls that read
	// rows, by the census's name for each (WriterRead). A writer's stop holds that it answers an
	// error made elsewhere, and Census.RowIndependent admits a writer before a read check, so a
	// read beneath a writer is one neither holds: each entry's Reason says why what its function
	// reads decides no refusal and answers nothing of a row the caller may not read, wherever a
	// writer runs it. The writer's stop counts nothing in or beneath such a function
	// (Census.Held). A function reads rows where it makes a read call itself, or where a function
	// it runs reads rows outside the error writers and these functions: each one the census's
	// edge iterator reaches from it (edges.go), one it calls, one a func value it calls or passes
	// holds, a method that renders or unwraps a value (program.Rendering), one that a call outside
	// the module runs on a value it is handed among them, and a function literal it declares. The
	// census reports each call an error writer makes, in its body or a function
	// literal of it, of a function that is no error writer and reads rows; each read of a
	// writer's own; and an entry that no error writer runs, through functions that are neither,
	// as a function that reads rows.
	WriterReads map[string]WriterRead
	// JudgeStepCalls are the functions and methods judgeStep may call besides its table loop's
	// calls of a row's applies and judge and its call of the route's judge, each by the full name
	// the type checker gives it (types.Func.FullName, of the generic function where it is an
	// instance), with why it judges no layer (layers.go). An entry judgeStep does not call is a
	// fault.
	JudgeStepCalls map[string]string
	// LayerVerdicts are the fields of the answer of a row's judge (routeLayerTable) that end the
	// step, by "<package>.<type>.<field>", each with why the call stops at that layer: judgeStep's
	// loop may return after a row's judge only in a branch that the judge's error, or one of these
	// fields not nil or true, decides, since a return on any other field, as one that marks the
	// step for the layers after it, skips layers the call meets (layers_loops.go). An entry that
	// names no field of the answer of a row's judge is a fault.
	LayerVerdicts map[string]string
	// ResultOnly are the calls of the standard library that compute only their result, which the
	// walk of the capability route's writes passes (writes.go): a package by its path ("strings"),
	// a function by its package's path and its name ("fmt.Sprintf"), a type by its package's path
	// and its name ("time.Time"), whose value methods, or an interface's methods, or a call
	// through a value of a func type, it passes, a method by its type's name and its own
	// ("sync.Mutex.Lock"), a function with its constant first argument
	// ("runtime.GOMAXPROCS(0)"), and any of these in one function alone ("<function> <call>",
	// the function that makes the call as the census names it), each with its reason.
	ResultOnly map[string]string
	// ThirdParty are the functions and methods of another module than the standard library that
	// compute only their result, which the walk passes: each by its exact name, as ResultOnly
	// names a function or a method, never a package or a type, with the module and the version
	// of it the entry was read against, which go.mod must require (or replace it with), and its
	// reason.
	ThirdParty map[string]ThirdPartyRead
	// DocsReads are the methods of docs.Service the walk of the capability route's writes passes,
	// by the census's name ("docs.Service.ReadDocument"), each with why it writes nothing; it
	// reports a call of any other.
	DocsReads map[string]string
	// OutboundReads are the outbound calls the walk of the capability route's writes passes, each
	// with why it changes nothing where it goes: one outside the module by its name as ResultOnly
	// names a method ("net/http.Client.Head"), one of the module's clients by the census's name.
	OutboundReads map[string]string
	// AtCut are the functions of the module only a context that carries a cut runs, which the walk
	// of the capability route's writes passes on every walk, by the census's name with the code
	// that makes it hold: no cut reaches that route's context, though a row read the census cannot
	// tell still enters a type only a cut makes. The census reports an entry that names no
	// function of the program, and store.endRead's while the route's row declares an as-of read.
	AtCut map[string]string
	// ValueMethods are the methods of the module that the walk of the capability route's writes
	// reaches only through a value whose type the census reads from conversions alone, and does not
	// enter there (writes.go): where a call of the standard library or of pgx, or a statement,
	// runs them on a value it is handed (methodsRun, statementRuns, argumentRuns), and where a call
	// of an interface's method dispatches to them. Each is named by the census's name, with why no
	// value the capability route's walk holds is one: where each value of its type is made and
	// converted. A call that names one still enters it. Census.Held pins what each holds ("value
	// <name>"): each write beneath it and each statement there whose SQL the census cannot read, as
	// beneath a Drops stop, each call outside the module the walk does not pass there ("<function>
	// calls <call>"), each call there of the standard library or of pgx, and each statement there,
	// that runs the methods of a value it is handed ("<function> runs the methods <call> runs"),
	// whose methods the walk enters where a call of its own runs them, and each call there
	// of another entry ("<function> runs <entry>"), which its own pins hold; so a change beneath one
	// fails it until it is read again. An entry that names no method of the program, or one the
	// walk reaches through no value, is a fault.
	ValueMethods map[string]string
	// ResolutionCalls are the functions of the module the caller resolution calls that the walk
	// passes and does not enter only where the walk from the capability route's handler reaches
	// the call, never a judge, each by the census's name with its reason.
	ResolutionCalls map[string]string
	// Calls are the calls of a method or a func value of a field of package api's Deps the walk
	// of the capability route's writes passes, by site (the form the method's or the field's
	// name, the ordinal among the function's Deps calls of that form), each with its reason.
	Calls map[SiteKey]Call
	// Seams are the test seams, each a func-typed variable or field that no non-test file of its
	// package stores, by the census's name ("api.lockHook", "docs.Service.hook"), each with its
	// reason: a call through one calls nothing on every walk, and a call through any other such
	// variable or field the walks cannot follow (unread.go).
	Seams map[string]string
	// BatchCallbacks are the func-typed fields that hold the callbacks of a batch's queued
	// statements, by the census's name ("store.cutStatement.fn"), each with why a callback stored
	// there runs only in the batch whose own queue call stored it. A walk follows such a callback
	// where the queue call that passes it runs, as an argument and as a literal of the function
	// that declares it, so a call through the field runs nothing more on any walk; the follow of an
	// error still reads every function stored there. An entry that names no field a call of the
	// program runs through is a fault.
	BatchCallbacks map[string]string
	// DepsFields are the func-typed fields whose functions main wires in, by the census's name: a
	// field of package api's Deps that only the copy from DepsInput stores
	// ("api.Deps.ResolveWriteDestinations"), and an exported field of another package of api's
	// closure ("ciphertoken.Options.Address"), each with what the write does with the field's error
	// and results, checked against main's implementation: a call through one runs what the closure's
	// non-test files store there, and nothing where they store nothing, on the walks of the rules
	// (storedFuncs); main's stores are pinned (MainHashes), the server's pass reports no write of
	// main's there, and a field of that shape the table does not name reports.
	DepsFields map[string]string
	// MainHashes pins, for each entry of DepsFields, main's functions that store the field
	// (cmd/dispatch; for a Deps field, DepsInput's field of its name), by the hash of their text
	// (mainStoresHash), "" where no function of main stores it: the pass of cmd/dispatch reports an
	// entry whose functions hash otherwise, so a change to what main wires in is read again against
	// the entry's reason.
	MainHashes map[string]string
	// DepsReads pins, for each entry of DepsFields, what main's implementation of the field reads:
	// by the census's name of each declared function beneath what main stores there (its calls,
	// what they store, pass and hook, and its literals, but not the implementations of another
	// module's interface a call runs, such as the ServeHTTP of an http.Handler the code is handed,
	// which are its caller's code) that reads rows, itself or beneath, the hash of its own code,
	// which no build tag of another file changes (builtCode.ownCode), leaving out the test helper
	// packages (a name ending "test"), which only tests link. Package api's walks stop at the field, so an
	// entry's reason, and a reason that leans on it (a WriterRead's among them), reads that code;
	// the pass of cmd/dispatch reports an entry whose functions hash otherwise, or that misses a
	// function or pins one that reads nothing, so a change to a statement main's implementation
	// runs fails the entry until it is read again.
	DepsReads map[string]map[string]string
	// Implementers are, for an interface of the module whose values an assertion of any or of
	// error makes, or whose values only main makes (each one the program cannot list from package
	// api's pass), by its name ("events.ownerLastSeqPayload"), the types of the module ("<package
	// name>.<type>") whose method of it runs something a rule reads. Package api's pass reads a
	// call of the interface's method as running those, each of which its own program must hold,
	// and the walk of the capability route's writes reads a value of each as one main makes; the
	// pass of cmd/dispatch, which holds the server's whole program, reports a type that the list
	// misses and one it names that is no such type there.
	Implementers map[string][]string
	// Packages is the import path a census name means by each package name that more than one
	// package of package api's program carries ("store": the server's store package): a name
	// that begins with it ("store.bindBatch") names a member of that package alone, and the
	// census names a function of each other package of that name by its import path. Every
	// pass matches an entry to its own package by its path, so an entry of another package of
	// the same name is never this package's. Package api's pass reports a name its program's
	// packages share that the map does not give a path for, and a path the map gives that is no
	// package of that name in the program.
	Packages map[string]string
	// RequestScoped are the types of the module whose values only the run that makes one holds (a
	// request, a background pass, a startup step), by the census's name ("docs.Ledger"), each with
	// why: where every value is made, and that none is kept past its run. A function a setter's
	// parameter stores into a field of such a type runs only on the walks that run the call that
	// hands it over (run.callees, walk.storedFor); a store into any other value, a field of another
	// type or a package-level variable, is entered at every call through it, on every walk. Every
	// package's pass reports a place a value of such a type can outlive its run (scopedEscapes), and
	// an entry that names no type of its package.
	RequestScoped map[string]string
	// RequestStrips are the functions that answer the context they are handed with nil under a
	// context key of RequestScoped, by the census's name ("store.WithoutRequestWriteCommit"), each
	// with that key. Work that a runner can run for a request other than the one whose code hands
	// it over must not commit under that request's steps. So the test pass of package api reports,
	// in each function of the module on the walk of a route whose own path calls a setter of such a
	// key (its handler, routeLayers where the route admits its installers, and the steps the
	// setters' callers install, following go statements too, each walked forward and back on the
	// census's one edge iterator; the setters' callers are the census's own list,
	// scopedSetterFaults'), each function value that a go statement starts, that is handed to
	// singleflight.Group's Do or DoChan, handed to sync.Once.Do on a value that is not the
	// function's own, sent on a channel, or stored in anything but the function's own (a local, a
	// field of a struct value a local holds, or a field of a value of a type RequestScoped names),
	// where the value hands a context on to anything but one of these functions. A runner is
	// matched by its types.Func, called as a method or as a method expression, and the value by the
	// type of the parameter it is handed to. Each package of the module finds its own such values
	// and hands them to package api's pass as a fact (sharedWorkFaults), which reads those of the
	// packages on such a walk; a package that imports api, and cmd/dispatch, is on no walk that pass
	// reads.
	// A context is a context.Context, an *http.Request, or a struct, or a pointer to one, that
	// holds either in a field or in a field of a struct value it holds.
	// The value hands one on where a function literal it holds captures one, where a go statement
	// hands its function one, as an argument, as a result of a call whose results its arguments
	// spread, or as the receiver (the first argument of a method expression), that no such
	// function has taken the steps off, and where a method value's receiver is one. The census
	// follows each use through field reads, context derivations and calls of its package's own
	// functions and methods: a comparison, a method context.Context or net/http.Request declares
	// whose result holds none, a method whose receiver holds none, and a read of a field that holds
	// none hand nothing on, and any other use, such as a return, a store, a method of another
	// package on a value that holds a context, or a call of a function of another package, does. A
	// function value the census cannot follow to function literals, or to a function or method
	// whose code it reads (a parameter, a field, a call's result, a result of a spread call, a
	// method value of an interface, a range variable), and a runner's method taken as a value, are
	// faults too. A literal held by a local counts, and so does one in a composite literal, an
	// append or a sync.OnceFunc, OnceValue or OnceValues; a value of another type, such as a
	// pointer to a struct with function fields, is followed through those alone and held to
	// nothing elsewhere.
	// The pass of the package that declares a key reports an entry of it that names no
	// function of that package, one with a return that is not context.WithValue of its parameter,
	// the key and nil, wrapped only in context.WithValue of a key of another named type or in
	// another entry's call, and one that hands its parameter anywhere else.
	RequestStrips map[string]string
	// UnsharedWork names, by the census's name of a function ("store.bindBatch"), why the work
	// that function starts with a go statement, or hands on as a function value, reaches no
	// request but the one that runs it, read against the function's code, and pins that code
	// (CarryEntry, declarationHash). An entry silences each fault of RequestStrips in its
	// function, a go statement's and a handed value's alike, that package api's pass finds on
	// the walk of a route that installs a request's steps, while the function's code hashes to
	// its pin. A pin that no longer matches is a fault, and so is an entry of a function with no
	// such fault on such a walk, an entry that names no function among them.
	UnsharedWork map[string]CarryEntry
	// Unfollowed are the functions of the program in which a static walk (the read order's, the
	// installers', their callers') meets a call it cannot follow, by the census's name, each with
	// what such a call can run and where every walk enters that code all the same (a literal of a
	// function the walk meets), and the hash of the function's code (CarryEntry). An entry
	// settles those faults while the code hashes to its pin; a pin that no longer matches is a
	// fault, and so is an entry of a function in which no static walk meets such a call.
	Unfollowed map[string]CarryEntry
	// Renderings are the methods that render or unwrap a value (program.Rendering) and reach a
	// code, which the judges' and the routes' walks leave out, by the census's name, each with
	// why no refusal comes of the code, and the hash of the method's code. Any other such method
	// is a fault, as is a pin that no longer matches and an entry of a method that reaches none.
	Renderings map[string]CarryEntry
	// Admission is why the walk of routeLayers that answers a covered route whose declaration
	// names no controller rule leaves out routeLayers' installers (Admission).
	Admission Admission
	// Resolution is the caller resolution's list of writes: each statement site the walk from the
	// capability route's handler admits, but no judge reaches, with the table and the columns
	// its write writes, or no table for a statement that writes none, and each lock, notify,
	// locking function and transaction control its text takes. A text that calls a function
	// provenCall cannot prove passes under no entry.
	Resolution []ResolutionWrite
	// Triggers name what the migrations leave that runs where a write of a table an entry of
	// Resolution writes runs, which the entry's table and columns do not show (Trigger): a
	// trigger on such a table, or on a partition or an inheritance child of one at any depth, that
	// can fire on an entry's write, "trigger <table>.<trigger>" (a trigger for each statement, an
	// insert or a delete trigger, or an update trigger with no OF list or whose OF list names a
	// column the entry writes); a rule on such a table, whatever it does, "rule <table>.<rule>";
	// and a partition or an inheritance child of such a table or of another such child, which
	// takes the writes its rows match, "child <table> of <parent>". A test of the migrations holds
	// each of these to an entry here, each entry to one of these, and each entry's Code to what
	// its reason reads.
	Triggers map[string]Trigger
	// BuiltReads are the statements the walk of the capability route's writes meets whose SQL is
	// built at run time, by site (the statement method's name, the ordinal among the function's
	// statements of that name), each with the hash of the code that builds its text, as a
	// built-statement stop pins it, and why every text it builds only reads.
	BuiltReads map[SiteKey]BuiltRead
	// ParamSent are the functions the walk of the capability route's writes meets that send, through
	// a func value they hand another function of the module, a statement whose SQL the program
	// summary keeps no text of (OutsideCall.Via), by the census's name for the sending function,
	// each with the hash of the code that builds and sends those statements and why each one
	// writes nothing another transaction reads.
	ParamSent map[string]ParamSent
	// Views are the views the migrations create, each with each call of its query, and of each
	// view it reads, that provenCall cannot prove: a statement that names one runs those calls,
	// which its text does not show (writesWalk.throughViews).
	Views map[string][]string
	// ReadFunctions are the functions the migrations create that the census proves change nothing
	// outside the statement that calls them: written in SQL, their body only reads, and each
	// function it calls is proven, a built-in readOnlyBuiltins names or one of these
	// (readOnlyFunctions). provenCall passes a call of one by its name alone or in public.
	ReadFunctions []string
	// CheckLayers are the rows of routeLayerTable that wrap the capability route's request, each
	// by its wrap function's census name ("api.server.drainBeforeAnswer"), which a test of package
	// api holds to the rows whose applies holds for the mounted route. The walk of the
	// capability route's writes admits the types these rows' wrappers convert, and no other row's.
	CheckLayers []string
	// Mappings are the 4xx mappings of an error declared outside the module: each one an error
	// writer (writeHandlerError and the forwarding writers, readMappings) makes of such a type or
	// package-level variable, by the function whose branch maps it, the error and the code; and
	// each unique violation (23505) a function on a route's walk answers with a refusal, by the
	// function, the constraint its test names and the code. A mapping the census reads that no
	// entry names is a fault at its branch, and so is a 23505 test that names no constraint, since
	// it admits every unique index behind the statements the error comes from; an entry that names
	// no mapping the census reads is a fault too.
	Mappings []Mapping
	// NotFoundReads are the functions whose value use of pgx.ErrNoRows is the not-found of a read
	// of one row, that read's own as a pgx read's is, by the census's name for each, with its
	// reason. Any other value use of pgx.ErrNoRows (a return, an assignment, an argument, a %w
	// operand, a composite literal's element; not a comparison or an errors.Is target), or of a
	// package-level error of the module whose initializer holds a mapped error, is a refusal of
	// its function, of the code the writers answer pgx.ErrNoRows with. An entry whose function
	// makes no such use is a fault.
	NotFoundReads map[string]string
	// CarryHelpers are the carry helpers of the judges' walks (carry.go), each with its reason and
	// the code it pins (CarryEntry): a function, or "<function>.<local>" for a local of a declared
	// function of package api bound once to a function literal, that a judge hands an error or an
	// at-call to and whose result it carries, as it would carry the error. Each return statement
	// of a helper's own body answers the parameter itself in its error position, or a
	// ruleAtCallOf(...), deniedStep(...), inputRefusedStep(...), atCallStep(...) or
	// unreadableTargetStep() in its first, or is a clause Translations names; any other is a fault.
	CarryHelpers map[string]CarryEntry
	// Translations are the clauses of a function on a judge's walk that test an error or an
	// at-call and answer something else for it, which a judge carries as that answer (judgeStep's
	// errStepTargetUnreadable to unreadableTargetStep()): by site, the form the clause's
	// condition as the source writes it ("else" and "default" for those), the ordinal among the
	// function's clauses of that condition; and the calls whose result no form carries that the
	// judge keeps so on purpose (a held at-call a closure returns later), by the call's site, the
	// form the function the call names; each with its reason, the later call that reason leaves a
	// dropped error to, and the code of its function (Translation).
	Translations map[SiteKey]Translation
	// Joins are the errors.Join calls a judge's walk carries an error through, by site (the form
	// "errors.Join"), each with why a join of two refusals cannot answer the other's code there,
	// and the code it pins (CarryEntry).
	Joins map[SiteKey]CarryEntry
	// Results are the calls on a judge's walk whose result reaches an error, an error type,
	// apicode.Code or *ruleAtCall through a part of it, or is an interface other than error that
	// an error can be the value of (any), by site (the form the function the call names, or its
	// function expression), each with how the judge carries that part and the code of its
	// function (ResultCarry).
	Results map[SiteKey]ResultCarry
	// Contexts are the functions on a judge's walk that return a context.Context they derive with
	// a cause or a value, each with why that context carries no refusal, and the code it pins
	// (CarryEntry).
	Contexts map[string]CarryEntry
	// Rewrites are the defer statements on a judge's walk that change a result after a return
	// statement and change no answer, by site (the form of the deferred call, as Results names
	// one, and its ordinal among the function's defer statements of that form), each with why,
	// and the code it pins (CarryEntry).
	Rewrites map[SiteKey]CarryEntry
}

// Translation is an entry of Census.Translations. Reason says why the judge carries the site's
// answer as it does. Later, where the reason leaves the error the site drops to a later call that
// the entry's function's caller makes, names that call's function: in each function on a judge's
// walk, each call of the entry's function that carries is followed, as the next call, by a call
// of Later with the same arguments, in the block that holds it or one that holds that block and
// outside any branch, with no write of an operand between, whose result the function carries,
// at once or held to a check further on (carry_entries.go). Where a write sends between its two
// calls a statement that writes a table a statement of Later reads, or makes a call or sends a
// statement the census cannot read, the next call instead answers Later at call time
// (laterAtCall). Code pins the hash of the entry's function's code (declarationHash; a literal's
// own code, checker.literalCode), so an edit of the code the reason reads fails the entry until it
// is read again. Holds, for an entry that names a Later, pins by name the code of each other
// function the reason reads: each function that makes a call of the entry's function and then a
// call of Later, on a judge's walk or on a route's write walk, each function a judge's next call
// runs that answers Later at call time, which must answer it wherever the write makes the call of
// Later, and each module function such a function of the write hands, between the two, a value
// that can share memory with Later's operands, at any depth (writeHolds).
// A reason whose function goes on to answer the error itself names no Later: that answer is the
// function's own code, which Code holds.
type Translation struct {
	Reason, Later, Code string
	Holds               map[string]string
}

// ResultCarry is an entry of Census.Results: Reason, how the judge carries the part of the call's
// result that can hold a refusal, and Code, the hash of the entry's function's code, which it
// pins as a Translation does.
type ResultCarry struct {
	Reason, Code string
}

// CarryEntry is an entry of Census.CarryHelpers, Joins, Contexts, Rewrites or UnsharedWork:
// Reason, why the entry holds, and Code, the hash of the code of the entry's function that the
// reason reads, which it pins as a Translation does: a helper's own function or literal, the
// function that holds a site, and the function whose work UnsharedWork names.
type CarryEntry struct {
	Reason, Code string
}

// WriterRead is an entry of Census.WriterReads: Reason, why the entry holds; Code, the hash of
// the code of the entry's function, which it pins as a CarryEntry does; and Beneath, the hash of
// the code of each function beneath it that its reason rests on, by the census's name for each:
// each function that the entry's function runs, as Census.WriterReads reads a run, and that
// reads rows, by the declared function that holds it where it is a function literal. That run
// goes past no error writer, no other entry and no call of a method of a type that
// program.DatabaseReceivers names, which is the read itself. The census reports such a function
// that Beneath does not pin, or pins with a hash its code no longer has, and a pin of any other
// function, so an edit of a function beneath the entry fails the entry as an edit of its own
// code does.
type WriterRead struct {
	Reason, Code string
	Beneath      map[string]string
}

// Mapping is a named mapping (Census.Mappings): In, the function whose branch maps, by the
// census's name for it; Err, the error it maps, "<path>.<name>" of the type or the variable;
// Constraint, the constraint a unique violation's test names, empty for any other mapping; Code,
// the code it answers, by its /api/v2 name; and the reason: what makes the error, and why the
// capability check's answer holds where the write meets it.
type Mapping struct {
	In, Err, Constraint, Code, Reason string
}

// BuiltRead is a statement whose SQL is built at run time that the walk of the capability route's
// writes passes (Census.BuiltReads): Code, the hash of the code that builds its text, and the
// reason. It holds only while the walk cannot read the text, the code still hashes to Code, no
// string literal of that code reads as a write, a lock or a transaction's begin or end, and each
// text the code builds, each part built at run time standing as one token, passes as a statement
// the walk reads does.
//
// Where the text takes a leaf no hash holds, the entry names each such leaf in Leaves, as the
// census words it, and the reason says why the text is a read whatever the leaf holds: the census
// reads the text the leaf stands in as one token, and the code behind it, its string literals one
// by one, for a write, a lock or a transaction's begin or end alone, so what that code calls rests
// on the reason, which Code pins. Code then also holds the code of each function of Functions,
// which builds the text behind those leaves, and the entry holds only while no non-test file of
// the program calls, or takes as a value, any function of Uncalled. Functions and Uncalled name
// functions as program.TextName does.
type BuiltRead struct {
	Code, Reason string
	Functions    []string
	Leaves       []string
	Uncalled     []string
}

// ParamSent is how the walk of the capability route's writes passes the statements a function
// sends through a func value it hands on, which no summary keeps a text of (Census.ParamSent):
// Code, the hash of the code of the sending function and of each function and declaration of
// Functions, named as program.TextName does, which build or send those statements; and the
// reason, read from that code. It holds only while that code still hashes to Code, and only for
// the sending function's own such statements.
type ParamSent struct {
	Code, Reason string
	Functions    []string
}

// ThirdPartyRead is a function or a method of another module that computes only its result
// (Census.ThirdParty): the module, the version of it the reason was read against, and the reason;
// or one that calls back into the module, whose Followed are the implementations of the module
// main hands it, by the census's name, and whose FollowedInterfaces are the interfaces of its own
// module ("<path>.<name>") through which it calls whatever the module registers with it: the
// walk enters, at its call, each Followed and each method of each type of the module that
// implements a FollowedInterfaces interface.
type ThirdPartyRead struct {
	Module, Version, Reason string
	Followed                []string
	FollowedInterfaces      []string
}

// StatusReader is how a function outside the module that takes the ResponseWriter reads the
// status it writes: its argument at Argument (-1 for none), and each status of Statuses, which it
// writes itself.
type StatusReader struct {
	Argument int
	Statuses []int
	Reason   string
}

// SiteKey names one site of a function: the function by the census's name for it, the form (for a
// ServeHTTP call, "ServeHTTP"), and the site's ordinal among that function's sites of that form,
// counted from 1.
type SiteKey struct {
	Function, Form string
	Ordinal        int
}

// Call is how the walk of the capability route's writes passes a call of a Deps field: as a read,
// or followed into Followed, the implementations main wires in, by the census's name for each,
// which must each be in package api's closure for the entry to hold.
type Call struct {
	Read     bool
	Followed []string
	Reason   string
}

// ResolutionWrite is one statement site of the caller resolution's list (Census.Resolution): the
// table and the columns, sorted, its write writes, or no table for a statement that writes none;
// and Takes, sorted, what its text takes beside: each locking clause, lock or notify statement and
// transaction control by its words ("for update", "notify", "commit"), and each call of a function
// of lockingFunctions by its name, with the schema the text names it in ("public.owner_lock"), as
// often as the text takes it. An entry admits a text only where its table, its columns and its
// Takes are all the text's.
type ResolutionWrite struct {
	Site    SiteKey
	Table   string
	Columns []string
	Takes   []string
}

// Trigger is an entry of Census.Triggers: Reason, what the trigger, the rule or the child table
// does where a write of the entry's table runs it, read against its SQL, and why a caller's
// resolution may do that; Code, the hash of what the reason reads: the statements that make it,
// a trigger's or a rule's enabled mode, and that of a trigger's copy on each partition of its
// table, where an alter left it in another than a create gives, each definition of a trigger's
// function the migrations leave, and the table and columns of each entry of Census.Resolution of
// each table it runs on, so a change to any fails the entry until it is read again.
type Trigger struct {
	Reason, Code string
}

// WalkStop is a walk stop, why the census counts nothing in or beneath its function, and what
// its reason claims of the refusals beneath it (Kind).
//
// UnreadWrites, set for a Drops stop whose reason names what it writes, pins by name the code of
// each function whose item beneath the stop is "<function> writes unread" (Census.Held), a write
// whose relation the census cannot read, as where a part of its text is built at run time: the
// reason's word for what such a write writes rests on that code alone. Each pin is the hash of
// the function's code and of the code that builds each statement its QueryRows build at run time
// (builtCode.siteCode), or a literal's own code (checker.literalCode). A stop that sets it pins
// each such function and no other, so an edit of one fails the stop until its reason is read
// again against the code.
type WalkStop struct {
	Reason       string
	Kind         Kind
	UnreadWrites map[string]string
}

// Kind is what the reason of a walk or a route stop claims of the refusals beneath it. Each walk
// stop and each route stop has one.
type Kind int

const (
	// Drops is a stop whose reason is that a refusal beneath it never reaches the call's answer,
	// since a function logs it, records it or drops it and answers on. It holds only while its
	// function's signature can carry no error out (drops), and pins what Census.Held pins for it.
	Drops Kind = iota + 1
	// Holds is a stop whose reason is that no input of a step and no row a write of this server
	// stores can make the refusals Census.Held pins for it refuse.
	Holds
)

// SiteStop is a site stop: how many refusals of its code its function makes, and why the census
// counts none of them. Code, where set, pins the hash of the function's code and of the code that
// builds each statement its QueryRows build at run time (builtCode.siteCode), for a stop whose
// reason leans on how those statements are built, so an edit of that code fails the stop until it
// is read again; a stop keyed by a function literal pins the literal's own code there
// (checker.literalCode), since a literal's name is its place, which an edit can move another
// literal to. Insert names the table such a statement inserts into, whose triggers and rules the
// reason leans on (OneRowInsertTables), and Upsert marks one whose INSERT updates the row it
// conflicts on (ON CONFLICT DO UPDATE), where the table's update triggers and rules can drop the
// row too (OneRowUpsertTables).
type SiteStop struct {
	Count        int
	Reason       string
	Code, Insert string
	Upsert       bool
}

// OneRowStop is a one-row stop: why its statement answers one row, and, for an INSERT, the table
// the statement inserts into (Insert), whose triggers and rules the reason leans on
// (OneRowInsertTables).
type OneRowStop struct {
	Reason, Insert string
}

// SameReadStop is a same-read stop: Earlier, each earlier read by its function, with the hash of
// the statement the stop matches the later read's by (its constant's, or the built-statement
// hash of one built at run time), or "" where it matches by the read function itself; and why an
// earlier read finding the row means the later one finds it, which, where the statements
// differ, shows that the earlier one's condition implies the later one's. A foreign-key stop's
// earlier read reads the row that references this one, and ForeignKeys are the foreign keys that
// keep this row while that one stands, which the key flows along from that read to this one;
// package schemaclaims holds the migrated schema to them (ForeignKeys). Code pins, for a stop
// keyed by a function literal and for no other, the literal's own code (checker.literalCode), as a
// site stop's does.
type SameReadStop struct {
	Earlier     map[string]string
	ForeignKeys []ForeignKey
	Reason      string
	Code        string
}

// ForeignKey is a foreign key a stop rests on: Constraint, its name, from Column,
// "<table>.<column>", to Key, "<table>.<column>", validated, with NO ACTION or RESTRICT on delete
// and checked at once, not deferred. Nullable is set where the column may be null and the code
// reads the key only on its non-null branch.
type ForeignKey struct {
	Constraint, Column, Key string
	Nullable                bool
}

// RouteStop is a stop of the census at a (route, entry) or (route, rule) pair, whose Kind says what
// its reason claims, and whose UnreadWrites pins what a walk stop's does. Facts are the facts of the
// code and of the schema its reason leans on. It names no function literal, whose code no pin of it
// holds (literalStops).
type RouteStop struct {
	Reason       string
	Kind         Kind
	Facts        Facts
	UnreadWrites map[string]string
}

// Callback is an entry of Census.Callbacks: Arg, the index of the callback among the outside call's
// arguments, Param, the index of the callback's func parameter the outside function supplies, Runs,
// the functions of the module a call of that parameter runs, and Reason. Code pins, by each function
// literal Runs names, the literal's code (checker.literalCode), since a literal's name is its place,
// which an edit can move another literal to.
type Callback struct {
	Arg, Param int
	Runs       []string
	Reason     string
	Code       map[string]string
}

// Admission is the entry under which the walk of routeLayers that answers a covered route whose
// declaration names no controller rule does not enter routeLayers' installers. An installer is a
// function routeLayers' walk enters that calls a setter whose parameter a key of
// Census.RequestScoped stores. A route names the rule where its OAuthAlternative, or the
// Alternative of one of its Authorities, is package api's constant controllerRule; a route whose
// declaration the census cannot read so counts as naming it: a value that is no constant, an
// authority list that is no literal the census can follow, or a package-level variable it follows
// that a function assigns. Every route counts as naming it where package api declares no constant
// controllerRule, or one that holds its type's zero value, which a declaration names by leaving
// the field out (admittingRoutes). Reason says why an installer installs nothing for a route that
// names no controller rule. Code pins, by the census's name, the hash of the code of each function
// that reason reads (program.TextFunc.Code): the gates that decide the admission, the functions
// that copy a route's alternatives from its declaration, each installer, and each declared
// function whose code calls an installer on routeLayers' walk. The walk leaves out only the
// installers Code pins. A pin whose code now hashes otherwise, a pin of a function the program
// does not hold, an installer, or a function that calls one on routeLayers' walk, that Code does
// not pin, and a controllerRule of its type's zero value, are faults.
type Admission struct {
	Reason string
	Code   map[string]string
}

// Stops is the census of the server's routes.
var Stops = Census{
	Walk:            walkStops,
	Sites:           siteStops,
	OneRow:          oneRowStops,
	Built:           builtStops,
	SameRead:        sameReadStops,
	Routes:          routeStops,
	AtCalls:         atCalls,
	AtCallReasons:   atCallReasons,
	Callbacks:       callbacks,
	Undeleted:       undeletedTables,
	UnreadDeletes:   unreadDeletes,
	Held:            stopsHeld,
	Origins:         unreadOrigins,
	RowIndependent:  rowIndependent,
	WriterReads:     writerReads,
	JudgeStepCalls:  judgeStepCalls,
	LayerVerdicts:   layerVerdicts,
	StatusAnswerers: statusAnswerers,
	StatusReaders:   statusReaders,
	NoStatus:        noStatus,
	ServeHTTP:       serveHTTP,
	ResultOnly:      resultOnly,
	ThirdParty:      thirdParty,
	Calls:           depsCalls,
	Resolution:      resolutionWrites,
	Triggers:        resolutionTriggers,
	OutboundReads:   outboundReads,
	AtCut:           atCut,
	ValueMethods:    valueMethods,
	ResolutionCalls: resolutionCalls,
	BuiltReads:      builtReads,
	ParamSent:       paramSent,
	Views:           viewCalls,
	ReadFunctions:   readOnlyFunctions,
	CheckLayers: []string{
		"api.server.drainBeforeAnswer", "api.server.varyOnDisplayTreesLayer", "api.server.refuseLimitedToken", "api.server.asOfGate",
		"api.server.readV2QueryLayer", "api.server.refuseUnstorableParametersLayer", "api.server.resolveIDPrefixes", "api.server.withinSeenTarget",
		"api.server.refuseChangedLoginLayer", "api.server.writeNeedsASignedInPerson", "api.server.withinSessionScope",
		"api.server.holdToSight",
		"api.server.withinProjectScope", "api.server.gateDelegatedWriteLayer", "api.server.withinGoingRunLayer", "api.server.readV2BodyLayer",
		"api.server.gateCredentialCreationStates", "api.server.gateApproveOnlyStates", "api.server.gateV2Authorities",
		"api.server.readV2UploadLayer", "api.server.withinSeenDocument", "api.server.reportsContextEndLayer",
	},
	Seams:          testSeams,
	BatchCallbacks: batchCallbacks,
	RequestScoped:  requestScoped,
	RequestStrips:  requestStrips,
	UnsharedWork:   unsharedWork,
	Unfollowed:     unfollowedCalls,
	Renderings:     renderings,
	Admission:      admission,
	NotFoundReads:  notFoundReads,
	Mappings:       mappings,
	CarryHelpers:   carryHelpers,
	Translations:   carryTranslations,
	Results:        carryResults,
	Rewrites:       carryRewrites,
	Contexts:       carryContexts,
	DepsFields:     depsFields,
	MainHashes:     mainHashes,
	DepsReads:      depsReads,
	Implementers:   implementers,
	Packages:       censusPackages,
}

//go:embed stops_held.txt
var stopsHeld string

// OneRowInsertTables are the tables of the INSERT statements whose stops claim they answer one
// row, sorted: the one-row stops' and the site stops' that name a table (OneRowStop.Insert,
// SiteStop.Insert). Those reasons hold only while no trigger or rule of these tables can drop the
// inserted row.
func OneRowInsertTables() []string {
	return Stops.insertTables(false)
}

// OneRowUpsertTables are the tables of OneRowInsertTables whose stopped INSERT updates the row it
// conflicts on (SiteStop.Upsert), sorted: on a conflict the table's BEFORE UPDATE triggers and
// its UPDATE rules run, and one of them can drop the row the statement returns.
func OneRowUpsertTables() []string {
	return Stops.insertTables(true)
}

// ForeignKeys are the foreign keys the same-read stops and the route stops of Stops rest on
// (SameReadStop.ForeignKeys, Facts.ForeignKeys), each once, sorted, which package schemaclaims
// holds the migrated schema to.
func ForeignKeys() []ForeignKey {
	var keys []ForeignKey
	add := func(named []ForeignKey) {
		for _, key := range named {
			if !slices.Contains(keys, key) {
				keys = append(keys, key)
			}
		}
	}
	for _, statements := range Stops.SameRead {
		for _, stop := range statements {
			add(stop.ForeignKeys)
		}
	}
	for _, stops := range Stops.Routes {
		for _, stop := range stops {
			add(stop.Facts.ForeignKeys)
		}
	}
	slices.SortFunc(keys, func(x, y ForeignKey) int {
		return cmp.Or(strings.Compare(x.Column, y.Column), strings.Compare(x.Key, y.Key))
	})
	return keys
}

func (census Census) means(name, path string) bool {
	pkg, _, _ := strings.Cut(name, ".")
	held, named := census.Packages[pkg]
	return !named || held == path
}

func (census Census) insertTables(upserts bool) []string {
	var tables []string
	for _, statements := range census.OneRow {
		for _, stop := range statements {
			if !upserts {
				tables = append(tables, stop.Insert)
			}
		}
	}
	for _, codes := range census.Sites {
		for _, stop := range codes {
			if !upserts || stop.Upsert {
				tables = append(tables, stop.Insert)
			}
		}
	}
	slices.Sort(tables)
	return slices.DeleteFunc(slices.Compact(tables), func(table string) bool { return table == "" })
}
