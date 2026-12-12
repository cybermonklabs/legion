//go:build intake_harness && unix

package harness

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/intake/stores"
)

// tenfoldLog is one durable JSON-lines evidence file under the run directory. Each line is
// written under its lock and the buffer is flushed and synced at least once a second, so a pod
// that dies mid-run keeps all but the last second.
type tenfoldLog struct {
	mu     sync.Mutex
	file   *os.File
	buffer *bufio.Writer
	path   string
	err    error
}

func tenfoldOpenLog(t testing.TB, dir, name string) *tenfoldLog {
	t.Helper()
	path := filepath.Join(dir, name)
	file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	l := &tenfoldLog{file: file, buffer: bufio.NewWriterSize(file, 1<<20), path: path}
	done := make(chan struct{})
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		tick := time.NewTicker(time.Second)
		defer tick.Stop()
		for {
			select {
			case <-tick.C:
				l.flush()
			case <-done:
				return
			}
		}
	}()
	t.Cleanup(func() {
		close(done)
		<-stopped
		l.flush()
		l.mu.Lock()
		defer l.mu.Unlock()
		if err := l.file.Close(); err != nil && l.err == nil {
			l.err = err
		}
		if l.err != nil {
			t.Errorf("evidence file %s: %v", l.path, l.err)
		}
	})
	return l
}

// Write appends value as one JSON line.
func (l *tenfoldLog) Write(value any) {
	data, err := json.Marshal(value)
	l.mu.Lock()
	defer l.mu.Unlock()
	if err == nil {
		data = append(data, '\n')
		_, err = l.buffer.Write(data)
	}
	if err != nil && l.err == nil {
		l.err = err
	}
}

func (l *tenfoldLog) flush() {
	l.mu.Lock()
	defer l.mu.Unlock()
	if err := l.buffer.Flush(); err != nil && l.err == nil {
		l.err = err
	}
	if err := l.file.Sync(); err != nil && l.err == nil {
		l.err = err
	}
}

// tenfoldStore is one stream the stage reads the use of: an intake store of stores.Declared, by
// the stream that holds it, or ENVOY_CI_EVENTS, which is no intake store and is read for the
// record and the fault's integrity alone.
type tenfoldStore struct {
	Name   string
	Stream string
	Intake bool
}

// tenfoldStores is every declared intake store and ENVOY_CI_EVENTS.
func tenfoldStores() []tenfoldStore {
	var out []tenfoldStore
	for _, store := range stores.Declared(stores.Copies) {
		stream := store.Name
		switch {
		case store.KeyValue != nil:
			stream = "KV_" + store.KeyValue.Bucket
		case store.Object != nil:
			stream = "OBJ_" + store.Object.Bucket
		}
		out = append(out, tenfoldStore{Name: store.Name, Stream: stream, Intake: true})
	}
	return append(out, tenfoldStore{Name: bus.CIEventsStream, Stream: bus.CIEventsStream})
}

// tenfoldReading is one read of a store's use from its stream's leader.
type tenfoldReading struct {
	Store    string    `json:"store"`
	AskedAt  time.Time `json:"asked_at"`
	ReadAt   time.Time `json:"read_at"`
	Window   string    `json:"window"`
	Bytes    uint64    `json:"bytes"`
	Msgs     uint64    `json:"msgs"`
	LastSeq  uint64    `json:"last_seq"`
	MaxBytes int64     `json:"max_bytes"`
	MaxMsgs  int64     `json:"max_msgs"`
	// Use is the larger of bytes over the byte limit and messages over the message limit, each
	// where the store has that limit; -1 for a store with neither.
	Use   float64 `json:"use"`
	Error string  `json:"error,omitempty"`
}

// tenfoldMax is the largest use read of one store in one window, with when it was read.
type tenfoldMax struct {
	Reading  tenfoldReading `json:"largest"`
	Readings int            `json:"readings"`
	Failed   int            `json:"failed_reads"`
	// LongestGap is the longest span between two successful reads in the window, its first read
	// counted from the window's start.
	LongestGap time.Duration `json:"longest_gap_ns"`
	First      time.Time     `json:"first_read_at"`
	Last       time.Time     `json:"last_read_at"`
	previous   time.Time
}

// tenfoldStoreSampler reads every store's use from its leader twice a second, each read in a
// goroutine of its own so a slow read delays no other, writes every reading, and keeps the
// largest of each store in each window the stage opens.
type tenfoldStoreSampler struct {
	js     nats.JetStreamContext
	log    *tenfoldLog
	stores []tenfoldStore

	mu      sync.Mutex
	windows map[string]map[string]*tenfoldMax
	open    map[string]bool
}

func tenfoldStartStoreSampler(t testing.TB, js nats.JetStreamContext, log *tenfoldLog) *tenfoldStoreSampler {
	t.Helper()
	s := &tenfoldStoreSampler{js: js, log: log, stores: tenfoldStores(), windows: map[string]map[string]*tenfoldMax{}, open: map[string]bool{}}
	ctx, cancel := context.WithCancel(context.Background())
	var reads sync.WaitGroup
	t.Cleanup(func() { cancel(); reads.Wait() })
	for _, store := range s.stores {
		inFlight := make(chan struct{}, 4)
		reads.Add(1)
		go func() {
			defer reads.Done()
			tick := time.NewTicker(500 * time.Millisecond)
			defer tick.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-tick.C:
				}
				select {
				case inFlight <- struct{}{}:
				default:
					// Four reads of this store are unanswered: count the skipped tick as a failure.
					s.record(tenfoldReading{Store: store.Name, AskedAt: time.Now(), ReadAt: time.Now(), Error: "four earlier reads still unanswered"})
					continue
				}
				reads.Add(1)
				go func() {
					defer reads.Done()
					defer func() { <-inFlight }()
					s.record(s.read(ctx, store))
				}()
			}
		}()
	}
	return s
}

// read reads one store's state and limits from its stream's leader.
func (s *tenfoldStoreSampler) read(ctx context.Context, store tenfoldStore) tenfoldReading {
	reading := tenfoldReading{Store: store.Name, AskedAt: time.Now()}
	asking, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	info, err := s.js.StreamInfo(store.Stream, nats.Context(asking))
	reading.ReadAt = time.Now()
	if err != nil {
		reading.Error = err.Error()
		return reading
	}
	reading.Bytes, reading.Msgs, reading.LastSeq = info.State.Bytes, info.State.Msgs, info.State.LastSeq
	reading.MaxBytes, reading.MaxMsgs = info.Config.MaxBytes, info.Config.MaxMsgs
	reading.Use = -1
	if info.Config.MaxBytes > 0 {
		reading.Use = float64(info.State.Bytes) / float64(info.Config.MaxBytes)
	}
	if info.Config.MaxMsgs > 0 {
		reading.Use = max(reading.Use, float64(info.State.Msgs)/float64(info.Config.MaxMsgs))
	}
	return reading
}

func (s *tenfoldStoreSampler) record(reading tenfoldReading) {
	s.mu.Lock()
	names := make([]string, 0, len(s.open))
	for window := range s.open {
		names = append(names, window)
	}
	sort.Strings(names)
	reading.Window = strings.Join(names, ",")
	for _, window := range names {
		m := s.windows[window][reading.Store]
		if m == nil {
			continue
		}
		if reading.Error != "" {
			m.Failed++
			continue
		}
		m.Readings++
		if reading.ReadAt.After(m.previous) {
			if gap := reading.ReadAt.Sub(m.previous); gap > m.LongestGap {
				m.LongestGap = gap
			}
			m.previous = reading.ReadAt
		}
		if m.First.IsZero() {
			m.First = reading.ReadAt
		}
		m.Last = reading.ReadAt
		if m.Readings == 1 || reading.Use > m.Reading.Use {
			m.Reading = reading
		}
	}
	s.mu.Unlock()
	s.log.Write(reading)
}

// Open starts a window: from now on each store's largest use and longest read gap are kept.
func (s *tenfoldStoreSampler) Open(window string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	stores := map[string]*tenfoldMax{}
	for _, store := range s.stores {
		stores[store.Name] = &tenfoldMax{previous: now}
	}
	s.windows[window] = stores
	s.open[window] = true
}

// Close ends a window and answers each store's largest reading in it, the span from the last
// successful read to the close counted as a gap too.
func (s *tenfoldStoreSampler) Close(window string) map[string]tenfoldMax {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.open, window)
	now := time.Now()
	out := map[string]tenfoldMax{}
	for name, m := range s.windows[window] {
		if gap := now.Sub(m.previous); gap > m.LongestGap {
			m.LongestGap = gap
		}
		out[name] = *m
	}
	return out
}

// tenfoldDurable is one read of an intake durable's consumer info.
type tenfoldDurable struct {
	Durable        string    `json:"durable"`
	ReadAt         time.Time `json:"read_at"`
	NumPending     uint64    `json:"num_pending"`
	NumAckPending  int       `json:"num_ack_pending"`
	NumRedelivered int       `json:"num_redelivered"`
	Delivered      uint64    `json:"delivered_stream_seq"`
	DeliveredCount uint64    `json:"delivered_consumer_seq"`
	AckFloor       uint64    `json:"ack_floor_stream_seq"`
	Error          string    `json:"error,omitempty"`
}

// tenfoldDurableSampler reads the GitHub, Slack and pending durables once a second.
type tenfoldDurableSampler struct {
	js  nats.JetStreamContext
	log *tenfoldLog

	mu     sync.Mutex
	latest map[string]tenfoldDurable
	// zeroAt is the first read time, at or after armed, at which both delivery durables held no
	// delivery waiting to be taken; longestGap is the longest span from armed between two
	// successful reads of both delivery durables, until zeroAt.
	armed      time.Time
	zeroAt     time.Time
	github     tenfoldDurable
	slack      tenfoldDurable
	previousOK time.Time
	longestGap time.Duration
}

func tenfoldStartDurableSampler(t testing.TB, js nats.JetStreamContext, log *tenfoldLog) *tenfoldDurableSampler {
	t.Helper()
	s := &tenfoldDurableSampler{js: js, log: log, latest: map[string]tenfoldDurable{}}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	t.Cleanup(func() { cancel(); <-done })
	go func() {
		defer close(done)
		tick := time.NewTicker(time.Second)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
			}
			s.readAll(ctx)
		}
	}()
	return s
}

func (s *tenfoldDurableSampler) readAll(ctx context.Context) {
	reads := [...]struct{ stream, durable string }{
		{bus.IntakeDeliveriesStream, bus.IntakeGitHubDurable},
		{bus.IntakeDeliveriesStream, bus.IntakeSlackDurable},
		{bus.IntakeCIPendingStream, bus.IntakeCIPendingDurable},
	}
	var got [len(reads)]tenfoldDurable
	var requests sync.WaitGroup
	requests.Add(len(reads))
	for i, r := range reads {
		go func() {
			defer requests.Done()
			got[i] = tenfoldReadDurable(ctx, s.js, r.stream, r.durable)
		}()
	}
	requests.Wait()
	// Request completion order must not change the evidence's GitHub, Slack, pending order.
	for _, d := range got {
		s.log.Write(d)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, d := range got {
		if d.Error == "" {
			s.latest[d.Durable] = d
		}
	}
	github, slack := got[0], got[1]
	if s.armed.IsZero() || !s.zeroAt.IsZero() || github.Error != "" || slack.Error != "" || github.ReadAt.Before(s.armed) || slack.ReadAt.Before(s.armed) {
		return
	}
	readAt := github.ReadAt
	if slack.ReadAt.After(readAt) {
		readAt = slack.ReadAt
	}
	if gap := readAt.Sub(s.previousOK); gap > s.longestGap {
		s.longestGap = gap
	}
	s.previousOK = readAt
	if github.NumPending == 0 && slack.NumPending == 0 {
		s.zeroAt, s.github, s.slack = readAt, github, slack
	}
}

func tenfoldReadDurable(ctx context.Context, js nats.JetStreamContext, stream, durable string) tenfoldDurable {
	d := tenfoldDurable{Durable: durable}
	if err := ctx.Err(); err != nil {
		d.ReadAt = time.Now()
		d.Error = err.Error()
		return d
	}
	asking, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	info, err := js.ConsumerInfo(stream, durable, nats.Context(asking))
	d.ReadAt = time.Now()
	if err != nil {
		d.Error = err.Error()
		return d
	}
	d.NumPending, d.NumAckPending, d.NumRedelivered = info.NumPending, info.NumAckPending, info.NumRedelivered
	d.Delivered, d.DeliveredCount, d.AckFloor = info.Delivered.Stream, info.Delivered.Consumer, info.AckFloor.Stream
	return d
}

// ArmBacklog starts looking for the first read at which neither delivery durable holds a
// delivery waiting to be taken.
func (s *tenfoldDurableSampler) ArmBacklog(at time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.armed, s.zeroAt, s.previousOK, s.longestGap = at, time.Time{}, at, 0
}

// BacklogZero answers the first such read, if one came, and the longest span between two
// successful reads of the backlog until then.
func (s *tenfoldDurableSampler) BacklogZero() (time.Time, tenfoldDurable, tenfoldDurable, time.Duration, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	gap := s.longestGap
	if s.zeroAt.IsZero() && !s.armed.IsZero() {
		gap = max(gap, time.Since(s.previousOK))
	}
	return s.zeroAt, s.github, s.slack, gap, !s.zeroAt.IsZero()
}

// Latest answers the durable's latest successful read.
func (s *tenfoldDurableSampler) Latest(durable string) (tenfoldDurable, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	d, ok := s.latest[durable]
	return d, ok
}

// tenfoldMetrics is one scrape of the processor's metrics the stage reads: each selected
// series, by its whole exposition key (name and labels).
type tenfoldMetrics struct {
	Generation int                `json:"generation"`
	ReadAt     time.Time          `json:"read_at"`
	Series     map[string]float64 `json:"series"`
	Error      string             `json:"error,omitempty"`
}

// tenfoldMetricNames are the processor's series the stage reads (the spec's "Names a reader
// needs"), by name.
var tenfoldMetricNames = []string{
	"envoy_intake_processed_total",
	"envoy_intake_ci_gaps_total",
	"envoy_intake_ci_published_total",
	"envoy_intake_ci_pending_copies",
	"envoy_intake_store_full_refusals_total",
	"envoy_intake_late_copies_total",
	"envoy_intake_unlisted_hook_deliveries_total",
	// The receiver's count of each request by outcome, read once at the end for the record.
	"envoy_intake_deliveries_total",
}

// Sum is the sum of the series of name whose labels hold each of the label pairs given.
func (m tenfoldMetrics) Sum(name string, labels ...string) float64 {
	var total float64
	for key, value := range m.Series {
		series, rest, _ := strings.Cut(key, "{")
		if series != name {
			continue
		}
		match := true
		for i := 0; i+1 < len(labels); i += 2 {
			if !strings.Contains(rest, labels[i]+`="`+labels[i+1]+`"`) {
				match = false
				break
			}
		}
		if match {
			total += value
		}
	}
	return total
}

// tenfoldScrape reads the selected series from a program's metrics address.
func tenfoldScrape(ctx context.Context, address string, generation int) tenfoldMetrics {
	m := tenfoldMetrics{Generation: generation, Series: map[string]float64{}}
	if err := ctx.Err(); err != nil {
		m.ReadAt = time.Now()
		m.Error = err.Error()
		return m
	}
	asking, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	request, err := http.NewRequestWithContext(asking, http.MethodGet, "http://"+address+"/metrics", nil)
	if err == nil {
		var response *http.Response
		response, err = localHTTP.Do(request)
		if err == nil {
			defer response.Body.Close()
			if response.StatusCode != http.StatusOK {
				err = fmt.Errorf("metrics answered %d", response.StatusCode)
			} else {
				err = tenfoldParseMetrics(response.Body, m.Series)
			}
		}
	}
	m.ReadAt = time.Now()
	if err != nil {
		m.Error = err.Error()
	}
	return m
}

// tenfoldParseMetrics reads the Prometheus text exposition, keeping the samples of the selected
// names under their key as written.
func tenfoldParseMetrics(body io.Reader, into map[string]float64) error {
	scanner := bufio.NewScanner(body)
	scanner.Buffer(make([]byte, 64<<10), 4<<20)
	for scanner.Scan() {
		line := scanner.Text()
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		at := strings.LastIndexByte(line, ' ')
		if at < 0 {
			continue
		}
		key := line[:at]
		name, _, _ := strings.Cut(key, "{")
		selected := false
		for _, want := range tenfoldMetricNames {
			if name == want {
				selected = true
				break
			}
		}
		if !selected {
			continue
		}
		value, err := strconv.ParseFloat(line[at+1:], 64)
		if err != nil {
			return fmt.Errorf("metric line %q: %w", line, err)
		}
		into[key] = value
	}
	return scanner.Err()
}

// tenfoldMetricsSampler scrapes the processor's current generation every five seconds.
type tenfoldMetricsSampler struct {
	log *tenfoldLog

	mu         sync.Mutex
	address    string
	generation int
	latest     tenfoldMetrics
	maxGaps    float64
	maxGapsAt  tenfoldMetrics
}

func tenfoldStartMetricsSampler(t testing.TB, log *tenfoldLog) *tenfoldMetricsSampler {
	t.Helper()
	s := &tenfoldMetricsSampler{log: log}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	t.Cleanup(func() { cancel(); <-done })
	go func() {
		defer close(done)
		tick := time.NewTicker(5 * time.Second)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
			}
			s.mu.Lock()
			address, generation := s.address, s.generation
			s.mu.Unlock()
			if address == "" {
				continue
			}
			s.observe(tenfoldScrape(ctx, address, generation))
		}
	}()
	return s
}

func (s *tenfoldMetricsSampler) observe(m tenfoldMetrics) {
	s.log.Write(m)
	if m.Error != "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if m.Generation == s.generation {
		s.latest = m
	}
	if gaps := m.Sum("envoy_intake_ci_gaps_total"); gaps > s.maxGaps {
		s.maxGaps, s.maxGapsAt = gaps, m
	}
}

// Follow points the sampler at a generation's metrics address, or at none.
func (s *tenfoldMetricsSampler) Follow(address string, generation int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.address, s.generation = address, generation
	s.latest = tenfoldMetrics{}
}

// Latest is the newest successful scrape of the followed generation.
func (s *tenfoldMetricsSampler) Latest() tenfoldMetrics {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.latest
}

// MaxGaps is the largest CI gap total any scrape of any generation read.
func (s *tenfoldMetricsSampler) MaxGaps() (float64, tenfoldMetrics) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.maxGaps, s.maxGapsAt
}

// tenfoldStreamReader follows a stream from a sequence on with an ordered consumer of the
// provisioning connection, which changes no retention, and hands each message to visit.
type tenfoldStreamReader struct {
	mu      sync.Mutex
	lastSeq uint64
	count   int64
	err     error
}

func tenfoldFollow(t testing.TB, js nats.JetStreamContext, stream, filter string, from uint64, headersOnly bool, visit func(*nats.Msg, *nats.MsgMetadata)) *tenfoldStreamReader {
	t.Helper()
	r := &tenfoldStreamReader{}
	options := []nats.SubOpt{nats.BindStream(stream), nats.OrderedConsumer(), nats.StartSequence(from)}
	if headersOnly {
		options = append(options, nats.HeadersOnly())
	}
	sub, err := js.Subscribe(filter, func(msg *nats.Msg) {
		metadata, err := msg.Metadata()
		if err != nil {
			r.mu.Lock()
			if r.err == nil {
				r.err = err
			}
			r.mu.Unlock()
			return
		}
		visit(msg, metadata)
		r.mu.Lock()
		r.lastSeq = metadata.Sequence.Stream
		r.count++
		r.mu.Unlock()
	}, options...)
	if err != nil {
		t.Fatalf("follow %s from %d: %v", stream, from, err)
	}
	t.Cleanup(func() { _ = sub.Unsubscribe() })
	return r
}

// Seen answers the last stream sequence and count whose visits have completed, and its error.
func (r *tenfoldStreamReader) Seen() (uint64, int64, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.lastSeq, r.count, r.err
}

// tenfoldAwaitReader waits until the reader has completed every visit through the stream's
// sequence last, or until bound passes.
func tenfoldAwaitReader(r *tenfoldStreamReader, last uint64, bound time.Duration) bool {
	end := time.Now().Add(bound)
	for {
		seen, _, err := r.Seen()
		if err != nil {
			return false
		}
		if seen >= last {
			return true
		}
		wait := min(200*time.Millisecond, time.Until(end))
		if wait <= 0 {
			return false
		}
		time.Sleep(wait)
	}
}

// tenfoldPause pauses or resumes a delivery durable through the provisioning connection: the
// stage pauses both delivery durables before it stops a processor generation, so the generation's
// in-hand deliveries finish and its counters can be read whole before its drain.
func tenfoldPause(ctx context.Context, js jetstream.JetStream, durable string, pause bool) error {
	if pause {
		answer, err := js.PauseConsumer(ctx, bus.IntakeDeliveriesStream, durable, time.Now().Add(24*time.Hour))
		if err == nil && !answer.Paused {
			err = fmt.Errorf("the pause of %s was answered not paused", durable)
		}
		return err
	}
	answer, err := js.ResumeConsumer(ctx, bus.IntakeDeliveriesStream, durable)
	if err == nil && answer.Paused {
		err = fmt.Errorf("the resume of %s was answered paused", durable)
	}
	return err
}
