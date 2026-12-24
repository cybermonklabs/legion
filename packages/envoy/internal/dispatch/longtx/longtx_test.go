package longtx

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"
)

func parsedTime(t *testing.T, raw string) time.Time {
	t.Helper()
	parsed, err := time.Parse(time.RFC3339Nano, raw)
	if err != nil {
		t.Fatal(err)
	}
	return parsed
}

const openPayload = `msg="dispatch: transaction open longer than 5s" process=p1 tx=42@1#3/7 path="dispatch/api.run run.go:12 < caller" pid=42 backend_start=2026-12-06T11:00:00Z vxid=3/7 xact_start=2026-12-06T12:00:00.1Z application="room sync" age_ms=5001`

// A record reads alike from the three forms: a gcloud array, sink entries one per line and a local
// text log; its own time wins over the entry's timestamp, and the entry's pod is its source. In
// either JSON form a value that is no LogEntry (null, a number, an array, a field of another type)
// is skipped, and the entry after it still reads.
func TestReadInputFormsAndTimePrecedence(t *testing.T) {
	t.Parallel()
	const at = "2026-12-06T12:00:05.123Z"
	payload := `time=` + at + ` level=WARN ` + openPayload
	entry := map[string]any{
		"timestamp":   "2026-12-06T13:00:00Z",
		"textPayload": payload,
		"resource":    map[string]any{"labels": map[string]any{"pod_name": "dispatch-pod"}},
	}
	encoded, err := json.Marshal(entry)
	if err != nil {
		t.Fatal(err)
	}
	want := Line{Time: parsedTime(t, at), Kind: OpenLine, Process: "p1", Tx: "42@1#3/7", Path: "dispatch/api.run run.go:12 < caller",
		PID: 42, BackendStart: "2026-12-06T11:00:00Z", VXID: "3/7", XactStart: "2026-12-06T12:00:00.1Z", Application: "room sync", AgeMs: 5001}
	for _, row := range []struct{ name, input, source string }{
		{"array", "[" + string(encoded) + "]", "dispatch-pod"},
		{"json lines", string(encoded) + "\n" + `{"textPayload":"unrelated"}` + "\n", "dispatch-pod"},
		{"array after values that are no entry", `[null,17,[],{"textPayload":5},` + string(encoded) + "]", "dispatch-pod"},
		{"json lines after values that are no entry", "{}\nnull\n17\n[]\n" + `{"resource":{"labels":[]}}` + "\n" + string(encoded) + "\n", "dispatch-pod"},
		{"text", payload + "\n", "local"},
	} {
		t.Run(row.name, func(t *testing.T) {
			got, err := Read(strings.NewReader(row.input), "local", want.Time, want.Time)
			if err != nil {
				t.Fatal(err)
			}
			expected := want
			expected.Source = row.source
			if !reflect.DeepEqual(got, []Line{expected}) {
				t.Fatalf("got %+v, want %+v", got, expected)
			}
		})
	}
}

// A jsonPayload is read as the record's attributes, its timestamp standing in for a record with no
// time of its own; a record's own time wins even over a timestamp that does not parse.
func TestReadJSONPayloadAndTimestampFallback(t *testing.T) {
	t.Parallel()
	const at = "2026-12-06T12:00:06Z"
	input := `{"timestamp":"` + at + `","jsonPayload":{"message":"dispatch: long transaction ended","process":"p1","tx":"56@1#4/2","path":"dispatch/api.run x.go:1","pid":56,"application":"","length_min_ms":5100,"length_ms":6001,"end":"unknown","seen":"closed","closed":true}}`
	when := parsedTime(t, at)
	got, err := Read(strings.NewReader(input), "export", when, when)
	want := []Line{{Time: when, Source: "export", Kind: EndLine, Process: "p1", Tx: "56@1#4/2", Path: "dispatch/api.run x.go:1", PID: 56,
		LengthMinMs: 5100, LengthMs: 6001, End: Unknown, Seen: SeenClosed, Closed: true}}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v, %v, want %+v", got, err, want)
	}
	input = strings.Replace(input, `"timestamp":"`+at+`"`, `"timestamp":"bad"`, 1)
	input = strings.Replace(input, `"message":`, `"time":"`+at+`","message":`, 1)
	got, err = Read(strings.NewReader(input), "export", when, when)
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("line time with bad envelope: got %+v, %v", got, err)
	}
}

// A record that does not parse is skipped: no process, an age under 5 s or one that does not read,
// a pid that does not read, no tx, a time that does not read, an end outside the three, a
// coverage record with no reason or no from, and an unterminated quote. Broken JSON is an error,
// and an empty log or one with no record reads none.
func TestReadSkipsMalformedAndUnrelatedRecords(t *testing.T) {
	t.Parallel()
	const prefix = `time=2026-12-06T12:00:05Z level=WARN `
	const valid = prefix + `msg="dispatch: transaction open longer than 5s" process=p1 tx=p-1 path="a \"quoted\" path" pid=3 age_ms=5000`
	const coverage = prefix + `msg="dispatch: transaction observation incomplete" process=p1 reason=failed from=2026-12-06T12:00:00Z`
	input := strings.Join([]string{
		"unstructured log", prefix + `msg="dispatch: request" tx=p-1`,
		strings.Replace(valid, "process=p1 ", "", 1),
		strings.Replace(valid, "age_ms=5000", "age_ms=bad", 1),
		strings.Replace(valid, "age_ms=5000", "age_ms=4999", 1),
		strings.Replace(valid, "pid=3", "pid=bad", 1),
		strings.Replace(valid, "tx=p-1", "tx=", 1),
		strings.Replace(valid, "time=2026-12-06T12:00:05Z", "time=bad", 1),
		valid + " earliest_start=bad",
		coverage + " incomplete=bad",
		prefix + `msg="dispatch: long transaction ended" process=p1 tx=p-1 length_ms=6000 end=maybe`,
		strings.Replace(coverage, "reason=failed ", "", 1),
		strings.Replace(coverage, " from=2026-12-06T12:00:00Z", "", 1),
		prefix + `msg="dispatch: transaction open longer than 5s" process=p1 tx=p-1 path="unterminated`,
		valid,
		coverage,
	}, "\n")
	got, err := Read(strings.NewReader(input), "local", time.Time{}, time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC))
	if err != nil || len(got) != 2 || got[0].Path != `a "quoted" path` || got[1].Kind != CoverageLine || got[1].Reason != ReasonFailed {
		t.Fatalf("got %+v, %v", got, err)
	}
	for _, input := range []string{"[", "[{}", "{broken", "[{}] trailing", "{}\n{"} {
		if _, err := Read(strings.NewReader(input), "broken", time.Time{}, time.Now()); err == nil {
			t.Errorf("broken JSON %q returned no error", input)
		}
	}
	for _, input := range []string{"", " \n", "[]", "{}", "[null,17,[],{}]", "{}\nnull\n17\n[]\n{}"} {
		if got, err := Read(strings.NewReader(input), "empty", time.Time{}, time.Now()); err != nil || len(got) != 0 {
			t.Errorf("input %q: got %+v, %v", input, got, err)
		}
	}
}

// The span includes both its ends, to the nanosecond, and a text line longer than a read buffer is
// read whole.
func TestReadInclusiveEdgesAndLargeTextLine(t *testing.T) {
	t.Parallel()
	from := parsedTime(t, "2026-12-06T12:00:05Z")
	to := from.Add(5 * time.Second)
	var input strings.Builder
	for i, at := range []time.Time{from.Add(-time.Nanosecond), from, from.Add(time.Nanosecond), to.Add(-time.Nanosecond), to, to.Add(time.Nanosecond)} {
		fmt.Fprintf(&input, "time=%s msg=%q process=p1 tx=p-%d age_ms=5000 path=%q\n", at.Format(time.RFC3339Nano), OpenMessage, i, strings.Repeat("x", 70000))
	}
	got, err := Read(strings.NewReader(input.String()), "text", from, to)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 4 {
		t.Fatalf("got %d lines, want four inclusive-edge lines", len(got))
	}
	for i, line := range got {
		if line.Tx != fmt.Sprintf("p-%d", i+1) {
			t.Errorf("line %d: %+v", i, line)
		}
	}
}

// Each captured fixture read over each span of its expectations, which list every record the span
// holds and none outside it, as a separate reading of the fixture wrote them (testdata/README.md
// names the commands). The export is read again as a sink's entries, one per line.
func TestReadCapturedFixtures(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"local-dispatch.slog", "cloud-logging-export.json"} {
		t.Run(name, func(t *testing.T) {
			input, err := os.ReadFile("testdata/" + name)
			if err != nil {
				t.Fatal(err)
			}
			spans := fixtureSpans(t, name)
			for _, span := range spans {
				got, err := Read(bytes.NewReader(input), name, span.From, span.To)
				if err != nil {
					t.Fatal(err)
				}
				if !reflect.DeepEqual(got, span.Lines) {
					t.Errorf("%s to %s:\ngot  %+v\nwant %+v", span.From, span.To, got, span.Lines)
				}
			}
			if !strings.HasSuffix(name, ".json") {
				return
			}
			var entries []json.RawMessage
			if err := json.Unmarshal(input, &entries); err != nil {
				t.Fatal(err)
			}
			var ndjson bytes.Buffer
			for _, entry := range entries {
				if err := json.Compact(&ndjson, entry); err != nil {
					t.Fatal(err)
				}
				ndjson.WriteByte('\n')
			}
			for _, span := range spans {
				got, err := Read(bytes.NewReader(ndjson.Bytes()), name, span.From, span.To)
				if err != nil || !reflect.DeepEqual(got, span.Lines) {
					t.Errorf("sink export %s to %s: got %+v, %v, want %+v", span.From, span.To, got, err, span.Lines)
				}
			}
		})
	}
}

// fixtureSpan is one span of a fixture's expectations: the span, the records it holds, and,
// where judged, the verdict's pass and its long transactions', coverage records' and gaps' counts.
type fixtureSpan struct {
	From, To time.Time
	Lines    []Line
	Judged   *struct {
		Pass                         bool
		Transactions, Coverage, Gaps int
		Expected                     []string
	}
}

func fixtureSpans(t *testing.T, name string) []fixtureSpan {
	t.Helper()
	data, err := os.ReadFile("testdata/" + name + ".spans.json")
	if err != nil {
		t.Fatal(err)
	}
	var spans []fixtureSpan
	if err := json.Unmarshal(data, &spans); err != nil {
		t.Fatal(err)
	}
	return spans
}

// Judge on each captured fixture's judged spans: whether it passes, and how many long
// transactions, coverage records and gaps it finds, each span's expectation written apart from
// Judge.
func TestJudgeCapturedFixtures(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"local-dispatch.slog", "cloud-logging-export.json"} {
		input, err := os.ReadFile("testdata/" + name)
		if err != nil {
			t.Fatal(err)
		}
		for _, span := range fixtureSpans(t, name) {
			if span.Judged == nil {
				continue
			}
			verdict, err := Judge([]Log{{Source: name, Reader: bytes.NewReader(input)}}, span.From, span.To, span.Judged.Expected)
			if err != nil {
				t.Fatal(err)
			}
			if verdict.Pass != span.Judged.Pass || len(verdict.Transactions) != span.Judged.Transactions ||
				len(verdict.Coverage) != span.Judged.Coverage || len(verdict.Gaps) != span.Judged.Gaps {
				t.Errorf("%s %s to %s: pass %t, %d long transactions, %d coverage records, %d gaps (%+v); want %+v",
					name, span.From, span.To, verdict.Pass, len(verdict.Transactions), len(verdict.Coverage), len(verdict.Gaps), verdict.Gaps, *span.Judged)
			}
		}
	}
}

// lifecycle is a process's lifecycle records, one each 4 s from at, the last a stop where stop is
// set, and nothing after the last where it is not.
func lifecycle(process string, at time.Time, covered int, stop bool) string {
	var text strings.Builder
	fmt.Fprintf(&text, "time=%s level=INFO msg=%q process=%s interval_ms=4000\n", at.Format(time.RFC3339Nano), StartedMessage, process)
	previous := at
	for i := 1; i <= covered; i++ {
		now := at.Add(time.Duration(i) * CoverageInterval)
		message := CoveredMessage
		if stop && i == covered {
			message = StoppedMessage
		}
		fmt.Fprintf(&text, "time=%s level=INFO msg=%q process=%s from=%s observations=0 failures=0 unresolved=0\n",
			now.Format(time.RFC3339Nano), message, process, previous.Format(time.RFC3339Nano))
		previous = now
	}
	return text.String()
}

// The verdict's rule on each kind of evidence: full coverage with only short work passes;
// an empty log, a long transaction (open before the span and still open after it, with no record
// inside it), a coverage record, a process whose records stop with no stop record, a stop that
// names unresolved transactions, an expected process the log does not hold and a source that
// wrote in the span with no observer each fail.
func TestJudgeHoldsEveryKindOfIncompleteEvidenceToFail(t *testing.T) {
	t.Parallel()
	start := parsedTime(t, "2026-12-06T12:00:00Z")
	from, to := start.Add(10*time.Second), start.Add(30*time.Second)
	covered := lifecycle("p1", start, 12, true)
	judge := func(text string, expected ...string) Verdict {
		t.Helper()
		verdict, err := Judge([]Log{{Source: "local", Reader: strings.NewReader(text)}}, from, to, expected)
		if err != nil {
			t.Fatal(err)
		}
		return verdict
	}
	if verdict := judge(covered); !verdict.Pass || verdict.Acknowledgements != 5 {
		t.Errorf("full coverage, no record: pass %t, %d acknowledgements, gaps %+v, want a pass and 5", verdict.Pass, verdict.Acknowledgements, verdict.Gaps)
	}
	if verdict := judge(""); verdict.Pass {
		t.Error("an empty log passed")
	}
	long := covered +
		fmt.Sprintf("time=%s level=WARN msg=%q process=p1 tx=9@1#2/2 pid=9 age_ms=5100\n", start.Add(6*time.Second).Format(time.RFC3339Nano), OpenMessage) +
		fmt.Sprintf("time=%s level=WARN msg=%q process=p1 tx=9@1#2/2 pid=9 age_ms=35100\n", start.Add(36*time.Second).Format(time.RFC3339Nano), OpenMessage)
	if verdict := judge(long); verdict.Pass || len(verdict.Transactions) != 1 || len(verdict.Records) != 5 {
		t.Errorf("a long transaction with no record in the span: pass %t, transactions %+v, %d records", verdict.Pass, verdict.Transactions, len(verdict.Records))
	}
	incomplete := covered + fmt.Sprintf("time=%s level=WARN msg=%q process=p1 reason=unresolved from=%s length_min_ms=4500 length_ms=5300\n",
		start.Add(9*time.Second).Format(time.RFC3339Nano), CoverageMessage, start.Add(4*time.Second).Format(time.RFC3339Nano))
	if verdict := judge(incomplete); !verdict.Pass || len(verdict.Coverage) != 0 {
		t.Errorf("a coverage record before the span: pass %t, coverage %+v, want a pass with none", verdict.Pass, verdict.Coverage)
	}
	incomplete = covered + fmt.Sprintf("time=%s level=WARN msg=%q process=p1 reason=unresolved from=%s length_min_ms=4500 length_ms=5300\n",
		start.Add(12*time.Second).Format(time.RFC3339Nano), CoverageMessage, start.Add(7*time.Second).Format(time.RFC3339Nano))
	if verdict := judge(incomplete); verdict.Pass || len(verdict.Coverage) != 1 {
		t.Errorf("a coverage record in the span: pass %t, coverage %+v", verdict.Pass, verdict.Coverage)
	}
	gapsAre := func(verdict Verdict, reasons ...string) bool {
		if verdict.Pass || len(verdict.Gaps) != len(reasons) {
			return false
		}
		for i, reason := range reasons {
			if verdict.Gaps[i].Reason != reason {
				return false
			}
		}
		return true
	}
	if verdict := judge(lifecycle("p1", start, 4, false)); !gapsAre(verdict, GapInterrupted, GapNoProcess) ||
		!verdict.Gaps[0].From.Equal(start.Add(16*time.Second)) || !verdict.Gaps[1].From.Equal(start.Add(16*time.Second)) {
		t.Errorf("records that stop with no stop record: pass %t, gaps %+v, want an interruption from 16 s that no process covers", verdict.Pass, verdict.Gaps)
	}
	unresolved := strings.Replace(lifecycle("p1", start, 5, true), "unresolved=0\n", "unresolved=1\n", -1)
	if verdict := judge(unresolved); !gapsAre(verdict, GapUnresolved, GapNoProcess) {
		t.Errorf("a stop with a transaction unresolved, 10 s before the span ends: pass %t, gaps %+v", verdict.Pass, verdict.Gaps)
	}
	if verdict := judge(covered, "dispatch-other"); verdict.Pass || len(verdict.Gaps) != 1 || verdict.Gaps[0].Reason != GapMissing {
		t.Errorf("an expected process missing: pass %t, gaps %+v", verdict.Pass, verdict.Gaps)
	}
	other := fmt.Sprintf(`{"timestamp":"%s","textPayload":"time=%s level=INFO msg=\"dispatch: request\"","resource":{"labels":{"pod_name":"dispatch-other"}}}`,
		start.Add(15*time.Second).Format(time.RFC3339Nano), start.Add(15*time.Second).Format(time.RFC3339Nano))
	verdict, err := Judge([]Log{{Source: "local", Reader: strings.NewReader(covered)}, {Source: "export", Reader: strings.NewReader(other)}}, from, to, nil)
	if err != nil || verdict.Pass || len(verdict.Gaps) != 1 || verdict.Gaps[0].Source != "dispatch-other" || verdict.Gaps[0].Reason != GapUncovered {
		t.Errorf("a source that wrote in the span with no observer: pass %t, gaps %+v, %v", verdict.Pass, verdict.Gaps, err)
	}
	gap := strings.Replace(covered, "from="+start.Add(16*time.Second).Format(time.RFC3339Nano), "from="+start.Add(17*time.Second).Format(time.RFC3339Nano), 1)
	if verdict := judge(gap); !gapsAre(verdict, GapNoRecord, GapNoProcess) {
		t.Errorf("a covered record that skips a second: pass %t, gaps %+v", verdict.Pass, verdict.Gaps)
	}
}

// A span is proven only where the processes' coverage holds the whole of it: a span before every
// process started fails, and so does one that a stretch between one process's stop and the next
// one's start splits, though each process covers its own part.
func TestJudgeFailsASpanNoProcessCoversWhole(t *testing.T) {
	t.Parallel()
	start := parsedTime(t, "2026-12-06T12:00:00Z")
	from, to := start.Add(10*time.Second), start.Add(30*time.Second)
	later := lifecycle("p1", start.Add(40*time.Second), 5, true)
	verdict, err := Judge([]Log{{Source: "local", Reader: strings.NewReader(later)}}, from, to, nil)
	if err != nil || verdict.Pass || len(verdict.Gaps) != 1 || verdict.Gaps[0].Reason != GapNoProcess ||
		!verdict.Gaps[0].From.Equal(from) || !verdict.Gaps[0].To.Equal(to) {
		t.Errorf("a span before every process started: pass %t, gaps %+v, %v; want the whole span no process covers", verdict.Pass, verdict.Gaps, err)
	}
	split := lifecycle("p1", start, 4, true) + lifecycle("p2", start.Add(20*time.Second), 7, true)
	verdict, err = Judge([]Log{{Source: "local", Reader: strings.NewReader(split)}}, from, to, nil)
	if err != nil || verdict.Pass || len(verdict.Gaps) != 1 || verdict.Gaps[0].Reason != GapNoProcess ||
		!verdict.Gaps[0].From.Equal(start.Add(16*time.Second)) || !verdict.Gaps[0].To.Equal(start.Add(20*time.Second)) {
		t.Errorf("a span split between two processes: pass %t, gaps %+v, %v; want 16 s to 20 s no process covers", verdict.Pass, verdict.Gaps, err)
	}
	verdict, err = Judge(nil, from, from, nil)
	if err != nil || verdict.Pass || len(verdict.Gaps) != 1 || verdict.Gaps[0].Reason != GapNoProcess {
		t.Errorf("an empty log for a point span: pass %t, gaps %+v, %v", verdict.Pass, verdict.Gaps, err)
	}
}

// An acknowledgement preserves the count of coverage failures even when an export omits the
// failure record. The record itself and the incomplete export must both be nonpassing.
func TestJudgeRejectsMissingCoverageFailures(t *testing.T) {
	t.Parallel()
	start := parsedTime(t, "2026-12-06T12:00:00Z")
	log := lifecycle("p1", start, 3, true)
	log = strings.Replace(log, "observations=0 failures=0", "observations=1 failures=1", 1)
	failure := fmt.Sprintf("time=%s msg=%q process=p1 reason=failed from=%s\n",
		start.Add(2*time.Second).Format(time.RFC3339Nano), CoverageMessage, start.Format(time.RFC3339Nano))
	for _, row := range []struct {
		log      string
		coverage int
		gaps     int
	}{{log + failure, 1, 0}, {log, 0, 1}} {
		verdict, err := Judge([]Log{{Source: "local", Reader: strings.NewReader(row.log)}}, start, start.Add(10*time.Second), nil)
		if err != nil || verdict.Pass || len(verdict.Coverage) != row.coverage || len(verdict.Gaps) != row.gaps {
			t.Errorf("coverage failure export: %+v, %v; want coverage=%d gaps=%d",
				verdict, err, row.coverage, row.gaps)
		}
	}
}

// Observation and log delay cannot move a transaction's earliest possible start past a span.
// xact_start is deliberately on a different clock; only the serving process's bound decides
// overlap. Both open and end records must work alone, and older records keep the age estimate.
func TestJudgeIncludesDelayedTransactionsByTheirEarliestStart(t *testing.T) {
	t.Parallel()
	start := parsedTime(t, "2026-01-01T00:00:00Z")
	covered := lifecycle("p", start, 2, false)
	from, to := start.Add(500*time.Millisecond), start.Add(1500*time.Millisecond)
	for _, row := range []struct{ record, bound string }{
		{`age_ms=5200`, `earliest_start=2026-01-01T00:00:00Z`},
		{`length_min_ms=5200 length_ms=7200 end=unknown seen=observed`, `earliest_start=2026-01-01T00:00:00Z`},
		{`age_ms=5200`, ""},
	} {
		message := OpenMessage
		if strings.HasPrefix(row.record, "length_") {
			message = EndMessage
		}
		log := covered + fmt.Sprintf("time=2026-01-01T00:00:07.200Z msg=%q process=p tx=t pid=1 vxid=1/1 xact_start=2026-01-01T00:00:02Z %s %s\n",
			message, row.record, row.bound)
		// Also inspect a broad span, so the older-record fallback's start is checked without
		// relying on a pass over an interval that the older format cannot prove.
		verdict, err := Judge([]Log{{Source: "probe", Reader: strings.NewReader(log)}}, start, start.Add(8*time.Second), nil)
		want := start
		if row.bound == "" {
			want = start.Add(2 * time.Second)
		}
		if err != nil || len(verdict.Transactions) != 1 || !verdict.Transactions[0].Opened.Equal(want) {
			t.Fatalf("record %q %q: %+v, %v; want earliest start %s", row.record, row.bound, verdict, err, want)
		}
		if row.bound == "" {
			continue
		}
		verdict, err = Judge([]Log{{Source: "probe", Reader: strings.NewReader(log)}}, from, to, nil)
		if err != nil || verdict.Pass || len(verdict.Transactions) != 1 || len(verdict.Gaps) != 0 {
			t.Errorf("delayed %s record: %+v, %v; want the long transaction, no pass or gap", message, verdict, err)
		}
	}
}

// An earlier failure record cannot excuse acknowledgements that still count incomplete
// candidates. A covered or stopped interval meeting the span fails even if its record is after
// the span. Complete acknowledgements, or incomplete ones wholly outside it, do not fail it.
func TestJudgeRejectsIncompleteAcknowledgements(t *testing.T) {
	t.Parallel()
	start := parsedTime(t, "2026-12-06T12:00:00Z")
	for _, message := range []string{CoveredMessage, StoppedMessage} {
		for _, incomplete := range []int{0, 2} {
			log := fmt.Sprintf("time=%s msg=%q process=p interval_ms=4000\n", start.Format(time.RFC3339Nano), StartedMessage) +
				fmt.Sprintf("time=%s msg=%q process=p reason=unsettled from=%s\n",
					start.Add(time.Second).Format(time.RFC3339Nano), CoverageMessage, start.Format(time.RFC3339Nano)) +
				fmt.Sprintf("time=%s msg=%q process=p from=%s failures=1 incomplete=%d\n",
					start.Add(4*time.Second).Format(time.RFC3339Nano), CoveredMessage, start.Format(time.RFC3339Nano), incomplete) +
				fmt.Sprintf("time=%s msg=%q process=p from=%s failures=0 incomplete=%d\n",
					start.Add(8*time.Second).Format(time.RFC3339Nano), message, start.Add(4*time.Second).Format(time.RFC3339Nano), incomplete)
			verdict, err := Judge([]Log{{Source: "local", Reader: strings.NewReader(log)}},
				start.Add(5*time.Second), start.Add(7*time.Second), nil)
			if err != nil || verdict.Pass != (incomplete == 0) || len(verdict.Coverage) != 0 ||
				len(verdict.Gaps) != min(incomplete, 1) {
				t.Fatalf("%s incomplete=%d: %+v, %v", message, incomplete, verdict, err)
			}
			if incomplete > 0 && verdict.Gaps[0].Reason != GapIncomplete {
				t.Errorf("gap %+v, want incomplete observation", verdict.Gaps[0])
			}
		}
	}
	log := strings.Replace(lifecycle("p", start, 3, true),
		"observations=0 failures=0", "observations=0 failures=0 incomplete=1", 1)
	verdict, err := Judge([]Log{{Source: "local", Reader: strings.NewReader(log)}},
		start.Add(5*time.Second), start.Add(7*time.Second), nil)
	if err != nil || !verdict.Pass {
		t.Errorf("settled episode before the span: %+v, %v", verdict, err)
	}
}

// A short record reads with its evidence, the backend's state_change, the transaction's
// xact_start and the bound between them, and is no failure: a span it falls in passes, with the
// record among its records and no long transaction or coverage record. One with no tx, no
// state_change, no bound, or a bound over 5000 ms does not parse.
func TestAShortRecordReadsWithItsEvidenceAndPasses(t *testing.T) {
	t.Parallel()
	start := parsedTime(t, "2026-12-06T12:00:00Z")
	short := fmt.Sprintf(`time=%s level=INFO msg=%q process=p1 tx=9@1#2/2 path="dispatch/api.run x.go:1" pid=9 backend_start=2026-12-06T11:00:00Z vxid=2/2 xact_start=2026-12-06T12:00:10Z earliest_start=2026-12-06T12:00:09.9Z application="" length_min_ms=4500 state_change=2026-12-06T12:00:14.8Z bound_ms=4800`,
		start.Add(15500*time.Millisecond).Format(time.RFC3339Nano), ShortMessage)
	var malformed []string
	for _, part := range []string{" tx=9@1#2/2", " state_change=2026-12-06T12:00:14.8Z", " bound_ms=4800"} {
		malformed = append(malformed, strings.Replace(short, part, "", 1))
	}
	malformed = append(malformed, strings.Replace(short, "bound_ms=4800", "bound_ms=5001", 1))
	text := lifecycle("p1", start, 12, true) + short + "\n" + strings.Join(malformed, "\n") + "\n"
	verdict, err := Judge([]Log{{Source: "local", Reader: strings.NewReader(text)}}, start.Add(10*time.Second), start.Add(30*time.Second), nil)
	if err != nil || !verdict.Pass || len(verdict.Transactions) != 0 || len(verdict.Coverage) != 0 {
		t.Fatalf("a span with a short record: %+v, %v; want a pass", verdict, err)
	}
	var found []Line
	for _, line := range verdict.Records {
		if line.Kind == ShortLine {
			found = append(found, line)
		}
	}
	if len(found) != 1 || found[0].Tx != "9@1#2/2" || found[0].XactStart != "2026-12-06T12:00:10Z" ||
		found[0].StateChange != "2026-12-06T12:00:14.8Z" || found[0].BoundMs != 4800 || found[0].LengthMinMs != 4500 {
		t.Errorf("short records %+v, want the one well-formed record with its evidence", found)
	}
}

// An acknowledgement counting incomplete candidates gives its gap their names; one written before
// acknowledgements named them gives the same gap with none.
func TestAnIncompleteGapNamesItsCandidates(t *testing.T) {
	t.Parallel()
	start := parsedTime(t, "2026-12-06T12:00:00Z")
	const names = "pid=23994 backend_start=2026-12-12T22:27:33.195272Z looks=144/3123,- earliest_start=2026-12-12T22:35:59.6165Z reason=unsettled"
	for _, row := range []struct{ attribute, want string }{
		{` incomplete_candidates="` + names + `"`, names},
		{"", ""},
	} {
		log := strings.Replace(lifecycle("p", start, 3, true), "observations=0 failures=0",
			"observations=0 failures=0 incomplete=1"+row.attribute, 2)
		verdict, err := Judge([]Log{{Source: "local", Reader: strings.NewReader(log)}}, start.Add(5*time.Second), start.Add(7*time.Second), nil)
		if err != nil || verdict.Pass || len(verdict.Gaps) != 1 || verdict.Gaps[0].Reason != GapIncomplete || verdict.Gaps[0].Candidates != row.want {
			t.Errorf("incomplete acknowledgement%s: %+v, %v; want one incomplete gap naming %q", row.attribute, verdict, err, row.want)
		}
	}
}

// Each gives every line of a log that carries a time, a record or not, in the log's order, with
// the time and source Read gives a record: a TextHandler line with its message and attributes, a
// jsonPayload with its message, and an entry whose payload reads as no line with its time and pod
// alone. A text line with no time is skipped.
func TestEachGivesEveryTimedLineOfALog(t *testing.T) {
	t.Parallel()
	entries := []map[string]any{
		{"timestamp": "2026-12-06T12:00:01Z", "textPayload": `time=2026-12-06T12:00:00.5Z level=INFO msg="dispatch: request" method=GET status=200` + "\n", "resource": map[string]any{"labels": map[string]any{"pod_name": "pod-a"}}},
		{"timestamp": "2026-12-06T12:00:02Z", "jsonPayload": map[string]any{"message": "dispatch: transaction observer covered", "process": "p1"}, "resource": map[string]any{"labels": map[string]any{"pod_name": "pod-b"}}},
		{"timestamp": "2026-12-06T12:00:03Z", "textPayload": "goroutine 1 [running]:", "resource": map[string]any{"labels": map[string]any{"pod_name": "pod-c"}}},
		{"textPayload": "no time at all"},
	}
	encoded, err := json.Marshal(entries)
	if err != nil {
		t.Fatal(err)
	}
	var got []Entry
	if err := Each(bytes.NewReader(encoded), "export", func(e Entry) { got = append(got, e) }); err != nil {
		t.Fatal(err)
	}
	want := []Entry{
		{Time: parsedTime(t, "2026-12-06T12:00:00.5Z"), Source: "pod-a", Message: "dispatch: request"},
		{Time: parsedTime(t, "2026-12-06T12:00:02Z"), Source: "pod-b", Message: "dispatch: transaction observer covered"},
		{Time: parsedTime(t, "2026-12-06T12:00:03Z"), Source: "pod-c"},
	}
	if len(got) != len(want) {
		t.Fatalf("Each gave %+v, want %+v", got, want)
	}
	for i := range want {
		if !got[i].Time.Equal(want[i].Time) || got[i].Source != want[i].Source || got[i].Message != want[i].Message {
			t.Errorf("line %d: %+v, want %+v", i, got[i], want[i])
		}
	}
	if got[0].Attributes["status"] != "200" || got[1].Attributes["process"] != "p1" || got[2].Attributes != nil {
		t.Errorf("the lines' attributes read %v, %v and %v", got[0].Attributes, got[1].Attributes, got[2].Attributes)
	}
	var text []Entry
	log := "time=2026-12-06T12:00:00Z level=INFO msg=\"dispatch: request\"\nnot a record\n"
	if err := Each(strings.NewReader(log), "local", func(e Entry) { text = append(text, e) }); err != nil || len(text) != 1 || text[0].Source != "local" {
		t.Errorf("a local log gives %+v (%v), want its one timed line, of the source given", text, err)
	}
	if err := Each(strings.NewReader("[{"), "bad", func(Entry) {}); err == nil {
		t.Error("a log that starts as JSON and is not valid JSON reads")
	}
}
