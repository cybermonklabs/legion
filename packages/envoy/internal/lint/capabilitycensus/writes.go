package capabilitycensus

import (
	"go/ast"
	"go/token"
	"go/types"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	pg_query "github.com/pganalyze/pg_query_go/v6"
	pgquery "github.com/wasilibs/go-pgquery"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore/graphstoretest"
	"github.com/sjawhar/envoy/internal/lint/internal/program"
	"github.com/sjawhar/envoy/internal/lint/internal/report"
	"github.com/sjawhar/envoy/internal/lint/internal/sqltext"
	"github.com/sjawhar/envoy/internal/lint/keyedwrite"
)

// The walk of the capability route's writes holds, beside the trace test of package api
// (TestEveryReadOfACapabilityCheckRunsInOneReadOnlyTransaction), that POST
// /api/v2/me/capability-checks writes nothing. It starts at the route's handler and at every
// judge: judgeStep, each judge declareCapabilityJudge names and each read of a body's targets
// declareStepBodyTargets names. It follows every call, a go and a deferred one among them, the
// functions a call is handed and the literals a body declares, and it enters every census stop,
// since a stop excuses a refusal and not a write. A call through a value of a judge's type reaches
// every judge, and one of a body-target read's type every read.
//
// The route's transaction is the variable the handler's read-only BeginTx answers, followed down
// each call that hands it to a parameter. A statement sent there passes whatever it writes:
// read-only mode refuses a write, and the check's rollback discards a notify. Every other
// statement is judged by its SQL: a read (a select, a with ... select, values or table) passes; a
// write (keyedwrite.Writes, or a call of a function of keyedwrite.WritingSQLFunctions) passes only
// at a site of the caller resolution's list (Census.Resolution) that the walk from the handler
// reaches and no judge does, with the table and the columns the list names; and any other
// statement, or one whose SQL the census cannot read, reports. A statement whose SQL is a
// parameter of its function is judged where each reached caller names it. Wherever it is sent, a
// statement reports that begins or ends a transaction, but the handler's own begin and a rollback
// of the route's transaction, or that takes a lock, notifies, moves a sequence or sets the session
// (writeLock, lockingFunction), unless the list names its site; and so does one whose functions
// the census cannot read (readSQL). A statement's functions are those Postgres's scanner reads it
// as calling, each by its name past any schema, quoted or not.
//
// It reports besides each write that is no SQL: a method of docs.Service Census.DocsReads does not
// name, the docs ledger's Queue, a graphstore writer, a call of pgx that is neither a statement nor
// a read pgxReads names, a call outside the module that neither computes only its result
// (Census.ResultOnly) nor is an outbound read (Census.OutboundReads), and a call of a method or a
// func value of a field of package api's Deps that Census.Calls does not name. A call of the
// standard library that Census.ResultOnly passes runs the methods methodsRun names of the values
// it is handed, so the walk enters each method of the program of those names (runMethods). It
// reads a call through a func value, of a parameter among them, and a call of a
// method of an interface of the module as the census's walks read it (run.shapeOf,
// walk.paramCallees, reader.unlisted): a call that reading cannot follow reports on this walk
// too, in its words, since this walk enters the stops the reach walks do not; one through a
// parameter whose argument names no function reports as on every walk (unread:). A function the
// value can be, or a method a value of the interface can run, that
// no summary keeps is judged by what its package's summary lists it as running outside the module
// (program.Package.Unkept), since an outside call is a write the census reads; and a function
// outside the module the value can be, as a call of it. An interface of the module the program
// makes no value of is one only main wires in, which this walk reads nothing of, so it reports. A
// function the walk passes as a read, or reports, is not entered.
//
// The same reader runs beneath each Drops stop, off any transaction, and reports nothing there:
// each write it finds, and each statement whose SQL it cannot read, is an item of the stop's
// holdings ("<function> writes <table>", "<function> writes unread"), since such a write can make
// a row that a later insert meets as 23505. There it reads a parameter at the calls it came
// through, as on the capability route's walk, so a helper beneath the stop runs only what the
// stop's own path hands it, and a parameter of a route stop's own function at the calls its
// route's walk makes (walk.cameFrom); it follows a call of a Deps field as any other call, since
// Census.Calls judges only the capability route's own; and a statement whose table its code
// builds at run time writes a table it cannot read (runtimeTable).

const (
	checkWrites = "writes"
	// capabilityRoute is the route whose handler the walk starts at, as the route table names it.
	capabilityRoute            = "POST /api/v2/me/capability-checks"
	bodyTargetsDeclarationName = "api.declareStepBodyTargets"
	// judgesVar and bodyTargetsVar are package api's maps of the declared judges and the declared
	// body-target reads: a call through a value of either's element type runs one of them.
	judgesVar      = "capabilityJudges"
	bodyTargetsVar = "stepBodyTargets"
	depsType       = "Deps"
	docsPath       = report.ModulePath + "/internal/dispatch/docs"
	graphstorePath = report.ModulePath + "/internal/dispatch/graphstore"
	pgxModule      = "github.com/jackc/pgx/v5"
	// cutEnd ends the read-only transaction the pool opens under a cut, which Census.AtCut may
	// name only while no cut reaches the capability route's context (asOfReadFault), and
	// asOfAnswers the kind of a row's Read that asOfGate runs at a cut.
	cutEnd      = "store.endRead"
	asOfAnswers = "asOfAnswers"
)

// The patterns write the space between two words of SQL as \s+, so this package's own source
// folds to no statement a rule refuses; a statement's text has its whitespace collapsed.
var (
	// transactionControl is a statement that begins or ends a transaction or a part of one.
	transactionControl = regexp.MustCompile(`(?:^|;)\s*(?:begin|start\s+transaction|commit|end|rollback|abort|savepoint|release|prepare\s+transaction|set\s+transaction)\b`)
	// writeLock is a statement that a read-only transaction still runs and that changes what
	// another transaction or the session sees: a lock of any kind, a notify, a sequence's move and
	// a setting of the session.
	writeLock = regexp.MustCompile(`\bpg_(?:try_)?advisory|\bowner_lock\b|\bfor\s+(?:no\s+key\s+)?update\b|\bfor\s+(?:key\s+)?share\b|(?:^|;)\s*(?:lock|notify)\b|\b(?:pg_notify|nextval|setval|set_config)\s*\(`)
	// readStatement is a statement that only reads.
	readStatement = regexp.MustCompile(`^\(*\s*(?:select|with|values|table)\b`)
	// writtenTable is the table each write of a statement writes.
	writtenTable = regexp.MustCompile(`\b(?:insert\s+into|delete\s+from|merge\s+into|truncate(?:\s+table)?)\s+(?:only\s+)?([a-z_][a-z0-9_."]*)|\bupdate\s+(?:only\s+)?([a-z_][a-z0-9_."]*)(?:\s+(?:as\s+)?[a-z_]+)?\s+set\b`)
	// insertedColumns, updatedColumns and conflictColumns read the columns a single-table write
	// writes, as the trace test of package api reads them.
	insertedColumns = regexp.MustCompile(`^insert\s+into\s+(?:public\.)?(\w+)(?:\s+as\s+\w+)?\s*\(([^)]*)\)`)
	updatedColumns  = regexp.MustCompile(`^update\s+(?:public\.)?(\w+)(?:\s+as\s+\w+)?\s+set\s+(.*?)(?:\s+where\s+|\s+returning\s+|$)`)
	conflictColumns = regexp.MustCompile(`\s+do\s+update\s+set\s+(.*?)(?:\s+where\s+|\s+returning\s+|$)`)
	writingFunction = regexp.MustCompile(`\b(` + strings.Join(keyedwrite.WritingSQLFunctions, "|") + `)\s*\(`)
)

// statementMethods are the methods of a statement receiver the walk judges as statements, never
// entering them: a receiver outside the module, an interface, or one of program.DatabaseReceivers.
var statementMethods = []string{"Exec", "Query", "QueryRow", "SendBatch", "CopyFrom", "Begin", "BeginCurrent", "BeginTx", "BeginFunc", "Commit", "Rollback"}

// transactionMethods are the statement methods that begin or end a transaction, by what each does.
var transactionMethods = map[string]statementKind{"Begin": begins, "BeginCurrent": begins, "BeginTx": begins, "BeginFunc": begins, "Commit": commits, "Rollback": rollsBack}

// answerTypes are net/http's types through which a route reads its request and writes its answer:
// their methods change nothing another request reads.
var answerTypes = []string{"Request", "ResponseWriter", "Header"}

// pgxReads are the calls of pgx, beside its statements, that the walk passes, each named as
// Census.ResultOnly names a call (outsideCall.keys): each reads what a statement answered, an
// error or a command tag a statement answered, or computes only its result. Any other call of pgx
// can send what no statement method shows or change the session, such as a connection's
// ExecParams, Prepare or LargeObjects, or a pool's Reset, so it reports.
var pgxReads = []string{
	pgxModule + ".Rows.Next", pgxModule + ".Rows.Scan", pgxModule + ".Rows.Values", pgxModule + ".Rows.RawValues", pgxModule + ".Rows.Err",
	pgxModule + ".Rows.Close", pgxModule + ".Rows.CommandTag", pgxModule + ".Rows.FieldDescriptions",
	pgxModule + ".Row.Scan",
	pgxModule + ".CollectableRow.Scan", pgxModule + ".CollectableRow.Values", pgxModule + ".CollectableRow.RawValues",
	pgxModule + ".CollectableRow.FieldDescriptions",
	pgxModule + ".BatchResults",
	// A queued query's Exec, Query and QueryRow register the function that reads its result, and a
	// batch's Len counts what it queued.
	pgxModule + ".QueuedQuery.Exec", pgxModule + ".QueuedQuery.Query", pgxModule + ".QueuedQuery.QueryRow", pgxModule + ".Batch.Len",
	pgxModule + ".CollectRows", pgxModule + ".CollectOneRow", pgxModule + ".CollectExactlyOneRow", pgxModule + ".AppendRows", pgxModule + ".ForEachRow",
	pgxModule + ".RowTo", pgxModule + ".RowToAddrOf", pgxModule + ".RowToMap", pgxModule + ".RowToStructByName", pgxModule + ".RowToStructByNameLax",
	pgxModule + ".RowToStructByPos", pgxModule + ".RowToAddrOfStructByName", pgxModule + ".RowToAddrOfStructByNameLax", pgxModule + ".RowToAddrOfStructByPos",
	pgxModule + ".Identifier.Sanitize",
	pgxModule + "/pgconn.CommandTag",
	pgxModule + "/pgconn.PgError.Error", pgxModule + "/pgconn.PgError.SQLState", pgxModule + "/pgconn.SafeToRetry", pgxModule + "/pgconn.Timeout",
}

// methodsRun are the methods of the values it is handed that a call of the standard library runs,
// by the call as Census.ResultOnly names one (outsideCall.keys): a package, a function, a method,
// or an interface whose methods a value of a standard-library type runs on the values it wraps.
// json's encoding and decoding runs a value's own encoding methods at any depth of it, errors'
// Is and As run the Is, As and Unwrap of each error of a chain, fmt's formatting runs a value's
// Error, String, Format and GoString, slog's logger runs its handler's Enabled, Handle, WithAttrs
// and WithGroup and its handlers resolve a LogValue and format as fmt and json do, writing what
// they format, and sort's Sort runs Len, Less and Swap. A call that reads or writes through an io
// interface runs a reader's Read, ReadByte or ReadRune, or a writer's Write, WriteString,
// ReadFrom or WriteTo, of the value it is handed or wraps; no call the census passes closes or
// seeks one. net/http's ResponseController runs a response writer's Unwrap and the method it
// stands for (FlushError or Flush for its Flush). An HMAC runs the Write, Sum, Reset, Size and
// BlockSize of the hash the constructor hmac.New is handed makes, a function the walk follows as
// any handed one, so a call of a hash.Hash, which may be an HMAC, runs them too.
var methodsRun = map[string][]string{
	"encoding/json":    jsonMethods,
	"encoding/json/v2": jsonMethods,
	"errors":           {"Is", "As", "Unwrap"},
	"fmt":              {"Error", "String", "Format", "GoString"},
	"log/slog":         {"LogValue", "Error", "String", "Format", "GoString", "MarshalJSON", "MarshalText", "Write", "Enabled", "Handle", "WithAttrs", "WithGroup"},
	"sort.Sort":        sortMethods,
	"sort.Stable":      sortMethods,
	"sort.IsSorted":    sortMethods,
	"crypto/hmac.New":  hashMethods,
	"hash.Hash":        hashMethods,

	"bytes.Buffer.ReadFrom":                     {"Read"},
	"bytes.Buffer.WriteTo":                      {"Write"},
	"bytes.Reader.WriteTo":                      {"Write"},
	"strings.Reader.WriteTo":                    {"Write", "WriteString"},
	"strings.Replacer.WriteString":              {"Write", "WriteString"},
	"compress/gzip.Writer.Write":                {"Write"},
	"compress/gzip.Writer.Flush":                {"Write"},
	"compress/gzip.Writer.Close":                {"Write"},
	"encoding/binary.Read":                      {"Read"},
	"encoding/binary.Write":                     {"Write"},
	"encoding/binary.ReadUvarint":               {"ReadByte"},
	"encoding/binary.ReadVarint":                {"ReadByte"},
	"encoding/json.Encoder.Encode":              {"Write"},
	"encoding/json.Decoder.Decode":              {"Read"},
	"encoding/json.Decoder.Token":               {"Read"},
	"encoding/json.Decoder.More":                {"Read"},
	"encoding/json/v2.MarshalWrite":             {"Write"},
	"encoding/json/v2.MarshalEncode":            {"Write"},
	"encoding/json/v2.UnmarshalRead":            {"Read"},
	"encoding/json/v2.UnmarshalDecode":          {"Read"},
	"encoding/json/jsontext.Encoder.WriteToken": {"Write"},
	"encoding/json/jsontext.Encoder.WriteValue": {"Write"},
	"encoding/json/jsontext.Decoder.ReadToken":  {"Read"},
	"encoding/json/jsontext.Decoder.ReadValue":  {"Read"},
	"encoding/json/jsontext.Decoder.PeekKind":   {"Read"},
	"encoding/json/jsontext.Decoder.SkipValue":  {"Read"},
	"fmt.Fprint":                                {"Write"},
	"fmt.Fprintf":                               {"Write"},
	"fmt.Fprintln":                              {"Write"},
	"io.ReadAll":                                {"Read"},
	"io.ReadFull":                               {"Read"},
	"io.ReadAtLeast":                            {"Read"},
	"io.Copy":                                   {"Read", "Write", "ReadFrom", "WriteTo"},
	"io.CopyBuffer":                             {"Read", "Write", "ReadFrom", "WriteTo"},
	"io.CopyN":                                  {"Read", "Write", "ReadFrom"},
	"io.Reader":                                 {"Read"},
	"io.Writer":                                 {"Write"},
	"mime.WordDecoder.Decode":                   {"Read"},
	"mime.WordDecoder.DecodeHeader":             {"Read"},
	"regexp.MatchReader":                        {"ReadRune"},
	"regexp.Regexp.MatchReader":                 {"ReadRune"},
	"regexp.Regexp.FindReaderIndex":             {"ReadRune"},
	"regexp.Regexp.FindReaderSubmatchIndex":     {"ReadRune"},

	"net/http.ResponseController.SetReadDeadline":  {"Unwrap", "SetReadDeadline"},
	"net/http.ResponseController.SetWriteDeadline": {"Unwrap", "SetWriteDeadline"},
	"net/http.ResponseController.Flush":            {"Unwrap", "FlushError", "Flush"},
	"net/http.ResponseController.Hijack":           {"Unwrap", "Hijack"},
	"net/http.ResponseController.EnableFullDuplex": {"Unwrap", "EnableFullDuplex"},
}

var (
	jsonMethods = []string{"MarshalJSON", "MarshalJSONTo", "MarshalText", "AppendText", "UnmarshalJSON", "UnmarshalJSONFrom", "UnmarshalText"}
	hashMethods = []string{"Write", "Sum", "Reset", "Size", "BlockSize"}
	sortMethods = []string{"Len", "Less", "Swap"}
)

// runInterfaces are the interfaces of the standard library through which a call of methodsRun
// runs a module method, by the method's name: a named interface ("io.Writer"), or, where the
// package tests the value against an interface it does not export, a method whose signature that
// interface's one shares ("net/http.ResponseController.SetReadDeadline"), as an interface of that
// method alone. A call runs such a method only on a value of a type that implements the interface,
// which some function converted to an interface, so the walk enters it as it follows a call of the
// interface's method (runTypedMethods); one of another signature, such as refs.ItemRepair's Write
// of a transaction, is none of these. A name methodsRun gives and this does not runs by its name.
var runInterfaces = map[string]string{
	"Read":             "io.Reader",
	"Write":            "io.Writer",
	"WriteString":      "io.StringWriter",
	"ReadFrom":         "io.ReaderFrom",
	"WriteTo":          "io.WriterTo",
	"ReadByte":         "io.ByteReader",
	"ReadRune":         "io.RuneReader",
	"Sum":              "hash.Hash",
	"Reset":            "hash.Hash",
	"Size":             "hash.Hash",
	"BlockSize":        "hash.Hash",
	"Flush":            "net/http.Flusher",
	"Hijack":           "net/http.Hijacker",
	"FlushError":       "net/http.ResponseController.Flush",
	"SetReadDeadline":  "net/http.ResponseController.SetReadDeadline",
	"SetWriteDeadline": "net/http.ResponseController.SetWriteDeadline",
	"EnableFullDuplex": "net/http.ResponseController.EnableFullDuplex",
	"Enabled":          "log/slog.Handler",
	"Handle":           "log/slog.Handler",
	"WithAttrs":        "log/slog.Handler",
	"WithGroup":        "log/slog.Handler",
}

// statementKind is what a statement does. A batch's send (sendsBatch) is judged by the statements
// its batch queues, each at its Queue.
type statementKind int

const (
	sendsSQL statementKind = iota
	begins
	commits
	rollsBack
	copies
	sendsBatch
)

// Where a statement is sent, beside a parameter of its function: the route's transaction, or any
// other value.
const (
	onOther = -1
	onTx    = -2
)

// writeArg is what a reached call hands one parameter of the function it runs: the route's
// transaction, one of the caller's parameters it never assigns, or any other value, and, for a
// string, its text as package sqltext folds it, or, where the fold cannot read it, each constant
// it may hold (program.Sink.ConstantTexts).
type writeArg struct {
	tx    bool
	param int
	text  string
	known bool
	texts []string
}

// place is where a finding goes: a position of the pass's files, or a site of another package's.
type place struct {
	at   token.Pos
	site report.Site
}

// writeSite is one reached call of a function: its caller, where, and the call that hands the
// function its arguments, from shift on: an api caller's from its syntax (expr), any other's from
// its summary (site). passed marks a function handed as a value or declared as a literal, whose
// parameters no argument of the call places, and byValue a method the call reaches through a value
// whose type the census reads only from conversions: a call of the standard library runs it on a
// value it is handed (runMethods), or a call of an interface's method dispatches to it.
type writeSite struct {
	caller          *node
	at              place
	expr            *ast.CallExpr
	site            *program.CallSite
	shift           int
	passed, byValue bool
}

// writeStatement is a statement a function the walk reached sends: its site (Census.Resolution's
// key), what it does, the parameter it is sent on (onTx, onOther), the parameter that holds its
// SQL or -1, and its SQL's text where that is no parameter, or each constant it may hold;
// admitted marks the handler's own begin.
type writeStatement struct {
	fn       *node
	at       place
	key      SiteKey
	kind     statementKind
	recv     int
	sql      int
	text     string
	known    bool
	texts    []string
	admitted bool
}

// writeUse is a call c of n's, at site, through a parameter index of a function the walk came into:
// each edge into that function runs what its call passes there (walk.argumentAt).
type writeUse struct {
	n     *node
	c     *call
	site  writeSite
	index int
	arity int
}

// heldCall is a call of an implementation the type gate holds: the callee, its call, and whether
// a judge's walk met it, which it keeps once entered.
type heldCall struct {
	callee  *node
	site    writeSite
	judging bool
}

// rowRead is a call of a row's Scan or of a method of a batch's results whose receiver comes
// from a statement the walk reads (rowOrigin), held until the walk has met every caller of the
// function whose parameter it is sent on: method is the statement's (QueryRow, Query, SendBatch),
// recv what it is sent on (onTx, onOther or a parameter of the calling function or of the one
// that declares it), judging whether a judge's walk met the call, and entered each callee the walk
// entered for it.
type rowRead struct {
	site    *program.CallSite
	call    writeSite
	method  string
	recv    sentOn
	judging bool
	entered map[*node]bool
}

// writesWalk is one walk of the reader: the capability route's, or the one beneath a Drops stop
// (drops), which holds no route transaction and makes items rather than findings.
type writesWalk struct {
	c     *checker
	table Census
	drops bool
	sql   *sqltext.Result
	// tx is the variable the handler's read-only BeginTx answers, and begin that call.
	tx    *types.Var
	begin *ast.CallExpr
	// judgeType and readType are the element types of judgesVar and bodyTargetsVar; judges and
	// reads the functions declared there.
	judgeType, readType types.Type
	judges, reads       []*node
	// reached is each function the walk ran, and judged each one a judge's walk ran.
	reached    map[*node]bool
	judged     map[*node]bool
	judging    bool
	sites      map[*node][]writeSite
	statements []writeStatement
	findings   []finding
	items      map[string]int
	resolved   map[int]bool
	called     map[SiteKey]bool
	// builtMet is each Census.BuiltReads entry the walk met at a statement it cannot read.
	builtMet map[SiteKey]bool
	// unkept is each call outside the module each function of the program no summary keeps runs
	// (program.Package.Unkept), and idle each such function that runs none (program.Package.Idle),
	// by the function's package path and name there, once read.
	unkept map[program.Ref][]outsideCall
	idle   map[program.Ref]bool
	// assignedVars is each package-level variable the program assigns or takes the address of
	// (program.Package.AssignedVars), once read.
	assignedVars map[string]bool
	// gate holds each call of an interface method until a type its callee implements it for is
	// admitted, as it holds the census's walks for an interface declared outside the module
	// (typeGate): a value reaches an interface, the module's own or another's, only by a conversion.
	gate typeGate[heldCall]
	// rowReads is each rowRead the walk met, which settleRowReads enters.
	rowReads []*rowRead
	// reach holds, for the readings the census's walks share (walk.paramCallees,
	// walk.argumentAt), each edge the walk came into a function through, and uses each call
	// through a parameter of such a function the walk met.
	reach *walk
	uses  map[*node][]writeUse
	// ran is each package of methodsRun whose methods the walk entered (runMethods), and scanned
	// what Postgres's scanner reads of each text the walk judged (readSQL).
	ran     map[string]bool
	scanned map[string]sqlRead
	// valueMet is each entry of Census.ValueMethods the walk reached through a value, which it
	// passes there; pinsCalls marks the walk beneath such an entry (valueWrites), which makes an
	// item of each call outside the module it does not pass.
	valueMet  map[string]bool
	pinsCalls bool
}

// writes is each finding of the walk of the capability route's writes, and of the entries of
// Census.Resolution, Census.Calls and Census.DocsReads it no longer meets. A program with no
// capability route holds nothing to walk.
func (c *checker) writes(r *run, table Census, judges map[string]judge) []finding {
	handler, findings := c.capabilityHandler()
	if handler == nil {
		return findings
	}
	w := c.newWritesWalk(r, table, false)
	layerTypes, faults := c.checkLayerTypes(table.CheckLayers, r)
	maps.Copy(w.gate.converted, layerTypes)
	findings = append(findings, faults...)
	findings = append(findings, c.asOfReadFault(table)...)
	w.tx, w.begin = c.routeTransaction(handler)
	if w.tx == nil {
		w.findings = append(w.findings, c.findingAt(handler, checkWrites, "the census finds no read-only BeginTx the handler's transaction is begun with, "+
			"so it cannot tell a statement on the check's transaction from one off it: begin it as tx, err := pool.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly, …})"))
	}
	reads, faults := c.bodyReads()
	findings = append(findings, faults...)
	for _, route := range slices.Sorted(maps.Keys(judges)) {
		w.judges = append(w.judges, judges[route].node)
	}
	w.reads = reads
	w.judging = true
	w.visit(c.apiNode(judgeStepName))
	for _, origin := range append(slices.Clone(w.judges), w.reads...) {
		w.visit(origin)
	}
	w.judging = false
	w.visit(handler)
	w.settleRowReads()
	w.judgeStatements()
	findings = append(findings, w.findings...)
	for index, entry := range table.Resolution {
		if !w.resolved[index] {
			findings = append(findings, c.staleAt(entry.Site.Function, checkWrites, "Census.Resolution names its "+entry.Site.Form+" "+strconv.Itoa(entry.Site.Ordinal)+
				", which the walk from the capability route's handler does not reach as a statement that writes "+entry.writes()+": point the entry at the statement it names"))
		}
	}
	for _, key := range slices.SortedFunc(maps.Keys(table.Calls), compareSites) {
		if !w.called[key] {
			findings = append(findings, c.staleAt(key.Function, checkWrites, "Census.Calls names its call of a Deps field "+key.Form+" "+strconv.Itoa(key.Ordinal)+
				", which the walk of the capability route's writes does not meet: point the entry at the call it names"))
		}
	}
	for _, key := range slices.SortedFunc(maps.Keys(table.BuiltReads), compareSites) {
		if !w.builtMet[key] {
			findings = append(findings, c.staleAt(key.Function, checkWrites, "Census.BuiltReads names its statement "+key.Form+" "+strconv.Itoa(key.Ordinal)+
				", which the walk of the capability route's writes does not meet as a statement whose SQL it cannot read: take the entry off, or point it at the statement it names"))
		}
	}
	for _, name := range slices.Sorted(maps.Keys(table.DocsReads)) {
		if len(c.named[name]) == 0 && !c.declaredElsewhere(name) {
			findings = append(findings, c.staleAt(name, checkWrites, "Census.DocsReads names a method of docs.Service the program does not hold: point the entry at the method it names"))
		}
	}
	for _, name := range slices.Sorted(maps.Keys(table.AtCut)) {
		if len(c.named[name]) == 0 && !c.declaredElsewhere(name) {
			findings = append(findings, c.staleAt(name, checkWrites, "Census.AtCut names a function the program does not hold: point the entry at the function it names"))
		}
	}
	for _, name := range slices.Sorted(maps.Keys(table.ValueMethods)) {
		switch {
		case len(c.named[name]) == 0:
			findings = append(findings, c.staleAt(name, checkWrites, "Census.ValueMethods names a method the program does not hold: point the entry at the method it names"))
		case !w.valueMet[name]:
			findings = append(findings, c.staleAt(name, checkWrites, "Census.ValueMethods names "+name+", which the walk of the capability route's writes reaches "+
				"through no value, neither a call of the standard library that runs it on a value it is handed nor a call of an interface's method: take the entry off"))
		}
	}
	return findings
}

// dropWrites is each write, and each statement whose SQL the census cannot read, that the reader
// finds beneath nodes, a Drops stop's functions, off any transaction: "<function> writes <table>"
// and "<function> writes unread", with its count. route is the walk from the handler of a route
// stop's route, whose calls into nodes are what their parameters are read at (walk.cameFrom); nil
// for a walk stop.
func (c *checker) dropWrites(r *run, nodes []*node, route *walk) map[string]int {
	w := c.newWritesWalk(r, Census{}, true)
	w.reach.cameFrom(route, nodes)
	for _, n := range nodes {
		w.visit(n)
	}
	w.settleRowReads()
	w.judgeStatements()
	return w.items
}

// valueWrites is what an entry of Census.ValueMethods holds: beneath nodes, its method's, each
// write and each statement whose SQL the census cannot read, off any transaction, as beneath a
// Drops stop (dropWrites), and each call outside the module the walk does not pass,
// "<function> calls <call>".
func (c *checker) valueWrites(r *run, table Census, nodes []*node) map[string]int {
	w := c.newWritesWalk(r, table, true)
	w.pinsCalls = true
	for _, n := range nodes {
		w.visit(n)
	}
	w.settleRowReads()
	w.judgeStatements()
	return w.items
}

// valueMethodKey begins the stop of an entry of Census.ValueMethods in Census.Held's lines.
const valueMethodKey = "value "

// valueHoldings adds to held what each entry of Census.ValueMethods holds (valueWrites), under
// "value <name>", takes its lines out of pinned, and is the fault of each entry whose holdings
// differ from those Census.Held pins for it.
func (r *run) valueHoldings(table Census, pinned, held holdings) []finding {
	var faults []finding
	for _, name := range slices.Sorted(maps.Keys(table.ValueMethods)) {
		nodes := r.c.named[name]
		if len(nodes) == 0 {
			continue
		}
		key := valueMethodKey + name
		items := r.c.valueWrites(r, table, nodes)
		held[key] = items
		was := pinned[key]
		delete(pinned, key)
		if !maps.Equal(items, was) {
			faults = append(faults, r.c.findingAt(nodes[0], checkHeld, "the entry of Census.ValueMethods of "+name+" holds "+differing(was, items)+"; beneath it now "+
				differing(items, was)+". It holds only what Census.Held pins for it (capabilitycensus's stops_held.txt): pin a write or a call beneath it only where "+
				"the entry's reason holds for it; "+heldOutVar+"=<path> writes the lines the census finds"))
		}
	}
	return faults
}

// newWritesWalk is a walk of the writes of the capability route, or beneath a Drops stop (drops),
// under run r. Beneath a Drops stop, of a route any row of routeLayerTable may wrap, what the
// walk of routeLayers converts is admitted from the start; the capability route's own rows are
// Census.CheckLayers (checkLayerTypes).
func (c *checker) newWritesWalk(r *run, table Census, drops bool) *writesWalk {
	w := &writesWalk{
		c: c, table: table, drops: drops, sql: c.pass.ResultOf[sqltext.Analyzer].(*sqltext.Result),
		reached: map[*node]bool{}, judged: map[*node]bool{}, sites: map[*node][]writeSite{},
		items: map[string]int{}, resolved: map[int]bool{}, called: map[SiteKey]bool{}, builtMet: map[SiteKey]bool{},
		gate: newTypeGate[heldCall](r), reach: r.walkFrom(""), uses: map[*node][]writeUse{}, ran: map[string]bool{}, scanned: map[string]sqlRead{},
		valueMet: map[string]bool{},
	}
	if drops && r.layers != nil {
		maps.Copy(w.gate.converted, r.layers.converted)
	}
	if !drops {
		w.judgeType = c.mapElement(judgesVar)
		w.readType = c.mapElement(bodyTargetsVar)
	}
	return w
}

// checkLayerTypes is each type the wrappers of the rows of routeLayerTable that names names
// (Census.CheckLayers) convert, read from the walk from each row's wrap function, since those
// wrappers run on the capability route's request; and the finding of each name that is no row's
// wrap.
func (c *checker) checkLayerTypes(names []string, r *run) (map[string]bool, []finding) {
	wraps := map[string]*node{}
	for _, row := range c.layerTable.rows {
		if wrap := row.named["wrap"]; wrap != nil {
			wraps[wrap.name] = wrap
		}
	}
	converted := map[string]bool{}
	var findings []finding
	for _, name := range names {
		wrap := wraps[name]
		if wrap == nil {
			findings = append(findings, c.staleAt(name, checkWrites, "Census.CheckLayers names "+name+", which is the wrap of no row of routeLayerTable: "+
				"name each row whose applies holds for the capability route by its wrap function"))
			continue
		}
		maps.Copy(converted, r.walkFrom("", wrap).converted)
	}
	return converted, findings
}

// mapElement is the element type of package api's package-level map name, nil where it has none.
func (c *checker) mapElement(name string) types.Type {
	variable, ok := c.pass.Pkg.Scope().Lookup(name).(*types.Var)
	if !ok {
		return nil
	}
	if held, ok := variable.Type().Underlying().(*types.Map); ok {
		return held.Elem()
	}
	return nil
}

// capabilityHandler is the handler the route table mounts the capability route with, nil where the
// table mounts no capability route; and the fault of a handler the census cannot read.
func (c *checker) capabilityHandler() (*node, []finding) {
	for _, route := range c.read.Table.Routes() {
		if route.Name() != capabilityRoute {
			continue
		}
		for _, declared := range c.read.Declared {
			if declared.Declaration == route.Declaration && declared.Handler != nil {
				if handler := c.nodeOf(declared.Handler); handler != nil && handler.api {
					return handler, nil
				}
			}
		}
		return nil, []finding{{check: checkWrites, subject: capabilityRoute, message: "the census cannot read the capability route's handler, whose writes it walks: declare it as a method of package api's server"}}
	}
	return nil, nil
}

// asOfReadFault is the fault of Census.AtCut's entry of cutEnd where the capability route's row
// declares Read with AsOf set to asOfAnswers, the one kind asOfGate runs at a cut, or a Read the
// census cannot read as a literal; nil where the table names no such entry, or the row declares no
// Read, or a Read of any other kind.
func (c *checker) asOfReadFault(table Census) []finding {
	if _, named := table.AtCut[cutEnd]; !named {
		return nil
	}
	const holds = "Census.AtCut names " + cutEnd + " as run only under a cut, which holds only while no cut reaches the capability route's context"
	for _, route := range c.read.Table.Routes() {
		if route.Name() != capabilityRoute {
			continue
		}
		for _, declared := range c.read.Declared {
			read, set := declared.Fields["Read"]
			if declared.Declaration != route.Declaration || !set {
				continue
			}
			unread := c.staleAt(cutEnd, checkWrites, holds+", and the census cannot read the route's Read as a readEntry literal of a constant AsOf: write it as one")
			literal, ok := ast.Unparen(read).(*ast.CompositeLit)
			if !ok {
				return []finding{unread}
			}
			for _, element := range literal.Elts {
				field, ok := element.(*ast.KeyValueExpr)
				if !ok {
					return []finding{unread}
				}
				if key, isIdent := field.Key.(*ast.Ident); !isIdent || key.Name != "AsOf" {
					continue
				}
				value := c.pass.TypesInfo.Types[field.Value].Value
				if value == nil {
					return []finding{unread}
				}
				if kind, ok := c.pass.Pkg.Scope().Lookup(asOfAnswers).(*types.Const); ok && value.ExactString() == kind.Val().ExactString() {
					return []finding{c.staleAt(cutEnd, checkWrites, holds+", and the route's row declares an as-of read (Read.AsOf "+types.ExprString(field.Value)+
						"), which asOfGate runs at a cut: take the entry off")}
				}
			}
		}
	}
	return nil
}

// routeTransaction is the variable the handler's own read-only BeginTx answers, and that call.
func (c *checker) routeTransaction(handler *node) (*types.Var, *ast.CallExpr) {
	var tx *types.Var
	var begin *ast.CallExpr
	ast.Inspect(handler.body, func(visited ast.Node) bool {
		if _, literal := visited.(*ast.FuncLit); literal || tx != nil {
			return false
		}
		assign, ok := visited.(*ast.AssignStmt)
		if !ok || len(assign.Rhs) != 1 || len(assign.Lhs) == 0 {
			return true
		}
		call, ok := ast.Unparen(assign.Rhs[0]).(*ast.CallExpr)
		if !ok {
			return true
		}
		fn := c.calledFunc(call)
		if fn == nil || (fn.Name() != "BeginTx" && fn.Name() != "Begin" && fn.Name() != "BeginCurrent") || !readOnly(call) {
			return true
		}
		ident, ok := assign.Lhs[0].(*ast.Ident)
		if !ok {
			return true
		}
		object := c.pass.TypesInfo.ObjectOf(ident)
		if variable, ok := object.(*types.Var); ok {
			tx, begin = variable, call
		}
		return false
	})
	return tx, begin
}

// readOnly reports whether a BeginTx call opens a read-only transaction: an argument names
// ReadOnly, as program's summary reads it.
func readOnly(call *ast.CallExpr) bool {
	read := false
	for _, argument := range call.Args {
		ast.Inspect(argument, func(visited ast.Node) bool {
			if selector, ok := visited.(*ast.SelectorExpr); ok && selector.Sel.Name == "ReadOnly" {
				read = true
			}
			return !read
		})
	}
	return read
}

// bodyReads reads each declareStepBodyTargets("<METHOD> /api/v2<pattern>", (*server).<read>) call
// of package api's non-test files, and the faults of a call the census cannot read.
func (c *checker) bodyReads() ([]*node, []finding) {
	var reads []*node
	var faults []finding
	for _, file := range c.files {
		ast.Inspect(file, func(visited ast.Node) bool {
			call, ok := visited.(*ast.CallExpr)
			if !ok || c.calledName(call) != bodyTargetsDeclarationName {
				return true
			}
			if len(call.Args) != 2 {
				faults = append(faults, finding{at: call.Pos(), check: checkInput, subject: bodyTargetsDeclarationName, message: "declareStepBodyTargets takes a route and a read"})
				return true
			}
			read := c.functionValue(call.Args[1])
			if read == nil {
				faults = append(faults, finding{at: call.Pos(), check: checkInput, subject: bodyTargetsDeclarationName,
					message: "declareStepBodyTargets names a read the census cannot read: name it as (*server).<read>"})
				return true
			}
			if !slices.Contains(reads, read) {
				reads = append(reads, read)
			}
			return true
		})
	}
	return reads, faults
}

// visit runs n and walks what it runs, once the types n converts are admitted.
func (w *writesWalk) visit(n *node) {
	if n == nil || w.reached[n] {
		return
	}
	w.reached[n] = true
	if w.judging {
		w.judged[n] = true
	}
	w.gate.convert(w.c.convertedBy(n), w.release)
	switch {
	case n.api:
		w.readSyntax(n)
	case n.fn != nil:
		w.readSummary(n)
	}
}

// release enters held, a call the gate held, as the walk that met it.
func (w *writesWalk) release(held heldCall) {
	judging := w.judging
	w.judging = held.judging
	w.edge(held.callee, held.site)
	w.judging = judging
}

// edge records site, a reached call of callee, and walks callee: but a function Census.OutboundReads
// or Census.AtCut names, which the walk passes, one Census.ResolutionCalls names, which it passes
// only on the walk from the handler, however the call reaches it, and a method Census.ValueMethods
// names, which it passes where it reaches it through a value (writeSite.byValue), and beneath
// another entry (pinsCalls) wherever it is called, with an item of the call, since the entry's own
// pins hold what lies beneath it.
func (w *writesWalk) edge(callee *node, site writeSite) {
	if callee == nil {
		return
	}
	if _, entry := w.table.ValueMethods[callee.name]; entry && (site.byValue || w.pinsCalls) {
		if w.pinsCalls {
			w.items[heldName(site.caller)+" runs "+callee.name]++
		} else {
			w.valueMet[callee.name] = true
		}
		return
	}
	if _, resolution := w.table.ResolutionCalls[callee.name]; resolution {
		if w.judging || w.judged[site.caller] {
			w.report(site.caller, site.at, "it calls "+callee.name+", which Census.ResolutionCalls admits only on the walk from the capability route's handler, the caller "+
				"resolution's own: a judge reaches it here, so move the call out of the judge's path")
		}
		return
	}
	if _, read := w.table.OutboundReads[callee.name]; read {
		return
	}
	if _, cut := w.table.AtCut[callee.name]; cut {
		return
	}
	w.sites[callee] = append(w.sites[callee], site)
	if !site.passed {
		w.arrive(callee, site)
	}
	w.visit(callee)
}

// arrive keeps site, a reached call that runs callee with its arguments, as an edge the walk came
// into callee through, where a call through a parameter of callee runs what site passes there
// (walk.argumentAt), and enters that at each such call the walk met before.
func (w *writesWalk) arrive(callee *node, site writeSite) {
	c := writeCall(site)
	if c == nil {
		return
	}
	e := edge{caller: site.caller, call: c, callee: callee}
	args := w.reach.arguments()
	if slices.Contains(args.incoming[callee], e) {
		return
	}
	args.incoming[callee] = append(args.incoming[callee], e)
	for _, use := range slices.Clone(w.uses[callee]) {
		for _, fn := range w.reach.argumentAt(use.n, use.c, e, use.index, map[argued]bool{}) {
			w.edge(fn, shifted(fn, use.site, use.arity))
		}
	}
}

// report is a finding of the walk at where in n, or, for the walk beneath a Drops stop, nothing.
func (w *writesWalk) report(n *node, where place, message string) {
	if w.drops {
		return
	}
	w.findings = append(w.findings, finding{at: where.at, site: where.site, check: checkWrites, subject: n.function(), message: message})
}

// placeOf is where pos of n's summary is.
func placeOf(n *node, pos program.Pos) place {
	return place{site: n.fn.Package.Site(pos)}
}

// readSyntax reads an api function from its syntax: each call its own body makes, a go and a
// deferred one among them, a range statement's call of the func value it ranges over (rangeCall),
// and each literal it declares.
func (w *writesWalk) readSyntax(n *node) {
	sites := map[report.Site][]*program.CallSite{}
	if n.fn != nil {
		for _, site := range n.fn.Calls {
			sites[site.Site()] = append(sites[site.Site()], site)
		}
	}
	forms := map[string]int{}
	ast.Inspect(n.body, func(visited ast.Node) bool {
		switch x := visited.(type) {
		case *ast.FuncLit:
			w.edge(w.c.byLit[x], writeSite{caller: n, at: place{at: x.Pos()}, passed: true})
			return false
		case *ast.CallExpr:
			w.readCall(n, x, w.siteAt(x, sites), forms)
		case *ast.RangeStmt:
			if made := w.c.rangeCall(x); made != nil {
				w.readCall(n, made, w.siteAt(made, sites), forms)
			}
		}
		return true
	})
}

// siteAt is the call the summary keeps at x's place, nil where it keeps none.
func (w *writesWalk) siteAt(x *ast.CallExpr, sites map[report.Site][]*program.CallSite) *program.CallSite {
	at, arity, ok := w.c.callPlace(x)
	if !ok {
		return nil
	}
	name := ""
	if fn := w.c.calledFunc(x); fn != nil {
		name = w.c.siteName(fn)
	}
	for _, held := range sites[at] {
		if held.Name == name && held.Call.Arity == arity {
			return held
		}
	}
	return nil
}

// readCall reads one call of an api function's body.
func (w *writesWalk) readCall(n *node, x *ast.CallExpr, site *program.CallSite, forms map[string]int) {
	info := w.c.pass.TypesInfo
	if value, ok := info.Types[x.Fun]; ok && (value.IsType() || value.IsBuiltin()) {
		return
	}
	at := place{at: x.Pos()}
	fn := w.c.calledFunc(x)
	// ruleAtCallOf stores its rule in the answer for the write to call; the check never runs it.
	// A function handed to any other call runs where the callee calls it, so one the census holds
	// none of is judged here, as the summary of another package keeps it at the call
	// (program.Function.Outside).
	if fn == nil || funcName(fn) != ruleAtCallOfName {
		passed := writeSite{caller: n, at: at, expr: x, site: site, passed: true}
		for _, argument := range x.Args {
			value := w.c.functionValue(argument)
			if value == nil || value.lit != nil {
				continue
			}
			if handed := w.c.valueFunc(argument); !value.api && value.fn == nil {
				w.unkeptValue(n, place{at: argument.Pos()}, refName(handed))
				continue
			}
			w.edge(value, passed)
		}
		if site != nil {
			for _, handed := range site.Handed {
				w.edge(w.c.nodes[handed], passed)
			}
		}
	}
	if field, form, ok := w.depsCall(x); ok && !w.drops {
		forms["deps "+form]++
		w.depsRule(n, x, field, SiteKey{Function: n.name, Form: form, Ordinal: forms["deps "+form]})
		return
	}
	if fn == nil {
		w.valueCall(n, x, site, at)
		return
	}
	if kind, sql, ok := statementCall(fn, x); ok {
		forms[fn.Name()]++
		w.syntaxStatement(n, x, fn, kind, sql, SiteKey{Function: n.name, Form: fn.Name(), Ordinal: forms[fn.Name()]})
		return
	}
	recv := fn.Signature().Recv()
	call := writeSite{caller: n, at: at, expr: x, site: site}
	switch {
	case !report.InModule(fn.Pkg().Path()):
		outside := outsideOf(fn)
		if len(x.Args) > 0 {
			if value := info.Types[x.Args[0]].Value; value != nil {
				outside.arg = value.ExactString()
			}
		}
		if selector, ok := ast.Unparen(x.Fun).(*ast.SelectorExpr); ok && outside.iface {
			if selection, ok := info.Selections[selector]; ok {
				if named, ok := types.Unalias(selection.Recv()).(*types.Named); ok && named.Obj().Pkg() != nil && types.IsInterface(named) &&
					named.Obj().Pkg().Path()+"."+named.Obj().Name() != outside.path+"."+outside.recv {
					outside.within = named.Obj().Pkg().Path() + "." + named.Obj().Name()
				}
			}
		}
		w.outside(n, at, outside, "")
		if site != nil {
			w.implementations(site, call)
		}
	case recv != nil && types.IsInterface(recv.Type()):
		w.moduleInterface(n, at, site, call, funcName(fn))
	case w.nonSQLWrite(n, at, funcName(fn), fn.Pkg().Path(), methodType(fn), fn.Name()):
	case w.outboundRead(funcName(fn)):
	default:
		callee := w.c.nodeOf(fn)
		if !callee.api && callee.fn == nil {
			name := funcName(fn)
			w.unkeptCalls(n, at, program.Ref{Path: fn.Pkg().Path(), Name: name[strings.Index(name, ".")+1:]}, name)
		}
		w.edge(callee, call)
	}
}

// methodType is the name of the named type fn is a method of, "" for a function.
func methodType(fn *types.Func) string {
	if recv := fn.Signature().Recv(); recv != nil {
		if named := namedOf(recv.Type()); named != nil {
			return named.Obj().Name()
		}
	}
	return ""
}

// arg is what site hands the parameter index of the function it runs, and false where the call
// places no argument there.
func (w *writesWalk) arg(site writeSite, index int) (writeArg, bool) {
	at := index + site.shift
	switch {
	case site.passed || at < 0:
	case site.expr != nil:
		if at < len(site.expr.Args) && !(site.expr.Ellipsis.IsValid() && at == len(site.expr.Args)-1) {
			return w.argOf(site.caller, site.expr.Args[at]), true
		}
	case site.site != nil && at < site.site.Call.Arity:
		arg := writeArg{param: -1}
		for _, held := range site.site.Call.Holds {
			if held.Arg == at {
				arg.param = held.Param
				return arg, true
			}
		}
		for _, each := range site.site.Call.Args {
			if each.Index == at {
				arg.text, arg.known, arg.texts, arg.param = each.Text, each.Known, w.constants(each.Texts, each.TextVars), each.Param
			}
		}
		return arg, true
	}
	return writeArg{}, false
}

// argOf is what argument, an argument of a call n makes, hands its parameter.
func (w *writesWalk) argOf(n *node, argument ast.Expr) writeArg {
	arg := writeArg{param: -1}
	if ident, ok := ast.Unparen(argument).(*ast.Ident); ok {
		if variable, ok := w.c.pass.TypesInfo.Uses[ident].(*types.Var); ok {
			if w.tx != nil && variable == w.tx {
				arg.tx = true
				return arg
			}
			if index := slices.Index(n.params, variable); index >= 0 && !assigned(w.c.pass.TypesInfo, n.body, variable) {
				arg.param = index
				return arg
			}
		}
	}
	text, known := w.sql.Text(argument)
	arg.text, arg.known = sqltext.Collapse(text), known
	if !known && isStringType(w.c.pass.TypesInfo.TypeOf(argument)) {
		if texts, vars, ok := w.c.sinkOf(n).ConstantTexts(w.sql, argument); ok {
			for _, each := range texts {
				arg.texts = append(arg.texts, sqltext.Collapse(each))
			}
			arg.texts = w.constants(arg.texts, vars)
		}
	}
	return arg
}

// constants is texts, each constant a statement's SQL may hold (program.SQL.Texts), where each
// package-level variable of vars, which some of them come from, still holds its declared value,
// built of constants alone; nil where one does not: a function of the module assigns it or takes
// its address, init included, or a declaration takes its address (program.Package.AssignedVars),
// or its value takes what is no constant.
func (w *writesWalk) constants(texts, vars []string) []string {
	if len(vars) == 0 {
		return texts
	}
	if w.c.code == nil {
		w.c.code = newBuiltCode(w.c.prog)
	}
	if w.assignedVars == nil {
		w.assignedVars = map[string]bool{}
		for _, pkg := range w.c.prog.Packages {
			for _, name := range pkg.AssignedVars {
				w.assignedVars[name] = true
			}
		}
	}
	for _, name := range vars {
		declared := w.c.code.decls[name]
		if declared == nil || w.assignedVars[name] || !constantText(w.c.code, declared.Value, map[string]bool{}) {
			return nil
		}
	}
	return texts
}

// constantText reports whether text, a declaration's value, is built of constants alone: literals,
// constants and package-level declarations whose own values are.
func constantText(code *builtCode, text program.Text, seen map[string]bool) bool {
	switch text.Kind {
	case program.TextConst:
		return true
	case program.TextAll:
		for _, each := range text.Of {
			if !constantText(code, each, seen) {
				return false
			}
		}
		return true
	case program.TextDecl:
		if seen[text.Name] {
			return true
		}
		seen[text.Name] = true
		declared := code.decls[text.Name]
		return declared != nil && constantText(code, declared.Value, seen)
	}
	return false
}

// assigned reports whether body assigns variable, or takes its address, anywhere.
func assigned(info *types.Info, body *ast.BlockStmt, variable *types.Var) bool {
	is := func(expression ast.Expr) bool {
		ident, ok := ast.Unparen(expression).(*ast.Ident)
		return ok && info.ObjectOf(ident) == variable
	}
	found := false
	ast.Inspect(body, func(visited ast.Node) bool {
		switch x := visited.(type) {
		case *ast.AssignStmt:
			found = found || slices.ContainsFunc(x.Lhs, is)
		case *ast.IncDecStmt:
			found = found || is(x.X)
		case *ast.UnaryExpr:
			found = found || x.Op == token.AND && is(x.X)
		case *ast.RangeStmt:
			found = found || x.Tok == token.ASSIGN && (x.Key != nil && is(x.Key) || x.Value != nil && is(x.Value))
		}
		return !found
	})
	return found
}

// implementations walks each function site runs: what it names, what its variable or field holds,
// but a Scan of a row no function hands on as a pgx.Row (rowCallee), and, for a call of an
// interface method, the method of a type the gate has not admitted; the method a call of an
// interface method runs it reaches through a value (writeSite.byValue).
func (w *writesWalk) implementations(site *program.CallSite, call writeSite) {
	if rowReadCall(site) {
		if method, recv, ok := w.c.rowOrigin(call.caller, call.expr, call.site, w.tx); ok {
			w.rowReads = append(w.rowReads, &rowRead{site: site, call: call, method: method, recv: recv, judging: w.judging, entered: map[*node]bool{}})
			return
		}
	}
	gated := len(site.Implementers) > 0
	for callee := range site.Runs() {
		node := w.c.nodes[callee]
		if node == nil || !w.c.rowCallee(site, node) {
			continue
		}
		held := heldCall{callee: node, site: shifted(node, call, site.Call.Arity), judging: w.judging}
		if gated {
			if types, ok := w.c.implementing(site, callee); ok {
				held.site.byValue = true
				if !w.gate.admits(types) {
					w.gate.hold(types, held)
					continue
				}
			}
		}
		w.edge(held.callee, held.site)
	}
}

// settleRowReads enters, for each rowRead, the callees its statement lets it run: each one where
// some reading of the statement's receiver is no transaction of the check's, or the census cannot
// tell; where every reading is the check's transaction, those of a type a statement of that
// method on the transaction can answer (txAnswered). Entering meets more callers and more row
// reads, so it goes on until a pass enters nothing.
func (w *writesWalk) settleRowReads() {
	for changed := true; changed; {
		changed = false
		for _, read := range w.rowReads {
			var allowed map[string]bool
			if w.onTxAlone(read.recv.fn, read.recv.param, map[sentOn]bool{}) {
				allowed = w.gate.run.txAnswered(read.method)
			}
			for callee := range read.site.Runs() {
				node := w.c.nodes[callee]
				if node == nil || read.entered[node] || !w.c.rowCallee(read.site, node) {
					continue
				}
				types, typed := w.c.implementing(read.site, callee)
				if allowed != nil && typed && !slices.ContainsFunc(types, func(key string) bool { return allowed[key] }) {
					continue
				}
				read.entered[node], changed = true, true
				held := heldCall{callee: node, site: shifted(node, read.call, read.site.Call.Arity), judging: read.judging}
				held.site.byValue = typed
				if typed && !w.gate.admits(types) {
					w.gate.hold(types, held)
					continue
				}
				w.release(held)
			}
		}
	}
}

// onTxAlone reports whether every reading of recv, what a statement of fn is sent on, is the
// check's transaction: onTx, or a parameter each reached call of fn hands the transaction, or a
// parameter that is so in turn (sentArg). A passed callback counts only where its receiver's
// summary follows every use through calls or argument forwarding (passedOnTx).
func (w *writesWalk) onTxAlone(fn *node, recv int, seen map[sentOn]bool) bool {
	switch {
	case recv == onTx:
		return true
	case recv < 0:
		return false
	}
	if seen[sentOn{fn, recv}] {
		return true
	}
	seen[sentOn{fn, recv}] = true
	sites := w.sites[fn]
	if len(sites) == 0 {
		return false
	}
	for _, site := range sites {
		if site.passed {
			if !w.passedOnTx(fn, recv, site, seen) {
				return false
			}
			continue
		}
		sent, ok := w.sentArg(site, recv)
		if !ok || !w.onTxAlone(sent.fn, sent.param, seen) {
			return false
		}
	}
	return true
}

// sentArg is what site hands its callee's parameter index, as sentValue reads it in package api's
// syntax, and as the summary's Holds read it in any other; ok is false where the census reads no
// argument there.
func (w *writesWalk) sentArg(site writeSite, index int) (sentOn, bool) {
	at := index + site.shift
	switch {
	case site.passed || at < 0:
	case site.expr != nil:
		if at < len(site.expr.Args) && !(site.expr.Ellipsis.IsValid() && at == len(site.expr.Args)-1) {
			return w.c.sentValue(site.caller, site.expr.Args[at], w.tx), true
		}
	case site.site != nil && at < site.site.Call.Arity:
		for _, held := range site.site.Call.Holds {
			if held.Arg == at {
				return sentOn{site.caller, held.Param}, true
			}
		}
		return sentOn{site.caller, onOther}, true
	}
	return sentOn{}, false
}

// shifted is call for callee, an api function call runs through a value: a method run through a
// method expression's value takes its receiver as the call's first argument.
func shifted(callee *node, call writeSite, arity int) writeSite {
	if callee.object != nil && callee.object.Signature().Recv() != nil && len(callee.params) == arity-1 {
		call.shift = 1
	}
	return call
}

// valueCall reads a call of an api function's body that names no function: a literal called in
// place, a method of the error interface, a call through a value of a judge's or a body-target
// read's type, one through a value of a func type of another module, but a range statement's call
// (rangeCall), which runs what its value holds, and a call through any other func value
// (throughCall).
func (w *writesWalk) valueCall(n *node, x *ast.CallExpr, site *program.CallSite, at place) {
	info := w.c.pass.TypesInfo
	fun := ast.Unparen(x.Fun)
	call := writeSite{caller: n, at: at, expr: x, site: site}
	if lit, ok := fun.(*ast.FuncLit); ok {
		w.edge(w.c.byLit[lit], call)
		return
	}
	if selector, ok := fun.(*ast.SelectorExpr); ok {
		if selection, ok := info.Selections[selector]; ok && selection.Kind() == types.MethodVal && selection.Obj().Pkg() == nil {
			if site != nil {
				w.implementations(site, call)
			}
			return
		}
	}
	value := info.TypeOf(x.Fun)
	switch {
	case value == nil:
	case w.judgeType != nil && types.Identical(value, w.judgeType):
		for _, judge := range w.judges {
			w.edge(judge, shifted(judge, call, len(x.Args)))
		}
		return
	case w.readType != nil && types.Identical(value, w.readType):
		for _, read := range w.reads {
			w.edge(read, shifted(read, call, len(x.Args)))
		}
		return
	}
	_, arity, _ := w.c.callPlace(x)
	if named, ok := types.Unalias(value).(*types.Named); ok && named.Obj().Pkg() != nil && !report.InModule(named.Obj().Pkg().Path()) &&
		w.c.rangeOf[x] == nil {
		w.outside(n, at, outsideCall{path: named.Obj().Pkg().Path(), recv: named.Obj().Name(), value: true}, "")
		return
	}
	w.throughCall(n, at, call, arity)
}

// throughCall reads call, a call of n's through a func value, as the census's walks read it
// (run.shapeOf): it runs each function the value names, and each a variable or a field holds
// that a parameter of another function stored; a parameter it is, of n or of the function that
// declares a capture, runs what each call the walk came into that function through passes there
// (paramUse); a call routeLayerTable's rows or a next-layer parameter settle, and an at-call,
// runs what the census enters there (run.callees); a test seam or a Deps field the census table
// names runs nothing; and each function the value can be that the census holds none of is judged
// by what it runs (unkeptValue). What the census cannot follow reports on this walk too, in the
// census's own words, since this walk enters the stops the reach walks do not.
func (w *writesWalk) throughCall(n *node, at place, call writeSite, arity int) {
	r := w.gate.run
	c := writeCall(call)
	if c == nil {
		w.report(n, at, "it calls a func value at a call the census keeps no reading of, so the walk of the capability route's writes cannot follow it: "+
			"call the function itself")
		return
	}
	s := r.shapeOf(n, c)
	for _, message := range s.faults {
		w.report(n, at, message)
	}
	switch {
	case s.quiet:
		return
	case s.bodyReads:
		for _, read := range w.reads {
			w.edge(read, shifted(read, call, arity))
		}
		return
	case s.settled:
		for _, fn := range r.callees(c) {
			w.edge(fn, shifted(fn, call, arity))
		}
		return
	case !s.through:
		w.report(n, at, "it calls "+callText(n, c)+", a func value that holds no function the program names, so the walk of the capability route's writes "+
			"cannot follow it: call the function itself, or store only functions the program names in what it calls through")
		return
	}
	for _, fn := range append(slices.Clone(s.fns), s.stored...) {
		w.edge(fn, shifted(fn, call, arity))
	}
	for _, name := range s.unkept {
		w.unkeptValue(n, at, name)
	}
	for _, key := range s.params {
		w.paramUse(n, c, call, key, arity)
	}
}

// paramUse enters what key, a parameter that c, a call of n's at site, runs through, is passed at
// each call the walk came into key's function through (walk.paramCallees), and keeps the use for
// each such call the walk meets later (arrive).
func (w *writesWalk) paramUse(n *node, c *call, site writeSite, key paramKey, arity int) {
	w.uses[key.fn] = append(w.uses[key.fn], writeUse{n: n, c: c, site: site, index: key.param, arity: arity})
	for _, fn := range w.reach.paramCallees(n, c, key) {
		w.edge(fn, shifted(fn, site, arity))
	}
}

// unkeptValue judges, at where in n, a func value that can be name ("<path>.<name>"), a function
// the census holds none of: one outside the module as a call of it, one whose call answers the
// value among them, and one of the module by what its package's summary lists it as running
// (unkeptCalls); one no summary lists reports.
func (w *writesWalk) unkeptValue(n *node, where place, name string) {
	ref := splitRef(name)
	if !report.InModule(ref.Path) {
		call := outsideCall{path: ref.Path, name: ref.Name}
		if recv, method, ok := strings.Cut(ref.Name, "."); ok {
			call.recv, call.name = recv, method
		}
		w.outside(n, where, call, "")
		return
	}
	census := w.packageName(ref.Path) + "." + ref.Name
	if !w.unkeptCalls(n, where, ref, census) {
		w.report(n, where, "it calls a func value that can be "+census+", which no summary keeps or lists as not kept, so the walk of the capability route's writes "+
			"cannot judge what it runs: call the function itself")
	}
}

// splitRef is name, "<path>.<name>" as a Ref writes it, at the first dot past the path's last
// slash.
func splitRef(name string) program.Ref {
	slash := strings.LastIndex(name, "/") + 1
	dot := strings.Index(name[slash:], ".")
	if dot < 0 {
		return program.Ref{Name: name}
	}
	return program.Ref{Path: name[:slash+dot], Name: name[slash+dot+1:]}
}

// refName is fn as a Ref writes it, "<path>.<name>", a method by its type.
func refName(fn *types.Func) string {
	if recv := methodType(fn); recv != "" {
		return fn.Pkg().Path() + "." + recv + "." + fn.Name()
	}
	return fn.Pkg().Path() + "." + fn.Name()
}

// packageName is the name of the package of the program at path, path where it holds none.
func (w *writesWalk) packageName(path string) string {
	for _, pkg := range w.c.prog.Packages {
		if pkg.Path == path {
			return pkg.Name
		}
	}
	return path
}

// moduleInterface reads a call of a method name of an interface of the module as the census's
// walks read the interface (reader.unlisted, unexportedMethod, outsideNamed): the walk runs each
// implementation the program lists of a type it admits (implementations), and judges what each
// other value of the interface can run: the method of a type of the module no summary keeps, by
// what its package's summary lists it as running (unkeptCalls), and the method of a named type
// outside the module the program converts to the interface, as a call outside the module, each
// type as interfaceTypes reads it. An interface of an exported method the program makes no value
// of, and the table names no types for, is one only main wires in, which this walk cannot read,
// unlike the reach walks, so it reports; one the table names types for runs each, as main makes
// it, and a type it names that package api's program does not hold reports.
func (w *writesWalk) moduleInterface(n *node, at place, site *program.CallSite, call writeSite, name string) {
	c := writeCall(call)
	if site == nil || c == nil || site.Call.Names.Interface == 0 {
		w.report(n, at, "it calls "+name+", a method of an interface of the module at a call the program summary keeps no site of, so the walk of the "+
			"capability route's writes cannot follow it: call a function the program holds")
		return
	}
	held := site.Func.Package.Interfaces[site.Call.Names.Interface-1]
	id := held.Methods[site.Call.Names.Method].ID
	method, unexported := id[strings.LastIndex(id, ".")+1:], unexportedMethod(held, site.Call.Names.Method)
	fault := w.c.unlisted(c)
	if fault != "" {
		w.report(n, at, fault)
	}
	module, outside := w.interfaceTypes(held, id)
	listed, named := w.c.implementers[held.Name]
	if named {
		w.c.implementersMet[held.Name] = true
	}
	if missing := slices.DeleteFunc(slices.Clone(listed), w.c.holdsType); fault == "" && len(missing) > 0 {
		w.report(n, at, "it calls "+name+", whose implementers in Census.Implementers include "+strings.Join(missing, ", ")+", which package api's program does not "+
			"hold, so the walk cannot follow them: call a function the program holds, or make package api's program hold the type")
	}
	if len(module)+len(outside) == 0 && !named && !unexported {
		w.report(n, at, "it calls "+name+", a method of an interface of the module the program makes no value of, which only main wires in, so the walk of the "+
			"capability route's writes cannot tell what it runs: call a function the program holds, or name the interface in Census.Implementers with its types")
	}
	for _, key := range module {
		ref := w.methodRef(key, method)
		if w.c.prog.Func(ref.Path, ref.Name) != nil {
			continue
		}
		census := w.packageName(ref.Path) + "." + ref.Name
		if !w.unkeptCalls(n, at, ref, census) {
			w.report(n, at, "it calls "+name+", which runs "+census+", a method no summary keeps or lists as not kept, so the walk of the capability "+
				"route's writes cannot judge what it runs: call a function the program holds")
		}
	}
	for _, from := range outside {
		if unexported {
			break
		}
		pointer := strings.HasPrefix(from, "*")
		from = strings.TrimLeft(from, "*")
		dot := strings.LastIndex(from, ".")
		w.outside(n, at, outsideCall{path: from[:dot], recv: from[dot+1:], name: method, pointer: pointer}, "")
	}
	w.implementations(site, call)
}

// interfaceTypes is each type the program makes a value of held of, as program.Conversion keys a
// type: module, each named type of the module, from the conversions to held and to each
// interface of the module whose values held takes, each type Census.Implementers names for it
// that package api's program holds, and, for id, a method of an unexported name (qualified by its
// package), each type a non-test file of that package declares with a method of that name, which
// alone can implement it, but a type of a package only test files import, whose value no route
// makes (reader.productionPath); and outside, each named type outside the module a conversion
// converts (outsideNamed).
func (w *writesWalk) interfaceTypes(held program.Interface, id string) (module, outside []string) {
	if w.c.interfaces == nil {
		w.c.interfaces = newInterfaceValues(w.c.prog.Packages)
	}
	add := func(key string) {
		key, _, _ = strings.Cut(strings.TrimLeft(key, "*"), "[")
		if w.c.productionPath(key[:strings.LastIndex(key, ".")]) && !slices.Contains(module, key) {
			module = append(module, key)
		}
	}
	visited := map[string]bool{}
	var read func(key string)
	read = func(key string) {
		if visited[key] {
			return
		}
		visited[key] = true
		for _, each := range w.c.interfaces.conversions[key] {
			switch {
			case each.via:
				read(each.from)
			case !each.outside:
				add(each.from)
			case outsideNamed(each) && !slices.Contains(outside, each.from):
				outside = append(outside, each.from)
			}
		}
	}
	read(held.Key)
	for _, name := range w.c.implementers[held.Name] {
		if !w.c.holdsType(name) {
			continue
		}
		pkgName, typeName, _ := strings.Cut(name, ".")
		for _, pkg := range w.c.prog.Packages {
			if pkg.Name == pkgName {
				add(pkg.Path + "." + typeName)
			}
		}
	}
	dot := strings.LastIndex(id, ".")
	if dot < 0 {
		return module, outside
	}
	pkg := w.c.typesPackage(id[:dot])
	if pkg == nil {
		return module, outside
	}
	for _, each := range pkg.Scope().Names() {
		typeName, ok := pkg.Scope().Lookup(each).(*types.TypeName)
		if !ok || typeName.IsAlias() || types.IsInterface(typeName.Type()) || strings.HasSuffix(w.c.pass.Fset.Position(typeName.Pos()).Filename, "_test.go") {
			continue
		}
		if object, _, _ := types.LookupFieldOrMethod(types.NewPointer(typeName.Type()), true, pkg, id[dot+1:]); object != nil {
			if _, isMethod := object.(*types.Func); isMethod {
				add(pkg.Path() + "." + each)
			}
		}
	}
	return module, outside
}

// methodRef is the Ref of the method name a value of the type key ("<path>.<type>") runs: the one
// the type declares or takes from an embedded type, as go/types reads it where the pass's packages
// hold the type, and the type's own otherwise.
func (w *writesWalk) methodRef(key, name string) program.Ref {
	path, typeName := key[:strings.LastIndex(key, ".")], key[strings.LastIndex(key, ".")+1:]
	if pkg := w.c.typesPackage(path); pkg != nil {
		if declared, ok := pkg.Scope().Lookup(typeName).(*types.TypeName); ok {
			object, _, _ := types.LookupFieldOrMethod(types.NewPointer(declared.Type()), true, pkg, name)
			if fn, ok := object.(*types.Func); ok && fn.Pkg() != nil {
				return program.Ref{Path: fn.Pkg().Path(), Name: methodType(fn) + "." + fn.Name()}
			}
		}
	}
	return program.Ref{Path: path, Name: typeName + "." + name}
}

// nonSQLWrite reports whether a call of name, path.recv.method, is a write that is no SQL, which
// it judges at the call and does not enter: a method of docs.Service, the ledger's Queue and a
// graphstore writer.
func (w *writesWalk) nonSQLWrite(n *node, at place, name, path, recv, method string) bool {
	switch {
	case path == docsPath && recv == "Service":
		if _, read := w.table.DocsReads[name]; !read {
			w.report(n, at, "it calls "+name+", a method of docs.Service that Census.DocsReads does not name as a read, so the capability route may write through it: "+
				"read through a method the list names, with why it writes nothing, or move the call out of the judge's path")
		}
		return true
	case path == docsPath && recv == "Ledger" && method == "Queue":
		w.report(n, at, "it calls "+name+", which queues a document write for the ledger's write phase: the capability route writes nothing, so move the call out of the judge's path")
		return true
	case path == graphstorePath && recv == "" && slices.Contains(graphstoretest.WriteFunctions(), method):
		w.report(n, at, "it calls "+name+", a graphstore writer: the capability route writes nothing, so move the call out of the judge's path")
		return true
	}
	return false
}

// outboundRead reports whether name, a function of the module, is an outbound read
// Census.OutboundReads names, which the walk passes and does not enter.
func (w *writesWalk) outboundRead(name string) bool {
	_, read := w.table.OutboundReads[name]
	return read
}

// unkeptCalls judges, at where in n, each call outside the module that ref, a function of the
// module no summary keeps, runs, which n's call of it runs through it (program.Package.Unkept);
// name is ref as the census names it. Such a function sends no statement and calls nothing the
// summaries keep, so the walk has nothing else to read of it. listed is false where neither
// Package.Unkept nor Package.Idle lists ref.
func (w *writesWalk) unkeptCalls(n *node, where place, ref program.Ref, name string) (listed bool) {
	if w.unkept == nil {
		w.unkept, w.idle = map[program.Ref][]outsideCall{}, map[program.Ref]bool{}
		for _, pkg := range w.c.prog.Packages {
			for _, fn := range pkg.Unkept {
				key := program.Ref{Path: pkg.Path, Name: fn.Name}
				for _, call := range fn.Calls {
					w.unkept[key] = append(w.unkept[key], outsideIn(pkg, call))
				}
			}
			for _, fn := range pkg.Idle {
				w.idle[program.Ref{Path: pkg.Path, Name: fn}] = true
			}
		}
	}
	for _, call := range w.unkept[ref] {
		if _, _, statement := outsideStatement(call); statement {
			w.report(n, where, "it calls "+name+", which runs "+call.String()+", a statement the program summary keeps no text of, so the walk of the "+
				"capability route's writes cannot judge it: send it from a function of the module with a constant")
			continue
		}
		w.outside(n, where, call, name)
	}
	return len(w.unkept[ref]) > 0 || w.idle[ref]
}

// depsCall reads x as a call of a method or a func value of a field of package api's Deps: the
// field, and the form its site is keyed by, the method's or the field's name.
func (w *writesWalk) depsCall(x *ast.CallExpr) (*types.Var, string, bool) {
	info := w.c.pass.TypesInfo
	selector, ok := ast.Unparen(x.Fun).(*ast.SelectorExpr)
	if !ok {
		return nil, "", false
	}
	selection, ok := info.Selections[selector]
	if !ok {
		return nil, "", false
	}
	if field, ok := selection.Obj().(*types.Var); ok && selection.Kind() == types.FieldVal && w.depsField(field) {
		return field, field.Name(), true
	}
	if selection.Kind() != types.MethodVal {
		return nil, "", false
	}
	inner, ok := ast.Unparen(selector.X).(*ast.SelectorExpr)
	if !ok {
		return nil, "", false
	}
	held, ok := info.Selections[inner]
	if !ok || held.Kind() != types.FieldVal {
		return nil, "", false
	}
	field, ok := held.Obj().(*types.Var)
	if !ok || !w.depsField(field) {
		return nil, "", false
	}
	return field, selection.Obj().Name(), true
}

// depsField reports whether field is a field of package api's Deps.
func (w *writesWalk) depsField(field *types.Var) bool {
	name, ok := w.c.pass.Pkg.Scope().Lookup(depsType).(*types.TypeName)
	if !ok {
		return false
	}
	fields, ok := name.Type().Underlying().(*types.Struct)
	if !ok {
		return false
	}
	for index := range fields.NumFields() {
		if fields.Field(index) == field {
			return true
		}
	}
	return false
}

// depsRule judges a call of a Deps field at key: main wires each field in, so the program cannot
// tell what it runs, and only Census.Calls passes it, as a read or followed into implementations
// the program holds.
func (w *writesWalk) depsRule(n *node, x *ast.CallExpr, field *types.Var, key SiteKey) {
	at := place{at: x.Pos()}
	what := "Deps." + field.Name()
	if key.Form != field.Name() {
		what += "." + key.Form
	}
	entry, named := w.table.Calls[key]
	w.called[key] = named
	switch {
	case !named:
		w.report(n, at, "it calls "+what+", a field of Deps main wires in, which Census.Calls names neither a read nor followed into its implementations, "+
			"so the capability route may write through it: move the call out of the judge's path, or name it with why it writes nothing")
	case entry.Read:
	default:
		for _, name := range entry.Followed {
			implementations := slices.DeleteFunc(slices.Clone(w.c.named[name]), func(each *node) bool { return !each.api && each.fn == nil })
			if len(implementations) == 0 {
				w.report(n, at, "it calls "+what+", which Census.Calls follows into "+name+", a function outside package api's closure, so the walk cannot judge it: "+
					"name the call a read, with why it writes nothing, or move it out of the judge's path")
				continue
			}
			for _, implementation := range implementations {
				w.edge(implementation, writeSite{caller: n, at: at, expr: x})
			}
		}
	}
}

// statementCall reads x, a call of fn, as a statement: what it does, and the argument that holds
// its SQL (-1 for none). A statement method is one of a statement receiver, or a pgx function
// that begins a transaction, or the queue of a pgx batch, whose SQL its send sends.
func statementCall(fn *types.Func, x *ast.CallExpr) (statementKind, int, bool) {
	path := fn.Pkg().Path()
	recv := fn.Signature().Recv()
	if recv == nil {
		if strings.HasPrefix(path, pgxModule) && (fn.Name() == "BeginFunc" || fn.Name() == "BeginTxFunc") {
			return begins, -1, true
		}
		return 0, 0, false
	}
	if path == pgxModule && methodType(fn) == "Batch" && fn.Name() == "Queue" {
		return sendsSQL, 0, len(x.Args) > 0
	}
	if !slices.Contains(statementMethods, fn.Name()) || !statementReceiver(fn) {
		return 0, 0, false
	}
	params := fn.Signature().Params()
	if params.Len() == 0 || types.TypeString(params.At(0).Type(), nil) != "context.Context" {
		return 0, 0, false
	}
	switch fn.Name() {
	case "Exec", "Query", "QueryRow":
		if params.Len() < 2 || !isStringType(params.At(1).Type()) || len(x.Args) < 2 {
			return 0, 0, false
		}
		return sendsSQL, 1, true
	case "Begin", "BeginCurrent", "BeginTx", "BeginFunc":
		return begins, -1, true
	case "Commit":
		return commits, -1, true
	case "Rollback":
		return rollsBack, -1, true
	case "CopyFrom":
		return copies, -1, true
	case "SendBatch":
		return sendsBatch, -1, true
	}
	return 0, 0, false
}

// statementReceiver reports whether fn, a method, is a statement receiver's: one of a type
// outside the module, of an interface, or of program.DatabaseReceivers.
func statementReceiver(fn *types.Func) bool {
	recv := fn.Signature().Recv().Type()
	return !report.InModule(fn.Pkg().Path()) || types.IsInterface(recv) || slices.Contains(program.DatabaseReceivers, namedKey(recv))
}

func isStringType(t types.Type) bool {
	basic, ok := t.Underlying().(*types.Basic)
	return ok && basic.Info()&types.IsString != 0
}

// syntaxStatement reads x, a statement an api function n sends, at key.
func (w *writesWalk) syntaxStatement(n *node, x *ast.CallExpr, fn *types.Func, kind statementKind, sql int, key SiteKey) {
	statement := writeStatement{fn: n, at: place{at: x.Pos()}, key: key, kind: kind, recv: onOther, sql: -1}
	if selector, ok := ast.Unparen(x.Fun).(*ast.SelectorExpr); ok && fn.Signature().Recv() != nil {
		receiver := w.argOf(n, selector.X)
		switch {
		case receiver.tx:
			statement.recv = onTx
		case receiver.param >= 0:
			statement.recv = receiver.param
		}
	}
	statement.admitted = kind == begins && x == w.begin
	if sql >= 0 {
		text := w.argOf(n, x.Args[sql])
		statement.sql = text.param
		statement.text, statement.known, statement.texts = text.text, text.known, text.texts
	}
	w.statements = append(w.statements, statement)
}

// readSummary reads a function of another package from its summary: each call it keeps, each
// statement it sends, each call outside the module it runs (program.Function.Outside), each
// graphstore writer it calls, and each literal its body holds.
func (w *writesWalk) readSummary(n *node) {
	fn := n.fn
	type held struct {
		at     program.Pos
		method string
		write  writeStatement
	}
	var statements []held
	statementAt := map[program.Pos]bool{}
	add := func(at program.Pos, method string, statement writeStatement) {
		statementAt[at] = true
		statements = append(statements, held{at: at, method: method, write: statement})
	}
	for _, pool := range fn.Function.Pools {
		if !slices.Contains(program.DatabaseReceivers, pool.Receiver) || !report.InModule(pool.Receiver[:strings.LastIndex(pool.Receiver, ".")]) {
			continue
		}
		statement := writeStatement{fn: n, at: placeOf(n, pool.At), recv: onOther, sql: -1}
		switch pool.Method {
		case "Exec", "Query", "QueryRow":
			if pool.SQL == nil {
				continue
			}
			statement.sql, statement.text, statement.known, statement.texts = pool.SQL.Param, pool.SQL.Text, pool.SQL.Known, w.constants(pool.SQL.Texts, pool.SQL.TextVars)
		case "Begin", "BeginCurrent", "BeginTx", "BeginFunc":
			statement.kind = begins
		case "CopyFrom":
			statement.kind = copies
		default:
			continue
		}
		add(pool.At, pool.Method, statement)
	}
	for _, sent := range fn.Function.Interfaces {
		method := fn.Package.Strings[sent.Method]
		statement := writeStatement{fn: n, at: placeOf(n, sent.At), recv: onOther, sql: sent.SQL.Param, text: sent.SQL.Text, known: sent.SQL.Known,
			texts: w.constants(sent.SQL.Texts, sent.SQL.TextVars)}
		if sent.Receiver >= 0 {
			statement.recv = sent.Receiver
		}
		add(sent.At, method[strings.LastIndex(method, ".")+1:], statement)
	}
	values := map[program.Pos]bool{}
	for _, call := range fn.Function.Outside {
		at := placeOf(n, call.At)
		outside := outsideIn(fn.Package, call)
		if call.Kind == program.OutsideValue {
			values[call.At] = true
		}
		via := ""
		if call.Via > 0 {
			ref := fn.Package.Refs[call.Via-1]
			via = ref.Path + "." + ref.Name
		}
		switch kind, sql, ok := outsideStatement(outside); {
		case !ok:
			w.outside(n, at, outside, via)
		case statementAt[call.At]:
		case kind == sendsSQL && (call.SQL == nil || via != ""):
			w.report(n, at, "it calls "+outside.String()+", which sends a statement whose SQL the program summary keeps no text of, so the walk of the "+
				"capability route's writes cannot judge it: send it from a function of the module with a constant")
		default:
			statement := writeStatement{fn: n, at: at, kind: kind, recv: onOther, sql: sql}
			if kind == sendsSQL {
				statement.sql, statement.text, statement.known, statement.texts = call.SQL.Param, call.SQL.Text, call.SQL.Known, w.constants(call.SQL.Texts, call.SQL.TextVars)
				if call.Receiver >= 0 {
					statement.recv = call.Receiver
				}
			}
			add(call.At, outside.name, statement)
		}
	}
	for _, site := range fn.Calls {
		at := placeOf(n, site.Call.At)
		call := writeSite{caller: n, at: at, site: site}
		for _, handed := range site.Handed {
			w.edge(w.c.nodes[handed], writeSite{caller: n, at: at, site: site, passed: true})
		}
		for _, passed := range site.Passed {
			w.edge(w.c.nodes[passed], writeSite{caller: n, at: at, site: site, passed: true})
		}
		method := site.Callee.Name[strings.LastIndex(site.Callee.Name, ".")+1:]
		recv := ""
		if before, _, isMethod := strings.Cut(site.Callee.Name, "."); isMethod {
			recv = before
		}
		module := report.InModule(site.Callee.Path)
		switch {
		case slices.Contains(statementMethods, method) && (!module || slices.Contains(program.DatabaseReceivers, site.Callee.Path+"."+recv)):
		case slices.Contains(statementMethods, method) && site.Call.Names.Interface > 0:
			if kind, ok := transactionMethods[method]; ok {
				add(site.Call.At, method, writeStatement{fn: n, at: at, kind: kind, recv: onOther, sql: -1})
			} else if !statementAt[site.Call.At] && method != "SendBatch" {
				w.report(n, at, "it calls "+site.Name+", which sends a statement whose SQL the program summary keeps no text of, so the walk of the capability "+
					"route's writes cannot judge it: send it through an interface with no Commit, or on a pool")
			}
		case site.Call.Names.Interface > 0 && !module:
			w.implementations(site, call)
		case site.Call.Names.Interface > 0:
			w.moduleInterface(n, at, site, call, site.Name)
		case site.Call.Names.Func != 0:
			if !w.nonSQLWrite(n, at, site.Name, site.Callee.Path, recv, method) && !w.outboundRead(site.Name) {
				w.implementations(site, call)
			}
		case values[site.Call.At], builtinCall(site):
		default:
			w.throughCall(n, at, call, site.Call.Arity)
		}
	}
	slices.SortFunc(statements, func(x, y held) int {
		if x.at.Line != y.at.Line {
			return x.at.Line - y.at.Line
		}
		return x.at.Column - y.at.Column
	})
	forms := map[string]int{}
	for _, each := range statements {
		forms[each.method]++
		each.write.key = SiteKey{Function: n.name, Form: each.method, Ordinal: forms[each.method]}
		w.statements = append(w.statements, each.write)
	}
	for _, write := range fn.Function.StoreWrites {
		w.report(n, placeOf(n, write.At), "it calls graphstore's "+write.Name+", a graphstore writer: the capability route writes nothing, so move the call out of the judge's path")
	}
	for _, literal := range w.c.held[fn] {
		w.edge(w.c.nodes[literal], writeSite{caller: n, at: placeOf(n, literal.Function.At), passed: true})
	}
}

// builtinCall reports whether site, a call a summary keeps that names no function, calls a builtin
// of the language: the summary keeps one that is handed a func value, such as append(steps, step),
// whose builtin runs no code of the module.
func builtinCall(site *program.CallSite) bool {
	_, builtin := types.Universe.Lookup(site.Call.Expr).(*types.Builtin)
	return builtin
}

// outsideIn is call, a call outside the module pkg's summary keeps, as the walk names it.
func outsideIn(pkg *program.Package, call program.OutsideCall) outsideCall {
	ref := pkg.Refs[call.Callee]
	held := outsideCall{path: ref.Path, name: ref.Name}
	switch call.Kind {
	case program.OutsideValue:
		held.recv, held.name, held.value = ref.Name, "", true
	case program.OutsideMethod, program.OutsidePointerMethod, program.OutsideInterface:
		held.recv, held.name, _ = strings.Cut(ref.Name, ".")
		held.pointer = call.Kind == program.OutsidePointerMethod
		held.iface = call.Kind == program.OutsideInterface
	}
	if call.Within > 0 {
		within := pkg.Refs[call.Within-1]
		held.within = within.Path + "." + within.Name[:strings.LastIndex(within.Name, ".")]
	}
	if call.Arg > 0 {
		held.arg = pkg.Strings[call.Arg-1]
	}
	return held
}

// outsideStatement reads call, a call outside the module, as a statement, as statementCall reads
// one from the syntax: what it does and the argument that holds its SQL. A QueuedQuery's Exec,
// Query and QueryRow send nothing: each registers the function that reads the result of the
// statement Batch.Queue queued, which the walk follows as a function handed to the call.
func outsideStatement(call outsideCall) (statementKind, int, bool) {
	switch {
	case !strings.HasPrefix(call.path, pgxModule) && !call.iface && call.recv == "":
		return 0, 0, false
	case call.recv == "" && (call.name == "BeginFunc" || call.name == "BeginTxFunc"):
		return begins, -1, strings.HasPrefix(call.path, pgxModule)
	case call.path == pgxModule && call.recv == "Batch" && call.name == "Queue":
		return sendsSQL, 0, true
	case call.path == pgxModule && call.recv == "QueuedQuery":
		return 0, 0, false
	case call.recv == "" || !slices.Contains(statementMethods, call.name):
		return 0, 0, false
	}
	switch call.name {
	case "Exec", "Query", "QueryRow":
		return sendsSQL, 1, true
	case "CopyFrom":
		return copies, -1, true
	case "SendBatch":
		return 0, 0, false
	}
	kind := transactionMethods[call.name]
	return kind, -1, true
}

// outsideCall is a call outside the module: of a function of path (name), of a method of its type
// recv (pointer marks a pointer receiver's, iface an interface's), or through a value of its func
// type recv (value); arg is its first argument where that is a constant, as go/constant writes it,
// and within, for a method of an interface, the named interface of the call's operand,
// "<path>.<name>", where that embeds recv (program.OutsideCall's Within).
type outsideCall struct {
	path, recv, name, arg, within string
	pointer, iface, value         bool
}

func outsideOf(fn *types.Func) outsideCall {
	call := outsideCall{path: fn.Pkg().Path(), name: fn.Name()}
	if recv := fn.Signature().Recv(); recv != nil {
		t := recv.Type()
		if pointer, ok := t.(*types.Pointer); ok {
			call.pointer, t = true, pointer.Elem()
		}
		call.iface = types.IsInterface(t)
		if named := namedOf(t); named != nil {
			call.recv = named.Obj().Name()
		}
	}
	return call
}

func (o outsideCall) String() string {
	name := o.path
	if o.recv != "" {
		name += "." + o.recv
	}
	if o.name != "" {
		name += "." + o.name
	}
	return name
}

// keys are the entries of Census.ResultOnly that name o: its package, its function, its type
// where o is a value method's, an interface method's or a call through a value, its method, its
// function with its constant first argument ("runtime.GOMAXPROCS(0)"), and the interface of the
// operand and its method there.
func (o outsideCall) keys() []string {
	keys := []string{o.path, o.String()}
	if o.recv != "" && !o.pointer {
		keys = append(keys, o.path+"."+o.recv)
	}
	if o.arg != "" {
		keys = append(keys, o.String()+"("+o.arg+")")
	}
	if o.within != "" {
		keys = append(keys, o.within, o.within+"."+o.name)
	}
	return keys
}

// outside judges a call outside the module, at where in n, run through via where a function of the
// module the program does not keep runs it: a read of pgx's that pgxReads names passes, a route
// reads its request and writes its answer, and any other passes only where Census.ResultOnly
// names it, a call of the standard library alone, by itself or in the function that makes it
// ("<function> <call>"), a function literal's call counting as its declaring function's, the walk
// then entering each method of the module the call runs (runMethods), Census.ThirdParty names it
// by its exact name, the walk then entering each implementation of the module its entry follows,
// or Census.OutboundReads does.
func (w *writesWalk) outside(n *node, where place, call outsideCall, via string) {
	scope := n.function()
	if via != "" {
		scope = via
	}
	named := func(key string) bool {
		_, plain := w.table.ResultOnly[key]
		_, scoped := w.table.ResultOnly[scope+" "+key]
		return plain || scoped
	}
	switch {
	case strings.HasPrefix(call.path, pgxModule) && slices.ContainsFunc(call.keys(), func(key string) bool { return slices.Contains(pgxReads, key) }):
		return
	case call.path == "net/http" && slices.Contains(answerTypes, call.recv):
		return
	case standardLibrary(call.path) && slices.ContainsFunc(call.keys(), named):
		w.runMethods(n, where, call)
		return
	}
	if entry, read := w.table.ThirdParty[call.String()]; read {
		for _, name := range entry.Followed {
			implementations := slices.DeleteFunc(slices.Clone(w.c.named[name]), func(each *node) bool { return !each.api && each.fn == nil })
			for _, implementation := range implementations {
				w.edge(implementation, writeSite{caller: n, at: where, passed: true})
			}
			if len(implementations) > 0 {
				continue
			}
			if refs := w.c.listedRefs(name); len(refs) > 0 {
				for _, ref := range refs {
					w.unkeptCalls(n, where, ref, name)
				}
				continue
			}
			w.report(n, where, "it calls "+call.String()+", which Census.ThirdParty follows into "+name+", a function outside package api's closure, so the walk "+
				"cannot judge what the call runs: name the implementation main hands it, or move the call out of the judge's path")
		}
		for _, name := range entry.FollowedInterfaces {
			for _, method := range w.moduleImplementations(name) {
				w.enterDeclared(n, where, method)
			}
		}
		return
	}
	if _, read := w.table.OutboundReads[call.String()]; read {
		return
	}
	through := ""
	if via != "" {
		through = " through " + via
	}
	if w.pinsCalls {
		w.items[heldName(n)+" calls "+call.String()+through]++
		return
	}
	w.report(n, where, "it calls "+call.String()+through+", outside the module, which Census.ResultOnly does not name as computing only its result nor "+
		"Census.ThirdParty or Census.OutboundReads as a read, so the capability route may write through it: move the call out of the judge's path, or name it with why it writes nothing")
}

// enterDeclared walks fn, a function of the module that n's call at where runs: its body where
// package api's syntax or a summary holds it, and otherwise what it runs outside the module, where
// its package's summary lists it as not kept (program.Package.Unkept, program.Package.Idle).
func (w *writesWalk) enterDeclared(n *node, where place, fn *types.Func) {
	callee := w.c.nodeOf(fn)
	if callee.api || callee.fn != nil {
		w.edge(callee, writeSite{caller: n, at: where, passed: true})
		return
	}
	name := funcName(fn)
	ref := program.Ref{Path: fn.Pkg().Path(), Name: name[strings.Index(name, ".")+1:]}
	if !w.c.listed(ref) {
		w.report(n, where, "it runs "+name+", which no summary keeps or lists as not kept, so the walk cannot judge what it runs: "+
			"move the call out of the judge's path")
		return
	}
	w.unkeptCalls(n, where, ref, name)
}

// runMethods enters, at the first call the walk passes of each key of call that methodsRun names,
// each method of the program's non-test code that methodsRun names for the key, declared or
// reached through an embedded type: the call runs those methods of the values it is handed, which
// the census cannot tell, so the walk enters every one, a method runInterfaces names as
// runTypedMethods does, and none Census.ValueMethods names. A method no summary keeps is judged by
// what its package's summary lists it as running (unkeptCalls). Beneath an entry of
// Census.ValueMethods (pinsCalls) the walk enters none, and makes an item of the call: the walk of
// the capability route enters them where a call of its own runs them, and the item shows a call
// beneath the entry that runs others.
func (w *writesWalk) runMethods(n *node, where place, call outsideCall) {
	for _, key := range call.keys() {
		names := methodsRun[key]
		if len(names) == 0 || w.ran[key] {
			continue
		}
		w.ran[key] = true
		if w.pinsCalls {
			w.items[heldName(n)+" runs the methods "+key+" runs"]++
			continue
		}
		w.runNamed(n, where, names)
	}
}

// runNamed enters, at a call of n's at where, each method of the program's non-test code of a name
// of names (runMethods).
func (w *writesWalk) runNamed(n *node, where place, names []string) {
	site := writeSite{caller: n, at: where, passed: true, byValue: true}
	for _, each := range w.c.all {
		if name := w.methodName(each); name != "" && runInterfaces[name] == "" && slices.Contains(names, name) {
			w.edge(each, site)
		}
	}
	for _, name := range names {
		if spec := runInterfaces[name]; spec != "" {
			w.runTypedMethods(site, spec, name)
		}
	}
	for _, pkg := range w.c.prog.Packages {
		if pkg.Path == apiPath || !w.c.productionPath(pkg.Path) {
			continue
		}
		for _, fn := range pkg.Unkept {
			recv, method, isMethod := strings.Cut(fn.Name, ".")
			if !isMethod || !slices.Contains(names, method) || runInterfaces[method] != "" && !w.typedSigned(pkg.Path, recv, runInterfaces[method], method) {
				continue
			}
			w.unkeptCalls(n, where, program.Ref{Path: pkg.Path, Name: fn.Name}, pkg.Name+"."+fn.Name)
		}
	}
}

// methodName is the name of n where n is a declared method of the program's non-test code, "" for
// any other function.
func (w *writesWalk) methodName(n *node) string {
	switch {
	case n.api && n.object != nil && n.object.Signature().Recv() != nil:
		return n.object.Name()
	case !n.api && n.fn != nil && n.fn.Function.Receiver != "" && n.fn.Package.Path != apiPath && w.c.productionPath(n.fn.Package.Path):
		return n.fn.Function.Name[strings.LastIndex(n.fn.Function.Name, ".")+1:]
	}
	return ""
}

// runTypedMethods enters, at site, the method name of each type of the program's non-test code
// that implements spec's interface (runInterfaces), as a call of the interface's method resolves
// it (program.Program.TypeImplementers), once the gate admits a type whose method it is: a value
// reaches such an interface only by a conversion, as the walk reads a call of the interface's
// method.
func (w *writesWalk) runTypedMethods(site writeSite, spec, name string) {
	iface := w.runInterface(spec, name)
	if iface == nil {
		return
	}
	implementers := w.c.prog.TypeImplementers(iface, name)
	for _, fn := range slices.SortedFunc(maps.Keys(implementers), func(x, y *program.Func) int { return strings.Compare(x.Name, y.Name) }) {
		callee := w.c.nodes[fn]
		if callee == nil || !callee.api && fn.Package.Path == apiPath || !w.c.inProduction(callee) {
			continue
		}
		keys := slices.DeleteFunc(slices.Clone(implementers[fn]), func(key string) bool { return !w.c.productionPath(key[:strings.LastIndex(key, ".")]) })
		if !w.gate.admits(keys) {
			w.gate.hold(keys, heldCall{callee: callee, site: site, judging: w.judging})
			continue
		}
		w.edge(callee, site)
	}
}

// runInterface is the interface spec names (runInterfaces) for its method name, as the pass's
// packages hold the types it is made of: each package whose calls run such a method names them in
// its own API, so the pass imports them where such a call is made; nil where they hold none.
func (w *writesWalk) runInterface(spec, name string) types.Type {
	slash := strings.LastIndex(spec, "/") + 1
	last, rest, _ := strings.Cut(spec[slash:], ".")
	pkg := w.c.typesPackage(spec[:slash] + last)
	if pkg == nil {
		return nil
	}
	typeName, method, single := strings.Cut(rest, ".")
	declared, ok := pkg.Scope().Lookup(typeName).(*types.TypeName)
	if !ok {
		return nil
	}
	if !single {
		return declared.Type()
	}
	object, _, _ := types.LookupFieldOrMethod(types.NewPointer(declared.Type()), true, pkg, method)
	fn, ok := object.(*types.Func)
	if !ok {
		return nil
	}
	sig := fn.Signature()
	alone := types.NewFunc(token.NoPos, nil, name, types.NewSignatureType(nil, nil, nil, sig.Params(), sig.Results(), sig.Variadic()))
	return types.NewInterfaceType([]*types.Func{alone}, nil).Complete()
}

// typedSigned reports whether the method name of the module's type recv of package path, one no
// summary keeps, has the signature of the method of spec's interface (runInterfaces), or the
// pass's packages hold no such type or interface, whose signature the census cannot tell then.
func (w *writesWalk) typedSigned(path, recv, spec, name string) bool {
	iface, object := w.runInterface(spec, name), w.declaredMethod(path, recv, name)
	if iface == nil || object == nil {
		return true
	}
	want, _, _ := types.LookupFieldOrMethod(iface, false, nil, name)
	method, ok := want.(*types.Func)
	return !ok || types.Identical(object.Signature(), method.Signature())
}

// declaredMethod is the method name of the type recv of package path as the pass's packages hold
// it, recv as a summary writes a receiver ("*server", "Service"); nil where they hold none.
func (w *writesWalk) declaredMethod(path, recv, name string) *types.Func {
	pkg := w.c.typesPackage(path)
	if pkg == nil {
		return nil
	}
	recv, _, _ = strings.Cut(strings.TrimPrefix(recv, "*"), "[")
	declared, ok := pkg.Scope().Lookup(recv).(*types.TypeName)
	if !ok {
		return nil
	}
	object, _, _ := types.LookupFieldOrMethod(types.NewPointer(declared.Type()), true, pkg, name)
	fn, _ := object.(*types.Func)
	return fn
}

// listedRefs is each function, or method, name names ("<package>.<function>",
// "<package>.<type>.<method>") that the summary of a package of that name lists as not kept. A
// summary, unlike the pass's export data, holds the methods of an unexported type.
func (c *checker) listedRefs(name string) []program.Ref {
	pkgName, member, ok := strings.Cut(name, ".")
	if !ok {
		return nil
	}
	var refs []program.Ref
	for _, pkg := range c.prog.Packages {
		if ref := (program.Ref{Path: pkg.Path, Name: member}); pkg.Name == pkgName && c.listed(ref) {
			refs = append(refs, ref)
		}
	}
	return refs
}

// listed reports whether the summary of ref's package lists ref as not kept: in Unkept, with
// what it runs outside the module, or in Idle, running nothing.
func (c *checker) listed(ref program.Ref) bool {
	for _, pkg := range c.prog.Packages {
		if pkg.Path != ref.Path {
			continue
		}
		return slices.Contains(pkg.Idle, ref.Name) || slices.ContainsFunc(pkg.Unkept, func(fn program.UnkeptFunc) bool { return fn.Name == ref.Name })
	}
	return false
}

// moduleImplementations is each method, of each named type of a module package the pass imports,
// that the type uses to implement name ("<path>.<interface>"), an interface of another module: the
// methods it declares or takes from an embedded type of the module, never one an embedded
// interface or a type of another module answers, whose implementing value is a type of its own.
func (w *writesWalk) moduleImplementations(name string) []*types.Func {
	path, interfaceName := name[:strings.LastIndex(name, ".")], name[strings.LastIndex(name, ".")+1:]
	packages := map[string]*types.Package{}
	var gather func(pkg *types.Package)
	gather = func(pkg *types.Package) {
		if packages[pkg.Path()] != nil {
			return
		}
		packages[pkg.Path()] = pkg
		for _, imported := range pkg.Imports() {
			gather(imported)
		}
	}
	gather(w.c.pass.Pkg)
	var iface *types.Interface
	if pkg := packages[path]; pkg != nil {
		if declared, ok := pkg.Scope().Lookup(interfaceName).(*types.TypeName); ok {
			iface, _ = declared.Type().Underlying().(*types.Interface)
		}
	}
	if iface == nil {
		return nil
	}
	var methods []*types.Func
	for _, pkgPath := range slices.Sorted(maps.Keys(packages)) {
		pkg := packages[pkgPath]
		if !report.InModule(pkgPath) {
			continue
		}
		for _, typeName := range pkg.Scope().Names() {
			declared, ok := pkg.Scope().Lookup(typeName).(*types.TypeName)
			if !ok || types.IsInterface(declared.Type()) {
				continue
			}
			implementing := declared.Type()
			if !types.Implements(implementing, iface) {
				implementing = types.NewPointer(implementing)
				if !types.Implements(implementing, iface) {
					continue
				}
			}
			for method := range iface.Methods() {
				found, _, _ := types.LookupFieldOrMethod(implementing, true, pkg, method.Name())
				fn, ok := found.(*types.Func)
				if !ok || fn.Pkg() == nil || !report.InModule(fn.Pkg().Path()) || types.IsInterface(fn.Signature().Recv().Type()) {
					continue
				}
				methods = append(methods, fn)
			}
		}
	}
	return methods
}

// standardLibrary reports whether path, a package's path or a name under it, is the standard
// library's: a path of another module begins with a host, an element with a dot before a slash.
func standardLibrary(path string) bool {
	first, _, nested := strings.Cut(path, "/")
	return !nested || !strings.Contains(first, ".")
}

// judgeStatements judges each statement the walk reached, on each path that places it.
func (w *writesWalk) judgeStatements() {
	for _, statement := range w.statements {
		for _, reading := range w.readings(statement) {
			w.judgeStatement(statement, reading)
		}
	}
}

// reading is one path's reading of a statement: the function and the place its SQL is named at,
// whether it is sent on the route's transaction, and its SQL, or each constant it may hold.
type reading struct {
	fn    *node
	at    place
	onTx  bool
	text  string
	known bool
	texts []string
}

// readings is each reading of statement: its receiver and its SQL, where they are parameters of
// its function, followed up each reached call of the function, a parameter of the caller further
// up; a parameter no reached call places is sent off the transaction, and SQL no call places is
// unread.
func (w *writesWalk) readings(statement writeStatement) []reading {
	// texts is the constants the SQL may hold, one to a line, so the state stays comparable: a
	// collapsed text holds no line end.
	type state struct {
		fn, named *node
		recv, sql int
		text      string
		known     bool
		texts     string
		at        place
	}
	var out []reading
	end := func(s state) {
		var texts []string
		if s.texts != "" {
			texts = strings.Split(s.texts, "\n")
		}
		out = append(out, reading{fn: s.named, at: s.at, onTx: s.recv == onTx, text: s.text, known: s.known && s.sql < 0, texts: texts})
	}
	seen := map[state]bool{}
	queue := []state{{fn: statement.fn, named: statement.fn, recv: statement.recv, sql: statement.sql, text: statement.text, known: statement.known,
		texts: strings.Join(statement.texts, "\n"), at: statement.at}}
	for len(queue) > 0 {
		s := queue[0]
		queue = queue[1:]
		if seen[s] {
			continue
		}
		seen[s] = true
		if s.recv < 0 && s.sql < 0 {
			end(s)
			continue
		}
		sites := w.sites[s.fn]
		if len(sites) == 0 {
			if s.recv >= 0 {
				s.recv = onOther
			}
			end(s)
			continue
		}
		for _, site := range sites {
			next := s
			next.fn = site.caller
			if site.passed {
				if next.recv >= 0 {
					next.recv = onOther
				}
				end(next)
				continue
			}
			if s.recv >= 0 {
				switch arg, ok := w.arg(site, s.recv); {
				case !ok:
					next.recv = onOther
				case arg.tx:
					next.recv = onTx
				case arg.param >= 0:
					next.recv = arg.param
				default:
					next.recv = onOther
				}
			}
			if s.sql >= 0 {
				arg, ok := w.arg(site, s.sql)
				next.named, next.at = site.caller, site.at
				switch {
				case !ok:
					next.sql, next.text, next.known, next.texts = -1, "", false, ""
				case arg.param >= 0:
					next.sql = arg.param
				default:
					next.sql, next.text, next.known, next.texts = -1, arg.text, arg.known, strings.Join(arg.texts, "\n")
				}
			}
			queue = append(queue, next)
		}
	}
	return out
}

// judgeStatement judges one reading of statement.
func (w *writesWalk) judgeStatement(statement writeStatement, at reading) {
	switch statement.kind {
	case sendsBatch:
		return
	case begins:
		if !statement.admitted && !w.admits(statement, at, "", nil) {
			w.report(at.fn, at.at, "it begins a transaction beside the capability route's own read-only one, whose commit can write: read on the check's transaction")
		}
		return
	case commits:
		if !w.admits(statement, at, "", nil) {
			w.report(at.fn, at.at, "it commits a transaction, which on the check's transaction would end its read-only mode and anywhere else writes: the capability route ends its transaction with a rollback alone")
		}
		return
	case rollsBack:
		if !at.onTx && !w.admits(statement, at, "", nil) {
			w.report(at.fn, at.at, "it rolls back a transaction other than the check's read-only one, which the capability route alone begins: read on the check's transaction")
		}
		return
	case copies:
		if w.drops {
			w.items[heldName(at.fn)+" writes copy"]++
			return
		}
		if !at.onTx {
			w.report(at.fn, at.at, "it copies rows into a table off the check's read-only transaction: the capability route writes nothing, so move the copy out of the judge's path")
		}
		return
	}
	switch {
	case at.known:
		w.judgeText(statement, at, uncommented(at.text))
	case len(at.texts) > 0:
		for _, text := range at.texts {
			w.judgeText(statement, at, uncommented(text))
		}
	case w.drops:
		w.items[heldName(at.fn)+" writes unread"]++
	default:
		w.unread(statement, at)
	}
}

// judgeText judges text, one SQL a reading of statement sends.
func (w *writesWalk) judgeText(statement writeStatement, at reading, text string) {
	if w.drops {
		switch {
		case !keyedwrite.Writes(text):
		case runtimeTable(at.fn, text):
			w.items[heldName(at.fn)+" writes unread"]++
		default:
			for _, table := range writtenTables(text) {
				w.items[heldName(at.fn)+" writes "+table]++
			}
		}
		return
	}
	read := w.readSQL(text)
	switch {
	case transactionControl.MatchString(text):
		if !w.admits(statement, at, "", nil) {
			w.report(at.fn, at.at, "it sends "+strconv.Quote(text)+", which begins or ends a transaction: a commit would end the check's read-only mode, and the capability route "+
				"begins and ends its own transaction alone")
		}
	case writeLock.MatchString(text) || slices.ContainsFunc(read.calls, lockingFunction):
		if !w.admits(statement, at, "", nil) {
			w.report(at.fn, at.at, "it sends "+strconv.Quote(text)+", which takes a lock, notifies, moves a sequence or sets the session, as a read-only transaction "+
				"still lets it: a judge takes no lock and changes nothing another transaction sees")
		}
	case read.unread != "":
		if !w.admits(statement, at, "", nil) {
			w.report(at.fn, at.at, "it sends "+strconv.Quote(text)+", "+read.unread+", so the census cannot tell the functions it calls, which can take a lock or write "+
				"on any transaction: send SQL the scanner reads, with block comments alone")
		}
	case at.onTx:
	case keyedwrite.Writes(text) || slices.ContainsFunc(read.calls, writingFunctionName):
		table, columns := writeColumns(text)
		if runtimeTable(at.fn, text) || !w.admits(statement, at, table, columns) {
			w.report(at.fn, at.at, "it sends "+strconv.Quote(text)+", a write off the check's read-only transaction: the capability route writes nothing, so read on the check's "+
				"transaction, or move the write out of the judge's path; only the caller resolution's writes Census.Resolution names pass, reached from the handler alone")
		}
	case isRead(text):
	default:
		w.report(at.fn, at.at, "it sends "+strconv.Quote(text)+", which is neither a read nor a write the census reads: the capability route reads alone")
	}
}

// sqlRead is what Postgres's scanner reads of a statement's text: the name of each function the
// text calls (calledName), and why the census cannot read those, "" where it can.
type sqlRead struct {
	calls  []string
	unread string
}

// readSQL reads text, a statement's collapsed text, with Postgres's scanner, once for each text.
// The scanner reads it token by token, where the parser reads whole statements: the text is the
// fold's (sqltext.Result.Text), which stands each part built at run time by the string literals
// within it, so the parser cannot read many a statement whose every token the scanner reads. The
// census cannot read the functions of a text the scanner does not read, nor of one that holds a
// line comment: the collapsed text no longer holds the line end that ends it, so the comment runs
// on over what follows it.
func (w *writesWalk) readSQL(text string) sqlRead {
	if read, ok := w.scanned[text]; ok {
		return read
	}
	read := scanSQL(text)
	w.scanned[text] = read
	return read
}

func scanSQL(text string) (read sqlRead) {
	const unscanned = "which Postgres's scanner does not read"
	if !utf8.ValidString(text) {
		return sqlRead{unread: unscanned}
	}
	defer func() {
		if recover() != nil {
			read = sqlRead{unread: unscanned}
		}
	}()
	scanned, err := pgquery.Scan(text)
	if err != nil {
		return sqlRead{unread: unscanned}
	}
	tokens := scanned.GetTokens()
	for index, token := range tokens {
		switch token.GetToken() {
		case pg_query.Token_SQL_COMMENT:
			return sqlRead{unread: "which holds a line comment whose end its collapsed text no longer holds"}
		case pg_query.Token_ASCII_40:
			if name := calledName(text, tokens[:index]); name != "" {
				read.calls = append(read.calls, name)
			}
		}
	}
	return read
}

// calledName is the name of the function a parenthesis after tokens, tokens of text, calls, as
// Postgres reads a call: the identifier, quoted or not, or the keyword before it, with only block
// comments between, any schema's name coming before that one; "" where no name stands there.
func calledName(text string, tokens []*pg_query.ScanToken) string {
	last := len(tokens) - 1
	for last >= 0 && tokens[last].GetToken() == pg_query.Token_C_COMMENT {
		last--
	}
	if last < 0 {
		return ""
	}
	name := tokens[last]
	if name.GetToken() != pg_query.Token_IDENT && name.GetKeywordKind() == pg_query.KeywordKind_NO_KEYWORD {
		return ""
	}
	word := text[name.GetStart():name.GetEnd()]
	if unquoted, quoted := strings.CutPrefix(word, `"`); quoted {
		return strings.ReplaceAll(strings.TrimSuffix(unquoted, `"`), `""`, `"`)
	}
	return word
}

// lockingFunction reports whether name is a function a read-only transaction still runs that
// takes a lock, notifies, moves a sequence or sets the session, as writeLock matches its call.
func lockingFunction(name string) bool {
	return strings.HasPrefix(name, "pg_advisory") || strings.HasPrefix(name, "pg_try_advisory") || slices.Contains([]string{"pg_notify", "nextval", "setval", "set_config"}, name)
}

// writingFunctionName reports whether name is a function of keyedwrite.WritingSQLFunctions.
func writingFunctionName(name string) bool {
	return slices.Contains(keyedwrite.WritingSQLFunctions, name)
}

// runtimeTable reports whether text, a statement fn's code sends, writes a table that code builds
// at run time (program.Function.RuntimeWrites): the fold reads a part that has no text as nothing,
// so the word after such a table (an update's alias, a delete's where) would read as the table.
// A write is matched by its verb and the text after its table up to the first part built at run
// time.
func runtimeTable(fn *node, text string) bool {
	if fn == nil || fn.fn == nil {
		return false
	}
	for _, write := range fn.fn.Function.RuntimeWrites {
		rest, _, _ := strings.Cut(write.Rest, "{")
		if strings.Contains(text, sqltext.Collapse(write.Verb+" "+rest)) {
			return true
		}
	}
	return false
}

// unread judges a reading of statement whose SQL the census cannot read: only an entry of
// Census.BuiltReads passes it, while the code that builds its text hashes as the entry pins it, no
// leaf of that text is one no hash holds but those the entry names, no string literal of that
// code reads as a write, a lock or a transaction's begin or end, and no non-test file calls a
// function the entry holds uncalled.
func (w *writesWalk) unread(statement writeStatement, at reading) {
	const unread = "it sends a statement whose SQL the census cannot read, so it cannot tell it from a write"
	entry, named := w.table.BuiltReads[statement.key]
	built := w.builder(statement, entry.Functions)
	if !named {
		advice := ": name the statement with a constant"
		if built.read && len(built.others) == 0 && len(built.writes) == 0 {
			advice += ", or name it in Census.BuiltReads with why each text it builds only reads, pinning the code that builds it, which hashes to " + built.hash
		}
		w.report(at.fn, at.at, unread+advice)
		return
	}
	w.builtMet[statement.key] = true
	others := slices.DeleteFunc(slices.Clone(built.others), func(other string) bool { return slices.Contains(entry.Leaves, other) })
	stale := slices.DeleteFunc(slices.Clone(entry.Leaves), func(leaf string) bool { return slices.Contains(built.others, leaf) })
	called := slices.DeleteFunc(slices.Clone(entry.Uncalled), func(name string) bool { return !w.c.code.called[name] })
	switch {
	case !built.read:
		w.report(at.fn, at.at, unread+", and the census holds no text of the code that builds it, so its entry of Census.BuiltReads cannot pin it: name the statement with a constant")
	case len(built.missing) > 0:
		w.report(at.fn, at.at, unread+", and its entry of Census.BuiltReads pins the code of "+strings.Join(built.missing, ", ")+", which the census holds no text of: "+
			"name each function as program.TextName does")
	case len(others) > 0:
		w.report(at.fn, at.at, unread+", and its text takes "+strings.Join(others, "; ")+", which no hash of code holds, so its entry of Census.BuiltReads cannot pin it: "+
			"build the text from constants, package-level declarations and functions of the module alone")
	case len(stale) > 0:
		w.report(at.fn, at.at, "Census.BuiltReads names "+strings.Join(stale, "; ")+" among the leaves of its statement's text, which the text no longer takes: take them off the entry")
	case len(called) > 0:
		w.report(at.fn, at.at, unread+", and its entry of Census.BuiltReads holds only while no non-test file calls "+strings.Join(called, ", ")+
			", which the program calls or takes as a value: call it from tests alone, or name the statement with a constant")
	case len(built.writes) > 0:
		w.report(at.fn, at.at, unread+", and the code that builds it holds "+strings.Join(built.writes, ", ")+", which reads as a write, a lock or a transaction's begin or end, "+
			"so its entry of Census.BuiltReads cannot pass it: send each text a statement of its own, built from constants")
	case built.hash != entry.Code:
		w.report(at.fn, at.at, "Census.BuiltReads pins the code that builds its statement as "+entry.Code+", and that code now hashes to "+built.hash+
			": read again each function and declaration the statement's text is built from, and pin its hash where the entry's reason holds for it, or take the entry off")
	}
}

// builtText is the code that builds a statement's text at run time, as Census.BuiltReads pins it:
// its hash (builtCode.closure), each leaf of the text no hash holds, and each string literal of
// that code that reads as a write, a lock or a transaction's begin or end, quoted; read is false
// where the census holds no text of the statement (program.TextFunc.Sent), and missing is each
// function an entry pins besides that the census holds no text of.
type builtText struct {
	read    bool
	hash    string
	others  []string
	writes  []string
	missing []string
}

// builder is the code that builds statement's text, with the code of each of functions besides.
func (w *writesWalk) builder(statement writeStatement, functions []string) builtText {
	if w.c.code == nil {
		w.c.code = newBuiltCode(w.c.prog)
	}
	code := w.c.code
	fn := code.funcs[textName(statement.fn)]
	if fn == nil || statement.fn.fn == nil {
		return builtText{}
	}
	site := statement.at.site
	if statement.at.at.IsValid() {
		site, _ = report.SiteOf(w.c.pass, statement.at.at)
	}
	for _, sent := range fn.Sent {
		if statement.fn.fn.Package.Site(sent.At) != site {
			continue
		}
		lines := map[string]bool{"func " + fn.Name + " " + fn.Code: true}
		built := builtText{read: true, others: code.follow(fn, sent.Text, lines)}
		for _, name := range functions {
			if pinned := code.funcs[name]; pinned != nil {
				lines["func "+pinned.Name+" "+pinned.Code] = true
			} else {
				built.missing = append(built.missing, name)
			}
		}
		built.hash = linesHash(lines)
		for line := range lines {
			kind, rest, _ := strings.Cut(line, " ")
			name, _, _ := strings.Cut(rest, " ")
			var pieces []string
			switch {
			case kind == "func" && code.funcs[name] != nil:
				pieces = code.funcs[name].Pieces
			case kind == "decl" && code.decls[name] != nil:
				pieces = code.decls[name].Pieces
			case kind == "map" && code.maps[name] != nil:
				pieces = code.maps[name].Pieces
			case kind == "field":
				for _, literal := range code.fields[name] {
					pieces = append(pieces, sqltext.Collapse(literal.Text))
				}
			}
			for _, piece := range pieces {
				if keyedwrite.Writes(piece) || writeLock.MatchString(piece) || transactionControl.MatchString(uncommented(piece)) {
					built.writes = append(built.writes, strconv.Quote(piece))
				}
			}
		}
		slices.Sort(built.writes)
		built.writes = slices.Compact(built.writes)
		return built
	}
	return builtText{}
}

// admits reports whether Census.Resolution admits statement on this reading: its site is an
// entry's, which the walk from the handler reaches and no judge's does, and what it writes is the
// entry's table and columns, or nothing for an entry of no table.
func (w *writesWalk) admits(statement writeStatement, at reading, table string, columns []string) bool {
	if w.drops {
		return false
	}
	for index, entry := range w.table.Resolution {
		if entry.Site != statement.key || entry.Table != table || !slices.Equal(entry.Columns, columns) {
			continue
		}
		if w.judged[statement.fn] || w.judged[at.fn] {
			// The judge's reach reports the statement; the entry is still the resolution's own
			// where the handler's walk reaches it too.
			w.resolved[index] = w.resolved[index] || w.fromHandler(at.fn, map[*node]bool{})
			return false
		}
		w.resolved[index] = true
		return true
	}
	return false
}

// fromHandler reports whether the walk from the handler reaches n other than through judgeStep, a
// judge or a body read, where the judges' walks begin. Those walks run first and the handler's
// enters no function they reached, so a function a judge reached is the handler's too where a call
// of it is in a function the handler's own walk reaches.
func (w *writesWalk) fromHandler(n *node, seen map[*node]bool) bool {
	if !w.judged[n] {
		return w.reached[n]
	}
	if seen[n] || n == w.c.apiNode(judgeStepName) || slices.Contains(w.judges, n) || slices.Contains(w.reads, n) {
		return false
	}
	seen[n] = true
	return slices.ContainsFunc(w.sites[n], func(site writeSite) bool { return w.fromHandler(site.caller, seen) })
}

func (entry ResolutionWrite) writes() string {
	if entry.Table == "" {
		return "nothing"
	}
	return entry.Table + " (" + strings.Join(entry.Columns, ", ") + ")"
}

// uncommented is text less the block comments it starts with. Only those are cut: no string
// literal can be open at the start of a statement, so a comment there runs to its own end, the
// comments nested in it included, as Postgres reads it. A comment anywhere else stays, and so
// does a line comment, whose end the collapsed text no longer holds.
func uncommented(text string) string {
	text = strings.TrimSpace(text)
	for strings.HasPrefix(text, "/*") {
		end := commentEnd(text)
		if end < 0 {
			break
		}
		text = strings.TrimSpace(text[end:])
	}
	return text
}

// commentEnd is the index just past the end of the block comment text starts with, -1 where it
// does not end.
func commentEnd(text string) int {
	depth := 0
	for index := 0; index+1 < len(text); index++ {
		switch text[index : index+2] {
		case "/*":
			depth++
			index++
		case "*/":
			depth--
			index++
			if depth == 0 {
				return index + 1
			}
		}
	}
	return -1
}

// isRead reports whether each statement of text only reads.
func isRead(text string) bool {
	for part := range strings.SplitSeq(text, ";") {
		if part = strings.TrimSpace(part); part != "" && !readStatement.MatchString(part) {
			return false
		}
	}
	return true
}

// writeColumns is the table a single-table insert or update of text writes and the columns it
// writes, sorted, as the trace test of package api reads them; none for any other write.
func writeColumns(text string) (string, []string) {
	var table string
	var columns []string
	if match := insertedColumns.FindStringSubmatch(text); match != nil {
		table = match[1]
		for column := range strings.SplitSeq(match[2], ",") {
			columns = append(columns, strings.TrimSpace(column))
		}
		if conflict := conflictColumns.FindStringSubmatch(text); conflict != nil {
			columns = append(columns, assignedColumns(conflict[1])...)
		}
	} else if match := updatedColumns.FindStringSubmatch(text); match != nil {
		table, columns = match[1], assignedColumns(match[2])
	} else {
		return "", nil
	}
	slices.Sort(columns)
	return table, slices.Compact(columns)
}

// assignedColumns is the column each assignment of a set list assigns, the list split at the
// commas outside parentheses.
func assignedColumns(list string) []string {
	var columns []string
	depth, start := 0, 0
	assign := func(assignment string) {
		column, _, _ := strings.Cut(strings.TrimSpace(assignment), "=")
		columns = append(columns, strings.TrimSpace(column))
	}
	for index, r := range list {
		switch r {
		case '(':
			depth++
		case ')':
			depth--
		case ',':
			if depth == 0 {
				assign(list[start:index])
				start = index + 1
			}
		}
	}
	assign(list[start:])
	return columns
}

// writtenTables is each table a write of text writes, and each writing SQL function it calls.
func writtenTables(text string) []string {
	var tables []string
	for _, match := range writtenTable.FindAllStringSubmatch(text, -1) {
		table := match[1] + match[2]
		table = strings.TrimPrefix(strings.ReplaceAll(table, `"`, ""), "public.")
		if !slices.Contains(tables, table) {
			tables = append(tables, table)
		}
	}
	for _, match := range writingFunction.FindAllStringSubmatch(text, -1) {
		if call := match[1] + "()"; !slices.Contains(tables, call) {
			tables = append(tables, call)
		}
	}
	return tables
}

// typesPackage is the package at path among the pass's own and its imports, theirs included; nil
// where none is.
func (c *checker) typesPackage(path string) *types.Package {
	if c.pass.Pkg.Path() == path {
		return c.pass.Pkg
	}
	seen := map[string]bool{}
	var search func(imports []*types.Package) *types.Package
	search = func(imports []*types.Package) *types.Package {
		for _, imported := range imports {
			if seen[imported.Path()] {
				continue
			}
			seen[imported.Path()] = true
			if imported.Path() == path {
				return imported
			}
			if found := search(imported.Imports()); found != nil {
				return found
			}
		}
		return nil
	}
	return search(c.pass.Pkg.Imports())
}

// compareSites orders site keys by function, form and ordinal.
func compareSites(x, y SiteKey) int {
	if c := strings.Compare(x.Function, y.Function); c != 0 {
		return c
	}
	if c := strings.Compare(x.Form, y.Form); c != 0 {
		return c
	}
	return x.Ordinal - y.Ordinal
}
