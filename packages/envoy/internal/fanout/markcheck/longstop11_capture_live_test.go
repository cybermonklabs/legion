//go:build natslive && markcheck_scaled

package markcheck

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/scan"
	"github.com/sjawhar/envoy/internal/fanout/service"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

const ls11Stream = "KV_envoy_fanout"
const ls11Prefix = "$KV.envoy_fanout."

type ls11Stored struct {
	Subject  string    `json:"subject"`
	Sequence uint64    `json:"seq"`
	Header   []byte    `json:"hdrs"`
	Data     []byte    `json:"data"`
	Time     time.Time `json:"time"`
}

type ls11State struct {
	Messages    uint64          `json:"messages"`
	Bytes       uint64          `json:"bytes"`
	First       uint64          `json:"first_seq"`
	Last        uint64          `json:"last_seq"`
	FirstTime   time.Time       `json:"first_ts"`
	LastTime    time.Time       `json:"last_ts"`
	Deleted     []uint64        `json:"deleted"`
	NumDeleted  uint64          `json:"num_deleted"`
	NumSubjects uint64          `json:"num_subjects"`
	Lost        json.RawMessage `json:"lost,omitempty"`
}

func (s *ls11State) UnmarshalJSON(data []byte) error {
	type state ls11State
	var decoded state
	if err := json.Unmarshal(data, &decoded); err != nil {
		return err
	}
	if len(decoded.Lost) != 0 {
		lost, err := json.Marshal(decoded.Lost)
		if err != nil {
			return err
		}
		if bytes.Equal(lost, []byte("null")) {
			decoded.Lost = nil
		} else {
			decoded.Lost = lost
		}
	}
	*s = ls11State(decoded)
	return nil
}

type ls11Baseline struct {
	At         time.Time
	ServerTime time.Time
	Leader     string
	Created    time.Time
	Config     []byte
	RawInfo    []byte
	State      ls11State
	Subjects   map[string]uint64
	Messages   []ls11Stored
}

type ls11Entry struct {
	Batch        string
	Ordinal      int
	Subject      string
	Header       []byte
	Data         []byte
	Server       string
	Client       uint64
	At           time.Time
	ExpectsReply bool
	Replies      []testnats.Answer
	Exchange     *fanouttest.Exchange
}

type ls11Batch struct {
	ID            string
	Entries       []ls11Entry
	FirstAnswers  []testnats.Answer
	CommitAnswers []testnats.Answer
	Outcome       string
	Disposition   string
}

type ls11Key struct {
	Subject string
	Present bool
	Message ls11Stored
}

type ls11Expiry struct {
	Message    ls11Stored
	Deadline   time.Time
	NoncePurge bool
}

type ls11Manifest struct {
	Version           int
	Source            string
	ServerVersions    []string
	ServerCommits     []string
	Settings          fanouttest.MarkSettings
	Holders           []string
	Stopped           time.Time
	Retired           time.Time
	Scheduled         time.Time
	Started           time.Time
	CutAt             time.Time
	CatchupTerminated time.Time
	CatchupExited     time.Time
	FanoutJoined      time.Time
	DrainError        string
	Frontier          time.Time
	Slack             int64
	Room              int64
	FieldBytes        int64
	FirstSource       uint64
	LastSource        uint64
	Candidate         ls11Batch
	Batches           []ls11Batch
	ProxyPublishes    []testnats.Publish
	Ingress           []testnats.IngressPublish
	ObservedServer    string
	ObservedClient    uint64
	Exchanges         []fanouttest.Exchange
	BeforeExpiry      ls11Baseline
	Expiries          []ls11Expiry
	Before            ls11Baseline
	After             ls11Baseline
	Keys              []ls11Key
	OwnerSubject      string
	OwnerRevision     uint64
	Owner             ls11Stored
	Checkpoint        ls11Stored
	SnapshotStarted   time.Time
	SnapshotEnded     time.Time
	SnapshotFile      string
	Resolved          bool
	Unresolved        string
	Acquisition       string
}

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

func ls11ReadBaseline(ctx context.Context, conn *natsgo.Conn) (ls11Baseline, error) {
	out := ls11Baseline{At: time.Now()}
	answer, err := conn.RequestWithContext(ctx, "$JS.API.STREAM.INFO."+ls11Stream, []byte(`{"deleted_details":true}`))
	if err != nil {
		return out, err
	}
	out.RawInfo = bytes.Clone(answer.Data)
	var info struct {
		Config  json.RawMessage `json:"config"`
		Created time.Time       `json:"created"`
		State   ls11State       `json:"state"`
		Time    time.Time       `json:"ts"`
		Cluster struct {
			Leader string `json:"leader"`
		} `json:"cluster"`
		Error *natsgo.APIError `json:"error"`
	}
	if err := json.Unmarshal(answer.Data, &info); err != nil {
		return out, err
	}
	if info.Error != nil {
		return out, info.Error
	}
	if info.Cluster.Leader == "" {
		return out, errors.New("stream info names no leader")
	}
	var cfg struct {
		MaxAge    int64             `json:"max_age"`
		Sources   []json.RawMessage `json:"sources"`
		Mirror    json.RawMessage   `json:"mirror"`
		Metadata  map[string]string `json:"metadata"`
		Retention string            `json:"retention"`
	}
	if err := json.Unmarshal(info.Config, &cfg); err != nil {
		return out, err
	}
	if cfg.MaxAge != 0 || len(cfg.Sources) != 0 || len(cfg.Mirror) != 0 && string(cfg.Mirror) != "null" || cfg.Retention != "limits" || cfg.Metadata[bus.StreamIDMetadataKey] == "" {
		return out, errors.New("fanout baseline is not an identified, age-free, unsourced limits stream")
	}
	out.Config, out.Created, out.State, out.Leader, out.ServerTime = bytes.Clone(info.Config), info.Created, info.State, info.Cluster.Leader, info.Time
	client := &bus.Client{Conn: conn}
	status, err := client.StreamStatus(ctx, ls11Stream, ls11Prefix+">")
	if err != nil {
		return out, err
	}
	out.Subjects = status.Subjects
	if status.Bytes != out.State.Bytes || status.FirstSequence != out.State.First || status.LastSequence != out.State.Last || status.LostMessages != 0 {
		return out, errors.New("leader status disagrees with the baseline stream info")
	}
	for next := out.State.First; next != 0 && next <= out.State.Last; {
		message, err := client.NextBySubject(ctx, ls11Stream, ls11Prefix+">", next)
		if errors.Is(err, bus.ErrNoMessage) {
			break
		}
		if err != nil {
			return out, err
		}
		if message.Sequence < next || message.Sequence > out.State.Last {
			return out, errors.New("message read moved outside the baseline range")
		}
		stored, found, err := ls11GetStored(ctx, conn, map[string]uint64{"seq": message.Sequence})
		if err != nil || !found {
			return out, fmt.Errorf("read raw stored sequence %d: found %t: %v", message.Sequence, found, err)
		}
		if stored.Subject != message.Subject || !bytes.Equal(stored.Data, message.Data) || !stored.Time.Equal(message.Time) {
			return out, errors.New("raw and guarded leader message reads disagree")
		}
		out.Messages = append(out.Messages, stored)
		next = message.Sequence + 1
	}
	if uint64(len(out.Messages)) != out.State.Messages {
		return out, errors.New("baseline inventory does not account for every stored message")
	}
	var storedBytes uint64
	counts := map[string]uint64{}
	for _, message := range out.Messages {
		counts[message.Subject]++
		storedBytes += uint64(topology.StoredRecordBytes(len(message.Subject), len(message.Header), len(message.Data)))
	}
	if storedBytes != out.State.Bytes || !reflect.DeepEqual(counts, out.Subjects) {
		return out, errors.New("baseline inventory does not account for the leader's bytes and subject counts")
	}
	return out, nil
}

func ls11GetStored(ctx context.Context, conn *natsgo.Conn, request any) (ls11Stored, bool, error) {
	body, err := json.Marshal(request)
	if err != nil {
		return ls11Stored{}, false, err
	}
	answer, err := conn.RequestWithContext(ctx, "$JS.API.STREAM.MSG.GET."+ls11Stream, body)
	if err != nil {
		return ls11Stored{}, false, err
	}
	var decoded struct {
		Message ls11Stored       `json:"message"`
		Error   *natsgo.APIError `json:"error"`
	}
	if err := json.Unmarshal(answer.Data, &decoded); err != nil {
		return ls11Stored{}, false, err
	}
	if decoded.Error != nil {
		if decoded.Error.ErrorCode == 10037 {
			return ls11Stored{}, false, nil
		}
		return ls11Stored{}, false, decoded.Error
	}
	if decoded.Message.Sequence == 0 {
		return ls11Stored{}, false, errors.New("stored message has no sequence")
	}
	return decoded.Message, true, nil
}

func ls11SameBaseline(a, b ls11Baseline) bool {
	return a.Leader == b.Leader && a.Created.Equal(b.Created) && bytes.Equal(a.Config, b.Config) && reflect.DeepEqual(a.State, b.State) && reflect.DeepEqual(a.Subjects, b.Subjects) && reflect.DeepEqual(a.Messages, b.Messages)
}

func ls11Expiries(b ls11Baseline) ([]ls11Expiry, error) {
	var out []ls11Expiry
	for _, message := range b.Messages {
		if len(message.Header) == 0 {
			continue
		}
		header, err := natsgo.DecodeHeadersMsg(message.Header)
		if err != nil {
			return nil, err
		}
		if raw := header.Get("Nats-TTL"); raw != "" && raw != "never" {
			ttl, err := time.ParseDuration(raw)
			if err != nil || ttl <= 0 {
				return nil, fmt.Errorf("unreadable TTL %q at %d", raw, message.Sequence)
			}
			out = append(out, ls11Expiry{Message: message, Deadline: message.Time.Add(ttl), NoncePurge: strings.HasPrefix(message.Subject, ls11Prefix+"nonce.") && header.Get("KV-Operation") == "PURGE" && ttl == time.Second})
		}
	}
	return out, nil
}

func ls11OnlyNonceExpiry(before, after ls11Baseline, expiries []ls11Expiry) error {
	if before.Leader != after.Leader || !bytes.Equal(before.Config, after.Config) || before.State.Last != after.State.Last {
		return errors.New("isolated stream changed other than a recorded nonce expiry")
	}
	allowed := map[uint64]ls11Expiry{}
	for _, expiry := range expiries {
		if expiry.NoncePurge {
			allowed[expiry.Message.Sequence] = expiry
		}
	}
	kept := map[uint64]ls11Stored{}
	for _, message := range after.Messages {
		kept[message.Sequence] = message
	}
	for _, message := range before.Messages {
		if current, ok := kept[message.Sequence]; ok {
			if !reflect.DeepEqual(current, message) {
				return errors.New("a stored message changed while nonce markers expired")
			}
			delete(kept, message.Sequence)
			continue
		}
		expiry, ok := allowed[message.Sequence]
		if !ok || after.ServerTime.Before(expiry.Deadline) {
			return fmt.Errorf("sequence %d vanished without its recorded nonce expiry", message.Sequence)
		}
	}
	if len(kept) != 0 {
		return errors.New("new stored messages appeared after persistent writer isolation")
	}
	return nil
}

func ls11JoinBatches(raw []testnats.Publish, ingress []testnats.IngressPublish, exchanges []fanouttest.Exchange) ([]ls11Batch, error) {
	key := func(batch string, ordinal int, subject string) string {
		return fmt.Sprintf("%s/%d/%s", batch, ordinal, subject)
	}
	headers := map[string][]byte{}
	for _, publish := range raw {
		if !strings.HasPrefix(publish.Subject, ls11Prefix) || len(publish.Header) == 0 {
			continue
		}
		header, err := natsgo.DecodeHeadersMsg(publish.Header)
		if err != nil {
			return nil, err
		}
		if batch := header.Get("Nats-Batch-Id"); batch != "" {
			ordinal, err := strconv.Atoi(header.Get("Nats-Batch-Sequence"))
			if err != nil || ordinal < 1 {
				return nil, errors.New("invalid proxy batch ordinal")
			}
			k := key(batch, ordinal, publish.Subject)
			if _, exists := headers[k]; exists {
				return nil, fmt.Errorf("duplicate proxy batch occurrence %s", k)
			}
			headers[k] = publish.Header
		}
	}
	requests := map[string]fanouttest.Exchange{}
	for _, exchange := range exchanges {
		if !strings.HasPrefix(exchange.Subject, ls11Prefix) || len(exchange.Header) == 0 {
			continue
		}
		header, err := natsgo.DecodeHeadersMsg(exchange.Header)
		if err != nil {
			return nil, err
		}
		batch := header.Get("Nats-Batch-Id")
		if batch == "" {
			continue
		}
		ordinal, err := strconv.Atoi(header.Get("Nats-Batch-Sequence"))
		if err != nil || ordinal < 1 {
			return nil, errors.New("invalid traced batch ordinal")
		}
		k := key(batch, ordinal, exchange.Subject)
		if _, exists := requests[k]; exists {
			return nil, fmt.Errorf("ambiguous traced request %s", k)
		}
		requests[k] = exchange
	}
	var batches []ls11Batch
	byID := map[string]int{}
	writer := ""
	for _, publish := range ingress {
		if !strings.HasPrefix(publish.Subject, ls11Prefix) {
			continue
		}
		batch := publish.Header.Get("Nats-Batch-Id")
		if batch == "" {
			continue
		}
		client := fmt.Sprintf("%s/%d", publish.Server, publish.Client)
		if writer != "" && writer != client {
			return nil, errors.New("fanout batch ingress spans writer connections")
		}
		writer = client
		ordinal, err := strconv.Atoi(publish.Header.Get("Nats-Batch-Sequence"))
		if err != nil || ordinal < 1 {
			return nil, errors.New("invalid ingress batch ordinal")
		}
		k := key(batch, ordinal, publish.Subject)
		rawHeader, ok := headers[k]
		if !ok {
			return nil, fmt.Errorf("ingress occurrence %s has no unique raw header", k)
		}
		delete(headers, k)
		parsed, err := natsgo.DecodeHeadersMsg(rawHeader)
		if err != nil || !reflect.DeepEqual(parsed, publish.Header) {
			return nil, fmt.Errorf("proxy/ingress header mismatch for %s", k)
		}
		commit := publish.Header.Get("Nats-Batch-Commit") != ""
		if commit && publish.Header.Get("Nats-Batch-Commit") != "1" {
			return nil, fmt.Errorf("invalid commit header for %s", k)
		}
		index, exists := byID[batch]
		if !exists {
			index = len(batches)
			byID[batch] = index
			batches = append(batches, ls11Batch{ID: batch})
		}
		b := &batches[index]
		if ordinal != len(b.Entries)+1 || b.Disposition != "" {
			return nil, fmt.Errorf("batch %s has a gap, duplicate ordinal or member after its terminal response", batch)
		}
		entry := ls11Entry{Batch: batch, Ordinal: ordinal, Subject: publish.Subject, Header: rawHeader, Data: publish.Data, Server: publish.Server, Client: publish.Client, At: publish.At, ExpectsReply: ordinal == 1 || commit}
		exchange, traced := requests[k]
		if entry.ExpectsReply != traced {
			return nil, fmt.Errorf("request/replyless disposition does not match trace for %s", k)
		}
		if traced {
			delete(requests, k)
			if !bytes.Equal(exchange.Header, rawHeader) || !bytes.Equal(exchange.Data, publish.Data) {
				return nil, fmt.Errorf("traced request differs from proxy header or ingress body for %s", k)
			}
			if len(exchange.Replies) != 1 || exchange.Wrote < 0 || exchange.Replies[0].Read <= exchange.Wrote {
				return nil, fmt.Errorf("missing, ambiguous or unordered reply for %s", k)
			}
			reply := exchange.Replies[0]
			if reply.Status != "" && reply.Status != "NATS/1.0" {
				return nil, fmt.Errorf("transport/status response for %s: %s", k, reply.Status)
			}
			if len(reply.Header) != 0 {
				header, err := natsgo.DecodeHeadersMsg(reply.Header)
				if err != nil || header.Get("Status") != "" {
					return nil, fmt.Errorf("unreadable or transport-status reply header for %s", k)
				}
			}
			entry.Exchange = &exchange
			entry.Replies = []testnats.Answer{{Header: reply.Header, Data: reply.Data}}
			if ordinal == 1 {
				b.FirstAnswers = entry.Replies
			}
			if commit {
				if ordinal > 1 && b.Entries[0].Exchange.Replies[0].Read >= exchange.Wrote {
					return nil, fmt.Errorf("batch %s committed before its opening acknowledgement", batch)
				}
				b.CommitAnswers = entry.Replies
				if publish.Subject == ls11Prefix+listenerwire.CheckpointKey(0) {
					b.Disposition = "answered checkpoint commit"
				} else {
					b.Disposition = "answered non-checkpoint commit"
				}
			} else if len(reply.Data) != 0 {
				b.Disposition = "refused at first member"
			} else if len(reply.Header) != 0 {
				return nil, fmt.Errorf("batch %s did not receive an empty opening acknowledgement", batch)
			}
		}
		b.Entries = append(b.Entries, entry)
	}
	if len(headers) != 0 || len(requests) != 0 {
		return nil, errors.New("proxy or traced batch work has no matching complete ingress; forwarded disposition is unresolved")
	}
	for i := range batches {
		b := &batches[i]
		if b.Disposition == "" {
			return batches, fmt.Errorf("batch %s has no terminal response/commit; no residual-batch equivalence is asserted", b.ID)
		}
		if len(b.Entries) > 1 && (len(b.FirstAnswers) != 1 || len(b.FirstAnswers[0].Data) != 0 || len(b.FirstAnswers[0].Header) != 0) {
			return nil, fmt.Errorf("batch %s did not receive an unambiguous empty opening acknowledgement", b.ID)
		}
		terminal := b.FirstAnswers[0]
		if len(b.CommitAnswers) != 0 {
			terminal = b.CommitAnswers[0]
		}
		var answer struct {
			Stream   string           `json:"stream"`
			Sequence uint64           `json:"seq"`
			Batch    string           `json:"batch"`
			Count    int              `json:"count"`
			Error    *natsgo.APIError `json:"error"`
		}
		if err := json.Unmarshal(terminal.Data, &answer); err != nil {
			return nil, fmt.Errorf("batch %s has an unreadable terminal reply: %w", b.ID, err)
		}
		if answer.Batch != "" && answer.Batch != b.ID || answer.Count != 0 && answer.Count != len(b.Entries) {
			return nil, fmt.Errorf("batch %s terminal reply carries another batch identity or count", b.ID)
		}
		if answer.Error == nil && (len(b.CommitAnswers) != 1 || answer.Stream != ls11Stream || answer.Batch != b.ID || answer.Count != len(b.Entries) || answer.Sequence == 0) {
			return nil, fmt.Errorf("batch %s terminal acknowledgement identifies another batch", b.ID)
		}
	}
	return batches, nil
}

func ls11Correlate(m *ls11Manifest, holder string) error {
	last := m.Candidate.Entries[len(m.Candidate.Entries)-1]
	if last.Subject != ls11Prefix+listenerwire.CheckpointKey(0) || len(m.Candidate.CommitAnswers) != 1 {
		return errors.New("candidate has no checkpoint terminal reply")
	}
	if len(m.Candidate.CommitAnswers[0].Header) != 0 {
		header, err := natsgo.DecodeHeadersMsg(m.Candidate.CommitAnswers[0].Header)
		if err != nil || header.Get("Status") != "" {
			return errors.New("candidate commit has an unreadable or transport-status reply")
		}
	}
	var terminal struct {
		Error *natsgo.APIError `json:"error"`
	}
	if err := json.Unmarshal(m.Candidate.CommitAnswers[0].Data, &terminal); err != nil {
		return err
	}
	if terminal.Error == nil || terminal.Error.ErrorCode != 10077 || terminal.Error.Description != "maximum bytes exceeded" {
		return fmt.Errorf("candidate terminal reply is not an actual maximum-bytes refusal: %s", m.Candidate.CommitAnswers[0].Data)
	}
	m.OwnerSubject = ls11Prefix + store.OwnerKey(0)
	for _, entry := range m.Candidate.Entries {
		header, err := natsgo.DecodeHeadersMsg(entry.Header)
		if err != nil {
			return err
		}
		if header.Get("Nats-Expected-Stream") != ls11Stream || header.Get("Nats-Expected-Last-Subject-Sequence-Subject") != m.OwnerSubject {
			return errors.New("candidate does not carry the actual common owner condition")
		}
		revision, err := strconv.ParseUint(header.Get("Nats-Expected-Last-Subject-Sequence"), 10, 64)
		if err != nil || revision == 0 || m.OwnerRevision != 0 && revision != m.OwnerRevision {
			return errors.New("candidate owner revisions disagree")
		}
		m.OwnerRevision = revision
		key := ls11Key{Subject: entry.Subject}
		for _, message := range m.Before.Messages {
			if message.Subject == entry.Subject {
				key.Present, key.Message = true, message
			}
		}
		m.Keys = append(m.Keys, key)
	}
	for _, message := range m.Before.Messages {
		if message.Subject == m.OwnerSubject {
			m.Owner = message
		}
		if message.Subject == last.Subject {
			m.Checkpoint = message
		}
	}
	if m.Owner.Sequence != m.OwnerRevision {
		return errors.New("candidate expected owner revision does not match the stored baseline")
	}
	candidateCheckpoint, err := listenerwire.DecodeFanout[listenerwire.FanoutCheckpoint](last.Data)
	if err != nil {
		return err
	}
	owner, err := listenerwire.DecodeFanout[listenerwire.FanoutOwner](m.Owner.Data)
	if err != nil || owner.Holder != holder || string(owner.Phase) != "active" {
		return fmt.Errorf("stored owner is not the captured active holder: %+v, %v", owner, err)
	}
	cp, err := listenerwire.DecodeFanout[listenerwire.FanoutCheckpoint](m.Checkpoint.Data)
	if err != nil || cp.SourceSeq >= m.FirstSource || !cp.EndsFrontierAt.Equal(m.Frontier) {
		return fmt.Errorf("stored checkpoint does not match the constrained held baseline: %+v, %v", cp, err)
	}
	if candidateCheckpoint.SourceStreamID != cp.SourceStreamID || candidateCheckpoint.MailboxStreamID != cp.MailboxStreamID || candidateCheckpoint.PassStreamID != cp.PassStreamID || candidateCheckpoint.PassControlStreamID != cp.PassControlStreamID {
		return errors.New("candidate and stored checkpoint stream identities differ")
	}
	return nil
}
