package envoyload

import (
	"cmp"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/fanout/router"
	"github.com/sjawhar/envoy/internal/nativeaccounts"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// fanoutTraceFile is the artifact beside the record that holds every request each fan-out replica
// sent through its delay proxies, from its program's first start to the run's end, one JSON
// TracedRequest a line, compressed, so that a long run's trace stays out of the record.
const fanoutTraceFile = "fanout-requests.jsonl.gz"

// fanoutTraceEvery is how often the driver takes the replicas' requests into the trace, which
// bounds what each proxy holds between takes.
const fanoutTraceEvery = 5 * time.Second

// admissionName is the name no request of fan-out may carry: fan-out has no business with the
// listener's admission bucket, so a trace with one fails the run.
const admissionName = "envoy_admission"

// TracedRequest is one line of the trace: a request and the replica whose proxy read it.
type TracedRequest struct {
	Replica string `json:"replica"`
	ProxyRequest
}

// FanoutRequestTrace is the record's account of the trace (cluster.fanout_requests): the arm, the
// artifact that holds the trace, how many requests it holds, the check that none of them names
// envoy_admission, which must count 0, and the check that ENVOY_NOTIFICATIONS, ENVOY_MAILBOXES and
// ENVOY_CONTROL refused none of them for room (ProxyRequest.RefusedForRoom) outside the full-store
// phase, from its step's preparation to its settle's end, which must count 0 too.
type FanoutRequestTrace struct {
	Layout            string `json:"layout"`
	Artifact          string `json:"artifact"`
	Requests          int    `json:"requests"`
	AdmissionRequests int    `json:"admission_requests"`
	RoomRefusals      int    `json:"room_refusals"`
}

// requestTrace writes the trace to its file as the driver takes the replicas' requests, and hands
// the requests read since a window opened to whoever opened it (open), as a kill's takeover reads
// the survivors'.
type requestTrace struct {
	// drainMu orders the takes, so each replica's batches reach the file in the order its proxies
	// handed them over.
	drainMu sync.Mutex

	mu        sync.Mutex
	file      *os.File
	zip       *gzip.Writer
	enc       *json.Encoder
	requests  int
	admission int
	refused   []TracedRequest
	fullStore [][2]time.Time
	windows   map[*traceWindow]struct{}
	tallies   map[*traceTally]struct{}
	// routed are the sources the read-once arm's router routed to each partition, as the copy
	// steps the replicas' proxies read name them, in the order taken (routedThrough), and
	// routeReads, by replica, when its proxies read each route step it sent, copy or commit, in Unix
	// nanoseconds (routesTraced).
	routed     map[uint32][]uint64
	routeReads map[string][]int64
	err        error
	stop       context.CancelFunc
	stopped    chan struct{}
}

// traceWindow holds, by replica, the requests read at or after since.
type traceWindow struct {
	since    time.Time
	requests map[string][]ProxyRequest
}

// traceTally counts, by JetStream API family, the requests read from from on, and once cut (to set)
// those read up to to; and times, by replica, each copy write read in that window (copyAcks).
type traceTally struct {
	from, to   time.Time
	families   map[string]int
	acks       map[string][]float64
	unanswered map[string]int
}

// CopyAckSummary is the acknowledgement times of a set of copy writes: how many the proxies read,
// how many had no answer when the trace took them, and the answered ones' p50, p99, p99.9 and most
// by nearest rank, in milliseconds from the proxy's read of the publish to its read of the server's
// first answer to it, its PubAck.
type CopyAckSummary struct {
	Publishes  int      `json:"publishes"`
	Unanswered int      `json:"unanswered"`
	P50MS      *float64 `json:"p50_ms"`
	P99MS      *float64 `json:"p99_ms"`
	P999MS     *float64 `json:"p999_ms"`
	MaxMS      *float64 `json:"max_ms"`
}

// PhaseCopyAcks is a native step's copy writes' acknowledgements (phases[].copy_acks): every publish
// fan-out sent on a session mailbox subject (native.SessionMailboxPrefix), each copy and marker its
// copy writer stores, that a replica's proxy read in the step's steady window, from its ramp's end
// (from) to its end (to), timed as CopyAckSummary says, in all and by replica, with the run's arm.
// The proxy's own share of each time is the run's cluster.proxy_added (ProxyAdded).
type PhaseCopyAcks struct {
	From   time.Time `json:"from"`
	To     time.Time `json:"to"`
	Layout string    `json:"layout"`
	CopyAckSummary
	ByReplica map[string]CopyAckSummary `json:"by_replica"`
}

// PhaseAPIRequests is a native step's JetStream API requests (phases[].jetstream_api_requests): the
// $JS.API requests every replica's proxies read in the step's steady window, from its ramp's end to
// its end, their total, their rate a second over the window and their count by API family.
type PhaseAPIRequests struct {
	From     time.Time      `json:"from"`
	To       time.Time      `json:"to"`
	Requests int            `json:"requests"`
	PerS     float64        `json:"per_s"`
	ByFamily map[string]int `json:"by_family"`
}

// jetStreamAPIFamilies are the families of nats-server's JetStream API, each the tokens after $JS.API.
// that a request's subject begins with before any stream, consumer or subject it names.
var jetStreamAPIFamilies = strings.Fields("INFO STREAM.CREATE STREAM.UPDATE STREAM.NAMES STREAM.LIST STREAM.INFO STREAM.DELETE STREAM.PURGE " +
	"STREAM.SNAPSHOT STREAM.RESTORE STREAM.MSG.DELETE STREAM.MSG.GET STREAM.PEER.REMOVE STREAM.LEADER.STEPDOWN DIRECT.GET " +
	"CONSUMER.CREATE CONSUMER.DURABLE.CREATE CONSUMER.NAMES CONSUMER.LIST CONSUMER.INFO CONSUMER.DELETE CONSUMER.MSG.NEXT " +
	"CONSUMER.PAUSE CONSUMER.UNPIN CONSUMER.RESET CONSUMER.LEADER.STEPDOWN META.LEADER.STEPDOWN ACCOUNT.PURGE")

// jetStreamAPIFamily is subject's JetStream API family, the longest of jetStreamAPIFamilies its
// tokens after $JS.API. begin with, "other" for an API request of none, and false for a subject that
// is no API request.
func jetStreamAPIFamily(subject string) (string, bool) {
	rest, ok := strings.CutPrefix(subject, "$JS.API.")
	if !ok {
		return "", false
	}
	family := ""
	for _, f := range jetStreamAPIFamilies {
		if (rest == f || strings.HasPrefix(rest, f+".")) && len(f) > len(family) {
			family = f
		}
	}
	return cmp.Or(family, "other"), true
}

// tally starts counting the requests read from from on by their JetStream API family.
func (t *requestTrace) tally(from time.Time) *traceTally {
	t.mu.Lock()
	defer t.mu.Unlock()
	tally := &traceTally{from: from, families: map[string]int{}, acks: map[string][]float64{}, unanswered: map[string]int{}}
	t.tallies[tally] = struct{}{}
	return tally
}

// cutTally ends tally's window at to: a request read after to no longer counts.
func (t *requestTrace) cutTally(tally *traceTally, to time.Time) {
	t.mu.Lock()
	defer t.mu.Unlock()
	tally.to = to
}

// closeTally stops tally and answers its count.
func (t *requestTrace) closeTally(tally *traceTally) PhaseAPIRequests {
	t.mu.Lock()
	defer t.mu.Unlock()
	delete(t.tallies, tally)
	out := PhaseAPIRequests{From: tally.from, To: tally.to, ByFamily: tally.families}
	for _, n := range tally.families {
		out.Requests += n
	}
	if span := tally.to.Sub(tally.from).Seconds(); span > 0 {
		out.PerS = float64(out.Requests) / span
	}
	return out
}

// copyAcks is tally's copy writes' acknowledgements (PhaseCopyAcks), its arm left to its caller.
func (t *requestTrace) copyAcks(tally *traceTally) PhaseCopyAcks {
	t.mu.Lock()
	defer t.mu.Unlock()
	out := PhaseCopyAcks{From: tally.from, To: tally.to, ByReplica: map[string]CopyAckSummary{}}
	var all []float64
	unanswered := 0
	for _, replica := range slices.Sorted(maps.Keys(tally.acks)) {
		all = append(all, tally.acks[replica]...)
	}
	for replica, n := range tally.unanswered {
		unanswered += n
		if _, ok := tally.acks[replica]; !ok {
			out.ByReplica[replica] = copyAckSummary(nil, n)
		}
	}
	for replica, ms := range tally.acks {
		out.ByReplica[replica] = copyAckSummary(slices.Clone(ms), tally.unanswered[replica])
	}
	out.CopyAckSummary = copyAckSummary(all, unanswered)
	return out
}

// copyAckSummary is the summary of answered acknowledgement times ms, which it sorts, and
// unanswered publishes more.
func copyAckSummary(ms []float64, unanswered int) CopyAckSummary {
	s := CopyAckSummary{Publishes: len(ms) + unanswered, Unanswered: unanswered}
	if len(ms) == 0 {
		return s
	}
	slices.Sort(ms)
	p50, p99, p999, most := nearestRankMS(ms, 50), nearestRankMS(ms, 99), ms[max((999*len(ms)+999)/1000, 1)-1], ms[len(ms)-1]
	s.P50MS, s.P99MS, s.P999MS, s.MaxMS = &p50, &p99, &p999, &most
	return s
}

func newRequestTrace(path string) (*requestTrace, error) {
	file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, err
	}
	zip := gzip.NewWriter(file)
	return &requestTrace{file: file, zip: zip, enc: json.NewEncoder(zip), windows: map[*traceWindow]struct{}{}, tallies: map[*traceTally]struct{}{},
		routed: map[uint32][]uint64{}, routeReads: map[string][]int64{}}, nil
}

// add writes replica's requests to the trace and to each open window they fall in.
func (t *requestTrace) add(replica string, requests []ProxyRequest) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	for _, r := range requests {
		if err := t.enc.Encode(TracedRequest{Replica: replica, ProxyRequest: r}); err != nil {
			return err
		}
		t.requests++
		if strings.Contains(r.Subject, admissionName) {
			t.admission++
		}
		if slices.Contains(fanoutStreams, r.RefusedForRoom) {
			t.refused = append(t.refused, TracedRequest{Replica: replica, ProxyRequest: r})
		}
		if p, ok := routedPartition(r); ok {
			t.routed[p] = append(t.routed[p], r.Seq)
		}
		if strings.HasPrefix(r.Subject, natsRoutePrefix) {
			t.routeReads[replica] = append(t.routeReads[replica], r.ReadAt.UnixNano())
		}
		for window := range t.windows {
			if !r.ReadAt.Before(window.since) {
				window.requests[replica] = append(window.requests[replica], r)
			}
		}
		family, api := jetStreamAPIFamily(r.Subject)
		copyWrite := strings.HasPrefix(r.Subject, native.SessionMailboxPrefix)
		for tally := range t.tallies {
			if r.ReadAt.Before(tally.from) || (!tally.to.IsZero() && r.ReadAt.After(tally.to)) {
				continue
			}
			if api {
				tally.families[family]++
			}
			switch {
			case !copyWrite:
			case r.ReplyAt == nil:
				tally.unanswered[replica]++
			default:
				tally.acks[replica] = append(tally.acks[replica], float64(r.ReplyAt.Sub(r.ReadAt))/float64(time.Millisecond))
			}
		}
	}
	return nil
}

// routedPartition is the partition whose owner the read-once arm's router routed r's source to,
// where r is a copy step of a route (router.Route).
func routedPartition(r ProxyRequest) (uint32, bool) {
	token, ok := strings.CutPrefix(r.Subject, natsRoutePrefix)
	if !ok || r.Step != string(router.StepCopy) {
		return 0, false
	}
	p, err := strconv.ParseUint(token, 10, 32)
	return uint32(p), err == nil
}

// resetRoutes forgets every route the trace read, once a warm start has stopped the replicas that
// sent them and taken all their requests: the restored ENVOY_NOTIFICATIONS reuses those sources'
// sequences, and each restarted replica's log counts its route steps from its own start.
func (t *requestTrace) resetRoutes() {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.routed, t.routeReads = map[uint32][]uint64{}, map[string][]int64{}
}

// routedThrough is, for each partition the router routed a source at or below last to, the last
// such source, as the trace took the router's copy steps.
func (t *requestTrace) routedThrough(last uint64) map[uint32]uint64 {
	t.mu.Lock()
	defer t.mu.Unlock()
	through := map[uint32]uint64{}
	for p, seqs := range t.routed {
		for _, seq := range seqs {
			if seq <= last && seq > through[p] {
				through[p] = seq
			}
		}
	}
	return through
}

// routeQuiet is how long before and after a counts line no route step of its replica may have been
// read for the line to be compared with the trace (routesTraced): every route the line counts was
// then read before it, and none it does not count was.
const routeQuiet = time.Second

// routesTraced is how many of replica's route steps, copy and commit, the trace read at or before
// at, and whether at is quiet: no route step of replica read within routeQuiet of it.
func (t *requestTrace) routesTraced(replica string, at time.Time) (int, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	n, quiet := 0, true
	for _, read := range t.routeReads[replica] {
		d := time.Unix(0, read).Sub(at)
		if d <= 0 {
			n++
		}
		if d > -routeQuiet && d <= routeQuiet {
			quiet = false
		}
	}
	return n, quiet
}

// open starts a window of the requests read from since on.
func (t *requestTrace) open(since time.Time) *traceWindow {
	t.mu.Lock()
	defer t.mu.Unlock()
	window := &traceWindow{since: since, requests: map[string][]ProxyRequest{}}
	t.windows[window] = struct{}{}
	return window
}

// close ends window and answers replicas' requests in it, in replicas' order.
func (t *requestTrace) close(window *traceWindow, replicas []string) []takeoverRequests {
	t.mu.Lock()
	defer t.mu.Unlock()
	delete(t.windows, window)
	taken := make([]takeoverRequests, 0, len(replicas))
	for _, id := range replicas {
		requests := nonNilSlice(window.requests[id])
		slices.SortStableFunc(requests, func(a, b ProxyRequest) int { return a.ReadAt.Compare(b.ReadAt) })
		taken = append(taken, takeoverRequests{Replica: id, Requests: requests})
	}
	return taken
}

// fail keeps the trace's first failed take, which the record reports at the run's end.
func (t *requestTrace) fail(err error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.err == nil {
		t.err = err
	}
}

func (t *requestTrace) excuseRoomRefusals(from, to time.Time) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.fullStore = append(t.fullStore, [2]time.Time{from, to})
}

func (t *requestTrace) roomRefusals() (int, string) {
	byStream := map[string]int{}
	outside := 0
	for _, r := range t.refused {
		if !slices.ContainsFunc(t.fullStore, func(span [2]time.Time) bool { return !r.ReadAt.Before(span[0]) && !r.ReadAt.After(span[1]) }) {
			byStream[r.RefusedForRoom]++
			outside++
		}
	}
	var parts []string
	for _, stream := range slices.Sorted(maps.Keys(byStream)) {
		parts = append(parts, fmt.Sprintf("%s %d", stream, byStream[stream]))
	}
	return outside, strings.Join(parts, ", ")
}

// startRequestTrace creates the run's trace file under the work directory and takes the started
// replicas' requests into it every fanoutTraceEvery until finishRequestTrace.
func (w *loadWorkload) startRequestTrace(ctx context.Context) error {
	trace, err := newRequestTrace(filepath.Join(w.oc.WorkDir, fanoutTraceFile))
	if err != nil {
		return fmt.Errorf("load workload: the request trace: %w", err)
	}
	tickCtx, stop := context.WithCancel(ctx)
	trace.stop, trace.stopped = stop, make(chan struct{})
	w.native.trace = trace
	go func() {
		defer close(trace.stopped)
		tick := time.NewTicker(fanoutTraceEvery)
		defer tick.Stop()
		for {
			select {
			case <-tickCtx.Done():
				return
			case <-tick.C:
				if err := w.drainRequests(tickCtx, w.startedReplicas(), false); err != nil && tickCtx.Err() == nil {
					trace.fail(err)
				}
			}
		}
	}()
	return nil
}

// drainRequests takes each of replicas' requests into the trace (take-requests, or
// take-all-requests where all is set).
func (w *loadWorkload) drainRequests(ctx context.Context, replicas []string, all bool) error {
	trace := w.native.trace
	trace.drainMu.Lock()
	defer trace.drainMu.Unlock()
	command := "take-requests"
	if all {
		command = "take-all-requests"
	}
	var errs []error
	for _, id := range replicas {
		answer, err := w.replicaRequest(ctx, id, command)
		if err != nil {
			errs = append(errs, fmt.Errorf("load workload: fanoutproto %s: %s: %w", id, command, err))
			continue
		}
		if err := trace.add(id, answer.Requests); err != nil {
			errs = append(errs, fmt.Errorf("load workload: the request trace: %w", err))
		}
	}
	return errors.Join(errs...)
}

// takeWindow takes replicas' requests into the trace and answers those window holds.
func (w *loadWorkload) takeWindow(ctx context.Context, window *traceWindow, replicas []string) ([]takeoverRequests, error) {
	err := w.drainRequests(ctx, replicas, false)
	return w.native.trace.close(window, replicas), err
}

// finishRequestTrace stops the periodic takes, takes every request the started replicas' proxies
// still hold, the ones awaiting answers too, closes the trace's file and puts its account in the
// record (FanoutRequestTrace). A request naming envoy_admission and a take that failed are failures.
func (w *loadWorkload) finishRequestTrace(ctx context.Context) []FailureRecord {
	trace := w.native.trace
	if trace == nil {
		return nil
	}
	trace.stop()
	<-trace.stopped
	at := new(time.Now().UTC())
	var failures []FailureRecord
	if err := w.drainRequests(ctx, w.startedReplicas(), true); err != nil {
		failures = append(failures, FailureRecord{Kind: "workload", Detail: err.Error(), At: at})
	}
	trace.mu.Lock()
	defer trace.mu.Unlock()
	if err := errors.Join(trace.zip.Close(), trace.file.Close()); err != nil {
		failures = append(failures, FailureRecord{Kind: "artifact", Detail: fanoutTraceFile + ": " + err.Error(), At: at})
	}
	if trace.err != nil {
		failures = append(failures, FailureRecord{Kind: "workload", Detail: trace.err.Error(), At: at})
	}
	if trace.admission > 0 {
		failures = append(failures, FailureRecord{Kind: "workload", Detail: fmt.Sprintf("fan-out sent %d requests naming %s (%s)", trace.admission, admissionName, fanoutTraceFile), At: at})
	}
	refused, byStream := trace.roomRefusals()
	if refused > 0 {
		failures = append(failures, FailureRecord{Kind: "workload", Detail: fmt.Sprintf("fan-out's streams refused %d of its writes for room outside the full-store phase: %s (%s)", refused, byStream, fanoutTraceFile), At: at})
	}
	w.recordMu.Lock()
	w.cluster["fanout_requests"] = FanoutRequestTrace{Layout: w.native.run.Setup.Layout, Artifact: fanoutTraceFile, Requests: trace.requests, AdmissionRequests: trace.admission, RoomRefusals: refused}
	w.recordMu.Unlock()
	return failures
}

// proxyAddedRequests is how many requests measureProxyAdded sends each way.
const proxyAddedRequests = 1000

// proxyAddedSubject is the subject measureProxyAdded's responder answers on, which no stream stores.
const proxyAddedSubject = "_HARNESS.proxy_added"

// ProxyAdded is what a delay proxy set to no round trip, as each replica's are, adds to the time it
// records for a request's answer (cluster.proxy_added), measured once at the run's start on its own
// node, before fan-out starts (measureProxyAdded): requests of a copy's size sent alternately
// straight to a server and through such a proxy in front of it, each answered at once by a
// responder on that server; each client's time from its request to the answer, straight and
// through the proxy, and the proxy's own record of each proxied one, from its read of the request
// to its read of the answer, as it times a copy write (PhaseCopyAcks). Added is the proxy's record
// less the straight time, at p50 and at p99: the share of a recorded copy acknowledgement a reader
// subtracts for the proxy.
type ProxyAdded struct {
	Requests   int            `json:"requests"`
	Bytes      int            `json:"bytes"`
	Straight   LatencySummary `json:"straight"`
	Through    LatencySummary `json:"through"`
	Recorded   LatencySummary `json:"recorded"`
	AddedP50MS *float64       `json:"added_p50_ms"`
	AddedP99MS *float64       `json:"added_p99_ms"`
}

// proxyAddedBytes is the size of measureProxyAdded's requests, about a copy's.
const proxyAddedBytes = 2048

// measureProxyAdded measures ProxyAdded on server, a client address, over n requests each way,
// each client connected with options.
func measureProxyAdded(ctx context.Context, server string, n int, options ...nats.Option) (ProxyAdded, error) {
	proxy, err := StartDelayProxy(net.JoinHostPort(loopbackHost, "0"), server, 0)
	if err != nil {
		return ProxyAdded{}, fmt.Errorf("the proxy's added time: %w", err)
	}
	defer proxy.Close()
	connect := func(addr, name string) (*nats.Conn, error) {
		return nats.Connect("nats://"+addr, append([]nats.Option{nats.Name(name), nats.Timeout(5 * time.Second), nats.NoReconnect()}, options...)...)
	}
	responder, err := connect(server, "harness-proxy-added-responder")
	if err != nil {
		return ProxyAdded{}, fmt.Errorf("the proxy's added time: %w", err)
	}
	defer responder.Close()
	if _, err := responder.Subscribe(proxyAddedSubject, func(m *nats.Msg) { _ = m.Respond(nil) }); err != nil {
		return ProxyAdded{}, fmt.Errorf("the proxy's added time: %w", err)
	}
	if err := responder.FlushWithContext(ctx); err != nil {
		return ProxyAdded{}, fmt.Errorf("the proxy's added time: %w", err)
	}
	straight, err := connect(server, "harness-proxy-added-straight")
	if err != nil {
		return ProxyAdded{}, fmt.Errorf("the proxy's added time: %w", err)
	}
	defer straight.Close()
	through, err := connect(proxy.Addr(), "harness-proxy-added-through")
	if err != nil {
		return ProxyAdded{}, fmt.Errorf("the proxy's added time: %w", err)
	}
	defer through.Close()
	proxy.Record()
	body := make([]byte, proxyAddedBytes)
	var straightMS, throughMS []float64
	for range n {
		for _, c := range []struct {
			conn *nats.Conn
			ms   *[]float64
		}{{straight, &straightMS}, {through, &throughMS}} {
			sent := time.Now()
			if _, err := c.conn.RequestWithContext(ctx, proxyAddedSubject, body); err != nil {
				return ProxyAdded{}, fmt.Errorf("the proxy's added time: %w", err)
			}
			*c.ms = append(*c.ms, float64(time.Since(sent))/float64(time.Millisecond))
		}
	}
	var recordedMS []float64
	for _, r := range proxy.Take(true) {
		if r.Subject == proxyAddedSubject && r.ReplyAt != nil {
			recordedMS = append(recordedMS, float64(r.ReplyAt.Sub(r.ReadAt))/float64(time.Millisecond))
		}
	}
	out := ProxyAdded{Requests: n, Bytes: proxyAddedBytes, Straight: latencySummary(straightMS), Through: latencySummary(throughMS), Recorded: latencySummary(recordedMS)}
	if out.Recorded.Count > 0 && out.Straight.Count > 0 {
		out.AddedP50MS, out.AddedP99MS = new(*out.Recorded.P50MS-*out.Straight.P50MS), new(*out.Recorded.P99MS-*out.Straight.P99MS)
	}
	return out, nil
}

// measureProxyAdded measures ProxyAdded on the run's first server, as the operator of
// ENVOY_MAILBOXES' account, and keeps it in the record's cluster section.
func (w *loadWorkload) measureProxyAdded(ctx context.Context) error {
	server := w.opts.Servers[0]
	sign, err := w.native.operators[nativeaccounts.AccountOf(native.MailboxStream)].option()
	if err != nil {
		return fmt.Errorf("load workload: the proxy's added time: %w", err)
	}
	added, err := measureProxyAdded(ctx, server.hostPort(server.ClientPort), proxyAddedRequests, sign)
	if err != nil {
		return fmt.Errorf("load workload: %w", err)
	}
	w.recordMu.Lock()
	w.cluster["proxy_added"] = added
	w.recordMu.Unlock()
	return nil
}
