package capabilitycensus

import (
	"cmp"
	_ "embed"
	"maps"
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
	// Sites are the refusals the census does not count, by the function that makes them and their
	// code; an access predicate's not-found is keyed by the predicate's name, and a function that
	// resolves a path value by "" for each code it makes. A stop holds only as many refusals of its
	// code as it counts, each one whose code the function's own body names: a refusal whose code a
	// parameter brings is counted as any other.
	Sites map[string]map[string]SiteStop
	// Literals are the site stops at the refusals of a code that one function literal makes, named
	// by the function that declares it and the code, since a literal's name holds its line.
	Literals []LiteralStop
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
	// Callbacks are, by a function outside the module ("<import path>.<name>", a method as
	// "<type>.<method>"), the func parameter it hands the callback a call of it passes (Arg, the
	// callback's index among the call's arguments; Param, that parameter's index in the callback),
	// with the functions of the module a call of that parameter runs, by the census's name, and why
	// it runs those alone. The walks read each call of the parameter in a function literal passed
	// there as running them; an entry naming a function the program does not hold is a fault.
	Callbacks map[string]Callback
	// Undeleted are the tables no statement of the module deletes a row of, each with the stops
	// ("route <METHOD> <pattern> <function>") and the verdict-matrix states ("state <key>") whose
	// reasons lean on that, as a later read of a row an earlier read found cannot miss it: every
	// package's pass holds its non-test files to the list (factFaults), and package schemaclaims
	// holds the migrated schema to deleting none of their rows by a foreign key's delete action, a
	// trigger or a rule (DeletedTables).
	Undeleted map[string][]string
	// UnreadDeletes are the functions of the module that delete or truncate rows of a table they
	// name at run time, which the census cannot read, by the census's name of the function, each
	// with why no table it can name is one Stops limits the deletes of and the code that reason
	// reads (UnreadDelete). While Stops limits a delete, any other such statement fails its
	// package's pass (unreadDeleteFaults).
	UnreadDeletes map[string]UnreadDelete
	// Held pins what each stop holds, one line per item: "<stop>\t<item>\t<count>", where the stop
	// is "walk <name>", "route <METHOD pattern> <name>", "writer <name>", "atcall <rule>" (a rule a
	// judge names with ruleAtCallOf, which counts as reached), "notfound <name>" or "returns
	// <name>". The item is "<function> <code>", the refusals of that code the function makes in or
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
	// between two), and on api.server.answerHeldKey.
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
	// RowIndependent are the functions a route that sets HidesRow may call before its read
	// check (readFirst), by the census's name for each, with why it depends on no stored row: it
	// reads the request's shape, or the caller's class and scopes; one handed the
	// http.ResponseWriter answers only a refusal. A field ("<package>.<type>.<field>") is a flag
	// that a condition reads, and "<function> under <flag>" admits the function only in a branch
	// whose condition holds the flag as a conjunct.
	RowIndependent map[string]string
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
	// enter there (writes.go): where a call of the standard library runs them on a value it is
	// handed (methodsRun), and where a call of an interface's method dispatches to them. Each is
	// named by the census's name, with why no value the capability route's walk holds is one: where
	// each value of its type is made and converted. A call that names one still enters it.
	// Census.Held pins what each holds ("value <name>"): each write beneath it and each statement
	// there whose SQL the census cannot read, as beneath a Drops stop, each call outside the module
	// the walk does not pass there ("<function> calls <call>"), each call there of the standard
	// library that runs the methods of a value it is handed ("<function> runs the methods <call>
	// runs"), whose methods the walk enters where a call of its own runs them, and each call there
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
	// Implementers are, for an interface of the module whose values an assertion of any or of
	// error makes, or whose values only main makes (each one the program cannot list from package
	// api's pass), by its name ("events.ownerLastSeqPayload"), the types of the module ("<package
	// name>.<type>") whose method of it runs something a rule reads. Package api's pass reads a
	// call of the interface's method as running those, each of which its own program must hold,
	// and the walk of the capability route's writes reads a value of each as one main makes; the
	// pass of cmd/dispatch, which holds the server's whole program, reports a type that the list
	// misses and one it names that is no such type there.
	Implementers map[string][]string
	// RequestScoped are the types of the module whose values only the run that makes one holds (a
	// request, a background pass, a startup step), by the census's name ("docs.Ledger"), each with
	// why: where every value is made, and that none is kept past its run. A function a setter's
	// parameter stores into a field of such a type runs only on the walks that run the call that
	// hands it over (run.callees, walk.storedFor); a store into any other value, a field of another
	// type or a package-level variable, is entered at every call through it, on every walk. Every
	// package's pass reports a place a value of such a type can outlive its run (scopedEscapes), and
	// an entry that names no type of its package.
	RequestScoped map[string]string
	// Resolution is the caller resolution's list of writes: each statement site the walk from the
	// capability route's handler admits, but no judge reaches, with the table and the columns
	// its write writes, or no table for a statement that writes none.
	Resolution []ResolutionWrite
	// BuiltReads are the statements the walk of the capability route's writes meets whose SQL is
	// built at run time, by site (the statement method's name, the ordinal among the function's
	// statements of that name), each with the hash of the code that builds its text, as a
	// built-statement stop pins it, and why every text it builds only reads.
	BuiltReads map[SiteKey]BuiltRead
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
	// CarryHelpers are the carry helpers of the judges' walks (carry.go), each with its reason: a
	// function, or "<function>.<local>" for a local of a declared function of package api bound
	// once to a function literal, that a judge hands an error or an at-call to and whose result
	// it carries, as it would carry the error. Each return statement of a helper's own body
	// answers the parameter itself in its error position, or a ruleAtCallOf(...), deniedStep(...),
	// inputRefusedStep(...), atCallStep(...) or unreadableTargetStep() in its first, or is a
	// clause Translations names; any other is a fault.
	CarryHelpers map[string]string
	// Translations are the clauses of a function on a judge's walk that test an error or an
	// at-call and answer something else for it, which a judge carries as that answer (judgeStep's
	// errStepTargetUnreadable to unreadableTargetStep()): by site, the form the clause's
	// condition as the source writes it ("else" and "default" for those), the ordinal among the
	// function's clauses of that condition; and the calls whose result no form carries that the
	// judge keeps so on purpose (a held at-call a closure returns later), by the call's site, the
	// form the function the call names; each with its reason.
	Translations map[SiteKey]string
	// Joins are the errors.Join calls a judge's walk carries an error through, by site (the form
	// "errors.Join"), each with why a join of two refusals cannot answer the other's code there.
	Joins map[SiteKey]string
	// Results are the calls on a judge's walk whose result reaches an error, an error type,
	// apicode.Code or *ruleAtCall through a part of it, or is an interface other than error that
	// an error can be the value of (any), by site (the form the function the call names, or its
	// function expression), each with how the judge carries that part.
	Results map[SiteKey]string
	// Contexts are the functions on a judge's walk that return a context.Context they derive with
	// a cause or a value, each with why that context carries no refusal.
	Contexts map[string]string
	// Rewrites are the defer statements on a judge's walk that change a result after a return
	// statement and change no answer, by site (the form of the deferred call, as Results names
	// one, and its ordinal among the function's defer statements of that form), each with why.
	Rewrites map[SiteKey]string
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
// reason. It holds only while the walk cannot read the text, the code still hashes to Code, and
// no string literal of that code reads as a write, a lock or a transaction's begin or end.
//
// Where the text takes a leaf no hash holds, the entry names each such leaf in Leaves, as the
// census words it, and the reason says why the text is a read whatever the leaf holds; Code then
// also holds the code of each function of Functions, which builds the text behind those leaves,
// and the entry holds only while no non-test file of the program calls, or takes as a value, any
// function of Uncalled. Functions and Uncalled name functions as program.TextName does.
type BuiltRead struct {
	Code, Reason string
	Functions    []string
	Leaves       []string
	Uncalled     []string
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
// table and the columns, sorted, its write writes, or no table for a statement that writes none.
type ResolutionWrite struct {
	Site    SiteKey
	Table   string
	Columns []string
}

// WalkStop is a walk stop, why the census counts nothing in or beneath its function, and what
// its reason claims of the refusals beneath it (Kind).
type WalkStop struct {
	Reason string
	Kind   Kind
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
// is read again; Insert names the table such a statement inserts into, whose triggers and rules
// the reason leans on (OneRowInsertTables), and Upsert marks one whose INSERT updates the row it
// conflicts on (ON CONFLICT DO UPDATE), where the table's update triggers and rules can drop the
// row too (OneRowUpsertTables).
type SiteStop struct {
	Count        int
	Reason       string
	Code, Insert string
	Upsert       bool
}

// LiteralStop is a site stop at the Count refusals of Code that one function literal In declares
// makes.
type LiteralStop struct {
	In, Code string
	Count    int
	Reason   string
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
// package schemaclaims holds the migrated schema to them (ForeignKeys).
type SameReadStop struct {
	Earlier     map[string]string
	ForeignKeys []ForeignKey
	Reason      string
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
// its reason claims, as a walk stop's does. Facts are the facts of the code and of the schema its
// reason leans on.
type RouteStop struct {
	Reason string
	Kind   Kind
	Facts  Facts
}

// Callback is an entry of Census.Callbacks: Arg, the index of the callback among the outside call's
// arguments, Param, the index of the callback's func parameter the outside function supplies, Runs,
// the functions of the module a call of that parameter runs, and Reason.
type Callback struct {
	Arg, Param int
	Runs       []string
	Reason     string
}

// Stops is the census of the server's routes.
var Stops = Census{
	Walk:            walkStops,
	Sites:           siteStops,
	Literals:        literalStops,
	OneRow:          oneRowStops,
	Built:           builtStops,
	SameRead:        sameReadStops,
	Routes:          routeStops,
	AtCalls:         atCalls,
	Callbacks:       callbacks,
	Undeleted:       undeletedTables,
	UnreadDeletes:   unreadDeletes,
	Held:            stopsHeld,
	Origins:         unreadOrigins,
	RowIndependent:  rowIndependent,
	StatusAnswerers: statusAnswerers,
	StatusReaders:   statusReaders,
	NoStatus:        noStatus,
	ServeHTTP:       serveHTTP,
	ResultOnly:      resultOnly,
	ThirdParty:      thirdParty,
	Calls:           depsCalls,
	Resolution:      resolutionWrites,
	OutboundReads:   outboundReads,
	AtCut:           atCut,
	ValueMethods:    valueMethods,
	ResolutionCalls: resolutionCalls,
	BuiltReads:      builtReads,
	CheckLayers: []string{
		"api.server.drainBeforeAnswer", "api.server.varyOnDisplayTreesLayer", "api.server.refuseLimitedToken", "api.server.asOfGate",
		"api.server.readV2QueryLayer", "api.server.refuseUnstorableParametersLayer", "api.server.resolveIDPrefixes", "api.server.withinSeenTarget",
		"api.server.refuseChangedLoginLayer", "api.server.writeNeedsASignedInPerson", "api.server.withinSessionScope",
		"api.server.withinProjectScope", "api.server.gateDelegatedWriteLayer", "api.server.withinGoingRunLayer", "api.server.readV2BodyLayer",
		"api.server.gateCredentialCreationStates", "api.server.gateApproveOnlyStates", "api.server.gateV2Authorities",
		"api.server.readV2UploadLayer", "api.server.withinSeenDocument", "api.server.reportsContextEndLayer",
	},
	Seams:          testSeams,
	BatchCallbacks: batchCallbacks,
	RequestScoped:  requestScoped,
	NotFoundReads:  notFoundReads,
	Mappings:       mappings,
	CarryHelpers:   carryHelpers,
	Translations:   carryTranslations,
	Results:        carryResults,
	Rewrites:       carryRewrites,
	Contexts:       carryContexts,
	DepsFields:     depsFields,
	MainHashes:     mainHashes,
	Implementers:   implementers,
}

// depsFields are the func-typed fields whose functions main wires in (Census.DepsFields), each
// with what the write does with its error and its results, as main's implementation reads.
var depsFields = map[string]string{
	"agentloop.Endpoint.Token": "main sets it in modelGroup.agentloopModel (cmd/dispatch/writing_settings.go) to the stand-in model's " +
		"constant token, an Entra token source's Token (embed.NewEntraTokenSource) or a literal that reads the anthropic group's key file; " +
		"agentloop reads it for each HTTP attempt (modelTransport.readToken, transport.go) and fails that attempt on its error, so it refuses " +
		"nothing of a write the capability check judges",
	"api.Deps.ResolveWriteDestinations": "main wires outbox.SelectWriteDestinations (cmd/dispatch/startup_application.go), one read of " +
		"destinations that publishes nothing; writeRecipients sets answer.Known = false on its error and refuses nothing (write_recipients.go)",
	"ciphertoken.Options.Address": "main sets it to auth.ForwardedAddress (cmd/dispatch/startup_auth.go, brokerTokenVerifier), which reads " +
		"the request's address, returns no error and refuses nothing",
	"outbox.Deps.Listen": "main sets it to database.Pool.Listener (cmd/dispatch/startup_outbox.go), which dials a connection; the " +
		"listener answers its error as a failed dial and refuses nothing",
	"pglisten.Hub.Dial": "main sets it to a literal that dials database.Pool.Dedicated (cmd/dispatch/startup_wakes.go); the listener " +
		"answers its error as a failed dial and refuses nothing",
}

// mainHashes pins main's functions that store each field of depsFields (Census.MainHashes):
// modelGroup.agentloopModel (Token), startupState.buildAppContext (ResolveWriteDestinations),
// brokerTokenVerifier (Address), startupState.startOutbox (Listen) and startupState.configureWakes
// (Dial).
var mainHashes = map[string]string{
	"agentloop.Endpoint.Token":          "44f52ba613be4d5a",
	"api.Deps.ResolveWriteDestinations": "5173760a577642be",
	"ciphertoken.Options.Address":       "eecc7d8556da72d2",
	"outbox.Deps.Listen":                "e9ff925d5168a2d0",
	"pglisten.Hub.Dial":                 "f6b5273237104eb4",
}

// implementers lists, for each interface of the module whose values an assertion of any or of
// error makes, or only main makes, the types whose method of it runs something a rule reads
// (Census.Implementers), which the pass of cmd/dispatch checks over the server's whole program:
// none, for each interface an assertion makes values of; for identity.Refresher, the
// *oidc.CodeFlow main hands identity.Membership as its SignIn (requestIdentityFor,
// cmd/dispatch/signin.go), whose Refresh is the resolution's own renewal (Census.ResolutionCalls).
var implementers = map[string][]string{
	"events.ownerClosedAtPayload":     nil,
	"events.ownerLastSeqPayload":      nil,
	"events.ownerRankRevisionPayload": nil,
	"graphstore.Attributes":           nil,
	"identity.Refresher":              {"oidc.CodeFlow"},
	"redact.Printable":                nil,
	"refs.Pending":                    nil,
}

// testSeams are the server closure's test seams (Census.Seams): each func-typed variable or field
// that only test code sets, its package's test files or a setter only tests call, directly or
// through the field a constructor copies it from. The census checks each entry at every head: one
// that a non-test file of the closure stores, or that a function its program calls sets, is
// reported.
var testSeams = map[string]string{
	"api.deliveryHub.backoff":                      "only test files of internal/dispatch/api set it",
	"api.deliveryHub.observe":                      "only test files of internal/dispatch/api set it",
	"api.eventStreamRelay.afterRead":               "only test files of internal/dispatch/api set it",
	"api.eventStreamRelay.aroundPage":              "only test files of internal/dispatch/api set it",
	"api.eventStreamRelay.aroundRead":              "only test files of internal/dispatch/api set it",
	"api.eventStreamRelay.dial":                    "only test files of internal/dispatch/api set it",
	"api.serverCommentsState.beforeCommentCommit":  "only test files of internal/dispatch/api set it",
	"api.serverCommentsState.mentionLookupBound":   "only test files of internal/dispatch/api set it",
	"api.serverDeliveryState.beforeTreeStore":      "only test files of internal/dispatch/api set it",
	"api.serverLiveState.liveWriterBeforePick":     "only test files of internal/dispatch/api set it",
	"api.serverSearchState.adviceQueryHook":        "only test files of internal/dispatch/api set it",
	"api.serverSearchState.beforeCrossProjectRead": "only test files of internal/dispatch/api set it",
	"api.serverSearchState.beforeDuplicateRead":    "only test files of internal/dispatch/api set it",
	"api.serverSearchState.nearCopyRowID":          "only test files of internal/dispatch/api set it",
	"api.serverWriteState.afterIssueLoad":          "only test files of internal/dispatch/api set it",
	"api.serverWriteState.afterMentionCopyRule":    "only test files of internal/dispatch/api set it",
	"api.serverWriteState.repeatFoundInFlight":     "only test files of internal/dispatch/api set it",
	"api.serverWriteState.statusChangeAfterStep":   "only test files of internal/dispatch/api set it",
	"architecture.Importer.afterCalledAt":          "only test files of internal/dispatch/architecture set it",
	"architecture.Importer.afterFailureSuperseded": "only test files of internal/dispatch/architecture set it",
	"architecture.Importer.afterFlightTaken":       "only test files of internal/dispatch/architecture set it",
	"architecture.Importer.afterSourcesLocked":     "only test files of internal/dispatch/architecture set it",
	"architecture.Importer.afterSyncRefusal":       "only test files of internal/dispatch/architecture set it",
	"bus.Client.afterInstall":                      "only test files of internal/bus set it",
	"bus.Client.beforeConfirmedPublish":            "only test files of internal/bus set it",
	"bus.Client.beforeSubjectsKept":                "only test files of internal/bus set it",
	"bus.Client.replyWaitBegins":                   "only test files of internal/bus set it",
	"bus.connLife.checkRead":                       "only test files of internal/bus set it",
	"bus.connLife.reportTaken":                     "only test files of internal/bus set it",
	"bus.connectOpts.afterCoreSendFlush":           "only test files of internal/bus set it",
	"bus.connectOpts.afterPublishTransport":        "only WithAfterPublishTransport sets it, and only tests call that",
	"bus.connectOpts.beforeCoreSendFlush":          "only test files of internal/bus set it",
	"bus.connectOpts.beforeRequestFlush":           "only test files of internal/bus set it",
	"bus.connectOpts.beforeRequestSend":            "only test files of internal/bus set it",
	"bus.connectOpts.beforeRequestWait":            "only test files of internal/bus set it",
	"bus.connectOpts.beforeStoredSend":             "only test files of internal/bus set it",
	"bus.connectOpts.closedHook":                   "only test files of internal/bus set it",
	"bus.connectOpts.connectedVersion":             "only withConnectedVersion sets it, and only internal/bus's tests call that",
	"bus.connectOpts.jetStreamWatchTaken":          "only test files of internal/bus set it",
	"bus.connectOpts.lifeEndGate":                  "only test files of internal/bus set it",
	"bus.connectOpts.reconnectErrClock":            "only WithReconnectErrClock sets it, and only tests call that",
	"bus.connectOpts.reconnectWaitTick":            "only test files of internal/bus set it",
	"bus.connectOpts.redialWait":                   "only WithRedialWait sets it; internal/bus's tests call that, and its one other caller, natscallout, is in no program the server links",
	"bus.connectOpts.signalledRecordRead":          "only test files of internal/bus set it",
	"bus.connectOpts.watchRead":                    "only test files of internal/bus set it",
	"bus.window.afterConnected":                    "only test files of internal/bus set it",
	"bus.window.pinCountRead":                      "only test files of internal/bus set it",
	"cipherclient.Config.After":                    "only tests set it, cipherclient's and internal/cipher/helper's; New reads nil as time.After",
	"cipherclient.SignInAuthority.now":             "only test files of internal/cipherclient set it",
	"ciphertoken.Options.Now":                      "only tests set it; main leaves it nil, which New reads as time.Now",
	"ciphertoken.Options.WaitArm":                  "only tests set it; main leaves it nil",
	"docs.PgVersioned.afterAppendCommit":           "only test files of internal/dispatch/docs set it",
	"docs.PgVersioned.afterAppendRelease":          "only test files of internal/dispatch/docs set it",
	"docs.PgVersioned.beforeAppendRollback":        "only test files of internal/dispatch/docs set it",
	"docs.PgVersioned.beforeAppendUnlock":          "only test files of internal/dispatch/docs set it",
	"docs.PgVersioned.beforeFold":                  "only test files of internal/dispatch/docs set it",
	"docs.PgVersioned.storedHistoryHeld":           "only test files of internal/dispatch/docs set it",
	"docs.Service.admissionRendered":               "only test files of internal/dispatch/docs set it",
	"docs.Service.afterAnchorRefresh":              "only test files of internal/dispatch/docs set it",
	"docs.Service.afterCaptureAuthorsTake":         "only test files of internal/dispatch/docs set it",
	"docs.Service.afterCaptureFork":                "only test files of internal/dispatch/docs set it",
	"docs.Service.afterCreditUpdate":               "only test files of internal/dispatch/docs set it",
	"docs.Service.afterForkRead":                   "only test files of internal/dispatch/docs set it",
	"docs.Service.afterGuardedRefusal":             "only test files of internal/dispatch/docs set it",
	"docs.Service.afterLiveCommit":                 "only test files of internal/dispatch/docs set it",
	"docs.Service.afterLoadDeletesRead":            "only test files of internal/dispatch/docs set it",
	"docs.Service.afterLoadDeletesVerified":        "only test files of internal/dispatch/docs set it",
	"docs.Service.afterMarkMiss":                   "only test files of internal/dispatch/docs set it",
	"docs.Service.afterPublishRefused":             "only test files of internal/dispatch/docs set it",
	"docs.Service.afterReadWarm":                   "only test files of internal/dispatch/docs set it",
	"docs.Service.afterRetireLeft":                 "only test files of internal/dispatch/docs set it",
	"docs.Service.afterRetireReserved":             "only test files of internal/dispatch/docs set it",
	"docs.Service.afterRoomClosePinned":            "only test files of internal/dispatch/docs set it",
	"docs.Service.afterRoomCloseReserved":          "only test files of internal/dispatch/docs set it",
	"docs.Service.afterRoomClosed":                 "only test files of internal/dispatch/docs set it",
	"docs.Service.afterSettleAuthorsTake":          "only test files of internal/dispatch/docs set it",
	"docs.Service.afterSettleLock":                 "only AfterSettleLockForTest sets it, and only tests call that",
	"docs.Service.afterSettleRead":                 "only test files of internal/dispatch/docs set it",
	"docs.Service.afterSettleReconcile":            "only test files of internal/dispatch/docs set it",
	"docs.Service.afterSettleTreeRead":             "only test files of internal/dispatch/docs set it",
	"docs.Service.afterSettleVersionRead":          "only test files of internal/dispatch/docs set it",
	"docs.Service.afterSettleVersionWrite":         "only AfterSettleVersionWriteForTest sets it, and only tests call that",
	"docs.Service.afterSettleWarm":                 "only test files of internal/dispatch/docs set it",
	"docs.Service.afterSocketAdmitted":             "only test files of internal/dispatch/docs set it",
	"docs.Service.afterSocketIssueRead":            "only test files of internal/dispatch/docs set it",
	"docs.Service.afterSocketPreload":              "only test files of internal/dispatch/docs set it",
	"docs.Service.afterStateLookup":                "only test files of internal/dispatch/docs set it",
	"docs.Service.awaitingRetirement":              "only test files of internal/dispatch/docs set it",
	"docs.Service.beforeAwarenessAnswerRecord":     "only test files of internal/dispatch/docs set it",
	"docs.Service.beforeAwarenessResolve":          "only test files of internal/dispatch/docs set it",
	"docs.Service.beforeCloseBehindHeadLock":       "only test files of internal/dispatch/docs set it",
	"docs.Service.beforeFailedEviction":            "only test files of internal/dispatch/docs set it",
	"docs.Service.beforeFlushMeasure":              "only test files of internal/dispatch/docs set it",
	"docs.Service.beforeObserveUpdate":             "only test files of internal/dispatch/docs set it",
	"docs.Service.beforePublish":                   "only test files of internal/dispatch/docs set it",
	"docs.Service.beforeRefusedAppendClose":        "only test files of internal/dispatch/docs set it",
	"docs.Service.beforeSettleCommit":              "only test files of internal/dispatch/docs set it",
	"docs.Service.beforeSettleStart":               "only BeforeSettleStartForTest sets it, and only tests call that",
	"docs.Service.beforeSettleVersionRender":       "only test files of internal/dispatch/docs set it",
	"docs.Service.betweenCloseSnapshotReads":       "only test files of internal/dispatch/docs set it",
	"docs.Service.bootstrapping":                   "only test files of internal/dispatch/docs set it",
	"docs.Service.checkRendering":                  "only test files of internal/dispatch/docs set it",
	"docs.Service.inServiceTransaction":            "only test files of internal/dispatch/docs set it",
	"docs.Service.pageCheckJudged":                 "only test files of internal/dispatch/docs set it",
	"docs.Service.retireEntered":                   "only test files of internal/dispatch/docs set it",
	"docs.Service.settlementWoke":                  "only test files of internal/dispatch/docs set it",
	"docs.awarenessWindows.beforeRaise":            "only test files of internal/dispatch/docs set it",
	"docs.commitHooks.afterClassDelivered":         "only test files of internal/dispatch/docs set it",
	"docs.commitHooks.afterClassQueued":            "only OnClassQueuedForTest sets it, and only tests call that",
	"docs.commitHooks.afterCommitNote":             "only OnCommitNoteForTest sets it, and only tests call that",
	"docs.commitHooks.afterForkPointPosition":      "only OnForkPointPositionForTest sets it, and only tests call that",
	"docs.commitHooks.beforeReadPointDrain":        "only OnReadPointDrainForTest sets it, and only tests call that",
	"docs.commitHooks.beforeResidentBuildPublish":  "only OnResidentBuildForTest sets it, and only tests call that",
	"docs.commitHooks.beforeStoredTextCounts":      "only test files of internal/dispatch/docs set it",
	"docs.roomCatchUps.afterRead":                  "only test files of internal/dispatch/docs set it",
	"docs.roomCatchUps.decided":                    "only test files of internal/dispatch/docs set it",
	"docs.roomServer.awaitingCloseGate":            "only test files of internal/dispatch/docs set it",
	"docs.roomSync.listening":                      "only test files of internal/dispatch/docs set it",
	"events.Horizon.afterObservationBoundary":      "only test files of internal/dispatch/events set it",
	"events.Horizon.afterObservationParked":        "only test files of internal/dispatch/events set it",
	"oidc.Keys.Now":                                "only test files of internal/oidc set it; NewKeysAt leaves it nil, which Keys.now reads as time.Now",
	"oidc.lazyOptions.arm":                         "only WithWaitArm sets it, and only tests and identitytest, a test helper no non-test file imports, call that; the fields copied from it are read through their writes",
	"pglisten.Hub.backoff":                         "only test files of internal/pglisten set it",
	"pglisten.Hub.disconnected":                    "only OnDisconnected sets it, and only tests call that",
	"pmdoc.blockIDGenerator.mint":                  "only SetBlockIDGenerator sets it, and only tests call that",
	"pmdoc.readBackObserver":                       "only test files of internal/dispatch/pmdoc set it",
	"refs.countStatementKey{}":                     "only WithCountStatement stores it, and only tests call that",
}

// batchCallbacks are the fields that hold a batch's statement callbacks (Census.BatchCallbacks).
var batchCallbacks = map[string]string{
	"store.cutStatement.fn": "bindBatch copies it from the queued query of the batch that SendBatch sends under a cut, so cutBatchResults.Close " +
		"runs the callbacks that batch's own queue calls stored (pgx.QueuedQuery.Fn: store.Queued.Exec's and Query's literals, store.QueueExec's) " +
		"and no other batch's",
}

// requestScoped are the types whose values only the run that makes one holds
// (Census.RequestScoped).
var requestScoped = map[string]string{
	"docs.Ledger": "every Ledger is made for one transaction (queueWrites, Service.Join and joinAtOnce in ledger.go, and the own-transaction " +
		"writers of service.go and settlement.go) and committed or discarded with it; the two types that hold one, settlement and " +
		"blockWriteReads, are request-scoped too",
	"docs.settlement":      "Service.settleRoomWithin makes one for each settlement it runs (settlement.go) and drops it when that settlement ends",
	"docs.blockWriteReads": "readAheadOfBlockWrite makes one for the block write it reads ahead of (ask_roll_window.go), whose caller drops it with that write",
}

// undeletedTables are the tables no statement of the module deletes a row of, with the stops and
// the verdict-matrix states that lean on it (Census.Undeleted).
var undeletedTables = map[string][]string{
	"asks": {"route PATCH /api/v2/issues/{key} api.artifactMetadata", "route PUT /api/v2/asks/{id}/state docs.Service.SettleCopiesOf",
		"route PUT /api/v2/asks/{id}/state docs.Ledger.CommitReading", "route POST /api/v2/artifacts/{id}/approval-requests docs.Ledger.CommitReading",
		"route PATCH /api/v2/issues/{key} docs.Service.FollowClosedIssueVersions", "state api.server.loadAskOwnerAndScope"},
	"comments": {"state api.scanComment"},
	"events":   {"route PATCH /api/v2/issues/{key} docs.Service.FollowClosedIssueVersions"},
	"issues": {"route PATCH /api/v2/issues/{key} docs.Service.ClosedIssueVersions", "route POST /api/v2/issues/{key}/lenses api.lockIssueOwner",
		"route PUT /api/v2/asks/{id}/state docs.Service.SettleCopiesOf",
		"state POST /api/v2/issues/{key}/comments the function literal at internal/dispatch/api/owner.go:232 in api.pooledOwnerRead",
		"state api.createParentStatusConflict", "state api.readStatusChange", "state api.scanIssueRow"},
	"messages": {"state api.scanMessage"},
}

// unreadDeletes are the functions of the module that delete or truncate rows of a table they name
// at run time (Census.UnreadDeletes).
var unreadDeletes = map[string]UnreadDelete{
	"refs.ItemIndexing.queueBlockRefs": {Reason: "its table is the refs table of an item kind's tables (ItemKind.tables: comment_block_refs, " +
		"message_block_refs or ask_block_refs), which planItemBlocks gives the indexing",
		Code: map[string]string{
			"refs.ItemIndexing.queueBlockRefs": "7708703f4afaf46f",
			"refs.ItemKind.tables":             "2a3019e2d8f7b363",
			"refs.planItemBlocks":              "8850e51e3a58a6bf",
		}},
	"refs.OwedQueue.settleOwedStatement": {Reason: "its table is an owed queue's (OwedQueue.table, unexported), which only the queues package refs " +
		"declares name: the *_owed tables of the grammar and the forms rebuilds",
		Code: map[string]string{
			"refs.OwedQueue.settleOwedStatement": "57f355315e84f569",
			"refs.BlockGrammarOwed":              "ae30d64887f26653",
			"refs.RefsGrammarOwed":               "8e8f2e06c08b350c",
			"refs.RefsFormsOwed":                 "aaec976b9c043c8a",
			"refs.RefsStoreFormsOwed":            "e71d6ba455ae7a54",
			"refs.RefsResultFormsOwed":           "e360b98617915c36",
			"refs.RefsDecisionsFormsOwed":        "8ffc5ddee091fdd3",
			"refs.RefsDecisionsFormsSeedOwed":    "60f970c63b67ac14",
		}},
	"legionbench.resetConsumers": {Reason: "it truncates the tables of consumerTables the database holds (existingTables), the Legion facts " +
		"consumer's: issue_facts, issue_filings, issue_facts_cursor, issue_facts_computed and delivery_changes_pending",
		Code: map[string]string{
			"legionbench.resetConsumers": "e8926ed93c73a370",
			"legionbench.consumerTables": "21828c5f29249c17",
			"legionbench.existingTables": "1841077f5f03f61a",
		}},
}

// resolutionWrites are the caller resolution's writes (Census.Resolution), as the trace test of
// package api lists them (callerResolutionWrites, capability_check_test.go): a token's use, a
// broker caller's spent proof, a signed-in person's own row, and the end of a lapsed sign-in,
// whose transaction (PgPeopleStore.EndSubject) locks the person's row, advances its sessions'
// generation and forgets its confirmation.
var resolutionWrites = []ResolutionWrite{
	{Site: SiteKey{Function: "api.server.personalTokenActor", Form: "Exec", Ordinal: 1}, Table: "agent_read_tokens", Columns: []string{"last_used_at"}},
	{Site: SiteKey{Function: "api.server.personalTokenActor", Form: "Exec", Ordinal: 1}, Table: "agent_tokens", Columns: []string{"last_used_at"}},
	{Site: SiteKey{Function: "dpopreplay.DPoPProofs.CheckAndSetDPoPProofUsed", Form: "QueryRow", Ordinal: 1}, Table: "dpop_proofs",
		Columns: []string{"expires_at", "htu", "jti"}},
	{Site: SiteKey{Function: "peoplestore.PgPeopleStore.Record", Form: "Exec", Ordinal: 1}, Table: "people", Columns: []string{"email"}},
	{Site: SiteKey{Function: "peoplestore.PgPeopleStore.Confirm", Form: "Exec", Ordinal: 1}, Table: "people", Columns: []string{"confirmed_at", "refresh_token"}},
	{Site: SiteKey{Function: "peoplestore.PgPeopleStore.ConfirmSubject", Form: "Exec", Ordinal: 1}, Table: "people", Columns: []string{"confirmed_at", "refresh_token"}},
	{Site: SiteKey{Function: "peoplestore.PgPeopleStore.End", Form: "Exec", Ordinal: 1}, Table: "people", Columns: []string{"confirmed_at", "refresh_token"}},
	{Site: SiteKey{Function: "peoplestore.PgSessionStore.RevokeSessions", Form: "Exec", Ordinal: 1}, Table: "user_sessions", Columns: []string{"generation", "login"}},
	{Site: SiteKey{Function: "peoplestore.PgPeopleStore.EndSubject", Form: "Begin", Ordinal: 1}},
	{Site: SiteKey{Function: "peoplestore.PgPeopleStore.EndSubject", Form: "QueryRow", Ordinal: 1}},
	{Site: SiteKey{Function: "peoplestore.PgPeopleStore.EndSubject", Form: "Exec", Ordinal: 1}, Table: "user_sessions", Columns: []string{"generation", "login"}},
	{Site: SiteKey{Function: "peoplestore.PgPeopleStore.EndSubject", Form: "Exec", Ordinal: 2}, Table: "people", Columns: []string{"confirmed_at", "refresh_token"}},
	{Site: SiteKey{Function: "peoplestore.PgPeopleStore.EndSubject", Form: "Commit", Ordinal: 1}},
	{Site: SiteKey{Function: "peoplestore.PgPeopleStore.EndSubject", Form: "Rollback", Ordinal: 1}},
}

// outboundReads are the outbound calls the walk of the capability route's writes passes, each with
// why it changes nothing where it goes (Census.OutboundReads).
var outboundReads = map[string]string{
	"ciphertoken.Verifier.introspect": "it reads Dispatch's own projected account token (Options.Account, ciphertoken.AccountToken, a file read; " +
		"cmd/dispatch/startup_auth.go) and POSTs the presented token to the secrets broker's introspection endpoint (introspect.go), which answers " +
		"the token's state and changes nothing",
	"oidc.Keys.read": "it GETs the issuer's JSON Web Key Set at the Keys' jwksURI with its HTTPClient, a plain &http.Client{} (NewKeysAt, keys.go; " +
		"no caller replaces it), and parses the set it answers into the keys Key selects from, changing nothing",
}

// resolutionCalls are the caller resolution's own calls the walk passes on the walk from the
// capability route's handler alone (Census.ResolutionCalls).
var resolutionCalls = map[string]string{
	"oidc.CodeFlow.Refresh": "the browser sign-in's renewal: identity.Membership.refresh redeems the person's refresh token at the identity " +
		"provider for new tokens (codeflow.go), which the resolution of every request's caller may do and no judge does",
}

// atCut are the functions only a context that carries a cut runs, which the walk of the capability
// route's writes passes (Census.AtCut).
var atCut = map[string]string{
	cutEnd: "it rolls back the read-only transaction store.Pool opens of its own for a statement at a cut (BeginTx(ctx, readAtCut), " +
		"pool_cut.go:73, :96, :109, :128), which Query, QueryRow, Exec and SendBatch open only where asof.CutFrom finds a cut on the " +
		"context (pool.go:1111, :1167, :1178, :1239). No cut reaches the capability route's context: asof.WithCut's one non-test caller " +
		"is pastAnswer.serve (as_of_answer.go:80), which only serveAtCut runs, and asOfGate calls serveAtCut (server.go:2432, :2492) only " +
		"for a row whose Read.AsOf is asOfAnswers (server.go:2426); for any other it puts no cut there. The capability route's row sets " +
		"no Read (asOfUnset)",
}

// builtReads are the statements the walk of the capability route's writes reaches whose SQL is
// built at run time, each with why every text it builds only reads (Census.BuiltReads).
var builtReads = map[SiteKey]BuiltRead{
	{Function: "refs.readItemState", Form: "QueryRow", Ordinal: 1}: {Code: "983d0723d617b1be",
		Reason: "it reads the item's state row: a select over the item's table and its block state table (itemStateStatement), whose names the fields of " +
			"itemTables give, which ItemKind.tables sets from constants alone (item_blocks.go)"},
	{Function: "refs.storedItemBlocks", Form: "Query", Ordinal: 1}: {Code: "fe0fa0969e11de31",
		Reason: "it reads every block the item held: a select over the item's blocks table (storedItemBlocksStatement), named by itemTables.blocks and " +
			"itemTables.item, constants of ItemKind.tables (item_blocks.go)"},
	{Function: "refs.heldItemBlockLinks", Form: "Query", Ordinal: 1}: {Code: "a9dee6cf4945b353",
		Reason: "it reads the mentions the item's blocks hold: a select over its refs table (heldItemBlockLinksQuery), named by itemTables.refs and " +
			"itemTables.item, constants of ItemKind.tables, and for an ask a select of ask_block_refs and refs (item_blocks.go)"},
	{Function: "api.server.loadIssueWithProgress", Form: "QueryRow", Ordinal: 1}: {Code: "1a15b7ace4793543",
		Reason: "it reads one issue with its progress: the select issueRowSelect writes over the issue, its advances, components, repository and " +
			"priority terms (issue_queries.go). asof.sqlList quotes each event type of a package-level slice of constants as a string literal, and " +
			"documentRolePredicate adds a dot to its alias, a constant each caller hands it, so the text is a select whatever those two leaves hold",
		Leaves: []string{sqlListLeaf, documentRoleAliasLeaf}},
	{Function: "events.OpenedEventIDs", Form: "Query", Ordinal: 1}: {Code: "24d7946552e859bb",
		Reason: openedEventIDsRead, Leaves: []string{sqlListLeaf, cutLiteralLeaf}},
	{Function: "events.QueueOpenedEventIDs", Form: "Queue", Ordinal: 1}: {Code: "09a596e2130056b4",
		Reason: openedEventIDsRead, Leaves: []string{sqlListLeaf, cutLiteralLeaf}},
	{Function: "api.queueApprovalFacts", Form: "Queue", Ordinal: 2}: {Code: "d53fae590d401863",
		Reason: "at a cut, it reads the open approval requests of the documents: the select openApprovalAsksAtCutFor writes (reviews.go), or " +
			"gateOpenAsksAtCutStatement (approval_gate.go). asof.sqlList quotes the event types of a slice of constants, and documentRolePredicate " +
			"adds a dot to its alias, a constant each caller hands it, so the text is a select whatever those leaves hold",
		Leaves: []string{sqlListLeaf, documentRoleAliasLeaf}},
	{Function: "api.queueApprovalFacts", Form: "Queue", Ordinal: 3}: {Code: "cb0ea995c199de8e",
		Reason: "it reads the open approval requests of the documents: the select openApprovalAsksFor writes (reviews.go), or " +
			"gateOpenAsksStatement (approval_gate.go). documentRolePredicate adds a dot to its alias, a constant each caller hands it, so the text " +
			"is a select whatever that leaf holds",
		Leaves: []string{documentRoleAliasLeaf}},
	{Function: "api.queryAskReads", Form: "Query", Ordinal: 1}: {Code: "67ef707fe5bb8faf",
		Reason: "it reads the asks of an issue or a document: the select of askReadColumns from askReadFrom (ask_rows.go) each listIssueAsksQuery " +
			"and listArtifactAsksQuery variable holds (asks.go). asks.answerKindsList quotes each answer kind AnswerKinds names, a list of constants, " +
			"so the text is a select whatever that leaf holds",
		Leaves: []string{"strings.Join of a slice that is no literal in " + dispatchPath + "/asks.answerKindsList"}},
	{Function: "refs.QueueAskBacklinkCounts", Form: "Queue", Ordinal: 1}: {Code: "b6300b375a908a09",
		Reason: "it counts the edges into each asked ask: a select of the count backlink_counts stores for each ask whose row is exact, and, behind a " +
			"filter on the stored rows, the live count backlinkCountStatement builds for every other (keptAskCountStatementWith, kept_counts.go), a " +
			"select of to_id, count(*) over the union of the arms backlinkTargetArms builds (backlinkCountSQL), each a select backlinkArm.sql or " +
			"backlinkTarget.readOnce writes, whose code the entry pins (backlink_counts.go). A test's rewrite, which WithCountStatement alone puts in a " +
			"context, may replace the live statement, and no non-test file calls it. The stored select's where clause joins the checks " +
			"keptAskCountStatementWith appends with and: its own predicates, the definition's hex digest in quotes (keptAskCountDefinition) and " +
			"the storage identity keptCountStorage selects; its select list adds keptReaderCount's parts, each a coalesce of the row's delta at a " +
			"key's position (part); for several asks strings.ReplaceAll puts a sub-select of the missing asks where the live statement binds " +
			"any($1); and the pending rows' expansion (keptPendingReach, kept_counts_worker.go) joins with union all the selects it lists and " +
			"those it builds from each item kind's tables, constants of ItemKind.tables. So the text is a select whatever those leaves hold",
		Functions: []string{dispatchPath + "/refs.backlinkArm.sql", dispatchPath + "/refs.backlinkTarget.readOnce"},
		Leaves: []string{"strings.Join of a slice that is no literal in " + dispatchPath + "/refs.backlinkCountSQL",
			"the call rewrite in " + dispatchPath + "/refs.backlinkCountStatement",
			"strings.Join of a slice that is no literal in " + dispatchPath + "/refs.keptAskCountStatementWith",
			"strings.Join of a slice that is no literal in " + dispatchPath + "/refs.keptPendingReach",
			"the call part in " + dispatchPath + "/refs.keptReaderCount",
			"the call strings.ReplaceAll in " + dispatchPath + "/refs.keptAskCountStatementWith"},
		Uncalled: []string{dispatchPath + "/refs.WithCountStatement"}},
}

// The leaves builtReads' entries name, as the census words them, and the reason the two reads of
// an ask's opening events share.
const (
	dispatchPath          = "github.com/sjawhar/envoy/internal/dispatch"
	sqlListLeaf           = "strings.Join of a slice that is no literal in " + dispatchPath + "/asof.sqlList"
	documentRoleAliasLeaf = "the parameter alias, which the body assigns in " + dispatchPath + "/api.documentRolePredicate"
	cutLiteralLeaf        = "the call c.t.Format in " + dispatchPath + "/asof.Cut.String"
	openedEventIDsRead    = "it reads the lowest event id of each ask's opening events at the cut: a select over asof.AskEventsAtCut (identity.go). " +
		"Cut.Literal formats a time as a quoted timestamp (asof.go), and asof.sqlList quotes the event types of a slice of constants, so the " +
		"text is a select whatever the cut"
)

// parentStatusRuleRead is why a judge's read of ParentStatusRule writes nothing.
const parentStatusRuleRead = "ParentStatusRule is a struct of package api whose On answers its field on (parent_status_rule.go), " +
	"which main sets at boot from DISPATCH_PARENT_STATUS_RULE (cmd/dispatch/startup_application.go), and runs nothing"

// depsCalls are the calls of a Deps field the walk of the capability route's writes passes, each
// a read or followed into the implementations main wires in (Census.Calls).
var depsCalls = map[SiteKey]Call{
	{Function: "api.server.signInLogin", Form: "Login", Ordinal: 1}: {
		Followed: []string{"identity.CookieIdentity.Login", "identity.HeaderIdentity.Login", "identity.IAPIdentity.Login", "identity.NoBrowserIdentity.Login"},
		Reason: "main wires the identity requestIdentityFor builds (cmd/dispatch/signin.go), one of identity's CookieIdentity, HeaderIdentity, " +
			"IAPIdentity and NoBrowserIdentity, each a value whose Login the walk judges",
	},
	{Function: "api.server.brokerTokenActor", Form: "Verify", Ordinal: 1}: {
		Followed: []string{"ciphertoken.Verifier.Verify"},
		Reason:   "BrokerTokens is a *ciphertoken.Verifier, a struct, which main wires in (cmd/dispatch/startup_services.go), so the call runs its Verify",
	},
	{Function: "api.server.brokerTokenActor", Form: "RetryAfter", Ordinal: 1}: {
		Read:   true,
		Reason: "ciphertoken.Verifier.RetryAfter answers the interval of its address limit (ratelimit.Keyed.Every), read under an in-process lock",
	},
	{Function: "api.server.serviceTokenActor", Form: "Verify", Ordinal: 1}: {
		Followed: []string{"oidc.VerifierSet.Verify"},
		Reason: "main wires the *oidc.VerifierSet serviceTokenVerifier builds (cmd/dispatch/startup_auth.go), or none, so the call runs " +
			"oidc.VerifierSet.Verify",
	},
	{Function: "api.server.judgeApprovalRequest", Form: "refuseSpecForm", Ordinal: 1}: {
		Followed: []string{"api.SpecForm.refuseSpecForm"},
		Reason:   "SpecForm is a struct of package api (spec_form.go), so the call runs its own method",
	},
	{Function: "api.server.judgeAskAnswer", Form: "approvalDocuments", Ordinal: 1}: {
		Followed: []string{"api.SpecForm.approvalDocuments"},
		Reason:   "SpecForm is a struct of package api (spec_form.go), so the call runs its own method",
	},
	{Function: "api.server.judgeIssueWrite", Form: "On", Ordinal: 1}:        {Read: true, Reason: parentStatusRuleRead},
	{Function: "api.server.judgeIssueWrite", Form: "On", Ordinal: 2}:        {Read: true, Reason: parentStatusRuleRead},
	{Function: "api.server.judgeIssueStatusChange", Form: "On", Ordinal: 1}: {Read: true, Reason: parentStatusRuleRead},
	{Function: "api.server.judgeIssueCreateWrite", Form: "On", Ordinal: 1}:  {Read: true, Reason: parentStatusRuleRead},
}

// atCalls are the rules each ruleAtCallOf call of package api names at-call (Census.AtCalls).
var atCalls = map[SiteKey][]string{
	// A block ask's reword commits its block's text, and that version's carry (specFormCarry).
	{Function: "api.server.judgeAskReword", Form: atCallForm, Ordinal: 1}: append([]string{"docs.Service.SetAskBlockText", "docs.Ledger.Commit",
		"docs.Ledger.CommitReading"}, specFormCarry...),
	// A transition commits a block ask's block, whose version's carry runs beneath KeepAskBlockInStep.
	{Function: "api.blockStateAtCall", Form: atCallForm, Ordinal: 1}:            {"docs.Service.KeepAskBlockInStep", "docs.Ledger.Commit", "docs.Ledger.CommitReading"},
	{Function: "api.server.judgeAskSetterAtCall", Form: atCallForm, Ordinal: 1}: {"api.askStateRefusal"},
	{Function: "api.askOwnerAtCall", Form: atCallForm, Ordinal: 1}:              {"api.refuseClosed"},
	{Function: "api.askOwnerAtCall", Form: atCallForm, Ordinal: 2}:              {"api.artifactDeletedError"},
	// The version a delete writes once its reject took a pending insert's words out, that version's
	// carry (specFormCarry), its commit and its block index (commitArtifactVersionEvent).
	{Function: "api.server.judgeCommentDelete", Form: atCallForm, Ordinal: 1}: append([]string{"docs.Service.RejectDeletedCommentSuggestion",
		"docs.Service.SettleVersion", "docs.Ledger.Commit", "graphstore.QueueCaused"}, specFormCarry...),
	// The accepted suggestion's named version, its carry (specFormCarry), its block index
	// (commitArtifactVersionEvent) and its commit; an accept and a reject read the suggestion's kind
	// from the live document.
	{Function: "api.server.judgeCommentState", Form: atCallForm, Ordinal: 1}: append([]string{"docs.Service.AcceptSuggestion", "docs.Service.NamedVersion",
		"graphstore.QueueCaused", "docs.Ledger.Commit", "docs.Service.SuggestionKind"}, specFormCarry...),
	{Function: "api.server.judgeCommentState", Form: atCallForm, Ordinal: 2}: {"docs.Service.RejectSuggestion", "docs.Ledger.Commit", "docs.Service.SuggestionKind"},
	// The margin record's commit, its version's carry (specFormCarry), and its read of the
	// suggestion's kind (projectThreadMark).
	{Function: "api.projectMarkAtCall", Form: atCallForm, Ordinal: 1}: append([]string{"docs.Service.ProjectMark", "docs.Ledger.Commit",
		"docs.Ledger.CommitReading", "docs.Service.SuggestionKind"}, specFormCarry...),
	{Function: "api.anchorDocumentAtCall", Form: atCallForm, Ordinal: 1}: {"api.commentAnchorDocument"},
	// An anchor's snapshot follows its quote's mark, and the join of its write and its snapshot
	// follow the mark it names (resolveAnchor), each with the snapshot's carry (specFormCarry), commit
	// and block index (commitArtifactVersionEvent); a new comment reads its suggestion's kind past
	// either, and a suggestion's at-call (suggestionMarkRefusal) is met before that read and the block
	// index.
	{Function: "api.server.anchorAtCall", Form: atCallForm, Ordinal: 1}: append([]string{"docs.Service.MarkQuote", "docs.Service.SnapshotVersion",
		"docs.Ledger.Commit", "docs.Ledger.CommitReading", "graphstore.QueueCaused", "docs.Service.SuggestionKind"}, specFormCarry...),
	{Function: "api.server.anchorAtCall", Form: atCallForm, Ordinal: 2}: {"api.suggestionMarkRefusal", "graphstore.QueueCaused", "docs.Service.SuggestionKind"},
	{Function: "api.server.anchorAtCall", Form: atCallForm, Ordinal: 3}: append([]string{"docs.Service.VerifyMark", "docs.Service.JoinWrite",
		"docs.Service.SnapshotVersion", "docs.Ledger.Commit", "docs.Ledger.CommitReading", "graphstore.QueueCaused", "docs.Service.SuggestionKind"},
		specFormCarry...),
	// The edit's named version, its carry (specFormCarry), its snapshot, the commit of its document
	// writes and the version's block index under its event.
	{Function: "api.server.judgeDocumentEdit", Form: atCallForm, Ordinal: 1}: append([]string{"docs.Service.ApplyOps",
		"docs.Service.NamedVersion", "docs.Service.SnapshotVersion", "docs.Ledger.Commit", "graphstore.QueueCaused"}, specFormCarry...),
	{Function: "api.server.judgeDocumentEdit", Form: atCallForm, Ordinal: 2}: append([]string{"docs.Service.ApplyOps",
		"docs.Service.NamedVersion", "docs.Service.SnapshotVersion", "docs.Ledger.Commit", "graphstore.QueueCaused"}, specFormCarry...),
	{Function: "api.parentWaitPathAtCall", Form: atCallForm, Ordinal: 1}: {"api.assertNoWaitPath"},
	// A close's and a reopen's ask-state writes, their commit, and the form of The Spec their
	// version's carry judges that version by (specFormCarry; the rest of it is held on PATCH
	// /api/v2/issues/{key} by issuePatchStops).
	{Function: "api.issueAskStatesAtCall", Form: atCallForm, Ordinal: 1}: {"docs.Service.WriteIssueAskStates", "docs.Ledger.Commit",
		"api.specFormResult.refusal"},
	{Function: "api.server.judgeIssueStatusChange", Form: atCallForm, Ordinal: 1}: {"api.parentStatusConflictOf"},
	{Function: "api.server.judgeIssueCreate", Form: atCallForm, Ordinal: 1}:       {"api.nearCopyRefusal"},
	// The spec's seed, its commit, its references' index and its block index.
	{Function: "api.server.judgeIssueCreateWrite", Form: atCallForm, Ordinal: 1}: {"docs.Service.SeedText", "docs.Ledger.Commit",
		"docs.Service.IndexDocumentReferences", "graphstore.QueueCaused"},
	{Function: "api.server.judgeIssueCreateWrite", Form: atCallForm, Ordinal: 2}: {"api.assertNoWaitPath"},
	{Function: "api.claimAtCall", Form: atCallForm, Ordinal: 1}:                  {"api.claimBlockedBy"},
	{Function: "api.server.judgeMessageReply", Form: atCallForm, Ordinal: 1}:     {"api.replierRefusal"},
	// The settle's read of a targeted message's attempt under its send's claim.
	{Function: "api.messageSendAtCall", Form: atCallForm, Ordinal: 1}:            {"api.scanMessageDelivery"},
	{Function: "api.server.judgeResultRetraction", Form: atCallForm, Ordinal: 1}: {"api.resultRetractionRefusal"},
	// The live read of the check block's attributes the proof judges (checkBlockAttributes, through
	// the document service's read of the text and its parse), the record's rules, which its
	// handler runs only after refuseCheckProvedByCI, the negative control's, which it judges under
	// its locks (recordResultUnderOwnerLocks), and the row's insert.
	{Function: "api.server.judgeResultRecord", Form: atCallForm, Ordinal: 1}: {"api.refuseCheckProvedByCI",
		"docs.Service.Text", "docs.Service.TextWithBlocks", "pmdoc.ParseRendering",
		"api.server.refuseUnknownCommit", "api.issuesOpenForResult", "api.indexedCheckBlock", "api.server.recordResultUnderOwnerLocks",
		"api.refuseMissingNegativeControl", "api.server.refuseResultScreenshots", "api.insertCheckResult"},
	{Function: "api.server.judgeDeploy", Form: atCallForm, Ordinal: 1}:         {"api.server.recordDeploy"},
	{Function: "api.server.judgeProjectCreate", Form: atCallForm, Ordinal: 1}:  {"api.heldProjectKeyRefusal"},
	{Function: "api.server.judgeLensInvocation", Form: atCallForm, Ordinal: 1}: {"api.findWrittenNode"},
	{Function: "api.server.judgeLensInvocation", Form: atCallForm, Ordinal: 2}: {"api.lensKindNamed"},
	// The store's write refuses a lens triggered by one not invoked before it, which only the write
	// decides, and the handler names both lenses at their addresses (refusalNamed): NamedAt's copy is
	// the refusal graphstore.Write made, which the write meets after it.
	{Function: "api.server.judgeLensInvocation", Form: atCallForm, Ordinal: 3}: {"graphstore.Write", "graphstore.InvalidPointerError.NamedAt"},
	{Function: "api.server.judgeUpload", Form: atCallForm, Ordinal: 1}:         append([]string{"docs.WriteDocumentText"}, afterUploadText...),
	{Function: "api.server.judgeUpload", Form: atCallForm, Ordinal: 2}:         append([]string{"docs.WriteDocumentText"}, afterUploadText...),
	{Function: "api.server.judgeUpload", Form: atCallForm, Ordinal: 3}:         append([]string{"docs.WriteDocumentText"}, afterUploadText...),
	{Function: "api.server.judgeUpload", Form: atCallForm, Ordinal: 4}:         append([]string{"docs.WriteDocumentText"}, afterUploadText...),
	{Function: "api.blankUploadAtCall", Form: atCallForm, Ordinal: 1}:          {"api.blankUploadRefusal"},
	{Function: "api.blankUploadAtCall", Form: atCallForm, Ordinal: 2}:          {"api.blankUploadRefusal"},
	{Function: "api.blankUploadAtCall", Form: atCallForm, Ordinal: 3}:          {"api.blankUploadRefusal"},
	{Function: "api.server.judgeDelegatedWrite", Form: atCallForm, Ordinal: 1}: {"api.delegatedReplierRefusal"},
}

// specFormCarry are the work of the carry of a standing approval that a version write makes
// (docs.writeCarriedReview): its form gate (SpecForm.carryBreaksForm) judges that version, the one
// the write itself queues, by the form of The Spec, reading the approved texts and the issues under
// its root (whose read answers one row, issueDescendantsRow) and each document's row (readSpecForm's
// artifactMetadata). No read before the write holds that version, so only the write decides them,
// at-call.
var specFormCarry = []string{"api.SpecForm.approvedSpecTexts", "api.specFormMarkdown", "api.specFormResult.refusal", "specform.ExtractDocument",
	"refs.IssueDescendants", "docs.ScanArtifact"}

// afterUploadText are a document's work, which an upload reaches only after docs.WriteDocumentText:
// the commit of the text and its block index, the move and the carry of a replaced document's
// approval, the form of The Spec it is judged by (specFormCarry), with the read of the issues under
// its root, and the read of the written document's row its answer makes on the commit's
// transaction (loadArtifactRowByID).
var afterUploadText = append([]string{"docs.Ledger.CommitReading", "graphstore.QueueCaused", "docs.MoveApprovalAsk", "docs.CarryUploadedApproval"},
	specFormCarry...)

// callbacks are the func parameters functions outside the module hand the callbacks module calls
// pass them (Census.Callbacks).
var callbacks = map[string]Callback{
	"github.com/reearth/ygo/provider/websocket.Server.Apply": {Arg: 2, Param: 1,
		Runs: []string{
			"the function literal at internal/dispatch/docs/websocket.go:945 in docs.Service.onLoadDocument",
			"the function literal at internal/dispatch/docs/websocket.go:988 in docs.Service.onLoadDocument",
			"docs.servicePersistenceAdapter.StoreUpdateStored", "docs.servicePersistenceAdapter.StoreUpdateContext",
			"docs.servicePersistenceAdapter.StoreUpdate",
		},
		Reason: "Apply hands its callback transact, which runs the function it is handed inside the room's Doc.Transact (ygo " +
			"provider/websocket inject.go:361), whose commit fires the observers registered on the room's live document: the two " +
			"onLoadDocument registers as the room loads; those VerifyMark, applyCaptured and applyRemoteBatch hold while they run, which a " +
			"concurrent Apply's transaction meets since Apply holds no room lock across its callback, only signal a channel or copy the " +
			"update, so no summary keeps them and the walk has nothing of theirs to run; and ygo's own, of which only the " +
			"persistence queue runs module code on the committing goroutine: on a retired room persistStranded stores the update through " +
			"storeOne, which calls the adapter's StoreUpdateStored, StoreUpdateContext or StoreUpdate. No other code of the module observes " +
			"a live room's document; the function transact is handed is the call's own argument, which the walk enters with the function " +
			"that holds it"},
}

// resultOnly are the calls outside the module the walk of the capability route's writes passes,
// each computing only its result (Census.ResultOnly).
var resultOnly = map[string]string{
	"strings":                          "its functions compute their result from their arguments",
	"strconv":                          "its functions compute their result from their arguments",
	"errors":                           "its functions compute their result from their arguments; errors.As writes only through its pointer argument",
	"slices":                           "its functions compute their result from their arguments, and sort or modify only the slice they are given",
	"maps":                             "its functions compute their result from their arguments, and modify only the map they are given",
	"sort":                             "it orders the slice it is given and writes nothing else",
	"encoding/json":                    "it encodes and decodes values and writes nothing outside them",
	"fmt.Sprint":                       "it formats its arguments into its result",
	"fmt.Sprintf":                      "it formats its arguments into its result",
	"fmt.Sprintln":                     "it formats its arguments into its result",
	"fmt.Errorf":                       "it formats its arguments into a new error",
	"time.Time":                        "its value methods compute their result from the time",
	"time.Duration":                    "its value methods compute their result from the duration",
	"context.Background":               "it answers the empty context",
	"context.TODO":                     "it answers the empty context",
	"context.WithValue":                "it derives a new context from the one it is given and writes nothing",
	"context.WithCancel":               "it derives a new context from the one it is given and writes nothing",
	"context.WithCancelCause":          "it derives a new context from the one it is given and writes nothing",
	"context.WithoutCancel":            "it derives a new context from the one it is given and writes nothing",
	"context.WithTimeout":              "it derives a new context from the one it is given and writes nothing",
	"context.WithDeadline":             "it derives a new context from the one it is given and writes nothing",
	"context.WithTimeoutCause":         "it derives a new context from the one it is given and writes nothing",
	"context.WithDeadlineCause":        "it derives a new context from the one it is given and writes nothing",
	"context.Cause":                    "it answers the cause of the context's end",
	"context.Context":                  "its methods answer the context's deadline, end, error and values",
	"context.CancelFunc":               "it ends the context it was made with, which only the work under that context reads",
	"context.CancelCauseFunc":          "it ends the context it was made with, which only the work under that context reads",
	"bytes":                            "its functions compute their result from their arguments, and a Buffer's and a Reader's methods change only the value the caller holds",
	"unicode":                          "its functions compute their result from their arguments",
	"unicode/utf8":                     "its functions compute their result from their arguments",
	"unicode/utf16":                    "its functions compute their result from their arguments",
	"math":                             "its functions compute their result from their arguments",
	"cmp":                              "its functions compute their result from their arguments",
	"html":                             "its functions compute their result from their arguments",
	"mime":                             "its functions compute their result from their arguments",
	"encoding/hex":                     "it encodes its arguments into its result or the slice it is given",
	"encoding/base64":                  "it encodes and decodes its arguments into its result or the slice it is given",
	"encoding/binary":                  "it encodes and decodes its arguments into its result or the slice it is given",
	"encoding/json/jsontext":           "it reads JSON tokens from the reader it is given and writes nothing outside the decoder",
	"encoding/json/v2":                 "it encodes and decodes values and writes nothing outside them",
	"crypto/sha256":                    "its functions hash their arguments into their result",
	"crypto/subtle":                    "its functions compare their arguments",
	"hash/maphash":                     "a Hash hashes what it is written into its own state, which the caller holds",
	"container/list":                   "a List's methods change only the list the caller holds",
	"net/netip":                        "it parses and computes addresses from its arguments",
	"net/url":                          "it parses, escapes and builds URLs and query values from its arguments, and a Values' methods change only the map the caller holds",
	"regexp":                           "it compiles and matches expressions against its arguments",
	"net.SplitHostPort":                "it splits its argument",
	"net/http.DetectContentType":       "it reads the content type its argument's bytes show",
	"syscall.Errno.Error":              "it renders the error number",
	"time.Now":                         "it reads the clock",
	"time.Since":                       "it reads the clock",
	"time.Parse":                       "it parses its argument",
	"time.Unix":                        "it builds a time from its arguments",
	"time.UnixMilli":                   "it builds a time from its argument",
	"runtime.Callers":                  "it reads the calling goroutine's stack into the slice it is given",
	"runtime.CallersFrames":            "it reads the frames of the program counters it is given",
	"runtime.Frames.Next":              "it reads the next frame of the program counters it holds",
	"runtime/debug.Stack":              "it reads the calling goroutine's stack",
	"runtime/debug.SetMemoryLimit(-1)": "with a negative limit it answers the process's memory limit and sets nothing (runtime/debug's doc)",
	"crypto/rand.Read":                 "it reads the operating system's random source into the slice it is handed",
	"sync.Mutex.Lock":                  syncLockReason,
	"sync.Mutex.Unlock":                syncLockReason,
	"sync.RWMutex.Lock":                syncLockReason,
	"sync.RWMutex.Unlock":              syncLockReason,
	"sync.RWMutex.RLock":               syncLockReason,
	"sync.RWMutex.RUnlock":             syncLockReason,
	"log/slog": "a log line, no state the API serves: cmd/dispatch installs slog.New(slog.NewTextHandler(os.Stderr, nil)) as the default (startup_preflight.go), " +
		"and the other loggers it builds write to standard error or to the command's own output, a stream and no store",
	"reflect.DeepEqual":              reflectReason,
	"reflect.New":                    reflectReason,
	"reflect.PointerTo":              reflectReason,
	"reflect.TypeFor":                reflectReason,
	"reflect.TypeOf":                 reflectReason,
	"reflect.ValueOf":                reflectReason,
	"reflect.Zero":                   reflectReason,
	"reflect.StructField.IsExported": reflectReason,
	"reflect.StructTag.Get":          reflectReason,
	"reflect.Type.Elem":              reflectReason,
	"reflect.Type.Field":             reflectReason,
	"reflect.Type.Fields":            reflectReason,
	"reflect.Type.Implements":        reflectReason,
	"reflect.Type.Kind":              reflectReason,
	"reflect.Type.NumField":          reflectReason,
	"reflect.Type.String":            reflectReason,
	"reflect.Value.Elem":             reflectReason,
	"reflect.Value.Equal":            reflectReason,
	"reflect.Value.Field":            reflectReason,
	"reflect.Value.Index":            reflectReason,
	"reflect.Value.Interface":        reflectReason,
	"reflect.Value.IsNil":            reflectReason,
	"reflect.Value.IsValid":          reflectReason,
	"reflect.Value.Kind":             reflectReason,
	"reflect.Value.Len":              reflectReason,
	"reflect.Value.MapIndex":         reflectReason,
	"reflect.Value.MapKeys":          reflectReason,
	"reflect.Value.NumField":         reflectReason,
	"reflect.Value.Type":             reflectReason,

	// In-process state.
	"sync.Map.Load":                     inProcessReason,
	"sync.Map.LoadOrStore":              inProcessReason,
	"sync.Once.Do":                      inProcessReason + ": it runs the function it is handed once, which the walk follows",
	"sync.Pool.Get":                     inProcessReason,
	"sync.WaitGroup.Add":                inProcessReason,
	"sync.WaitGroup.Done":               inProcessReason,
	"sync.WaitGroup.Go":                 inProcessReason + ": it runs the function it is handed, which the walk follows",
	"sync.WaitGroup.Wait":               inProcessReason,
	"sync/atomic.Bool.CompareAndSwap":   inProcessReason,
	"sync/atomic.Bool.Load":             inProcessReason,
	"sync/atomic.Int64.Add":             inProcessReason,
	"sync/atomic.Int64.Load":            inProcessReason,
	"sync/atomic.Int64.Store":           inProcessReason,
	"sync/atomic.Pointer.Load":          inProcessReason,
	"sync/atomic.Pointer.Store":         inProcessReason,
	"sync/atomic.Uint64.Add":            inProcessReason,
	"sync/atomic.Uint64.CompareAndSwap": inProcessReason,
	"sync/atomic.Uint64.Load":           inProcessReason,
	"time.NewTicker":                    inProcessReason,
	"time.NewTimer":                     inProcessReason,
	"time.Ticker.Stop":                  inProcessReason,
	"time.Timer.Stop":                   inProcessReason,
	"crypto/hmac.New":                   "it builds a keyed hash in memory",
	"crypto/hmac.Equal":                 "it compares two MACs in constant time",
	"crypto/cipher.AEAD.Open":           "it decrypts and authenticates its argument into its result",
	"crypto/cipher.AEAD.Seal":           "it encrypts and authenticates its argument into its result",
	"hash.Hash.Sum":                     "it appends the hash's digest to its argument",
	"hash.Hash.Write":                   "it feeds the running sum the hash keeps in the process's memory, and returns no error (hash.Hash's doc)",
	"math/bits.OnesCount64":             "it counts its argument's set bits",
	"net/http.ParseTime":                "it parses an HTTP date",
	"time.Until":                        "it answers the time from the process's clock to its argument",
	"io.LimitReader":                    "it wraps a reader, reading nothing until its result is read",
	"io.TeeReader":                      "it wraps a reader and the writer it copies into, reading nothing until its result is read",
	"io.ReadAll":                        "it reads the reader it is handed to its end into its result",
	"os.Getenv":                         "it reads the process's environment",
	"os.ReadFile":                       "it reads a file",
	"runtime.GOMAXPROCS(0)":             "with 0 it reads the process's thread limit and sets nothing",
	"context.AfterFunc": "an in-process registration: it runs the function it is handed, which the walk follows, once its context ends, " +
		"and holds no state outside the process",
	"api.parentStatusConflict.Error fmt.Fprintf": "it formats into the strings.Builder the method builds its words in (parent_status_rule.go)",
	"specform.Message fmt.Fprintf":               "it formats into the strings.Builder specform's refusal builds its words in (message.go)",
	"specform.ChangesReason fmt.Fprintf":         "it formats into the strings.Builder specform's refusal builds its words in (message.go)",
	"auth.mac io.Writer.Write":                   "it writes into the HMAC the function builds (hmac.New, session.go), which hashes and stores nothing",
	"api.boundaryMask.Write io.Writer.Write": "it writes into the digest bodyDigest wraps it around (request_keys.go), a hash of the keyed body, " +
		"which stores nothing",
	"api.acquireGzip compress/gzip.Writer.Reset":            "it points a pooled compressor at the response it compresses, the route's own answer",
	"api.compressingWriter.pass compress/gzip.Writer.Write": "it compresses the route's own answer into the response",
	"api.drainingWriter.begin io.CopyN":                     "it drains the request's own body into io.Discard (body_drain.go)",
	"api.server.readFor net/http.NewResponseController":     "it reaches the request's own connection, to bound how long its body is read",
	"cipheraddr.Address.Format fmt.Fprintf":                 "it prints the address into the fmt.State fmt hands the method, fmt's own buffer for the value it formats (brokeraddr.go)",
	"cipheraddr.Address.Format fmt.FormatString":            "it rebuilds the directive from the fmt.State and the verb fmt hands the method, and writes nothing (brokeraddr.go)",
	"pgmigrate.LockTimeoutError.Error fmt.Fprintf":          "it formats into the strings.Builder the method builds its words in (lock.go)",
	"docs.pageUpdateRefusal.Error fmt.Fprintf":              "it formats into the strings.Builder the method builds its words in (page_update_check.go)",
	"accesslog.recorder.ReadFrom io.Copy":                   "it copies the body it is handed into the answer it records, the route's own response (accesslog.go)",
	"accesslog.recorder.ReadFrom io.ReaderFrom.ReadFrom":    "it hands the body to the ReadFrom of the answer it records, the route's own response (accesslog.go)",
	"accesslog.sourceRead.Read io.Reader.Read":              "it reads the streamed body it wraps for the server's copy into the route's own response (accesslog.go)",
	"agentloop.limitedBody.Read io.Reader.Read":             "it reads the provider's answer body it wraps, cut at its limit (transport.go)",
	"agentloop.limitedBody.Read sync/atomic.Bool.Store":     "it marks in the process's memory that the body ran past its limit (transport.go)",
	"agentloop.stopCheckedBody.Read io.Reader.Read":         "it reads the provider's stream body it wraps, watching for its message_stop (transport.go)",
	"api.compressingWriter.ReadFrom io.Copy":                "it copies the body it is handed into the answer it compresses, the route's own response",
	"api.compressingWriter.ReadFrom io.ReaderFrom.ReadFrom": "it hands the body to the ReadFrom of the answer it wraps, the route's own response",
	"api.drainedBody.Read io.Reader.Read":                   "it reads the request's own body it wraps, counting what was read (body_drain.go)",
	"api.pastAnswer.ReadFrom io.Copy":                       "it copies the body it is handed into the answer it wraps, or into io.Discard once refused (as_of_answer.go)",
	"api.pastAnswer.ReadFrom io.ReaderFrom.ReadFrom":        "it hands the body to the ReadFrom of the answer it wraps or holds, the route's own response",
	"api.successorWriter.ReadFrom io.Copy":                  "it copies the body it is handed into the answer it wraps, the route's own response",
	"api.successorWriter.ReadFrom io.ReaderFrom.ReadFrom":   "it hands the body to the ReadFrom of the answer it wraps, the route's own response",
	"api.taggingWriter.ReadFrom io.Copy":                    "it copies the body it is handed into the answer it wraps, the route's own response",
	"api.taggingWriter.ReadFrom io.ReaderFrom.ReadFrom":     "it hands the body to the ReadFrom of the answer it wraps or holds, the route's own response",
	"api.typedWriter.ReadFrom io.Copy":                      "it copies the body it is handed into the answer it wraps, the route's own response",
	"api.typedWriter.ReadFrom io.ReaderFrom.ReadFrom":       "it hands the body to the ReadFrom of the answer it wraps, the route's own response",
	"envoy.windowedBody.Read io.Reader.Read":                "it reads the listener's answer body it wraps (client.go)",
	"files.VerifyingReader.Read io.Reader.Read":             "it reads the stored object's body it wraps, checking its size and hash (store.go)",
	"githubapp.restBody.Read io.Reader.Read":                "it reads GitHub's answer body it wraps, cut at its limit (rest.go)",
	"oauthrefusal.readOf.Read io.Reader.Read":               "it reads the answer body it wraps, keeping its first bytes and error (record.go)",
	"clock.realTimer.Reset time.Timer.Reset":                "it resets the process's own timer the clock made, in-process state (clock.go)",
	"api.server.readFor net/http.ResponseController.SetReadDeadline": "it bounds how long the request's own connection is read, " +
		"a deadline of this process's socket",
	"api.spillWriter.Write os.File.Write": "it writes the keyed request's body to the temporary file readKeyedBody creates for that request " +
		"alone (os.CreateTemp, request_keys.go), which the request's keyedBody.close closes and removes",
}

// valueMethods are the methods the walk of the capability route's writes reaches only through a
// value whose type the census reads from conversions alone (Census.ValueMethods).
var valueMethods = map[string]string{
	"bus.severableConn.Write": "it writes to the NATS connection's socket: a severableConn is the net.Conn the bus's dialer (severableDialer.Dial, sever.go) " +
		"makes for nats.go, at the listener's start, and only nats.go writes to it, so no value the capability route's walk holds is one",
	"docs.processHeaderConn.Write": "it writes to a document socket's hijacked connection: processHeaderWriter.Hijack (socket_admission.go) makes it for the " +
		"websocket upgrade of a document socket's request, and only that upgrade and ygo's room write to it, so no value the capability route's walk holds is one",
	"docs.socketEndConn.Write": "it writes ygo's frames to a document socket's hijacked connection: awarenessLimitWriter.Hijack (awareness_limit.go) makes it " +
		"on a document socket's upgrade, and only ygo's websocket writer writes to it, so no value the capability route's walk holds is one",
	"docs.awarenessLimitConn.Read": "it reads the frames a document socket's peer sends: awarenessLimitWriter.Hijack (awareness_limit.go) makes it over the " +
		"hijacked connection on a document socket's upgrade and resets the upgrade's reader onto it, and only ygo's websocket reader reads it, so no value " +
		"the capability route's walk holds is one",
}

// syncLockReason is why the walk passes a lock of package sync.
const syncLockReason = "an in-process lock, no state outside the process"

// inProcessReason is why the walk passes the in-process state of packages sync, sync/atomic and
// time.
const inProcessReason = "in-process state, no state outside the process"

// reflectReason is why the walk passes a method or function of package reflect it names: each calls
// no function of its value, so Value.Call, Value.CallSlice and every route to a Method value stay
// reported.
const reflectReason = "it reads or builds a type or a value and calls no function of it"

// thirdParty are the functions and methods of another module the walk of the capability route's
// writes passes (Census.ThirdParty), each read against the version go.mod requires.
var thirdParty = withThirdPartyLists(map[string]ThirdPartyRead{
	"github.com/google/uuid.Parse":       {Module: uuidModule, Version: uuidVersion, Reason: "it parses its argument"},
	"github.com/google/uuid.UUID.String": {Module: uuidModule, Version: uuidVersion, Reason: "it renders the id"},
	"github.com/google/uuid.NewString":   {Module: uuidModule, Version: uuidVersion, Reason: "it reads crypto/rand into a new id and writes nothing"},
	"github.com/google/uuid.Must":        {Module: uuidModule, Version: uuidVersion, Reason: "it answers the id it is handed, and panics on the error beside it (uuid.go)"},
	"github.com/google/uuid.NewRandomFromReader": {Module: uuidModule, Version: uuidVersion, Followed: []string{"pmdoc.blockIDBytes.Read"},
		Reason: "it reads sixteen bytes from the reader it is handed through io.ReadFull and sets the id's version and variant bits (version4.go); " +
			"the module hands it pmdoc's blockIDEntropy alone (block_ids.go), whose Read the walk follows"},
	"golang.org/x/text/cases.Lower": {Module: textModule, Version: textVersion, Reason: "it builds a caser"},
	"golang.org/x/text/cases.Upper": {Module: textModule, Version: textVersion, Reason: "it builds a caser"},
	"golang.org/x/text/cases.Caser.String": {Module: textModule, Version: textVersion,
		Reason: "it maps its argument into its result, changing only the caser the caller holds"},
	"golang.org/x/text/cases.Fold":               {Module: textModule, Version: textVersion, Reason: "it builds a caser"},
	"golang.org/x/text/unicode/norm.Form.String": {Module: textModule, Version: textVersion, Reason: "it maps its argument into its normal form"},
	"github.com/coreos/go-oidc/v3/oidc.IDToken.Claims": {Module: oidcModule, Version: oidcVersion,
		Reason: "it decodes the claims the token holds into its argument"},
	"authelia.com/provider/oauth2.ErrorToRFC6749Error": {Module: autheliaModule, Version: autheliaVersion,
		Reason: "it answers its argument as an RFC 6749 error, or a new one wrapping it"},
	"authelia.com/provider/oauth2/handler/rfc9449.ParseProof": {Module: autheliaModule, Version: autheliaVersion,
		Reason: "it parses the proof and checks its header, key and signature, and stores nothing"},
	"golang.org/x/oauth2.Token.Extra": {Module: oauth2Module, Version: oauth2Version, Reason: "it reads a field of the token's raw response"},
	"authelia.com/provider/oauth2/handler/rfc9449.DefaultStrategy.ValidateResourceAccess": {Module: autheliaModule, Version: autheliaVersion,
		Reason: "it checks the DPoP proof against the token and asks the strategy's configuration and storage, which the verifier hands it " +
			"(ciphertoken.Options.Replay, cmd/dispatch/startup_auth.go; brokertoken.go: proofConfig, withoutNonces), whether the proof is spent",
		Followed: []string{
			"ciphertoken.proofConfig.GetDPoPAllowedJWSAlgorithms", "ciphertoken.proofConfig.GetDPoPClockSkew", "ciphertoken.proofConfig.GetDPoPProofLifespan",
			"ciphertoken.proofConfig.GetDPoPNonceLifespan", "ciphertoken.withoutNonces.CreateDPoPNonce", "ciphertoken.withoutNonces.IsDPoPNonceValid",
			"dpopreplay.DPoPProofs.CheckAndSetDPoPProofUsed",
		}},
	"github.com/coreos/go-oidc/v3/oidc.IDTokenVerifier.Verify": {Module: oidcModule, Version: oidcVersion,
		Reason: "it checks the token's claims and hands its signature to the key set the module gives it (oidc.keySet, keyset.go; " +
			"gooidc.NewVerifier in verifier.go and iap.go)",
		Followed: []string{"oidc.keySet.VerifySignature"}},
	"github.com/coreos/go-oidc/v3/oidc.NewProvider": {Module: oidcModule, Version: oidcVersion,
		Reason: "it GETs the issuer's discovery document (<issuer>/.well-known/openid-configuration) with the context's HTTP client or " +
			"http.DefaultClient, refuses one that names another issuer, and answers a Provider of its fields and its body (oidc.go): an " +
			"outbound read that writes nothing of the module's, which oidc.newKeys and oidc.discoverCodeFlow make at an issuer's first use"},
	"github.com/coreos/go-oidc/v3/oidc.Provider.Claims": {Module: oidcModule, Version: oidcVersion,
		Reason: "it unmarshals the discovery document's body the provider holds into its argument (oidc.go)"},
	"github.com/coreos/go-oidc/v3/oidc.Provider.Endpoint": {Module: oidcModule, Version: oidcVersion,
		Reason: "it answers the authorization, device and token endpoints the provider holds (oidc.go)"},
	"github.com/coreos/go-oidc/v3/oidc.NewVerifier": {Module: oidcModule, Version: oidcVersion,
		Reason: "it answers a verifier of the issuer, key set and config it is handed (verify.go), reading and storing nothing"},
	"github.com/grafana/ai-sdk/providers/azure.NewAnthropic": {Module: grafanaAzureModule, Version: grafanaAzureVersion,
		Reason: "it checks its model and deployment names, builds the foundry config's request options, reads ANTHROPIC_CUSTOM_HEADERS and " +
			"answers a model of them (anthropic.go), calling and sending nothing until the model is used"},
	"github.com/grafana/ai-sdk/providers/anthropic.WithRequestOptions": {Module: grafanaAnthropicModule, Version: grafanaAnthropicVersion,
		Reason: "it answers an option that appends the request options it is handed to the model it is applied to (options.go)"},
	"github.com/anthropics/anthropic-sdk-go/option.WithHTTPClient": {Module: anthropicModule, Version: anthropicVersion,
		Reason: "it answers an option that sets the request config's HTTP client to the one it is handed (requestoption.go)"},
	"github.com/anthropics/anthropic-sdk-go/option.WithMaxRetries": {Module: anthropicModule, Version: anthropicVersion,
		Reason: "it answers an option that sets the request config's retry count (requestoption.go)"},
	"github.com/go-jose/go-jose/v4.ParseSignedCompact": {Module: joseModule, Version: joseVersion,
		Reason: "it splits and decodes the compact serialization of a JWS it is handed into the JSONWebSignature it answers (jws.go), storing nothing"},
	"github.com/go-jose/go-jose/v4.JSONWebSignature.Verify": {Module: joseModule, Version: joseVersion,
		Reason: "it checks the signature against the key it is handed and answers the payload (signing.go); the key oidc.keySet hands it is a " +
			"crypto.PublicKey that oidc.Keys selects from a parsed set (selectKey, keys.go), no module type that could call back into the module"},
	"golang.org/x/sync/singleflight.Group.Do": {Module: syncModule, Version: syncVersion,
		Reason: "an in-process deduplication of calls: it runs the function it is handed, which the walk follows, and holds no state outside the process"},
	"golang.org/x/sync/singleflight.Group.DoChan": {Module: syncModule, Version: syncVersion,
		Reason: "an in-process deduplication of calls: it runs the function it is handed, which the walk follows, and holds no state outside the process"},
})

// The modules ThirdParty's entries name, at the versions go.mod requires.
const (
	uuidModule      = "github.com/google/uuid"
	uuidVersion     = "v1.6.0"
	textModule      = "golang.org/x/text"
	textVersion     = "v0.45.0"
	goldmarkModule  = "github.com/yuin/goldmark"
	goldmarkVersion = "v1.8.6"
	oidcModule      = "github.com/coreos/go-oidc/v3"
	oidcVersion     = "v3.21.0"
	autheliaModule  = "authelia.com/provider/oauth2"
	autheliaVersion = "v0.3.3"
	oauth2Module    = "golang.org/x/oauth2"
	oauth2Version   = "v0.38.0"
	syncModule      = "golang.org/x/sync"
	syncVersion     = "v0.25.0"
	ygoModule       = "github.com/reearth/ygo"
	ygoVersion      = "v1.55.1-legion.26"
	joseModule      = "github.com/go-jose/go-jose/v4"
	joseVersion     = "v4.1.6"

	grafanaAzureModule      = "github.com/grafana/ai-sdk/providers/azure"
	grafanaAzureVersion     = "v0.1.0-alpha.1"
	grafanaAnthropicModule  = "github.com/grafana/ai-sdk/providers/anthropic"
	grafanaAnthropicVersion = "v0.1.0-alpha.3"
	anthropicModule         = "github.com/anthropics/anthropic-sdk-go"
	anthropicVersion        = "v1.84.0"
)

// goldmarkChanges are goldmark's methods and functions, by their package within the module, that
// change only the tree, the parser context or the reader the caller built, or visit a tree with
// the walker it is handed, which the walk follows.
var goldmarkChanges = []string{
	"ast.BaseNode.RemoveChild", "ast.BaseNode.SetAttribute", "ast.BaseNode.SetPos", "ast.NewRawTextSegment", "ast.Node.InsertAfter",
	"ast.Node.InsertBefore", "ast.Node.RemoveChild", "ast.Node.ReplaceChild", "ast.Node.SetAttribute", "ast.Walk", "parser.Context.Get",
	"parser.Context.Set", "parser.NewContext", "parser.WithContext", "text.NewReader",
}

// ygoReads are ygo's methods and functions, by their package within the module, that encode or
// decode a buffer the caller holds, or read an awareness's states under its own in-process lock.
var ygoReads = []string{
	"awareness.Awareness.EncodeUpdate", "awareness.Awareness.GetStates", "encoding.Decoder.ReadVarString", "encoding.Decoder.ReadVarUint",
	"encoding.Decoder.Remaining", "encoding.EncodeBytes", "encoding.Encoder.WriteRaw", "encoding.Encoder.WriteVarString",
	"encoding.Encoder.WriteVarUint", "encoding.NewDecoder",
}

// goldmarkParse is goldmark's parse and the parser it hands out: the parse runs every block and
// inline parser and every transformer registered with it, which the module registers
// (pmdoc/display.go, parse.go, table.go and its extensions), so the walk enters each method of
// each type of the module that implements one of those interfaces.
var goldmarkParse = map[string]ThirdPartyRead{
	goldmarkModule + ".Markdown.Parser": {Module: goldmarkModule, Version: goldmarkVersion, Reason: "it answers the parser the Markdown was built with"},
	goldmarkModule + "/parser.Parser.Parse": {Module: goldmarkModule, Version: goldmarkVersion,
		Reason: "it parses the reader into a tree with the parsers and transformers registered with it",
		FollowedInterfaces: []string{
			goldmarkModule + "/parser.BlockParser", goldmarkModule + "/parser.InlineParser", goldmarkModule + "/parser.ASTTransformer",
			goldmarkModule + "/parser.ParagraphTransformer",
		}},
}

// goldmarkReads are goldmark's methods and functions, by their package within the module, that
// read its tree, a segment of its source or a byte without changing anything.
var goldmarkReads = []string{
	"ast.Node.Kind", "ast.Node.Type", "ast.Node.Parent", "ast.Node.FirstChild", "ast.Node.LastChild", "ast.Node.NextSibling",
	"ast.Node.PreviousSibling", "ast.Node.ChildCount", "ast.Node.HasChildren", "ast.Node.Lines", "ast.Node.Pos", "ast.Node.Attribute",
	"ast.Node.HasBlankPreviousLines", "ast.BaseNode.Attribute", "ast.BaseNode.AttributeString", "ast.BaseNode.ChildCount",
	"ast.BaseNode.FirstChild", "ast.BaseNode.LastChild", "ast.BaseNode.NextSibling", "ast.BaseNode.Parent", "ast.BaseNode.Pos",
	"ast.BaseNode.PreviousSibling", "ast.BaseBlock.Lines", "ast.Text.HardLineBreak", "ast.Text.SoftLineBreak", "ast.Text.IsRaw",
	"ast.Text.Value", "ast.AutoLink.Label", "ast.FencedCodeBlock.Language", "ast.HTMLBlock.HasClosure", "ast.List.IsOrdered",
	"ast.NodeKind.String", "extension/ast.Alignment.String", "text.Segment.IsEmpty", "text.Segment.Value", "text.Segment.WithStart",
	"text.Segment.WithStop", "text.Segments.At", "text.Segments.Len", "util.FindClosure", "util.FindEmailIndex", "util.FindURLIndex",
	"util.IsBlank", "util.IsPunct", "util.IsPunctRune", "util.IsSpace", "util.IsSpaceRune", "util.ToRune",
}

// withThirdPartyLists is reads with an entry for each of goldmarkReads, goldmarkChanges and
// ygoReads, and each of goldmarkParse.
func withThirdPartyLists(reads map[string]ThirdPartyRead) map[string]ThirdPartyRead {
	for _, name := range goldmarkReads {
		reads[goldmarkModule+"/"+name] = ThirdPartyRead{Module: goldmarkModule, Version: goldmarkVersion,
			Reason: "it reads goldmark's tree, a segment of its source or a byte, and changes nothing"}
	}
	for _, name := range goldmarkChanges {
		reads[goldmarkModule+"/"+name] = ThirdPartyRead{Module: goldmarkModule, Version: goldmarkVersion,
			Reason: "it changes only the tree, the parser context or the reader the caller built, or visits a tree with the walker it is handed"}
	}
	for _, name := range ygoReads {
		reads[ygoModule+"/"+name] = ThirdPartyRead{Module: ygoModule, Version: ygoVersion,
			Reason: "it encodes or decodes a buffer the caller holds, or reads an awareness's states under its in-process lock"}
	}
	maps.Copy(reads, goldmarkParse)
	return reads
}

// statusAnswerers are the server's functions whose int result is a code's status.
var statusAnswerers = map[string]string{
	"api.refusalPair": "it answers the status the request's API version gives the code it is given (renderCode), so the code is the refusal",
	"api.renderCode": "it answers the status the version gives the code it is given, or the call's status for a code whose status is the call's, " +
		"and 500 INTERNAL for a code the version does not answer, which is no refusal",
}

// statusReaders are net/http's functions that write a status the census reads.
var statusReaders = map[string]StatusReader{
	"net/http.Error":    {Argument: 2, Reason: "it writes its code argument as the status"},
	"net/http.Redirect": {Argument: 3, Reason: "it writes its code argument as the status"},
	"net/http.NotFound": {Argument: -1, Statuses: []int{404}, Reason: "it writes 404"},
	"net/http.ServeContent": {Argument: -1, Statuses: []int{412, 416}, Reason: "it answers a precondition the request's headers state with 412, and a range " +
		"it cannot serve with 416"},
	"net/http.ServeFile": {Argument: -1, Statuses: []int{412, 416}, Reason: "it answers a precondition the request's headers state with 412, and a range " +
		"it cannot serve with 416"},
	"net/http.ServeFileFS": {Argument: -1, Statuses: []int{412, 416}, Reason: "it answers a precondition the request's headers state with 412, and a range " +
		"it cannot serve with 416"},
}

// noStatus are the functions outside the module that take the ResponseWriter and write no status.
var noStatus = map[string]string{
	"net/http.MaxBytesReader": "it bounds the body's reads: a read past the bound returns *http.MaxBytesError to its caller, and it writes no status",
	"net/http.NewResponseController": "it builds the controller over the ResponseWriter and writes nothing; each method is judged at its own call, " +
		"and a Hijack call is a status site of its own",
	"net/http.ResponseController.Flush":            "it sends what the writer holds, with 200 where no status was written yet, which is no refusal",
	"net/http.ResponseController.SetReadDeadline":  "it sets the connection's read deadline and writes nothing",
	"net/http.ResponseController.SetWriteDeadline": "it sets the connection's write deadline and writes nothing",
	"net/http.ResponseController.EnableFullDuplex": "it lets the handler read the body while it writes, and writes nothing",
}

// notFoundReads are the functions whose value use of pgx.ErrNoRows is a read's own not-found
// (Census.NotFoundReads).
var notFoundReads = map[string]string{
	"store.batchRow.Scan": "it answers pgx.ErrNoRows where the statement its caller queued with Queued.QueryRow returned no row " +
		"(writebatch.go): the not-found of that read of one row, its own, as pgx's Row.Scan answers it for a QueryRow",
	"api.server.loadAsk": "an ask its request's caller does not see, which the hidden-target row marks on ctx (hidesID), answers pgx.ErrNoRows " +
		"in place of its read of the ask by its id: the not-found that read answers for an id no ask has, which the census counts at the read; " +
		"the judges read the ask through loadAsk on the context the row's judge marks the same way (judgeSeenTarget, seenStepTarget)",
	"api.server.loadAskOwnerForTransition": "an ask ctx marks hidden (hidesID) answers pgx.ErrNoRows in place of its read of the ask's owner " +
		"by the ask's id (askOwnerForTransitionQuery): the not-found that read answers for an id no ask has, which the census counts at the read " +
		"and its same-read stop holds; on PUT /api/v2/asks/{id}/state the handler reads the ask through loadAsk by the same id on the same " +
		"context first, and the judge on the context judgeSeenTarget marks, each answering a marked id as this function does",
	"api.issueStatus": "an issue ctx marks as one its request's caller does not see (hidesIssue) answers pgx.ErrNoRows in place of its read " +
		"of the issue by its key (issueStatusStatement through read): the not-found that read answers for a key no issue has, which the census " +
		"counts at the read; only the hidden-target row marks an issue, for a comment's create (seenTargetRule), and its judge marks the " +
		"check's context the same way (judgeSeenTarget, seenStepTarget)",
}

// mappings are the 4xx mappings of errors declared outside the module that the error writers make,
// and the unique violations a route's walk answers with a refusal (Census.Mappings), as
// readMappings' inventory of the server lists them.
var mappings = []Mapping{
	{In: handlerErrorName, Err: notFoundName, Code: "NOT_FOUND",
		Reason: "a read of one row that finds none, or a value use of pgx.ErrNoRows: the census counts each where it is made, a read's not-found " +
			"at the read and a value use in its function, which the route's judge reaches or a site stop pins"},
	{In: "api.writeExternalLinks", Err: pgErrorName, Constraint: "issue_external_links_url", Code: "EXTERNAL_LINK_TAKEN",
		Reason: "another issue's commit took a URL after refuseTakenExternalLinks read the links' owners in the write's read phase; the " +
			"function's site stop holds the refusal"},
	{In: "api.server.createProjectFrom", Err: pgErrorName, Constraint: "projects_pkey", Code: "PROJECT_EXISTS",
		Reason: "a create of the same key committed after heldProjectKeyRefusal read the projects row in the write's transaction; the function's " +
			"site stop holds the refusal"},
	{In: "api.server.createProjectFrom", Err: pgErrorName, Constraint: "project_rank_orders_pkey", Code: "PROJECT_EXISTS",
		Reason: "a delivery-rank setting of the key committed after heldProjectKeyRefusal read the project_rank_orders row in the write's " +
			"transaction; the function's site stop holds the refusal"},
}

// serveHTTP are the calls of a handler outside the module that write no status the census must
// read.
var serveHTTP = map[SiteKey]string{}

// stopsHeld is what each stop of Stops holds (Census.Held). CAPABILITY_CENSUS_HELD_OUT=<path>
// makes the census write the lines it finds there, to be read against each stop's reason before
// they replace these.
//
//go:embed stops_held.txt
var stopsHeld string

// walkStops are the functions of the server the walk does not enter, but the writers.
var walkStops = map[string]WalkStop{
	"api.checkGoingArguments":       {Kind: Holds, Reason: "the tool schema judges the call's shape, which the capability route refuses 400 INVALID_BODY before any step"},
	"api.server.keyedWrites":        {Kind: Holds, Reason: "the keyed layer judges the request's Idempotency-Key, which no step sends"},
	"api.server.refuseChangedLogin": {Kind: Holds, Reason: "it judges the request's Dispatch-Login header, which no step sends"},
	"api.server.withinGoingRun":     {Kind: Holds, Reason: "a step is judged as the call made for no going run"},
	"api.server.asOfGate":           {Kind: Holds, Reason: "it answers an as_of query, which the going call never sends"},
	"api.server.optionalActor":      {Kind: Holds, Reason: "the caller's own resolution, which runs for the capability request itself"},
	"api.server.queueIssueComment": {Kind: Holds, Reason: "the comment a write of this process leaves on an issue, at a visibility the code fixes: on a route a step can be " +
		"planned for it is the system actor's comment of a status change, whose graph writes are over a node and words the server builds, which policy.actor reaches " +
		"only as a code span cut to 64 runes; the outage route's join puts its body's kind, subject and last_error into the words (outageJoinComment), but no step " +
		"can be planned for POST /api/v2/projects/{key}/legion-outages, which no going tool writes and no CLI binding names, and POST /api/v2/issues hands " +
		"createIssueFrom no outage"},
	"api.server.missingDocumentAnswer": {Kind: Holds, Reason: "the not-found answer of a path target, which judgeStep answers at-call TARGET_NOT_READABLE where the target is missing or unreadable"},
	"api.missingAskAnswer":             {Kind: Holds, Reason: "the not-found answer of a path target, which judgeStep answers at-call TARGET_NOT_READABLE where the target is missing or unreadable"},
	"api.seenBy":                       {Kind: Holds, Reason: "a viewer filter: its access predicate (access.CredentialCovers) leaves out of an answer's body what the caller may not read, and answers no not-found"},
	"docs.LoggedError":                 {Kind: Holds, Reason: "it renders an error for the operator's log line, and refuses nothing"},
	"api.server.readThroughPullRequests": {Kind: Drops, Reason: "it stores what GitHub says about a commit's pull requests after the result's own transaction committed " +
		"(delivery.Attributor.ReadThroughCommitPulls), and a failure is only logged: its writes are the pull requests, their heads and former heads, their link " +
		"and commit reads, the branch's commits, the check states it moves to a head's new key, the effects it applies once (applied_deliveries), and the " +
		"owner locks and events that record them"},
	"api.blockContent": {Kind: Drops, Reason: "a typed block's content for its tree, rendered apart from its document: a content pmdoc.Render refuses is logged " +
		"and answered empty, so it refuses nothing"},
	"api.searchHitSnippet": {Kind: Drops, Reason: "a search hit's snippet and its tree, which scanSearchRows reads into an answer's body, as the related-item check of a " +
		"write's advice does after its commit: pmdoc.SearchSnippet answers its cut and no error, and a trace of the hit's source that fails or that the parse " +
		"refuses is logged and the hit answered with its snippet's plain tree and no ordinals, so it refuses nothing"},
	"api.storedMarkdown":     {Kind: Drops, Reason: "the near-copy gate's reading of a spec as the store would hold it: markdown the parse or the render refuses is handed back as it came, so it refuses nothing"},
	"api.readDocumentBlocks": {Kind: Drops, Reason: "the advice's count of a document's blocks: markdown the parse refuses leaves the count out of the advice, so it refuses nothing"},
	"api.server.anchorBlock": {Kind: Drops, Reason: "the anchor's block position in a comment's or an ask's answer: a document it cannot read leaves the answer without " +
		"the position, naming the read's code in anchor_block_error, and it answers no error, only whether its read failed once the request had ended, which each " +
		"caller answers as that end (ctx.Err()), so it refuses nothing"},
	"api.decodeV2Body":       {Kind: Holds, Reason: "the decoder judges the request's shape, and judgeStep decodes the step's body through it"},
	"api.builtDisplayTree":   {Kind: Drops, Reason: "it answers a text's display tree and drops any refusal of pmdoc.DisplayJSONOf's parse, so no refusal beneath it reaches an answer"},
	"api.judgedDisplayExact": {Kind: Drops, Reason: "it answers whether the parse takes a text whole and drops any refusal of pmdoc.DisplayExact's parse, so no refusal beneath it reaches an answer"},
	"api.server.storeDisplayTreesIn": {Kind: Drops, Reason: "it hands the store of the display trees of the texts a committed write stored to storeTreesDetached, " +
		"detached work whose failure is logged, so no refusal beneath it is the call's answer"},
	"api.server.storeEventDisplayTrees": {Kind: Drops, Reason: "it hands the store of the display trees of the texts the published events carry to storeTreesDetached, " +
		"detached work whose failure is logged, so no refusal beneath it is the call's answer"},
	"api.displayTreeReader.storeOf": {Kind: Drops, Reason: "it hands the store of the display trees a read built for itself to storeTreesDetached, " +
		"detached work whose failure is logged, so no refusal beneath it is the call's answer"},
	"api.discardLedger": {Kind: Drops, Reason: "it ends the request's ledger (docs.Ledger.Discard), whose one work that can refuse is the document settlement it " +
		"arms for a live write whose settlement waited on it (finishLiveWrite, scheduleSettleAfterLocked): that settlement runs on the timer goroutine of the " +
		"document service's clock (AfterFunc) after the request has answered, and followUpSettlement logs a failed one (retrySettle), so no refusal beneath it " +
		"is the call's answer"},
	"api.server.scheduleSettlement": {Kind: Drops, Reason: "it queues the document's settlement once the request's transaction has committed " +
		"(docs.Service.ScheduleSettlement, scheduleSettleAfterLocked): that settlement runs on the timer goroutine of the document service's clock (AfterFunc) " +
		"after the request has answered, and followUpSettlement logs a failed one (retrySettle), so no refusal beneath it is the call's answer"},
	"docs.Service.scheduleSettleAfterLocked": {Kind: Drops, Reason: "it arms the room's settlement on a timer of the document service's clock " +
		"(s.clock.AfterFunc) and answers nothing: the settlement runs on that timer's goroutine after the request has answered, wherever a write or a " +
		"read (a fork's forkPoint) scheduled it, and followUpSettlement logs a failed one and arms it again (retrySettle), so no refusal beneath it is " +
		"the call's answer"},
	"api.mentionSender.serve": {Kind: Drops, Reason: "the mention sender's lane worker, which runs on a goroutine of its own (work.Go, from queueLocked " +
		"and unpark) and sends the attempts a comment queued once its transaction committed (enqueue): it answers nothing, and a send that fails is logged " +
		"where it is made (sendCommentMention), so no refusal beneath it is the call's answer"},
	"api.drainingWriter.begin": {Kind: Holds, Reason: "the drain's answer to a body past the route's limit (BodyLimit), that limit's 413, which it writes in place of whatever " +
		"answer the handler began, whatever error that answer was made of: judgeStep holds a step's body to the same limit and refusal first " +
		"(judgeBodyDrain, through bodyBoundOf), and an upload's step comes in a capability request held to a JSON body's limit, below an upload's"},
}

// siteStops are the refusals of the server the census does not count, by the function that makes
// them and their code (an access predicate's not-found by the predicate's name), each with how
// many of them the function makes: the reason holds for those alone, so a function that makes
// another number of them is reported, a refusal of the same code added beside them included.
var siteStops = map[string]map[string]SiteStop{
	"api.lockPatchOwnersAndParent": {"PARENT_CONTENDED": {Count: 1, Reason: "a bounded retry whose target another writer moved at every attempt, which no read can judge"}},
	"api.server.planStatusChange":  {"PARENT_CONTENDED": {Count: 1, Reason: "a bounded retry whose target another writer moved at every attempt, which no read can judge"}},
	"api.server.answerContendedClaim": {
		"CLAIM_CONTENDED": {Count: 1, Reason: "a bounded retry whose claim holder another writer moved at every attempt, which no read can judge"},
	},
	"api.server.recordResultWithFreshWords": {"CHECK_CONTENDED": {Count: 1, Reason: "a bounded retry whose check another writer reworded at every attempt, which no read can judge"}},
	"api.server.writeComment":               {"ROUTE_CHANGED": {Count: 1, Reason: "a bounded retry whose delivery route another writer moved at every attempt (resolveThenLock), which no read can judge"}, "": {Count: 21, Reason: unreadOriginsReason}},
	"api.server.deliverMessageResuming":     {"MESSAGE_TARGET_CHANGED": {Count: 1, Reason: "a bounded retry whose target another writer moved at every attempt (resolveThenLock), which no read can judge"}},
	"api.server.writeIssue":                 {"RANK_CONTENDED": {Count: 1, Reason: "a bounded retry whose board placement another writer moved at every attempt, which no read can judge"}},
	"api.writeReasoningNodes": {
		"NODE_GONE": {Count: 1, Reason: "the store's write finds the document a lens stands on removed while the write waited for the issue's owner lock (graphstore.NoDocumentRowError), another writer's change, which no read can judge"},
	},
	"api.server.syncProjectSources": {
		"SOURCE_NOT_FOUND": {Count: 1, Reason: "the import's own listing of the project's sources, which the sync reaches only after projectSourcesRefusal read them: only another writer's removal of every source in between makes it refuse, which no read can judge"},
	},
	"api.writeExternalLinks": {
		"EXTERNAL_LINK_TAKEN": {Count: 1, Reason: "the unique index's own branch, the answer to a race after refuseTakenExternalLinks read the links' owners in the write's read phase"},
	},
	"api.server.createProjectFrom": {
		"":               {Count: 1, Reason: unreadOriginsReason},
		"PROJECT_EXISTS": {Count: 2, Reason: "each unique index's own branch, the answer to a race after heldProjectKeyRefusal read both rows the indexes guard in the write's transaction"},
	},
	"api.markStatusChangeFinished":   {"KEY_IN_FLIGHT": {Count: 1, Reason: keyedReason}},
	"api.server.resumedStatusChange": {"KEY_IN_FLIGHT": {Count: 1, Reason: keyedReason}},
	"api.server.replayedUploadV1": {"NOT_FOUND": {Count: 1, Reason: "the keyed layer's replay of an /api/v1 upload whose Idempotency-Key a committed " +
		"upload holds, which reads the version that upload stored (uploadRecovery): the layer judges the request's Idempotency-Key, which no step sends"}},
	"api.server.readIssueCreate": {
		"access.CredentialCovers": {Count: 1, Reason: "the read of the body-named project, a target readStepTargets judges, which answers at-call TARGET_NOT_READABLE where it is missing or unreadable"},
	},
	"api.server.createIssueFrom": {
		"":                      {Count: 19, Reason: unreadOriginsReason},
		"ROLE_HOLDER_FORBIDDEN": {Count: 1, Reason: "the refusal of an outage create (outage set) whose caller is not the project's proven daemon: only the outage route sets one, and POST /api/v2/issues passes none, so no step meets it"},
	},
	"api.FindNodeUnderIssue": {
		"NOT_FOUND": {Count: 2, Reason: "the read of a lens's on or triggered_by, a body-named row readStepTargets judges as a target, which answers an address that decodes to no node, a missing node and one the caller may not see alike"},
	},
	"api.writeDesignGates": {
		"NOT_FOUND": {Count: 1, Code: "e4f8de11279c3f13", Insert: "design_gate_publications", Upsert: true, Reason: "both forms of the statement its QueryRow builds INSERT one " +
			"VALUES tuple into design_gate_publications ON CONFLICT (issue) DO UPDATE with no WHERE, RETURNING, which returns the inserted row or the one " +
			"it updated: a VALUES tuple answers one row whatever a request gives, and no tuple at all is a syntax error, not pgx.ErrNoRows; the WITH's " +
			"inserts into design_gates and design_gate_changes add no row to its RETURNING, and design_gate_publications has no trigger, rule or row " +
			"security that drops the row"},
	},
	// The resolution of a path's targets, which judgeStep answers through the same cores: their
	// not-found answer and the caller's read rule alone. Each other refusal they make or reach
	// counts as a rule of each route whose handler reaches them.
	"api.server.resolvePathValue":     {"": {Count: 1, Reason: targetReason}},
	"api.server.requireIssueV2":       {"ISSUE_NOT_FOUND": {Count: 1, Reason: targetReason}},
	"api.server.requireAskV2":         {"ASK_NOT_FOUND": {Count: 1, Reason: targetReason}},
	"api.server.askV2ByID":            {"ASK_NOT_FOUND": {Count: 1, Reason: targetReason}},
	"api.server.requireCommentV2":     {"COMMENT_NOT_FOUND": {Count: 1, Reason: targetReason}},
	"api.server.requireMessageV2":     {"MESSAGE_NOT_FOUND": {Count: 1, Reason: targetReason}},
	"api.server.requireReadMessageV2": {"MESSAGE_NOT_FOUND": {Count: 1, Reason: targetReason}},
	"api.server.requireReadCommentV2": {"COMMENT_NOT_FOUND": {Count: 1, Reason: targetReason}},
	"api.server.requireReadAskV2":     {"ASK_NOT_FOUND": {Count: 1, Reason: targetReason}},
	"api.server.requireReadResultV2":  {"RESULT_NOT_FOUND": {Count: 1, Reason: targetReason}},
	"api.readRetractedResult":         {"RESULT_NOT_FOUND": {Count: 1, Reason: targetReason}},
	"api.loadArtifactRowByIDWith":     {"ARTIFACT_NOT_FOUND": {Count: 1, Reason: targetReason}},
	"api.server.loadProject":          {"PROJECT_NOT_FOUND": {Count: 1, Reason: targetReason}},
	"api.server.callerReads":          {"api.viewerReads": {Count: 1, Reason: targetReason}},
	"api.server.requireCommentReads":  {"NOT_FOUND": {Count: 1, Reason: targetReason}},
	"api.server.requireMessageReads":  {"NOT_FOUND": {Count: 1, Reason: targetReason}},
	"api.server.requireAskReads":      {"NOT_FOUND": {Count: 1, Reason: targetReason}},
	"api.viewerReadsRow":              {"api.viewerReads": {Count: 1, Reason: targetReason}},
	"api.server.hiddenRowRefusal": {
		"PROJECT_SCOPE":         {Count: 1, Reason: hiddenScopeReason},
		"DELEGATION_ONLY_TOKEN": {Count: 1, Reason: hiddenScopeReason},
	},
	"api.server.readsDocumentProjectOf": {"api.viewerReads": {Count: 1, Reason: targetReason}},
	"api.v2Decoder.readJSONBytes": {"DELEGATION_ONLY_TOKEN": {Count: 1, Reason: "the refusal of a delegated text answer's body that is no JSON text: " +
		"a step's body is JSON, json.Marshal's encoding of its planned body (goingSteps, cliBindingSteps), which judgeStep reads without a content type"}},
	"api.readDelegatedV1Body": {"DELEGATION_ONLY_TOKEN": {Count: 1, Reason: "the refusal of a delegated /api/v1 text answer's body that is no JSON text, " +
		"and no step is a /api/v1 route's: the census covers the going catalogue's /api/v2 bindings and the non-GET /api/v2 rows with a CLI binding alone " +
		"(checker.rows), and a step's body is JSON, json.Marshal's encoding of its planned body (goingSteps, cliBindingSteps)"}},
	"api.writeRecipientWriter.writeJSON": {"": {Count: 1, Reason: answerEncodingReason}},
	"api.server.writeUnrecordedImport": {"": {Count: 1, Reason: "the end of an architecture import its request's cancel cut short, context.Canceled " +
		"itself, which writeHandlerError maps to none of its codes: it answers 500 INTERNAL, logged as closed by its client where the client left " +
		"(accesslog.ClosedByClient)"}},
	// The functions that hand a writer errors of origins the census cannot read, each origin held
	// by its pin and its kind's reason.
	"api.server.answerIssueWrite":                 {"": {Count: 1, Reason: unreadOriginsReason}},
	"api.server.answerMessageDelivery":            {"": {Count: 13, Reason: unreadOriginsReason}},
	"api.server.applyEdits":                       {"": {Count: 11, Reason: unreadOriginsReason}},
	"api.server.changeIssueStatusFrom":            {"": {Count: 2, Reason: unreadOriginsReason}},
	"api.server.claimCycle":                       {"": {Count: 1, Reason: unreadOriginsReason}},
	"api.server.commentActionAs":                  {"": {Count: 21, Reason: unreadOriginsReason}},
	"api.server.deleteCommentAs":                  {"": {Count: 12, Reason: unreadOriginsReason}},
	"api.server.deleteMessageAs":                  {"": {Count: 5, Reason: unreadOriginsReason}},
	"api.server.documentOwnerForHandler":          {"": {Count: 1, Reason: unreadOriginsReason}},
	"api.server.editCommentAs":                    {"": {Count: 8, Reason: unreadOriginsReason}},
	"api.server.editMessageAs":                    {"": {Count: 6, Reason: unreadOriginsReason}},
	"api.server.handAskOn":                        {"": {Count: 5, Reason: unreadOriginsReason}},
	"api.server.invokeLensFrom":                   {"": {Count: 2, Reason: unreadOriginsReason}},
	"api.server.lockedCommentForCorrection":       {"": {Count: 1, Reason: unreadOriginsReason}},
	"api.server.lockedMessageForCorrection":       {"": {Count: 3, Reason: unreadOriginsReason}},
	"api.server.openArtifactWrite":                {"": {Count: 5, Reason: unreadOriginsReason}},
	"api.server.openAsk":                          {"": {Count: 14, Reason: unreadOriginsReason}},
	"api.server.postIssueMessage":                 {"": {Count: 1, Reason: unreadOriginsReason}},
	"api.server.putAskStateV2":                    {"": {Count: 1, Reason: unreadOriginsReason}},
	"api.server.putCommentStateV2":                {"": {Count: 2, Reason: unreadOriginsReason}},
	"api.server.putUploadedFile":                  {"": {Count: 1, Reason: unreadOriginsReason}},
	"api.server.readResultRequest":                {"": {Count: 3, Reason: unreadOriginsReason}},
	"api.server.recordAnswer":                     {"": {Count: 1, Reason: unreadOriginsReason}},
	"api.server.recordCheckResultFrom":            {"": {Count: 1, Reason: unreadOriginsReason}},
	"api.server.recordDecline":                    {"": {Count: 1, Reason: unreadOriginsReason}},
	"api.server.recordHandoffInput":               {"": {Count: 1, Reason: unreadOriginsReason}},
	"api.server.recordPlanReview":                 {"": {Count: 4, Reason: unreadOriginsReason}},
	"api.server.recordResolution":                 {"": {Count: 1, Reason: unreadOriginsReason}},
	"api.server.removeArtifact":                   {"": {Count: 10, Reason: unreadOriginsReason}},
	"api.server.reopenCommentAs":                  {"": {Count: 7, Reason: unreadOriginsReason}},
	"api.server.requestApproval":                  {"": {Count: 13, Reason: unreadOriginsReason}},
	"api.server.requireArtifactV2":                {"": {Count: 1, Reason: unreadOriginsReason}},
	"api.server.respondWithExistingExternalIssue": {"": {Count: 1, Reason: unreadOriginsReason}},
	"api.server.restoreArtifact":                  {"": {Count: 1, Reason: unreadOriginsReason}},
	"api.server.retractCheckResultAs": {
		"":                 {Count: 3, Reason: unreadOriginsReason},
		"RESULT_NOT_FOUND": {Count: 1, Reason: targetReason},
	},
	"api.server.rewordAsk": {
		"": {Count: 7, Reason: unreadOriginsReason},
		"ASK_ID_INPUT": {Count: 1, Reason: "on PATCH /api/v2/asks/{id} the read check before it (requireReadAskV2's rowOfNoProjectReadable) answers an " +
			"id that is no uuid as an id no ask has, so this 400 is never that route's answer; judgeStep answers such an id TARGET_NOT_READABLE (heldV2)"},
	},
	"api.server.sendAgentMessage":          {"": {Count: 1, Reason: unreadOriginsReason}},
	"api.server.storeArtifact":             {"": {Count: 12, Reason: unreadOriginsReason}},
	"api.server.syncArchitectureV2":        {"": {Count: 1, Reason: unreadOriginsReason}},
	"api.server.writeAskFollower":          {"": {Count: 3, Reason: unreadOriginsReason}},
	"api.statusChangeRun.answer":           {"": {Count: 1, Reason: unreadOriginsReason}},
	"api.writtenAskV2.writeUnchanged":      {"": {Count: 1, Reason: unreadOriginsReason}},
	"api.writtenAskV2.write":               {"": {Count: 1, Reason: unreadOriginsReason}},
	"api.server.editAskV2":                 {"": {Count: 1, Reason: unreadOriginsReason}},
	"api.server.requestArtifactApprovalV2": {"": {Count: 2, Reason: unreadOriginsReason}},
	"api.server.createArtifactAskV2":       {"": {Count: 1, Reason: unreadOriginsReason}},
	"api.server.createIssueAskV2":          {"": {Count: 1, Reason: unreadOriginsReason}},
}

// unreadOriginsReason is why a site stop of a code the census cannot read counts none of its
// refusals: each is an unread origin the function hands a writer, which its origin pin holds
// under its kind, whose reason Census.Origins gives.
const unreadOriginsReason = "each of these refusals is an origin the census cannot read that the function hands a writer, held by its origin pin " +
	"(Census.Held's unread lines) under its kind, whose reason Census.Origins gives: why an origin of the kind carries no error a writer maps, or the " +
	"refusal the judge reaches for it"

// targetReason is why the census does not count the not-found answer of a path target, and the
// caller's read rule of one.
const targetReason = "the resolution of a path target, which judgeStep reads through the same core and answers at-call TARGET_NOT_READABLE where the target is missing or unreadable"

// hiddenScopeReason is why the answer a credential that names a project gets for a row it may not
// read on a route that sets HidesRow is no rule of that route.
const hiddenScopeReason = "a credential that names a project is answered for a row it may not read what it is answered for an id no row has, " +
	"the project-scope layer's refusal (outsideScopeRefusal), which that layer (projectScopeRefusal) gives first on every route that sets " +
	"HidesRow, and which judgeStep judges by the same check"

// unreadOrigins are the kinds of the unread origins the site stops of a code the census cannot
// read hold (Census.Origins), each with why an origin of the kind carries no mapped error.
var unreadOrigins = map[string]string{
	"built encoding/json.UnmarshalTypeError": githubappReason,
	"built github.com/sjawhar/envoy/internal/dispatch/docs.UndecodableAskError": "an ask value that did not decode (ScanAsk, api's scanAskRead), " +
		"wrapping encoding/json's error of a model type, model.DecodeAnchor's or asks.ReadNodeAnswer's (asks.ErrNodeAnswerUnreadable over json and " +
		"time errors): model imports only oauthwire, contracts, text and fold, and its UnmarshalJSON methods answer json's errors or fmt.Errorf " +
		"texts, so writeHandlerError maps none of them",
	"built github.com/sjawhar/envoy/internal/dispatch/envoy.callWindowError": envoyReason,
	"built github.com/sjawhar/envoy/internal/dispatch/pmdoc.KeptBlocksDoNotFitError": "pmdoc.ErrKeptBlocksDoNotFit beside keptBreak's ErrSchema " +
		"refusal or Validate's (ErrSchema refusals, unknownElementError and a time.ParseError under ErrSchema): " + pmdocMapped,
	"built github.com/sjawhar/envoy/internal/dispatch/pmdoc.MoveDoesNotFitError": "a move's rule break, whose Unwrap is pmdoc.ErrSchema alone and " +
		"whose embedded RuleBreak and OuterBlock are data: " + pmdocMapped,
	"built github.com/sjawhar/envoy/internal/dispatch/pmdoc.nestingError": "a nestingError, whose Unwrap is pmdoc.ErrSchema alone and whose fields " +
		"are data: " + pmdocMapped,
	"built net/url.Error":   githubappReason,
	"built time.ParseError": githubappReason,
	"call context.Context.Err": "context.Canceled or context.DeadlineExceeded: no context of the standard library answers another, nor does the " +
		"one context type of the module with an Err of its own, clocktest's deadlineContext, a test package no production package imports, and " +
		"writeHandlerError maps neither",
	"call crypto/rsa.SignPKCS1v15": "crypto/rsa's own errors of a signature by the private key githubappjwt's keySigner holds, a function of the " +
		"standard library that runs no code of the module, which writeHandlerError maps none of",
	"call docs.ApprovalAskSummary": "its one error is a fmt.Errorf text with no %w (an approval ask whose question the approval route did not " +
		"write), which writeHandlerError maps none of",
	"call docs.EncodeApproval": "its one error is json.Marshal's of a model.AskApproval in a fmt.Errorf %w: json.Marshal's own errors and " +
		"AskApproval.MarshalJSON's, json.Marshal of its own shape again, which writeHandlerError maps none of",
	"call encoding/json.Decoder.Decode": "a json.Decoder over a bytes.Reader or a strings.Reader (replaceFieldsRefusal, interactionFrames), which " +
		"answer no error but io.EOF, into api's jsonMember, whose UnmarshalJSON answers nil, or model.GraphFrame, which has none: encoding/json's " +
		"own errors, which writeHandlerError maps none of",
	"call encoding/json.Unmarshal": "encoding/json's own errors and what an UnmarshalJSON method of the destination's types returns: the module's " +
		"return encoding/json's errors or fmt.Errorf texts with no %w, so writeHandlerError maps none of them",
	"call encoding/json/jsontext.Decoder.ReadToken": jsontextReason,
	"call encoding/json/jsontext.Decoder.SkipValue": jsontextReason,
	"call encoding/json.Marshal": "json.Marshal's own errors (an unsupported type or value, a RawMessage that is no JSON) and, wrapped in a " +
		"MarshalerError, what a MarshalJSON method of the value's types returns: the module's return encoding/json's errors, errors.New and fmt.Errorf " +
		"texts with no %w and displaymodel's errHistoricalTreeAnchorForm, and the module declares no MarshalText, so writeHandlerError maps none of them",
	"call encoding/json/v2.Marshal": "json/v2's own errors of graphstore's, schemanodes' and prioritystore's attribute structs (encodeAttributes), " +
		"whose fields are strings, numbers, bools, string lists, pmdoc's string types and BlockAttributeSchema's values read from JSON, none of a " +
		"type with a marshal method, which writeHandlerError maps none of",
	"call encoding/json/v2.Unmarshal": "json/v2's own errors of a byte slice read into graphstore's, schemanodes' and prioritystore's attribute " +
		"structs (decodeAttributes), none of whose fields has an unmarshal method, which writeHandlerError maps none of",
	"call github.com/google/go-github/v93/github.Client.Do":         githubappReason,
	"call github.com/google/go-github/v93/github.Client.NewRequest": githubappReason,
	"call github.com/jackc/pgx/v5.Rows.Scan": "the Scan of a row of a Query (refs.loadReasoningNodes), which answers pgx's own scan and decode " +
		"errors and never pgx.ErrNoRows, into destinations of built-in types and model fields, of which the module declares no Scan method: " +
		"writeHandlerError maps none of them",
	"call github.com/jackc/pgx/v5/pgxpool.NewWithConfig": "pgxpool's refusal of its config, puddle's errors.New of a MaxSize below one: it " +
		"connects nowhere, since its idle connections are made on a goroutine of its own, so it runs no connect hook of the module, and " +
		"writeHandlerError maps none of it",
	"call github.com/reearth/ygo/crdt.ApplyUpdateV1":            ygoApplyReason,
	"call github.com/reearth/ygo/crdt.CutUpdateV1":              ygoMergeReason,
	"call github.com/reearth/ygo/crdt.DiffUpdateV1":             ygoMergeReason,
	"call github.com/reearth/ygo/crdt.Doc.ApplyGuardedUpdateV1": ygoApplyReason,
	"call github.com/reearth/ygo/crdt.MergeUpdatesV1":           ygoMergeReason,
	"call github.com/reearth/ygo/persistence.VersionedPersistence.Load": "the error of the module's one implementation, docs.PgVersioned.Load, " +
		"whose fold refuses a history it cannot merge or decode with ErrDocumentUnloadable, made in mergedThrough or documentThrough, which the walk " +
		"runs beneath the call as it runs the interface's implementation, so the census counts that refusal there. Its holders hand it on so: " +
		"rebuildFork only under docs.ErrServiceUnavailable, which writeHandlerError answers 503 before any branch that reads the cause (only api's " +
		"own types and refs.ErrPrefixAmbiguous, which no docs error carries, come before it); coldFork as it stands only where it is a context's end " +
		"or ErrDocumentUnloadable, and otherwise under ErrServiceUnavailable; loadRoomHistory as it stands, to loadTree, which hands on a context's " +
		"end as it stands and any other error under ErrServiceUnavailable, and to the persistence adapter's LoadDoc, whose error ygo's Apply wraps " +
		"back to its callers (docTree, VerifyMark, captureLiveTextAndAuthors, warmLiveDocument), where it is ErrDocumentUnloadable or carries no " +
		"error a writer maps",
	"call github.com/reearth/ygo/provider/websocket.Server.Apply": "ygo's own errors of the inject (inject.go:305): ctx.Err's context errors, " +
		"ErrServerShutdown, ErrInvalidRoomName, ErrTooManyRooms, ErrNoChanges, ErrUpdateTooLarge, a merge error, and its wraps of a room load's " +
		"failure; package api imports no ygo package, so no writer tests for them, and the errors of the module's functions it runs and wraps " +
		"(its OnInject and OnLoadDocument fields, its persistence adapter's LoadDoc) are followed into those functions (program.ReadHook)",
	"call github.com/yuin/goldmark/ast.Walk": "the error of the walker ast.Walk runs, which it returns as it is: browserListSpacing's and " +
		"refuseBlocks's (blockRefusal's), ErrSchema-wrapped fmt.Errorf texts, ErrBlockHTML, itself ErrSchema-wrapped, and a wide table row " +
		"wrapped beside ErrSchema, whose type has no Unwrap or Is; CountTasksMarkdown's walker answers no error: " + pmdocMapped,
	"call internal/dispatch/graphstore.attributeShape.decode": "the error of the one implementation of the unexported interface, " +
		"attributeShapeOf.decode, decodeAttributes's: its fmt.Errorf text, refuseNullAttributes's (jsontextReason's errors and a fmt.Errorf text) " +
		"and json/v2.Unmarshal's of a byte slice, none of which writeHandlerError maps",
	"call internal/dispatch/refs.Execer.Exec": "the error of an Exec on the transaction the removal route hands refs.ForgetDocument: pgx's and " +
		"pgconn's, and, of the module's implementations, store.Pool's poolguard refusal and cutTx's asof.Bind error; an Exec reads no row, so " +
		"it never answers pgx.ErrNoRows, and writeHandlerError maps none of them",
	"call internal/dispatch/store.OwnerLocker.Query": "the error of a Query on the locker lockOwnersAt is handed: pgx's and pgconn's, and, of the " +
		"module's implementations, store.Pool's poolguard refusal, cutTx's asof.Bind error and closureBudget's errClosureBudgetSpent; a Query " +
		"reads no row, so it never answers pgx.ErrNoRows, and writeHandlerError maps none of them",
	"call io.ReadAll": "the os or io error of reading an upload's spooled file part, which multipart.FileHeader.Open opened (readUpload), " +
		"which writeHandlerError maps none of",
	"call itemblocks.UTF16Offset": "its errors are fmt.Errorf texts with no %w (a byte offset outside the body or inside a character), which " +
		"writeHandlerError maps none of",
	"call mime/multipart.FileHeader.Open": "the os error of opening an upload's spooled file part (readUpload), which writeHandlerError maps none of",
	"call mime/multipart.Reader.ReadForm": "the error of reading a multipart body, which readUpload hands on only where it holds an *fs.PathError, " +
		"the os error of its spool file, and otherwise answers as limit.TooLarge, CAP_EXCEEDED or an INVALID_BODY text that formats it with %v",
	"call model.DeletedPostMark": "encoding/json's error of a model.Actor in a fmt.Errorf text: model imports only oauthwire, contracts, text and " +
		"fold, and model.Actor has no UnmarshalJSON, so writeHandlerError maps none of it",
	"call net/http.Client.Do": "net/http's error of envoy's listener call (roundTrip), over a clone of Go's own transport (listenerTransport; nothing " +
		"outside tests calls WithHTTPClient): the standard library's net, tls, x509 and context errors, which writeHandlerError maps none of (a " +
		"context's end answers 500)",
	"call net/http.Request.MultipartReader": "net/http's refusal of a body that is no multipart body (ErrNotMultipart, ErrMissingBoundary), " +
		"which readUpload formats with %v into its INVALID_BODY refusal and writeHandlerError maps none of",
	"field docs.askedRead.err": "the error of the read askedFrom's callers, askedText and askedTexts, run themselves before they call it: " +
		"storedText's (ask_text.go:207), coldRead's (:128) or coldReadAt's (:166): " + countedWhereMade,
	"field docs.batchTree.err": "pmdoc.ValidateDocument's refusal of the batch's tree, ErrSchema refusals and unknownElementError: " + pmdocMapped,
	"field docs.coldFold.treeErr": "written only by foldLoaded (read_cache.go:456), with documentSchemaError of pmdoc.ReadUnshared's refusal, " +
		"both of which coldReadAt's flight runs (foldDocument): " + countedWhereMade,
	"field docs.residentReadFlight.err": "the leading reader's own error, residentRead's named result, which its defer writes as the flight " +
		"ends: validOwnedTree's documentSchemaError of the snapshot's read or validation, the one error that path returns: " + countedWhereMade,
	"field docs.renderedDocument.tokenErr": "written only by assembleRenderedBlocks (mutation.go:2095) with documentTokens' documentErr " +
		"(edits.go:1006), pmdoc.ValidDocument.TokenJSON's error: the token encoder's json.Marshal errors, which have their own reason, and " +
		"its ErrSchema-wrapped texts: " + pmdocMapped,
	"field docs.roomState.failed": "a failed room's cause, which its readers hand on only beside docs.ErrServiceUnavailable (failureLocked's " +
		"errRoomFailed, awaitRoomRecovery's %w): writeHandlerError answers it 503 DOC_SERVICE_UNAVAILABLE whatever failed the room, since " +
		"documentErrorCode tests ErrServiceUnavailable first and only api's own types and refs.ErrPrefixAmbiguous, which api alone resolves, " +
		"come before it",
	"field docs.textRefusalError.error": "the error of parseWrittenReplacing or renderTreeWithLayout, which ReplaceText's literal calls itself " +
		"and wraps as it stands (mutation.go:1174, :1204): " + countedWhereMade,
	"field docs.treeTokens.blocksErr": "nodeToken's error, pmdoc.EncodeTokenJSON's: Validate's ErrSchema refusals and the token encoder's " +
		"json.Marshal errors, of which pmdoc's are no error a writer maps and json.Marshal's have their own reason",
	"field envoy.googleMint.err":                                   envoyReason,
	"field githubapp.restAnswer.limited *githubapp.RateLimitError": githubappReason,
	"field githubapp.restCall.readErr":                             githubappReason,
	"field githubapp.restReadError.error":                          githubappReason,
	"field pmdoc.BlockReadBack.Read": "written only by pmdoc.ReadBackBlock, with readBlockAlone's refusal, which each holder runs itself: " +
		"docs' blockReadBacks.read through blockReadBacks.of, which calls ReadBackBlock, and pmdoc's refusedAlone: " + countedWhereMade,
	"field pmdoc.BlockReadBack.Shape": "written only by pmdoc.ReadBackBlock, with readBlockAlone's refusal or readsBackAs's ErrSchema text, " +
		"which its one holder, docs' blockReadBacks.shape, runs itself through blockReadBacks.of, which calls ReadBackBlock: " + countedWhereMade,
	"field pmdoc.MarkWriter.err": "the one value Mark gives it, yTextRanges's error: ErrSchema-wrapped fmt.Errorf texts of its own, of " +
		"yFragmentLocations, treeDepthError and yTextDeltaInTransaction: " + pmdocMapped,
	"field pmdoc.QuoteFinder.err": "the finder's document's Validate refusal, the one value prepare gives it: " + pmdocMapped,
	"field pmdoc.renderer.err":    "the renderer's ErrSchema refusals, its own and renderTypedAttributes's: " + pmdocMapped,
	"field singleflight.Result.Err": "the error of the function DoChan runs. In docs.Service.coldReadAt it is foldDocument's, which coldReadAt " +
		"hands on as it stands only where it is ErrDocumentUnloadable, made in the fold its flight runs (LoadDocument): " + countedWhereMade +
		"; it hands on any other only under ErrServiceUnavailable (503). In githubapp.ttlCache.get it is the fetch's: " + githubappReason,
	"field url.Error.Err": "the error net/http wraps in a *url.Error, which redact.printedCause hands back alone: redact's callers are envoy's " +
		"listener client (a clone of Go's transport), embed's and rerank's Azure clients (http.DefaultClient, as nothing outside tests sets their " +
		"HTTPClient, whose redirect refusal http.ErrUseLastResponse answers the response) and brokertokens' Probe (a clone of Go's transport whose " +
		"Proxy answers errNoGrant, called only by cmd/dispatch's merge bot): standard library errors and errNoGrant, which writeHandlerError maps none of",
	"local err": "markdownReader.parse's table-padding refusal, a type assertion of the parser context's tablePaddingErrorKey, which only " +
		"recordTablePadding sets, with WriteBudget.add's fmt.Errorf of ErrTablePadding, itself ErrSchema-wrapped: " + pmdocMapped,
	"local reason": "the reason askReadability hands refuseBrokenAsks's literal, which it wraps in docs.ErrInvalidAskBlock: a fmt.Errorf text " +
		"with no %w, askReadability's own (a duplicate id), parseAskBlock's, pmdoc.AskContentError's or askWordingTooLong's, none of which " +
		"writeHandlerError maps, so documentErrorCode's earlier tests find nothing in it",
	"local refused pmdoc.nestingError": "nestingRefusal's type assertion of the parser context's nestingRefusalKey to a nestingError, " +
		"whose Unwrap is pmdoc.ErrSchema alone and whose fields are data: " + pmdocMapped,
	"parameter a function literal captures": "the error graphstore.queueRefusal's build literal answers once store.WriteBatch.Send reaches the " +
		"statement it queued: QueueWrite, QueueNodes and QueueCaused, its only callers, hand it only the refusal of checkBaseValues, checkHeldValues " +
		"or planPointerCheck, which they make themselves as the write is queued, so the census counts each where that entry is called, or a route " +
		"stop of that entry holds it with its reason; the origin pins hold the holders this names alone",
	"row the census cannot follow": "the Scan of a pgx.Rows of a Query, or of the pgx.CollectableRow pgx.CollectRows hands its callback, that each " +
		"holder passes as the row: it answers pgx's own scan and decode errors and never pgx.ErrNoRows, into destinations of built-in and model " +
		"types, of which the module declares no Scan method",
	"var context.Canceled": "context.Canceled itself, which writeHandlerError maps to none of its codes: it answers 500 INTERNAL, logged as closed by its " +
		"client where the client left (accesslog.ClosedByClient)",
	"var github.com/reearth/ygo/provider/websocket.ErrInjectRefused": ygoSentinelReason,
	"var github.com/reearth/ygo/provider/websocket.ErrNoChanges":     ygoSentinelReason,
}

// envoyReason is why an error of package envoy carries no error a writer maps to a refusal.
const envoyReason = "an error of package envoy, which wraps only its own errors and those of the packages it imports (fileerr, clock, contracts, " +
	"googleidentity, nettimeout, redact, listenerwire, roleholder) and of the standard library: of all of them a writer maps only envoy.RefillingError " +
	"and envoy.ErrUnavailable, which writeEnvoyError answers 503 (ENVOY_REFILLING, ENVOY_UNAVAILABLE), no refusal"

// countedWhereMade is the refusal the judge reaches for an origin whose every mapped error is made
// by a function the walk runs where the origin is held: the census counts that refusal there, as
// a rule the route's judge must reach, so its later delivery through the origin adds none. It
// holds for the holders its reason names, each read with the makers the held atcall lines list
// beneath the docs entries; the origin pins (Census.Held's unread lines) hold those holders alone,
// so a holder of the kind no one has read is a held fault.
const countedWhereMade = "each refusal it can carry is made in a function the walk runs there, where the census counts it as a rule " +
	"the route's judge must reach; the origin pins hold the holders this names alone"

// githubappReason is why an error of githubapp's REST and token calls carries no mapped error.
const githubappReason = "an error of githubapp's REST and token calls: go-github's, net/http's and encoding/json's errors and githubapp's own types " +
	"over them (RateLimitError, ResponseTooLargeError, ResponseReadError, restReadError, noAnswerError, shownError, and ShownErr's copies of " +
	"url.Error, time.ParseError and json.UnmarshalTypeError), while the rate-limit store's errors never leave the package (heldLimit, " +
	"recordRESTLimit and recordGraphQLLimit log them): writeHandlerError and the forwarding writers map no type or sentinel of any of them"

// pmdocMapped is why an error pmdoc builds of its schema refusals carries no mapped error.
const pmdocMapped = "pmdoc imports no package whose errors a writer maps, and of its own a writer maps only ErrTargetNotFound, " +
	"ErrTargetSpansBlocks, ErrTableWidth, ErrTargetAmbiguous, ErrBlockPointer and ErrTooManyElements, none of which this error carries"

// ygoApplyReason is why the error of an apply of an update to a ygo document carries no mapped
// error.
const ygoApplyReason = "ygo's own error of decoding and integrating the update, or, on a document docs gives an apply check " +
	"(installPageUpdateCheck, restoreGuardedScratch), the crdt.RefusedItemsError of insertedMembershipCheck, whose cause names pmdoc's schema " +
	"refusals alone: that check is the one callback of the module whose error ygo returns from an apply, and writeHandlerError maps none of these"

// ygoMergeReason is why the error of ygo's work on encoded updates alone carries no mapped error.
const ygoMergeReason = "ygo's own error of decoding the updates it is handed, from a function that runs no code of the module, which " +
	"writeHandlerError maps none of"

// ygoSentinelReason is why a sentinel of ygo's websocket provider carries no mapped error.
const ygoSentinelReason = "ygo's errors.New sentinel itself, which no code of the module assigns and no writer tests for"

// jsontextReason is why the error of a read of graphstore's attribute decoder carries no mapped
// error.
const jsontextReason = "the error of a jsontext.Decoder graphstore reads attributes with, which reads a byte slice alone (refuseNullAttributes " +
	"decodes a bytes.Buffer of the attributes, and walkAttributeNulls reads the decoder its callers, refuseNullAttributes and itself, hand it): " +
	"jsontext's own syntactic errors and io.ErrUnexpectedEOF, since a bytes.Buffer answers no error but io.EOF and the decoder runs no code of " +
	"the module, none of which writeHandlerError maps"

// rowIndependent are the functions a route that sets HidesRow may call before its read check
// (Census.RowIndependent).
var rowIndependent = map[string]string{
	"api.requireUUIDPath":             "it refuses a path id that is no UUID, the request's shape",
	"api.parseAskID":                  "it parses the path's ask id, the request's shape",
	"api.decodeJSON":                  "it decodes the request's body, the request's shape",
	"api.server.decodeOptionalJSON":   "it decodes the request's body where it has one, the request's shape",
	"api.v2Body":                      "it answers the body the body layer decoded for the route, the request's shape",
	"api.v2BodyArm":                   "it answers the arm of the body the body layer decoded for the route, the request's shape",
	"pmdoc.LineFeeds":                 "it rewrites a text of the request's body with line feeds alone, the request's shape",
	"api.retractionReasonRefusal":     "it refuses a retraction reason by its text, the request's shape",
	"api.messageBody":                 "it refuses a blank or an over-bound message body by its text, the request's shape",
	"api.rewordInputRefusal":          "it refuses an ask edit that names no field, the request's shape",
	"api.personPodRequest":            "it reads whether the request's credential is a person's pod's token, the caller's class",
	"api.personPodDecisionRefusal":    "it refuses a person's pod's token a person's own decision, the caller's class",
	"api.server.callerHoldsScope":     "it reads whether the request's credential holds a scope, the caller's scopes",
	"api.allowedLogin":                "reads only people for the login the body names (signedIn: select exists(select 1 from people where email = $1)), no row of the ask or its project",
	"api.validateAskQuestion":         "it refuses a blank ask question by the body's text, the request's shape",
	"api.validateAskOptions":          "it refuses too many, blank or repeated option labels by the body's text, the request's shape",
	"api.normalizeAskUrgency":         "it refuses an urgency the body names that is none of low, med, high and blocking, the request's shape",
	"api.server.actSessionFromBody":   "it refuses a body's actor session that differs from the session the credential acts for (actSessionOf), the caller's class",
	"api.askedOfRefusal":              "it refuses an empty asked_of by the body's text, the request's shape",
	"api.askEventBodyRefusal":         "it refuses a text of the body over the event body's bound by its length, the request's shape",
	"api.answerPreconditions":         "it parses the body's expected_edited_at and expected_answer_at, the request's shape",
	"api.approveOnlyRequest":          "it reads whether the request's credential is approve-only, the caller's class",
	"api.answerPartiesOf":             "it reads the parties the answer's text names against the configured origins (text.ExtractAt), the request's shape",
	"api.answerTransition":            "it builds the transition's closures, which run inside the transition after its check, and runs nothing itself",
	"api.resolutionInputRefusal":      "it refuses a resolution kind or reason by the body's text, the request's shape",
	"api.editCommentRefusal":          "it refuses an empty or over-bound comment body, or blocks with no base_revision, by the body's text, the request's shape",
	"api.server.callerProject":        "it reads the one project the request's credential names (brokerCredentialActor), the caller's scopes",
	"api.server.requireAuthenticated": "it refuses a request with no credential, the caller's class",
	"api.server.requireActor":         "it resolves the writer from the request's credential and its body's actor, the caller's class",
	"api.server.correctionActor":      "it resolves the writer of a correction from the request's credential and its body's actor, the caller's class",
	"api.server.actingPerson":         "it resolves the person the request's credential acts for, the caller's class",
	"api.server.writeHandlerError":    "it writes the error its caller hands it: a refusal that depends on the row needs a read of the row, which the rule reports",
	"api.writeError":                  "it writes the code and the text its caller hands it, constants at every call before a read check",
	"api.errorf":                      "it builds an apiError of the code and the text its caller hands it",
	"api.server.refuseKeyed":          "it writes the refusal its caller hands it, through the route's keyed refuse or as an authentication error",
	"api.server.writeKeyInFlight":     "it refuses 409 KEY_IN_FLIGHT a request whose key a first request still holds, read off the key's own record",
	"api.heldRequestKey.answeredBeforeReadCheck": "the keyed layer's flag on a kept answer, true only where the answer was made before the route's read " +
		"check passed: a refusal by the request's shape or its caller's class and scopes, which read no row; the flag is read off the key's row, " +
		"not the route's",
	"api.server.replayAnswer under api.heldRequestKey.answeredBeforeReadCheck": "under the flag the kept answer is a refusal, whose stored success " +
		"is none, so replayAnswer reads no row (answerEndedByDelete answers at once) and writes the kept refusal again as it was",
}

// answerEncodingReason is why the error of json.Marshal of a 2xx answer's body carries no refusal.
const answerEncodingReason = "the error of json.Marshal of a 2xx answer's body: encoding/json's own (an unsupported type or value, a RawMessage that is " +
	"no JSON) and, wrapped in a MarshalerError, what a MarshalJSON method of the body's types returns; the module's return encoding/json's errors, " +
	"errors.New and fmt.Errorf texts with no %w and displaymodel's errHistoricalTreeAnchorForm, and the module declares no MarshalText, so " +
	"writeHandlerError maps none of them and answers 500 INTERNAL"

// keyedReason is why the census does not count the keyed layer's refusals.
const keyedReason = "the keyed layer's refusal of a request whose Idempotency-Key another request holds, which no step sends"

// oneRowStops are the reads whose statement answers exactly one row though no shape the summary
// reads admits it (Census.OneRow), by the function whose body runs the statement's QueryRow and
// the statement's hash, each with why its statement answers one row and, for an INSERT, its table.
var oneRowStops = map[string]map[string]OneRowStop{
	"api.askWaitingOnPerson": {"f85f01576f0ad2bb": {Reason: "it selects from one row of its parameters (select $1, $2, $3) with only left joins, so it answers that row; " +
		"a person no join finds reads as null, which fails the Scan with its own error"}},
	"api.insertCheckResultRetraction": {"999103cd175770c2": {Reason: oneValuesRow, Insert: "check_result_retractions"}},
	"delivery.RecordDeploy":           {"364e5bca5f6fb913": {Reason: oneValuesRow, Insert: "deploys"}},
	"api.server.recordHandoff": {"3338a9160d273af9": {Insert: "handoffs", Reason: "it inserts the one row its SELECT answers and returns it: " +
		"coalesce(max(version), 0) + 1 over the issue's handoffs of the phase, an aggregate with no GROUP BY, HAVING, LIMIT or ON CONFLICT, " +
		"which answers one row over no rows too; no trigger or rule of handoffs drops a row"}},
	"api.replyThreadTarget": {"26caf98a43569420": {Reason: "its select after the WITH has no FROM, only scalar subselects over the WITH, " +
		"so it answers one row, a missing thread reading as null"}},
	"api.server.createProjectFrom": {"33ef5d429938fe3a": {Reason: oneValuesRow, Insert: "projects"}},
	"api.server.writeNearCopyCheck": {"b598827efaad2a54": {Reason: "it reads, in the insert's transaction, the row whose id the insert just before it conflicted on: " +
		"that insert returns no row only where a row of the id exists and its update's WHERE refused, and no statement deletes a near_copy_checks row"}},
	"api.threadRootDelivery": {"f7325e21a1fb6fd1": {Reason: "its select after the WITH has no FROM, only scalar subselects over the WITH, " +
		"so it answers one row, a missing thread reading as null"}},
	"asks.PlanFollowAuthor":                   {"64547c5c638ba776": {Reason: "it selects from (select 1) with only a left join, so it answers that one row"}},
	"api.server.insertMessageDeliveryAttempt": {"1f99403242075852": {Reason: oneValuesRow, Insert: "message_deliveries"}},
	"docs.Service.admitConditionalEdit": {"9f887d903c9da826": {Reason: "its WITH only deletes, and its select over the queue is " +
		"coalesce(sum(queued), 0) with no GROUP BY, an aggregate, which answers one row over no rows too"}},
	"docs.readRoomQueryMembers": {"2e6c745f0f3b7df9": {Reason: roomMembersRow}},
	"graphstore.CommentScopeOf": {"8adbf49fe3e78e9f": {Reason: "it selects from (select 1) with only a left join, beside scalar subselects, " +
		"so it answers that one row, a missing comment or artifact reading as null"}},
	"graphstore.ScopeOf": {"aa6d7cac1d3eba27": {Reason: "it selects from (select 1) with only a left join, beside a scalar subselect, " +
		"so it answers that one row, a missing issue or artifact reading as null"}},
}

// oneValuesRow is why an INSERT ... RETURNING of one VALUES row with no ON CONFLICT answers one
// row: it inserts that row and returns it, or fails with its own error.
const oneValuesRow = "an INSERT ... RETURNING of one VALUES row with no ON CONFLICT inserts the row and returns it, or fails with its own error; " +
	"no trigger or rule of its table drops a row"

// roomMembersRow is why roomQueryMembersStatement answers one row.
const roomMembersRow = "its select list is coalesce(array_agg(…), '{}') and a boolean that reads no column of its FROM, over " +
	"pg_stat_activity with no GROUP BY: an aggregate, which answers one row over no rows too"

// builtStops are the reads whose statement a function's QueryRow builds at run time and which
// answer one row (Census.Built), by that function and the hash of the code that builds the
// statement, each with why the built statement answers one row.
var builtStops = map[string]map[string]string{
	"access.Resolve": {"f2f5a094c704133f": "its FROM is one VALUES row, the credential, cross joined to a lateral select whose WITH reads one " +
		"viewer row from selects with no FROM, and whose select over viewer, left-joined to projects, groups by viewer's columns alone, so it " +
		"answers one row"},
	"api.heldV2": {"7d87f589266357b9": "each statement its callers hand it is select exists (…) with no FROM, which answers one row; an id " +
		"that is no uuid, or one ctx marks hidden (hidesID), is not read"},
	"api.readsRowOfNoProject": {"88a87f3f3ff668df": "each statement its callers hand it (noProjectMessageRead, noProjectCommentRead, " +
		"noProjectAskRead) is select exists (…) with no FROM, which answers one row"},
	"access.RecordedViewer": {"0ae3e990f5b6c325": "its statement is access.Resolve's VisibleProjectsSQL: its FROM is one VALUES row cross " +
		"joined to a lateral select whose WITH reads one viewer row from selects with no FROM, and whose select over viewer, left-joined to " +
		"projects, groups by viewer's columns alone, so it answers one row"},
	"api.server.openAsk": {"1b0cc7e4304334c9": "its select has no FROM: gen_random_uuid(), now() and refs.IssueSpec's scalar subselect, " +
		"so it answers one row"},
	"docs.rewriteApprovalAsk": {"befd19a9351c705b": "its select has no FROM: clock_timestamp() and refs.IssueSpec's scalar subselect, so it answers one row"},
	"events.ThreadLogins":     {"8eddf5fdcba7d22a": "its select list is coalesce(array_agg(…), '{}') with no GROUP BY, an aggregate, which answers one row"},
	"refs.IssueAncestors":     {"8263502b9f7c66dd": "its select has no FROM, only IssueAncestorsTerm's scalar subselect of the ancestors, so it answers one row"},
}

// sameReadStops are the reads of one row whose row an earlier read the route's judge reaches
// reads first and refuses where missing (Census.SameRead), by the later read's function and
// statement hash, each naming the earlier read. Each names a read the declared judge makes
// itself: judgeStep's readStepTargets refuses a missing target first, but the census holds a stop
// to the reads of the route's own judge.
var sameReadStops = map[string]map[string]SameReadStop{
	"api.server.loadAskAnchorArtifact": {"044113bb8165712b": {Earlier: map[string]string{"api.server.readAnchorArtifact": ""},
		Reason: "the judge's anchorDocument reads the anchor's artifact row first (readAnchorArtifact) and refuses a missing one, and this read selects " +
			"that row by the id the earlier read answered (where id = $1), which finds it"}},
	"api.server.ownerAddress": {"cca53657b73aa617": {Earlier: map[string]string{"api.loadArtifactRowByID": ""},
		Reason: "on the routes that run it the owner is the path's document, which documentOwnerFromRequest reads first by the same id " +
			"(loadArtifactRowByID) and refuses where missing, and this read selects that row by that id (where id = $1), which finds it"}},
	"api.messageThreadRoot":  {"87d596a0fee6f2b7": {Earlier: messageEarlierReads, Reason: messageThreadReason}},
	"api.directThreadLogins": {"d9100d663cac250c": {Earlier: messageEarlierReads, Reason: messageThreadReason}},
	"api.planMessageNode":    {"d3dbaf304b21a3d1": {Earlier: messageEarlierReads, Reason: messageThreadReason}},
	"api.loadStoredSuggestion": {"bf55e690fdfac662": {Earlier: map[string]string{"api.server.correctedComment": "", "api.server.loadComment": ""},
		Reason: "it reads again, by its id, the path's comment, which the judge's correctedComment (loadComment) found, as readStepTargets did before it; " +
			"the statement filters on nothing beyond the id, no write of this server deletes a comment (a delete marks it), and no foreign key cascades " +
			"into comments"}},
	"api.server.putResultStateV2": {"cedaadfa992e08de": {Earlier: map[string]string{"api.readRetractedResult": ""},
		Reason: "it reads back, by its id, the result the judge's readRetractedResult found, as readStepTargets did before it; only a concurrent removal " +
			"of the check's Verification artifact (artifact_removal.go), cascading through check_results.check_artifact_id (on delete cascade), deletes the " +
			"row between the retraction's commit and this read, a race the check, which reads on one snapshot, cannot see; issue_key and check_issue_key " +
			"cascade from issues, which no write deletes"}},
	"api.server.loadAskOwnerForTransition": {"ccb1ce75e2f90b97": {Earlier: map[string]string{"api.server.loadAsk": ""},
		Reason: "it reads, by its id, the path's ask, which the judge's loadAsk found, as readStepTargets did before it; the statement filters on nothing " +
			"beyond the id, no write of this server deletes an ask, and no foreign key cascades into asks. An id ctx marks hidden reads nothing here " +
			"(hidesID): loadAsk answers it as missing first, by the same mark, in the handler and in the judge"}},
	"api.server.commentEventPayload": {"cca53657b73aa617": {Earlier: map[string]string{"api.ownerStatus": ""},
		Reason: "the judge's ownerStatus reads the comment's artifact row first, by the same id, and refuses a missing one; the comment's artifact_id " +
			"references artifacts(id) with no delete action (0009_project_artifacts.up.sql:44), so the row this read selects by that id exists"}},
	"docs.documentOwner": {"9e7c166a6e8f4236": {
		Earlier: map[string]string{"api.server.readAskForTransition": "", "api.commentAnchorDocument": "", "api.loadArtifactRowByIDWith": "",
			"api.lookupArtifactByNameOrSlug": ""},
		ForeignKeys: []ForeignKey{{Constraint: "asks_block_artifact_id_fkey", Column: "asks.block_artifact_id", Key: "artifacts.id", Nullable: true}},
		Reason: "it reads, by its id, the owner of a document the judge read first and refused where missing: the document an answer's ask " +
			"blocks are in, through the ask's block_artifact_id (blockAskDocument, which reads it only where it is set), which the judge's " +
			"readAskForTransition joins (ba), whose foreign key keeps the document while the ask stands; the anchor document a comment's " +
			"suggestion is applied to, which the comment judges read (commentAnchorDocument); the path's or the anchor's document a mark or " +
			"an edit writes, which the judges read by its id (documentOwnerOf, loadLiveArtifactRowByID, through loadArtifactRowByIDWith); " +
			"and an upload's document, which the upload judge finds by its name (uploadDestinationOf, lookupArtifactByNameOrSlug), a new one " +
			"being pending (Ledger.RegisterPendingArtifact), which documentOwner answers with no read; the statement filters on nothing beyond " +
			"the id, and a removal that deletes the row between the two reads is the race the stops cover"}},
	"api.server.createIssueFrom": {
		"78ffd62071f8492a": {Earlier: map[string]string{"api.server.judgeIssueCreateWrite": "dc933c1caf5eae2c"},
			Reason: "it updates, by its key, the body's project, whose row the judge's read of next_number (judgeIssueCreateWrite, the same key) found, as " +
				"readStepTargets did before it, and which the write read under the project's owner lock in its own transaction; the statement filters on " +
				"nothing beyond the key, no write of this server deletes a project, and no foreign key cascades into projects"},
		"23fc2ddcd0bff675": {Earlier: map[string]string{"api.server.judgeIssueCreateWrite": "dc933c1caf5eae2c"},
			Reason: "it reads, by its key and under the project's owner lock, the body's project, whose row the judge's read of next_number " +
				"(judgeIssueCreateWrite, the same key and the same condition) found; the statement filters on nothing beyond the key, no write of this " +
				"server deletes a project, and no foreign key cascades into projects"},
	},
	"api.server.respondWithExistingExternalIssue": {"b36fcb3c7ed52499": {Earlier: map[string]string{"api.server.readIssueCreate": "4d6c9c0a17348244"},
		Reason: "it reads, by its key, the issue the body's GitHub link names: the one readIssueCreate, which the judge runs, resolved and read first " +
			"by the same key and the same condition, answering its not-found where missing, or, where a concurrent create linked that issue first and " +
			"the link's insert met the unique index, the one resolveIssueRef then reads in issue_external_links, whose issue_key references " +
			"issues(key); the statement filters on nothing beyond the key, no write of this server deletes an issue, and no foreign key cascades into issues"}},
	"the function literal at internal/dispatch/api/owner.go:220 in api.lockedOwnerRead": {
		"ddcc776f164b3dbc": {Earlier: map[string]string{"api.ownerStatus": "", "api.issueStatus": ""},
			Reason: "it reads again, under the owner's lock and by its key, the owner's issue (issueStatusRead), which the judge's issueStatus " +
				"(ownerStatus) read first through pooledOwnerRead by the same statement, answering its not-found where missing; the statement " +
				"filters on nothing beyond the key, no write of this server deletes an issue, and no foreign key cascades into issues"},
		"d20f398164fcbe91": {Earlier: map[string]string{"api.ownerStatus": ""},
			Reason: "it reads again, under the owner's lock and by its id, the owner's document no issue owns (unlinkedArtifactRead), which the " +
				"judge's ownerStatus read first through pooledOwnerRead by the same statement and refused where missing (refuseMissingArtifact); the " +
				"one statement that deletes an artifact, the removal's (artifact_removal.go), refuses every artifact no issue owns and every one that " +
				"is no document (artifactRowIsUntouched), and no statement sets an artifact's issue_key, so the row this read selects stands"},
	},
	"api.server.lockIssue": {"ddcc776f164b3dbc": {Earlier: map[string]string{"api.server.loadMessage": "", "api.server.deliveredMessage": "", "api.issueHeld": ""},
		ForeignKeys: []ForeignKey{{Constraint: "messages_issue_key_fkey", Column: "messages.issue_key", Key: "issues.key", Nullable: true}},
		Reason: "it reads, under the issue's owner lock and by its key, the issue of a message write: the issue of the path's message, which the " +
			"judge read first by the same id and refused where missing (loadMessage for an edit or a delete, deliveredMessage for a reply), whose " +
			"issue_key messages_issue_key_fkey keeps while the message stands, and which the write locks only where the message names one; or the " +
			"path's issue a new message is posted under, which judgeMessageCreate read first (issueHeld, as the handler's requireIssueV2 does) and " +
			"refused where missing; the statement filters on nothing beyond the key, no write of this server deletes an issue, and no foreign key " +
			"cascades into issues"}},
	"boardrank.NewIssueRank": {"39e70f21209b5607": {Earlier: map[string]string{"api.readCreateParent": "49adfcdbbf8ad389"},
		Reason: "its anchor selects the parent by its key and its project (p.key = $1 and p.project_key = $2), and createIssueFrom hands it a parent " +
			"only where readCreateParent, which the judge runs first by the same key, read that parent in the project the issue is made in; nothing " +
			"moves an issue between projects and no write of this server deletes an issue, so the anchor answers one row and the select over it one"}},
	"api.server.handAskOn": {
		"9c01c73345f24868": {Earlier: askTransitionReads, Reason: "it reads, by its id, the path's ask, which the judge's loadAsk and " +
			"readAskForTransition found, as readStepTargets did before them; its joins are left joins (askedOfPersonJoins), so it filters on nothing " +
			"beyond the id, no write of this server deletes an ask, and no foreign key cascades into asks"},
		"d8561793121a9697": {Earlier: askTransitionReads, Reason: "it updates, by its id, the path's ask, which the judge's loadAsk and " +
			"readAskForTransition found, as readStepTargets did before them; the statement filters on nothing beyond the id, no BEFORE UPDATE trigger " +
			"of asks fires on asked_of, asked_of_by or asked_of_at, no write of this server deletes an ask, and no foreign key cascades into asks"},
	},
	"api.server.lockCommentOwner": {"bb06c12f8e23b4bf": {Earlier: map[string]string{"api.ownerStatus": ""},
		Reason: "it reads again, by its key, the comment's issue, which the judge's ownerStatus (issueStatusRead, whose condition is the same key) " +
			"found, as readStepTargets did before it, and which the write's locked ownerStatus read just before it; the statement filters on nothing " +
			"beyond the key, no write of this server deletes an issue, and no foreign key cascades into issues; on POST /api/v2/artifacts/{id}/comments " +
			"the owner is a project document (documentOwnerOf), so route.checked stays false and the read does not run"}},
	"api.server.storeArtifact": {"4d6c9c0a17348244": {Earlier: map[string]string{"api.ownerStatus": ""},
		Reason: "it reads again, by its key, the path's issue, which judgeUpload's ownerStatus (issueStatusRead, the same key) found, as " +
			"closedOwnerRefusal and readStepTargets did before it, and which the write's locked ownerStatus read just before it; the statement filters " +
			"on nothing beyond the key, no write of this server deletes an issue, and no foreign key cascades into issues; a project's or a " +
			"conversation's upload has no issue, so the read does not run there"}},
	"api.server.readIssueClaim": {"ae70ccfff0f523b4": {Earlier: map[string]string{"api.server.loadIssue": ""},
		Reason: "it reads, by its key, the path's issue, which the claim judges' loadIssue read first by the same key and refused where missing; " +
			"the statement filters on nothing beyond the key, no write of this server deletes an issue, and no foreign key cascades into issues"}},
	"api.lockPatchOwnersAndParent": {"8c8de6aec9617949": {Earlier: map[string]string{"api.issueProject": "", "api.server.loadIssue": "", "api.readStatusChange": ""},
		Reason: "it reads, by its key, the path's issue, which the judge's issueProject, loadIssue or readStatusChange read first by the same key " +
			"and refused where missing; the statement filters on nothing beyond the key, no write of this server deletes an issue, and no foreign key " +
			"cascades into issues"}},
	"boardrank.PlanMove": {"31919576ffdb65a5": {Earlier: map[string]string{"api.issueProject": "", "api.server.loadIssue": ""},
		Reason: "its read of the moved issue (selfStatement) selects, by its key, the path's issue, which the judge's issueProject and loadIssue read " +
			"first by the same key and refused where missing; the statement filters on nothing beyond the key, no write of this server deletes an " +
			"issue, and no foreign key cascades into issues; its reads of the neighbours test pgx.ErrNoRows and answer it themselves"}},
	"api.server.writeIssueAttempt": {
		"4d6c9c0a17348244": {Earlier: map[string]string{"api.issueProject": "", "api.server.loadIssue": "", "api.readIssueWriteRows": ""},
			Reason: "it reads, by its key, the issue the write writes: the path's issue, which the judge's issueProject and loadIssue found, or a " +
				"child a status change unlinks, which the judge's readIssueWriteRows read with the plan; each of those statements selects by the key " +
				"with at most an inner join to the project, so its condition implies this one's; the statement filters on nothing beyond the key, no " +
				"write of this server deletes an issue, and no foreign key cascades into issues, so a child the call's plan reads that the check did " +
				"not still stands"},
		"0647534c53611f19": {Earlier: map[string]string{"api.readStatusChange": "", "api.server.loadIssue": ""},
			Reason: "it reads, by its key, the issue the status change names, the path's issue, which the judge's readStatusChange and loadIssue " +
				"found; the statement filters on nothing beyond the key, no write of this server deletes an issue, and no foreign key cascades into issues"},
		"56c56d61aa4fee7c": {Earlier: map[string]string{"api.issueProject": ""},
			Reason: "it reads, by the issue's project_key, the issue's project, the row the judge's issueProject join (p.key = i.project_key) read " +
				"first by the same key; issues.project_key is not null and references projects(key) with no delete action (0001_init.up.sql:10), " +
				"nothing moves an issue between projects, and no write of this server deletes a project, so the row this read selects by that key exists"},
	},
}

// askTransitionReads are the earlier reads of an ask's hand-on judge (judgeAskHandOn): the ask
// row, read twice as the write reads it.
var askTransitionReads = map[string]string{"api.server.loadAsk": "", "api.server.readAskForTransition": ""}

// messageEarlierReads are the earlier reads of a message thread's judges: the reply parent on a
// create, the path's message on a reply, a patch and a delete, and the follow-up's answer.
var messageEarlierReads = map[string]string{"api.loadMessageReplyParent": "", "api.server.deliveredMessage": "", "api.server.loadMessage": ""}

// messageThreadReason is why a walk up a message's thread finds its root.
const messageThreadReason = "it walks up in_reply_to from a message an earlier read of the check found (the post's in_reply_to, the path's message or the " +
	"answer a follow-up goes under); messages_in_reply_to_fkey holds every message the walk reaches, in_reply_to is set once at insert and names an older " +
	"row, and no write of this server deletes a message, so the walk finds a root wherever its first message stands"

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

// insertTables is each table a one-row or a site stop of census names (OneRowStop.Insert,
// SiteStop.Insert), sorted, or only those of a site stop whose INSERT updates the row it conflicts
// on, where upserts is set.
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

// literalStops are site stops at the refusals of one function literal, named by the function that
// declares it and the code it makes, since a literal's name holds its line, each with how many of
// them the literal makes, held to that count as a site stop is.
var literalStops = []LiteralStop{
	{"api.queueDeletedPostSettlement", "DELETE_CONTENDED", 1, "the settle's Query callback refuses a send another writer moved while the delete was written, which no read can judge"},
	{"api.server.commentActionAs", "ALREADY_ACTIONED", 1, "the update's Exec callback answers a race over its affected-row count; the inline check of a decided suggestion before it is the stored-row rule"},
	{"api.queueRequestKeyRecovery", "KEY_IN_FLIGHT", 1, keyedReason},
	{"api.queueStatusChangeStep", "KEY_IN_FLIGHT", 1, keyedReason},
	{"api.markRequestKeyCommitted", "KEY_IN_FLIGHT", 1, "the commit hook refuses a request whose Idempotency-Key another attempt took " +
		"over while it ran (errRequestKeyTakenOver), which only that concurrent writer decides, and the hook runs only as a write's " +
		"transaction commits, which the check's rolled-back transaction never does"},
	{"api.server.refuseUploadToAClosedIssue", "ISSUE_NOT_FOUND", 1, "the upload gate's not-found of its issue is the target's answer, which judgeStep answers TARGET_NOT_READABLE where closedOwnerRefusal finds the issue unreadable"},
	{"api.server.refuseUploadToAClosedIssue", "NOT_FOUND", 1, "the upload gate's not-found of its issue on /api/v1, pgx.ErrNoRows, is the target's answer, which judgeStep answers TARGET_NOT_READABLE where closedOwnerRefusal finds the issue unreadable"},
	{"api.server.gateApproveOnlyAskAnswer", "NOT_FOUND", 1, "an approve-only credential's ask it may not read is answered on /api/v1 as a missing one, pgx.ErrNoRows (hiddenRowRefusal): the target's answer, which the row's judge answers at-call TARGET_NOT_READABLE where the ask is missing or unreadable"},
	{"api.server.gateApproveOnlyAskAnswer", "ASK_NOT_FOUND", 1, "an approve-only token's answer for an ask its person may not read is what an id " +
		"no ask has (askNotFoundV2); the row's judge (judgeApproveOnlyAskAnswer) runs the same decision (approveOnlyAskAnswerRefusal) and answers such " +
		"an ask unreadable, which judgeStep answers at-call TARGET_NOT_READABLE, as it answers a missing ask"},
	{"api.server.gateDelegatedWrite", "", 2, unreadOriginsReason},
	{"api.server.readV2Body", "", 1, unreadOriginsReason},
	{"api.server.readV2Upload", "", 1, unreadOriginsReason},
	{"api.server.refuseUploadToAClosedIssue", "", 1, unreadOriginsReason},
	{"api.server.resolveIDPrefixes", "", 1, unreadOriginsReason},
}

// routeStops are the (route, entry) and (route, rule) pairs the census does not count on that
// route, each with its reason.
var routeStops = map[string]map[string]RouteStop{
	"PATCH /api/v2/issues/{key}":   issuePatchStops,
	"PATCH /api/v2/asks/{id}":      withStops(runOnlyWrites, documentGraphWrites),
	"PATCH /api/v2/comments/{id}":  withStops(runOnlyWrites, documentGraphWrites, commentEditStops),
	"DELETE /api/v2/comments/{id}": withStops(runOnlyWrites, documentGraphWrites, commentDeleteStops),
	"PATCH /api/v2/messages/{id}":  withStops(runOnlyWrites, messageCorrectionStops),
	"DELETE /api/v2/messages/{id}": withStops(runOnlyWrites, messageCorrectionStops, messageDeleteStops),
	"POST /api/v2/issues/{key}/comments": withStops(commentNodeWrites, commentCreateStops, map[string]RouteStop{
		"api.server.ownerAddress": {Kind: Holds, Reason: "the owner of this route's comment is the path's issue (issueOwner), whose ArtifactID is nil, so " +
			"ownerAddress answers the issue's key before its read of a document's address, which runs only for a document's comment"},
	}),
	"POST /api/v2/issues":                  issueCreateStops,
	"POST /api/v2/artifacts/{id}/comments": withStops(commentNodeWrites, commentCreateStops),
	"POST /api/v2/issues/{key}/asks":       askCreateStops,
	"POST /api/v2/artifacts/{id}/asks":     askCreateStops,
	"PUT /api/v2/asks/{id}/state": {
		"graphstore.QueueCaused":    {Kind: Holds, Reason: askTransitionReason},
		"asks.Settled.Queue":        {Kind: Holds, Reason: askTransitionReason},
		"docs.WriteAskResolution":   {Kind: Holds, Reason: askTransitionReason},
		"docs.WriteAskResolutionAt": {Kind: Holds, Reason: askTransitionReason},
		"docs.Ledger.Commit":        {Kind: Holds, Reason: askTransitionCommitReason},
		"docs.Ledger.CommitReading": {Kind: Holds, Reason: askTransitionCommitReason + "; the read it runs before the commit is the route's read " +
			"back of the ask the transition wrote in that transaction (askReadBack), and no statement deletes an ask (Census.Undeleted)"},
		"specform.ExtractDocument": {Kind: Holds, Reason: "the form of The Spec an approval request's answer judges each document it names by (approvalDocuments, which the judge calls): " +
			specFormParseReason},
		"docs.Service.SettleCopiesOf": {Kind: Holds, Reason: "the answer's marking of the copies of a block ask owed a settlement: it reads, by the ask's " +
			"block_artifact_id, which it reads only where set (blockAskDocument), the document, which asks_block_artifact_id_fkey keeps while the ask " +
			"stands, and no statement deletes an ask; then, under the owner's lock (readAheadOfBlockWrite, lockArtifactOwner), that row again and, for " +
			"an issue's document, its issue, which artifacts_issue_key_fkey keeps and no statement deletes (Census.Undeleted); and the room's members, " +
			"whose statement aggregates over pg_stat_activity with no GROUP BY, so it answers one row (roomQueryMembersStatement)",
			Facts: Facts{
				Code: map[string]string{
					"docs.Service.SettleCopiesOf":    "98aefe7824899757",
					"docs.blockAskDocument":          "94d253ca17710bda",
					"docs.readAheadOfBlockWrite":     "f19b7dc333294941",
					"docs.lockArtifactOwner":         "ec94ed964e2a7faf",
					"docs.roomQueryMembersStatement": "e4f73547e2aff0e4",
				},
				ForeignKeys: []ForeignKey{
					{Constraint: "asks_block_artifact_id_fkey", Column: "asks.block_artifact_id", Key: "artifacts.id", Nullable: true},
					{Constraint: "artifacts_issue_key_fkey", Column: "artifacts.issue_key", Key: "issues.key", Nullable: true},
				},
			}},
	},
	"PUT /api/v2/asks/{id}/followers/{session_id}": {
		"asks.Follow":            {Kind: Holds, Reason: askFollowReason},
		"graphstore.QueueCaused": {Kind: Holds, Reason: askFollowReason},
	},
	"DELETE /api/v2/asks/{id}/followers/{session_id}": {
		"asks.Follow":            {Kind: Holds, Reason: "only a follow reaches it (writeAskFollower's follow branch); an unfollow never does"},
		"graphstore.QueueCaused": {Kind: Holds, Reason: "the retraction an unfollow states on the ask's node, over nodes the server builds from the path's ask and session"},
	},
	"POST /api/v2/projects/{key}/architecture-syncs": {
		"api.server.importArchitectureSource": {Kind: Drops, Reason: architectureImportReason},
		"api.server.importProjectSources":     {Kind: Drops, Reason: architectureImportReason},
	},
	"POST /api/v2/artifacts/{id}/edits": {
		"docs.Service.AcquireConditionalEdit": {Kind: Holds, Reason: "the bound of the conditional edits that wait on one document, which only the edits waiting at the call decide, " +
			"as a lock not taken in time: no read can judge it"},
	},
	"POST /api/v2/artifacts/{id}/approval-requests": approvalRequestStops,
	"POST /api/v2/artifacts/{id}/plan-reviews": {
		"docs.Ledger.Commit": {Kind: Holds, Reason: "the ledger refuses only the document writes it applies, and a plan review queues none: its review row and its event"},
	},
	"POST /api/v2/issues/{key}/lenses": {
		"api.lockIssueOwner": {Kind: Holds, Reason: "it reads, by its key, the path's issue, which the handler's requireIssueV2 read first (issueHeld, as " +
			"readStepTargets does before the judge) and refused 404 ISSUE_NOT_FOUND where missing; the statement filters on nothing beyond the key, no " +
			"write of this server deletes an issue, and no foreign key cascades into issues"},
	},
	"DELETE /api/v2/artifacts/{id}": {
		"graphstore.Write":       {Kind: Holds, Reason: removalNodesReason},
		"graphstore.QueueNodes":  {Kind: Holds, Reason: removalNodesReason},
		"graphstore.QueueCaused": {Kind: Holds, Reason: removalNodesReason},
		"graphstore.WriteState":  {Kind: Holds, Reason: removalNodesReason},
	},
	"POST /api/v2/issues/{key}/messages": messageCreateStops,
	"POST /api/v2/agents/{session_id}/messages": withStops(messageCreateStops, map[string]RouteStop{
		"api.server.lockIssue": {Kind: Holds, Reason: "an agent's message names no issue: sendAgentMessage hands createStoredMessage no issue key, so the " +
			"message is inserted with none and createStoredMessage takes no issue lock; the read never runs on this route"},
	}),
	"POST /api/v2/messages/{id}/replies":         messageReplyStops,
	"POST /api/v2/issues/{key}/artifacts":        uploadStops,
	"POST /api/v2/projects/{key}/artifacts":      uploadStops,
	"POST /api/v2/agents/{session_id}/artifacts": uploadStops,
}

// approvalRequestStops are the entries and rules POST /api/v2/artifacts/{id}/approval-requests
// reaches that no input of a step and no row a write of this server stores can make refuse, or
// whose refusal is no answer of the call.
var approvalRequestStops = map[string]RouteStop{
	"api.server.approvalIssueCoverage": {Kind: Drops, Reason: "the coverage the answer carries, which approvalCoverage reads before the request's transaction: " +
		"a read of it that fails is logged there and answers read false, and the request is recorded all the same, so no refusal beneath it is the call's answer"},
	"specform.ExtractDocument": {Kind: Holds, Reason: "the form of The Spec's parse of the stored version texts the request names, which the judge reaches through refuseSpecForm: " +
		specFormParseReason},
	"graphstore.QueueNodes":    {Kind: Holds, Reason: approvalNodesReason},
	"graphstore.QueueCaused":   {Kind: Holds, Reason: approvalNodesReason},
	"asks.PlannedFollow.Queue": {Kind: Holds, Reason: approvalNodesReason},
	"docs.Ledger.Commit":       {Kind: Holds, Reason: approvalLedgerReason},
	"docs.Ledger.CommitReading": {Kind: Holds, Reason: approvalLedgerReason + "; the read it runs before the commit is the request's read back of " +
		"the approval ask it opened in that transaction (askReadBack), and no statement deletes an ask (Census.Undeleted)"},
}

const (
	approvalNodesReason  = "the request's node, its facts and its requester's follow (openApprovalAsk, renewApprovalAsk), over nodes and words the server builds"
	approvalLedgerReason = "the ledger refuses only the document writes it applies, and an approval request queues none: " +
		"the request is on no block and has no anchor"
	removalNodesReason = "the removal's writes of the document's node, gone, of the first node the store did not hold, and of the stale lenses on it, " +
		"gone, over nodes the server builds from the row it removes and the person who removes it"
)

// withStops is the union of each route stop map of stops, a later map's stop in place of an
// earlier one's of the same function.
func withStops(stops ...map[string]RouteStop) map[string]RouteStop {
	union := map[string]RouteStop{}
	for _, each := range stops {
		maps.Copy(union, each)
	}
	return union
}

// commentCreateStops are the entries of a comment's create that no input of a step and no row a
// write of this server stores can make refuse: the follow a session's reply in an ask's thread
// writes.
var commentCreateStops = map[string]RouteStop{
	"asks.PlannedFollow.Queue": {Kind: Holds, Reason: "the follow of the ask a session's reply joins (asks.PlanFollowAuthor): the writer's own follow, over nodes the server builds; " +
		"and " + askBlockFollowReason},
}

// commentEditStops are the entries and rules of PATCH /api/v2/comments/{id} that no input of a
// step and no row a write of this server stores can make refuse: the If-Match an edit of the body
// alone is held to.
var commentEditStops = map[string]RouteStop{
	"api.commentBodyPrecondition": {Kind: Holds, Reason: ifMatchReason},
	"api.readCommentBody":         {Kind: Holds, Reason: ifMatchReason},
	"docs.Ledger.CommitReading": {Kind: Holds, Reason: ifMatchReason + "; every PATCH commits through docs.Ledger.Commit, which is CommitReading " +
		"with no read, and the document writes that commit applies are the margin projection of an anchored thread's record, which the judge " +
		"answers at-call with this commit (judgeCommentEdit's threadMarkAtCall, projectMarkAtCall); an edit in no anchored thread projects none; " +
		newerContentReason},
}

// commentDeleteStops are the entries of DELETE /api/v2/comments/{id} that no input of a step and
// no row a write of this server stores can make refuse.
var commentDeleteStops = map[string]RouteStop{
	"refs.PlanItemIndex": {Kind: Holds, Reason: "the delete's clear indexes the empty body it leaves (clearDeletedPostBody), which it cannot refuse"},
}

const ifMatchReason = "PATCH passes editCommentAs no If-Match, so only PUT /api/v2/comments/{id}/body holds the edit to the body read under one"

// newerContentReason is why no stop's write of a document can refuse DOC_NEWER_CONTENT for a step:
// ARCHITECTURE.md's capability invariant plans and judges no refusal that only stored state no
// write of this server produces can cause.
const newerContentReason = "DOC_NEWER_CONTENT (docs.newerContent) refuses a stored tree that holds an element this build does not know, which only " +
	"a newer build's write leaves while two builds serve one database: stored state no write of this server produces"

// architectureImportReason is why the census does not count an architecture source's import on
// the sync route: its refusals never reach the call's answer.
const architectureImportReason = "the import of the project's sources (architecture.Importer.Sync, SyncProject), which answers how each ended (architectureImport) " +
	"and no error: a failure the import records on the source's row (last_error) the route answers 200 with the row; one it could not record is logged " +
	"(logUnrecordedImport) and answered 500, a failed write and no refusal; and a source it found gone the handler refuses itself, through sourceHeldRefusal, " +
	"which the judge reaches (namedArchitectureSources), or with syncProjectSources' own 404. Its writes are the source's rows, its snapshots, the " +
	"components, their dependencies and facts, and the owner locks, events and display trees that record them, whose failure it records or logs as above"

// runOnlyWrites are the run-only graph writes graphstore.PlanChangedForRun plans, directly or
// through planCommentChangedForRun and planMessageChangedForRun: the zero write for a call made
// for no going run, as the withinGoingRun stop assumes.
var runOnlyWrites = map[string]RouteStop{
	"graphstore.PlanChangedForRun": {Kind: Holds, Reason: runOnlyReason},
	"graphstore.QueueNodes":        {Kind: Holds, Reason: runOnlyReason},
	"graphstore.QueueCaused":       {Kind: Holds, Reason: runOnlyReason},
}

const runOnlyReason = "a run-only graph write graphstore.PlanChangedForRun plans, which writes nothing for a call made for no going run"

// documentGraphWrites are the graph writes beneath the document work of the PATCH routes of issues,
// asks and comments and of DELETE /api/v2/comments/{id}, beside their run-only write
// (runOnlyWrites): the nodes a document's version and its asks' answers write, and the facts an
// ask's answer states on its node.
var documentGraphWrites = map[string]RouteStop{
	"graphstore.QueueNodes":  {Kind: Holds, Reason: runOnlyReason + "; and " + documentNodesReason},
	"graphstore.QueueCaused": {Kind: Holds, Reason: runOnlyReason + "; and " + answerFactsReason},
}

const (
	documentNodesReason = "the nodes a document's version and its asks' answers write (refs.BlockIndexing.Queue, refs.DecisionIndexing.Queue, docs.queueRemovals, " +
		"asks.Settled.Queue): blocks, live or gone, and the persons who wrote, answered or removed them, live, each at visibility project and of a type, a supertag " +
		"node only a migration or an operator writes and no route states gone, with no value but a decision's (uncertainty, uncertainty_reason, replaced), none a " +
		"state or a visibility; and the ask a settlement makes of a version's ask block (docs.createAskBlock), the node and the relations every create site of an " +
		"ask writes (graphstore.AskFacts), which the server builds from the ask's id, the block's own document it reads by the block's artifact id " +
		"(graphstore.ReadAskPlaces) and the author the version names"
	askBlockFollowReason = "the follow of the ask a settlement makes of a version's ask block (docs.createAskBlock), by the author the version names, of the " +
		"ask's node the create queues before it (asks.PlanFollowNewAsk), over nodes the server builds"
	answerFactsReason = "the facts the answer state of an ask states on its node (asks.Settled.Queue, docs.answerApprovalAsk and the ask transitions, " +
		"through asks.PlanSettle): answer values, none a state or a visibility, and answered_by and decided_by, which no pointer rule holds, so no check has a tuple to refuse; " +
		"and the facts a document's version states under the event that records it, its block index's (docs.Service.indexStoredVersion) and its settlement's " +
		"(settlement.appendEvents), over the nodes documentNodesReason names"
)

// issuePatchStops are the run-only graph writes of PATCH /api/v2/issues/{key} and those beneath
// its document work (runOnlyWrites, documentGraphWrites), and the entries and rules of its close,
// its reopen, the marked status write and the outage route's end it shares a core with that no
// input of a step and no row a write of this server stores can make refuse, or whose refusal is no
// answer of the call.
var issuePatchStops = withStops(runOnlyWrites, documentGraphWrites, map[string]RouteStop{
	"docs.documentOwner": {Kind: Holds, Reason: "it reads the owner of each of the issue's own documents, which the write lists in its transaction " +
		"under the issue's owner lock, the lock a document's removal takes before it deletes the row (removeArtifact), so a listed row stands " +
		"until the write ends"},
	"api.server.settleIssueBeforeClose": {Kind: Drops, Reason: "the settlement a close runs before its transaction, which answers nothing: a settlement still short is " +
		"logged and the close goes on, and a read of the issue's status that fails settles nothing first, so no refusal beneath it is the call's answer"},
	"docs.WriteAskResolution": {Kind: Holds, Reason: askTransitionReason},
	"docs.WriteRestoredAsks":  {Kind: Holds, Reason: askTransitionReason},
	"asks.Settled.Queue":      {Kind: Holds, Reason: askTransitionReason},
	"docs.Service.FollowClosedIssueVersions": {Kind: Holds, Reason: "a reopen's follow of the versions a settlement wrote while the issue was closed (recordRestoredAsksTx), " +
		"which moves each open approval request and carries an approval as a version's own write does: graph writes over nodes and words the server builds " +
		"from stored versions, and the reads of the stored state they are made of: each listed document's row and its approved version, which the reopen " +
		"lists under the issue's owner lock and only the document's removal deletes, taking that lock first (removeArtifact, artifactRemovalClears); the " +
		"asks and the ask events a restored ask's state is read from: each ask's creation writes its ask.opened event in the same transaction, " +
		"and no statement deletes either (Census.Undeleted); " + issueDescendantsRow +
		"; a carry's judgment by the form of The Spec (SpecForm.carryBreaksForm), which answers a breach of the form and no refusal, and reads each " +
		"document the open approval request names (approvalDocumentsOf, through SpecForm.readSpecForm), a row that stands while the request does: " +
		"the one statement that deletes a document's row is its removal's (removeArtifact), which refuses a document any approval request names " +
		"(artifactIsUntouched), and no statement deletes an ask (Census.Undeleted); and " + newerContentReason,
		Facts: Facts{
			Deleters: map[string][]string{"artifacts": {"api.server.removeArtifact"}, "artifact_versions": {"api.artifactRemovalClears"}},
			Callers:  map[string][]string{"api.artifactRemovalClears": {"api.server.removeArtifact"}},
		}},
	"docs.Ledger.Commit": {Kind: Holds, Reason: "the ledger's commit of the reopen's follow of stored versions (docs.Service.FollowClosedIssueVersions), graph writes over " +
		"nodes and words the server builds from stored versions; of the close's and the reopen's writes of the issue's ask states into its documents " +
		"(docs.Service.WriteIssueAskStates), whose refusals the judge answers at-call with this commit where the issue holds an ask to write, and " +
		"which write nothing where it holds none (issueAskStatesAtCall); of the close's sweep of its asks' blocks, which runs once the close has " +
		"committed and logs its failure, so it is never the call's answer (sweepClosedIssueAsks); of a status change's comment of Dispatch's system " +
		"actor, which has no anchor and writes no document (statusChangeRun.finish, queueIssueComment); and " + newerContentReason},
	"api.SpecForm.approvedSpecTexts": {Kind: Holds, Reason: reopenSpecFormReadsReason},
	"api.specFormMarkdown":           {Kind: Holds, Reason: reopenSpecFormReadsReason},
	"api.artifactMetadata": {Kind: Holds, Reason: "the read of each document a withdrawn approval request names, which a reopen's judgment of the request " +
		"reads (openRestoredRequests, through SpecForm.readSpecForm, which reads the documents the request names and no other): the one statement that " +
		"deletes a document's row is its removal's (removeArtifact), which refuses a document any approval request names (artifactIsUntouched), and no " +
		"statement deletes an ask (Census.Undeleted), so the row stands while the request does",
		Facts: Facts{
			Code: map[string]string{
				"api.artifactMetadata":            "e93c46fce1444de1",
				"api.SpecForm.readSpecForm":       "69c1d0635b62d518",
				"api.artifactIsUntouched":         "2b68e86e4d33bb8c",
				"api.server.openRestoredRequests": "76517430d1824b89",
				"api.server.removeArtifact":       "c6b9ec4d8e88be44",
			},
			Deleters: map[string][]string{"artifacts": {"api.server.removeArtifact"}},
		}},
	"docs.Service.ClosedIssueVersions": {Kind: Holds, Reason: "a reopen's read of the issue's documents it lists in its transaction under the issue's owner lock, " +
		"which its caller takes before it (writeIssueAttempt, prepareRestoration), and of each one's owner and latest version (lockArtifactOwner, " +
		"latestVersion): a document's row and its versions are deleted only by its removal (removeArtifact, artifactRemovalClears), which takes that " +
		"lock first (openArtifactWrite); every document's row is inserted with its first version in one transaction (createIssueFrom, and " +
		"QueueNewArtifact, whose callers CreateDocument and storeArtifact write that version, and the offline seeds of a database the server then " +
		"serves: dispatch-seed's seedRun.writeDocument, and the eval seed's seedWriter.writeIssues and writeArtifacts, both in the one transaction " +
		"of WriteSeed); and no statement deletes an issue (Census.Undeleted), so each listed document has both until the write ends",
		Facts: Facts{
			Code: map[string]string{
				"api.server.writeIssueAttempt":     "6701e1dc4e32f883",
				"api.server.prepareRestoration":    "78252c9abb6a44d2",
				"docs.Service.ClosedIssueVersions": "4c90ec9655a1cea3",
				"docs.lockArtifactOwner":           "ec94ed964e2a7faf",
				"docs.latestVersion":               "9e4773d864c467ea",
				"api.server.removeArtifact":        "c6b9ec4d8e88be44",
				"api.server.openArtifactWrite":     "0a3a0dd19a95a2c7",
				"api.server.createIssueFrom":       "dd8ec8d13b1264b6",
				"docs.CreateDocument":              "2c6aa82d5283a955",
				"api.server.storeArtifact":         "f5b37768affdceeb",
			},
			Deleters: map[string][]string{"artifacts": {"api.server.removeArtifact"}, "artifact_versions": {"api.artifactRemovalClears"}},
			Inserters: map[string][]string{"artifacts": {"api.server.createIssueFrom", "docs.QueueNewArtifact", "main.seedRun.writeDocument",
				"eval.seedWriter.writeIssues", "eval.seedWriter.writeArtifacts"}},
			Callers: map[string][]string{
				"api.artifactRemovalClears": {"api.server.removeArtifact"},
				"docs.QueueNewArtifact":     {"api.server.storeArtifact", "docs.CreateDocument"},
			},
		}},
	"api.specFormRestoreReason": {Kind: Drops, Reason: "a reopen's judgment of each withdrawn approval request it restores by the form of The Spec (openRestoredRequests): " +
		"it answers the words of the form's refusal and whether there is one, never the refusal, and a breach leaves the request resolved with those words as its " +
		"reason while the reopen goes on to answer 200"},
	"specform.ExtractDocument": {Kind: Holds, Reason: "the parse of the stored version texts a reopen's judgment of each withdrawn approval request reads " +
		"(specFormJudge.read): " + specFormParseReason},
	"api.writeIDTaken": {Kind: Holds, Reason: "the unique index of event_write_ids, which only a marked status write (POST /api/v2/issues/{key}/status-writes) gives a write id: " +
		"a PATCH carries none, so the index never refuses it"},
	"api.outageEndWrite.prepare": {Kind: Holds, Reason: "the outage route's end, whose effect and recovery point the issue write checks only where the end sets them (issueWriteCall.outageEnd): " +
		"a PATCH sets none, so no step reaches it"},
})

// reopenSpecFormReadsReason is why the census does not count the reads of the versions a reopen
// judges each withdrawn approval request it restores by (openRestoredRequests).
const reopenSpecFormReadsReason = "the reads of the versions a reopen's judgment of each withdrawn approval request it restores names, whose errors the reopen " +
	"returns: they refuse only a version a request names that no row holds, stored state no write of this server produces; and " + issueDescendantsRow

// issueDescendantsRow is why the read of the issues under a spec's root (refs.IssueDescendants)
// has no not-found, though no stop table can pin its statement.
const issueDescendantsRow = "the read of the issues under the spec's root (refs.IssueDescendants) answers one row: its select over the recursive WITH is " +
	"coalesce(array_agg(key order by key), '{}') with no GROUP BY, an aggregate, which answers one row over no rows too; its text takes the visibility " +
	"terms VisibleKind builds from stored kinds, which no hash of code holds, so Census.Built cannot pin it, and its not-found stays pinned here"

// specFormParseReason is why the census does not count the parse of The Spec's stored texts
// (specform.ExtractDocument) on a route that judges them by the form of The Spec.
const specFormParseReason = "its one error is the UnreadableError of a stored text the parser refuses (specform.UnreadableError), which each of its callers keeps as " +
	"a finding or an unread document of the judgment and never returns (specFormJudge.read, SpecForm.approvedSpecTexts, definitionJoins), so no refusal of the " +
	"parse is an answer"

// issueCreateStops are the entries and rules of POST /api/v2/issues that no input of a step and no
// row a write of this server stores can make refuse: the nodes the server builds for the issue and
// its spec, the commit of the empty document of a create with no spec, the existence read of the
// issue its advances name, which the create inserted before, and the outage route's join, which
// only the hooks of an outage create reach.
var issueCreateStops = map[string]RouteStop{
	"graphstore.QueueNodes":  {Kind: Holds, Reason: issueCreateNodesReason + "; and " + documentNodesReason},
	"graphstore.QueueCaused": {Kind: Holds, Reason: issueCreateNodesReason},
	"docs.Ledger.Commit": {Kind: Holds, Reason: "it commits an empty document for a create whose body holds no spec, which it cannot refuse, and for one " +
		"whose body holds a spec the spec's seed, whose refusals the judge answers at-call with this commit (judgeIssueCreateWrite, which names " +
		"docs.Service.SeedText and docs.Ledger.Commit); and " + newerContentReason},
	"api.requireIssueForAdvances": {Kind: Holds, Reason: "the create inserts the issue before it writes the priorities the issue advances, so the issue this reads always exists"},
	"docs.documentOwner": {Kind: Holds, Reason: "the one document a create seeds is its spec, which the create registers pending " +
		"(Ledger.RegisterPendingArtifact) before SeedText, so documentOwner answers its owner from the ledger and reads no row"},
	"api.server.loadIssue": {Kind: Holds, Reason: "the create reads back, in its own transaction, the issue it inserted just before (createIssueFrom); " +
		"for an external link another issue already holds, it reads the issue resolveIssueRef found by that link, which no write of this server deletes; " +
		"neither read can find no row"},
	"api.server.outageJoin": {Kind: Holds, Reason: "the outage route's join, which a create reaches only through the hooks of an outage create (outageCreate.Retry): POST /api/v2/issues passes none, so no step reaches it"},
}

const issueCreateNodesReason = "the issue's node and its spec's node, which the server builds from the key it numbers, the project the body names and the writer it resolves"

// commentNodeWrites are the graph writes of a comment: its author node, and its own node, whose
// visibility the going tool sets no input for (dispatch_comment and dispatch_suggest declare no
// visibility, though the comment body takes one).
var commentNodeWrites = map[string]RouteStop{
	"graphstore.QueueAuthored": {Kind: Holds, Reason: "the author node of a comment, over a node the server builds"},
	"graphstore.QueueNodes": {Kind: Holds, Reason: "the comment's own node (queueCommentRow), whose visibility the going tool sets no input for; and " +
		documentNodesReason},
	"graphstore.QueueCaused": {Kind: Holds, Reason: "the comment's own node (queueCommentCreated), whose visibility the going tool sets no input for; and " +
		answerFactsReason},
	"graphstore.CheckVisibilityAdmitted": {Kind: Holds, Reason: "commentStored's check of the comment's own node, whose visibility the going tool sets no input for"},
}

// messageCreateStops are the entries and rules of a message's create that no input of a step and
// no row a write of this server stores can make refuse: the message's own node, and the send of a
// targeted message's first attempt once the message's transaction has committed.
var messageCreateStops = map[string]RouteStop{
	"graphstore.QueueNodes":  {Kind: Holds, Reason: messageNodeReason},
	"graphstore.QueueCaused": {Kind: Holds, Reason: messageNodeReason},
	"graphstore.QueueReached": {Kind: Holds, Reason: "the node of the session the send of a targeted message's first attempt reached, " +
		"which the send's settle writes once the message's transaction has committed"},
	"api.server.recordPendingMessageDelivery": {Kind: Holds, Reason: "the claim of the send of a targeted message's first attempt once the " +
		"message's transaction has committed, bound to attempt 1 (deliverMessageResuming): only an unbound Retry meets its 409 POST_DELETED; " +
		"a keyed repeat's send (sendHeldMessageOn) carries no reply thread, so the claim re-reads the stored message's parent (loadMessageReplyThread), " +
		"whose 400 MESSAGE_INPUT refuses only a parent the message's own insert validated, and no write of this server deletes a message or changes its " +
		"issue_key, target or in_reply_to; bound to attempt 1, it updates and returns the attempt row it locked for update in the same transaction " +
		"under the same predicate, or, where that attempt has no row, inserts it (Census.OneRow)"},
}

// messageReplyStops are the entries and rules of a delivery reply that no input of a step and no
// row a write of this server stores can make refuse: the reply's own node, the node of the session
// the answered attempt reached, and the answer to a definition's side question.
var messageReplyStops = map[string]RouteStop{
	"graphstore.QueueNodes":           {Kind: Holds, Reason: messageNodeReason},
	"graphstore.QueueCaused":          {Kind: Holds, Reason: messageNodeReason},
	"graphstore.QueueSessionRecorded": {Kind: Holds, Reason: answeredDeliveryReason},
	"graphstore.QueueWrite":           {Kind: Holds, Reason: answeredDeliveryReason},
	"api.server.answerDefinitionFrame": {Kind: Holds, Reason: "the answer to a definition's side question, which names the definition's id: " +
		"this route's path names a message (requireMessageV2), and no definition's id names one"},
}

// messageCorrectionStops are the rules of an edit and a delete of a message that only stored state
// no write of this server produces can make refuse: the read of the thread its event names.
var messageCorrectionStops = map[string]RouteStop{
	"api.loadMessageReplyParent": {Kind: Holds, Reason: "the thread of a stored issue message, read for its correction's event: its in_reply_to " +
		"names a message of its own issue, which its create held it to, and no write of this server moves or removes a message"},
}

// messageDeleteStops are the entries of a message's delete that no input of a step can make
// refuse: the index of the body the delete clears.
var messageDeleteStops = map[string]RouteStop{
	"refs.PlanItemIndex": {Kind: Holds, Reason: "the delete indexes the body it clears, an empty text, which no plan of an index refuses"},
}

const (
	messageNodeReason = "the message's own node, which the server builds from the id it takes, the issue or the " +
		"thread's parties it reads and the writer it resolves: no message body declares a visibility"
	answeredDeliveryReason = "the node of the session an answered attempt reached and its delivered_to tuple, which the " +
		"server builds from the attempt's own row (queueAnsweredDelivery)"
)

const askTransitionReason = "a graph write of the ask transition (QueueCaused over the held facts, the asks' node writes), over a node and words the server builds"

// askCreateStops are the entries of an ask create that no input of a step and no row a write of
// this server stores can make refuse: the ask's node and the asker's follow, which the server
// builds.
var askCreateStops = map[string]RouteStop{
	"graphstore.QueueNodes":  {Kind: Holds, Reason: askCreateNodesReason + "; and " + documentNodesReason},
	"graphstore.QueueCaused": {Kind: Holds, Reason: askCreateNodesReason + "; and " + answerFactsReason},
	"asks.PlannedFollow.Queue": {Kind: Holds, Reason: "the asker's follow of the ask it opened, over the writer the server resolves and the ask's node it builds; " +
		"and " + askBlockFollowReason},
}

const (
	askCreateNodesReason      = "the ask's node and the asker's follow, which the server builds from the ask it draws, the owner the path names and the writer it resolves; the ask's body sets no value of either"
	askTransitionCommitReason = "the ledger's commit of a transition's copies of a block ask's block and of an approval's reviews, whose own refusals are those over a stored " +
		"document no write of this server produces; a block ask's write of its state into its block, which the document's bounds can refuse, the judge " +
		"answers at-call with this commit (blockStateAtCall); and a closed owner the transition refuses under the owner's lock before it writes " +
		"(requireOpenOwner), which the close takes too, and the judge refuses first by the same check (judgeAskUnderOwner, openOwnerRefusal), so " +
		"the commit never writes into a closed issue's document; " + newerContentReason
	askFollowReason = "the follower's node and the followed_by the follow states on the ask's node, which the server builds from the path's ask and session; the route's body sets no value of either"
)

// uploadStops are the entries of an upload (storeArtifact) that no input of a step can make
// refuse, on each of its three routes: the new artifact's node, which the server builds; the
// commit of an empty document's seed; and the answer's read of the row, which reads no text and no
// blocks.
var uploadStops = map[string]RouteStop{
	"docs.QueueNewArtifact": {Kind: Holds, Reason: "the new artifact's node, which the server builds from the owner the path names, the slug it mints and the writer it resolves: " +
		"dispatch_artifact sets no visibility"},
	"graphstore.QueueCaused": {Kind: Holds, Reason: "the new artifact's node the server builds (docs.QueueNewArtifact)"},
	"docs.Ledger.CommitReading": {Kind: Holds, Reason: "it commits an empty document's seed, which it cannot refuse, and nothing for a file; the " +
		"read it runs before the commit is the answer's read of the artifact's row (loadArtifactRowByID), which the upload inserted in that " +
		"transaction or updated there under the document owner's lock, which removeArtifact, the one statement that deletes the row, takes first"},
	"docs.Service.Blocks":           {Kind: Holds, Reason: uploadAnswerReason},
	"docs.Service.KeptText":         {Kind: Holds, Reason: uploadAnswerReason},
	"docs.Service.KeptTexts":        {Kind: Holds, Reason: uploadAnswerReason},
	"docs.Service.TextWithAsks":     {Kind: Holds, Reason: uploadAnswerReason},
	"docs.Service.TextsWithAsks":    {Kind: Holds, Reason: uploadAnswerReason},
	"docs.Service.VersionAskedText": {Kind: Holds, Reason: uploadAnswerReason},
}

const uploadAnswerReason = "the upload's answer reads its row with no include (answerUploadV2), so it reads no document text and no blocks"
