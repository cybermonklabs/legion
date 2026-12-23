package capabilitycensus

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/binary"
	"hash"
	"io"
	"log/slog"
	"net/http"
	"reflect"
	"slices"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
)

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
	"encoding/json":    {runs: jsonMethods, reason: jsonReason},
	"encoding/json/v2": {runs: jsonMethods, reason: jsonReason},
	"errors":           {runs: errorsMethods, reason: "Is and As run the Is, As and Unwrap of each error of the chain they are handed, Unwrap runs its error's Unwrap, and New and Join run no method of theirs"},
	"fmt": {runs: named("Error", "String", "Format", "GoString"), arguments: true,
		reason: "its formatting runs the Format, the GoString for %#v, and the Error or String of each value it formats (handleMethods, print.go)"},
	"log/slog": {runs: slices.Concat(named("LogValue", "Error", "String", "Format", "GoString"), jsonEncoding, ioWrite, slogHandler),
		reason: "a logger runs its handler's Enabled, Handle, WithAttrs and WithGroup, and its handlers resolve a value's LogValue, format a value as fmt formats it or as json encodes it, and write what they format to their writer"},
	"sort.Sort":     {runs: sortMethods, reason: sortReason},
	"sort.Stable":   {runs: sortMethods, reason: sortReason},
	"sort.IsSorted": {runs: sortMethods, reason: sortReason},
	"sort": {reason: "Slice, SliceStable and SliceIsSorted swap the slice they are handed through reflection and compare with the function they are handed, which the walk follows, " +
		"Reverse wraps its sort.Interface, and Sort, Stable and IsSorted run that interface's methods (their own entries)"},
	"slices":          {reason: "its functions compare elements with == or cmp's ordering and call only the functions they are handed, which the walk follows: no constraint of theirs holds a method"},
	"maps":            {reason: "its functions compare, copy and delete keys and values with == and assignment and call only the functions they are handed, which the walk follows"},
	"cmp":             {reason: "Compare, Less and Or compare with <, == and !=, and cmp.Ordered holds no method"},
	"crypto/hmac.New": {runs: hashMethods, reason: hashReason},
	"hash.Hash":       {runs: hashMethods, reason: hashReason},

	"context.WithCancel":        {runs: contextPropagates, reason: contextPropagateReason},
	"context.WithCancelCause":   {runs: contextPropagates, reason: contextPropagateReason},
	"context.WithTimeout":       {runs: contextPropagates, reason: contextPropagateReason},
	"context.WithDeadline":      {runs: contextPropagates, reason: contextPropagateReason},
	"context.WithTimeoutCause":  {runs: contextPropagates, reason: contextPropagateReason},
	"context.WithDeadlineCause": {runs: contextPropagates, reason: contextPropagateReason},
	"context.AfterFunc":         {runs: contextPropagates, reason: contextPropagateReason},
	"context.WithValue": {runs: contextMethods, reason: "it wraps the parent it is handed, comparing the key with ==, and the context it answers runs the parent's Deadline, Done, Err and Value, " +
		"and a String of the key and the value only where something formats it, as fmt does"},
	"context.WithoutCancel":   {runs: contextMethods, reason: "the context it answers runs the Value of the parent it wraps"},
	"context.Cause":           {runs: contextMethods, reason: "it reads the context it is handed through its Value and its Err"},
	"context.CancelFunc":      {runs: contextMethods, reason: contextCancelRuns},
	"context.CancelCauseFunc": {runs: contextMethods, reason: contextCancelRuns},
	"context.Context":         {reason: "a context of the standard library compares the key its Value is handed with ==; the method of a context of the module the walk enters at the call (implementations)"},

	"bytes.Buffer.ReadFrom":        {runs: ioRead, reason: "it reads the reader it is handed into the buffer until io.EOF"},
	"bytes.Buffer.WriteTo":         {runs: ioWrite, reason: "it writes the buffer's bytes to the writer it is handed"},
	"bytes.Reader.WriteTo":         {runs: ioWrite, reason: "it writes the reader's bytes to the writer it is handed"},
	"strings.Reader.WriteTo":       {runs: slices.Concat(ioWrite, ioWriteString), reason: writeStringReason},
	"strings.Replacer.WriteString": {runs: slices.Concat(ioWrite, ioWriteString), reason: writeStringReason},
	"strings.Replacer.Replace": {reason: "it replaces through the replacer its first use builds of the pairs it was made with (Replacer.build, replace.go), a value of package " +
		"strings, calling no method of the module's"},
	"compress/gzip.Writer.Write":   {runs: ioWrite, reason: gzipReason},
	"compress/gzip.Writer.Flush":   {runs: ioWrite, reason: gzipReason},
	"compress/gzip.Writer.Close":   {runs: ioWrite, reason: gzipReason},
	"compress/gzip.Writer.Reset":   {reason: "it keeps the writer it is handed for the gzip writer's Write, Flush and Close, and writes nothing to it (init, gzip.go)"},
	"compress/gzip.NewWriterLevel": {reason: "it keeps the writer it is handed for the gzip writer's Write, Flush and Close, and writes nothing to it (NewWriterLevel, init, gzip.go)"},
	"compress/flate.NewWriter":     {reason: "it keeps the writer it is handed for the compressor's Write, Flush and Close, and writes nothing to it (NewWriter, compressor.init, deflate.go)"},
	"encoding/binary.Read": {runs: slices.Concat(ioRead, through(reflect.TypeFor[binary.ByteOrder](), "Uint16", "Uint32", "Uint64")),
		reason: "it reads what it decodes from the reader it is handed with io.ReadFull, and decodes it with the Uint16, Uint32 and Uint64 of the ByteOrder it is handed (decodeFast, decoder)"},
	"encoding/binary.Write": {runs: slices.Concat(ioWrite, through(reflect.TypeFor[binary.ByteOrder](), "PutUint16", "PutUint32", "PutUint64")),
		reason: "it encodes with the PutUint16, PutUint32 and PutUint64 of the ByteOrder it is handed (encodeFast, encoder), and writes what it encodes to the writer it is handed"},
	"encoding/binary.ReadUvarint":                 {runs: ioReadByte, reason: varintReason},
	"encoding/binary.ReadVarint":                  {runs: ioReadByte, reason: varintReason},
	"encoding/json.Encoder.Encode":                {runs: ioWrite, reason: encodeReason},
	"encoding/json.Decoder.Decode":                {runs: ioRead, reason: decodeReason},
	"encoding/json.Decoder.Token":                 {runs: ioRead, reason: decodeReason},
	"encoding/json.Decoder.More":                  {runs: ioRead, reason: decodeReason},
	"encoding/json/v2.MarshalWrite":               {runs: ioWrite, reason: encodeReason},
	"encoding/json/v2.MarshalEncode":              {runs: ioWrite, reason: encodeReason},
	"encoding/json/v2.UnmarshalRead":              {runs: ioRead, reason: decodeReason},
	"encoding/json/v2.UnmarshalDecode":            {runs: ioRead, reason: decodeReason},
	"encoding/json/jsontext.Encoder.WriteToken":   {runs: ioWrite, reason: encodeReason},
	"encoding/json/jsontext.Encoder.WriteValue":   {runs: ioWrite, reason: encodeReason},
	"encoding/json/jsontext.Decoder.ReadToken":    {runs: ioRead, reason: decodeReason},
	"encoding/json/jsontext.Decoder.ReadValue":    {runs: ioRead, reason: decodeReason},
	"encoding/json/jsontext.Decoder.PeekKind":     {runs: ioRead, reason: decodeReason},
	"encoding/json/jsontext.Decoder.SkipValue":    {runs: ioRead, reason: decodeReason},
	"encoding/json/jsontext.Decoder.Reset":        {reason: "it keeps the reader it is handed for the decoder's reads, which their entries run, and reads nothing (decode.go)"},
	"encoding/json/jsontext.Decoder.InputOffset":  {reason: jsontextStateReason},
	"encoding/json/jsontext.Decoder.StackDepth":   {reason: jsontextStateReason},
	"encoding/json/jsontext.Decoder.StackPointer": {reason: jsontextStateReason},
	"encoding/json/jsontext.Token.Kind":           {reason: jsontextStateReason},
	"encoding/json/jsontext.Token.String":         {reason: jsontextStateReason},
	"fmt.Fprint":                                  {runs: ioWrite, reason: fprintReason},
	"fmt.Fprintf":                                 {runs: ioWrite, reason: fprintReason},
	"fmt.Fprintln":                                {runs: ioWrite, reason: fprintReason},
	"io.ReadAll":                                  {runs: ioRead, reason: readReason},
	"io.ReadFull":                                 {runs: ioRead, reason: readReason},
	"io.ReadAtLeast":                              {runs: ioRead, reason: readReason},
	"io.Copy":                                     {runs: slices.Concat(ioRead, ioWrite, ioReadFrom, ioWriteTo), reason: copyReason},
	"io.CopyBuffer":                               {runs: slices.Concat(ioRead, ioWrite, ioReadFrom, ioWriteTo), reason: copyReason},
	"io.CopyN": {runs: slices.Concat(ioRead, ioWrite, ioReadFrom), reason: "it copies through io.Copy from an io.LimitReader over the reader it is handed, which runs the reader's Read, " +
		"and the writer's ReadFrom where it has one and its Write otherwise"},
	"io.Reader":                             {runs: ioRead, reason: "a call of a reader's Read runs the Read of the value it holds"},
	"io.Writer":                             {runs: ioWrite, reason: "a call of a writer's Write runs the Write of the value it holds"},
	"io.TeeReader":                          {runs: slices.Concat(ioRead, ioWrite), reason: "it keeps a reader and a writer, and a read of what it answers runs the reader's Read and the writer's Write"},
	"io.LimitReader":                        {runs: ioRead, reason: "it keeps the reader it is handed, and a read of what it answers runs the reader's Read"},
	"mime.WordDecoder.Decode":               {runs: ioRead, reason: mimeReason},
	"mime.WordDecoder.DecodeHeader":         {runs: ioRead, reason: mimeReason},
	"regexp.MatchReader":                    {runs: ioReadRune, reason: regexpReason},
	"regexp.Regexp.MatchReader":             {runs: ioReadRune, reason: regexpReason},
	"regexp.Regexp.FindReaderIndex":         {runs: ioReadRune, reason: regexpReason},
	"regexp.Regexp.FindReaderSubmatchIndex": {runs: ioReadRune, reason: regexpReason},

	"net/http.NewResponseController": {reason: "it keeps the writer it is handed for the controller's methods, each of which has its own entry"},
	"net/http.ResponseController.SetReadDeadline": {runs: []runMethod{{name: "Unwrap"}, alone(reflect.TypeFor[http.ResponseController](), "SetReadDeadline", "SetReadDeadline")},
		reason: controllerReason},
	"net/http.ResponseController.SetWriteDeadline": {runs: []runMethod{{name: "Unwrap"}, alone(reflect.TypeFor[http.ResponseController](), "SetWriteDeadline", "SetWriteDeadline")},
		reason: controllerReason},
	"net/http.ResponseController.Flush": {runs: slices.Concat(named("Unwrap"), []runMethod{alone(reflect.TypeFor[http.ResponseController](), "Flush", "FlushError")},
		through(reflect.TypeFor[http.Flusher](), "Flush")), reason: controllerReason + ", FlushError or Flush for its Flush"},
	"net/http.ResponseController.Hijack": {runs: slices.Concat(named("Unwrap"), through(reflect.TypeFor[http.Hijacker](), "Hijack")), reason: controllerReason},
	"net/http.ResponseController.EnableFullDuplex": {runs: []runMethod{{name: "Unwrap"}, alone(reflect.TypeFor[http.ResponseController](), "EnableFullDuplex", "EnableFullDuplex")},
		reason: controllerReason},

	"reflect.DeepEqual":    {reason: reflectNoMethod},
	"reflect.ValueOf":      {reason: reflectNoMethod},
	"reflect.TypeOf":       {reason: reflectNoMethod},
	"sync.Map.Load":        {reason: syncMapReason},
	"sync.Map.LoadOrStore": {reason: syncMapReason},
	"sync.Pool.Get": {field: "sync.Pool.New", reason: "it answers a value Put kept, or, where the pool keeps none and its New is not nil, calls New and answers " +
		"what New answers, calling no method of either (Pool.Get, pool.go)"},
	"sync.Pool.Put":                 {reason: "it keeps the value it is handed for a later Get, calling no method of it (pool.go)"},
	"sync/atomic.Pointer.Store":     {reason: "it stores the pointer it is handed atomically and calls no method of what it points to"},
	"sync/atomic.Pointer.Load":      {reason: "it loads the pointer atomically and calls no method of what it points to (type.go)"},
	"net/http.Request.WithContext":  {reason: "it copies the request with the context it is handed, calling no method of the context or of a value the request holds"},
	"net/http.Request.Context":      {reason: "it answers the request's context, or context.Background where it holds none (request.go)"},
	"net/http.Request.Cookie":       {reason: requestHeaderReason},
	"net/http.Request.UserAgent":    {reason: requestHeaderReason},
	"net/http.Request.SetBasicAuth": {reason: requestHeaderReason},
	"net/http.Request.PathValue":    {reason: "it reads the wildcard the request's pattern matched, or the value SetPathValue gave (request.go)"},
	"io.ReaderFrom": {runs: slices.Concat(ioRead, ioWriteTo), reason: "the ReadFrom of a writer of the standard library, net/http's response and the connection beneath it, copies the reader " +
		"through io.CopyBuffer, which runs its WriteTo or its Read (response.ReadFrom, server.go); a ReadFrom of the module the walk enters at the call"},

	// Calls of other modules Census.ThirdParty names, read against the version its entry gives.
	"github.com/go-jose/go-jose/v4.JSONWebSignature.Verify": {runs: named("VerifyPayload"),
		reason: "it picks a verifier by the key's type, and runs the VerifyPayload of a key that implements jose.OpaqueVerifier (newVerifier, signing.go)"},
	"github.com/coreos/go-oidc/v3/oidc.IDToken.Claims":  {runs: jsonDecoding, reason: "it decodes the token's claims into its argument with json.Unmarshal (oidc.go)"},
	"github.com/coreos/go-oidc/v3/oidc.Provider.Claims": {runs: jsonDecoding, reason: "it decodes the discovery document into its argument with json.Unmarshal (oidc.go)"},
	"github.com/coreos/go-oidc/v3/oidc.IDTokenVerifier.Verify": {runs: contextMethods,
		reason: "it hands the context to the key set's VerifySignature, which its entry of Census.ThirdParty follows, and reads it for the HTTP client a remote key set fetches with (verify.go, oidc.go)"},
	"github.com/coreos/go-oidc/v3/oidc.NewProvider": {runs: contextMethods, reason: "it reads the context for its HTTP client and its issuer, and fetches the discovery document under it (oidc.go)"},
	"github.com/coreos/go-oidc/v3/oidc.NewVerifier": {reason: "it keeps the key set it is handed for the verifier's Verify, whose entry of Census.ThirdParty follows its VerifySignature (verify.go)"},
	"authelia.com/provider/oauth2.ErrorToRFC6749Error": {runs: slices.Concat(errorsMethods, named("Error")),
		reason: "it matches the error it is handed with errors.As, which runs each error's As and Unwrap, and keeps its Error (errors.go)"},
	"github.com/google/uuid.Must":                {reason: "it panics with the error it is handed where that is not nil, and answers the id otherwise (uuid.go)"},
	"github.com/google/uuid.NewRandomFromReader": {runs: ioRead, reason: "it reads sixteen bytes from the reader it is handed with io.ReadFull (version4.go)"},
	pgxModule + ".Conn.Close":                    {runs: contextMethods, reason: "it closes the connection under the context it is handed (conn.go)"},
	"github.com/coreos/go-oidc/v3/oidc.Provider.Endpoint": {reason: "it answers the authorization, device and token URLs the provider holds, calling no method of " +
		"its HTTP client or key set (oidc.go)"},
	pgxModule + ".Conn.PgConn":              {reason: "it answers the low-level connection the connection holds (conn.go)"},
	pgxModule + ".Conn.IsClosed":            {reason: "it reads whether the low-level connection is closed (conn.go, pgconn.go)"},
	pgxModule + "/pgconn.PgConn.IsBusy":     {reason: pgconnStateReason},
	pgxModule + "/pgconn.PgConn.TxStatus":   {reason: pgconnStateReason},
	pgxModule + "/pgconn.PgConn.CustomData": {reason: "it answers the map of custom data the connection holds, calling no method of a value in it (pgconn.go)"},
	pgxModule + ".QueuedQuery.Exec":         {reason: queuedQueryReason},
	pgxModule + ".QueuedQuery.Query":        {reason: queuedQueryReason},
	pgxModule + ".QueuedQuery.QueryRow":     {reason: queuedQueryReason},
	pgxModule + ".Batch.Len":                {reason: "it counts the queries the batch queued (batch.go)"},
	"golang.org/x/text/cases.Upper":         {reason: casesBuildReason},
	"golang.org/x/text/cases.Lower":         {reason: casesBuildReason},
	"golang.org/x/text/cases.Caser.String": {reason: "it maps its argument through the transformer Upper, Lower or Fold made of package cases' own casers " +
		"(transform.String, cases.go, map.go), calling no method of the module's"},
	"golang.org/x/oauth2.Token.Extra": {reason: "it reads its key from the raw response the token holds, a map[string]any or url.Values oauth2 decoded, calling no method of " +
		"a value in it (token.go)"},
	"golang.org/x/sync/singleflight.Group.Do":                 {reason: singleflightReason},
	"golang.org/x/sync/singleflight.Group.DoChan":             {reason: singleflightReason},
	"github.com/reearth/ygo/awareness.Awareness.EncodeUpdate": {runs: jsonEncoding, reason: "it encodes each client's state, a map[string]any, with json.Marshal (awareness.go)"},
	"github.com/reearth/ygo/awareness.Awareness.GetStates":    {reason: "it copies the map of the clients' states, calling no method of a value in it (awareness.go)"},
	"authelia.com/provider/oauth2/handler/rfc9449.DefaultStrategy.ValidateResourceAccess": {
		reason: "it hands the context only to its configuration's and its storage's methods, which its entry of Census.ThirdParty follows (resource.go, strategy.go)"},
	goldmarkModule + "/ast.Node.InsertAfter":      {runs: goldmarkLinks, reason: goldmarkLinksReason},
	goldmarkModule + "/ast.Node.InsertBefore":     {runs: goldmarkLinks, reason: goldmarkLinksReason},
	goldmarkModule + "/ast.Node.RemoveChild":      {runs: goldmarkLinks, reason: goldmarkLinksReason},
	goldmarkModule + "/ast.Node.ReplaceChild":     {runs: goldmarkLinks, reason: goldmarkLinksReason},
	goldmarkModule + "/ast.BaseNode.RemoveChild":  {runs: goldmarkLinks, reason: goldmarkLinksReason},
	goldmarkModule + "/ast.Node.SetAttribute":     {reason: goldmarkAttributeReason},
	goldmarkModule + "/ast.BaseNode.SetAttribute": {reason: goldmarkAttributeReason},
	goldmarkModule + "/ast.Walk": {runs: named("FirstChild", "NextSibling"),
		reason: "it visits the node it is handed and its descendants through their FirstChild and NextSibling, calling the walker it is handed, which the walk follows, on each (walkHelper, ast.go)"},
	goldmarkModule + "/parser.Context.Set":           {reason: "it keeps the value it is handed in the context's map, calling no method of it (parser.go)"},
	goldmarkModule + "/ast.BaseNode.FirstChild":      {reason: goldmarkFieldReason},
	goldmarkModule + "/ast.BaseNode.LastChild":       {reason: goldmarkFieldReason},
	goldmarkModule + "/ast.BaseNode.Parent":          {reason: goldmarkFieldReason},
	goldmarkModule + "/ast.BaseNode.NextSibling":     {reason: goldmarkFieldReason},
	goldmarkModule + "/ast.BaseNode.PreviousSibling": {reason: goldmarkFieldReason},
	goldmarkModule + "/ast.BaseNode.ChildCount":      {reason: goldmarkFieldReason},
	goldmarkModule + "/ast.BaseNode.Pos":             {reason: goldmarkFieldReason},
	goldmarkModule + "/ast.BaseNode.SetPos":          {reason: goldmarkFieldReason},
	goldmarkModule + "/ast.BaseNode.Attribute":       {reason: goldmarkFieldReason},
	goldmarkModule + "/ast.BaseNode.AttributeString": {reason: goldmarkFieldReason},
	goldmarkModule + "/ast.BaseBlock.Lines":          {reason: goldmarkFieldReason},
	goldmarkModule + "/ast.AutoLink.Label":           {reason: goldmarkFieldReason},
	goldmarkModule + "/ast.FencedCodeBlock.Language": {reason: goldmarkFieldReason},
	goldmarkModule + "/ast.HTMLBlock.HasClosure":     {reason: goldmarkFieldReason},
	goldmarkModule + "/ast.List.IsOrdered":           {reason: goldmarkFieldReason},
	goldmarkModule + "/ast.Text.HardLineBreak":       {reason: goldmarkFieldReason},
	goldmarkModule + "/ast.Text.SoftLineBreak":       {reason: goldmarkFieldReason},
	goldmarkModule + "/ast.Text.IsRaw":               {reason: goldmarkFieldReason},
	goldmarkModule + "/ast.Text.Value":               {reason: goldmarkFieldReason},

	"net/http.Request.Clone": {reason: "it copies the request with the context it is handed, calling no method of the context or of a value the request holds"},
	"container/list":         {reason: "a List keeps the values it is handed and calls no method of them"},

	pgxModule + ".CollectRows":          {runs: pgxRowsRead, reason: collectReason},
	pgxModule + ".CollectOneRow":        {runs: pgxRowsRead, reason: collectReason},
	pgxModule + ".CollectExactlyOneRow": {runs: pgxRowsRead, reason: collectReason},
	pgxModule + ".AppendRows":           {runs: pgxRowsRead, reason: collectReason},
	pgxModule + ".ForEachRow": {runs: slices.Concat(scanRuns, through(reflect.TypeFor[pgx.Rows](), "Close", "Next", "Scan", "Err", "CommandTag")),
		reason: "it reads the rows it is handed through their Next, Scan, Err, CommandTag and Close, scanning each into the destinations it is handed (scanRuns, rows.go)"},
	pgxModule + ".Rows.Scan":                  {runs: scanRuns, reason: scanReason},
	pgxModule + ".Row.Scan":                   {runs: scanRuns, reason: scanReason},
	pgxModule + ".CollectableRow.Scan":        {runs: scanRuns, reason: scanReason},
	pgxModule + ".RowTo":                      {runs: slices.Concat(scanRuns, pgxRowRead), reason: rowToReason},
	pgxModule + ".RowToAddrOf":                {runs: slices.Concat(scanRuns, pgxRowRead), reason: rowToReason},
	pgxModule + ".RowToStructByName":          {runs: slices.Concat(scanRuns, pgxRowRead), reason: rowToReason},
	pgxModule + ".RowToStructByNameLax":       {runs: slices.Concat(scanRuns, pgxRowRead), reason: rowToReason},
	pgxModule + ".RowToStructByPos":           {runs: slices.Concat(scanRuns, pgxRowRead), reason: rowToReason},
	pgxModule + ".RowToAddrOfStructByName":    {runs: slices.Concat(scanRuns, pgxRowRead), reason: rowToReason},
	pgxModule + ".RowToAddrOfStructByNameLax": {runs: slices.Concat(scanRuns, pgxRowRead), reason: rowToReason},
	pgxModule + ".RowToAddrOfStructByPos":     {runs: slices.Concat(scanRuns, pgxRowRead), reason: rowToReason},
	pgxModule + "/pgtype.Map.PlanScan": {reason: "it picks a plan by the target's type through type assertions and reflection, the map's codecs' PlanScan and " +
		"its wrap functions, all pgtype's own, and calls no method of the target (pgtype.go planScan)"},
	pgxModule + "/pgtype.ScanPlan.Scan": {runs: scanRuns, reason: "a plan of pgtype's own codecs decodes the field into the target it is handed as a row's " +
		"scan does (scanRuns)"},
	pgxModule + "/pgtype.NewCompositeBinaryScanner":         {reason: pgtypeCompositeReads},
	pgxModule + "/pgtype.CompositeBinaryScanner.FieldCount": {reason: pgtypeCompositeReads},
	pgxModule + "/pgtype.CompositeBinaryScanner.Next":       {reason: pgtypeCompositeReads},
	pgxModule + "/pgtype.CompositeBinaryScanner.OID":        {reason: pgtypeCompositeReads},
	pgxModule + "/pgtype.CompositeBinaryScanner.Bytes":      {reason: pgtypeCompositeReads},
	pgxModule + "/pgtype.CompositeBinaryScanner.Err":        {reason: pgtypeCompositeReads},
	pgxModule + "/pgconn.SafeToRetry": {runs: slices.Concat(errorsMethods, named("SafeToRetry")),
		reason: "it matches the error it is handed with errors.As, which runs each error's As and Unwrap, and runs the match's SafeToRetry"},
	pgxModule + "/pgconn.Timeout": {runs: errorsMethods, reason: "it matches the error it is handed with errors.Is and errors.As, which run each error's Is, As and Unwrap"},
}

// The reasons of methodsRun's entries that more than one entry gives.
const (
	jsonReason = "json's encoding and decoding run a value's own encoding methods at any depth of it: MarshalJSON, MarshalText and, for a field marked omitzero, " +
		"IsZero (isZeroer, encode.go); UnmarshalJSON and UnmarshalText; and v2's MarshalJSONTo, AppendText and UnmarshalJSONFrom"
	sortReason             = "it orders, or tests the order of, the sort.Interface it is handed through its Len, Less and Swap"
	hashReason             = "an HMAC runs the Write, Sum, Reset, Size and BlockSize of the hash the function hmac.New is handed makes, a function the walk follows as any handed one, so a call of a hash.Hash, which may be an HMAC, runs them too"
	contextPropagateReason = "it ties what it makes to the parent it is handed through propagateCancel (context.go), which runs the parent's Done and Value and, " +
		"where the parent implements context's unexported afterFuncer, its AfterFunc; a deadline runs the parent's Deadline; and the context it answers runs the parent's Deadline, Done, Err and Value"
	contextCancelRuns   = "it ends the context it was made with and takes it off its parent (removeChild, context.go), reading the parent through its Done and Value"
	writeStringReason   = "it writes with io.WriteString, which runs the writer's WriteString where it has one and its Write otherwise"
	gzipReason          = "it writes what it compresses to the writer the gzip writer was made or reset with"
	varintReason        = "it reads the varint byte by byte from the io.ByteReader it is handed"
	encodeReason        = "it writes what it encodes to the writer it is handed, or that its encoder was made with"
	decodeReason        = "it reads what it decodes from the reader it is handed, or that its decoder was made with"
	fprintReason        = "it writes what it formats to the writer it is handed"
	readReason          = "it reads from the reader it is handed"
	copyReason          = "it copies through the source's WriteTo where it has one, or the destination's ReadFrom where that has one, and the source's Read and the destination's Write otherwise"
	mimeReason          = "it reads a decoded word from the reader its CharsetReader answers"
	regexpReason        = "it matches the runes it reads from the io.RuneReader it is handed"
	controllerReason    = "the controller runs the writer's Unwrap, down to a writer with the method it stands for, and that method"
	reflectNoMethod     = "it reads its argument through reflection and calls no method of it"
	requestHeaderReason = "it reads or sets a header of the request's Header, a map (request.go, cookie.go)"
	jsontextStateReason = "it reads the decoder's own state or the token's bytes, calling no method of the reader the decoder reads (decode.go, token.go)"
	pgconnStateReason   = "it reads the connection's status (pgconn.go)"
	queuedQueryReason   = "it sets the function the batch's results run on the queued statement's result, which wraps the function it is handed, which the walk follows, " +
		"and calls no method of the queued arguments, which pgx encodes as the batch is sent (argumentRuns, batch.go)"
	casesBuildReason = "it builds a caser of package cases' own tables for the tag's language, whose full form is a value of x/text's language package " +
		"(compact.Tag, language.go), calling no method of the module's (cases.go, map.go)"
	singleflightReason  = "it runs the function it is handed, which the walk follows, and hands back what it answers, calling no method of it (singleflight.go)"
	goldmarkFieldReason = "it reads or sets a field of the node, calling no method of a node or a value the node holds (ast.go, block.go, inline.go)"
	syncMapReason       = "it hashes and compares the key with the runtime's map hash and ==, and keeps the value, calling no method of either"
	scanReason          = "pgx runs on a row's destinations what its scan runs (scanRuns)"
	collectReason       = "it reads the rows it is handed through their Next, Err and Close, and hands each row to the function it is handed, which the walk follows, " +
		"and whose pgx.RowTo functions read it through its Scan, Values, RawValues and FieldDescriptions (rows.go)"
	rowToReason         = "it reads the row it is handed through its Scan, Values, RawValues and FieldDescriptions, and pgx runs on the row's destinations what its scan runs (scanRuns, rows.go)"
	goldmarkLinksReason = "it links the nodes it is handed into the tree through their Parent, PreviousSibling and NextSibling and the setters of those, " +
		"first taking a node out of its old parent with that parent's RemoveChild (ensureIsolated, ast.go)"
	pgtypeCompositeReads = "it reads the composite's binary buffer through pgio's reader, its field count and each field's OID and bytes, " +
		"or answers what it read, and calls no method of the *Map it keeps nor of any value (composite.go)"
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
// arguments marks a function that runs them of the values it is handed as arguments alone, as fmt
// formats each value it is handed: a call whose every entry marks it runs them only where an
// argument can hold a value of the module (argumentsOnly). field is a func-typed field of the
// call's receiver whose func the call runs, by the key the program names a field by
// ("sync.Pool.New"), which the walk follows into each func the module stores there (runStored).
type runEntry struct {
	runs      []runMethod
	reason    string
	arguments bool
	field     string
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
