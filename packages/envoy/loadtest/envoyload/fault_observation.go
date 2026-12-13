package envoyload

import (
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/bus"
)

// The count_at_send fault's own evidence (README.md, the count_at_send row): the listener's
// delivered count, read straight from two raw /metrics answers of the listener, against the
// distinct receipts the sessions sent, read from their transcripts. A listener built with the
// fault counts a frame received where its relay sends it, so a frame no session answered (an
// absent recipient's) still counts as delivered and the count rises above the receipts; a listener
// built without it counts each message's first receipt once. Nothing here asks Prometheus: the
// evidence is the bytes the listener answered, with their SHA-256, so a reader can check each
// number against the body it came from. This file holds only that comparison, not side B's
// comparison of each series.

// deliveredMetric and deliveredOutcome name the listener's delivered count,
// envoy_session_delivery_outcomes_total{outcome="received"} (cmd/listener/delivery_outcomes.go;
// docs/architecture.md, "Delivery and traffic series"). A listener built before that counter, as
// at 9c715778, answers no such series.
const (
	deliveredMetric  = "envoy_session_delivery_outcomes_total"
	deliveredOutcome = "received"
	deliveredSeries  = deliveredMetric + `{outcome="` + deliveredOutcome + `"}`
)

// CountAtSendObservation is the evidence of one planted count_at_send: the listener's delivered
// count in a raw /metrics answer taken before the deliveries and in one taken after, the distinct
// receipts in the sessions' transcripts of those deliveries, and the excess of the count over the
// receipts. The SHA-256 of each raw answer ties the numbers to the bodies a run keeps as objects;
// the JSON holds the digests, not the bodies.
type CountAtSendObservation struct {
	BeforeMetricsSHA256 string `json:"before_metrics_sha256"`
	AfterMetricsSHA256  string `json:"after_metrics_sha256"`
	BeforeDelivered     int64  `json:"before_delivered"`
	AfterDelivered      int64  `json:"after_delivered"`
	// DeliveredDelta is AfterDelivered less BeforeDelivered.
	DeliveredDelta int64 `json:"delivered_delta"`
	// DistinctReceipts is CountDistinctReceipts of the transcripts.
	DistinctReceipts int64 `json:"distinct_receipts"`
	// Excess is DeliveredDelta less DistinctReceipts. PositiveExcess is Excess > 0: the listener
	// counted a delivery no session received, the sign of the fault.
	Excess         int64 `json:"excess"`
	PositiveExcess bool  `json:"positive_excess"`
	// BeforeMetrics and AfterMetrics are the raw /metrics bodies, kept for the caller to store as
	// objects; the JSON leaves them out.
	BeforeMetrics []byte `json:"-"`
	AfterMetrics  []byte `json:"-"`
}

// ObserveCountAtSend compares the listener's delivered count in two raw /metrics answers, one
// taken before the fault's deliveries and one after, with the distinct receipts in the sessions'
// transcripts of those deliveries. It refuses missing evidence rather than read it as no excess:
// an empty answer, no transcripts, an answer without the delivered series (a listener built before
// the counter), and a count that went back (the listener restarted between the two answers, so
// the two counts are not one counter's). It keeps both bodies as given, without copying them.
func ObserveCountAtSend(beforeMetrics, afterMetrics []byte, transcripts []FrameTranscript) (CountAtSendObservation, error) {
	if len(beforeMetrics) == 0 {
		return CountAtSendObservation{}, errors.New("count_at_send: the /metrics answer before the deliveries is empty")
	}
	if len(afterMetrics) == 0 {
		return CountAtSendObservation{}, errors.New("count_at_send: the /metrics answer after the deliveries is empty")
	}
	if len(transcripts) == 0 {
		return CountAtSendObservation{}, errors.New("count_at_send: there are no session transcripts to count receipts in")
	}
	before, err := deliveredIn(beforeMetrics, "before")
	if err != nil {
		return CountAtSendObservation{}, err
	}
	after, err := deliveredIn(afterMetrics, "after")
	if err != nil {
		return CountAtSendObservation{}, err
	}
	if after < before {
		return CountAtSendObservation{}, fmt.Errorf("count_at_send: the delivered count went back from %d to %d: the listener restarted between the two /metrics answers, or they are out of order", before, after)
	}
	o := CountAtSendObservation{
		BeforeMetricsSHA256: sha256Hex(beforeMetrics),
		AfterMetricsSHA256:  sha256Hex(afterMetrics),
		BeforeDelivered:     before,
		AfterDelivered:      after,
		DeliveredDelta:      after - before,
		DistinctReceipts:    CountDistinctReceipts(transcripts),
		BeforeMetrics:       beforeMetrics,
		AfterMetrics:        afterMetrics,
	}
	o.Excess = o.DeliveredDelta - o.DistinctReceipts
	o.PositiveExcess = o.Excess > 0
	return o, nil
}

// deliveredIn is the delivered count in the /metrics answer taken when ("before" or "after") the
// deliveries. It refuses an answer that holds no delivered series.
func deliveredIn(body []byte, when string) (int64, error) {
	n, found, err := ParseDeliveredCounter(body)
	if err != nil {
		return 0, fmt.Errorf("count_at_send: the /metrics answer %s the deliveries: %w", when, err)
	}
	if !found {
		return 0, fmt.Errorf("count_at_send: the /metrics answer %s the deliveries has no %s: a listener built before that counter", when, deliveredSeries)
	}
	return n, nil
}

// ParseDeliveredCounter reads the listener's delivered count,
// envoy_session_delivery_outcomes_total{outcome="received"}, from a raw /metrics body in the
// Prometheus text format. found is false, with no error, when the body holds no such series (a
// listener built before the counter, as at 9c715778). It refuses a body it cannot read in the text
// format, and a count that is not a whole number at or above 0 (expositionCounter).
func ParseDeliveredCounter(metricsBody []byte) (int64, bool, error) {
	return expositionCounter(metricsBody, deliveredMetric, map[string]string{"outcome": deliveredOutcome})
}

// CountDistinctReceipts counts the distinct frames the sessions received: one for each session and
// stream sequence among the transcripts that are a successful receipt (successfulReceipt). A
// message received again on a redelivery, or answered received and then done, counts once, as the
// listener counts a message's first receipt only.
func CountDistinctReceipts(transcripts []FrameTranscript) int64 {
	seen := make(map[faultDeliveryKey]struct{}, len(transcripts))
	for _, tr := range transcripts {
		if successfulReceipt(tr) {
			seen[faultDeliveryKey{tr.SessionID, tr.StreamSeq}] = struct{}{}
		}
	}
	return int64(len(seen))
}

// successfulReceipt is whether frame is a receipt the listener counts: an answer of
// bus.RelayReplyReceived or bus.RelayReplyDone that went out (AnswerErr ""), since the listener
// counts a message's receipt at its first received or done (cmd/listener/delivery_identity.go,
// replyCountedLocked). A progress, a nak, a silent session's frame (no answer) and an answer that
// did not go out are none.
func successfulReceipt(frame FrameTranscript) bool {
	return (frame.AnswerWord == bus.RelayReplyReceived || frame.AnswerWord == bus.RelayReplyDone) && frame.AnswerErr == ""
}

// exposition is what parseExposition read from a raw Prometheus text exposition: each metric's
// type, as its # TYPE line declares it, and each sample line.
type exposition struct {
	types   map[string]string
	samples []expositionSample
}

// expositionSample is one sample line: its metric name, its labels (nil for none), and its value.
type expositionSample struct {
	name   string
	labels map[string]string
	value  float64
}

// expositionCounter is the value of the one series of the counter metric whose labels are exactly
// labels, in whatever order the body writes them. found is false, with no error, when the body
// holds no such series. It refuses a body parseExposition refuses, a body that writes the series
// twice, a metric that no # TYPE line declares a counter, and a value that is not a whole number
// from 0 to 2^53, past which a float64 does not hold every whole number.
func expositionCounter(body []byte, metric string, labels map[string]string) (int64, bool, error) {
	exp, err := parseExposition(body)
	if err != nil {
		return 0, false, err
	}
	var v float64
	found := false
	for _, s := range exp.samples {
		if s.name != metric || !maps.Equal(s.labels, labels) {
			continue
		}
		if found {
			return 0, false, fmt.Errorf("the exposition writes %s twice", seriesName(metric, labels))
		}
		v, found = s.value, true
	}
	if !found {
		return 0, false, nil
	}
	switch typ := exp.types[metric]; typ {
	case "counter":
	case "":
		return 0, false, fmt.Errorf("the exposition has no # TYPE line for %s", metric)
	default:
		return 0, false, fmt.Errorf("%s is a %s, not a counter", metric, typ)
	}
	if math.IsNaN(v) || v < 0 || v > 1<<53 || v != math.Trunc(v) {
		return 0, false, fmt.Errorf("%s is %s, not a whole count", seriesName(metric, labels), strconv.FormatFloat(v, 'g', -1, 64))
	}
	return int64(v), true, nil
}

// seriesName writes metric and labels as the text format does, the labels in name order.
func seriesName(metric string, labels map[string]string) string {
	if len(labels) == 0 {
		return metric
	}
	var b strings.Builder
	b.WriteString(metric)
	b.WriteByte('{')
	for i, name := range slices.Sorted(maps.Keys(labels)) {
		if i > 0 {
			b.WriteByte(',')
		}
		fmt.Fprintf(&b, "%s=%q", name, labels[name])
	}
	b.WriteByte('}')
	return b.String()
}

// parseExposition reads a raw Prometheus text exposition (format 0.0.4), the body a /metrics
// endpoint answers: one sample on each line, `name{label="value",...} value [timestamp]`, the
// labels optional and in any order, among blank lines and # comments. A # TYPE line declares its
// metric's type; any other comment, # HELP among them, is skipped. It refuses a line it cannot
// read rather than skip it: a bad metric or label name, a label written twice, a label value that
// is not quoted, not closed, or holds an escape other than \\, \" and \n, a value that is not a
// number, a timestamp that is not an integer, an unknown type, or a second # TYPE for one metric.
func parseExposition(body []byte) (exposition, error) {
	exp := exposition{types: map[string]string{}}
	n := 0
	for line := range strings.SplitSeq(string(body), "\n") {
		n++
		line = strings.Trim(line, " \t")
		if line == "" {
			continue
		}
		if line[0] == '#' {
			if err := readTypeLine(exp.types, line); err != nil {
				return exposition{}, fmt.Errorf("line %d: %w", n, err)
			}
			continue
		}
		s, err := parseExpositionSample(line)
		if err != nil {
			return exposition{}, fmt.Errorf("line %d: %w", n, err)
		}
		exp.samples = append(exp.samples, s)
	}
	return exp, nil
}

// readTypeLine records in types the type a # TYPE comment line declares; any other comment line
// declares nothing.
func readTypeLine(types map[string]string, line string) error {
	fields := strings.Fields(line[1:])
	if len(fields) == 0 || fields[0] != "TYPE" {
		return nil
	}
	if len(fields) != 3 || !validMetricName(fields[1]) {
		return fmt.Errorf("the # TYPE line %q names no metric and type", line)
	}
	switch fields[2] {
	case "counter", "gauge", "histogram", "summary", "untyped":
	default:
		return fmt.Errorf("# TYPE %s: unknown type %q", fields[1], fields[2])
	}
	if _, declared := types[fields[1]]; declared {
		return fmt.Errorf("a second # TYPE line for %s", fields[1])
	}
	types[fields[1]] = fields[2]
	return nil
}

// parseExpositionSample reads one sample line of the text format.
func parseExpositionSample(line string) (expositionSample, error) {
	end := 0
	for end < len(line) && metricNameByte(line[end], end == 0) {
		end++
	}
	if end == 0 {
		return expositionSample{}, fmt.Errorf("no metric name at the start of %q", line)
	}
	s := expositionSample{name: line[:end]}
	rest := strings.TrimLeft(line[end:], " \t")
	if strings.HasPrefix(rest, "{") {
		labels, after, err := parseExpositionLabels(rest[1:])
		if err != nil {
			return expositionSample{}, fmt.Errorf("%s: %w", s.name, err)
		}
		s.labels, rest = labels, after
	}
	fields := strings.Fields(rest)
	if len(fields) == 0 || len(fields) > 2 {
		return expositionSample{}, fmt.Errorf("%s: want a value and at most a timestamp after the series, got %q", s.name, rest)
	}
	value, err := strconv.ParseFloat(fields[0], 64)
	if err != nil {
		return expositionSample{}, fmt.Errorf("%s: the value %q is not a number", s.name, fields[0])
	}
	if len(fields) == 2 {
		if _, err := strconv.ParseInt(fields[1], 10, 64); err != nil {
			return expositionSample{}, fmt.Errorf("%s: the timestamp %q is not an integer", s.name, fields[1])
		}
	}
	s.value = value
	return s, nil
}

// parseExpositionLabels reads the labels after a sample's "{" up to its "}", and returns them and
// the rest of the line after the "}". A comma may follow the last label.
func parseExpositionLabels(s string) (map[string]string, string, error) {
	labels := map[string]string{}
	for {
		s = strings.TrimLeft(s, " \t")
		if strings.HasPrefix(s, "}") {
			return labels, s[1:], nil
		}
		end := 0
		for end < len(s) && labelNameByte(s[end], end == 0) {
			end++
		}
		if end == 0 {
			return nil, "", fmt.Errorf("no label name at %q", s)
		}
		name := s[:end]
		s = strings.TrimLeft(s[end:], " \t")
		if !strings.HasPrefix(s, "=") {
			return nil, "", fmt.Errorf("the label %s has no =", name)
		}
		value, after, err := parseLabelValue(strings.TrimLeft(s[1:], " \t"))
		if err != nil {
			return nil, "", fmt.Errorf("the label %s: %w", name, err)
		}
		if _, twice := labels[name]; twice {
			return nil, "", fmt.Errorf("the label %s is written twice", name)
		}
		labels[name] = value
		s = strings.TrimLeft(after, " \t")
		switch {
		case strings.HasPrefix(s, ","):
			s = s[1:]
		case strings.HasPrefix(s, "}"):
		default:
			return nil, "", fmt.Errorf("the label %s is followed by %q, not , or }", name, s)
		}
	}
}

// parseLabelValue reads the quoted label value at the start of s, with the text format's escapes
// \\, \" and \n, and returns it and the rest of s after its closing quote.
func parseLabelValue(s string) (value, rest string, err error) {
	if !strings.HasPrefix(s, `"`) {
		return "", "", errors.New("the value is not quoted")
	}
	// A value with no escape is a substring of the line; one with an escape is copied into b,
	// unescaped, from its first escape on.
	var b strings.Builder
	copying := false
	for i := 1; i < len(s); i++ {
		c := s[i]
		switch {
		case c == '"' && !copying:
			return s[1:i], s[i+1:], nil
		case c == '"':
			return b.String(), s[i+1:], nil
		case c == '\\':
			if !copying {
				b.WriteString(s[1:i])
				copying = true
			}
			if i+1 == len(s) {
				return "", "", errors.New("the value is not closed")
			}
			i++
			switch s[i] {
			case '\\', '"':
				b.WriteByte(s[i])
			case 'n':
				b.WriteByte('\n')
			default:
				return "", "", fmt.Errorf("the value holds the unknown escape %q", s[i-1:i+1])
			}
		case copying:
			b.WriteByte(c)
		}
	}
	return "", "", errors.New("the value is not closed")
}

// metricNameByte is whether c may stand in a metric name, [a-zA-Z_:][a-zA-Z0-9_:]*, at the
// name's start when first.
func metricNameByte(c byte, first bool) bool {
	return c == ':' || labelNameByte(c, first)
}

// labelNameByte is whether c may stand in a label name, [a-zA-Z_][a-zA-Z0-9_]*, at the name's
// start when first.
func labelNameByte(c byte, first bool) bool {
	return c == '_' || 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || !first && '0' <= c && c <= '9'
}

// validMetricName is whether name is a metric name.
func validMetricName(name string) bool {
	for i := range len(name) {
		if !metricNameByte(name[i], i == 0) {
			return false
		}
	}
	return name != ""
}
