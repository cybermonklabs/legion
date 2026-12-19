package main

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/contracts"
)

// laneBody is one GitHub body publish sends: its file name less .json, its action, the compact bytes
// GitHub would send and the same body decoded.
type laneBody struct {
	name, action string
	raw          []byte
	body         map[string]any
}

// readLaneBodies reads the files of dir matching glob, in name order, compacted.
func readLaneBodies(dir, glob string) ([]laneBody, error) {
	paths, err := filepath.Glob(filepath.Join(dir, glob))
	if err != nil {
		return nil, err
	}
	slices.Sort(paths)
	var out []laneBody
	for _, path := range paths {
		raw, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		var compact bytes.Buffer
		if err := json.Compact(&compact, raw); err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
		var body map[string]any
		if err := json.Unmarshal(compact.Bytes(), &body); err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
		action, _ := body["action"].(string)
		out = append(out, laneBody{name: strings.TrimSuffix(filepath.Base(path), ".json"), action: action, raw: compact.Bytes(), body: body})
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("no body matches %s in %s", glob, dir)
	}
	return out, nil
}

// bodyOrder returns the body of each send in turn: with no weights each body in turn; with weights
// (<action>=<n>:...) the actions in those proportions, evenly spread (smooth weighted round robin),
// and each action's bodies in turn.
func bodyOrder(bodies []laneBody, weights string) (func() laneBody, error) {
	if weights == "" {
		n := 0
		return func() laneBody { b := bodies[n%len(bodies)]; n++; return b }, nil
	}
	type slot struct {
		action          string
		weight, current int
		bodies          []laneBody
		next            int
	}
	var slots []*slot
	total := 0
	for _, pair := range strings.Split(weights, ":") {
		action, value, ok := strings.Cut(pair, "=")
		w, err := strconv.Atoi(value)
		if !ok || err != nil || w < 1 {
			return nil, fmt.Errorf("-weights %q: %q is no <action>=<n>", weights, pair)
		}
		s := &slot{action: action, weight: w}
		for _, b := range bodies {
			if b.action == action {
				s.bodies = append(s.bodies, b)
			}
		}
		if len(s.bodies) == 0 {
			return nil, fmt.Errorf("-weights names action %q, which no body has", action)
		}
		slots = append(slots, s)
		total += w
	}
	return func() laneBody {
		var best *slot
		for _, s := range slots {
			s.current += s.weight
			if best == nil || s.current > best.current {
				best = s
			}
		}
		best.current -= total
		b := best.bodies[best.next%len(best.bodies)]
		best.next++
		return b
	}, nil
}

// laneEnvelope is the CI-lane envelope of one delivery of kind: contracts.GithubCIEnvelope, with
// the summary naming the kind where that function's summary reads another kind's fields.
func laneEnvelope(kind, delivery string, b laneBody) contracts.Envelope {
	item := contracts.GithubCIEnvelope(contracts.GithubEnvelopeInput{Event: kind, Delivery: delivery, Body: b.body, EventID: uuid.NewString()}, b.raw)
	if kind != contracts.GithubWorkflowJob && kind != contracts.GithubWorkflowRun {
		repo, _ := b.body["repository"].(map[string]any)
		name, _ := repo["full_name"].(string)
		item.PayloadSummary = contracts.OneLineSummary(fmt.Sprintf("%s %s %s", kind, b.action, name))
	}
	return item
}

// publishSent is one -sent line, in the shape cilanehub's sentLine reads, so cilanehub verify knows
// each id publish stored: status 200 for a message the stream acknowledged, 0 with err otherwise.
type publishSent struct {
	Class      string  `json:"class"`
	Event      string  `json:"event"`
	Action     string  `json:"action"`
	GUID       string  `json:"guid"`
	File       string  `json:"file"`
	Status     int     `json:"status"`
	MS         float64 `json:"ms"`
	Redelivery bool    `json:"redelivery"`
	SHA256     string  `json:"sha256"`
	Err        string  `json:"err,omitempty"`
}

// publishResult is publish's JSON (-out).
type publishResult struct {
	Kind      string  `json:"kind"`
	Rate      float64 `json:"rate"`
	Scheduled int     `json:"scheduled"`
	Published int     `json:"published"`
	Acked     int     `json:"acked"`
	Failed    int     `json:"failed"`
	Missed    int     `json:"missed"`
	Bytes     int64   `json:"bytes"`
	FirstSeq  uint64  `json:"first_seq"`
	LastSeq   uint64  `json:"last_seq"`
	Seconds   float64 `json:"seconds"`
	Achieved  float64 `json:"achieved"`
	FirstErr  string  `json:"first_err,omitempty"`
}

// publishLate is how far past its due time a message may be published and still count as on time,
// as cilanehub flood's floodLate.
const publishLate = 100 * time.Millisecond

// publish puts -kind's bodies on the CI lane, as the admin user, each a new delivery: a fresh GUID,
// its envelope contracts.GithubCIEnvelope's, on the envelope's own subject
// (notifications.ci.<owner>.<repo>.<kind>), under the GUID as its message id and with the CI stream
// expected, as bus.Client.PublishCI publishes a delivery. With -rate the k-th is due k/rate seconds
// after the start, for -duration or -count messages; one reached more than publishLate after it came
// due is missed. With -count and no -rate it publishes as fast as -window acknowledgements in
// flight allow. It fails when the stream acknowledged fewer messages than it scheduled.
func publish(args []string) error {
	fs := flag.NewFlagSet("publish", flag.ExitOnError)
	dir := fs.String("dir", "", "cilanehub setup's directory")
	kind := fs.String("kind", "", "the GitHub event the bodies are deliveries of")
	bodiesDir := fs.String("bodies", "", "the bodies' directory")
	glob := fs.String("glob", "", "the bodies' file names")
	weights := fs.String("weights", "", "<action>=<n>:... the actions' proportions")
	rate := fs.Float64("rate", 0, "messages a second; 0 with -count publishes as fast as -window allows")
	duration := fs.Duration("duration", 0, "how long to publish at -rate")
	count := fs.Int("count", 0, "how many messages to publish")
	window := fs.Int("window", 1024, "acknowledgements in flight at most")
	sentPath := fs.String("sent", "", "the -sent file, one line per message")
	out := fs.String("out", "", "the result file (optional)")
	_ = fs.Parse(args)
	scheduled := *count
	if scheduled == 0 && *rate > 0 {
		scheduled = int(*rate * duration.Seconds())
	}
	switch {
	case *kind == "" || *bodiesDir == "" || *glob == "" || *sentPath == "":
		return errors.New("-kind, -bodies, -glob and -sent are required")
	case scheduled <= 0:
		return errors.New("give -count, or -rate with -duration")
	case *rate < 0 || *window < 1:
		return errors.New("-rate must be 0 or more and -window 1 or more")
	}
	bodies, err := readLaneBodies(*bodiesDir, *glob)
	if err != nil {
		return err
	}
	next, err := bodyOrder(bodies, *weights)
	if err != nil {
		return err
	}
	shas := map[string]string{}
	for _, b := range bodies {
		sum := sha256.Sum256(b.raw)
		shas[b.name] = hex.EncodeToString(sum[:])
	}
	sentFile, err := os.Create(*sentPath)
	if err != nil {
		return err
	}
	defer sentFile.Close()
	sent := bufio.NewWriterSize(sentFile, 1<<20)
	conn, err := adminConn(*dir, "cilane-intake-publish")
	if err != nil {
		return err
	}
	defer conn.Close()
	js, err := jetstream.New(conn, jetstream.WithPublishAsyncMaxPending(*window), jetstream.WithPublishAsyncTimeout(60*time.Second))
	if err != nil {
		return err
	}
	type pending struct {
		future jetstream.PubAckFuture
		line   publishSent
		at     time.Time
	}
	result := publishResult{Kind: *kind, Rate: *rate, Scheduled: scheduled}
	// The channel holds half the window, so a publish never waits on nats.go's own bound of
	// acknowledgements in flight, which it refuses past a stall.
	futures := make(chan pending, max(1, *window/2))
	collected := make(chan error, 1)
	// Only the collector writes these until collected.
	var acked, ackFailed int
	var firstSeq, lastSeq uint64
	var ackErr string
	go func() {
		encoder := json.NewEncoder(sent)
		var firstErr error
		for p := range futures {
			select {
			case ack := <-p.future.Ok():
				acked++
				p.line.Status = 200
				if firstSeq == 0 || ack.Sequence < firstSeq {
					firstSeq = ack.Sequence
				}
				lastSeq = max(lastSeq, ack.Sequence)
			case err := <-p.future.Err():
				ackFailed++
				p.line.Err = err.Error()
				if ackErr == "" {
					ackErr = err.Error()
				}
			}
			p.line.MS = float64(time.Since(p.at).Microseconds()) / 1000
			if err := encoder.Encode(p.line); err != nil && firstErr == nil {
				firstErr = err
			}
		}
		collected <- firstErr
	}()
	start := time.Now()
	for n := range scheduled {
		if *rate > 0 {
			due := start.Add(time.Duration(float64(n+1) / *rate * float64(time.Second)))
			if wait := time.Until(due); wait > 0 {
				time.Sleep(wait)
			} else if -wait > publishLate {
				result.Missed++
				continue
			}
		}
		b := next()
		delivery := uuid.NewString()
		item := laneEnvelope(*kind, delivery, b)
		data, err := json.Marshal(item)
		if err == nil {
			var f jetstream.PubAckFuture
			at := time.Now()
			if f, err = js.PublishMsgAsync(&natsgo.Msg{Subject: item.Topic, Data: data}, jetstream.WithMsgID(delivery), jetstream.WithExpectStream(ciStream)); err == nil {
				result.Published++
				result.Bytes += int64(len(data))
				futures <- pending{future: f, at: at, line: publishSent{Class: "lane-" + *kind, Event: *kind, Action: b.action, GUID: delivery, File: b.name, SHA256: shas[b.name]}}
				continue
			}
		}
		result.Failed++
		if result.FirstErr == "" {
			result.FirstErr = err.Error()
		}
	}
	close(futures)
	if err := <-collected; err != nil {
		return err
	}
	if err := sent.Flush(); err != nil {
		return err
	}
	result.Acked, result.FirstSeq, result.LastSeq = acked, firstSeq, lastSeq
	result.Failed += ackFailed
	if result.FirstErr == "" {
		result.FirstErr = ackErr
	}
	result.Seconds = time.Since(start).Seconds()
	result.Achieved = float64(result.Acked) / result.Seconds
	fmt.Printf("publish: %s scheduled=%d published=%d acked=%d failed=%d missed=%d bytes=%d seq=%d-%d seconds=%.1f achieved=%.2f/s %s\n",
		result.Kind, result.Scheduled, result.Published, result.Acked, result.Failed, result.Missed, result.Bytes, result.FirstSeq, result.LastSeq,
		result.Seconds, result.Achieved, result.FirstErr)
	if *out != "" {
		b, err := json.Marshal(result)
		if err != nil {
			return err
		}
		if err := os.WriteFile(*out, b, 0o644); err != nil {
			return err
		}
	}
	if result.Acked < result.Scheduled {
		return fmt.Errorf("publish: the stream acknowledged %d of %d scheduled messages", result.Acked, result.Scheduled)
	}
	return nil
}
