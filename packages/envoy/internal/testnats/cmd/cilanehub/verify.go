package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"os"
	"slices"
	"strings"

	"github.com/google/uuid"
	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/topology"
)

// verifyOptions is what verify reads: the -sent files and the -bodies directories, the CI lane's
// stream from fromSeq on and the notification stream from notifFromSeq on (0 leaves it unread),
// the CI stream's bytes before the phase, the kinds it judges and whether they were named (with
// none named, every kind a -sent line names and every kind with a delivery stored on the stream;
// named as none, no kind), and where it writes one line per message read ("" for nowhere).
type verifyOptions struct {
	sent, bodies []string
	fromSeq      uint64
	notifFromSeq uint64
	startBytes   uint64
	kinds        []string
	kindsNamed   bool
	lines        io.Writer
}

// kindCounts is what verify counted of one subject kind. The deliveries counted are those of the
// -sent files sent as the kind (each delivery id once); the messages, those of the CI stream on the
// kind's subject. A delivery's message is checked against the envelope contracts.GithubCIEnvelope
// gives the body sent: its payload the bytes sent, its subject and source event id the
// delivery's (SubjectOrDeliveryMismatch), and its source, dedupe key and summary
// (EnvelopeMismatch).
type kindCounts struct {
	Judged                    bool   `json:"judged"`
	Verdict                   string `json:"verdict"`
	GithubLane                string `json:"github_lane"`
	Sends                     int    `json:"sends"`
	Not2xx                    int    `json:"not_2xx"`
	DistinctIDs               int    `json:"distinct_ids"`
	RedeliveredIDs            int    `json:"redelivered_ids"`
	Answered2xx               int    `json:"answered_2xx"`
	StoredOnce                int    `json:"stored_once"`
	NotStored                 int    `json:"not_stored"`
	StoredMore                int    `json:"stored_more"`
	Never2xxStored            int    `json:"never_2xx_stored"`
	Never2xxNotStored         int    `json:"never_2xx_not_stored"`
	PayloadByteForByte        int    `json:"payload_byte_for_byte"`
	PayloadNotByteForByte     int    `json:"payload_not_byte_for_byte"`
	Markers                   int    `json:"markers"`
	BodyUnknown               int    `json:"body_unknown"`
	EnvelopeUndecodable       int    `json:"envelope_undecodable"`
	SubjectOrDeliveryMismatch int    `json:"subject_or_delivery_mismatch"`
	EnvelopeMismatch          int    `json:"envelope_mismatch"`
	GithubLaneAsGiven         int    `json:"github_lane_as_given"`
	GithubLaneNoneAsGiven     int    `json:"github_lane_none_as_given"`
	GithubLaneDiffers         int    `json:"github_lane_differs"`
	GithubLaneBodyUnknown     int    `json:"github_lane_body_unknown"`
	Msgs                      int    `json:"msgs"`
	FloodMsgs                 int    `json:"flood_msgs"`
	DataBytes                 int64  `json:"data_bytes"`
	Bytes                     int64  `json:"bytes"`
}

// verdict is PASS when every delivery the listener answered 2xx is stored exactly once, its
// envelope and payload as sent, and none it did not answer 2xx is stored; UNKNOWN when it answered
// none 2xx, so there is nothing to judge; FAIL otherwise.
func (k *kindCounts) verdict() string {
	switch {
	case k.Answered2xx == 0:
		return "UNKNOWN"
	case k.StoredOnce != k.Answered2xx || k.Never2xxStored != 0 || k.StoredMore != 0 ||
		k.PayloadByteForByte != k.Answered2xx || k.PayloadNotByteForByte != 0 || k.BodyUnknown != 0 ||
		k.EnvelopeUndecodable != 0 || k.SubjectOrDeliveryMismatch != 0 || k.EnvelopeMismatch != 0 || k.Markers != 0:
		return "FAIL"
	}
	return "PASS"
}

// githubLaneVerdict is PASS when the notification stream gave messages (notifRead) and every
// delivery answered 2xx has there one message on each topic of the envelopes
// contracts.GithubEnvelopes gives its body, each envelope naming the subject it is on; UNKNOWN when
// the stream gave no message or the listener answered none 2xx, since a count over nothing read is
// no evidence; FAIL otherwise.
func (k *kindCounts) githubLaneVerdict(notifRead uint64) string {
	switch {
	case notifRead == 0 || k.Answered2xx == 0:
		return "UNKNOWN"
	case k.GithubLaneDiffers != 0 || k.GithubLaneBodyUnknown != 0:
		return "FAIL"
	}
	return "PASS"
}

// print writes the kind's two verdict lines, or for a kind not judged one line saying so.
func (k *kindCounts) print(w io.Writer, kind string) {
	if !k.Judged {
		fmt.Fprintf(w, "verify: %s: not judged sends=%d msgs=%d flood_msgs=%d\n", kind, k.Sends, k.Msgs, k.FloodMsgs)
		return
	}
	fmt.Fprintf(w, "verify: %s: %s distinct=%d answered_2xx=%d stored_once=%d byte_for_byte=%d mismatch=%d envelope_mismatch=%d markers=%d not_stored=%d stored_more=%d never_2xx_stored=%d never_2xx_not_stored=%d\n",
		kind, k.Verdict, k.DistinctIDs, k.Answered2xx, k.StoredOnce, k.PayloadByteForByte, k.SubjectOrDeliveryMismatch, k.EnvelopeMismatch,
		k.Markers, k.NotStored, k.StoredMore, k.Never2xxStored, k.Never2xxNotStored)
	fmt.Fprintf(w, "verify: %s github lane: %s as_given=%d none_as_given=%d differs=%d\n",
		kind, k.GithubLane, k.GithubLaneAsGiven, k.GithubLaneNoneAsGiven, k.GithubLaneDiffers)
}

// streamCounts is the CI stream as verify read it: its state and limit, the phase's growth of its
// bytes, the messages read from each stream, and the messages no delivery of a judged or unjudged
// kind accounts for: a delivery GUID no -sent line names (StoredIDNotSent), an id that is no GUID
// (StoredIDNotADelivery, a publisher's own) and an id stored more than once.
type streamCounts struct {
	FirstSeq              uint64 `json:"first_seq"`
	LastSeq               uint64 `json:"last_seq"`
	Msgs                  uint64 `json:"msgs"`
	Bytes                 uint64 `json:"bytes"`
	MaxBytes              int64  `json:"max_bytes"`
	PhaseBytes            int64  `json:"phase_bytes"`
	Read                  uint64 `json:"read"`
	NotifRead             uint64 `json:"notif_read"`
	DistinctStoredIDs     int    `json:"distinct_stored_ids"`
	StoredIDNotSent       int    `json:"stored_id_not_sent"`
	StoredIDNotADelivery  int    `json:"stored_id_not_a_delivery"`
	IDsStoredMoreThanOnce int    `json:"ids_stored_more_than_once"`
}

// verifyReport is verify's JSON (-out).
type verifyReport struct {
	FromSeq uint64                 `json:"from_seq"`
	Stream  streamCounts           `json:"stream"`
	Kinds   map[string]*kindCounts `json:"kinds"`
}

// kind is the kind's counts, made on first use.
func (r *verifyReport) kind(name string) *kindCounts {
	k := r.Kinds[name]
	if k == nil {
		k = &kindCounts{}
		r.Kinds[name] = k
	}
	return k
}

// verifyLine is one -lines line: a message of the CI stream, its envelope's fields, and, for a
// delivery of the -sent files, its kind, its body's file, whether the payload is the body sent and
// what differs from the envelope contracts.GithubCIEnvelope gives it.
type verifyLine struct {
	Seq               uint64   `json:"seq"`
	Subject           string   `json:"subject"`
	MsgID             string   `json:"msg_id"`
	DataBytes         int      `json:"data_bytes"`
	Source            string   `json:"source"`
	SourceEventID     string   `json:"source_event_id"`
	Topic             string   `json:"topic"`
	DedupeKey         string   `json:"dedupe_key"`
	Summary           string   `json:"summary"`
	PayloadSHA256     string   `json:"payload_sha256"`
	Event             string   `json:"event,omitempty"`
	File              string   `json:"file,omitempty"`
	PayloadEqualsBody bool     `json:"payload_equals_body"`
	Problems          []string `json:"problems,omitempty"`
}

// verifyCmd checks a phase: every delivery of -sent of a judged kind answered 2xx is on
// topology.CIEventsStream exactly once from -from-seq on, under its GUID, its envelope the one
// contracts.GithubCIEnvelope gives the bytes it was sent with; and, from -notif-from-seq on, has on
// the notification stream exactly the envelopes contracts.GithubEnvelopes gives its body. It
// prints the verdict lines of each kind and writes verifyReport to -out, and with -lines one
// verifyLine per message. It removes -out and -lines first, so a read that fails leaves no file of
// an earlier one.
func verifyCmd(args []string) error {
	fs := flag.NewFlagSet("verify", flag.ExitOnError)
	dir := fs.String("dir", "", "setup's directory")
	sentFiles := fs.String("sent", "", "the comma-separated -sent or answers files")
	bodyDirs := fs.String("bodies", "", "the comma-separated directories of the bodies sent")
	fromSeq := fs.Uint64("from-seq", 1, "the CI stream's first sequence of the phase")
	notifFromSeq := fs.Uint64("notif-from-seq", 1, "the notification stream's first sequence of the phase; 0 leaves it unread")
	startBytes := fs.Uint64("start-bytes", 0, "the CI stream's bytes before the phase")
	kinds := fs.String("kinds", "", "the comma-separated kinds to judge; absent: every kind sent or stored; empty: none")
	out := fs.String("out", "", "the report")
	linesFile := fs.String("lines", "", "one JSON line per message read (optional)")
	_ = fs.Parse(args)
	kindsNamed := false
	fs.Visit(func(f *flag.Flag) { kindsNamed = kindsNamed || f.Name == "kinds" })
	for _, path := range []string{*out, *linesFile} {
		if path == "" {
			continue
		}
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	o := verifyOptions{sent: list(*sentFiles), bodies: list(*bodyDirs), fromSeq: *fromSeq, notifFromSeq: *notifFromSeq,
		startBytes: *startBytes, kinds: list(*kinds), kindsNamed: kindsNamed}
	if *linesFile != "" {
		f, err := os.Create(*linesFile)
		if err != nil {
			return err
		}
		defer f.Close()
		o.lines = f
	}
	conn, js, err := adminJetStream(*dir)
	if err != nil {
		return err
	}
	defer conn.Close()
	ctx, cancel := context.WithTimeout(context.Background(), readTimeout)
	defer cancel()
	report, err := runVerify(ctx, js, o, os.Stdout)
	if err != nil {
		return err
	}
	b, err := json.MarshalIndent(report, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(*out, b, 0o644)
}

// sentDelivery is one delivery id of the -sent files: its kind (the event it was sent as), its
// body's file and the SHA-256 of the bytes sent, how often it was sent and how often answered 2xx.
type sentDelivery struct {
	kind, file, sha string
	sends, ok       int
}

func runVerify(ctx context.Context, js jetstream.JetStream, o verifyOptions, out io.Writer) (verifyReport, error) {
	report := verifyReport{FromSeq: o.fromSeq, Kinds: map[string]*kindCounts{}}
	bodies, err := bodiesIn(o.bodies)
	if err != nil {
		return report, err
	}
	byID := map[string]*sentDelivery{}
	if err := readSent(o.sent, func(l sentLine) {
		s := byID[l.GUID]
		if s == nil {
			s = &sentDelivery{kind: l.Event, file: l.File, sha: l.SHA256}
			byID[l.GUID] = s
		}
		s.sends++
		k := report.kind(s.kind)
		k.Sends++
		if l.ok() {
			s.ok++
		} else {
			k.Not2xx++
		}
	}); err != nil {
		return report, err
	}
	decoded := map[string]map[string]any{}
	decode := func(file string) map[string]any {
		if body, ok := decoded[file]; ok {
			return body
		}
		var body map[string]any
		_ = json.Unmarshal(bodies[file], &body)
		decoded[file] = body
		return body
	}
	stored := map[string]int{}
	weight := map[string]float64{}
	var lines *json.Encoder
	if o.lines != nil {
		lines = json.NewEncoder(o.lines)
	}
	info, read, err := readStreamMsgs(ctx, js, topology.CIEventsStream, o.fromSeq, func(msg jetstream.Msg, meta *jetstream.MsgMetadata) {
		id := msg.Headers().Get(natsgo.MsgIdHdr)
		subjectKind := msg.Subject()[strings.LastIndexByte(msg.Subject(), '.')+1:]
		load := report.kind(subjectKind)
		load.Msgs++
		load.DataBytes += int64(len(msg.Data()))
		weight[subjectKind] += float64(len(msg.Data()) + len(msg.Subject()))
		if strings.HasPrefix(id, floodPrefix) {
			load.FloodMsgs++
			return
		}
		stored[id]++
		var env contracts.Envelope
		envErr := json.Unmarshal(msg.Data(), &env)
		line := verifyLine{Subject: msg.Subject(), MsgID: id, DataBytes: len(msg.Data()), Source: env.Source, SourceEventID: env.SourceEventID,
			Topic: env.Topic, DedupeKey: env.DedupeKey, Summary: env.PayloadSummary, PayloadSHA256: sha([]byte(env.Payload))}
		if meta != nil {
			line.Seq = meta.Sequence.Stream
		}
		defer func() {
			if lines != nil {
				_ = lines.Encode(line)
			}
		}()
		s := byID[id]
		if s == nil {
			// A publisher's own message (a repair, a delivery-log page) carries an id that begins
			// with a word and a separator, which no delivery GUID can equal.
			if _, err := uuid.Parse(id); err != nil {
				report.Stream.StoredIDNotADelivery++
				line.Problems = append(line.Problems, "an id that is no delivery GUID")
			} else {
				report.Stream.StoredIDNotSent++
				line.Problems = append(line.Problems, "a delivery no -sent line names")
			}
			return
		}
		k := report.kind(s.kind)
		line.Event, line.File = s.kind, s.file
		if envErr != nil {
			k.EnvelopeUndecodable++
			line.Problems = append(line.Problems, "the envelope does not decode")
			return
		}
		var marker struct {
			BodyOmitted string `json:"body_omitted"`
		}
		_ = json.Unmarshal([]byte(env.Payload), &marker)
		body, known := bodies[s.file]
		want := s.sha
		if want == "" && known {
			want = sha(body)
		}
		line.PayloadEqualsBody = want != "" && line.PayloadSHA256 == want
		switch {
		case marker.BodyOmitted != "":
			k.Markers++
			line.Problems = append(line.Problems, "a marker in place of the body")
		case want == "":
			// No SHA-256 to compare with: the body is unknown, which is counted below.
		case !line.PayloadEqualsBody:
			k.PayloadNotByteForByte++
			line.Problems = append(line.Problems, "the payload is not the body byte for byte")
		default:
			k.PayloadByteForByte++
		}
		if !known {
			// The payload may have been judged by the SHA-256 the -sent line gives, but the
			// envelope cannot be checked without the body: the delivery is not judged clean.
			k.BodyUnknown++
			line.Problems = append(line.Problems, "the body "+s.file+" is in no -bodies directory, so its envelope is unchecked")
			return
		}
		// The listener built its envelope from the bytes it was sent. Those are the stored payload when
		// its SHA-256 is the one the -sent line gives, and they can differ from the body's file (the
		// replay's -heads-every gives each check run a new id and head), so the expected envelope is
		// built from them.
		sent, decoded := body, decode(s.file)
		if line.PayloadEqualsBody && env.Payload != string(body) {
			sent = []byte(env.Payload)
			decoded = nil
			_ = json.Unmarshal(sent, &decoded)
		}
		expected := contracts.GithubCIEnvelope(contracts.GithubEnvelopeInput{Event: s.kind, Delivery: id, Body: decoded}, sent)
		if msg.Subject() != expected.Topic || env.Topic != expected.Topic || env.SourceEventID != expected.SourceEventID {
			k.SubjectOrDeliveryMismatch++
			line.Problems = append(line.Problems, fmt.Sprintf("subject %s topic %s source_event_id %q, want %s and %q", msg.Subject(), env.Topic, env.SourceEventID, expected.Topic, expected.SourceEventID))
		}
		if marker.BodyOmitted == "" && (env.Source != expected.Source || env.DedupeKey != expected.DedupeKey || env.PayloadSummary != expected.PayloadSummary) {
			k.EnvelopeMismatch++
			line.Problems = append(line.Problems, fmt.Sprintf("source %q dedupe_key %q summary %q, want %q %q %q", env.Source, env.DedupeKey, env.PayloadSummary, expected.Source, expected.DedupeKey, expected.PayloadSummary))
		}
	})
	if err != nil {
		return report, err
	}
	report.Stream.FirstSeq, report.Stream.LastSeq, report.Stream.Msgs = info.State.FirstSeq, info.State.LastSeq, info.State.Msgs
	report.Stream.Bytes, report.Stream.MaxBytes, report.Stream.Read, report.Stream.DistinctStoredIDs = info.State.Bytes, info.Config.MaxBytes, read, len(stored)
	for _, n := range stored {
		if n > 1 {
			report.Stream.IDsStoredMoreThanOnce++
		}
	}
	for id, s := range byID {
		k := report.kind(s.kind)
		k.DistinctIDs++
		if s.sends > 1 {
			k.RedeliveredIDs++
		}
		if s.ok > 0 {
			k.Answered2xx++
		}
		switch n := stored[id]; {
		case s.ok > 0 && n == 1:
			k.StoredOnce++
		case s.ok > 0 && n == 0:
			k.NotStored++
		case s.ok > 0:
			k.StoredMore++
		case n > 0:
			k.Never2xxStored++
		default:
			k.Never2xxNotStored++
		}
	}

	judged := map[string]bool{}
	switch {
	case o.kindsNamed:
		for _, kind := range o.kinds {
			judged[kind] = true
			report.kind(kind)
		}
	default:
		for kind, k := range report.Kinds {
			if k.Sends > 0 || k.Msgs > k.FloodMsgs {
				judged[kind] = true
			}
		}
	}

	if o.notifFromSeq > 0 {
		// Each GitHub-lane message of a delivery, by the topic its id names (an id is
		// <dedupe key>:<subject>); a message whose envelope does not decode, or names another topic,
		// or is on another subject, never matches.
		notifTopics := map[string][]string{}
		_, notifRead, err := readStreamMsgs(ctx, js, bus.Stream, o.notifFromSeq, func(msg jetstream.Msg, _ *jetstream.MsgMetadata) {
			key, topic, _ := strings.Cut(msg.Headers().Get(natsgo.MsgIdHdr), ":")
			guid, ok := strings.CutPrefix(key, "github.")
			if !ok || byID[guid] == nil {
				return
			}
			var env contracts.Envelope
			if json.Unmarshal(msg.Data(), &env) != nil || env.Topic != topic || msg.Subject() != topic {
				topic = "\x00differs"
			}
			notifTopics[guid] = append(notifTopics[guid], topic)
		})
		if err != nil {
			return report, err
		}
		report.Stream.NotifRead = notifRead
		want := map[string][]string{}
		for id, s := range byID {
			if s.ok == 0 || !judged[s.kind] {
				continue
			}
			k := report.kind(s.kind)
			body, known := bodies[s.file]
			if !known {
				k.GithubLaneBodyUnknown++
				continue
			}
			key := s.file + "\x00" + s.kind
			if _, done := want[key]; !done {
				want[key] = githubLaneTopics(s.kind, body)
			}
			switch w, got := want[key], slices.Sorted(slices.Values(notifTopics[id])); {
			case slices.Equal(got, w) && len(w) == 0:
				k.GithubLaneNoneAsGiven++
			case slices.Equal(got, w):
				k.GithubLaneAsGiven++
			default:
				k.GithubLaneDiffers++
			}
		}
	}

	report.Stream.PhaseBytes = int64(info.State.Bytes) - int64(o.startBytes)
	total := 0.0
	for _, w := range weight {
		total += w
	}
	for _, kind := range slices.Sorted(maps.Keys(report.Kinds)) {
		k := report.Kinds[kind]
		if total > 0 {
			k.Bytes = int64(weight[kind] / total * float64(report.Stream.PhaseBytes))
		}
		k.Judged = judged[kind]
		if k.Judged {
			k.Verdict, k.GithubLane = k.verdict(), k.githubLaneVerdict(report.Stream.NotifRead)
		} else {
			k.Verdict, k.GithubLane = "NOT JUDGED", "NOT JUDGED"
		}
		k.print(out, kind)
	}
	fmt.Fprintf(out, "verify: stream %s read %d from seq %d: stored_id_not_sent=%d stored_id_not_a_delivery=%d ids_stored_more_than_once=%d\n",
		topology.CIEventsStream, read, o.fromSeq, report.Stream.StoredIDNotSent, report.Stream.StoredIDNotADelivery, report.Stream.IDsStoredMoreThanOnce)
	return report, nil
}
