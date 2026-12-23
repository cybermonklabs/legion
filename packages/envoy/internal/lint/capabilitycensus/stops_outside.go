package capabilitycensus

import (
	"maps"
)

// The census's tables of calls outside the module and of the sink: the callbacks code outside the
// module calls (Callbacks), the calls that compute only their result (ResultOnly, ThirdParty), the
// methods reached only through a value (ValueMethods), and how a status, a not-found and an error
// a writer maps are read (StatusAnswerers, StatusReaders, NoStatus, NotFoundReads, Mappings,
// ServeHTTP).

// callbacks are the func parameters functions outside the module hand the callbacks module calls
// pass them (Census.Callbacks).
var callbacks = map[string]Callback{
	"github.com/reearth/ygo/provider/websocket.Server.Apply": {Arg: 2, Param: 1,
		Runs: []string{
			"the function literal #5 in docs.Service.onLoadDocument",
			"the function literal #6 in docs.Service.onLoadDocument",
			"docs.servicePersistenceAdapter.StoreUpdateStored", "docs.servicePersistenceAdapter.StoreUpdateContext",
			"docs.servicePersistenceAdapter.StoreUpdate",
		},
		Code: map[string]string{
			"the function literal #5 in docs.Service.onLoadDocument": "6d229accb2b28f4a",
			"the function literal #6 in docs.Service.onLoadDocument": "9e70e2c6d7476861",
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
	"context.WithValue":                contextDerivedReason,
	"context.WithCancel":               contextDerivedReason,
	"context.WithCancelCause":          contextDerivedReason,
	"context.WithoutCancel":            contextDerivedReason,
	"context.WithTimeout":              contextDerivedReason,
	"context.WithDeadline":             contextDerivedReason,
	"context.WithTimeoutCause":         contextDerivedReason,
	"context.WithDeadlineCause":        contextDerivedReason,
	"context.Cause":                    "it answers the cause of the context's end, which it reads through the context's Value and Err, which the walk enters (methodsRun)",
	"context.Context":                  "its methods answer the context's deadline, end, error and values",
	"context.CancelFunc":               contextCancelReason,
	"context.CancelCauseFunc":          contextCancelReason,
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
	"time.ParseInLocation":             "it parses its argument in the location it is handed",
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
	"compress/flate.NewWriter":          "it builds a compressor in memory that keeps the writer it is handed and writes nothing to it (compressor.init, deflate.go)",
	"compress/gzip.NewWriterLevel":      "it builds a gzip writer in memory that keeps the writer it is handed and writes nothing to it (Writer.init, gzip.go)",
	"crypto/hmac.New":                   "it builds a keyed hash in memory",
	"crypto/hmac.Equal":                 "it compares two MACs in constant time",
	"crypto/cipher.AEAD.Open":           "it decrypts and authenticates its argument into its result",
	"crypto/cipher.AEAD.Seal":           "it encrypts and authenticates its argument into its result",
	"hash.Hash.Sum":                     "it appends the hash's digest to its argument",
	"hash.Hash.Write":                   "it feeds the running sum the hash keeps in the process's memory, and returns no error (hash.Hash's doc)",
	"math/bits.OnesCount64":             "it counts its argument's set bits",
	"net/http.ParseTime":                "it parses an HTTP date",
	"time.Until":                        "it answers the time from the process's clock to its argument",
	"io.LimitReader":                    "it wraps a reader, reading nothing until its result is read, which runs the reader's Read, which the walk enters (methodsRun)",
	"io.TeeReader": "it wraps a reader and the writer it copies into, reading nothing until its result is read, which runs the reader's Read and " +
		"the writer's Write, which the walk enters (methodsRun)",
	"io.ReadAll":            "it reads the reader it is handed to its end into its result",
	"os.Getenv":             "it reads the process's environment",
	"os.ReadFile":           "it reads a file",
	"runtime.GOMAXPROCS(0)": "with 0 it reads the process's thread limit and sets nothing",
	"context.AfterFunc": "an in-process registration: it runs the function it is handed, which the walk follows, once its context ends, " +
		"and holds no state outside the process",
	"api.parentStatusConflict.Error fmt.Fprintf": "it formats into the strings.Builder the method builds its words in (parent_status_rule.go)",
	"specform.Message fmt.Fprintf":               "it formats into the strings.Builder specform's refusal builds its words in (message.go)",
	"specform.ChangesReason fmt.Fprintf":         "it formats into the strings.Builder specform's refusal builds its words in (message.go)",
	"auth.mac io.Writer.Write":                   "it writes into the HMAC the function builds (hmac.New, session.go), which hashes and stores nothing",
	"api.boundaryMask.Write io.Writer.Write": "it writes into the digest bodyDigest wraps it around (request_keys.go), a hash of the keyed body, " +
		"which stores nothing",
	"githubrate.graphQLQuotaInput.Read io.Reader.Read": "it reads the reader readGraphQLQuotaEnvelope wraps, cut at the read-ahead bound: the read end of " +
		"the in-process pipe a GitHub GraphQL answer's body feeds (observeQuotaBody, through gzip.NewReader for a gzip answer), or a bytes.Reader " +
		"over a refusal's buffered body (classifyGraphQLQuotaFailure, graphql_quota.go)",
	"githubrate.quotaObservingBody.Read io.Reader.Read": "it reads the body it wraps: the body of a GitHub answer a quota observer watches, which " +
		"observeQuotaBody puts the wrapper over (response.Body, graphql_quota.go:98) for ObserveGraphQLQuotaResponse and observeHTTPQuotaBody (quota.go)",
	"githubrate.quotaObservingBody.Read io.PipeWriter.Write": "it hands the bytes it read to the in-process pipe observeQuotaBody makes (io.Pipe, " +
		"graphql_quota.go:91), whose read end the goroutine there parses for the answer's quota; the pipe holds nothing outside the process",
	"githubrate.quotaObservingBody.finish io.PipeWriter.Close": "it closes the write end of that in-process pipe, which ends the parsing " +
		"goroutine's read (graphql_quota.go)",
	"githubrate.quotaObservingBody.finish io.PipeWriter.CloseWithError": "it closes the write end of that in-process pipe with io.ErrClosedPipe, " +
		"which ends the parsing goroutine's read (graphql_quota.go)",
	"api.withReadViewer sync/atomic.Bool.Store": "it marks read, in the process's memory, the lazyViewer the call is handed, which its caller made " +
		"for that context alone (withHeldViewer, the judge's held viewer; snapshotViewerOf; withRequestViewer, graph_reader.go), before it puts it on " +
		"the context it answers",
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
	"pmdoc.readSource io.RuneReader.ReadRune": "the ReadRune of the reader the function hands parser.Parser.Parse, lastLineColumns, comes from the goldmark reader " +
		"it embeds (text.NewReader, lines.go), which reads a rune of its own source and moves only itself (reader.go)",
	"mentions.linkRanges io.RuneReader.ReadRune": "the function hands parser.Parser.Parse goldmark's own reader (text.NewReader, runes.go), whose ReadRune " +
		"reads a rune of its own source and moves only itself (reader.go); the walk reads the reader as any type the module converts to text.Reader",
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

// contextDerivedReason and contextCancelReason are why the walk passes a function of context that
// derives a context, and a call of the cancel function one answers.
const (
	contextDerivedReason = "it derives a new context from the one it is given and writes nothing; the new context runs the given one's Deadline, " +
		"Done, Err and Value, which the walk enters (methodsRun)"
	contextCancelReason = "it ends the context it was made with, which only the work under that context reads, reading the context that one was " +
		"derived from through its Done and Value, which the walk enters (methodsRun)"
)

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
	// What inbox.Record.Scan reads of a composite record a statement answered (rows.go).
	pgxModule + "/pgtype.NewCompositeBinaryScanner": {Module: pgxModule, Version: pgxVersion,
		Reason: "it reads the field count of the binary composite it is handed into the scanner it answers (composite.go)"},
	pgxModule + "/pgtype.CompositeBinaryScanner.FieldCount": {Module: pgxModule, Version: pgxVersion, Reason: pgtypeCompositeReason},
	pgxModule + "/pgtype.CompositeBinaryScanner.Next": {Module: pgxModule, Version: pgxVersion,
		Reason: "it reads the next field's OID and bytes from the composite the scanner holds (composite.go)"},
	pgxModule + "/pgtype.CompositeBinaryScanner.OID":   {Module: pgxModule, Version: pgxVersion, Reason: pgtypeCompositeReason},
	pgxModule + "/pgtype.CompositeBinaryScanner.Bytes": {Module: pgxModule, Version: pgxVersion, Reason: pgtypeCompositeReason},
	pgxModule + "/pgtype.CompositeBinaryScanner.Err":   {Module: pgxModule, Version: pgxVersion, Reason: pgtypeCompositeReason},
	pgxModule + "/pgtype.Map.PlanScan": {Module: pgxModule, Version: pgxVersion,
		Reason: "it picks a scan plan by the field's OID and the target's type, through the map's codecs, which the store registers from pgtype's own " +
			"(store.scanTimestampsInUTC), and pgtype's own wrap functions, keeping the map's type cache in the process's memory (pgtype.go planScan)"},
	pgxModule + "/pgtype.ScanPlan.Scan": {Module: pgxModule, Version: pgxVersion,
		Reason: "it decodes the field's bytes into the target it is handed, with a plan Map.PlanScan made of pgtype's own codecs"},
	// What the pool's tracer reads of a connection pgx hands it, and its close of one
	// (store.argumentReleaser, large_arguments.go), which the walk enters at each statement.
	pgxModule + ".Conn.PgConn":   {Module: pgxModule, Version: pgxVersion, Reason: "it answers the low-level connection the connection holds (conn.go)"},
	pgxModule + ".Conn.IsClosed": {Module: pgxModule, Version: pgxVersion, Reason: "it reads whether the connection is closed (conn.go)"},
	pgxModule + "/pgconn.PgConn.IsBusy": {Module: pgxModule, Version: pgxVersion,
		Reason: "it reads whether the connection is sending a statement or reading its result (pgconn.go)"},
	pgxModule + "/pgconn.PgConn.TxStatus": {Module: pgxModule, Version: pgxVersion,
		Reason: "it reads the transaction status the server last reported on the connection (pgconn.go)"},
	pgxModule + "/pgconn.PgConn.CustomData": {Module: pgxModule, Version: pgxVersion,
		Reason: "it answers the map the connection keeps in the process's memory for its user's own data (pgconn.go), which only store's " +
			"argumentReleaser reads and writes, to mark a connection a statement handed large arguments"},
	pgxModule + ".Conn.Close": {Module: pgxModule, Version: pgxVersion,
		Reason: "store.argumentReleaser.TraceRelease closes the connection the pool's release hands it where its overwrite of a large " +
			"statement's kept arguments failed; pgxpool destroys a closed connection rather than keep it (pgxpool/conn.go), so the close ends " +
			"one connection of the pool and changes no row"},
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
	// pgxReads, ThirdParty's pgx entries and the entries of pgx in methodsRun, scanRuns,
	// statementRuns and argumentRuns were read against pgxVersion.
	pgxModule  = "github.com/jackc/pgx/v5"
	pgxVersion = "v5.13.0"

	grafanaAzureModule      = "github.com/grafana/ai-sdk/providers/azure"
	grafanaAzureVersion     = "v0.1.0-alpha.1"
	grafanaAnthropicModule  = "github.com/grafana/ai-sdk/providers/anthropic"
	grafanaAnthropicVersion = "v0.1.0-alpha.3"
	anthropicModule         = "github.com/anthropics/anthropic-sdk-go"
	anthropicVersion        = "v1.84.0"
)

// pgtypeCompositeReason is why the walk passes a getter of pgtype's composite scanner.
const pgtypeCompositeReason = "it answers what the scanner read of the composite it holds (composite.go)"

// goldmarkChanges are goldmark's methods and functions, by their package within the module, that
// change only the tree, the parser context or the reader the caller built, or visit a tree with
// the walker it is handed, which the walk follows. A method of text.Reader moves only the reader,
// goldmark's NewReader's or NewBlockReader's, both of which read nothing but their own source
// (reader.go); a reader of the module the walk enters at the call.
var goldmarkChanges = []string{
	"ast.BaseNode.RemoveChild", "ast.BaseNode.SetAttribute", "ast.BaseNode.SetPos", "ast.NewRawTextSegment", "ast.Node.InsertAfter",
	"ast.Node.InsertBefore", "ast.Node.RemoveChild", "ast.Node.ReplaceChild", "ast.Node.SetAttribute", "ast.Walk", "parser.Context.Get",
	"parser.Context.Set", "parser.NewContext", "parser.WithContext", "text.NewReader",
	"text.Reader.ResetPosition", "text.Reader.LineOffset", "text.Reader.SetPosition", "text.Reader.SetPadding", "text.Reader.Advance",
	"text.Reader.AdvanceAndSetPadding", "text.Reader.AdvanceToEOL", "text.Reader.AdvanceLine", "text.Reader.SkipSpaces",
	"text.Reader.SkipBlankLines", "text.Reader.Match", "text.Reader.FindSubMatch", "text.Reader.FindClosure",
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
// read its tree, a segment of its source or a byte without changing anything; a method of
// text.Reader reads the source of goldmark's own reader, as goldmarkChanges says.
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
	"text.Reader.Source", "text.Reader.Peek", "text.Reader.PeekLine", "text.Reader.PrecendingCharacter", "text.Reader.Value",
	"text.Reader.Position",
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
