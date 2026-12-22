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

	"github.com/sjawhar/envoy/internal/lint/internal/program"
	"github.com/sjawhar/envoy/internal/lint/internal/report"
	"github.com/sjawhar/envoy/internal/lint/internal/sqltext"
	"github.com/sjawhar/envoy/internal/lint/keyedwrite"
)

// The walk of the capability route's writes holds, beside the trace test of package api
// (TestEveryReadOfACapabilityCheckRunsInOneReadOnlyTransaction), that POST
// /api/v2/me/capability-checks writes nothing. It starts at the route's handler and at every
// judge: judgeStep, each judge declareCapabilityJudge names and each read of a body's targets
// its readsBodyTargets option gives. It follows every call, a go and a deferred one among them,
// the functions a call is handed and the literals a body declares, and it enters every census
// stop, since a stop excuses a refusal and not a write. A call through a value of a judge's type
// reaches every judge, and one of a body-target read's type every read.
//
// The route's transaction is the variable the handler's read-only BeginTx answers, followed down
// each call that hands it to a parameter. A statement sent there passes where each of its
// statements reads, or is one read-only mode refuses whatever it names: DDL, a select into among
// it, of a temporary table too (statementReads). Any other statement reports: a write, and a call
// of a function of keyedwrite.WritingSQLFunctions, since Postgres runs it there where its table is
// temporary, which a name with no schema is once the session has made one; and a set, a prepare, a
// listen and the like, which can change what the check's later statements read or outlive the check
// on its connection. So does a copy of pgx, whose table the census does not read. A statement sent
// elsewhere, on the pool or on a transaction of its own, is judged by its SQL: a read (a select, a
// with ... select, values or table that holds no write and no into) passes; a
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
// standard library that Census.ResultOnly passes, and a read of pgx's, runs the methods methodsRun
// names of the values it is handed, and pgx runs at a statement those statementRuns and
// argumentRuns name, so the walk enters each method of the program of those names (runList). It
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
	capabilityRoute = "POST /api/v2/me/capability-checks"
	// judgeFuncType and bodyReadType are package api's types of a judge and of a read of a body's
	// targets: a call through a value of either runs each one declareCapabilityJudge gives.
	judgeFuncType  = "capabilityJudge"
	bodyReadType   = "stepBodyTargetRead"
	depsType       = "Deps"
	docsPath       = report.ModulePath + "/internal/dispatch/docs"
	graphstorePath = report.ModulePath + "/internal/dispatch/graphstore"
	pgxModule      = "github.com/jackc/pgx/v5"
	pgtypePath     = pgxModule + "/pgtype"
	// pgxVersion is the version of pgx go.mod requires, which pgxReads and the entries of pgx in
	// methodsRun, scanRuns, statementRuns and argumentRuns were read against.
	pgxVersion = "v5.13.0"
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
	// lockingFunctions are the functions a read-only transaction still runs that take or free a
	// lock, notify, move a sequence or set the session: Postgres's advisory lock functions, the
	// migrations' owner_lock, which takes them, pg_notify, nextval, setval and set_config. A
	// statement that names one reports (writeLock), and so does one the scanner reads as calling
	// one (lockingFunction).
	lockingFunctions = []string{
		"nextval", "owner_lock", "pg_advisory_lock", "pg_advisory_lock_shared", "pg_advisory_unlock", "pg_advisory_unlock_all",
		"pg_advisory_unlock_shared", "pg_advisory_xact_lock", "pg_advisory_xact_lock_shared", "pg_notify", "pg_try_advisory_lock",
		"pg_try_advisory_lock_shared", "pg_try_advisory_xact_lock", "pg_try_advisory_xact_lock_shared", "set_config", "setval",
	}
	// writeLock is a statement that a read-only transaction still runs and that changes what
	// another transaction or the session sees: a lock of any kind, a notify, a sequence's move and
	// a setting of the session.
	writeLock = regexp.MustCompile(`\bfor\s+(?:no\s+key\s+)?update\b|\bfor\s+(?:key\s+)?share\b|(?:^|;)\s*(?:lock|notify)\b|\b(?:` +
		strings.Join(lockingFunctions, "|") + `)\b`)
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

// pgxReads are the calls of pgx, beside its statements, that the walk passes, each by its exact
// name, as Census.ThirdParty names a function or a method, never a package or a type, and read
// against pgxVersion: each reads what a statement answered, an error or a command tag a statement
// answered, or computes only its result, running on the values it is handed only what methodsRun
// names for it. Any other call of pgx can send what no statement method shows or change the
// session, such as a connection's ExecParams, Prepare or LargeObjects, or a pool's Reset, so it
// reports.
var pgxReads = []string{
	pgxModule + ".Rows.Next", pgxModule + ".Rows.Scan", pgxModule + ".Rows.Values", pgxModule + ".Rows.RawValues", pgxModule + ".Rows.Err",
	pgxModule + ".Rows.Close", pgxModule + ".Rows.CommandTag", pgxModule + ".Rows.FieldDescriptions",
	pgxModule + ".Row.Scan",
	pgxModule + ".CollectableRow.Scan", pgxModule + ".CollectableRow.Values", pgxModule + ".CollectableRow.RawValues",
	pgxModule + ".CollectableRow.FieldDescriptions",
	pgxModule + ".BatchResults.Exec", pgxModule + ".BatchResults.Query", pgxModule + ".BatchResults.QueryRow", pgxModule + ".BatchResults.Close",
	// A queued query's Exec, Query and QueryRow register the function that reads its result, and a
	// batch's Len counts what it queued.
	pgxModule + ".QueuedQuery.Exec", pgxModule + ".QueuedQuery.Query", pgxModule + ".QueuedQuery.QueryRow", pgxModule + ".Batch.Len",
	pgxModule + ".CollectRows", pgxModule + ".CollectOneRow", pgxModule + ".CollectExactlyOneRow", pgxModule + ".AppendRows", pgxModule + ".ForEachRow",
	pgxModule + ".RowTo", pgxModule + ".RowToAddrOf", pgxModule + ".RowToMap", pgxModule + ".RowToStructByName", pgxModule + ".RowToStructByNameLax",
	pgxModule + ".RowToStructByPos", pgxModule + ".RowToAddrOfStructByName", pgxModule + ".RowToAddrOfStructByNameLax", pgxModule + ".RowToAddrOfStructByPos",
	pgxModule + ".Identifier.Sanitize",
	pgxModule + "/pgconn.CommandTag.RowsAffected", pgxModule + "/pgconn.CommandTag.String", pgxModule + "/pgconn.CommandTag.Insert",
	pgxModule + "/pgconn.CommandTag.Update", pgxModule + "/pgconn.CommandTag.Delete", pgxModule + "/pgconn.CommandTag.Select",
	pgxModule + "/pgconn.PgError.Error", pgxModule + "/pgconn.PgError.SQLState", pgxModule + "/pgconn.SafeToRetry", pgxModule + "/pgconn.Timeout",
}

// methodsRun are the methods of the values it is handed that a call outside the module the walk
// passes runs, by the call as Census.ResultOnly names one (outsideCall.keys): a package, a
// function, a method, or an interface whose methods a value of another package's type runs on the
// values it wraps. json's encoding and decoding runs a value's own encoding methods at any depth of
// it, errors' Is and As run the Is, As and Unwrap of each error of a chain, fmt's formatting runs a
// value's Error, String, Format and GoString, slog's logger runs its handler's Enabled, Handle,
// WithAttrs and WithGroup and its handlers resolve a LogValue and format as fmt and json do,
// writing what they format, and sort's Sort runs Len, Less and Swap. A call that reads or writes
// through an io interface runs a reader's Read, ReadByte or ReadRune, or a writer's Write,
// WriteString, ReadFrom or WriteTo, of the value it is handed or wraps; no call the census passes
// closes or seeks one. A constructor that keeps a value runs that value's methods where what it
// answers is used: io.TeeReader's reader runs the reader's Read and the writer's Write, and
// io.LimitReader's the reader's Read; a function of context handed a context, and the cancel
// function it answers, run that context's Deadline, Done, Err and Value, then or through the
// context it derives. net/http's ResponseController runs a response writer's Unwrap and
// the method it stands for (FlushError or Flush for its Flush). An HMAC runs the Write, Sum,
// Reset, Size and BlockSize of the hash the constructor hmac.New is handed makes, a function the
// walk follows as any handed one, so a call of a hash.Hash, which may be an HMAC, runs them too.
// pgx's reads, read against pgxVersion, run on a row's destinations what its scan runs
// (scanRuns), and pgconn's SafeToRetry and Timeout match the error they are handed with errors.As,
// SafeToRetry then running the match's SafeToRetry; pgx runs at a statement what statementRuns
// and argumentRuns name (runStatement).
var methodsRun = map[string][]runMethod{
	"encoding/json":    jsonMethods,
	"encoding/json/v2": jsonMethods,
	"errors":           errorsMethods,
	"fmt":              named("Error", "String", "Format", "GoString"),
	"log/slog":         slices.Concat(named("LogValue", "Error", "String", "Format", "GoString", "MarshalJSON", "MarshalText"), ioWrite, slogHandler),
	"sort.Sort":        sortMethods,
	"sort.Stable":      sortMethods,
	"sort.IsSorted":    sortMethods,
	"crypto/hmac.New":  hashMethods,
	"hash.Hash":        hashMethods,

	"context.WithValue":         contextMethods,
	"context.WithCancel":        contextMethods,
	"context.WithCancelCause":   contextMethods,
	"context.WithoutCancel":     contextMethods,
	"context.WithTimeout":       contextMethods,
	"context.WithDeadline":      contextMethods,
	"context.WithTimeoutCause":  contextMethods,
	"context.WithDeadlineCause": contextMethods,
	"context.Cause":             contextMethods,
	"context.AfterFunc":         contextMethods,
	"context.CancelFunc":        contextMethods,
	"context.CancelCauseFunc":   contextMethods,

	"bytes.Buffer.ReadFrom":                     ioRead,
	"bytes.Buffer.WriteTo":                      ioWrite,
	"bytes.Reader.WriteTo":                      ioWrite,
	"strings.Reader.WriteTo":                    slices.Concat(ioWrite, ioWriteString),
	"strings.Replacer.WriteString":              slices.Concat(ioWrite, ioWriteString),
	"compress/gzip.Writer.Write":                ioWrite,
	"compress/gzip.Writer.Flush":                ioWrite,
	"compress/gzip.Writer.Close":                ioWrite,
	"encoding/binary.Read":                      ioRead,
	"encoding/binary.Write":                     ioWrite,
	"encoding/binary.ReadUvarint":               ioReadByte,
	"encoding/binary.ReadVarint":                ioReadByte,
	"encoding/json.Encoder.Encode":              ioWrite,
	"encoding/json.Decoder.Decode":              ioRead,
	"encoding/json.Decoder.Token":               ioRead,
	"encoding/json.Decoder.More":                ioRead,
	"encoding/json/v2.MarshalWrite":             ioWrite,
	"encoding/json/v2.MarshalEncode":            ioWrite,
	"encoding/json/v2.UnmarshalRead":            ioRead,
	"encoding/json/v2.UnmarshalDecode":          ioRead,
	"encoding/json/jsontext.Encoder.WriteToken": ioWrite,
	"encoding/json/jsontext.Encoder.WriteValue": ioWrite,
	"encoding/json/jsontext.Decoder.ReadToken":  ioRead,
	"encoding/json/jsontext.Decoder.ReadValue":  ioRead,
	"encoding/json/jsontext.Decoder.PeekKind":   ioRead,
	"encoding/json/jsontext.Decoder.SkipValue":  ioRead,
	"fmt.Fprint":                                ioWrite,
	"fmt.Fprintf":                               ioWrite,
	"fmt.Fprintln":                              ioWrite,
	"io.ReadAll":                                ioRead,
	"io.ReadFull":                               ioRead,
	"io.ReadAtLeast":                            ioRead,
	"io.Copy":                                   slices.Concat(ioRead, ioWrite, ioReadFrom, ioWriteTo),
	"io.CopyBuffer":                             slices.Concat(ioRead, ioWrite, ioReadFrom, ioWriteTo),
	"io.CopyN":                                  slices.Concat(ioRead, ioWrite, ioReadFrom),
	"io.Reader":                                 ioRead,
	"io.Writer":                                 ioWrite,
	"io.TeeReader":                              slices.Concat(ioRead, ioWrite),
	"io.LimitReader":                            ioRead,
	"mime.WordDecoder.Decode":                   ioRead,
	"mime.WordDecoder.DecodeHeader":             ioRead,
	"regexp.MatchReader":                        ioReadRune,
	"regexp.Regexp.MatchReader":                 ioReadRune,
	"regexp.Regexp.FindReaderIndex":             ioReadRune,
	"regexp.Regexp.FindReaderSubmatchIndex":     ioReadRune,

	"net/http.ResponseController.SetReadDeadline":  {{name: "Unwrap"}, alone("net/http", "ResponseController", "SetReadDeadline", "SetReadDeadline")},
	"net/http.ResponseController.SetWriteDeadline": {{name: "Unwrap"}, alone("net/http", "ResponseController", "SetWriteDeadline", "SetWriteDeadline")},
	"net/http.ResponseController.Flush": slices.Concat(named("Unwrap"), []runMethod{alone("net/http", "ResponseController", "Flush", "FlushError")},
		through("net/http", "Flusher", "Flush")),
	"net/http.ResponseController.Hijack":           slices.Concat(named("Unwrap"), through("net/http", "Hijacker", "Hijack")),
	"net/http.ResponseController.EnableFullDuplex": {{name: "Unwrap"}, alone("net/http", "ResponseController", "EnableFullDuplex", "EnableFullDuplex")},

	pgxModule + ".Rows.Scan":                  scanRuns,
	pgxModule + ".Row.Scan":                   scanRuns,
	pgxModule + ".CollectableRow.Scan":        scanRuns,
	pgxModule + ".ForEachRow":                 scanRuns,
	pgxModule + ".RowTo":                      scanRuns,
	pgxModule + ".RowToAddrOf":                scanRuns,
	pgxModule + ".RowToStructByName":          scanRuns,
	pgxModule + ".RowToStructByNameLax":       scanRuns,
	pgxModule + ".RowToStructByPos":           scanRuns,
	pgxModule + ".RowToAddrOfStructByName":    scanRuns,
	pgxModule + ".RowToAddrOfStructByNameLax": scanRuns,
	pgxModule + ".RowToAddrOfStructByPos":     scanRuns,
	pgxModule + "/pgconn.SafeToRetry":         slices.Concat(errorsMethods, named("SafeToRetry")),
	pgxModule + "/pgconn.Timeout":             errorsMethods,
}

// scanRuns are what pgx runs on the destinations of a row's scan (pgtype.Map.PlanScan): a lone
// destination's ScanRow, which scans the whole row (pgx.RowScanner), a sql.Scanner's Scan,
// pgtype's scanner and setter interfaces' methods, and the JSON and XML codecs' json.Unmarshal and
// xml.Unmarshal, which run a value's own decoding methods at any depth of it.
// statementRuns are the methods of the pool's tracer, which pgx and pgxpool run at each statement
// and at each acquire and release of a connection, by their names: the program's start sets the
// tracer on the pool's configuration, which the walk does not run. argumentRuns are what pgx runs
// on a statement's arguments as it encodes them (pgtype.Map.PlanEncode): a first argument's
// RewriteQuery (pgx.QueryRewriter), a driver.Valuer's Value, pgtype's valuer and getter
// interfaces' methods, a fmt.Stringer's String, and the JSON and XML codecs' json.Marshal and
// xml.Marshal, which run a value's own encoding methods at any depth of it.
var (
	scanRuns = slices.Concat(named("ScanRow"), asserted("database/sql", "Scanner", "Scan"), pgtypeScanners,
		named("UnmarshalJSON", "UnmarshalJSONFrom", "UnmarshalText", "UnmarshalXML", "UnmarshalXMLAttr"))
	statementRuns = named("TraceQueryStart", "TraceQueryEnd", "TraceBatchStart", "TraceBatchQuery", "TraceBatchEnd", "TraceCopyFromStart",
		"TraceCopyFromEnd", "TracePrepareStart", "TracePrepareEnd", "TraceConnectStart", "TraceConnectEnd", "TraceAcquireStart", "TraceAcquireEnd",
		"TraceRelease")
	argumentRuns = slices.Concat(named("RewriteQuery"), asserted("database/sql/driver", "Valuer", "Value"), pgtypeValuers, named("String"),
		named("MarshalJSON", "MarshalJSONTo", "MarshalText", "AppendText", "MarshalXML", "MarshalXMLAttr"))
)

// pgtypeScanners and pgtypeValuers are pgtype's interfaces whose methods its codecs run on a scan's
// destination and on a statement's argument.
var (
	pgtypeScanners = slices.Concat(
		asserted(pgtypePath, "BitsScanner", "ScanBits"), asserted(pgtypePath, "BoolScanner", "ScanBool"), asserted(pgtypePath, "BoxScanner", "ScanBox"),
		asserted(pgtypePath, "BytesScanner", "ScanBytes"), asserted(pgtypePath, "CircleScanner", "ScanCircle"), asserted(pgtypePath, "DateScanner", "ScanDate"),
		asserted(pgtypePath, "Float64Scanner", "ScanFloat64"), asserted(pgtypePath, "HstoreScanner", "ScanHstore"),
		asserted(pgtypePath, "NetipPrefixScanner", "ScanNetipPrefix"), asserted(pgtypePath, "Int64Scanner", "ScanInt64"),
		asserted(pgtypePath, "IntervalScanner", "ScanInterval"), asserted(pgtypePath, "LineScanner", "ScanLine"), asserted(pgtypePath, "LsegScanner", "ScanLseg"),
		asserted(pgtypePath, "NumericScanner", "ScanNumeric"), asserted(pgtypePath, "PathScanner", "ScanPath"), asserted(pgtypePath, "PointScanner", "ScanPoint"),
		asserted(pgtypePath, "PolygonScanner", "ScanPolygon"), asserted(pgtypePath, "TIDScanner", "ScanTID"),
		asserted(pgtypePath, "TSVectorScanner", "ScanTSVector"), asserted(pgtypePath, "TextScanner", "ScanText"), asserted(pgtypePath, "TimeScanner", "ScanTime"),
		asserted(pgtypePath, "TimestampScanner", "ScanTimestamp"), asserted(pgtypePath, "TimestamptzScanner", "ScanTimestamptz"),
		asserted(pgtypePath, "UUIDScanner", "ScanUUID"), asserted(pgtypePath, "Uint32Scanner", "ScanUint32"), asserted(pgtypePath, "Uint64Scanner", "ScanUint64"),
		asserted(pgtypePath, "ArraySetter", "SetDimensions", "ScanIndex", "ScanIndexType"), asserted(pgtypePath, "CompositeIndexScanner", "ScanNull", "ScanIndex"),
		asserted(pgtypePath, "MultirangeSetter", "ScanNull", "SetLen", "ScanIndex", "ScanIndexType"),
		asserted(pgtypePath, "RangeScanner", "ScanNull", "ScanBounds", "SetBoundTypes"),
	)
	pgtypeValuers = slices.Concat(
		asserted(pgtypePath, "BitsValuer", "BitsValue"), asserted(pgtypePath, "BoolValuer", "BoolValue"), asserted(pgtypePath, "BoxValuer", "BoxValue"),
		asserted(pgtypePath, "BytesValuer", "BytesValue"), asserted(pgtypePath, "CircleValuer", "CircleValue"), asserted(pgtypePath, "DateValuer", "DateValue"),
		asserted(pgtypePath, "Float64Valuer", "Float64Value"), asserted(pgtypePath, "HstoreValuer", "HstoreValue"),
		asserted(pgtypePath, "NetipPrefixValuer", "NetipPrefixValue"), asserted(pgtypePath, "Int64Valuer", "Int64Value"),
		asserted(pgtypePath, "IntervalValuer", "IntervalValue"), asserted(pgtypePath, "LineValuer", "LineValue"), asserted(pgtypePath, "LsegValuer", "LsegValue"),
		asserted(pgtypePath, "NumericValuer", "NumericValue"), asserted(pgtypePath, "PathValuer", "PathValue"), asserted(pgtypePath, "PointValuer", "PointValue"),
		asserted(pgtypePath, "PolygonValuer", "PolygonValue"), asserted(pgtypePath, "TIDValuer", "TIDValue"),
		asserted(pgtypePath, "TSVectorValuer", "TSVectorValue"), asserted(pgtypePath, "TextValuer", "TextValue"), asserted(pgtypePath, "TimeValuer", "TimeValue"),
		asserted(pgtypePath, "TimestampValuer", "TimestampValue"), asserted(pgtypePath, "TimestamptzValuer", "TimestamptzValue"),
		asserted(pgtypePath, "UUIDValuer", "UUIDValue"), asserted(pgtypePath, "Uint32Valuer", "Uint32Value"), asserted(pgtypePath, "Uint64Valuer", "Uint64Value"),
		asserted(pgtypePath, "ArrayGetter", "Dimensions", "Index", "IndexType"), asserted(pgtypePath, "CompositeIndexGetter", "IsNull", "Index"),
		asserted(pgtypePath, "MultirangeGetter", "IsNull", "Len", "Index", "IndexType"), asserted(pgtypePath, "RangeValuer", "IsNull", "BoundTypes", "Bounds"),
	)
)

var (
	jsonMethods    = named("MarshalJSON", "MarshalJSONTo", "MarshalText", "AppendText", "UnmarshalJSON", "UnmarshalJSONFrom", "UnmarshalText")
	errorsMethods  = named("Is", "As", "Unwrap")
	hashMethods    = slices.Concat(ioWrite, through("hash", "Hash", "Sum", "Reset", "Size", "BlockSize"))
	sortMethods    = named("Len", "Less", "Swap")
	contextMethods = through("context", "Context", "Deadline", "Done", "Err", "Value")
	slogHandler    = through("log/slog", "Handler", "Enabled", "Handle", "WithAttrs", "WithGroup")
	ioRead         = through("io", "Reader", "Read")
	ioWrite        = through("io", "Writer", "Write")
	ioWriteString  = through("io", "StringWriter", "WriteString")
	ioReadFrom     = through("io", "ReaderFrom", "ReadFrom")
	ioWriteTo      = through("io", "WriterTo", "WriteTo")
	ioReadByte     = through("io", "ByteReader", "ReadByte")
	ioReadRune     = through("io", "RuneReader", "ReadRune")
)

// runMethod is a method a call of methodsRun runs on the values it is handed: by its name alone,
// on a value of any type, or, where in names an interface, only on a value of a type that
// implements it, which some function converted to an interface, so the walk enters it as it
// follows a call of the interface's method (runTypedMethods); one of another signature, such as
// refs.ItemRepair's Write of a transaction, is none of these. asserted marks one the call runs on
// a value it is handed as any, which it tests against in, as pgx tests a destination against
// sql.Scanner: a conversion to any shows no type to the gate, so the walk enters each method of
// that name whose signature is in's, converted or not (signed).
type runMethod struct {
	name     string
	in       runSpec
	asserted bool
}

// runSpec is an interface through which a call runs a method: one its package declares (path,
// typ), or, where the package tests the value against an interface it does not export, the method
// of its type typ whose signature that interface's one shares (method), as an interface of that
// method alone. The zero runSpec names none.
type runSpec struct{ path, typ, method string }

func (spec runSpec) String() string {
	name := spec.path + "." + spec.typ
	if spec.method != "" {
		name += "." + spec.method
	}
	return name
}

// named is each of names, run by its name alone.
func named(names ...string) []runMethod {
	methods := make([]runMethod, 0, len(names))
	for _, name := range names {
		methods = append(methods, runMethod{name: name})
	}
	return methods
}

// through is each of names, run through the interface typ of package path.
func through(path, typ string, names ...string) []runMethod {
	methods := make([]runMethod, 0, len(names))
	for _, name := range names {
		methods = append(methods, runMethod{name: name, in: runSpec{path: path, typ: typ}})
	}
	return methods
}

// alone is name, run through the interface of the one method of package path's type typ whose
// signature it shares.
func alone(path, typ, method, name string) runMethod {
	return runMethod{name: name, in: runSpec{path: path, typ: typ, method: method}}
}

// asserted is each of names, run on a value handed as any that implements the interface typ of
// package path.
func asserted(path, typ string, names ...string) []runMethod {
	methods := through(path, typ, names...)
	for index := range methods {
		methods[index].asserted = true
	}
	return methods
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

// walkMode is which of the reader's three walks a writesWalk is.
type walkMode int

const (
	// routeWalk is the capability route's walk, which reports what it finds.
	routeWalk walkMode = iota
	// dropsWalk is the walk beneath a Drops stop (dropWrites), which holds no route transaction
	// and makes an item of each write and each statement whose SQL it cannot read, in place of a
	// finding.
	dropsWalk
	// valueWalk is the walk beneath an entry of Census.ValueMethods (valueWrites): a dropsWalk
	// that also makes an item of each call outside the module it does not pass, of each call that
	// runs the methods of a value it is handed (runList) and of each call of an entry, and enters
	// none of those methods.
	valueWalk
)

// writesWalk is one walk of the reader, of the three its mode names.
type writesWalk struct {
	c     *checker
	table Census
	mode  walkMode
	sql   *sqltext.Result
	// tx is the variable the handler's read-only BeginTx answers, and begin that call.
	tx    *types.Var
	begin *ast.CallExpr
	// judgeType and readType are package api's types capabilityJudge and stepBodyTargetRead;
	// judges and reads the functions of those types declareCapabilityJudge gives.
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
	// ran is each key of methodsRun, and each of statementKey and argumentsKey, whose methods the
	// walk entered (runList); through the interface of each runMethod of a runSpec the walk
	// resolved as it started (resolveRuns), and runFaults the fault of each it could not; and
	// scanned what Postgres's scanner reads of each text the walk judged (readSQL).
	ran       map[string]bool
	through   map[runMethod]types.Type
	runFaults []finding
	scanned   map[string]sqlRead
	// valueMet is each entry of Census.ValueMethods the walk reached through a value, which it
	// passes there.
	valueMet map[string]bool
}

// writes is each finding of the walk of the capability route's writes, of the entries of
// Census.Resolution, Census.Calls and Census.DocsReads it no longer meets, and of each method of
// methodsRun, statementRuns and argumentRuns whose interface does not resolve (resolveRuns). A
// program with no capability route holds nothing to walk.
func (c *checker) writes(r *run, table Census, judges map[string]judge) []finding {
	handler, findings := c.capabilityHandler()
	if handler == nil {
		return findings
	}
	w := c.newWritesWalk(r, table, routeWalk)
	findings = append(findings, w.runFaults...)
	layerTypes, faults := c.checkLayerTypes(table.CheckLayers, r)
	maps.Copy(w.gate.converted, layerTypes)
	findings = append(findings, faults...)
	findings = append(findings, c.asOfReadFault(table)...)
	w.tx, w.begin = c.routeTransaction(handler)
	if w.tx == nil {
		w.findings = append(w.findings, c.findingAt(handler, checkWrites, "the census finds no read-only BeginTx the handler's transaction is begun with, "+
			"so it cannot tell a statement on the check's transaction from one off it: begin it as tx, err := pool.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly, …})"))
	}
	for _, route := range slices.Sorted(maps.Keys(judges)) {
		w.judges = append(w.judges, judges[route].node)
	}
	w.reads = c.bodyReads()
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
	w := c.newWritesWalk(r, Census{}, dropsWalk)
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
	w := c.newWritesWalk(r, table, valueWalk)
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

// newWritesWalk is a walk of the writes under run r, of mode, which resolves as it starts the
// interface of each method of methodsRun, statementRuns and argumentRuns (resolveRuns). Beneath a
// Drops stop or an entry of Census.ValueMethods, of a route any row of routeLayerTable may wrap,
// what the walk of routeLayers converts is admitted from the start; the capability route's own
// rows are Census.CheckLayers (checkLayerTypes).
func (c *checker) newWritesWalk(r *run, table Census, mode walkMode) *writesWalk {
	w := &writesWalk{
		c: c, table: table, mode: mode, sql: c.pass.ResultOf[sqltext.Analyzer].(*sqltext.Result),
		reached: map[*node]bool{}, judged: map[*node]bool{}, sites: map[*node][]writeSite{},
		items: map[string]int{}, resolved: map[int]bool{}, called: map[SiteKey]bool{}, builtMet: map[SiteKey]bool{},
		gate: newTypeGate[heldCall](r), reach: r.walkFrom(""), uses: map[*node][]writeUse{}, ran: map[string]bool{}, scanned: map[string]sqlRead{},
		valueMet: map[string]bool{},
	}
	w.through, w.runFaults = c.resolveRuns()
	if mode != routeWalk && r.layers != nil {
		maps.Copy(w.gate.converted, r.layers.converted)
	}
	if mode == routeWalk {
		w.judgeType = c.apiType(judgeFuncType)
		w.readType = c.apiType(bodyReadType)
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

// apiType is the type package api declares as name, nil where it declares none.
func (c *checker) apiType(name string) types.Type {
	declared, ok := c.pass.Pkg.Scope().Lookup(name).(*types.TypeName)
	if !ok {
		return nil
	}
	return declared.Type()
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
