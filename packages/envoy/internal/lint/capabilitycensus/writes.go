package capabilitycensus

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/binary"
	"go/ast"
	"go/token"
	"go/types"
	"hash"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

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
// func value of a field of package api's Deps that Census.Calls does not name. A call outside the
// module that the walk passes runs every exported method of each value of the module it is handed,
// or the methods methodsRun narrows it to (runHanded), and pgx runs at a statement those
// statementRuns and argumentRuns name, so the walk enters each such method of the program
// (runList). It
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

// methodsRun narrows what a call outside the module that the walk passes runs of the values of the
// module it is handed (runHanded), by the call as Census.ResultOnly names one (outsideCall.keys): a
// package, a function, a method, or an interface whose methods a value of another package's type
// runs on the values it wraps. A call with no entry runs every exported method of each value,
// which holds each method of each interface the value implements, one its callee's package tests
// it against and does not export among them; one with an entry runs only the methods its entries
// list. Each entry says why its list is what the standard library's code runs at the Go version
// go.mod names, a method of an interface the package does not export included, and one that lists
// none is of a call that runs none. A constructor that keeps a value runs that value's methods
// where what it answers is used, so the entry of that use lists them. pgx's entries are read
// against pgxVersion.
var methodsRun = map[string]runEntry{
	"encoding/json":    {jsonMethods, jsonReason},
	"encoding/json/v2": {jsonMethods, jsonReason},
	"errors":           {errorsMethods, "Is and As run the Is, As and Unwrap of each error of the chain they are handed, Unwrap runs its error's Unwrap, and New and Join run no method of theirs"},
	"fmt":              {named("Error", "String", "Format", "GoString"), "its formatting runs the Format, the GoString for %#v, and the Error or String of each value it formats (handleMethods, print.go)"},
	"log/slog": {slices.Concat(named("LogValue", "Error", "String", "Format", "GoString"), jsonEncoding, ioWrite, slogHandler),
		"a logger runs its handler's Enabled, Handle, WithAttrs and WithGroup, and its handlers resolve a value's LogValue, format a value as fmt formats it or as json encodes it, and write what they format to their writer"},
	"sort.Sort":     {sortMethods, sortReason},
	"sort.Stable":   {sortMethods, sortReason},
	"sort.IsSorted": {sortMethods, sortReason},
	"sort": {nil, "Slice, SliceStable and SliceIsSorted swap the slice they are handed through reflection and compare with the function they are handed, which the walk follows, " +
		"Reverse wraps its sort.Interface, and Sort, Stable and IsSorted run that interface's methods (their own entries)"},
	"slices":          {nil, "its functions compare elements with == or cmp's ordering and call only the functions they are handed, which the walk follows: no constraint of theirs holds a method"},
	"maps":            {nil, "its functions compare, copy and delete keys and values with == and assignment and call only the functions they are handed, which the walk follows"},
	"cmp":             {nil, "Compare, Less and Or compare with <, == and !=, and cmp.Ordered holds no method"},
	"crypto/hmac.New": {hashMethods, hashReason},
	"hash.Hash":       {hashMethods, hashReason},

	"context.WithCancel":        {contextPropagates, contextPropagateReason},
	"context.WithCancelCause":   {contextPropagates, contextPropagateReason},
	"context.WithTimeout":       {contextPropagates, contextPropagateReason},
	"context.WithDeadline":      {contextPropagates, contextPropagateReason},
	"context.WithTimeoutCause":  {contextPropagates, contextPropagateReason},
	"context.WithDeadlineCause": {contextPropagates, contextPropagateReason},
	"context.AfterFunc":         {contextPropagates, contextPropagateReason},
	"context.WithValue": {contextMethods, "it wraps the parent it is handed, comparing the key with ==, and the context it answers runs the parent's Deadline, Done, Err and Value, " +
		"and a String of the key and the value only where something formats it, as fmt does"},
	"context.WithoutCancel":   {contextMethods, "the context it answers runs the Value of the parent it wraps"},
	"context.Cause":           {contextMethods, "it reads the context it is handed through its Value and its Err"},
	"context.CancelFunc":      {contextMethods, contextCancelRuns},
	"context.CancelCauseFunc": {contextMethods, contextCancelRuns},
	"context.Context":         {nil, "a context of the standard library compares the key its Value is handed with ==; the method of a context of the module the walk enters at the call (implementations)"},

	"bytes.Buffer.ReadFrom":        {ioRead, "it reads the reader it is handed into the buffer until io.EOF"},
	"bytes.Buffer.WriteTo":         {ioWrite, "it writes the buffer's bytes to the writer it is handed"},
	"bytes.Reader.WriteTo":         {ioWrite, "it writes the reader's bytes to the writer it is handed"},
	"strings.Reader.WriteTo":       {slices.Concat(ioWrite, ioWriteString), writeStringReason},
	"strings.Replacer.WriteString": {slices.Concat(ioWrite, ioWriteString), writeStringReason},
	"compress/gzip.Writer.Write":   {ioWrite, gzipReason},
	"compress/gzip.Writer.Flush":   {ioWrite, gzipReason},
	"compress/gzip.Writer.Close":   {ioWrite, gzipReason},
	"compress/gzip.Writer.Reset":   {nil, "it keeps the writer it is handed for the gzip writer's Write, Flush and Close, and writes nothing to it (init, gzip.go)"},
	"encoding/binary.Read": {slices.Concat(ioRead, through(reflect.TypeFor[binary.ByteOrder](), "Uint16", "Uint32", "Uint64")),
		"it reads what it decodes from the reader it is handed with io.ReadFull, and decodes it with the Uint16, Uint32 and Uint64 of the ByteOrder it is handed (decodeFast, decoder)"},
	"encoding/binary.Write": {slices.Concat(ioWrite, through(reflect.TypeFor[binary.ByteOrder](), "PutUint16", "PutUint32", "PutUint64")),
		"it encodes with the PutUint16, PutUint32 and PutUint64 of the ByteOrder it is handed (encodeFast, encoder), and writes what it encodes to the writer it is handed"},
	"encoding/binary.ReadUvarint":               {ioReadByte, varintReason},
	"encoding/binary.ReadVarint":                {ioReadByte, varintReason},
	"encoding/json.Encoder.Encode":              {ioWrite, encodeReason},
	"encoding/json.Decoder.Decode":              {ioRead, decodeReason},
	"encoding/json.Decoder.Token":               {ioRead, decodeReason},
	"encoding/json.Decoder.More":                {ioRead, decodeReason},
	"encoding/json/v2.MarshalWrite":             {ioWrite, encodeReason},
	"encoding/json/v2.MarshalEncode":            {ioWrite, encodeReason},
	"encoding/json/v2.UnmarshalRead":            {ioRead, decodeReason},
	"encoding/json/v2.UnmarshalDecode":          {ioRead, decodeReason},
	"encoding/json/jsontext.Encoder.WriteToken": {ioWrite, encodeReason},
	"encoding/json/jsontext.Encoder.WriteValue": {ioWrite, encodeReason},
	"encoding/json/jsontext.Decoder.ReadToken":  {ioRead, decodeReason},
	"encoding/json/jsontext.Decoder.ReadValue":  {ioRead, decodeReason},
	"encoding/json/jsontext.Decoder.PeekKind":   {ioRead, decodeReason},
	"encoding/json/jsontext.Decoder.SkipValue":  {ioRead, decodeReason},
	"fmt.Fprint":     {ioWrite, fprintReason},
	"fmt.Fprintf":    {ioWrite, fprintReason},
	"fmt.Fprintln":   {ioWrite, fprintReason},
	"io.ReadAll":     {ioRead, readReason},
	"io.ReadFull":    {ioRead, readReason},
	"io.ReadAtLeast": {ioRead, readReason},
	"io.Copy":        {slices.Concat(ioRead, ioWrite, ioReadFrom, ioWriteTo), copyReason},
	"io.CopyBuffer":  {slices.Concat(ioRead, ioWrite, ioReadFrom, ioWriteTo), copyReason},
	"io.CopyN": {slices.Concat(ioRead, ioWrite, ioReadFrom), "it copies through io.Copy from an io.LimitReader over the reader it is handed, which runs the reader's Read, " +
		"and the writer's ReadFrom where it has one and its Write otherwise"},
	"io.Reader":                             {ioRead, "a call of a reader's Read runs the Read of the value it holds"},
	"io.Writer":                             {ioWrite, "a call of a writer's Write runs the Write of the value it holds"},
	"io.TeeReader":                          {slices.Concat(ioRead, ioWrite), "it keeps a reader and a writer, and a read of what it answers runs the reader's Read and the writer's Write"},
	"io.LimitReader":                        {ioRead, "it keeps the reader it is handed, and a read of what it answers runs the reader's Read"},
	"mime.WordDecoder.Decode":               {ioRead, mimeReason},
	"mime.WordDecoder.DecodeHeader":         {ioRead, mimeReason},
	"regexp.MatchReader":                    {ioReadRune, regexpReason},
	"regexp.Regexp.MatchReader":             {ioReadRune, regexpReason},
	"regexp.Regexp.FindReaderIndex":         {ioReadRune, regexpReason},
	"regexp.Regexp.FindReaderSubmatchIndex": {ioReadRune, regexpReason},

	"net/http.NewResponseController": {nil, "it keeps the writer it is handed for the controller's methods, each of which has its own entry"},
	"net/http.ResponseController.SetReadDeadline": {[]runMethod{{name: "Unwrap"}, alone(reflect.TypeFor[http.ResponseController](), "SetReadDeadline", "SetReadDeadline")},
		controllerReason},
	"net/http.ResponseController.SetWriteDeadline": {[]runMethod{{name: "Unwrap"}, alone(reflect.TypeFor[http.ResponseController](), "SetWriteDeadline", "SetWriteDeadline")},
		controllerReason},
	"net/http.ResponseController.Flush": {slices.Concat(named("Unwrap"), []runMethod{alone(reflect.TypeFor[http.ResponseController](), "Flush", "FlushError")},
		through(reflect.TypeFor[http.Flusher](), "Flush")), controllerReason + ", FlushError or Flush for its Flush"},
	"net/http.ResponseController.Hijack": {slices.Concat(named("Unwrap"), through(reflect.TypeFor[http.Hijacker](), "Hijack")), controllerReason},
	"net/http.ResponseController.EnableFullDuplex": {[]runMethod{{name: "Unwrap"}, alone(reflect.TypeFor[http.ResponseController](), "EnableFullDuplex", "EnableFullDuplex")},
		controllerReason},

	"reflect.DeepEqual":            {nil, reflectNoMethod},
	"reflect.ValueOf":              {nil, reflectNoMethod},
	"reflect.TypeOf":               {nil, reflectNoMethod},
	"sync.Map.Load":                {nil, syncMapReason},
	"sync.Map.LoadOrStore":         {nil, syncMapReason},
	"sync/atomic.Pointer.Store":    {nil, "it stores the pointer it is handed atomically and calls no method of what it points to"},
	"net/http.Request.WithContext": {nil, "it copies the request with the context it is handed, calling no method of the context"},
	"io.ReaderFrom": {slices.Concat(ioRead, ioWriteTo), "the ReadFrom of a writer of the standard library, net/http's response and the connection beneath it, copies the reader " +
		"through io.CopyBuffer, which runs its WriteTo or its Read (response.ReadFrom, server.go); a ReadFrom of the module the walk enters at the call"},

	// Calls of other modules Census.ThirdParty names, read against the version its entry gives.
	"github.com/go-jose/go-jose/v4.JSONWebSignature.Verify": {named("VerifyPayload"),
		"it picks a verifier by the key's type, and runs the VerifyPayload of a key that implements jose.OpaqueVerifier (newVerifier, signing.go)"},
	"github.com/coreos/go-oidc/v3/oidc.IDToken.Claims":  {jsonDecoding, "it decodes the token's claims into its argument with json.Unmarshal (oidc.go)"},
	"github.com/coreos/go-oidc/v3/oidc.Provider.Claims": {jsonDecoding, "it decodes the discovery document into its argument with json.Unmarshal (oidc.go)"},
	"github.com/coreos/go-oidc/v3/oidc.IDTokenVerifier.Verify": {contextMethods,
		"it hands the context to the key set's VerifySignature, which its entry of Census.ThirdParty follows, and reads it for the HTTP client a remote key set fetches with (verify.go, oidc.go)"},
	"github.com/coreos/go-oidc/v3/oidc.NewProvider": {contextMethods, "it reads the context for its HTTP client and its issuer, and fetches the discovery document under it (oidc.go)"},
	"github.com/coreos/go-oidc/v3/oidc.NewVerifier": {nil, "it keeps the key set it is handed for the verifier's Verify, whose entry of Census.ThirdParty follows its VerifySignature (verify.go)"},
	"authelia.com/provider/oauth2.ErrorToRFC6749Error": {slices.Concat(errorsMethods, named("Error")),
		"it matches the error it is handed with errors.As, which runs each error's As and Unwrap, and keeps its Error (errors.go)"},
	"github.com/google/uuid.Must":                {nil, "it panics with the error it is handed where that is not nil, and answers the id otherwise (uuid.go)"},
	"github.com/google/uuid.NewRandomFromReader": {ioRead, "it reads sixteen bytes from the reader it is handed with io.ReadFull (version4.go)"},
	pgxModule + ".Conn.Close":                    {contextMethods, "it closes the connection under the context it is handed (conn.go)"},
	"authelia.com/provider/oauth2/handler/rfc9449.DefaultStrategy.ValidateResourceAccess": {nil,
		"it hands the context only to its configuration's and its storage's methods, which its entry of Census.ThirdParty follows (resource.go, strategy.go)"},
	goldmarkModule + "/ast.Node.InsertAfter":      {goldmarkLinks, goldmarkLinksReason},
	goldmarkModule + "/ast.Node.InsertBefore":     {goldmarkLinks, goldmarkLinksReason},
	goldmarkModule + "/ast.Node.RemoveChild":      {goldmarkLinks, goldmarkLinksReason},
	goldmarkModule + "/ast.Node.ReplaceChild":     {goldmarkLinks, goldmarkLinksReason},
	goldmarkModule + "/ast.BaseNode.RemoveChild":  {goldmarkLinks, goldmarkLinksReason},
	goldmarkModule + "/ast.Node.SetAttribute":     {nil, goldmarkAttributeReason},
	goldmarkModule + "/ast.BaseNode.SetAttribute": {nil, goldmarkAttributeReason},
	goldmarkModule + "/ast.Walk": {named("FirstChild", "NextSibling"),
		"it visits the node it is handed and its descendants through their FirstChild and NextSibling, calling the walker it is handed, which the walk follows, on each (walkHelper, ast.go)"},
	goldmarkModule + "/parser.Context.Set": {nil, "it keeps the value it is handed in the context's map, calling no method of it (parser.go)"},

	"net/http.Request.Clone": {nil, "it copies the request with the context it is handed, calling no method of the context"},
	"container/list":         {nil, "a List keeps the values it is handed and calls no method of them"},

	pgxModule + ".CollectRows":          {pgxRowsRead, collectReason},
	pgxModule + ".CollectOneRow":        {pgxRowsRead, collectReason},
	pgxModule + ".CollectExactlyOneRow": {pgxRowsRead, collectReason},
	pgxModule + ".AppendRows":           {pgxRowsRead, collectReason},
	pgxModule + ".ForEachRow": {slices.Concat(scanRuns, through(reflect.TypeFor[pgx.Rows](), "Close", "Next", "Scan", "Err", "CommandTag")),
		"it reads the rows it is handed through their Next, Scan, Err, CommandTag and Close, scanning each into the destinations it is handed (scanRuns, rows.go)"},
	pgxModule + ".Rows.Scan":                  {scanRuns, scanReason},
	pgxModule + ".Row.Scan":                   {scanRuns, scanReason},
	pgxModule + ".CollectableRow.Scan":        {scanRuns, scanReason},
	pgxModule + ".RowTo":                      {slices.Concat(scanRuns, pgxRowRead), rowToReason},
	pgxModule + ".RowToAddrOf":                {slices.Concat(scanRuns, pgxRowRead), rowToReason},
	pgxModule + ".RowToStructByName":          {slices.Concat(scanRuns, pgxRowRead), rowToReason},
	pgxModule + ".RowToStructByNameLax":       {slices.Concat(scanRuns, pgxRowRead), rowToReason},
	pgxModule + ".RowToStructByPos":           {slices.Concat(scanRuns, pgxRowRead), rowToReason},
	pgxModule + ".RowToAddrOfStructByName":    {slices.Concat(scanRuns, pgxRowRead), rowToReason},
	pgxModule + ".RowToAddrOfStructByNameLax": {slices.Concat(scanRuns, pgxRowRead), rowToReason},
	pgxModule + ".RowToAddrOfStructByPos":     {slices.Concat(scanRuns, pgxRowRead), rowToReason},
	pgxModule + "/pgconn.SafeToRetry": {slices.Concat(errorsMethods, named("SafeToRetry")),
		"it matches the error it is handed with errors.As, which runs each error's As and Unwrap, and runs the match's SafeToRetry"},
	pgxModule + "/pgconn.Timeout": {errorsMethods, "it matches the error it is handed with errors.Is and errors.As, which run each error's Is, As and Unwrap"},
}

// The reasons of methodsRun's entries that more than one entry gives.
const (
	jsonReason = "json's encoding and decoding run a value's own encoding methods at any depth of it: MarshalJSON, MarshalText and, for a field marked omitzero, " +
		"IsZero (isZeroer, encode.go); UnmarshalJSON and UnmarshalText; and v2's MarshalJSONTo, AppendText and UnmarshalJSONFrom"
	sortReason             = "it orders, or tests the order of, the sort.Interface it is handed through its Len, Less and Swap"
	hashReason             = "an HMAC runs the Write, Sum, Reset, Size and BlockSize of the hash the function hmac.New is handed makes, a function the walk follows as any handed one, so a call of a hash.Hash, which may be an HMAC, runs them too"
	contextPropagateReason = "it ties what it makes to the parent it is handed through propagateCancel (context.go), which runs the parent's Done and Value and, " +
		"where the parent implements context's unexported afterFuncer, its AfterFunc; a deadline runs the parent's Deadline; and the context it answers runs the parent's Deadline, Done, Err and Value"
	contextCancelRuns = "it ends the context it was made with and takes it off its parent (removeChild, context.go), reading the parent through its Done and Value"
	writeStringReason = "it writes with io.WriteString, which runs the writer's WriteString where it has one and its Write otherwise"
	gzipReason        = "it writes what it compresses to the writer the gzip writer was made or reset with"
	varintReason      = "it reads the varint byte by byte from the io.ByteReader it is handed"
	encodeReason      = "it writes what it encodes to the writer it is handed, or that its encoder was made with"
	decodeReason      = "it reads what it decodes from the reader it is handed, or that its decoder was made with"
	fprintReason      = "it writes what it formats to the writer it is handed"
	readReason        = "it reads from the reader it is handed"
	copyReason        = "it copies through the source's WriteTo where it has one, or the destination's ReadFrom where that has one, and the source's Read and the destination's Write otherwise"
	mimeReason        = "it reads a decoded word from the reader its CharsetReader answers"
	regexpReason      = "it matches the runes it reads from the io.RuneReader it is handed"
	controllerReason  = "the controller runs the writer's Unwrap, down to a writer with the method it stands for, and that method"
	reflectNoMethod   = "it reads its argument through reflection and calls no method of it"
	syncMapReason     = "it hashes and compares the key with the runtime's map hash and ==, and keeps the value, calling no method of either"
	scanReason        = "pgx runs on a row's destinations what its scan runs (scanRuns)"
	collectReason     = "it reads the rows it is handed through their Next, Err and Close, and hands each row to the function it is handed, which the walk follows, " +
		"and whose pgx.RowTo functions read it through its Scan, Values, RawValues and FieldDescriptions (rows.go)"
	rowToReason         = "it reads the row it is handed through its Scan, Values, RawValues and FieldDescriptions, and pgx runs on the row's destinations what its scan runs (scanRuns, rows.go)"
	goldmarkLinksReason = "it links the nodes it is handed into the tree through their Parent, PreviousSibling and NextSibling and the setters of those, " +
		"first taking a node out of its old parent with that parent's RemoveChild (ensureIsolated, ast.go)"
	goldmarkAttributeReason = "it keeps the value it is handed among the node's attributes, calling no method of it (ast.go)"
)

// goldmarkLinks are the methods goldmark's tree changes run on the nodes they link; pgxRowsRead and
// pgxRowRead what pgx's row collectors run on the rows they are handed and the row the function
// handed to them reads.
var (
	goldmarkLinks = named("Parent", "SetParent", "PreviousSibling", "SetPreviousSibling", "NextSibling", "SetNextSibling", "RemoveChild")
	pgxRowsRead   = through(reflect.TypeFor[pgx.Rows](), "Close", "Next", "Err", "Scan", "Values", "RawValues", "FieldDescriptions")
	pgxRowRead    = through(reflect.TypeFor[pgx.CollectableRow](), "Scan", "Values", "RawValues", "FieldDescriptions")
)

// runEntry is an entry of methodsRun: the methods a call runs of the values it is handed, and why.
type runEntry struct {
	runs   []runMethod
	reason string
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
	scanRuns = slices.Concat(named("ScanRow"), asserted(reflect.TypeFor[sql.Scanner](), "Scan"), pgtypeScanners,
		named("UnmarshalJSON", "UnmarshalJSONFrom", "UnmarshalText", "UnmarshalXML", "UnmarshalXMLAttr"))
	statementRuns = named("TraceQueryStart", "TraceQueryEnd", "TraceBatchStart", "TraceBatchQuery", "TraceBatchEnd", "TraceCopyFromStart",
		"TraceCopyFromEnd", "TracePrepareStart", "TracePrepareEnd", "TraceConnectStart", "TraceConnectEnd", "TraceAcquireStart", "TraceAcquireEnd",
		"TraceRelease")
	argumentRuns = slices.Concat(named("RewriteQuery"), asserted(reflect.TypeFor[driver.Valuer](), "Value"), pgtypeValuers, named("String"),
		named("MarshalJSON", "MarshalJSONTo", "MarshalText", "AppendText", "MarshalXML", "MarshalXMLAttr"))
)

// pgtypeScanners and pgtypeValuers are pgtype's interfaces whose methods its codecs run on a scan's
// destination and on a statement's argument.
var (
	pgtypeScanners = slices.Concat(
		asserted(reflect.TypeFor[pgtype.BitsScanner](), "ScanBits"), asserted(reflect.TypeFor[pgtype.BoolScanner](), "ScanBool"),
		asserted(reflect.TypeFor[pgtype.BoxScanner](), "ScanBox"), asserted(reflect.TypeFor[pgtype.BytesScanner](), "ScanBytes"),
		asserted(reflect.TypeFor[pgtype.CircleScanner](), "ScanCircle"), asserted(reflect.TypeFor[pgtype.DateScanner](), "ScanDate"),
		asserted(reflect.TypeFor[pgtype.Float64Scanner](), "ScanFloat64"), asserted(reflect.TypeFor[pgtype.HstoreScanner](), "ScanHstore"),
		asserted(reflect.TypeFor[pgtype.NetipPrefixScanner](), "ScanNetipPrefix"), asserted(reflect.TypeFor[pgtype.Int64Scanner](), "ScanInt64"),
		asserted(reflect.TypeFor[pgtype.IntervalScanner](), "ScanInterval"), asserted(reflect.TypeFor[pgtype.LineScanner](), "ScanLine"),
		asserted(reflect.TypeFor[pgtype.LsegScanner](), "ScanLseg"), asserted(reflect.TypeFor[pgtype.NumericScanner](), "ScanNumeric"),
		asserted(reflect.TypeFor[pgtype.PathScanner](), "ScanPath"), asserted(reflect.TypeFor[pgtype.PointScanner](), "ScanPoint"),
		asserted(reflect.TypeFor[pgtype.PolygonScanner](), "ScanPolygon"), asserted(reflect.TypeFor[pgtype.TIDScanner](), "ScanTID"),
		asserted(reflect.TypeFor[pgtype.TSVectorScanner](), "ScanTSVector"), asserted(reflect.TypeFor[pgtype.TextScanner](), "ScanText"),
		asserted(reflect.TypeFor[pgtype.TimeScanner](), "ScanTime"), asserted(reflect.TypeFor[pgtype.TimestampScanner](), "ScanTimestamp"),
		asserted(reflect.TypeFor[pgtype.TimestamptzScanner](), "ScanTimestamptz"), asserted(reflect.TypeFor[pgtype.UUIDScanner](), "ScanUUID"),
		asserted(reflect.TypeFor[pgtype.Uint32Scanner](), "ScanUint32"), asserted(reflect.TypeFor[pgtype.Uint64Scanner](), "ScanUint64"),
		asserted(reflect.TypeFor[pgtype.ArraySetter](), "SetDimensions", "ScanIndex", "ScanIndexType"),
		asserted(reflect.TypeFor[pgtype.CompositeIndexScanner](), "ScanNull", "ScanIndex"),
		asserted(reflect.TypeFor[pgtype.MultirangeSetter](), "ScanNull", "SetLen", "ScanIndex", "ScanIndexType"),
		asserted(reflect.TypeFor[pgtype.RangeScanner](), "ScanNull", "ScanBounds", "SetBoundTypes"),
	)
	pgtypeValuers = slices.Concat(
		asserted(reflect.TypeFor[pgtype.BitsValuer](), "BitsValue"), asserted(reflect.TypeFor[pgtype.BoolValuer](), "BoolValue"),
		asserted(reflect.TypeFor[pgtype.BoxValuer](), "BoxValue"), asserted(reflect.TypeFor[pgtype.BytesValuer](), "BytesValue"),
		asserted(reflect.TypeFor[pgtype.CircleValuer](), "CircleValue"), asserted(reflect.TypeFor[pgtype.DateValuer](), "DateValue"),
		asserted(reflect.TypeFor[pgtype.Float64Valuer](), "Float64Value"), asserted(reflect.TypeFor[pgtype.HstoreValuer](), "HstoreValue"),
		asserted(reflect.TypeFor[pgtype.NetipPrefixValuer](), "NetipPrefixValue"), asserted(reflect.TypeFor[pgtype.Int64Valuer](), "Int64Value"),
		asserted(reflect.TypeFor[pgtype.IntervalValuer](), "IntervalValue"), asserted(reflect.TypeFor[pgtype.LineValuer](), "LineValue"),
		asserted(reflect.TypeFor[pgtype.LsegValuer](), "LsegValue"), asserted(reflect.TypeFor[pgtype.NumericValuer](), "NumericValue"),
		asserted(reflect.TypeFor[pgtype.PathValuer](), "PathValue"), asserted(reflect.TypeFor[pgtype.PointValuer](), "PointValue"),
		asserted(reflect.TypeFor[pgtype.PolygonValuer](), "PolygonValue"), asserted(reflect.TypeFor[pgtype.TIDValuer](), "TIDValue"),
		asserted(reflect.TypeFor[pgtype.TSVectorValuer](), "TSVectorValue"), asserted(reflect.TypeFor[pgtype.TextValuer](), "TextValue"),
		asserted(reflect.TypeFor[pgtype.TimeValuer](), "TimeValue"), asserted(reflect.TypeFor[pgtype.TimestampValuer](), "TimestampValue"),
		asserted(reflect.TypeFor[pgtype.TimestamptzValuer](), "TimestamptzValue"), asserted(reflect.TypeFor[pgtype.UUIDValuer](), "UUIDValue"),
		asserted(reflect.TypeFor[pgtype.Uint32Valuer](), "Uint32Value"), asserted(reflect.TypeFor[pgtype.Uint64Valuer](), "Uint64Value"),
		asserted(reflect.TypeFor[pgtype.ArrayGetter](), "Dimensions", "Index", "IndexType"),
		asserted(reflect.TypeFor[pgtype.CompositeIndexGetter](), "IsNull", "Index"),
		asserted(reflect.TypeFor[pgtype.MultirangeGetter](), "IsNull", "Len", "Index", "IndexType"),
		asserted(reflect.TypeFor[pgtype.RangeValuer](), "IsNull", "BoundTypes", "Bounds"),
	)
)

var (
	jsonEncoding   = named("MarshalJSON", "MarshalJSONTo", "MarshalText", "AppendText", "IsZero")
	jsonDecoding   = named("UnmarshalJSON", "UnmarshalJSONFrom", "UnmarshalText")
	jsonMethods    = slices.Concat(jsonEncoding, jsonDecoding)
	errorsMethods  = named("Is", "As", "Unwrap")
	hashMethods    = slices.Concat(ioWrite, through(reflect.TypeFor[hash.Hash](), "Sum", "Reset", "Size", "BlockSize"))
	sortMethods    = named("Len", "Less", "Swap")
	contextMethods = through(reflect.TypeFor[context.Context](), "Deadline", "Done", "Err", "Value")
	// contextPropagates adds the AfterFunc propagateCancel runs through afterFuncer, which package
	// context does not export, so it is run through an interface of its signature alone.
	contextPropagates = slices.Concat(contextMethods, []runMethod{shaped(reflect.TypeFor[func(func()) func() bool](), "AfterFunc")})
	slogHandler       = through(reflect.TypeFor[slog.Handler](), "Enabled", "Handle", "WithAttrs", "WithGroup")
	ioRead            = through(reflect.TypeFor[io.Reader](), "Read")
	ioWrite           = through(reflect.TypeFor[io.Writer](), "Write")
	ioWriteString     = through(reflect.TypeFor[io.StringWriter](), "WriteString")
	ioReadFrom        = through(reflect.TypeFor[io.ReaderFrom](), "ReadFrom")
	ioWriteTo         = through(reflect.TypeFor[io.WriterTo](), "WriteTo")
	ioReadByte        = through(reflect.TypeFor[io.ByteReader](), "ReadByte")
	ioReadRune        = through(reflect.TypeFor[io.RuneReader](), "ReadRune")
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

// runSpec is an interface through which a call runs a method, as the census is built with it, so
// the compiler resolves its package and its name: one its package declares (t); where the package
// tests the value against an interface it does not export, the method of its type t whose
// signature that interface's one shares (method), as an interface of that method alone; or, where
// no type of the package declares such a method, the interface of that method alone with the
// signature t, a func type of no name (shaped). The zero runSpec names none.
type runSpec struct {
	t      reflect.Type
	method string
}

func (spec runSpec) path() string { return spec.t.PkgPath() }

func (spec runSpec) typ() string { return spec.t.Name() }

// shape reports whether spec is an interface of one method of the signature t.
func (spec runSpec) shape() bool {
	return spec.t != nil && spec.t.Kind() == reflect.Func && spec.t.Name() == ""
}

func (spec runSpec) String() string {
	switch {
	case spec.t == nil:
		return "no type"
	case spec.shape():
		return "an interface of " + spec.t.String()
	}
	name := spec.path() + "." + spec.typ()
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

// through is each of names, run through the interface t.
func through(t reflect.Type, names ...string) []runMethod {
	methods := make([]runMethod, 0, len(names))
	for _, name := range names {
		methods = append(methods, runMethod{name: name, in: runSpec{t: t}})
	}
	return methods
}

// alone is name, run through the interface of the one method of the type t whose signature it
// shares.
func alone(t reflect.Type, method, name string) runMethod {
	return runMethod{name: name, in: runSpec{t: t, method: method}}
}

// shaped is name, run through the interface of that method alone with the signature t.
func shaped(t reflect.Type, name string) runMethod {
	return runMethod{name: name, in: runSpec{t: t}}
}

// asserted is each of names, run on a value handed as any that implements the interface t.
func asserted(t reflect.Type, names ...string) []runMethod {
	methods := through(t, names...)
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
// whose type the census reads only from conversions: a call outside the module runs it on a value
// it is handed (runHanded, runList), or a call of an interface's method dispatches to it.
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
	// walk entered (runList), and "handed <call>" for each call whose item runHanded made beneath an
	// entry of Census.ValueMethods; through the interface of each runMethod of a runSpec the walk
	// resolved as it started (resolveRuns), and runFaults the fault of each it could not; and
	// scanned what Postgres's scanner reads of each text the walk judged (readSQL).
	ran       map[string]bool
	through   map[runMethod]types.Type
	runFaults []finding
	scanned   map[string]sqlRead
	// valueMet is each entry of Census.ValueMethods the walk reached through a value, which it
	// passes there.
	valueMet map[string]bool
	// handed is each method of a type of the module, "<type key>.<method>", the walk entered as one
	// a call outside the module runs of a value it is handed (runHanded); converted each type of
	// the module a declaration of the production closure converts to an interface or gives as a
	// type argument, the types a value handed as an interface can have; and names the method names
	// of each such type, once read (methodNames).
	handed    map[string]bool
	converted []string
	names     map[string]map[string]bool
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
		valueMet: map[string]bool{}, handed: map[string]bool{}, converted: c.convertedTypes(), names: map[string]map[string]bool{},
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
