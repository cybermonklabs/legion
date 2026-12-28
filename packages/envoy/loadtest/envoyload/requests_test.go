package envoyload

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"io"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgproto3"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/internal/unansweredrelay"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/loadtest/listenerclient"
)

type requestRow struct {
	limit time.Duration
	names string
	ask   func(t *testing.T, ctx context.Context, w *loadWorkload) error
}

func (row requestRow) check(t *testing.T, kind string, w *loadWorkload, slack time.Duration) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), row.limit+4*slack)
	defer cancel()
	began := time.Now()
	ended := make(chan error, 1)
	go func() { ended <- row.ask(t, workContext{ctx}, w) }()
	select {
	case err := <-ended:
		if took := time.Since(began); err == nil || took > row.limit+slack || !strings.Contains(err.Error(), row.names) {
			t.Errorf("%s with no answer ended after %s with %v, want an error that says %q within its own %s", kind, took, err, row.names, row.limit)
		}
	case <-time.After(row.limit + 6*slack):
		t.Errorf("%s with no answer has not ended after %s, though its caller gave up: want an error that says %q within its own %s", kind, time.Since(began), row.names, row.limit)
	}
}

type requestKinds struct {
	mu   sync.Mutex
	seen map[string]bool
}

func (k *requestKinds) see(kind string) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.seen == nil {
		k.seen = map[string]bool{}
	}
	k.seen[kind] = true
}

func requireRows[R any](t *testing.T, kinds *requestKinds, rows map[string]R) {
	t.Helper()
	kinds.mu.Lock()
	defer kinds.mu.Unlock()
	if len(kinds.seen) == 0 {
		t.Error("no request was seen")
	}
	for _, kind := range slices.Sorted(maps.Keys(kinds.seen)) {
		if _, found := rows[kind]; !found {
			t.Errorf("the harness sends %s, which has no row: add the call that sends it and the limit that ends it when no answer comes", kind)
		}
	}
}

func silentTransport() *http.Transport {
	return &http.Transport{DialContext: func(context.Context, string, string) (net.Conn, error) {
		client, server := net.Pipe()
		go func() { _, _ = io.Copy(io.Discard, server) }()
		return client, nil
	}}
}

func eachSourceFunction(t *testing.T, see func(file *ast.File, name string, body *ast.BlockStmt)) {
	t.Helper()
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(token.NewFileSet(), name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, declared := range file.Decls {
			function, ok := declared.(*ast.FuncDecl)
			if !ok || function.Body == nil {
				continue
			}
			sender := function.Name.Name
			if function.Recv != nil {
				receiver := types.ExprString(function.Recv.List[0].Type)
				if strings.HasPrefix(receiver, "*") {
					receiver = "(" + receiver + ")"
				}
				sender = receiver + "." + sender
			}
			see(file, sender, function.Body)
		}
	}
}

func (k *requestKinds) sentBySource(t *testing.T) {
	t.Helper()
	eachSourceFunction(t, func(_ *ast.File, sender string, body *ast.BlockStmt) {
		ast.Inspect(body, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			if method, ok := call.Fun.(*ast.SelectorExpr); ok && method.Sel.Name == "Do" && len(call.Args) == 1 {
				if _, once := call.Args[0].(*ast.FuncLit); !once {
					k.see(sender)
				}
			}
			for _, argument := range call.Args {
				if client, ok := argument.(*ast.SelectorExpr); ok && client.Sel.Name == "jszHTTP" {
					k.see(sender + " through jszHTTP")
				}
			}
			return true
		})
	})
}

func (k *requestKinds) askedOfPostgres(t *testing.T) {
	t.Helper()
	requests := []string{"Begin", "BeginTx", "Connect", "ConnectConfig", "CopyFrom", "Exec", "Ping", "Prepare", "Query", "QueryRow", "SendBatch"}
	eachSourceFunction(t, func(file *ast.File, sender string, body *ast.BlockStmt) {
		if !slices.ContainsFunc(file.Imports, func(i *ast.ImportSpec) bool { return i.Path.Value == `"github.com/jackc/pgx/v5"` }) {
			return
		}
		ast.Inspect(body, func(n ast.Node) bool {
			if call, ok := n.(*ast.CallExpr); ok && len(call.Args) > 0 {
				if method, ok := call.Fun.(*ast.SelectorExpr); ok && slices.Contains(requests, method.Sel.Name) {
					k.see(sender)
				}
			}
			return true
		})
	})
}

type kindTransport struct {
	base  http.RoundTripper
	kinds *requestKinds
}

func (t kindTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	callers := make([]uintptr, 64)
	frames := runtime.CallersFrames(callers[:runtime.Callers(1, callers)])
	for sent, more := false, true; more; {
		var frame runtime.Frame
		frame, more = frames.Next()
		if sent && !strings.HasPrefix(frame.Function, "net/http.") {
			sender := strings.TrimPrefix(frame.Function[strings.LastIndex(frame.Function, "/")+1:], "envoyload.")
			sender, _, _ = strings.Cut(sender, ".func")
			t.kinds.see(sender)
			break
		}
		sent = sent || frame.Function == "net/http.(*Client).Do"
	}
	return t.base.RoundTrip(req)
}

func natsRequestKind(operation unansweredrelay.Operation) string {
	fields := strings.Fields(operation.Line)
	if operation.FromServer || len(fields) == 0 {
		return ""
	}
	if operation.Subject == "" {
		return map[bool]string{true: "PING"}[strings.EqualFold(fields[0], "PING")]
	}
	if len(fields) < map[bool]int{true: 5, false: 4}[strings.EqualFold(fields[0], "HPUB")] {
		return ""
	}
	if kind, _, err := ClassifyAPISubject(operation.Subject); err == nil {
		return kind
	}
	for prefix, kind := range map[string]string{"notifications.": "publish", "$SYS.REQ.SERVER.": "$SYS.REQ.SERVER"} {
		if strings.HasPrefix(operation.Subject, prefix) {
			return kind
		}
	}
	return operation.Subject
}

func relayRequests(t *testing.T, run *workloadTestRun, kinds *requestKinds, withheld string) {
	t.Helper()
	port, moved := run.options.Servers[0].ClientPort, workloadTestPorts(t)[0]
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	var mu sync.Mutex
	names := map[int]string{}
	watch := func(operation unansweredrelay.Operation) {
		if options, connects := strings.CutPrefix(operation.Line, "CONNECT "); connects && !operation.FromServer {
			var connection struct {
				Name string `json:"name"`
			}
			if err := json.Unmarshal([]byte(options), &connection); err != nil {
				t.Errorf("read a connection's options %q: %v", options, err)
			}
			mu.Lock()
			names[operation.Connection] = connection.Name
			mu.Unlock()
			return
		}
		mu.Lock()
		name := names[operation.Connection]
		mu.Unlock()
		kind := natsRequestKind(operation)
		if kind == "" || !strings.HasPrefix(name, "harness-") && !strings.HasPrefix(name, sessionConnectionName("")) {
			return
		}
		kinds.see(kind)
		if withheld != "" && (kind == withheld || operation.Subject == withheld) {
			<-release
		}
	}
	start := run.options.StartCluster
	run.options.StartCluster = func(ctx context.Context, auth AuthClusterSpec, configs []string) error {
		config, err := os.ReadFile(configs[0])
		if err != nil {
			return err
		}
		config = bytes.ReplaceAll(config, []byte(strconv.Itoa(port)), []byte(strconv.Itoa(moved)))
		if err := os.WriteFile(configs[0], config, 0o600); err != nil {
			return err
		}
		if err := start(ctx, auth, configs); err != nil {
			return err
		}
		listener, err := net.Listen("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
		if err != nil {
			return err
		}
		relay, err := unansweredrelay.Start(listener, fmt.Sprintf("nats://127.0.0.1:%d", moved), "", unansweredrelay.Options{Watch: watch})
		if err != nil {
			return errors.Join(err, listener.Close())
		}
		t.Cleanup(func() { _ = relay.Close() })
		return nil
	}
}

func httpRequestRows() map[string]requestRow {
	const clientLimit = 10 * time.Second
	storage := func(tokens TokenSource) *StorageClient {
		return &StorageClient{BaseURL: "http://storage.invalid", HTTPClient: &http.Client{Transport: silentTransport()}, Tokens: tokens}
	}
	listener := func(w *loadWorkload) *listenerclient.Client {
		return &listenerclient.Client{URL: "http://listener.invalid", HTTP: w.opts.HTTP}
	}
	return map[string]requestRow{
		"(*loadWorkload).waitProgram": {defaultReadyTimeout, "listener silent readiness", func(_ *testing.T, ctx context.Context, w *loadWorkload) error {
			return w.waitProgram(ctx, ReplicaProcess{InstanceID: "silent", Address: "listener.invalid"}, programListener)
		}},
		"(*loadWorkload).stepRead": {clientLimit, "/varz", func(_ *testing.T, ctx context.Context, w *loadWorkload) error {
			_, err := w.stepRead(ctx, w.opts.HTTP, StepServer{Name: "nats-0"}, "/varz")
			return err
		}},
		"(*loadWorkload).readKillWindow through jszHTTP": {bus.RequestTimeout, "nats-0 /jsz", func(_ *testing.T, ctx context.Context, w *loadWorkload) error {
			w.openKillWindow("nats-1")
			_, err := w.sampleConsumers(ctx, time.Time{})
			return err
		}},
		"(*loadWorkload).call": {clientLimit, "/api/v1/issues", func(_ *testing.T, ctx context.Context, w *loadWorkload) error {
			_, _, err := w.call(ctx, http.MethodGet, "http://dispatch.invalid/api/v1/issues", nil)
			return err
		}},
		"(*loadWorkload).postWebhook": {clientLimit, "/webhook/github", func(_ *testing.T, ctx context.Context, w *loadWorkload) error {
			_, _, err := w.postWebhook(ctx, listener(w), ProfileWebhook{Route: "github", Event: "push"}, "withheld", []byte("{}"), time.Now(), 0)
			return err
		}},
		"(*loadWorkload).driveRequest": {clientLimit, "/v1/messages/send", func(_ *testing.T, ctx context.Context, w *loadWorkload) error {
			return errors.New(w.driveRequest(ctx, "resend", http.MethodPost, "http://listener.invalid/v1/messages/send", nil, nil).Error)
		}},
		"(*loadWorkload).monitorRead": {clientLimit, "/connz", func(_ *testing.T, ctx context.Context, w *loadWorkload) error {
			_, err := w.monitorRead(ctx, w.opts.Servers[0], "/connz")
			return err
		}},
		"(*DriverView).Metrics": {clientLimit, "GET /metrics of silent", func(_ *testing.T, ctx context.Context, w *loadWorkload) error {
			w.oc.Run.Run.Programs = []RunProgram{{Program: programListener, Generations: []RunGeneration{{InstanceID: "silent", Address: "listener.invalid"}}}}
			w.children["silent"] = &ProcessSpool{}
			_, err := (&DriverView{w: w}).Metrics(ctx, "silent")
			return err
		}},
		"(*failedReads).ask": {clientLimit, "/v1/registry/withheld", func(_ *testing.T, ctx context.Context, w *loadWorkload) error {
			_, err := (&failedReads{w: w, address: "listener.invalid"}).ask(ctx, http.MethodGet, "/v1/registry/withheld")
			return err
		}},
		"(*Evaluator).get": {evaluatorHTTPTimeout, "/-/ready", func(t *testing.T, ctx context.Context, _ *loadWorkload) error {
			e := testEvaluator(t, EvaluatorConfig{})
			e.http.Transport = silentTransport()
			_, err := e.get(ctx, "http://prometheus.invalid/-/ready")
			return err
		}},
		"(*answerHop).ServeHTTP": {clientLimit, publishRoute, func(t *testing.T, _ context.Context, _ *loadWorkload) error {
			hop := &answerHop{target: &url.URL{Scheme: "http", Host: "listener.invalid"}, bound: clientLimit, client: &http.Client{Transport: silentTransport()}}
			func() {
				defer func() {
					if cut := recover(); cut != http.ErrAbortHandler {
						t.Errorf("the hop ended with %v, want its cut of the sender", cut)
					}
				}()
				hop.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, publishRoute, nil))
			}()
			return errors.New(hop.Answers()[0].Error)
		}},
		"HTTPArchiveFetch": {archiveFetchLimit, "/prometheus.tar.gz", func(_ *testing.T, ctx context.Context, _ *loadWorkload) error {
			_, err := HTTPArchiveFetch(&http.Client{Transport: silentTransport()})(ctx, "http://archive.invalid/prometheus.tar.gz")
			return err
		}},
		"monitorGet": {monitorReadLimit, "/varz", func(_ *testing.T, ctx context.Context, _ *loadWorkload) error {
			_, err := AuditMonitorReads{Monitors: map[string]string{"nats-0": "http://nats-0.invalid"}, Client: &http.Client{Transport: silentTransport()}}.Varz(ctx, "nats-0")
			return err
		}},
		"ReplayCorpus": {clientLimit, "/webhook/", func(t *testing.T, ctx context.Context, w *loadWorkload) error {
			dir, _ := replayFixtureCorpus(t)
			cfg, err := w.replayConfig("http://listener.invalid", 1, time.Second)
			if err != nil {
				t.Fatal(err)
			}
			result, err := ReplayCorpus(ctx, dir, cfg)
			if err != nil || len(result.Deliveries) != 1 {
				t.Fatalf("the replay sent %+v (%v), want one delivery", result, err)
			}
			return errors.New(result.Deliveries[0].Err)
		}},
		"ProbeRoutes": {clientLimit, "/api/v1/question-map", func(_ *testing.T, ctx context.Context, w *loadWorkload) error {
			_, err := ProbeRoutes(ctx, w.opts.HTTP, "http://dispatch.invalid", []RouteProbeSpec{{Path: "/api/v1/question-map"}})
			return err
		}},
		"(*StorageClient).doUpTo": {storageRequestLimit, "bucket/object", func(_ *testing.T, ctx context.Context, _ *loadWorkload) error {
			_, err := storage(nil).GetMeta(ctx, "bucket", "object", 1)
			return err
		}},
		"MetadataTokenSource.Token": {storageRequestLimit, "metadata token", func(_ *testing.T, ctx context.Context, _ *loadWorkload) error {
			_, err := storage(MetadataTokenSource{URL: "http://metadata.invalid", HTTPClient: &http.Client{Transport: silentTransport()}}).GetMeta(ctx, "bucket", "object", 1)
			return err
		}},
		"listenerclient.(*Client).do": {clientLimit, publishRoute, func(_ *testing.T, ctx context.Context, w *loadWorkload) error {
			return listener(w).Publish(ctx, listenerwire.PublishRequest{Topic: "notifications.load.withheld"})
		}},
		"listenerclient.(*Client).Metrics": {clientLimit, "/metrics", func(_ *testing.T, ctx context.Context, w *loadWorkload) error {
			_, err := listener(w).Metrics(ctx)
			return err
		}},
		"listenerclient.(*Client).Sessions": {clientLimit, listenerclient.SessionsRoute, func(_ *testing.T, ctx context.Context, w *loadWorkload) error {
			_, _, err := listener(w).Sessions(ctx)
			return err
		}},
	}
}

// Each function of the harness that sends an HTTP request, to a listener, Dispatch, a server's
// monitor, Prometheus or storage, ends at its own limit where no answer comes, long before the run's
// end, and its error says which request it was. One read has no limit of its own on purpose: a kill
// window's /jsz read ends with the sample it belongs to, so a slow page still counts within the
// sample's bound (README.md, "kill window"). The functions are those this package's source has, so
// one that is added here without a row fails; a method of listenerclient without a row fails
// TestEveryNATSRequestWithNoAnswerEndsAtItsOwnLimit once a short run sends by it.
func TestEveryHTTPRequestWithNoAnswerEndsAtItsOwnLimit(t *testing.T) {
	t.Parallel()
	rows, kinds := httpRequestRows(), &requestKinds{}
	kinds.sentBySource(t)
	requireRows(t, kinds, rows)
	for sender, row := range rows {
		t.Run(sender, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				built, err := buildLoadWorkload(t.Context(), &ObserverContext{Run: &EffectiveRun{Run: RunFile{NATS: RunNATS{}}}, WorkDir: t.TempDir(),
					Recorder: testRecorder(newMemoryStore(), "load-withheld", "pod-1", time.Now().UTC(), ExecutorLoad)})
				if err != nil {
					t.Fatal(err)
				}
				w := built.(*loadWorkload)
				w.opts.Servers = []WorkloadServer{{Name: "nats-0", MonitorPort: 8222}}
				silent := workloadTransport{base: silentTransport(), work: w}
				w.opts.HTTP.Transport, w.jszHTTP.Transport = silent, silent
				row.check(t, sender, w, time.Second)
			})
		})
	}
}

const withheldSession = "load-withheld"

func natsRequestRows() map[string][]requestRow {
	const subject = "notifications.load.withheld"
	durable := bus.ListenerDurable(withheldSession)
	return map[string][]requestRow{
		"publish": {
			{natsRequestLimit, subject, func(_ *testing.T, ctx context.Context, w *loadWorkload) error {
				return w.publishOffered(ctx, subject, json.RawMessage(`{}`))
			}},
			{natsRequestLimit, subject, func(_ *testing.T, ctx context.Context, w *loadWorkload) error {
				return w.publishStored(ctx, subject, []byte(`{}`))
			}},
			{natsRequestLimit, "state", func(t *testing.T, ctx context.Context, w *loadWorkload) error {
				source, err := newProfileStateSource(ctx, "http://dispatch.invalid")
				if err != nil {
					t.Error(err)
				}
				profile := &profileRuntime{work: w, state: source, stateBase: 1, terminal: 2, until: time.Now().Add(20 * time.Second)}
				return profile.publishState(ctx, resolvedPublication{sequence: 1})
			}},
			{natsRequestLimit, "publish notifications.", func(_ *testing.T, ctx context.Context, w *loadWorkload) error {
				return (&profileRuntime{work: w, identity: "withheld", processStarted: time.Now()}).publishRate(ctx, resolvedPublication{sequence: 1})
			}},
		},
		"PING": {
			{natsRequestLimit, "flush", func(_ *testing.T, ctx context.Context, w *loadWorkload) error { return flushNATS(ctx, w.conn) }},
			{natsRequestLimit, subject, func(_ *testing.T, ctx context.Context, w *loadWorkload) error {
				return w.publishFlushed(ctx, w.conn, subject, []byte(`{}`))
			}},
		},
		"INFO": {{natsRequestLimit, "$JS.API.INFO", func(_ *testing.T, ctx context.Context, w *loadWorkload) error {
			_, err := requestNATS(ctx, w.conn, authJSAPI+"INFO", nil)
			return err
		}}},
		"$SYS.REQ.SERVER": {{natsRequestLimit, "$SYS.REQ.SERVER.withheld.VARZ", func(_ *testing.T, ctx context.Context, w *loadWorkload) error {
			_, err := AuditMonitorReads{System: w.conn}.SystemVarz(ctx, "withheld")
			return err
		}}},
		"STREAM.LIST": {{natsRequestLimit, "list the key-value buckets", func(_ *testing.T, ctx context.Context, w *loadWorkload) error {
			_, err := w.kvSequences(ctx)
			return err
		}}},
		"STREAM.NAMES": {{bus.RequestTimeout, "STREAM.NAMES", withheldSample}},
		"STREAM.INFO": {
			{natsRequestLimit, "read stream " + bus.Stream, func(_ *testing.T, ctx context.Context, w *loadWorkload) error {
				_, err := w.drainStream(ctx)
				return err
			}},
			{natsRequestLimit + time.Second, "read stream " + bus.Stream, func(_ *testing.T, ctx context.Context, w *loadWorkload) error {
				_, err := w.lastStored(ctx, time.Millisecond)
				return err
			}},
			{natsRequestLimit, "open " + bus.InterestBucket, func(_ *testing.T, ctx context.Context, w *loadWorkload) error {
				_, err := w.interestHooks(&EventContext{}).Keys(ctx)
				return err
			}},
		},
		"STREAM.UPDATE": {{natsRequestLimit, "lower the stream's MaxAge", func(_ *testing.T, ctx context.Context, w *loadWorkload) error {
			return w.expireStream(&workloadSessions{}, &EventContext{}).Steps[1].Run(ctx, &StoreFaultAct{})
		}}},
		"STREAM.MSG.GET": {
			{natsRequestLimit, "read stored message 1", func(_ *testing.T, ctx context.Context, w *loadWorkload) error {
				_, err := w.dispatchEventSeq(ctx, 1)
				return err
			}},
			{bus.RequestTimeout, "interest record", func(_ *testing.T, ctx context.Context, w *loadWorkload) error {
				_, err := w.interestHooks(&EventContext{}).Record(ctx)
				return err
			}},
		},
		"DIRECT.GET.LAST": {{natsRequestLimit, "role load-role-0's claim", func(_ *testing.T, ctx context.Context, w *loadWorkload) error {
			_, err := w.readRoleClaim(ctx, "load-role-0")
			return err
		}}},
		"STREAM.LEADER.STEPDOWN": {{driveRequestWait, "stream " + bus.Stream, func(_ *testing.T, ctx context.Context, w *loadWorkload) error {
			return w.moveLeader(ctx, time.Second, "stream "+bus.Stream, authJSAPI+"STREAM.LEADER.STEPDOWN."+bus.Stream, nil, "nats-1", withheldLeader)
		}}},
		"CONSUMER.LEADER.STEPDOWN": {{driveRequestWait, "consumer " + durable, func(_ *testing.T, ctx context.Context, w *loadWorkload) error {
			return w.moveLeader(ctx, time.Second, "consumer "+durable, authJSAPI+"CONSUMER.LEADER.STEPDOWN."+bus.Stream+"."+durable, nil, "nats-1", withheldLeader)
		}}},
		"CONSUMER.CREATE": {
			{natsRequestLimit, "the ordered consumer of stream " + bus.Stream, func(_ *testing.T, ctx context.Context, w *loadWorkload) error {
				return w.tracker.ObserveStream(ctx, w.js, bus.Stream)
			}},
			{natsRequestLimit, "list the keys of " + bus.InterestBucket, func(_ *testing.T, ctx context.Context, w *loadWorkload) error {
				_, err := w.interestHooks(&EventContext{}).Keys(ctx)
				return err
			}},
		},
		"CONSUMER.INFO": {
			{natsRequestLimit, "session " + withheldSession + "'s consumer", func(_ *testing.T, ctx context.Context, w *loadWorkload) error {
				_, err := w.readSessionConsumer(ctx, withheldSession, nil)
				return err
			}},
			{natsRequestLimit, durable, func(_ *testing.T, ctx context.Context, w *loadWorkload) error {
				return w.recreateDurable(ctx, withheldSession)
			}},
		},
		"CONSUMER.LIST": {{bus.RequestTimeout, "CONSUMER.LIST", withheldSample}},
		"CONSUMER.DELETE": {{natsRequestLimit, durable, func(_ *testing.T, ctx context.Context, w *loadWorkload) error {
			return w.recreateDurable(ctx, withheldSession)
		}}},
		"CONSUMER.PAUSE": {{driveRequestWait, "pause " + durable, func(_ *testing.T, ctx context.Context, w *loadWorkload) error {
			return w.pauseConsumer(ctx, durable, time.Second)
		}}},
		"CONSUMER.MSG.NEXT": {{natsRequestLimit, "pull " + durable, func(_ *testing.T, ctx context.Context, w *loadWorkload) error {
			_, err := (&profileServiceReaders{work: w}).pull(ctx, &profileServiceReader{name: durable}, 1)
			return err
		}}},
	}
}

func withheldLeader(context.Context) (*nats.ClusterInfo, error) {
	return &nats.ClusterInfo{Leader: "nats-0"}, nil
}

func withheldSample(_ *testing.T, ctx context.Context, w *loadWorkload) error {
	_, err := w.sampleConsumers(ctx, time.Time{})
	return err
}

// Each kind of request that the harness sends to NATS ends at its own limit where the server's
// answer is withheld, and its error says which request it was. The kinds are those a relay saw a short
// run send, so one that is added without a row fails here.
func TestEveryNATSRequestWithNoAnswerEndsAtItsOwnLimit(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	run := roleDrivesRun(ctx, t)
	sent, asked, rows := &requestKinds{}, &requestKinds{}, natsRequestRows()
	for kind := range preparationRequests {
		if _, found := rows[kind]; !found {
			rows[kind] = nil
		}
	}
	relayRequests(t, run, asked, "")
	run.options.HTTP = &http.Client{Timeout: 10 * time.Second, Transport: kindTransport{base: pooledTransport(), kinds: sent}}
	driverTestComplete(t, run.run(ctx, t, "load-request-kinds"))
	requireRows(t, sent, httpRequestRows())
	requireRows(t, asked, rows)
	t.Logf("the run asked NATS %q and sent HTTP by %q", slices.Sorted(maps.Keys(asked.seen)), slices.Sorted(maps.Keys(sent.seen)))

	_, server := testnats.Start(t)
	conn := testnats.Connect(t, server)
	js, err := jetstream.New(conn)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := js.CreateStream(ctx, jetstream.StreamConfig{Name: bus.Stream, Subjects: append(bus.StreamCarriedSubjects(), "notifications.load.>")}); err != nil {
		t.Fatal(err)
	}
	if _, err := js.Publish(ctx, "notifications.load.stored", []byte(`{}`)); err != nil {
		t.Fatal(err)
	}
	if _, err := js.CreateConsumer(ctx, bus.Stream, jetstream.ConsumerConfig{Durable: bus.ListenerDurable(withheldSession)}); err != nil {
		t.Fatal(err)
	}
	legacy, err := conn.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	for _, bucket := range []string{bus.RoleClaimBucket, bus.InterestBucket} {
		if _, err := bus.CreateCopiedBucket(ctx, conn, legacy, bucket, 1); err != nil {
			t.Fatal(err)
		}
	}
	var asking sync.WaitGroup
	for kind, calls := range rows {
		for _, row := range calls {
			w, withheld := withheldWorkload(t, server, kind)
			asking.Go(func() {
				row.check(t, kind, w, 5*time.Second)
				if withheld.Load() == 0 {
					t.Errorf("the call of %s's row that says %q sent no such request", kind, row.names)
				}
			})
		}
	}
	asking.Wait()
}

func withheldWorkload(t *testing.T, server, kind string) (*loadWorkload, *atomic.Int64) {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var withheld atomic.Int64
	var connected atomic.Bool
	release := make(chan struct{})
	relay, err := unansweredrelay.Start(listener, server, "", unansweredrelay.Options{Watch: func(operation unansweredrelay.Operation) {
		if !connected.Load() || natsRequestKind(operation) != kind {
			return
		}
		withheld.Add(1)
		<-release
	}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		close(release)
		_ = relay.Close()
	})
	w, _ := timingTestWorkload(t)
	w.conn = testnats.Connect(t, relay.URL(), nats.NoReconnect())
	connected.Store(true)
	if err := w.openJetStream(); err != nil {
		t.Fatal(err)
	}
	return w, &withheld
}

var preparationRequests = map[string]string{
	"STREAM.UPDATE": "create stream " + bus.Stream,
	"STREAM.CREATE": "create stream " + bus.Stream,
	authJSAPI + "STREAM.CREATE." + authKVStream + bus.SessionBucket: "create bucket " + bus.SessionBucket,
}

// A run whose server never answers a request of its preparation ends failed at the limit of that
// preparation, and its record says which request it was.
func TestARunWithNoAnswerFromNATSSaysWhichRequestItWas(t *testing.T) {
	t.Parallel()
	for kind, names := range preparationRequests {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			run := newWorkloadTestRun(ctx, t, nil)
			relayRequests(t, run, &requestKinds{}, kind)
			began := time.Now()
			end := run.run(ctx, t, "load-withheld-preparation")
			if took := time.Since(began); end.Status == StatusComplete || took > run.options.ReadyTimeout+10*time.Second || !strings.Contains(string(workloadRaw(end.Failures)), names) {
				t.Errorf("the run ended %s after %s with %s, want it failed within %s with an error that says %q", end.Status, took, workloadRaw(end.Failures), run.options.ReadyTimeout, names)
			}
		})
	}
}

func mutePostgres(t *testing.T, answers func(statement string) bool) string {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go func() {
				defer func() { _ = conn.Close() }()
				if answers == nil || answerPostgres(conn, answers) == nil {
					_, _ = io.Copy(io.Discard, conn)
				}
			}()
		}
	}()
	return "postgres://load@" + listener.Addr().String() + "/load?sslmode=disable"
}

func answerPostgres(conn net.Conn, answers func(statement string) bool) error {
	backend := pgproto3.NewBackend(conn, conn)
	if _, err := backend.ReceiveStartupMessage(); err != nil {
		return err
	}
	backend.Send(&pgproto3.AuthenticationOk{})
	backend.Send(&pgproto3.BackendKeyData{ProcessID: 1, SecretKey: []byte{0, 0, 0, 1}})
	for {
		backend.Send(&pgproto3.ReadyForQuery{TxStatus: 'I'})
		if err := backend.Flush(); err != nil {
			return err
		}
		message, err := backend.Receive()
		if err != nil {
			return err
		}
		switch message := message.(type) {
		case *pgproto3.Query:
			if !answers(message.String) {
				return nil
			}
			backend.Send(&pgproto3.CommandComplete{CommandTag: []byte("OK")})
		case *pgproto3.Parse:
			if !answers(message.Query) {
				return nil
			}
			backend.Send(&pgproto3.ErrorResponse{Severity: "ERROR", Code: "0A000", Message: "this server prepares no statement"})
			for synced := false; !synced; {
				next, err := backend.Receive()
				if err != nil {
					return err
				}
				_, synced = next.(*pgproto3.Sync)
			}
		}
	}
}

func openMutePostgres(t *testing.T, answers func(statement string) bool) *pgx.Conn {
	t.Helper()
	conn, err := pgx.Connect(t.Context(), mutePostgres(t, answers))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	return conn
}

func postgresRequestRows() map[string][]requestRow {
	none := func(string) bool { return false }
	createDatabase := func(answers func(string) bool) func(*testing.T, context.Context, *loadWorkload) error {
		return func(t *testing.T, ctx context.Context, w *loadWorkload) error {
			w.dsn = mutePostgres(t, answers)
			_, _, err := w.createDriveDatabase(ctx)
			return err
		}
	}
	const window = 2 * time.Second
	admission := func(answers func(string) bool) func(*testing.T, context.Context, *loadWorkload) error {
		return func(t *testing.T, ctx context.Context, w *loadWorkload) error {
			source, err := newProfileStateSource(ctx, "http://dispatch.invalid")
			if err != nil {
				t.Fatal(err)
			}
			w.dsn, w.js = mutePostgres(t, answers), &lostAcknowledgement{calls: 1}
			profile := &profileRuntime{work: w, state: source, stateBase: 1, terminal: 1, from: time.Now(), until: time.Now().Add(window)}
			return profile.publishState(ctx, resolvedPublication{sequence: 1})
		}
	}
	return map[string][]requestRow{
		"connectPostgres": {{postgresRequestLimit, "connect to PostgreSQL", createDatabase(nil)}},
		"execPostgres": {
			{postgresRequestLimit, "create database", createDatabase(none)},
			{postgresRequestLimit, "lock the table the intake reads", func(t *testing.T, ctx context.Context, w *loadWorkload) error {
				runs := openMutePostgres(t, func(statement string) bool { return statement == "begin" })
				return (&handbackIntakes{w: w, runs: runs}).occupy(ctx)
			}},
		},
		"readPostgres": {{postgresRequestLimit, "read which statement waits for the lock", func(t *testing.T, ctx context.Context, w *loadWorkload) error {
			_, _, err := (&handbackIntakes{w: w, watch: openMutePostgres(t, none)}).waiter(ctx, openMutePostgres(t, none), handbackTrackedRead, time.Time{})
			return err
		}}},
		"(*profileStateSource).Await": {{window, "connect for admission witness", admission(nil)}},
		"(*profileStateSource).readAdmission": {
			{window, "terminal event not admitted in the measured window", admission(none)},
			{postgresRequestLimit, "this server prepares no statement", admission(func(statement string) bool { return statement != "rollback" })},
		},
	}
}

// Each function of the harness that sends a request to PostgreSQL ends at its own limit where the
// server takes the connection or the statement and never answers, as a table lock that another
// session holds makes it. The functions are those the source has.
func TestEveryPostgresRequestWithNoAnswerEndsAtItsOwnLimit(t *testing.T) {
	t.Parallel()
	rows, kinds := postgresRequestRows(), &requestKinds{}
	kinds.askedOfPostgres(t)
	requireRows(t, kinds, rows)
	for sender, calls := range rows {
		for _, row := range calls {
			t.Run(sender+" "+row.names, func(t *testing.T) {
				t.Parallel()
				w, _ := timingTestWorkload(t)
				row.check(t, sender, w, 5*time.Second)
			})
		}
	}
}

var natsClients = map[string]reflect.Type{
	"js": reflect.TypeFor[jetstream.JetStream](), "legacy": reflect.TypeFor[nats.JetStreamContext](),
	"stream": reflect.TypeFor[jetstream.Stream](), "consumer": reflect.TypeFor[jetstream.Consumer](), "kv": reflect.TypeFor[jetstream.KeyValue](),
	"conn": reflect.TypeFor[*nats.Conn](), "nc": reflect.TypeFor[*nats.Conn](),
}

func natsCall(node ast.Node) string {
	call, ok := node.(*ast.CallExpr)
	if !ok {
		return ""
	}
	method, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return ""
	}
	client := method.X
	if field, ok := client.(*ast.SelectorExpr); ok {
		client = field.Sel
	}
	api, known := natsClients[types.ExprString(client)]
	if !known {
		return ""
	}
	if api == reflect.TypeFor[*nats.Conn]() && !strings.HasPrefix(method.Sel.Name, "Flush") && !strings.HasPrefix(method.Sel.Name, "Request") {
		return ""
	}
	made, ok := api.MethodByName(method.Sel.Name)
	if !ok || made.Type.NumOut() == 0 || made.Type.Out(made.Type.NumOut()-1) != reflect.TypeFor[error]() {
		return ""
	}
	return types.ExprString(method)
}

func passedOn(n ast.Node) []ast.Expr {
	switch n := n.(type) {
	case *ast.ReturnStmt:
		return n.Results
	case *ast.CallExpr:
		if types.ExprString(n.Fun) == "errors.Join" {
			return n.Args
		}
	}
	return nil
}

func isNamed(name string) func(ast.Expr) bool {
	return func(e ast.Expr) bool {
		ident, ok := e.(*ast.Ident)
		return ok && ident.Name == name
	}
}

func passesOnBare(scope []ast.Stmt, name string) bool {
	for _, statement := range scope {
		bare := false
		ast.Inspect(statement, func(n ast.Node) bool {
			if inner, ok := n.(*ast.IfStmt); ok {
				if init, ok := inner.Init.(*ast.AssignStmt); ok && init.Tok == token.DEFINE && slices.ContainsFunc(init.Lhs, isNamed(name)) {
					return false
				}
			}
			bare = bare || slices.ContainsFunc(passedOn(n), isNamed(name))
			return true
		})
		if bare {
			return true
		}
		if set, ok := statement.(*ast.AssignStmt); ok && slices.ContainsFunc(set.Lhs, isNamed(name)) {
			return false
		}
	}
	return false
}

func bareNATSCalls(body *ast.BlockStmt) (asked, bare []string) {
	asks := func(statement ast.Stmt) (call, name string) {
		set, ok := statement.(*ast.AssignStmt)
		if !ok || len(set.Rhs) != 1 {
			return "", ""
		}
		return natsCall(set.Rhs[0]), types.ExprString(set.Lhs[len(set.Lhs)-1])
	}
	ast.Inspect(body, func(n ast.Node) bool {
		if call := natsCall(n); call != "" {
			asked = append(asked, call)
		}
		for _, result := range passedOn(n) {
			if call := natsCall(result); call != "" {
				bare = append(bare, call)
			}
		}
		var statements []ast.Stmt
		switch n := n.(type) {
		case *ast.BlockStmt:
			statements = n.List
		case *ast.CaseClause:
			statements = n.Body
		case *ast.CommClause:
			statements = n.Body
		}
		for i, statement := range statements {
			scope := statements[i+1:]
			call, name := asks(statement)
			if inner, ok := statement.(*ast.IfStmt); ok && inner.Init != nil {
				call, name = asks(inner.Init)
				scope = []ast.Stmt{inner.Body}
				if inner.Else != nil {
					scope = append(scope, inner.Else)
				}
			}
			if call != "" && passesOnBare(scope, name) {
				bare = append(bare, call)
			}
		}
		return true
	})
	return asked, bare
}

// A request to NATS that ends without an answer says only that a deadline passed, so each caller in
// the source adds which request it was before it passes the error on.
func TestEveryCallerOfNATSNamesItsRequestInTheErrorItPassesOn(t *testing.T) {
	t.Parallel()
	asked := 0
	eachSourceFunction(t, func(_ *ast.File, sender string, body *ast.BlockStmt) {
		calls, bare := bareNATSCalls(body)
		asked += len(calls)
		for _, call := range bare {
			t.Errorf("%s passes on the bare error of %s: name the request (namedRequest)", sender, call)
		}
	})
	if asked == 0 {
		t.Error("the source asks NATS nothing")
	}
}

func TestAnObserversHookSeesTheRunsDeadlineAndTheEventItWrapsDoesNot(t *testing.T) {
	t.Parallel()
	run, cancel := context.WithTimeout(t.Context(), time.Hour)
	defer cancel()
	want, _ := run.Deadline()
	e, _, _ := newEventTestContext(t, 3)
	var hook, maker context.Context
	inner := func(ctx context.Context) (EventRecord, error) {
		maker = ctx
		return EventRecord{}, nil
	}
	wrapped := e.bracketed(ScheduledEvent{Name: "reconnect_all"}, func(ctx context.Context, _ *EventContext, _ ScheduledEvent, run func(context.Context) (EventRecord, error)) (EventRecord, error) {
		hook = ctx
		return run(ctx)
	}, inner)
	if _, err := wrapped(workContext{run}); err != nil {
		t.Fatal(err)
	}
	if at, ok := hook.Deadline(); !ok || !at.Equal(want) {
		t.Errorf("the hook's deadline is %v (%t), want the run's %v", at, ok, want)
	}
	if at, ok := maker.Deadline(); ok {
		t.Errorf("the event sees the deadline %v, so its requests have no limit of their own", at)
	}
}

func TestEveryNodeCommandAndReloadEndsAtItsOwnLimit(t *testing.T) {
	t.Parallel()
	file, err := parser.ParseFile(token.NewFileSet(), "node.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	commands := map[string]bool{}
	ast.Inspect(file, func(n ast.Node) bool {
		clause, ok := n.(*ast.CaseClause)
		if !ok {
			return true
		}
		for _, expr := range clause.List {
			literal, ok := expr.(*ast.BasicLit)
			if ok && literal.Kind == token.STRING {
				command, err := strconv.Unquote(literal.Value)
				if err != nil {
					t.Fatal(err)
				}
				commands[command] = true
			}
		}
		return true
	})
	if len(commands) == 0 {
		t.Fatal("the node source supplied no command kinds")
	}
	for command := range commands {
		t.Run(command, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				const limit = 100 * time.Millisecond
				ctx, cancel := context.WithTimeout(t.Context(), time.Second)
				defer cancel()
				w := &loadWorkload{opts: WorkloadRuntimeOptions{NodeLostAfter: limit,
					Servers: []WorkloadServer{{Name: "silent", ControlDir: t.TempDir()}}}}
				began := time.Now()
				_, err := w.node(workContext{ctx}, "silent", command)
				if took := time.Since(began); err == nil || took > limit+20*time.Millisecond || !strings.Contains(err.Error(), command) {
					t.Fatalf("%s ended after %s: %v; want its own %s limit and command name", command, took, err, limit)
				}
			})
		})
	}
	t.Run("reload confirmation", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			const limit = 100 * time.Millisecond
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			dir := t.TempDir()
			w := &loadWorkload{oc: &ObserverContext{WorkDir: dir}, opts: WorkloadRuntimeOptions{NodeLostAfter: limit,
				HTTP: &http.Client{Transport: answerTransport(func(*http.Request) io.Reader {
					return strings.NewReader(`{"config_load_time":"2026-01-01T00:00:00Z"}`)
				})}, Servers: []WorkloadServer{{Name: "unchanged", ControlDir: filepath.Join(dir, "node")}}}}
			node := &workloadTestNode{dir: w.opts.Servers[0].ControlDir, answer: func(command string) nodeAnswer { return nodeAnswer{Command: command} }}
			var serving sync.WaitGroup
			serving.Go(func() { node.serve(ctx, nil) })
			began := time.Now()
			err := w.applyAuth(workContext{ctx}, &EventContext{}, authTestSpec(t))
			if took := time.Since(began); err == nil || took > limit+20*time.Millisecond || !strings.Contains(err.Error(), "unchanged") {
				t.Errorf("reload ended after %s: %v; want its own %s limit and server name", took, err, limit)
			}
			cancel()
			serving.Wait()
		})
	})
}
