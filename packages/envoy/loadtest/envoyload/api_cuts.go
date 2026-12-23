package envoyload

// api_cuts.go is H10A's reader of the counter bank's coherent cuts (COUNTERS.md, "One response,
// one cut", "Endpoints and intervals" and "Sources and lifetimes"): it reads one copied bank cut
// whole from one /metrics answer, duplicate-aware, and never stitches, clamps or fills a field; it
// joins two valid cuts of one lifetime into an endpoint interval, or a lifetime's served start to
// its first cut where the installation evidence allows a zero start; and it judges a cut, an
// interval and a lifetime read back from comparison.api again from their own fields, so a record
// that calls complete what its fields make incomplete fails. It registers the rules of the
// classes derived-bank-identity, reader-validated-metadata and endpoint-interval, and the readers
// of traffic.api-coherent and traffic.api-interval.

import (
	"cmp"
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/metrics"
)

// The statuses of a cut, an interval and a lifetime (comparison-v1).
const (
	APIComplete   = "complete"
	APIIncomplete = "incomplete"
)

// The reasons a cut is incomplete (comparison-v1's $defs.cut.incomplete_reasons).
const (
	APICutNoResponse            = "no_response"
	APICutMissingField          = "missing_field"
	APICutMissingPart           = "missing_part"
	APICutDuplicatePart         = "duplicate_part"
	APICutNonFinite             = "non_finite"
	APICutNonInteger            = "non_integer"
	APICutOutOfRange            = "out_of_range"
	APICutNotExactInteger       = "not_exact_integer"
	APICutCounterDecrease       = "counter_decrease"
	APICutOverflow              = "overflow"
	APICutAnswersExceedAttempts = "answers_and_refusals_exceed_attempts"
	APICutBalanceMismatch       = "balance_mismatch"
	APICutNegativeBalance       = "negative_balance"
	APICutIncoherent            = "incoherent"
	APICutNotValid              = "not_valid"
	APICutOutsideHostBracket    = "outside_host_bracket"
	APICutOutOfOrder            = "out_of_order"
)

// The reasons an interval is incomplete (comparison-v1's $defs.interval.incomplete_reasons). An
// interval whose endpoints are of two lifetimes is endpoint_incomplete: its closing cut is no
// endpoint of the opening cut's lifetime.
const (
	APIIntervalEndpointIncomplete  = "endpoint_incomplete"
	APIIntervalMissingEndpoint     = "missing_endpoint"
	APIIntervalNonPositiveElapsed  = "non_positive_elapsed"
	APIIntervalCounterDecrease     = "counter_decrease"
	APIIntervalNegativeBalance     = "negative_balance"
	APIIntervalOutsideHostBracket  = "outside_host_bracket"
	APIIntervalOutOfOrder          = "out_of_order"
	APIIntervalMissingInstallation = "missing_installation"
)

// The kinds of an interval's opening: a cut of its lifetime, or the lifetime's served start at
// zero.
const (
	APIOpenCut       = "cut"
	APIOpenZeroStart = "zero_start"
)

// apiExactCount is 2^53: an exposition integer at or above it has no exact float64, so a count or
// a sum that reaches it is invalid evidence, never rounded into equality.
const apiExactCount = 1 << 53

// apiParts are the values of envoy_jetstream_api_lifetime_id's part label, in order.
var apiParts = metrics.LifetimeParts[:]

// apiFamilies are the family label values of the bank (internal/bus/jsapi.go's apiFamilies, as the
// pinned catalogue holds them), other last.
var apiFamilies = []string{"INFO", "STREAM.CREATE", "STREAM.UPDATE", "STREAM.NAMES", "STREAM.LIST", "STREAM.INFO", "STREAM.DELETE",
	"STREAM.PURGE", "STREAM.SNAPSHOT", "STREAM.RESTORE", "STREAM.MSG.DELETE", "STREAM.MSG.GET", "STREAM.PEER.REMOVE",
	"STREAM.PEER.EVACUATE", "STREAM.CANCEL_MOVE", "STREAM.LEADER.STEPDOWN", "DIRECT.GET", "CONSUMER.CREATE",
	"CONSUMER.DURABLE.CREATE", "CONSUMER.NAMES", "CONSUMER.LIST", "CONSUMER.INFO", "CONSUMER.DELETE", "CONSUMER.PAUSE",
	"CONSUMER.UNPIN", "CONSUMER.RESET", "CONSUMER.LEADER.STEPDOWN", "CONSUMER.PEER.REMOVE", "CONSUMER.PEER.EVACUATE",
	"META.LEADER.STEPDOWN", "META.RESCUE", "SERVER.REMOVE", "SERVER.EVACUATE", "ACCOUNT.PURGE", "ACCOUNT.STREAM.MOVE",
	"ACCOUNT.STREAM.CANCEL_MOVE", "other"}

// apiRawCallers are the fixed callers of the raw senders and the repository's operations, and
// apiCallers the caller label's complete list: none, which only SDK requests take, the raw
// callers, and other.
var (
	apiRawCallers = []string{"session_consumers", "stored_publish", "async_publish", "kv", "durable", "stream_state", "stored_read",
		"kept_lane", "census", "spent_proofs", "stream_subjects", "mcp_bridge", "tail", "topology"}
	apiCallers = append(append([]string{"none"}, apiRawCallers...), "other")
)

// APIBankCounts is A, R, F and B of a family or of a program's lifetime total at one cut.
type APIBankCounts struct {
	A int64 `json:"A"`
	R int64 `json:"R"`
	F int64 `json:"F"`
	B int64 `json:"B"`
}

func (c APIBankCounts) add(o APIBankCounts) APIBankCounts {
	return APIBankCounts{A: c.A + o.A, R: c.R + o.R, F: c.F + o.F, B: c.B + o.B}
}

// countsReasons are each way c is no valid bank tuple: a negative or inexact count, R + F above
// A, and a B other than A - R - F or below zero.
func (c APIBankCounts) reasons() []string {
	var out []string
	for _, v := range []int64{c.A, c.R, c.F} {
		switch {
		case v < 0:
			out = append(out, APICutOutOfRange)
		case v >= apiExactCount:
			out = append(out, APICutNotExactInteger)
		}
	}
	if c.B >= apiExactCount || c.B <= -apiExactCount {
		out = append(out, APICutNotExactInteger)
	}
	if c.R+c.F > c.A {
		out = append(out, APICutAnswersExceedAttempts)
	}
	if c.B < 0 {
		out = append(out, APICutNegativeBalance)
	}
	if c.B != c.A-c.R-c.F {
		out = append(out, APICutBalanceMismatch)
	}
	return out
}

// APICutRead is one metrics response the reader takes a cut from: the cut's index in its
// lifetime, the answer's body (nil where the request got none) and its stored object, when the
// request started and its answer completed, and the host's independent readings before the
// request and after the answer.
type APICutRead struct {
	Index               int
	Body                []byte
	Response            *ObjectRef
	RequestStartedAt    time.Time
	ResponseCompletedAt *time.Time
	HostBefore          time.Time
	HostAfter           *time.Time
}

// apiOperationKey is one combination of envoy_jetstream_operation_outcomes_total.
type apiOperationKey struct{ caller, kind, outcome, code string }

// APICut is one copied bank cut (comparison-v1's $defs.cut): its request, answer and host
// readings; the four parts as read, each part served more than once listed; the cut time, the
// lifetime's start and the validity; each family's A, R, F and B and the lifetime's totals; and
// its status with every reason it is incomplete. A cut keeps what it read and names why, never a
// value filled from another answer. codes, operations and counts are the answer's own counts by
// code, by operation outcome and by series, which a cut read back from a record does not hold.
type APICut struct {
	Index               int                      `json:"index"`
	RequestStartedAt    time.Time                `json:"request_started_at"`
	ResponseCompletedAt *time.Time               `json:"response_completed_at"`
	Response            *ObjectRef               `json:"response"`
	HostBefore          time.Time                `json:"host_before"`
	HostAfter           *time.Time               `json:"host_after"`
	Parts               map[string]int64         `json:"parts"`
	DuplicateParts      []string                 `json:"duplicate_parts"`
	CutTimestamp        *float64                 `json:"cut_timestamp"`
	LifetimeStart       *float64                 `json:"lifetime_start"`
	Valid               *float64                 `json:"valid"`
	Families            map[string]APIBankCounts `json:"families"`
	Totals              *APIBankCounts           `json:"totals"`
	Status              string                   `json:"status"`
	IncompleteReasons   []string                 `json:"incomplete_reasons"`

	codes      map[string]int64
	operations map[apiOperationKey]int64
	counts     map[string]int64
}

// MarshalJSON writes the cut with its lists as arrays, never null.
func (c APICut) MarshalJSON() ([]byte, error) {
	type plain APICut
	p := plain(c)
	p.Parts, p.DuplicateParts, p.IncompleteReasons = nonNilMap(p.Parts), nonNilSlice(p.DuplicateParts), nonNilSlice(p.IncompleteReasons)
	return json.Marshal(p)
}

// apiReasons is a set of reasons, written sorted.
type apiReasons map[string]bool

func (r apiReasons) add(reasons ...string) {
	for _, reason := range reasons {
		r[reason] = true
	}
}

func (r apiReasons) sorted() []string { return slices.Sorted(maps.Keys(r)) }

// apiSeconds is t in Unix seconds, as the bank serves its times.
func apiSeconds(t time.Time) float64 { return float64(t.Unix()) + float64(t.Nanosecond())/1e9 }

// ReadAPICut reads one cut from in, duplicate-aware: each of the four lifetime parts exactly once,
// an integer from 0 to 2^32 - 1; the lifetime's start, the cut time and cut_valid once each and
// finite; every count a whole number from 0 below 2^53, each combination served once, and each
// family's and the lifetime's sums below 2^53 too; each family of the catalogue's balance once. A
// combination of the four sparse counters a cut does not serve reads 0 within it, as they serve a
// combination only from its first count; every other field is required. The cut is complete only
// when its fields hold too: cut_valid 1, B = A - R - F >= 0 for each family and for the totals, the
// cut time within the host's readings around the request and not before the lifetime's start.
func ReadAPICut(in APICutRead) (c APICut) {
	c = APICut{Index: in.Index, RequestStartedAt: in.RequestStartedAt, ResponseCompletedAt: in.ResponseCompletedAt, Response: in.Response,
		HostBefore: in.HostBefore, HostAfter: in.HostAfter, Parts: map[string]int64{}, DuplicateParts: []string{}}
	reasons := apiReasons{}
	defer func() {
		c.IncompleteReasons = reasons.sorted()
		c.IncompleteReasons = c.Reasons()
		c.Status = APIComplete
		if len(c.IncompleteReasons) > 0 {
			c.Status = APIIncomplete
		}
	}()
	if in.Body == nil || in.Response == nil || in.ResponseCompletedAt == nil {
		reasons.add(APICutNoResponse)
		return c
	}
	exp, err := parseExposition(in.Body)
	if err != nil {
		reasons.add(APICutIncoherent)
		return c
	}
	c.codes, c.operations, c.counts = map[string]int64{}, map[apiOperationKey]int64{}, map[string]int64{}
	families := map[string]*APIBankCounts{}
	balances := map[string]int64{}
	seenPart, seenMeta := map[string]int{}, map[string]int{}
	whole := func(v float64) string {
		switch {
		case math.IsNaN(v) || math.IsInf(v, 0):
			return APICutNonFinite
		case v != math.Trunc(v):
			return APICutNonInteger
		case math.Abs(v) >= apiExactCount:
			return APICutNotExactInteger
		}
		return ""
	}
	family := func(name string) *APIBankCounts {
		if families[name] == nil {
			families[name] = &APIBankCounts{}
		}
		return families[name]
	}
	for _, s := range exp.samples {
		switch s.name {
		case metrics.LifetimeIDMetric:
			p, ok := s.labels["part"]
			if !ok || len(s.labels) != 1 || !slices.Contains(apiParts, p) {
				reasons.add(APICutIncoherent)
				continue
			}
			if seenPart[p]++; seenPart[p] > 1 {
				if !slices.Contains(c.DuplicateParts, p) {
					c.DuplicateParts = append(c.DuplicateParts, p)
				}
				continue
			}
			switch bad := whole(s.value); {
			case bad != "":
				reasons.add(bad)
			case s.value < 0 || s.value > math.MaxUint32:
				reasons.add(APICutOutOfRange)
			default:
				c.Parts[p] = int64(s.value)
			}
		case metrics.LifetimeStartMetric, bus.JetStreamAPICutTimestampMetric, bus.JetStreamAPICutValidMetric:
			if len(s.labels) != 0 {
				reasons.add(APICutIncoherent)
				continue
			}
			if seenMeta[s.name]++; seenMeta[s.name] > 1 {
				reasons.add(APICutIncoherent)
				continue
			}
			if math.IsNaN(s.value) || math.IsInf(s.value, 0) {
				reasons.add(APICutNonFinite)
				continue
			}
			v := new(s.value)
			switch s.name {
			case metrics.LifetimeStartMetric:
				c.LifetimeStart = v
			case bus.JetStreamAPICutTimestampMetric:
				c.CutTimestamp = v
			default:
				c.Valid = v
			}
		case bus.JetStreamAPIAttemptsMetric, bus.JetStreamAPIAnswersMetric, bus.JetStreamAPIRawRefusalsMetric, bus.JetStreamOperationOutcomesMetric:
			key := seriesName(s.name, s.labels)
			if _, twice := c.counts[key]; twice || !apiDeclaredSample(s.name, s.labels) {
				reasons.add(APICutIncoherent)
				continue
			}
			if bad := whole(s.value); bad != "" {
				reasons.add(bad)
				continue
			}
			if s.value < 0 {
				reasons.add(APICutOutOfRange)
				continue
			}
			v := int64(s.value)
			c.counts[key] = v
			switch s.name {
			case bus.JetStreamAPIAttemptsMetric:
				family(s.labels["family"]).A += v
			case bus.JetStreamAPIAnswersMetric:
				family(s.labels["family"]).R += v
				c.codes[s.labels["code"]] += v
			case bus.JetStreamAPIRawRefusalsMetric:
				family(s.labels["family"]).F += v
			default:
				c.operations[apiOperationKey{s.labels["caller"], s.labels["kind"], s.labels["outcome"], s.labels["code"]}] += v
			}
		case bus.JetStreamAPIBalanceMetric:
			f, ok := s.labels["family"]
			if _, twice := balances[f]; twice || !ok || len(s.labels) != 1 || !slices.Contains(apiFamilies, f) {
				reasons.add(APICutIncoherent)
				continue
			}
			if bad := whole(s.value); bad != "" {
				reasons.add(bad)
				continue
			}
			balances[f] = int64(s.value)
		}
	}
	for _, p := range apiParts {
		if _, ok := c.Parts[p]; !ok {
			reasons.add(APICutMissingPart)
		}
	}
	if len(c.DuplicateParts) > 0 {
		reasons.add(APICutDuplicatePart)
	}
	read := map[string]APIBankCounts{}
	representable := true
	var totals APIBankCounts
	for _, name := range apiFamilies {
		f := family(name)
		b, ok := balances[name]
		if !ok {
			reasons.add(APICutMissingField)
		}
		f.B = b
		for _, v := range []int64{f.A, f.R, f.F, totals.A + f.A, totals.R + f.R, totals.F + f.F} {
			if v >= apiExactCount {
				reasons.add(APICutOverflow)
				representable = false
			}
		}
		if bad := f.reasons(); len(bad) > 0 {
			reasons.add(bad...)
			if f.B < 0 {
				representable = false
			}
		}
		read[name] = *f
		totals = totals.add(*f)
	}
	for name := range families {
		if !slices.Contains(apiFamilies, name) {
			reasons.add(APICutIncoherent)
		}
	}
	if representable {
		c.Families, c.Totals = read, &totals
	}
	return c
}

// apiDeclaredSample is whether a sample of one of the bank's counters has exactly its series'
// declared labels, each with a declared value.
func apiDeclaredSample(series string, labels map[string]string) bool {
	decls := declaredLabels[series]
	if len(labels) != len(decls) {
		return false
	}
	for label, value := range labels {
		d, ok := decls[label]
		if !ok || !slices.Contains(d.values, value) {
			return false
		}
	}
	return true
}

// Codes is the cut's answers by code, summed over families, origins and callers: R_k. A cut read
// back from a record holds none.
func (c APICut) Codes() map[string]int64 { return maps.Clone(c.codes) }

// OperationCount is the cut's count of one operation outcome combination, 0 where it serves none.
func (c APICut) OperationCount(caller, kind, outcome, code string) int64 {
	return c.operations[apiOperationKey{caller, kind, outcome, code}]
}

// Reasons is every reason the cut is incomplete, judged again from its fields and joined to the
// reasons its reading gave: no answer; a missing, duplicated or out-of-range part; a missing time,
// validity or family; an invalid cut; a family or a total that is no valid tuple or past 2^53;
// totals that are not the families' sum; a request out of order, a lifetime start after the cut,
// or a cut time outside the host's readings. A field changed after the reading changes them.
func (c APICut) Reasons() []string {
	r := apiReasons{}
	r.add(c.IncompleteReasons...)
	if c.Response == nil || c.ResponseCompletedAt == nil || c.HostAfter == nil {
		r.add(APICutNoResponse)
	}
	for _, p := range apiParts {
		v, ok := c.Parts[p]
		switch {
		case !ok:
			r.add(APICutMissingPart)
		case v < 0 || v > math.MaxUint32:
			r.add(APICutOutOfRange)
		}
	}
	for p := range c.Parts {
		if !slices.Contains(apiParts, p) {
			r.add(APICutIncoherent)
		}
	}
	if len(c.DuplicateParts) > 0 {
		r.add(APICutDuplicatePart)
	}
	if c.CutTimestamp == nil || c.LifetimeStart == nil || c.Valid == nil {
		r.add(APICutMissingField)
	}
	if c.Valid != nil && *c.Valid != 1 {
		r.add(APICutNotValid)
	}
	if len(c.Families) == 0 || c.Totals == nil {
		r.add(APICutMissingField)
	} else {
		var sum APIBankCounts
		for _, name := range apiFamilies {
			f, ok := c.Families[name]
			if !ok {
				r.add(APICutMissingField)
			}
			r.add(f.reasons()...)
			sum = sum.add(f)
		}
		for name := range c.Families {
			if !slices.Contains(apiFamilies, name) {
				r.add(APICutIncoherent)
			}
		}
		if sum != *c.Totals {
			r.add(APICutIncoherent)
		}
		for _, bad := range c.Totals.reasons() {
			if bad == APICutNotExactInteger {
				bad = APICutOverflow
			}
			r.add(bad)
		}
	}
	if c.ResponseCompletedAt != nil && c.HostAfter != nil &&
		(c.RequestStartedAt.Before(c.HostBefore) || c.ResponseCompletedAt.Before(c.RequestStartedAt) || c.HostAfter.Before(*c.ResponseCompletedAt)) {
		r.add(APICutOutOfOrder)
	}
	if c.CutTimestamp != nil && c.LifetimeStart != nil && *c.LifetimeStart > *c.CutTimestamp {
		r.add(APICutOutOfOrder)
	}
	if c.CutTimestamp != nil && c.HostAfter != nil && (*c.CutTimestamp < apiSeconds(c.HostBefore) || *c.CutTimestamp > apiSeconds(*c.HostAfter)) {
		r.add(APICutOutsideHostBracket)
	}
	return r.sorted()
}

// complete is whether the cut, judged again from its fields, is complete.
func (c APICut) complete() bool { return len(c.Reasons()) == 0 }

// sameLifetime is whether two cuts carry the same four parts and the same served start.
func (c APICut) sameLifetime(o APICut) bool {
	return maps.Equal(c.Parts, o.Parts) && c.LifetimeStart != nil && o.LifetimeStart != nil && *c.LifetimeStart == *o.LifetimeStart
}

// APIIntervalOpen is an interval's opening: a cut of its lifetime by index, or the lifetime's
// served start at zero.
type APIIntervalOpen struct {
	Kind     string `json:"kind"`
	CutIndex *int   `json:"cut_index,omitempty"`
}

// APIInterval is one endpoint interval of a lifetime (comparison-v1's $defs.interval): dA, dR and
// dF between its endpoints, B0 and B1 at them, L = max(0, dR - B0), U = dR + B1 = B0 + dA - dF,
// width U - L, the elapsed served time and the rate interval [L, U] over it. An incomplete interval
// carries no bound.
type APIInterval struct {
	Open              APIIntervalOpen `json:"open"`
	CloseCutIndex     int             `json:"close_cut_index"`
	DA                *int64          `json:"dA"`
	DR                *int64          `json:"dR"`
	DF                *int64          `json:"dF"`
	B0                *int64          `json:"B0"`
	B1                *int64          `json:"B1"`
	L                 *int64          `json:"L"`
	U                 *int64          `json:"U"`
	Width             *int64          `json:"width"`
	ElapsedS          *float64        `json:"elapsed_s"`
	RateLower         *float64        `json:"rate_lower"`
	RateUpper         *float64        `json:"rate_upper"`
	Status            string          `json:"status"`
	IncompleteReasons []string        `json:"incomplete_reasons"`
}

// MarshalJSON writes the interval's reasons as an array, never null.
func (iv APIInterval) MarshalJSON() ([]byte, error) {
	type plain APIInterval
	p := plain(iv)
	p.IncompleteReasons = nonNilSlice(p.IncompleteReasons)
	return json.Marshal(p)
}

// finish sets the interval's bounds from its endpoint balances where no reason makes it
// incomplete, else its status and reasons with no bound.
func (iv APIInterval) finish(reasons apiReasons, open, closing APIBankCounts, elapsed float64) APIInterval {
	if elapsed > 0 {
		iv.ElapsedS = new(elapsed)
	} else {
		reasons.add(APIIntervalNonPositiveElapsed)
	}
	if open.B < 0 || closing.B < 0 {
		reasons.add(APIIntervalNegativeBalance)
	}
	iv.DA, iv.DR, iv.DF = new(closing.A-open.A), new(closing.R-open.R), new(closing.F-open.F)
	iv.B0, iv.B1 = new(open.B), new(closing.B)
	if *iv.DA < 0 || *iv.DR < 0 || *iv.DF < 0 {
		reasons.add(APIIntervalCounterDecrease)
	}
	iv.IncompleteReasons = reasons.sorted()
	if len(reasons) > 0 {
		iv.Status = APIIncomplete
		if *iv.DA < 0 || *iv.DR < 0 || *iv.DF < 0 || *iv.B0 < 0 || *iv.B1 < 0 {
			iv.DA, iv.DR, iv.DF, iv.B0, iv.B1 = nil, nil, nil, nil, nil
		}
		return iv
	}
	l, u := max(0, *iv.DR-*iv.B0), *iv.DR+*iv.B1
	iv.L, iv.U, iv.Width = new(l), new(u), new(u-l)
	iv.RateLower, iv.RateUpper = new(float64(l)/elapsed), new(float64(u)/elapsed)
	iv.Status = APIComplete
	return iv
}

// incompleteInterval is an interval with reasons and no value.
func incompleteInterval(open APIIntervalOpen, closeIndex int, reasons ...string) APIInterval {
	return APIInterval{Open: open, CloseCutIndex: closeIndex, Status: APIIncomplete, IncompleteReasons: apiReasonsOf(reasons...).sorted()}
}

func apiReasonsOf(reasons ...string) apiReasons {
	r := apiReasons{}
	r.add(reasons...)
	return r
}

// APICutInterval is the interval of two cuts of one lifetime. Both must be complete and of the same
// lifetime, the closing cut requested after the opening one answered, its served time later, and
// no family's count, the totals' or any served combination's lower at the closing cut; else the
// interval is incomplete and carries no bound.
func APICutInterval(open, closing APICut) APIInterval {
	iv := APIInterval{Open: APIIntervalOpen{Kind: APIOpenCut, CutIndex: new(open.Index)}, CloseCutIndex: closing.Index}
	if !open.complete() || !closing.complete() || !open.sameLifetime(closing) {
		return incompleteInterval(iv.Open, iv.CloseCutIndex, APIIntervalEndpointIncomplete)
	}
	reasons := apiReasons{}
	if open.HostAfter.After(closing.HostBefore) {
		reasons.add(APIIntervalOutOfOrder)
	}
	for name, f := range open.Families {
		if g := closing.Families[name]; g.A < f.A || g.R < f.R || g.F < f.F {
			reasons.add(APIIntervalCounterDecrease)
		}
	}
	if open.counts != nil && closing.counts != nil {
		for key, v := range open.counts {
			if closing.counts[key] < v {
				reasons.add(APIIntervalCounterDecrease)
			}
		}
	}
	return iv.finish(reasons, *open.Totals, *closing.Totals, *closing.CutTimestamp-*open.CutTimestamp)
}

// APIInstallation is the evidence a lifetime's first interval opens at zero with: the recorder
// subscribed before exec, the host's reading before exec, a fresh prefix and user on every
// measured connection, and the same-head J9 before-first-request installation proof.
type APIInstallation struct {
	RecorderSubscribedAt         time.Time `json:"recorder_subscribed_at"`
	HostBeforeExec               time.Time `json:"host_before_exec"`
	FreshPrefixOnEveryConnection bool      `json:"fresh_prefix_on_every_connection"`
	J9InstallationProof          bool      `json:"j9_installation_proof"`
}

// APIZeroStartInterval is the first interval of a fresh lifetime, from its served start at zero to
// its first cut: every startup and background request of the lifetime and none of an older one.
// It needs installation evidence whose recorder subscribed before exec, a fresh prefix on every
// connection and the J9 proof, and host_before_exec <= start <= cut <= host_after; missing
// installation evidence is incomplete, never an old-series exception.
func APIZeroStartInterval(closing APICut, install *APIInstallation) APIInterval {
	iv := APIInterval{Open: APIIntervalOpen{Kind: APIOpenZeroStart}, CloseCutIndex: closing.Index}
	reasons := apiReasons{}
	switch {
	case install == nil:
		reasons.add(APIIntervalMissingInstallation)
	case install.RecorderSubscribedAt.After(install.HostBeforeExec) || !install.FreshPrefixOnEveryConnection || !install.J9InstallationProof:
		reasons.add(APIIntervalMissingInstallation)
	}
	if !closing.complete() {
		reasons.add(APIIntervalEndpointIncomplete)
		return incompleteInterval(iv.Open, iv.CloseCutIndex, reasons.sorted()...)
	}
	start, at := *closing.LifetimeStart, *closing.CutTimestamp
	if install != nil && (apiSeconds(install.HostBeforeExec) > start || start > at || at > apiSeconds(*closing.HostAfter)) {
		reasons.add(APIIntervalOutsideHostBracket)
	}
	return iv.finish(reasons, APIBankCounts{}, *closing.Totals, at-start)
}

// APIConnection is one measured connection of a lifetime as a server saw it.
type APIConnection struct {
	ServerID         string    `json:"server_id"`
	ServerGeneration uint64    `json:"server_generation"`
	CID              uint64    `json:"cid"`
	Name             string    `json:"name"`
	NATSUser         string    `json:"nats_user"`
	SeenAt           time.Time `json:"seen_at"`
	Source           string    `json:"source"`
}

// APILifetimeIdentity is what the program map records of one measured process lifetime: its
// program and mode, its generation, machine and edge mode, and its own NATS user, inbox prefix and
// connections.
type APILifetimeIdentity struct {
	Program     string
	Mode        *string
	InstanceID  string
	MachineID   *string
	Edge        bool
	NATSUser    string
	InboxPrefix string
	Connections []APIConnection
}

// APILifetime is one measured process lifetime (comparison-v1's $defs.lifetime): its identity, its
// four parts and served start, its installation evidence, its cuts, the intervals that join only
// its own cuts by index, each cut's outside samples, and its status.
type APILifetime struct {
	Program       string           `json:"program"`
	Mode          *string          `json:"mode"`
	InstanceID    string           `json:"instance_id"`
	MachineID     *string          `json:"machine_id"`
	Edge          bool             `json:"edge"`
	NATSUser      string           `json:"nats_user"`
	InboxPrefix   string           `json:"inbox_prefix"`
	Connections   []APIConnection  `json:"connections"`
	LifetimeID    map[string]int64 `json:"lifetime_id"`
	LifetimeStart *float64         `json:"lifetime_start"`
	Installation  *APIInstallation `json:"installation"`
	Cuts          []APICut         `json:"cuts"`
	Intervals     []APIInterval    `json:"intervals"`
	Samples       []APISample      `json:"samples"`
	Status        string           `json:"status"`
}

// MarshalJSON writes the lifetime's lists as arrays, never null.
func (l APILifetime) MarshalJSON() ([]byte, error) {
	type plain APILifetime
	p := plain(l)
	p.Connections, p.Cuts, p.Intervals, p.Samples = nonNilSlice(p.Connections), nonNilSlice(p.Cuts), nonNilSlice(p.Intervals), nonNilSlice(p.Samples)
	return json.Marshal(p)
}

// APILifetimeOf is the lifetime of id with its cuts and intervals: its four parts and served start
// are its first complete cut's, nil where none is complete, and its status is judged from its cuts
// and intervals; the outside samples are added by the comparison of each cut.
func APILifetimeOf(id APILifetimeIdentity, install *APIInstallation, cuts []APICut, intervals []APIInterval) APILifetime {
	l := APILifetime{Program: id.Program, Mode: id.Mode, InstanceID: id.InstanceID, MachineID: id.MachineID, Edge: id.Edge, NATSUser: id.NATSUser,
		InboxPrefix: id.InboxPrefix, Connections: nonNilSlice(slices.Clone(id.Connections)), Installation: install, Cuts: slices.Clone(cuts),
		Intervals: slices.Clone(intervals), Samples: []APISample{}}
	for _, c := range cuts {
		if c.complete() {
			l.LifetimeID, l.LifetimeStart = maps.Clone(c.Parts), new(*c.LifetimeStart)
			break
		}
	}
	l.Status = l.derivedStatus()
	return l
}

// cut is the lifetime's cut of index.
func (l APILifetime) cut(index int) (APICut, bool) {
	i := slices.IndexFunc(l.Cuts, func(c APICut) bool { return c.Index == index })
	if i < 0 {
		return APICut{}, false
	}
	return l.Cuts[i], true
}

// derivedStatus is the lifetime's status judged again: complete only with its parts and start,
// at least one cut, every cut and interval complete, and every sample complete.
func (l APILifetime) derivedStatus() string {
	if l.LifetimeID == nil || l.LifetimeStart == nil || len(l.Cuts) == 0 {
		return APIIncomplete
	}
	for _, c := range l.Cuts {
		if !c.complete() {
			return APIIncomplete
		}
	}
	for _, iv := range l.Intervals {
		if iv.derive(l).Status != APIComplete {
			return APIIncomplete
		}
	}
	for _, s := range l.Samples {
		c, ok := l.cut(s.CutIndex)
		if v, _ := s.judge(c, ok); v == RowIncomplete {
			return APIIncomplete
		}
	}
	return APIComplete
}

// derive is the interval judged again from its lifetime's cuts and installation evidence: an
// endpoint the lifetime does not hold, or a cut of another lifetime than the lifetime's own parts,
// leaves it incomplete.
func (iv APIInterval) derive(l APILifetime) APIInterval {
	closing, ok := l.cut(iv.CloseCutIndex)
	if !ok {
		return incompleteInterval(iv.Open, iv.CloseCutIndex, APIIntervalMissingEndpoint)
	}
	own := func(c APICut) bool { return l.LifetimeID != nil && maps.Equal(c.Parts, l.LifetimeID) }
	switch iv.Open.Kind {
	case APIOpenZeroStart:
		if !own(closing) {
			return incompleteInterval(iv.Open, iv.CloseCutIndex, APIIntervalEndpointIncomplete)
		}
		return APIZeroStartInterval(closing, l.Installation)
	case APIOpenCut:
		if iv.Open.CutIndex == nil {
			return incompleteInterval(iv.Open, iv.CloseCutIndex, APIIntervalMissingEndpoint)
		}
		open, ok := l.cut(*iv.Open.CutIndex)
		if !ok {
			return incompleteInterval(iv.Open, iv.CloseCutIndex, APIIntervalMissingEndpoint)
		}
		if !own(open) || !own(closing) {
			return incompleteInterval(iv.Open, iv.CloseCutIndex, APIIntervalEndpointIncomplete)
		}
		return APICutInterval(open, closing)
	}
	return incompleteInterval(iv.Open, iv.CloseCutIndex, APIIntervalMissingEndpoint)
}

// sameBounds is whether two complete intervals hold the same values.
func (iv APIInterval) sameBounds(o APIInterval) bool {
	eq := func(a, b *int64) bool { return (a == nil) == (b == nil) && (a == nil || *a == *b) }
	feq := func(a, b *float64) bool { return (a == nil) == (b == nil) && (a == nil || *a == *b) }
	return eq(iv.DA, o.DA) && eq(iv.DR, o.DR) && eq(iv.DF, o.DF) && eq(iv.B0, o.B0) && eq(iv.B1, o.B1) && eq(iv.L, o.L) && eq(iv.U, o.U) &&
		eq(iv.Width, o.Width) && feq(iv.ElapsedS, o.ElapsedS)
}

// apiJudged is one piece of API evidence judged again: its verdict and why.
type apiJudged struct {
	verdict RowVerdict
	detail  string
}

// apiWorst is the worst of parts, fail before incomplete before pass, each part that does not
// pass named; empty is incomplete with none.
func apiWorst(none string, parts []apiJudged) (RowVerdict, string) {
	if len(parts) == 0 {
		return RowIncomplete, none
	}
	rank := map[RowVerdict]int{RowPass: 0, RowIncomplete: 1, RowFail: 2}
	worst := RowPass
	var details []string
	for _, p := range parts {
		if rank[p.verdict] > rank[worst] {
			worst = p.verdict
		}
	}
	for _, p := range parts {
		if p.verdict == worst {
			details = append(details, p.detail)
		}
	}
	return worst, joinIssues(details)
}

// judgeStatus is a stored status against the status its fields give: complete where they are,
// incomplete where they are not and the record says so, and a fail where the record reports
// complete what its fields make incomplete.
func judgeStatus(what, stored string, reasons []string) apiJudged {
	switch {
	case len(reasons) == 0 && stored == APIComplete:
		return apiJudged{RowPass, what + " is complete"}
	case len(reasons) == 0:
		return apiJudged{RowFail, fmt.Sprintf("%s reads complete, and the record writes %s", what, cmp.Or(stored, "no status"))}
	case stored == APIComplete:
		return apiJudged{RowFail, fmt.Sprintf("%s reads incomplete (%s), and the record reports it complete", what, strings.Join(reasons, ", "))}
	}
	return apiJudged{RowIncomplete, fmt.Sprintf("%s is incomplete: %s", what, strings.Join(reasons, ", "))}
}

// lifetimeName names a lifetime in a verdict's detail.
func (l APILifetime) name() string { return l.Program + " " + l.InstanceID }

// coherentParts are each cut of l judged again from its fields, with its parts and served start.
func (l APILifetime) coherentParts() []apiJudged {
	var out []apiJudged
	if l.LifetimeID == nil || l.LifetimeStart == nil {
		out = append(out, apiJudged{RowIncomplete, l.name() + " has no lifetime parts or served start"})
	}
	if len(l.Cuts) == 0 {
		out = append(out, apiJudged{RowIncomplete, l.name() + " holds no cut"})
	}
	for _, c := range l.Cuts {
		out = append(out, judgeStatus(fmt.Sprintf("%s's cut %d", l.name(), c.Index), c.Status, c.Reasons()))
	}
	return out
}

// intervalParts are each interval of l judged again from its cuts: a stored complete interval
// that the cuts make incomplete, or whose values they do not give, fails.
func (l APILifetime) intervalParts() []apiJudged {
	if len(l.Intervals) == 0 {
		return []apiJudged{{RowIncomplete, l.name() + " holds no interval"}}
	}
	var out []apiJudged
	for _, iv := range l.Intervals {
		what := fmt.Sprintf("%s's interval to cut %d", l.name(), iv.CloseCutIndex)
		got := iv.derive(l)
		j := judgeStatus(what, iv.Status, got.IncompleteReasons)
		if j.verdict == RowPass && !iv.sameBounds(got) {
			j = apiJudged{RowFail, fmt.Sprintf("%s holds values its cuts do not give: L %v, U %v, against %v, %v", what, apiDeref(iv.L), apiDeref(iv.U), apiDeref(got.L), apiDeref(got.U))}
		}
		out = append(out, j)
	}
	return out
}

// identityParts is l's identity judged: its four parts present, and each complete cut's the same.
func (l APILifetime) identityParts() []apiJudged {
	if l.LifetimeID == nil {
		return []apiJudged{{RowIncomplete, l.name() + " has no lifetime parts"}}
	}
	var out []apiJudged
	for _, c := range l.Cuts {
		if !c.complete() {
			continue
		}
		if !maps.Equal(c.Parts, l.LifetimeID) {
			out = append(out, apiJudged{RowFail, fmt.Sprintf("%s's cut %d serves the parts %v, not its lifetime's %v", l.name(), c.Index, c.Parts, l.LifetimeID)})
		} else {
			out = append(out, apiJudged{RowPass, fmt.Sprintf("%s's cut %d serves its lifetime's parts", l.name(), c.Index)})
		}
	}
	return out
}

// metadataReasons are the reasons of a cut its metadata gives: its times, validity and order.
var metadataReasons = []string{APICutMissingField, APICutNotValid, APICutOutsideHostBracket, APICutOutOfOrder, APICutNoResponse}

// metadataParts are each cut of l's metadata judged again.
func (l APILifetime) metadataParts() []apiJudged {
	var out []apiJudged
	for _, c := range l.Cuts {
		var bad []string
		for _, r := range c.Reasons() {
			if slices.Contains(metadataReasons, r) {
				bad = append(bad, r)
			}
		}
		stored := c.Status
		if stored == APIIncomplete && len(bad) == 0 {
			stored = APIComplete
		}
		out = append(out, judgeStatus(fmt.Sprintf("%s's cut %d's times and validity", l.name(), c.Index), stored, bad))
	}
	return out
}

// apiDeref is *p, or nil for a nil pointer, for a verdict's detail.
func apiDeref[T any](p *T) any {
	if p == nil {
		return nil
	}
	return *p
}

// APIRowEvidence is the evidence a series row of an API class holds for its rule: the series, the
// lifetime of the row's process, the operations of comparison.api and the native proof.
type APIRowEvidence struct {
	Series     string
	Lifetime   *APILifetime
	Operations []APIOperation
	Proof      *APIProof
}

// apiRowRule is the rule of an API class: it reads the row's APIRowEvidence and judges it by
// judge; a row with none is incomplete, naming the file whose evidence it lacks.
func apiRowRule(file string, judge func(APIRowEvidence) (RowVerdict, string)) EvidenceClassRule {
	return func(ev SeriesEvidence) Judgement {
		j := Judgement{Tolerance: Tolerance{Kind: ToleranceRule}, ProgramValue: ev.Program}
		row, ok := ev.Extension.(APIRowEvidence)
		if !ok {
			j.Verdict, j.Reason = RowIncomplete, fmt.Sprintf("%s reads the row's API evidence (APIRowEvidence), which the row lacks", file)
			return j
		}
		j.Verdict, j.Reason = judge(row)
		return j
	}
}

// lifetimeRule judges a row by parts of its lifetime.
func lifetimeRule(file string, parts func(APILifetime) []apiJudged) EvidenceClassRule {
	return apiRowRule(file, func(row APIRowEvidence) (RowVerdict, string) {
		if row.Lifetime == nil {
			return RowIncomplete, file + " reads the row's lifetime, which its evidence lacks"
		}
		return apiWorst("no evidence", parts(*row.Lifetime))
	})
}

// apiSection is the record's comparison.api, or the incomplete verdict of a reader of file where it
// is null or does not read.
func apiSection(rec *ComparisonRecord, file string) (*APIEvidence, *ClauseVerdict) {
	ev, err := ParseAPIEvidence(rec.API)
	switch {
	case err != nil:
		return nil, &ClauseVerdict{Status: ClauseIncomplete, Detail: fmt.Sprintf("comparison.api does not read (%v), so %s has nothing to judge", err, file)}
	case ev == nil:
		return nil, &ClauseVerdict{Status: ClauseIncomplete, Detail: "the record holds no API evidence: comparison.api is null, so " + file + " has nothing to judge"}
	}
	return ev, nil
}

// apiClauseReader is a reader of a clause from the parts of each lifetime of comparison.api.
func apiClauseReader(file string, parts func(APILifetime) []apiJudged) CountersClauseReader {
	return func(rec *ComparisonRecord) ClauseVerdict {
		ev, bad := apiSection(rec, file)
		if bad != nil {
			return *bad
		}
		var all []apiJudged
		for _, l := range ev.Lifetimes {
			all = append(all, parts(l)...)
		}
		v, detail := apiWorst("comparison.api holds no measured lifetime", all)
		status, _ := rowStatus(v)
		return ClauseVerdict{Status: status, Detail: detail}
	}
}

func init() {
	RegisterEvidenceClassRule(ClassDerivedBankIdentity, lifetimeRule("api_cuts.go", APILifetime.identityParts))
	RegisterEvidenceClassRule(ClassReaderValidatedMetadata, lifetimeRule("api_cuts.go", APILifetime.metadataParts))
	RegisterEvidenceClassRule(ClassEndpointInterval, lifetimeRule("api_cuts.go", APILifetime.intervalParts))
	RegisterCountersClauseReader("traffic.api-coherent", apiClauseReader("api_cuts.go", APILifetime.coherentParts))
	RegisterCountersClauseReader("traffic.api-interval", apiClauseReader("api_cuts.go", APILifetime.intervalParts))
}
