package envoyload

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/metrics"
)

// apiContract is the committed contract capture whose coherent cuts the API tests read.
const apiContract = "contract-2999a369"

// apiRecorderSample is one of the recorder's samples a captured cut keeps: the requests it saw by
// inbox prefix, and when the sample was read.
type apiRecorderSample struct {
	Counts    map[string]int64 `json:"counts"`
	StartedAt time.Time        `json:"started_at"`
	EndedAt   time.Time        `json:"ended_at"`
}

// apiCapturedCut is one captured coherent cut: the read its /metrics answer and host readings
// give, and the recorder's samples before and after it.
type apiCapturedCut struct {
	name          string
	read          APICutRead
	before, after apiRecorderSample
	hostBefore    time.Time
	hostAfter     time.Time
}

// apiCaptured reads the captured cut name of the contract capture (name.prom or name.prom.gz with
// name.cut.json) as the reader's input of index: the request is the host's bracket around it, as
// the capture took it.
func apiCaptured(t *testing.T, name string, index int) apiCapturedCut {
	t.Helper()
	rel := apiContract + "/" + name + ".prom"
	if _, err := os.Stat(filepath.Join("testdata", "captured", filepath.FromSlash(rel))); err != nil {
		rel += ".gz"
	}
	body := capturedUnzipped(t, rel)
	var meta struct {
		HostBefore     time.Time         `json:"host_before"`
		HostAfter      time.Time         `json:"host_after"`
		Status         int               `json:"status"`
		RecorderBefore apiRecorderSample `json:"recorder_before"`
		RecorderAfter  apiRecorderSample `json:"recorder_after"`
	}
	if err := json.Unmarshal(capturedBytes(t, apiContract+"/"+name+".cut.json"), &meta); err != nil {
		t.Fatal(err)
	}
	if meta.Status != 200 {
		t.Fatalf("%s answered %d", name, meta.Status)
	}
	return apiCapturedCut{
		name:       name,
		read:       apiReadOf(index, body, meta.HostBefore, meta.HostAfter),
		before:     meta.RecorderBefore,
		after:      meta.RecorderAfter,
		hostBefore: meta.HostBefore,
		hostAfter:  meta.HostAfter,
	}
}

// apiReadOf is the reader's input of a /metrics answer body taken inside [before, after] on the
// host clock, its object named by its SHA-256.
func apiReadOf(index int, body []byte, before, after time.Time) APICutRead {
	read := APICutRead{Index: index, Body: body, RequestStartedAt: before, HostBefore: before}
	read.ResponseCompletedAt, read.HostAfter = new(after), new(after)
	if body != nil {
		read.Response = &ObjectRef{Object: fmt.Sprintf("artifacts/api-cut-%d.prom", index), Bytes: uint64(len(body)), SHA256: sha256Hex(body), ObjectGeneration: "1"}
	}
	return read
}

// apiSampleLine is the series of an exposition line, its text before the value.
func apiSampleLine(line string) string {
	i := strings.LastIndexByte(line, ' ')
	if i < 0 {
		return line
	}
	return line[:i]
}

// apiEdit is body with each line edit changes: edit returns the line's replacements, none to drop
// it. add lines are appended.
func apiEdit(body []byte, edit func(line string) []string, add ...string) []byte {
	var out []string
	for line := range strings.Lines(string(body)) {
		line = strings.TrimRight(line, "\n")
		if edit == nil || strings.HasPrefix(line, "#") || line == "" {
			out = append(out, line)
			continue
		}
		out = append(out, edit(line)...)
	}
	return []byte(strings.Join(append(out, add...), "\n") + "\n")
}

// apiSet is an edit that serves series with value, every other line unchanged.
func apiSet(series, value string) func(string) []string {
	return func(line string) []string {
		if apiSampleLine(line) == series {
			return []string{series + " " + value}
		}
		return []string{line}
	}
}

// apiDrop is an edit that drops series.
func apiDrop(series string) func(string) []string {
	return func(line string) []string {
		if apiSampleLine(line) == series {
			return nil
		}
		return []string{line}
	}
}

// apiFamilyLines is body with every count and balance of the bank replaced: each family of the
// catalogue serves its balance, 0 unless families gives it, and a family families gives serves its
// A as one SDK attempt series, its R as one answer and its F as one raw refusal. ts, where not 0,
// is the cut's time.
func apiFamilyLines(body []byte, ts float64, families map[string]APIBankCounts) []byte {
	var all []string
	edited := apiEdit(body, func(line string) []string {
		series := apiSampleLine(line)
		switch {
		case strings.HasPrefix(series, bus.JetStreamAPIBalanceMetric+"{"):
			all = append(all, strings.TrimSuffix(strings.TrimPrefix(series, bus.JetStreamAPIBalanceMetric+`{family="`), `"}`))
			return nil
		case strings.HasPrefix(series, bus.JetStreamAPIAttemptsMetric+"{"), strings.HasPrefix(series, bus.JetStreamAPIAnswersMetric+"{"),
			strings.HasPrefix(series, bus.JetStreamAPIRawRefusalsMetric+"{"):
			return nil
		case series == bus.JetStreamAPICutTimestampMetric && ts != 0:
			return []string{series + " " + strconv.FormatFloat(ts, 'f', -1, 64)}
		}
		return []string{line}
	})
	var add []string
	for _, family := range all {
		c := families[family]
		add = append(add, fmt.Sprintf(`%s{family=%q} %d`, bus.JetStreamAPIBalanceMetric, family, c.B))
		if c.A != 0 {
			add = append(add, fmt.Sprintf(`%s{family=%q,origin="sdk",caller="none"} %d`, bus.JetStreamAPIAttemptsMetric, family, c.A))
		}
		if c.R != 0 {
			add = append(add, fmt.Sprintf(`%s{family=%q,origin="sdk",caller="none",code="none"} %d`, bus.JetStreamAPIAnswersMetric, family, c.R))
		}
		if c.F != 0 {
			add = append(add, fmt.Sprintf(`%s{family=%q,caller="kv",cause="draining"} %d`, bus.JetStreamAPIRawRefusalsMetric, family, c.F))
		}
	}
	return apiEdit(edited, nil, add...)
}

// apiCutTime is the served cut time of a captured cut.
func apiCutTime(t *testing.T, c apiCapturedCut) float64 {
	t.Helper()
	cut := ReadAPICut(c.read)
	if cut.CutTimestamp == nil {
		t.Fatalf("%s serves no cut time", c.name)
	}
	return *cut.CutTimestamp
}

// requireReasons fails unless got holds every reason of want.
func requireReasons(t *testing.T, name string, got, want []string) {
	t.Helper()
	for _, w := range want {
		if !slices.Contains(got, w) {
			t.Errorf("%s: the reasons %v lack %s", name, got, w)
		}
	}
}

// A coherent cut is read whole from one /metrics answer. The real captured cut is complete, with
// its four parts, its fractional served times inside the host's readings, and every family's A, R,
// F and B; 2^53 - 1 is accepted. Each invalidity of one answer makes the cut incomplete with its
// reason, nothing clamped or read as zero: a part served twice (an equal value included) or torn,
// a missing or out-of-range part, a non-finite, non-integer or inexact count, a sum past 2^53, both
// torn tuples of two cuts, a balance other than A - R - F, a missing cut_valid or balance, an
// invalid cut, a served time outside the host's readings or before the lifetime's start, a counter
// served twice, a family outside the catalogue and no answer at all. A combination absent at the
// opening cut and served at the closing cut of one lifetime reads 0 there, so the interval's
// difference is the closing count; cut_valid and each balance stay required. A cut read back from a
// record is judged again from its fields, so a field changed after the reading makes it incomplete.
func TestAPICutsKeepTheirLifetimeAndRejectIncompleteEvidence(t *testing.T) {
	t.Parallel()
	valid := apiCaptured(t, "api-valid", 4)
	cut := ReadAPICut(valid.read)
	if cut.Status != APIComplete || len(cut.IncompleteReasons) != 0 {
		t.Fatalf("the captured cut reads %s %v, want complete", cut.Status, cut.IncompleteReasons)
	}
	if got := cut.Parts; got["0"] != 1376819159 || got["1"] != 3876247170 || got["2"] != 2751971104 || got["3"] != 3770568289 {
		t.Errorf("the parts read %v", got)
	}
	if ts := *cut.CutTimestamp; ts != 1797063429.5977829 || ts == float64(int64(ts)) {
		t.Errorf("the cut time reads %v, want the served fractional 1797063429.5977829", ts)
	}
	if *cut.LifetimeStart != 1797063377.5495489 || *cut.Valid != 1 {
		t.Errorf("the lifetime start reads %v and cut_valid %v", *cut.LifetimeStart, *cut.Valid)
	}
	if want := (APIBankCounts{A: 261, R: 255, F: 1, B: 5}); cut.Totals == nil || *cut.Totals != want || len(cut.Families) != 37 {
		t.Errorf("the totals read %+v over %d families, want %+v over the catalogue's 37", cut.Totals, len(cut.Families), want)
	}
	if got := cut.Families["CONSUMER.CREATE"]; got != (APIBankCounts{A: 10, R: 9, F: 1, B: 0}) {
		t.Errorf("CONSUMER.CREATE reads %+v", got)
	}
	if err := comparisonSchemaError(t, "#/$defs/cut", cut); err != nil {
		t.Errorf("the cut violates comparison-v1: %v", err)
	}

	answers := `envoy_jetstream_api_answers_total{family="STREAM.INFO",origin="sdk",caller="none",code="none"}`
	attempts := `envoy_jetstream_api_attempts_total{family="STREAM.INFO",origin="sdk",caller="none"}`
	part := func(p string) string { return fmt.Sprintf(`%s{part=%q}`, metrics.LifetimeIDMetric, p) }
	ts := *cut.CutTimestamp
	for _, row := range []struct {
		name string
		body []byte
		read func(*APICutRead)
		want []string
	}{
		{"a part served twice with an equal value", apiEdit(valid.read.Body, nil, part("2")+" 2751971104"), nil, []string{APICutDuplicatePart}},
		{"a torn identity: a part served twice with another value", apiEdit(valid.read.Body, nil, part("2")+" 1573395073"), nil, []string{APICutDuplicatePart}},
		{"a missing part", apiEdit(valid.read.Body, apiDrop(part("3"))), nil, []string{APICutMissingPart}},
		{"a part above 2^32 - 1", apiEdit(valid.read.Body, apiSet(part("0"), "4294967296")), nil, []string{APICutOutOfRange}},
		{"a fractional part", apiEdit(valid.read.Body, apiSet(part("1"), "1.5")), nil, []string{APICutNonInteger}},
		{"a NaN count", apiEdit(valid.read.Body, apiSet(attempts, "NaN")), nil, []string{APICutNonFinite}},
		{"an infinite count", apiEdit(valid.read.Body, apiSet(attempts, "+Inf")), nil, []string{APICutNonFinite}},
		{"a fractional count", apiEdit(valid.read.Body, apiSet(attempts, "198.5")), nil, []string{APICutNonInteger}},
		{"a negative count", apiEdit(valid.read.Body, apiSet(attempts, "-1")), nil, []string{APICutOutOfRange}},
		{"an exposed 2^53", apiEdit(valid.read.Body, apiSet(attempts, "9007199254740992")), nil, []string{APICutNotExactInteger}},
		{"a family's sum past 2^53", apiEdit(valid.read.Body, apiSet(attempts, "9007199254740000"),
			`envoy_jetstream_api_attempts_total{family="STREAM.INFO",origin="raw",caller="tail"} 9007199254740000`), nil, []string{APICutOverflow}},
		{"a torn tuple: A of the old cut with R of the new, its stored B", apiFamilyLines(valid.read.Body, 0, map[string]APIBankCounts{"STREAM.INFO": {A: 1, R: 2}}), nil,
			[]string{APICutAnswersExceedAttempts, APICutBalanceMismatch}},
		{"a torn tuple with its B recomputed as -1", apiFamilyLines(valid.read.Body, 0, map[string]APIBankCounts{"STREAM.INFO": {A: 1, R: 2, B: -1}}), nil,
			[]string{APICutAnswersExceedAttempts, APICutNegativeBalance}},
		{"a balance other than A - R - F", apiEdit(valid.read.Body, apiSet(`envoy_jetstream_api_unresolved_balance{family="DIRECT.GET"}`, "3")), nil, []string{APICutBalanceMismatch}},
		{"no cut_valid", apiEdit(valid.read.Body, apiDrop(bus.JetStreamAPICutValidMetric)), nil, []string{APICutMissingField}},
		{"a family with no balance", apiEdit(valid.read.Body, apiDrop(`envoy_jetstream_api_unresolved_balance{family="ACCOUNT.PURGE"}`)), nil, []string{APICutMissingField}},
		{"no lifetime start", apiEdit(valid.read.Body, apiDrop(metrics.LifetimeStartMetric)), nil, []string{APICutMissingField}},
		{"no cut time", apiEdit(valid.read.Body, apiDrop(bus.JetStreamAPICutTimestampMetric)), nil, []string{APICutMissingField}},
		{"a cut the bank calls invalid", apiEdit(valid.read.Body, apiSet(bus.JetStreamAPICutValidMetric, "0")), nil, []string{APICutNotValid}},
		{"a cut time after the host's reading after the answer", apiEdit(valid.read.Body, apiSet(bus.JetStreamAPICutTimestampMetric, strconv.FormatFloat(ts+1, 'f', -1, 64))), nil,
			[]string{APICutOutsideHostBracket}},
		{"a cut time before the host's reading before the request", apiEdit(valid.read.Body, apiSet(bus.JetStreamAPICutTimestampMetric, strconv.FormatFloat(ts-1, 'f', -1, 64))), nil,
			[]string{APICutOutsideHostBracket}},
		{"a lifetime start after the cut", apiEdit(valid.read.Body, apiSet(metrics.LifetimeStartMetric, strconv.FormatFloat(ts+0.5, 'f', -1, 64))), nil, []string{APICutOutOfOrder}},
		{"a request that ended before it started", valid.read.Body, func(r *APICutRead) { r.ResponseCompletedAt = new(r.RequestStartedAt.Add(-time.Millisecond)) },
			[]string{APICutOutOfOrder}},
		{"a count served twice", apiEdit(valid.read.Body, nil, answers+" 186"), nil, []string{APICutIncoherent}},
		{"a family outside the catalogue", apiEdit(valid.read.Body, nil, `envoy_jetstream_api_attempts_total{family="STREAM.FROB",origin="sdk",caller="none"} 1`), nil,
			[]string{APICutIncoherent}},
		{"no answer", nil, nil, []string{APICutNoResponse}},
	} {
		read := valid.read
		read.Body = row.body
		if row.body == nil {
			read.Response, read.ResponseCompletedAt = nil, nil
		}
		if row.read != nil {
			row.read(&read)
		}
		got := ReadAPICut(read)
		if got.Status != APIIncomplete {
			t.Errorf("%s: reads %s, want incomplete", row.name, got.Status)
		}
		requireReasons(t, row.name, got.IncompleteReasons, row.want)
		if err := comparisonSchemaError(t, "#/$defs/cut", got); err != nil {
			t.Errorf("%s: the incomplete cut violates comparison-v1: %v", row.name, err)
		}
		if !slices.Equal(got.Reasons(), got.IncompleteReasons) {
			t.Errorf("%s: the cut judged again from its fields reads %v, its reading %v", row.name, got.Reasons(), got.IncompleteReasons)
		}
	}

	largest := apiFamilyLines(valid.read.Body, 0, map[string]APIBankCounts{"STREAM.INFO": {A: 1<<53 - 1, B: 1<<53 - 1}})
	if got := ReadAPICut(apiReadOf(4, largest, valid.hostBefore, valid.hostAfter)); got.Status != APIComplete || got.Families["STREAM.INFO"].A != 1<<53-1 {
		t.Errorf("a count of 2^53 - 1 reads %s %v %+v, want complete and exact", got.Status, got.IncompleteReasons, got.Families["STREAM.INFO"])
	}

	opening, closing := apiCaptured(t, "api/calls/cut-before-calls", 1), apiCaptured(t, "api/calls/cut-after-calls", 2)
	refusal := `envoy_jetstream_api_raw_refusals_total{family="CONSUMER.CREATE",caller="durable",cause="max_payload"}`
	if strings.Contains(string(opening.read.Body), refusal) || !strings.Contains(string(closing.read.Body), refusal+" 1") {
		t.Fatalf("the captured cuts no longer hold the sparse raw refusal %s absent, then 1", refusal)
	}
	open, closed := ReadAPICut(opening.read), ReadAPICut(closing.read)
	if open.Status != APIComplete || open.Families["CONSUMER.CREATE"].F != 0 {
		t.Errorf("the opening cut with the refusal's combination absent reads %s %v, F %d, want complete with F 0", open.Status, open.IncompleteReasons, open.Families["CONSUMER.CREATE"].F)
	}
	iv := APICutInterval(open, closed)
	if iv.Status != APIComplete || apiVal(iv.DF) != 1 {
		t.Errorf("the interval of the sparse refusal reads %s %v with dF %v, want complete with the closing count 1", iv.Status, iv.IncompleteReasons, iv.DF)
	}

	for _, row := range []struct {
		name   string
		change func(*APICut)
		want   string
	}{
		{"a part removed from the record", func(c *APICut) { delete(c.Parts, "3") }, APICutMissingPart},
		{"a part listed twice in the record", func(c *APICut) { c.DuplicateParts = []string{"2"} }, APICutDuplicatePart},
		{"a part above 2^32 - 1 in the record", func(c *APICut) { c.Parts["0"] = 1 << 32 }, APICutOutOfRange},
		{"a stored balance other than A - R - F", func(c *APICut) {
			f := c.Families["DIRECT.GET"]
			f.B++
			c.Families["DIRECT.GET"] = f
			c.Totals.B++
		}, APICutBalanceMismatch},
		{"a clamped balance", func(c *APICut) {
			f := c.Families["DIRECT.GET"]
			c.Totals.R += f.A - f.F + 1 - f.R
			c.Totals.B -= f.B
			f.R, f.B = f.A-f.F+1, 0
			c.Families["DIRECT.GET"] = f
		}, APICutAnswersExceedAttempts},
		{"totals that are not the families' sum", func(c *APICut) { c.Totals.A++; c.Totals.B++ }, APICutIncoherent},
		{"a served time moved past the host's reading", func(c *APICut) { c.CutTimestamp = new(*c.CutTimestamp + 5) }, APICutOutsideHostBracket},
		{"an invalid cut", func(c *APICut) { c.Valid = new(0.0) }, APICutNotValid},
		{"no families", func(c *APICut) { c.Families = nil }, APICutMissingField},
		{"a reading's reason kept", func(c *APICut) { c.IncompleteReasons = []string{APICutNonFinite} }, APICutNonFinite},
	} {
		c := ReadAPICut(valid.read)
		row.change(&c)
		if got := c.Reasons(); !slices.Contains(got, row.want) {
			t.Errorf("%s: the cut judged again reads %v, want %s", row.name, got, row.want)
		}
	}
}

// An interval of two valid cuts of one lifetime uses both endpoint balances: L = max(0, dR - B0),
// U = dR + B1 = B0 + dA - dF, width U - L, elapsed the served cut times' difference, and the rate
// interval [L, U] over it. The real interval across the captured held publish keeps its balances; a
// late answer counts in dR with no new attempt; a late raw refusal moves F up and B down by one,
// both upper bounds exactly 0. Equal times, an endpoint past 2^53, a counter that decreases, a cut
// of another lifetime, cuts out of order and a missing endpoint leave the interval incomplete with
// no bound.
func TestAPIIntervalsUseBothBalances(t *testing.T) {
	t.Parallel()
	opening, closing := apiCaptured(t, "api/calls/cut-after-calls", 2), apiCaptured(t, "api/calls/cut-after-held-publish", 3)
	open, closed := ReadAPICut(opening.read), ReadAPICut(closing.read)
	iv := APICutInterval(open, closed)
	elapsed := *closed.CutTimestamp - *open.CutTimestamp
	if iv.Status != APIComplete || apiVal(iv.DA) != 1 || apiVal(iv.DR) != 1 || apiVal(iv.DF) != 0 || apiVal(iv.B0) != 5 || apiVal(iv.B1) != 5 ||
		apiVal(iv.L) != 0 || apiVal(iv.U) != 6 || apiVal(iv.Width) != 6 || apiVal(iv.ElapsedS) != elapsed || apiVal(iv.RateLower) != 0 || apiVal(iv.RateUpper) != 6/elapsed {
		t.Fatalf("the captured interval reads %+v, want dA 1, dR 1, dF 0, B0 5, B1 5, L 0, U 6 over %v s", iv, elapsed)
	}
	if iv.Open.Kind != APIOpenCut || apiVal(iv.Open.CutIndex) != 2 || iv.CloseCutIndex != 3 {
		t.Errorf("the interval joins %+v to %d, want cut 2 to cut 3", iv.Open, iv.CloseCutIndex)
	}
	if err := comparisonSchemaError(t, "#/$defs/interval", iv); err != nil {
		t.Errorf("the interval violates comparison-v1: %v", err)
	}

	base := apiCaptured(t, "api-valid", 4)
	ts := apiCutTime(t, base)
	// An opening cut, served before ts, is read in the host bracket's first half and a closing cut
	// in its second, so the two requests are in order on the host clock.
	mid := time.Unix(0, int64((ts-0.0001)*1e9)).UTC()
	cutOf := func(index int, at float64, families map[string]APIBankCounts) APICut {
		before, after := mid, base.hostAfter
		if at < ts {
			before, after = base.hostBefore, mid
		}
		return ReadAPICut(apiReadOf(index, apiFamilyLines(base.read.Body, at, families), before, after))
	}
	family := func(c APIBankCounts) map[string]APIBankCounts { return map[string]APIBankCounts{"STREAM.INFO": c} }
	late := APICutInterval(cutOf(0, ts-0.0002, family(APIBankCounts{A: 1, B: 1})), cutOf(1, ts, family(APIBankCounts{A: 1, R: 1})))
	if late.Status != APIComplete || apiVal(late.DA) != 0 || apiVal(late.DR) != 1 || apiVal(late.B0) != 1 || apiVal(late.L) != 0 || apiVal(late.U) != 1 {
		t.Errorf("a late answer reads %+v, want dA 0, dR 1, B0 1, L 0, U 1", late)
	}
	refused := APICutInterval(cutOf(0, ts-0.0002, family(APIBankCounts{A: 1, B: 1})), cutOf(1, ts, family(APIBankCounts{A: 1, F: 1})))
	if refused.Status != APIComplete || apiVal(refused.DF) != 1 || apiVal(refused.B1) != 0 || apiVal(refused.U) != 0 || apiVal(refused.B0)+apiVal(refused.DA)-apiVal(refused.DF) != 0 {
		t.Errorf("a late raw refusal reads %+v, want dF 1, B1 0 and both upper bounds 0", refused)
	}

	before, after := apiCaptured(t, "api-lifetime-before", 6), apiCaptured(t, "api-lifetime-after", 0)
	reordered := closed
	reordered.HostBefore = open.HostBefore.Add(-time.Second)
	for _, row := range []struct {
		name        string
		open, close APICut
		want        string
	}{
		{"equal cut times", cutOf(0, ts, family(APIBankCounts{A: 1, B: 1})), cutOf(1, ts, family(APIBankCounts{A: 1, R: 1})), APIIntervalNonPositiveElapsed},
		{"an endpoint past 2^53", cutOf(0, ts-0.0002, family(APIBankCounts{A: 1, B: 1})), cutOf(1, ts, family(APIBankCounts{A: 1 << 53, B: 1 << 53})), APIIntervalEndpointIncomplete},
		{"a counter that decreases", cutOf(0, ts-0.0002, family(APIBankCounts{A: 3, R: 3})), cutOf(1, ts, family(APIBankCounts{A: 2, R: 2})), APIIntervalCounterDecrease},
		{"a cut of another lifetime", ReadAPICut(before.read), ReadAPICut(after.read), APIIntervalEndpointIncomplete},
		{"cuts out of order on the host clock", open, reordered, APIIntervalOutOfOrder},
	} {
		got := APICutInterval(row.open, row.close)
		if got.Status != APIIncomplete || got.L != nil || got.U != nil || got.Width != nil || got.RateLower != nil {
			t.Errorf("%s: reads %+v, want incomplete with no bound", row.name, got)
		}
		requireReasons(t, row.name, got.IncompleteReasons, []string{row.want})
		if err := comparisonSchemaError(t, "#/$defs/interval", got); err != nil {
			t.Errorf("%s: violates comparison-v1: %v", row.name, err)
		}
	}

	lifetime := APILifetimeOf(APILifetimeIdentity{Program: cmdListener, InstanceID: "api-a", NATSUser: "api-a", InboxPrefix: "_INBOX.api-a"}, nil, []APICut{open, closed}, []APIInterval{iv})
	if got := lifetime.Intervals[0].derive(lifetime); got.Status != APIComplete || apiVal(got.U) != 6 {
		t.Errorf("the interval judged again from its lifetime reads %+v", got)
	}
	lifetime.Cuts = lifetime.Cuts[:1]
	if got := lifetime.Intervals[0].derive(lifetime); got.Status != APIIncomplete || !slices.Contains(got.IncompleteReasons, APIIntervalMissingEndpoint) {
		t.Errorf("an interval whose closing cut is gone reads %s %v, want incomplete with missing_endpoint", got.Status, got.IncompleteReasons)
	}
}

// A first interval opens at zero only at the served start of a fresh lifetime: the recorder
// subscribed before exec, a fresh prefix and user on every measured connection, the same-head J9
// installation proof, and host_before_exec <= start <= cut <= host_after. The captured restart of
// the contract capture's listener opens its new lifetime at zero: every startup request of it is
// counted, and the recorder's requests on its own fresh prefix alone bound them, none of the old
// lifetime's. Missing or late installation evidence, a reused prefix, no J9 proof, a start before
// exec and a common future offset of both served times leave it incomplete.
func TestAPILifetimeStartupIncludesEveryMeasuredConnection(t *testing.T) {
	t.Parallel()
	old, held := apiCaptured(t, "api-lifetime-before", 6), apiCaptured(t, "api/restart/held-at-startup", 0)
	first := apiCaptured(t, "api/api-lifetime-start", 0)
	install := APIInstallation{RecorderSubscribedAt: first.before.StartedAt, HostBeforeExec: old.hostAfter, FreshPrefixOnEveryConnection: true, J9InstallationProof: true}
	closing := ReadAPICut(held.read)
	if closing.Status != APIComplete {
		t.Fatalf("the restarted lifetime's cut reads %s %v", closing.Status, closing.IncompleteReasons)
	}
	if prior := ReadAPICut(old.read); prior.Parts["0"] == closing.Parts["0"] {
		t.Fatalf("the restart serves the old lifetime %v again", prior.Parts)
	}
	iv := APIZeroStartInterval(closing, &install)
	elapsed := *closing.CutTimestamp - *closing.LifetimeStart
	if iv.Status != APIComplete || iv.Open.Kind != APIOpenZeroStart || apiVal(iv.DA) != 45 || apiVal(iv.DR) != 45 || apiVal(iv.DF) != 0 || apiVal(iv.B0) != 0 ||
		apiVal(iv.B1) != 0 || apiVal(iv.L) != 45 || apiVal(iv.U) != 45 || apiVal(iv.ElapsedS) != elapsed {
		t.Fatalf("the restart's zero start reads %+v, want every one of its 45 startup requests from its own start", iv)
	}
	lifetime := APILifetimeOf(APILifetimeIdentity{Program: cmdListener, InstanceID: "api-b", NATSUser: "api-b", InboxPrefix: "_INBOX.api-b"}, &install, []APICut{closing}, []APIInterval{iv})
	if err := comparisonSchemaError(t, "#/$defs/lifetime", lifetime); err != nil {
		t.Errorf("the restarted lifetime violates comparison-v1: %v", err)
	}
	if got := iv.derive(lifetime); got.Status != APIComplete {
		t.Errorf("the zero start judged again from its lifetime reads %s %v", got.Status, got.IncompleteReasons)
	}
	fresh := APISampleOf(closing,
		APISampleBefore{TakenAt: held.before.StartedAt, QLo: held.before.Counts["_INBOX.api-b"], Sources: apiSources(held.before.EndedAt, APISourceRecorder, APISourceDenialLogs), Complete: true},
		APISampleAfter{TakenAt: held.after.EndedAt.Add(time.Second), QHi: held.after.Counts["_INBOX.api-b"], PHi: closing.Codes(), Fence: apiFence(held.after.EndedAt),
			Sources: apiSources(held.after.EndedAt, APISourceRecorder, APISourceReplyView), Complete: true})
	if v, why := fresh.judge(closing, true); v != RowPass {
		t.Errorf("the fresh prefix's startup requests read %s (%s), want pass: Q %d against A - F %d", v, why, fresh.Before.QLo, closing.Totals.A-closing.Totals.F)
	}
	reused := APISampleOf(closing,
		APISampleBefore{TakenAt: held.before.StartedAt, QLo: held.before.Counts["_INBOX.api-b"] + held.before.Counts["_INBOX.api-a"], Sources: fresh.Before.Sources, Complete: true}, fresh.After)
	if v, _ := reused.judge(closing, true); v != RowFail {
		t.Errorf("counting the old lifetime's prefix as the new one's reads %s, want fail", v)
	}
	if got := APICutInterval(ReadAPICut(old.read), closing); got.Status != APIIncomplete {
		t.Errorf("an interval from the old lifetime into the new reads %s, want incomplete: startup counts never carry across a restart", got.Status)
	}

	start, ts := *closing.LifetimeStart, *closing.CutTimestamp
	future := ReadAPICut(apiReadOf(0, apiEdit(apiEdit(held.read.Body, apiSet(metrics.LifetimeStartMetric, strconv.FormatFloat(start+1, 'f', -1, 64))),
		apiSet(bus.JetStreamAPICutTimestampMetric, strconv.FormatFloat(ts+1, 'f', -1, 64))), held.hostBefore, held.hostAfter))
	lateRecorder, reusedPrefix, noProof := install, install, install
	lateRecorder.RecorderSubscribedAt = old.hostAfter.Add(time.Millisecond)
	reusedPrefix.FreshPrefixOnEveryConnection = false
	noProof.J9InstallationProof = false
	beforeExec := install
	beforeExec.HostBeforeExec = time.Unix(0, int64(start*1e9)).Add(time.Millisecond).UTC()
	for _, row := range []struct {
		name    string
		closing APICut
		install *APIInstallation
		want    string
	}{
		{"a common future offset of both served times", future, &install, APIIntervalEndpointIncomplete},
		{"no installation evidence", closing, nil, APIIntervalMissingInstallation},
		{"a recorder subscribed after exec", closing, &lateRecorder, APIIntervalMissingInstallation},
		{"a prefix not fresh on every connection", closing, &reusedPrefix, APIIntervalMissingInstallation},
		{"no J9 installation proof", closing, &noProof, APIIntervalMissingInstallation},
		{"a served start before exec", closing, &beforeExec, APIIntervalOutsideHostBracket},
	} {
		got := APIZeroStartInterval(row.closing, row.install)
		if got.Status != APIIncomplete || got.L != nil || got.U != nil {
			t.Errorf("%s: reads %+v, want incomplete with no bound", row.name, got)
		}
		requireReasons(t, row.name, got.IncompleteReasons, []string{row.want})
	}
	if future.Status != APIIncomplete || !slices.Contains(future.IncompleteReasons, APICutOutsideHostBracket) {
		t.Errorf("both served times past the host's reading read %s %v, want outside_host_bracket", future.Status, future.IncompleteReasons)
	}
}

// apiFence is a terminal fence whose every step ended by at.
func apiFence(at time.Time) APIFence {
	return APIFence{NativeCompletionAt: new(at), ProducerStopAt: new(at), LogEOFAt: new(at), TransportDrainAt: new(at), CallbackFenceAt: new(at)}
}

// apiVal is *p, the zero value where p is nil.
func apiVal[T any](p *T) T {
	var zero T
	if p == nil {
		return zero
	}
	return *p
}
