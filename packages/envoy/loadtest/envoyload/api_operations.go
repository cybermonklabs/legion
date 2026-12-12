package envoyload

// api_operations.go is H10A's table of operation outcomes (COUNTERS.md, "Operation outcomes"):
// each inventoried repository operation records its final native success, coded_error or
// returned_error once, with its own caller and kind, never added to or subtracted from a request.
// Where a scripted event maps to one operation, its native final result and its
// api-operation-settled report are compared by kind, caller, outcome and code, and the program's
// count of that combination moves by exactly one; a compound or background operation with no such
// record keeps its J-row coverage, which needs the same-head native proof. It registers the rule of
// the class native-operation-event and the reader of traffic.operation-outcomes.

import (
	"encoding/json"
	"fmt"
)

// The coverage kinds of an operation: a one-operation record of a scripted event, or a J row of the
// native proof.
const (
	APICoverageOneOperation = "one_operation"
	APICoverageJRow         = "j_row"
)

// The outcomes of an operation (envoy_jetstream_operation_outcomes_total's outcome).
const (
	apiOutcomeSuccess       = "success"
	apiOutcomeCodedError    = "coded_error"
	apiOutcomeReturnedError = "returned_error"
)

// APINativeResult is an operation's native final result as its caller saw it: the error it
// returned, nil for none, and the JetStream error code that error carries, nil for none.
type APINativeResult struct {
	ReturnedError *string `json:"returned_error"`
	Code          *string `json:"code"`
}

// outcome is the outcome and code the result gives: a coded error with its code, a returned error
// with code none, or a success with code none.
func (r APINativeResult) outcome() (string, string) {
	switch {
	case r.Code != nil:
		return apiOutcomeCodedError, *r.Code
	case r.ReturnedError != nil:
		return apiOutcomeReturnedError, "none"
	}
	return apiOutcomeSuccess, "none"
}

// ReadAPINativeResult reads a native result from the answer of the observation build's /test/jsapi
// call: its error, empty for none, and its code where the call names one.
func ReadAPINativeResult(body []byte) (APINativeResult, error) {
	var answer struct {
		Error *string `json:"error"`
		Code  *string `json:"code"`
	}
	if err := json.Unmarshal(body, &answer); err != nil {
		return APINativeResult{}, fmt.Errorf("the native result does not read: %w", err)
	}
	if answer.Error == nil {
		return APINativeResult{}, fmt.Errorf("the native result names no error field: %s", body)
	}
	r := APINativeResult{Code: answer.Code}
	if *answer.Error != "" {
		r.ReturnedError = answer.Error
	}
	return r, nil
}

// APISettledOperation is an api-operation-settled report: the caller, kind, outcome and code the
// program counted the operation under.
type APISettledOperation struct {
	Caller  string `json:"caller"`
	Kind    string `json:"kind"`
	Outcome string `json:"outcome"`
	Code    string `json:"code"`
}

// APIOperationCoverage is how an operation is covered: by its one-operation record, or by the J row
// of the native proof that holds it.
type APIOperationCoverage struct {
	Kind string `json:"kind"`
	Case string `json:"case,omitempty"`
}

// APIOperationEvidence is what the comparison writer holds of one operation: the scripted event,
// the caller and kind the script gives it, its native final result, its settled report and that
// report's object, the program's count of its combination across the event's window, and its
// coverage.
type APIOperationEvidence struct {
	Event         string               `json:"event"`
	Caller        string               `json:"caller"`
	Kind          string               `json:"kind"`
	Native        APINativeResult      `json:"native"`
	Settled       *APISettledOperation  `json:"settled"`
	SettledReport *ObjectRef            `json:"settled_report"`
	ProgramDelta  *int64                `json:"program_delta"`
	Coverage      APIOperationCoverage  `json:"coverage"`
}

// APIOperation is one operation outcome (comparison-v1's $defs.operation): the caller and kind the
// script gives it, the outcome and code its native result gives, the native result, the settled
// report's object, the program's count of that combination across the event, its coverage and its
// verdict.
type APIOperation struct {
	Event         *string              `json:"event"`
	Caller        string               `json:"caller"`
	Kind          string               `json:"kind"`
	Outcome       string               `json:"outcome"`
	Code          string               `json:"code"`
	NativeResult  APINativeResult      `json:"native_result"`
	SettledReport *ObjectRef           `json:"settled_report"`
	ProgramDelta  *int64               `json:"program_delta"`
	Coverage      APIOperationCoverage `json:"coverage"`
	Verdict       RowVerdict           `json:"verdict"`
}

// APIOperationOf is the operation ev holds, its outcome and code from its native result, and its
// verdict: a fail where its settled report names another caller, kind, outcome or code than the
// script and the native result give, else its judgement with no native proof.
func APIOperationOf(ev APIOperationEvidence) APIOperation {
	o := APIOperation{Caller: ev.Caller, Kind: ev.Kind, NativeResult: ev.Native, SettledReport: ev.SettledReport, ProgramDelta: ev.ProgramDelta, Coverage: ev.Coverage}
	if ev.Event != "" {
		o.Event = new(ev.Event)
	}
	o.Outcome, o.Code = ev.Native.outcome()
	o.Verdict, _ = o.derive(nil)
	if s := ev.Settled; s != nil && *s != (APISettledOperation{Caller: o.Caller, Kind: o.Kind, Outcome: o.Outcome, Code: o.Code}) {
		o.Verdict = RowFail
	}
	return o
}

// name names the operation in a verdict's detail.
func (o APIOperation) name() string {
	if o.Event != nil {
		return fmt.Sprintf("the operation %s (%s %s)", *o.Event, o.Caller, o.Kind)
	}
	return fmt.Sprintf("the %s operation of %s", o.Kind, o.Caller)
}

// derive is the operation's verdict from its fields: a fail where its outcome or code is not its
// native result's; for a one-operation record, incomplete with no settled report or no count, and a
// fail unless the program counted its combination exactly once, as many requests as it made; for a
// J row, the native proof's verdict.
func (o APIOperation) derive(proof *APIProof) (RowVerdict, string) {
	outcome, code := o.NativeResult.outcome()
	if outcome != o.Outcome || code != o.Code {
		return RowFail, fmt.Sprintf("%s records %s %s, and its native result gives %s %s", o.name(), o.Outcome, o.Code, outcome, code)
	}
	switch o.Coverage.Kind {
	case APICoverageOneOperation:
		switch {
		case o.SettledReport == nil:
			return RowIncomplete, o.name() + " has no api-operation-settled report"
		case o.ProgramDelta == nil:
			return RowIncomplete, o.name() + ": the program's count of its outcome has no value"
		case *o.ProgramDelta != 1:
			return RowFail, fmt.Sprintf("%s: the program counted %s %s of %s's %s %d times, not once", o.name(), o.Outcome, o.Code, o.Caller, o.Kind, *o.ProgramDelta)
		}
		return RowPass, fmt.Sprintf("%s: its native %s, its settled report and one count agree", o.name(), o.Outcome)
	case APICoverageJRow:
		v, why := proof.verdict()
		return v, fmt.Sprintf("%s, covered by %s: %s", o.name(), o.Coverage.Case, why)
	}
	return RowIncomplete, fmt.Sprintf("%s has no coverage", o.name())
}

// judge is the operation judged again: a fail the record wrote is kept, as is a pass its fields
// give, and a pass the record wrote on evidence its fields make incomplete fails.
func (o APIOperation) judge(proof *APIProof) (RowVerdict, string) {
	v, why := o.derive(proof)
	switch {
	case o.Verdict == RowFail && v != RowFail:
		return RowFail, o.name() + ": its settled report disagrees with its native result or its script"
	case v == RowIncomplete && o.Verdict == RowPass:
		return RowFail, why + ", and the record reports it a pass"
	}
	return v, why
}

// operationParts are each operation of ops judged with proof.
func operationParts(ops []APIOperation, proof *APIProof) []apiJudged {
	var out []apiJudged
	for _, o := range ops {
		v, why := o.judge(proof)
		out = append(out, apiJudged{v, why})
	}
	return out
}

func init() {
	RegisterEvidenceClassRule(ClassNativeOperationEvent, apiRowRule("api_operations.go", func(row APIRowEvidence) (RowVerdict, string) {
		return apiWorst("api_operations.go reads the row's operations, and it holds none", operationParts(row.Operations, row.Proof))
	}))
	RegisterCountersClauseReader("traffic.operation-outcomes", apiEvidenceReader("api_operations.go", func(ev *APIEvidence) []apiJudged {
		if len(ev.Operations) == 0 {
			return []apiJudged{{RowIncomplete, "comparison.api holds no operation outcome"}}
		}
		return operationParts(ev.Operations, &ev.Proof)
	}))
}
