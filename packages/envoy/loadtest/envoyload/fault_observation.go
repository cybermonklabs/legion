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
	DeliveredDelta      int64  `json:"delivered_delta"`
	DistinctReceipts    int64  `json:"distinct_receipts"`
	Excess              int64  `json:"excess"`
	PositiveExcess      bool   `json:"positive_excess"`
	BeforeMetrics       []byte `json:"-"`
	AfterMetrics        []byte `json:"-"`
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
// listener counts a message's first receipt only. A received that was sent is a receipt whether
// or not the done after it could be.
func CountDistinctReceipts(transcripts []FrameTranscript) int64 {
	seen := make(map[faultDeliveryKey]struct{}, len(transcripts))
	for _, tr := range transcripts {
		if successfulReceipt(tr) {
			seen[faultDeliveryKey{tr.SessionID, tr.StreamSeq}] = struct{}{}
		}
	}
	return int64(len(seen))
}

func successfulReceipt(frame FrameTranscript) bool {
	return frame.ReceiptAt != nil ||
		(frame.AnswerWord == bus.RelayReplyReceived || frame.AnswerWord == bus.RelayReplyDone) && frame.AnswerErr == ""
}

type exposition struct {
	types   map[string]string
	samples []expositionSample
}

type expositionSample struct {
	name   string
	labels map[string]string
	value  float64
}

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

func parseLabelValue(s string) (value, rest string, err error) {
	if !strings.HasPrefix(s, `"`) {
		return "", "", errors.New("the value is not quoted")
	}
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

func metricNameByte(c byte, first bool) bool {
	return c == ':' || labelNameByte(c, first)
}

func labelNameByte(c byte, first bool) bool {
	return c == '_' || 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || !first && '0' <= c && c <= '9'
}

func validMetricName(name string) bool {
	for i := range len(name) {
		if !metricNameByte(name[i], i == 0) {
			return false
		}
	}
	return name != ""
}
