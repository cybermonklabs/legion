package envoyload

import (
	"encoding/json"
	"strings"
	"testing"
)

// apiHookEvent is one event of a listener's /test/events answer, as the contract capture holds it.
type apiHookEvent struct {
	Seq     int    `json:"seq"`
	Kind    string `json:"kind"`
	Barrier string `json:"barrier"`
	API     struct {
		Family  string `json:"family"`
		Origin  string `json:"origin"`
		Caller  string `json:"caller"`
		Code    string `json:"code"`
		Kind    string `json:"kind"`
		Outcome string `json:"outcome"`
	} `json:"api"`
}

// apiHookEvents is the events of a captured /test/events answer under the contract capture.
func apiHookEvents(t *testing.T, rel string) []apiHookEvent {
	t.Helper()
	var answer struct {
		Body string `json:"body"`
	}
	if err := json.Unmarshal(capturedUnzipped(t, apiContract+"/"+rel), &answer); err != nil {
		t.Fatal(err)
	}
	var body struct {
		Events []apiHookEvent `json:"events"`
	}
	if err := json.Unmarshal([]byte(answer.Body), &body); err != nil {
		t.Fatal(err)
	}
	return body.Events
}

// apiSettledOf is the settled report of the captured event of seq in events.
func apiSettledOf(t *testing.T, events []apiHookEvent, seq int) APISettledOperation {
	t.Helper()
	for _, e := range events {
		if e.Seq == seq && e.Barrier == "api-operation-settled" {
			return APISettledOperation{Caller: e.API.Caller, Kind: e.API.Kind, Outcome: e.API.Outcome, Code: e.API.Code}
		}
	}
	t.Fatalf("no api-operation-settled event %d", seq)
	return APISettledOperation{}
}

// apiNativeOf is the native result of a captured /test/jsapi call of the contract capture.
func apiNativeOf(t *testing.T, rel string) APINativeResult {
	t.Helper()
	var call struct {
		Body string `json:"body"`
	}
	if err := json.Unmarshal(capturedBytes(t, apiContract+"/"+rel), &call); err != nil {
		t.Fatal(err)
	}
	native, err := ReadAPINativeResult([]byte(call.Body))
	if err != nil {
		t.Fatal(err)
	}
	return native
}

// apiSettledRef names a settled report's object.
func apiSettledRef(name string) *ObjectRef {
	return &ObjectRef{Object: "artifacts/" + name, Bytes: 10, SHA256: jsha('c'), ObjectGeneration: "1"}
}

// apiHeldPublish is the contract capture's held publish: the fixture's one stored publish, held at
// its api-operation-settled barrier until released, its native result, its settled report, and
// the listener's count of its outcome across the two cuts around it.
func apiHeldPublish(t *testing.T) APIOperation {
	t.Helper()
	open, closing := ReadAPICut(apiCaptured(t, "api/calls/cut-after-calls", 2).read), ReadAPICut(apiCaptured(t, "api/calls/cut-after-held-publish", 3).read)
	delta := closing.OperationCount("stored_publish", "publish", "success", "none") - open.OperationCount("stored_publish", "publish", "success", "none")
	settled := apiSettledOf(t, apiHookEvents(t, "api/calls/events.json.gz"), 905)
	return APIOperationOf(APIOperationEvidence{
		Event: "contract-held-publish", Caller: "stored_publish", Kind: "publish",
		Native:  apiNativeOf(t, "api/calls/operation-settled/held-publish.json"),
		Settled: &settled, SettledReport: apiSettledRef("operation-settled/held-publish.json"), ProgramDelta: &delta,
		Coverage: APIOperationCoverage{Kind: APICoverageOneOperation},
	})
}

// Each scripted operation's native final result and its api-operation-settled report are
// compared by kind, caller, outcome and code, and the program's outcome count of that combination
// moves by exactly one, however many requests the operation made: the captured held publish; J2's
// compound lookup and create, three request events and one outcome; a raw validation, an outcome
// with no request; a native returned error; and a coded answer. An outcome counted for each
// request, a changed caller or kind, a settled report that disagrees with the native result, a
// missing settled report and a record that writes another outcome than its native result are no
// pass. A compound operation with no one-operation record keeps its J-row coverage, which needs the
// same-head native proof.
func TestAPINativeOperationResultsNeverBecomeRequestEvents(t *testing.T) {
	t.Parallel()
	held := apiHeldPublish(t)
	if v, why := held.judge(nil); v != RowPass || held.Verdict != RowPass || held.Outcome != "success" || held.Code != "none" || apiVal(held.ProgramDelta) != 1 {
		t.Fatalf("the held publish reads %s (%s) %+v, want one success of stored_publish's publish", v, why, held)
	}
	if err := comparisonSchemaError(t, "#/$defs/operation", held); err != nil {
		t.Errorf("the operation violates comparison-v1: %v", err)
	}

	var requests, outcomes int
	var compound APISettledOperation
	for line := range strings.Lines(string(capturedUnzipped(t, apiContract+"/api-proof.jsonl.gz"))) {
		var l struct {
			Case  string       `json:"case"`
			Hook  string       `json:"hook"`
			Event apiHookEvent `json:"event"`
		}
		if err := json.Unmarshal([]byte(line), &l); err != nil || l.Case != "J2" {
			continue
		}
		switch {
		case l.Hook == "api-attempt-recorded":
			requests++
		case l.Hook == "api-operation-settled" && l.Event.API.Caller == "durable":
			outcomes++
			compound = APISettledOperation{Caller: l.Event.API.Caller, Kind: l.Event.API.Kind, Outcome: l.Event.API.Outcome, Code: l.Event.API.Code}
		}
	}
	if requests < 2 || outcomes != 1 {
		t.Fatalf("J2's export holds %d request events and %d outcomes of the compound operation, want two or more and one", requests, outcomes)
	}
	one, two := int64(1), int64(2)
	ok := APINativeResult{}
	events := apiHookEvents(t, "api/calls/events.json.gz")
	validation := apiSettledOf(t, events, 812)
	denied := apiSettledOf(t, events, 818)
	coded := APISettledOperation{Caller: "durable", Kind: "api", Outcome: "coded_error", Code: "10014"}
	otherCaller := APISettledOperation{Caller: "kv", Kind: "publish", Outcome: "success", Code: "none"}
	otherKind := APISettledOperation{Caller: "stored_publish", Kind: "api", Outcome: "success", Code: "none"}
	zero := int64(0)
	for _, row := range []struct {
		name   string
		ev     APIOperationEvidence
		proof  *APIProof
		change func(*APIOperation)
		want   RowVerdict
	}{
		{"J2's compound lookup and create, one outcome for its request events", APIOperationEvidence{Event: "J2 compound", Caller: "durable", Kind: "api", Native: ok,
			Settled: &compound, SettledReport: apiSettledRef("j2.json"), ProgramDelta: &one, Coverage: APIOperationCoverage{Kind: APICoverageOneOperation}}, nil, nil, RowPass},
		{"an outcome counted for each request", APIOperationEvidence{Event: "J2 compound", Caller: "durable", Kind: "api", Native: ok,
			Settled: &compound, SettledReport: apiSettledRef("j2.json"), ProgramDelta: &two, Coverage: APIOperationCoverage{Kind: APICoverageOneOperation}}, nil, nil, RowFail},
		{"a raw validation, an outcome with no request", APIOperationEvidence{Event: "contract-raw-update-oversized", Caller: "durable", Kind: "api",
			Native: apiNativeOf(t, "api/calls/call-10-raw-update-oversized.json"), Settled: &validation, SettledReport: apiSettledRef("812.json"), ProgramDelta: &one,
			Coverage: APIOperationCoverage{Kind: APICoverageOneOperation}}, nil, nil, RowPass},
		{"a native returned error", APIOperationEvidence{Event: "contract-denied-consumer-info", Caller: "durable", Kind: "api",
			Native: apiNativeOf(t, "api/calls/call-12-denied-consumer-info.json"), Settled: &denied, SettledReport: apiSettledRef("818.json"), ProgramDelta: &one,
			Coverage: APIOperationCoverage{Kind: APICoverageOneOperation}}, nil, nil, RowPass},
		{"a coded answer", APIOperationEvidence{Event: "J1 coded", Caller: "durable", Kind: "api",
			Native: APINativeResult{ReturnedError: new("nats: consumer not found"), Code: new("10014")}, Settled: &coded, SettledReport: apiSettledRef("coded.json"),
			ProgramDelta: &one, Coverage: APIOperationCoverage{Kind: APICoverageOneOperation}}, nil, nil, RowPass},
		{"a settled report of another caller", APIOperationEvidence{Event: "contract-held-publish", Caller: "stored_publish", Kind: "publish", Native: ok,
			Settled: &otherCaller, SettledReport: apiSettledRef("held.json"), ProgramDelta: &zero, Coverage: APIOperationCoverage{Kind: APICoverageOneOperation}}, nil, nil, RowFail},
		{"a settled report of another kind", APIOperationEvidence{Event: "contract-held-publish", Caller: "stored_publish", Kind: "publish", Native: ok,
			Settled: &otherKind, SettledReport: apiSettledRef("held.json"), ProgramDelta: &zero, Coverage: APIOperationCoverage{Kind: APICoverageOneOperation}}, nil, nil, RowFail},
		{"a settled report that disagrees with the native result", APIOperationEvidence{Event: "contract-denied-consumer-info", Caller: "durable", Kind: "api", Native: ok,
			Settled: &denied, SettledReport: apiSettledRef("818.json"), ProgramDelta: &one, Coverage: APIOperationCoverage{Kind: APICoverageOneOperation}}, nil, nil, RowFail},
		{"no count of the expected combination", APIOperationEvidence{Event: "contract-held-publish", Caller: "stored_publish", Kind: "publish", Native: ok,
			Settled: &APISettledOperation{Caller: "stored_publish", Kind: "publish", Outcome: "success", Code: "none"}, SettledReport: apiSettledRef("held.json"), ProgramDelta: &zero,
			Coverage: APIOperationCoverage{Kind: APICoverageOneOperation}}, nil, nil, RowFail},
		{"no settled report", APIOperationEvidence{Event: "contract-held-publish", Caller: "stored_publish", Kind: "publish", Native: ok, ProgramDelta: &one,
			Coverage: APIOperationCoverage{Kind: APICoverageOneOperation}}, nil, nil, RowIncomplete},
		{"a record that writes another outcome than its native result", APIOperationEvidence{Event: "contract-held-publish", Caller: "stored_publish", Kind: "publish", Native: ok,
			Settled: &APISettledOperation{Caller: "stored_publish", Kind: "publish", Outcome: "success", Code: "none"}, SettledReport: apiSettledRef("held.json"), ProgramDelta: &one,
			Coverage: APIOperationCoverage{Kind: APICoverageOneOperation}}, nil, func(o *APIOperation) { o.Outcome, o.Verdict = "returned_error", RowPass }, RowFail},
		{"a compound background operation covered by its J row", APIOperationEvidence{Caller: "durable", Kind: "api", Native: ok,
			Coverage: APIOperationCoverage{Kind: APICoverageJRow, Case: "J2"}}, &APIProof{SourceCommit: testHarnessCommit, Verdict: VerdictPass, CasesPassed: 10}, nil, RowPass},
		{"a J row whose native proof is incomplete", APIOperationEvidence{Caller: "durable", Kind: "api", Native: ok,
			Coverage: APIOperationCoverage{Kind: APICoverageJRow, Case: "J2"}}, &APIProof{SourceCommit: testHarnessCommit, Verdict: VerdictIncomplete, CasesPassed: 9}, nil, RowIncomplete},
		{"a J row with no native proof", APIOperationEvidence{Caller: "durable", Kind: "api", Native: ok, Coverage: APIOperationCoverage{Kind: APICoverageJRow, Case: "J2"}}, nil, nil, RowIncomplete},
	} {
		o := APIOperationOf(row.ev)
		if row.change != nil {
			row.change(&o)
		}
		if v, why := o.judge(row.proof); v != row.want {
			t.Errorf("%s: reads %s (%s), want %s", row.name, v, why, row.want)
		}
		if err := comparisonSchemaError(t, "#/$defs/operation", o); err != nil {
			t.Errorf("%s: violates comparison-v1: %v", row.name, err)
		}
	}

	verdicts := fieldVerdicts(t, "h-v-traffic", func(rec *ComparisonRecord) {
		ev := apiTrafficEvidence(t, testHarnessCommit)
		ev.Operations = append(ev.Operations, APIOperationOf(APIOperationEvidence{Event: "J2 compound", Caller: "durable", Kind: "api", Native: ok,
			Settled: &compound, SettledReport: apiSettledRef("j2.json"), ProgramDelta: &two, Coverage: APIOperationCoverage{Kind: APICoverageOneOperation}}))
		raw, err := json.Marshal(ev)
		if err != nil {
			t.Fatal(err)
		}
		rec.API = raw
	})
	requireStatuses(t, "an outcome counted for each request", verdicts, map[string]ClauseStatus{"traffic.operation-outcomes": ClauseFail}, "J2 compound")
	verdicts = fieldVerdicts(t, "h-v-traffic", func(rec *ComparisonRecord) {})
	requireStatuses(t, "no comparison.api", verdicts, map[string]ClauseStatus{"traffic.operation-outcomes": ClauseIncomplete}, "comparison.api")
}
