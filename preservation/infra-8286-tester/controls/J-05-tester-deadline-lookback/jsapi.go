package listenertest

import (
	"fmt"
	"maps"
	"math"
	"math/bits"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/metrics"
)

// APIMetricNames selects the full bank and its one lifetime registration.
var APIMetricNames = []string{bus.JetStreamAPIAttemptsMetric, bus.JetStreamAPIAnswersMetric, bus.JetStreamAPIRawRefusalsMetric, bus.JetStreamOperationOutcomesMetric, bus.JetStreamAPIBalanceMetric, bus.JetStreamAPICutTimestampMetric, bus.JetStreamAPICutValidMetric, metrics.LifetimeIDMetric, metrics.LifetimeStartMetric}

// APIFamilies is the required balance-sample inventory of the request bank.
// Counter combinations are sparse; these balances and the lifetime/cut samples are not.
var APIFamilies = strings.Fields("INFO STREAM.CREATE STREAM.UPDATE STREAM.NAMES STREAM.LIST STREAM.INFO STREAM.DELETE STREAM.PURGE STREAM.SNAPSHOT STREAM.RESTORE STREAM.MSG.DELETE STREAM.MSG.GET STREAM.PEER.REMOVE STREAM.PEER.EVACUATE STREAM.CANCEL_MOVE STREAM.LEADER.STEPDOWN DIRECT.GET CONSUMER.CREATE CONSUMER.DURABLE.CREATE CONSUMER.NAMES CONSUMER.LIST CONSUMER.INFO CONSUMER.DELETE CONSUMER.PAUSE CONSUMER.UNPIN CONSUMER.RESET CONSUMER.LEADER.STEPDOWN CONSUMER.PEER.REMOVE CONSUMER.PEER.EVACUATE META.LEADER.STEPDOWN META.RESCUE SERVER.REMOVE SERVER.EVACUATE ACCOUNT.PURGE ACCOUNT.STREAM.MOVE ACCOUNT.STREAM.CANCEL_MOVE other")

// APITotals is one family's cumulative request evidence at a cut.
type APITotals struct {
	A, R, F uint64
	B       int64
}

// APICut retains source, caller, code and operation labels in Events. The keys are
// A/R family origin caller [code], F family caller cause, and O caller kind outcome code.
type APICut struct {
	Families  map[string]APITotals
	Events    map[string]uint64
	Lifetime  [4]uint32
	Start, At float64
	Present   bool
}

func apiLabels(text string) (map[string]string, error) {
	labels := make(map[string]string)
	if text == "" {
		return labels, nil
	}
	if !strings.HasSuffix(text, "}") {
		return nil, fmt.Errorf("unterminated labels: %s", text)
	}
	for _, field := range strings.Split(strings.TrimSuffix(text, "}"), ",") {
		key, value, ok := strings.Cut(field, "=")
		if !ok || key == "" {
			return nil, fmt.Errorf("invalid label %q", field)
		}
		if _, exists := labels[key]; exists {
			return nil, fmt.Errorf("duplicate label %s", key)
		}
		decoded, err := strconv.Unquote(value)
		if err != nil {
			return nil, fmt.Errorf("label %s: %w", key, err)
		}
		labels[key] = decoded
	}
	return labels, nil
}

// ReadAPICut rejects missing, duplicate, nonnumeric, negative, overflowed or
// incoherent evidence. It never clamps a balance or fills a missing required sample.
func ReadAPICut(body string) (APICut, error) {
	cut := APICut{Families: make(map[string]APITotals), Events: make(map[string]uint64)}
	seen := make(map[string]bool)
	parts := [4]bool{}
	start, at, valid := false, false, false
	for line := range strings.Lines(body) {
		if strings.HasPrefix(line, "#") || strings.TrimSpace(line) == "" {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) == 0 || !strings.HasPrefix(fields[0], "envoy_jetstream_") {
			continue
		}
		if len(fields) != 2 {
			return cut, fmt.Errorf("invalid bank sample %q", line)
		}
		name, labelText, _ := strings.Cut(fields[0], "{")
		labels, err := apiLabels(labelText)
		if err != nil {
			return cut, err
		}
		identity := name
		for _, key := range slices.Sorted(maps.Keys(labels)) {
			identity += " " + key + "=" + labels[key]
		}
		if seen[identity] {
			return cut, fmt.Errorf("duplicate bank sample %s", identity)
		}
		seen[identity] = true
		if name == metrics.LifetimeStartMetric || name == bus.JetStreamAPICutTimestampMetric || name == bus.JetStreamAPICutValidMetric {
			v, err := strconv.ParseFloat(fields[1], 64)
			if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
				return cut, fmt.Errorf("invalid numeric bank sample %q", line)
			}
			if len(labels) != 0 {
				return cut, fmt.Errorf("unexpected labels on %s", name)
			}
			switch name {
			case metrics.LifetimeStartMetric:
				cut.Start, start = v, true
			case bus.JetStreamAPICutTimestampMetric:
				cut.At, at = v, true
			case bus.JetStreamAPICutValidMetric:
				valid = v == 1
			}
			continue
		}
		n, err := strconv.ParseUint(fields[1], 10, 64)
		if err != nil {
			return cut, fmt.Errorf("invalid unsigned bank sample %q: %w", line, err)
		}
		if name == metrics.LifetimeIDMetric {
			part, err := strconv.Atoi(labels["part"])
			if err != nil || part < 0 || part >= 4 || parts[part] || n > math.MaxUint32 || len(labels) != 1 {
				return cut, fmt.Errorf("invalid lifetime part %q", line)
			}
			cut.Lifetime[part], parts[part] = uint32(n), true
			continue
		}
		family := labels["family"]
		total := cut.Families[family]
		var key string
		var carry uint64
		switch name {
		case bus.JetStreamAPIAttemptsMetric:
			key = "A " + family + " " + labels["origin"] + " " + labels["caller"]
			total.A, carry = bits.Add64(total.A, n, 0)
		case bus.JetStreamAPIAnswersMetric:
			key = "R " + family + " " + labels["origin"] + " " + labels["caller"] + " " + labels["code"]
			total.R, carry = bits.Add64(total.R, n, 0)
		case bus.JetStreamAPIRawRefusalsMetric:
			key = "F " + family + " " + labels["caller"] + " " + labels["cause"]
			total.F, carry = bits.Add64(total.F, n, 0)
		case bus.JetStreamAPIBalanceMetric:
			if n > math.MaxInt64 {
				return cut, fmt.Errorf("balance overflow %d for %s", n, family)
			}
			total.B = int64(n)
		case bus.JetStreamOperationOutcomesMetric:
			key = "O " + labels["caller"] + " " + labels["kind"] + " " + labels["outcome"] + " " + labels["code"]
			cut.Events[key] = n
			continue
		default:
			return cut, fmt.Errorf("unlisted bank series %s", name)
		}
		if carry != 0 || !slices.Contains(APIFamilies, family) {
			return cut, fmt.Errorf("overflowed or unknown family %q", family)
		}
		cut.Families[family] = total
		if key != "" {
			cut.Events[key] = n
		}
	}
	if !start || !at || !valid || parts != [4]bool{true, true, true, true} {
		return cut, fmt.Errorf("missing or invalid required cut/lifetime samples: start=%t at=%t valid=%t parts=%v", start, at, valid, parts)
	}
	for _, family := range APIFamilies {
		if !seen[bus.JetStreamAPIBalanceMetric+" family="+family] {
			return cut, fmt.Errorf("missing required balance for %s", family)
		}
	}
	cut.Present = true
	if err := cut.validate(); err != nil {
		return cut, err
	}
	return cut, nil
}

func (c APICut) validate() error {
	if !c.Present || c.Start <= 0 || c.At < c.Start || math.IsNaN(c.Start) || math.IsNaN(c.At) || math.IsInf(c.Start, 0) || math.IsInf(c.At, 0) {
		return fmt.Errorf("missing cut or invalid times start=%v at=%v", c.Start, c.At)
	}
	for _, family := range APIFamilies {
		t, exists := c.Families[family]
		resolved, carry := bits.Add64(t.R, t.F, 0)
		if !exists || carry != 0 || resolved > t.A || t.B < 0 || uint64(t.B) != t.A-resolved {
			return fmt.Errorf("incoherent %s cut (A,R,F,B)=(%d,%d,%d,%d)", family, t.A, t.R, t.F, t.B)
		}
	}
	return nil
}

func MustAPICut(t testing.TB, body string) APICut {
	t.Helper()
	cut, err := ReadAPICut(body)
	if err != nil {
		t.Fatalf("incomplete JetStream API cut: %v", err)
	}
	return cut
}

// APIBounds describes an interval only when both endpoints are valid, monotone
// cuts of one lifetime. S is independently observed accepted publication evidence.
type APIBounds struct{ B0, B1, DA, DR, DF, Lower, Upper uint64 }

func APIInterval(opening, closing APICut) (map[string]APIBounds, error) {
	if err := opening.validate(); err != nil {
		return nil, err
	}
	if err := closing.validate(); err != nil {
		return nil, err
	}
	if opening.Lifetime != closing.Lifetime || opening.Start != closing.Start || closing.At <= opening.At {
		return nil, fmt.Errorf("different lifetimes or nonincreasing cut timestamps")
	}
	for key, value := range opening.Events {
		if closing.Events[key] < value {
			return nil, fmt.Errorf("counter %s decreased", key)
		}
	}
	bounds := make(map[string]APIBounds, len(APIFamilies))
	for _, family := range APIFamilies {
		o, c := opening.Families[family], closing.Families[family]
		if c.A < o.A || c.R < o.R || c.F < o.F {
			return nil, fmt.Errorf("%s cumulative counts decreased", family)
		}
		b := APIBounds{B0: uint64(o.B), B1: uint64(c.B), DA: c.A - o.A, DR: c.R - o.R, DF: c.F - o.F}
		upper, carry := bits.Add64(b.DR, b.B1, 0)
		// Control: B0 is replaced by B0', the attempts made within the request deadline before the opening
		// edge. In J7 the opening cut is taken after the late request's deadline, so B0' is 0.
		b0 := uint64(0)
		other, overflow := bits.Add64(b0, b.DA, 0)
		if carry != 0 || overflow != 0 || other < b.DF || upper != other-b.DF {
			return nil, fmt.Errorf("%s overflowed or incoherent interval", family)
		}
		b.Upper = upper
		if b.DR > b0 {
			b.Lower = b.DR - b0
		}
		bounds[family] = b
	}
	return bounds, nil
}

func RequireExactAPIDelta(t testing.TB, what string, opening, closing APICut, want map[string]uint64) {
	t.Helper()
	if _, err := APIInterval(opening, closing); err != nil {
		t.Fatalf("%s: incomplete interval: %v", what, err)
	}
	got := make(map[string]uint64)
	for key, n := range closing.Events {
		if d := n - opening.Events[key]; d != 0 {
			got[key] = d
		}
	}
	if !maps.Equal(got, want) {
		t.Fatalf("%s: exact source/caller/code/operation deltas got %v; want %v", what, got, want)
	}
	t.Logf("%s: expected=%v observed=%v", what, want, got)
}

// APIAtStart is the documented zero cut of an observed lifetime. Use it only
// when the fixture started its recorder before that process's first connection.
func APIAtStart(closing APICut) APICut {
	opening := APICut{Families: make(map[string]APITotals), Events: make(map[string]uint64), Lifetime: closing.Lifetime, Start: closing.Start, At: closing.Start, Present: true}
	for _, family := range APIFamilies {
		opening.Families[family] = APITotals{}
	}
	return opening
}
