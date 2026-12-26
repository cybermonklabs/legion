//go:build natslive && markcheck_scaled

package markcheck

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/scan"
	"github.com/sjawhar/envoy/internal/fanout/service"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func TestMarksLongStop11CandidateCapture(t *testing.T) {
	dir := os.Getenv("LONGSTOP11_ARTIFACT_DIR")
	source := os.Getenv("LONGSTOP11_SOURCE_COMMIT")
	if dir == "" || source == "" {
		t.Skip("requires the source-reviewed LongStop11 runner and artifact directory")
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	m := ls11Manifest{Version: 1, Source: source, SnapshotFile: "fanout.snapshot.json", Acquisition: "remaining: independent multi-stream stored-checkpoint acquisition, fences, liveness and source-consumer/progress disposition"}
	defer func() {
		data, err := json.MarshalIndent(m, "", "  ")
		if err == nil {
			err = os.WriteFile(filepath.Join(dir, "capture.json"), data, 0o600)
		}
		if err != nil {
			t.Errorf("write capture manifest: %v", err)
		}
	}()
	unresolved := func(err error) {
		m.Unresolved = err.Error()
		t.Fatalf("unresolved capture: %v", err)
	}
	r := StartRig(t, RigOptions{MarksMaxBytes: 64 << 10})
	h := &heldRun{r: r, l: longStopOf(r.Settings), scraper: startLagScraper(t)}
	h.f = h.start(t, r.FanoutOptions(h.holder()))
	r.AwaitMarksOn(t, h.f)
	allowMarkerTTLs(t, r)
	catchup := r.StartCatchup(t, h.l.catchupArgs()...)
	h.contexts = []*fanouttest.HeadContext{r.Context(heldSession, 1, 1), r.Context(heldSession, 2, 1)}
	registerContexts(t, r, h.contexts...)
	_, marked := r.MarkApplied(t, heldSession, 1, 1)
	r.AwaitCheckpointPast(t, 0, marked)
	m.Settings = r.Settings
	m.Slack = measureCheckpointSlack(t, r)
	h.stop(t)
	m.Stopped, m.Retired = h.stopped, h.retired
	m.Scheduled = h.stopped.Add(h.l.keep - h.l.threshold + h.l.threshold/5)
	r.FillMarks(t)
	identity := r.StreamIdentity(t, "KV_"+native.MarksBucket) + "-2"
	fanouttest.Reidentify(t, r.Ops, native.MarksBucket, identity, "long-stop-"+identity)
	writes := &KeyWatch{}
	r.WatchKeys(t, writes, native.FanoutBucket, listenerwire.CheckpointKey(0))

	var publishes *testnats.RecordedPublishes
	var ingress []*testnats.ClientIngress
	for _, server := range r.Servers {
		version, commit := testnats.ReadServerInfo(t, server.URL())
		m.ServerVersions = append(m.ServerVersions, version)
		m.ServerCommits = append(m.ServerCommits, commit)
		ingress = append(ingress, server.RecordClientPublishes(t, ls11Prefix))
	}
	opts := h.quietOptions()
	var pinned *store.PinnedClient
	at := h.stopped.Add(h.l.keep - h.l.threshold + h.l.threshold/5)
	testwait.Span(t, time.Until(at), "fan-out stays stopped until S + K - T and a fifth of T")
	proxy := testnats.StartProxy(t, r.Servers[0].URL())
	publishes = proxy.RecordPublishes(ls11Prefix)
	trace := &fanouttest.SocketTrace{}
	conn, err := testnats.AwaitConnectSeed(t, proxy.URL(), "", append(r.Fanout.Options(t),
		trace.Dialer(), natsgo.CustomInboxPrefix(store.InboxPrefix), natsgo.MaxReconnects(-1), natsgo.ReconnectWait(time.Second),
		func(options *natsgo.Options) error {
			options.AllowReconnect = true
			return nil
		})...)
	if err != nil {
		unresolved(err)
	}
	t.Cleanup(conn.Close)
	testwait.Until(t, "the observed ordinary writer to connect", func() (natsgo.Status, bool) { status := conn.Status(); return status, status == natsgo.CONNECTED })
	m.ObservedServer = conn.ConnectedServerId()
	m.ObservedClient, err = conn.GetClientID()
	if err != nil {
		unresolved(err)
	}
	pinned = r.KeepPinned(t, proxy.URL())
	opts.Pinned = pinned
	f := &Fanout{Holder: opts.Settings.Holder, Proxy: proxy, conn: conn, owners: map[uint32]*scan.Partition{}}
	turn := opts.HoldHooks.Turn
	opts.HoldHooks.Turn = func(ctx context.Context, partition uint32, p *scan.Partition) {
		f.mu.Lock()
		f.owners[partition] = p
		f.mu.Unlock()
		if turn != nil {
			turn(ctx, partition, p)
		}
	}
	f.Service, err = service.Run(conn, opts)
	if err != nil {
		unresolved(err)
	}
	t.Cleanup(func() { f.Stop(t) })
	h.f = f
	h.scraper.Watch(t, f)
	h.started = time.Now()
	if h.started.Sub(h.stopped) >= h.l.keep {
		unresolved(errors.New("late fan-out did not start before S + K"))
	}
	m.Started, m.Holders = h.started, []string{"fanout-1", h.f.Holder}
	h.awaitGate(t, "the late replica's reconcile gate to hold ends", false)
	m.Frontier = awaitFrontier(t, r, "the held gate's persisted ends frontier", 0)
	rawAt, err := json.Marshal(m.Frontier)
	if err != nil {
		unresolved(err)
	}
	m.FieldBytes = int64(len(`,"ends_frontier_at":`) + len(rawAt))
	if m.FieldBytes <= 24 {
		unresolved(fmt.Errorf("frontier field has only %d bytes", m.FieldBytes))
	}
	withField := checkpointStoredBytes(t, r, 0)
	m.Room = withField - m.FieldBytes + m.Slack + 8
	if m.Room >= withField+m.Slack-8 {
		unresolved(fmt.Errorf("setup room %d does not preserve the LongStop11 constraint", m.Room))
	}
	raise := fanouttest.FillFanoutTo(t, r.Ops, m.Room)
	defer raise()
	for i := range 3 {
		seq, err := r.Senders.Daemon(testnats.Context(t), "ses_longstop_11_unfollowed", []byte(`{"test":"unfollowed `+strconv.Itoa(i)+`"}`))
		if err != nil {
			unresolved(err)
		}
		if m.FirstSource == 0 {
			m.FirstSource = seq
		}
		m.LastSource = seq
	}
	testwait.Span(t, 3*store.CheckpointEvery, "the original constrained checkpoint-attempt interval")
	if got := r.Checkpoint(t, 0); got >= m.FirstSource {
		unresolved(fmt.Errorf("constrained checkpoint reached %d, passing source %d", got, m.FirstSource))
	}
	h.scraper.Watch(t, nil)
	m.CutAt = time.Now()
	h.f.Proxy.Cut()
	h.f.Proxy.RefuseConnects()
	h.f.conn.Close()
	pinned.Close()
	h.f.once.Do(func() {
		ctx, cancel := context.WithTimeout(testnats.Context(t), 10*time.Second)
		defer cancel()
		if err := h.f.Service.Drain(ctx); err != nil {
			m.DrainError = err.Error()
		}
	})
	select {
	case <-h.f.Service.Done():
		m.FanoutJoined = time.Now()
	case <-testnats.Context(t).Done():
		unresolved(errors.New("cut fan-out did not join"))
	}
	m.CatchupTerminated = catchup.Terminate(t)
	catchup.WaitExit(t, "the bounded candidate capture")
	m.CatchupExited = time.Now()
	r.Owner.Stop()
	m.ProxyPublishes = publishes.Publishes()
	for _, recorder := range ingress {
		m.Ingress = append(m.Ingress, recorder.Publishes(t)...)
	}
	slices.SortStableFunc(m.Ingress, func(a, b testnats.IngressPublish) int { return a.At.Compare(b.At) })
	m.Exchanges = trace.Exchanges()
	if conn.Stats().Reconnects != 0 {
		unresolved(errors.New("observed ordinary storage connection reconnected"))
	}
	for _, publish := range m.Ingress {
		if publish.Header.Get("Nats-Batch-Id") != "" && (publish.Server != m.ObservedServer || publish.Client != m.ObservedClient) {
			unresolved(errors.New("fanout batch ingress came from a client other than the traced ordinary storage connection"))
		}
	}

	m.BeforeExpiry, err = ls11ReadBaseline(testnats.Context(t), r.Ops.Conn(ls11Stream))
	if err != nil {
		unresolved(err)
	}
	m.Expiries, err = ls11Expiries(m.BeforeExpiry)
	if err != nil {
		unresolved(err)
	}
	if slices.ContainsFunc(m.Expiries, func(e ls11Expiry) bool { return e.NoncePurge }) {
		var expired ls11Baseline
		testwait.Until(t, "the actual recorded nonce purge markers to leave the isolated stream", func() (string, bool) {
			expired, err = ls11ReadBaseline(testnats.Context(t), r.Ops.Conn(ls11Stream))
			if err != nil {
				unresolved(err)
			}
			if err := ls11OnlyNonceExpiry(m.BeforeExpiry, expired, m.Expiries); err != nil {
				unresolved(err)
			}
			for _, message := range expired.Messages {
				for _, expiry := range m.Expiries {
					if expiry.NoncePurge && expiry.Message.Sequence == message.Sequence {
						return message.Subject, false
					}
				}
			}
			return "recorded nonce markers have expired", true
		})
	}
	m.Before, err = ls11ReadBaseline(testnats.Context(t), r.Ops.Conn(ls11Stream))
	if err != nil {
		unresolved(err)
	}
	if err := ls11OnlyNonceExpiry(m.BeforeExpiry, m.Before, m.Expiries); err != nil {
		unresolved(err)
	}
	m.SnapshotStarted = time.Now()
	snapshot, err := testnats.SnapshotStream(testnats.Context(t), r.Ops.Conn(ls11Stream), ls11Stream)
	m.SnapshotEnded = time.Now()
	if err != nil {
		unresolved(err)
	}
	m.After, err = ls11ReadBaseline(testnats.Context(t), r.Ops.Conn(ls11Stream))
	if err != nil {
		unresolved(err)
	}
	if !ls11SameBaseline(m.Before, m.After) {
		unresolved(errors.New("leader/configuration/messages/bytes/sequences changed across the snapshot bracket"))
	}
	m.Batches, err = ls11JoinBatches(m.ProxyPublishes, m.Ingress, m.Exchanges)
	if err != nil {
		unresolved(err)
	}
	for i := range m.Batches {
		batch := &m.Batches[i]
		answers := batch.CommitAnswers
		if len(answers) == 0 {
			answers = batch.FirstAnswers
		}
		if len(answers) == 0 {
			batch.Outcome = "unanswered"
			continue
		}
		terminal := answers[len(answers)-1]
		if len(terminal.Data) == 0 {
			batch.Outcome = "open batch without commit"
			continue
		}
		var actual struct {
			Error *natsgo.APIError `json:"error"`
		}
		if err := json.Unmarshal(terminal.Data, &actual); err != nil {
			batch.Outcome = "unreadable response"
			continue
		}
		switch {
		case actual.Error == nil:
			batch.Outcome = "acknowledgement; retained for baseline correlation"
		case actual.Error.ErrorCode == 10077 && actual.Error.Description == "maximum bytes exceeded":
			batch.Outcome = "maximum-bytes refusal"
		case actual.Error.ErrorCode == 10071 || actual.Error.ErrorCode == 10164:
			batch.Outcome = "wrong revision"
		default:
			batch.Outcome = "other server refusal"
		}
	}
	for _, batch := range m.Batches {
		if len(batch.Entries) == 0 || batch.Disposition != "answered checkpoint commit" || batch.Outcome != "maximum-bytes refusal" {
			continue
		}
		last := batch.Entries[len(batch.Entries)-1]
		cp, decodeErr := listenerwire.DecodeFanout[listenerwire.FanoutCheckpoint](last.Data)
		if decodeErr == nil && cp.SourceSeq >= m.LastSource && cp.EndsFrontierAt.Equal(m.Frontier) {
			m.Candidate = batch
		}
	}
	if len(m.Candidate.Entries) == 0 {
		unresolved(errors.New("no complete observed candidate reaches all three sources with the held frontier"))
	}
	if err := ls11Correlate(&m, h.f.Holder); err != nil {
		unresolved(err)
	}
	file, err := os.OpenFile(filepath.Join(dir, m.SnapshotFile), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		unresolved(err)
	}
	writeErr := testnats.WriteStreamSnapshot(file, snapshot)
	closeErr := file.Close()
	if err := errors.Join(writeErr, closeErr); err != nil {
		unresolved(err)
	}
	m.Resolved = true
	t.Logf("captured batch %s with %d entries; snapshot bracket %s to %s; acquisition remains separate", m.Candidate.ID, len(m.Candidate.Entries), m.SnapshotStarted.Format(time.RFC3339Nano), m.SnapshotEnded.Format(time.RFC3339Nano))
}
