package envoyload

// census_evidence.go is H10B's census evidence (COUNTERS.md, "The authoritative record and the
// program observations"): the harness's own read of the committed record census/frontier in the
// bucket envoy_census, each program's observation of it, and the generation, pin, nonce, awaited
// and removal evidence the reader cases keep. The committed record is the authority: a normal
// build's observation is one scrape's U, baseline sequence and baseline time, with no incarnation
// and no nonce, which must equal the record read before the scrape started; a tagged build's adds
// the control's census read (GET /test/census), whose served incarnation, revision and nonce must
// be the record's. A listener whose current incarnation holds no record serves no census sample,
// and the observation keeps that absence, never a zero.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/censusstate"
	"github.com/sjawhar/envoy/internal/listenertest"
)

// CensusBuildKind is the kind of build a census comparison reads: a normal build serves only its
// census series, a tagged one (envoy_observation_test) also its control's census read.
type CensusBuildKind string

const (
	CensusNormal CensusBuildKind = "normal"
	CensusTagged CensusBuildKind = "tagged"
)

// MetricSample is one series sample of one scrape (comparison-v1's metric_sample): a series the
// scrape served no sample of is Present false with no value, never 0.
type MetricSample struct {
	Present bool     `json:"present"`
	Value   *float64 `json:"value"`
}

func presentSample(v float64) MetricSample { return MetricSample{Present: true, Value: new(v)} }

func absentSample() MetricSample { return MetricSample{} }

// equals is whether the sample is present and holds want exactly.
func (s MetricSample) equals(want float64) bool {
	return s.Present && s.Value != nil && *s.Value == want
}

func (s MetricSample) String() string {
	if !s.Present || s.Value == nil {
		return "no sample"
	}
	return fmt.Sprint(*s.Value)
}

// CensusCommitted is the authoritative record (comparison-v1's census.authoritative[]): the
// harness's own read of census/frontier, with the read's time, the stream identity, which is the
// notification stream's envoy_stream_id metadata (bus.StreamIDMetadataKey) and the record's own
// stream field both, the bucket's incarnation (the creation time of the stream KV_envoy_census),
// the record's fields, the KV revision the record is stored at, and the raw value read, which the
// writer of the comparison stores as the object Record names.
type CensusCommitted struct {
	ReadAt             time.Time  `json:"read_at"`
	StreamIdentity     string     `json:"stream_identity"`
	BucketIncarnation  time.Time  `json:"bucket_incarnation"`
	BaselineSequence   uint64     `json:"baseline_sequence"`
	BaselineWrittenAt  time.Time  `json:"baseline_written_at"`
	Frontier           uint64     `json:"frontier"`
	Awaited            []uint64   `json:"awaited"`
	CommittedUncounted uint64     `json:"committed_uncounted"`
	CommitRevision     uint64     `json:"commit_revision"`
	Nonce              string     `json:"nonce"`
	Record             *ObjectRef `json:"record"`
	Raw                []byte     `json:"-"`
}

// BaselineTimestampSeconds is the baseline's write time as a listener serves it in
// envoy_stream_census_baseline_timestamp_seconds (censusstate.RegisterCensusSeries), so a
// served sample equals it exactly.
func (c CensusCommitted) BaselineTimestampSeconds() float64 {
	return float64(c.BaselineWrittenAt.UnixNano()) / 1e9
}

// Covers is whether the record has classified seq: at or above its baseline, at or below its
// frontier and not awaited. A sequence an earlier holder was delivered and did not commit is
// awaited, and pending, however far the frontier has moved.
func (c CensusCommitted) Covers(seq uint64) bool {
	return seq >= c.BaselineSequence && seq <= c.Frontier && !slices.Contains(c.Awaited, seq)
}

// sameSegment is whether c and o are one segment's records: one stream, one bucket incarnation
// and one baseline, its sequence and its writer time.
func (c CensusCommitted) sameSegment(o CensusCommitted) bool {
	return c.StreamIdentity == o.StreamIdentity && c.BucketIncarnation.Equal(o.BucketIncarnation) &&
		c.BaselineSequence == o.BaselineSequence && c.BaselineWrittenAt.Equal(o.BaselineWrittenAt)
}

// censusNonce is the form of a commit's nonce: 26 characters of RFC 4648 base32.
var censusNonce = regexp.MustCompile(`^[A-Z2-7]{26}$`)

// ErrCensusRecordOfAnotherStream is a census record that names a stream identity other than the
// notification stream's: a record of an earlier stream, no current record of this one.
var ErrCensusRecordOfAnotherStream = errors.New("the census record names another stream identity than the notification stream's")

// ParseCensusFrontier reads value, the bytes stored under census/frontier at revision, as the
// authoritative record read at readAt from the bucket whose stream was created at incarnation, of
// the notification stream whose identity (its envoy_stream_id metadata) is streamIdentity. It
// refuses a value that is no record of the format censusstate writes: another version or key, a
// nonce no commit makes, no stream or baseline time, a baseline past the frontier plus one, or
// awaited sequences that are more than censusstate.MaxAwaited or not each in [1, frontier],
// ascending, once; and a record whose stream field is not streamIdentity
// (ErrCensusRecordOfAnotherStream).
func ParseCensusFrontier(value []byte, revision uint64, readAt, incarnation time.Time, streamIdentity string) (CensusCommitted, error) {
	var record struct {
		Version           int       `json:"version"`
		Key               string    `json:"key"`
		Stream            string    `json:"stream"`
		Nonce             string    `json:"nonce"`
		BaselineSequence  uint64    `json:"baseline_sequence"`
		BaselineWrittenAt time.Time `json:"baseline_written_at"`
		Frontier          uint64    `json:"frontier"`
		Awaited           []uint64  `json:"awaited"`
		Uncounted         uint64    `json:"uncounted"`
	}
	if err := json.Unmarshal(value, &record); err != nil {
		return CensusCommitted{}, fmt.Errorf("%s: %w", censusstate.FrontierKey, err)
	}
	switch {
	case record.Version != 1 || record.Key != censusstate.FrontierKey:
		return CensusCommitted{}, fmt.Errorf("%s: version %d of key %q is no record this reader reads", censusstate.FrontierKey, record.Version, record.Key)
	case !censusNonce.MatchString(record.Nonce):
		return CensusCommitted{}, fmt.Errorf("%s: the nonce %q is none a commit makes", censusstate.FrontierKey, record.Nonce)
	case record.Stream == "" || record.BaselineWrittenAt.IsZero():
		return CensusCommitted{}, fmt.Errorf("%s: the record names no stream or no baseline time", censusstate.FrontierKey)
	case record.BaselineSequence > record.Frontier+1:
		return CensusCommitted{}, fmt.Errorf("%s: the baseline %d is past the frontier %d + 1", censusstate.FrontierKey, record.BaselineSequence, record.Frontier)
	case record.Stream != streamIdentity:
		return CensusCommitted{}, fmt.Errorf("%s names the stream %q, the notification stream's identity is %q: %w", censusstate.FrontierKey, record.Stream, streamIdentity, ErrCensusRecordOfAnotherStream)
	case len(record.Awaited) > censusstate.MaxAwaited:
		return CensusCommitted{}, fmt.Errorf("%s: %d awaited sequences, more than %d", censusstate.FrontierKey, len(record.Awaited), censusstate.MaxAwaited)
	}
	for i, seq := range record.Awaited {
		if seq == 0 || seq > record.Frontier || (i > 0 && seq <= record.Awaited[i-1]) {
			return CensusCommitted{}, fmt.Errorf("%s: the awaited sequences %v are not each in [1, %d], ascending, once", censusstate.FrontierKey, record.Awaited, record.Frontier)
		}
	}
	awaited := record.Awaited
	if awaited == nil {
		awaited = []uint64{}
	}
	return CensusCommitted{
		ReadAt: readAt, StreamIdentity: streamIdentity, BucketIncarnation: incarnation.UTC(),
		BaselineSequence: record.BaselineSequence, BaselineWrittenAt: record.BaselineWrittenAt.UTC(),
		Frontier: record.Frontier, Awaited: awaited, CommittedUncounted: record.Uncounted,
		CommitRevision: revision, Nonce: record.Nonce, Raw: append([]byte(nil), value...),
	}, nil
}

// ErrNoCensusRecord is a read of a bucket that holds no census/frontier.
var ErrNoCensusRecord = errors.New("the census bucket holds no census/frontier")

// NATSCensusCommitted reads the committed record with js, whose connection is the harness's
// admin user (HarnessAdminUser), one of the harness's own connections and none of a measured
// program: the notification stream's info for its identity (bus.StreamIDMetadataKey), the bucket
// stream's info for its incarnation, then census/frontier by STREAM.MSG.GET, which the bucket's
// leader answers, timed on now at the read's answer.
func NATSCensusCommitted(js nats.JetStreamContext, now func() time.Time) func(context.Context) (CensusCommitted, error) {
	stream := "KV_" + bus.CensusBucket
	subject := "$KV." + bus.CensusBucket + "." + censusstate.FrontierKey
	return func(ctx context.Context) (CensusCommitted, error) {
		notifications, err := js.StreamInfo(bus.Stream, nats.Context(ctx))
		if err != nil {
			return CensusCommitted{}, fmt.Errorf("the notification stream %s: %w", bus.Stream, err)
		}
		identity := notifications.Config.Metadata[bus.StreamIDMetadataKey]
		if identity == "" {
			return CensusCommitted{}, fmt.Errorf("the notification stream %s names no %s", bus.Stream, bus.StreamIDMetadataKey)
		}
		info, err := js.StreamInfo(stream, nats.Context(ctx))
		if err != nil {
			return CensusCommitted{}, fmt.Errorf("the census bucket's stream: %w", err)
		}
		msg, err := js.GetLastMsg(stream, subject, nats.Context(ctx))
		if errors.Is(err, nats.ErrMsgNotFound) || (err == nil && msg.Header.Get("KV-Operation") != "") {
			return CensusCommitted{}, ErrNoCensusRecord
		}
		if err != nil {
			return CensusCommitted{}, fmt.Errorf("%s: %w", censusstate.FrontierKey, err)
		}
		return ParseCensusFrontier(msg.Data, msg.Sequence, now(), info.Created, identity)
	}
}

// CensusControlRead is a tagged listener's census read (GET /test/census) as comparison-v1's
// census.observations[].control keeps it.
type CensusControlRead struct {
	ReadAt   time.Time  `json:"read_at"`
	Served   bool       `json:"served"`
	Epoch    *uint64    `json:"epoch"`
	Bucket   *time.Time `json:"bucket"`
	Revision *uint64    `json:"revision"`
	Nonce    *string    `json:"nonce"`
}

// ControlReadOf is the control's census record read at readAt.
func ControlReadOf(record listenertest.CensusRecord, readAt time.Time) CensusControlRead {
	read := CensusControlRead{ReadAt: readAt, Served: record.Served, Bucket: record.Bucket}
	if record.Epoch != 0 {
		read.Epoch = new(record.Epoch)
	}
	if record.Record != nil {
		read.Revision, read.Nonce = new(record.Record.Revision), new(record.Record.Nonce)
	}
	return read
}

// CensusObservation is one program's census observation (comparison-v1's
// census.observations[]): one scrape's U, baseline sequence and baseline time with the scrape's
// start and end, whether they match the committed snapshot, and on a tagged build the control's
// census read.
type CensusObservation struct {
	InstanceID        string             `json:"instance_id"`
	Kind              CensusBuildKind    `json:"kind"`
	ScrapeStartedAt   time.Time          `json:"scrape_started_at"`
	ScrapeCompletedAt *time.Time         `json:"scrape_completed_at"`
	Uncounted         MetricSample       `json:"uncounted"`
	BaselineSequence  MetricSample       `json:"baseline_sequence"`
	BaselineTimestamp MetricSample       `json:"baseline_timestamp"`
	MatchesSnapshot   *bool              `json:"matches_snapshot"`
	Control           *CensusControlRead `json:"control,omitempty"`
}

// Judge is whether o is a current observation of committed, and why not: the scrape started after
// the harness read the record, and served U, the baseline sequence and the baseline time equal to
// the record's; on a tagged build its control, read after the record, also serves a record of the
// same bucket incarnation, revision and nonce. A lower, stale or different sample, or a missing
// one, is no match.
func (o CensusObservation) Judge(committed CensusCommitted) (bool, string) {
	who := o.InstanceID
	switch {
	case o.ScrapeStartedAt.Before(committed.ReadAt):
		return false, fmt.Sprintf("%s's scrape started at %s, before the committed record was read at %s", who, o.ScrapeStartedAt.Format(time.RFC3339Nano), committed.ReadAt.Format(time.RFC3339Nano))
	case !o.Uncounted.equals(float64(committed.CommittedUncounted)):
		return false, fmt.Sprintf("%s serves uncounted %s, the committed record %d", who, o.Uncounted, committed.CommittedUncounted)
	case !o.BaselineSequence.equals(float64(committed.BaselineSequence)):
		return false, fmt.Sprintf("%s serves baseline sequence %s, the committed record %d", who, o.BaselineSequence, committed.BaselineSequence)
	case !o.BaselineTimestamp.equals(committed.BaselineTimestampSeconds()):
		return false, fmt.Sprintf("%s serves baseline time %s, the committed record %v", who, o.BaselineTimestamp, committed.BaselineTimestampSeconds())
	}
	if o.Kind != CensusTagged {
		return true, ""
	}
	c := o.Control
	switch {
	case c == nil:
		return false, fmt.Sprintf("%s has no control census read", who)
	case c.ReadAt.Before(committed.ReadAt):
		return false, fmt.Sprintf("%s's control was read before the committed record", who)
	case !c.Served || c.Revision == nil || c.Nonce == nil:
		return false, fmt.Sprintf("%s's control serves no census record", who)
	case c.Bucket == nil || !c.Bucket.Equal(committed.BucketIncarnation):
		return false, fmt.Sprintf("%s's control serves another bucket incarnation (%v), the committed record's %s", who, c.Bucket, committed.BucketIncarnation.Format(time.RFC3339Nano))
	case *c.Revision != committed.CommitRevision:
		return false, fmt.Sprintf("%s's control serves revision %d, the committed record %d", who, *c.Revision, committed.CommitRevision)
	case *c.Nonce != committed.Nonce:
		return false, fmt.Sprintf("%s's control serves nonce %s, the committed record %s", who, *c.Nonce, committed.Nonce)
	}
	return true, ""
}

// CensusScrape is one listener's scrape as the census reads it: its observation, of a normal
// build until a control read is added; its census reset counter, which is local to the process
// generation; and, by family, its envoy_stream_messages_stored_total and the count and the sum of
// envoy_stream_message_recipients of kind session, the stored messages it counted and their
// session recipients, also local to it.
type CensusScrape struct {
	Observation       CensusObservation
	Resets            MetricSample
	Stored            map[string]float64
	SessionRecipients map[string]RecipientTotals
}

// RecipientTotals is a histogram's count and sum: the observations and the recipients they
// counted.
type RecipientTotals struct {
	Count float64 `json:"count"`
	Sum   float64 `json:"sum"`
}

// ObserveCensusScrape reads instance's census series from body, a /metrics answer scraped from
// started to completed.
func ObserveCensusScrape(instance string, body []byte, started, completed time.Time) (CensusScrape, error) {
	exp, err := parseExposition(body)
	if err != nil {
		return CensusScrape{}, fmt.Errorf("%s's /metrics: %w", instance, err)
	}
	sample := func(name string) (MetricSample, error) {
		found := absentSample()
		for _, s := range exp.samples {
			if s.name != name || len(s.labels) != 0 {
				continue
			}
			if found.Present {
				return MetricSample{}, fmt.Errorf("%s's /metrics serves %s twice", instance, name)
			}
			found = presentSample(s.value)
		}
		return found, nil
	}
	scrape := CensusScrape{Observation: CensusObservation{InstanceID: instance, Kind: CensusNormal, ScrapeStartedAt: started, ScrapeCompletedAt: new(completed)}}
	for _, read := range []struct {
		name string
		into *MetricSample
	}{
		{censusstate.UncountedSeries, &scrape.Observation.Uncounted},
		{censusstate.BaselineSequenceSeries, &scrape.Observation.BaselineSequence},
		{censusstate.BaselineTimestampSeries, &scrape.Observation.BaselineTimestamp},
		{listenertest.CensusResetsSeries, &scrape.Resets},
	} {
		if *read.into, err = sample(read.name); err != nil {
			return CensusScrape{}, err
		}
	}
	scrape.Stored = map[string]float64{}
	for _, s := range exp.samples {
		family, ok := s.labels["family"]
		if s.name != censusStoredSeries || !ok || family == "" || len(s.labels) != 1 {
			continue
		}
		if _, twice := scrape.Stored[family]; twice {
			return CensusScrape{}, fmt.Errorf("%s's /metrics serves %s of the family %s twice", instance, censusStoredSeries, family)
		}
		scrape.Stored[family] = s.value
	}
	scrape.SessionRecipients = map[string]RecipientTotals{}
	seen := map[string]bool{}
	for _, s := range exp.samples {
		part, ok := strings.CutPrefix(s.name, listenertest.CensusRecipientsSeries)
		if !ok || (part != "_count" && part != "_sum") || s.labels["kind"] != "session" || s.labels["family"] == "" || len(s.labels) != 2 {
			continue
		}
		family := s.labels["family"]
		if seen[family+part] {
			return CensusScrape{}, fmt.Errorf("%s's /metrics serves %s%s of the family %s twice", instance, listenertest.CensusRecipientsSeries, part, family)
		}
		seen[family+part] = true
		t := scrape.SessionRecipients[family]
		if part == "_count" {
			t.Count = s.value
		} else {
			t.Sum = s.value
		}
		scrape.SessionRecipients[family] = t
	}
	for family := range scrape.SessionRecipients {
		if !seen[family+"_count"] || !seen[family+"_sum"] {
			return CensusScrape{}, fmt.Errorf("%s's /metrics serves the family %s's session recipients without both their count and their sum", instance, family)
		}
	}
	return scrape, nil
}

// CensusPin is the harness's read of the census durable (envoy-stream-census): whether it exists,
// its creation, its acknowledgement floor's stream sequence and the client its pin names.
type CensusPin struct {
	ReadAt         time.Time `json:"read_at"`
	Found          bool      `json:"found"`
	Created        time.Time `json:"created"`
	AckFloorStream uint64    `json:"ack_floor_stream"`
	PinnedClient   string    `json:"pinned_client"`
}

// StreamBounds is a read of the notification stream's first and last sequence, and of its
// creation time: a stream made anew is no stream the census counted before. Raw is the stream
// info answer as the server sent it, which a removal it proves stores.
type StreamBounds struct {
	ReadAt   time.Time `json:"read_at"`
	FirstSeq uint64    `json:"first_seq"`
	LastSeq  uint64    `json:"last_seq"`
	Created  time.Time `json:"created"`
	Raw      []byte    `json:"-"`
}

// The proofs a removal is classified by (comparison-v1's removal_proof.kind).
const (
	RemovalNoMessage     = "no_message"
	RemovalFirstSequence = "first_sequence"
	RemovalNextGet       = "next_get"
)

// CensusRemoval is a removal the harness made and the stream read that proves it: the read found
// no message at Seq (answer no_message), or the stream's first sequence is above it (answer
// below_first_sequence). Object is the read's raw answer, as stored.
type CensusRemoval struct {
	Seq      uint64     `json:"stream_seq"`
	Kind     string     `json:"kind"`
	Answer   string     `json:"answer"`
	Object   *ObjectRef `json:"object"`
	ProvedAt time.Time  `json:"proved_at"`
}

// CensusResetRead is one process generation's census reset counter at a read.
type CensusResetRead struct {
	InstanceID string       `json:"instance_id"`
	At         time.Time    `json:"at"`
	Value      MetricSample `json:"value"`
}
