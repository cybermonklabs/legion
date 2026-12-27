package native

import (
	"fmt"
	"slices"
	"strconv"
)

// CatchupBudgetRecord is one sender's stored budget: Balance messages at the time RefilledMicros, in
// microseconds since 1970 UTC.
type CatchupBudgetRecord struct {
	Balance        uint64
	RefilledMicros uint64
}

// CatchupChargeRequest is a charge of one message, whose envelope source is Source, to the budget of
// the session that the request's subject names.
type CatchupChargeRequest struct {
	RequestID string
	Source    string
}

// CatchupChargeResult is whether a charge took a message from the budget. A message that is not from
// an agent, and any message where no rate is set, takes none.
type CatchupChargeResult struct {
	Counted bool
}

// CatchupRefusal is a refusal with the fields its code carries: RetryAfterMs, which unavailable and
// transfer_pending require, and Reason on unavailable. No other code carries either. A Reason that is
// none of the CatchupReason constants comes from a service of a later release, and says no more than an
// empty one.
type CatchupRefusal struct {
	Code         CatchupRefusalCode
	RetryAfterMs *uint64
	Reason       CatchupRefusalReason
}

// CatchupChargeAnswer is the answer to the charge request that RequestID names: Result or Refusal, and
// never both.
type CatchupChargeAnswer struct {
	RequestID string
	Result    *CatchupChargeResult
	Refusal   *CatchupRefusal
}

// DecodeCatchupBudgetRecord reads a stored budget record. It refuses any other version, a field it
// does not know and more than CatchupBudgetRecordMaxBytes bytes.
func DecodeCatchupBudgetRecord(raw []byte) (CatchupBudgetRecord, error) {
	r := readRecord("sender budget record", raw, CatchupBudgetRecordMaxBytes)
	r.keys([]string{"v", "b", "t"})
	r.version(CatchupBudgetRecordVersion)
	record := CatchupBudgetRecord{Balance: r.integer("b", JSONSequenceMax), RefilledMicros: r.integer("t", JSONSequenceMax)}
	if err := r.failed(); err != nil {
		return CatchupBudgetRecord{}, err
	}
	return record, nil
}

// EncodeCatchupBudgetRecord writes a budget record and refuses what DecodeCatchupBudgetRecord refuses.
func EncodeCatchupBudgetRecord(record CatchupBudgetRecord) ([]byte, error) {
	out := strconv.AppendInt([]byte(`{"v":`), CatchupBudgetRecordVersion, 10)
	out = strconv.AppendUint(append(out, `,"b":`...), record.Balance, 10)
	out = strconv.AppendUint(append(out, `,"t":`...), record.RefilledMicros, 10)
	out = append(out, '}')
	if _, err := DecodeCatchupBudgetRecord(out); err != nil {
		return nil, err
	}
	return out, nil
}

func (r *recordReader) requestID() string {
	return r.matching("request_id", isRandomID, "32 lowercase hexadecimal characters")
}

// DecodeCatchupChargeRequest reads a charge request and ignores a field it does not know.
func DecodeCatchupChargeRequest(raw []byte) (CatchupChargeRequest, error) {
	r := readRecord("sender budget charge request", raw, 0)
	request := CatchupChargeRequest{
		RequestID: r.requestID(),
		Source:    r.matching("source", catchupSourcePattern.MatchString, "one lowercase word of at most 32 bytes"),
	}
	if err := r.failed(); err != nil {
		return CatchupChargeRequest{}, err
	}
	return request, nil
}

// EncodeCatchupChargeRequest writes a charge request and refuses what DecodeCatchupChargeRequest
// refuses.
func EncodeCatchupChargeRequest(request CatchupChargeRequest) ([]byte, error) {
	out := appendJSONString([]byte(`{"request_id":`), request.RequestID)
	out = appendJSONString(append(out, `,"source":`...), request.Source)
	out = append(out, '}')
	if _, err := DecodeCatchupChargeRequest(out); err != nil {
		return nil, err
	}
	return out, nil
}

func (r *recordReader) carries(key string, code CatchupRefusalCode, allowed, required bool) bool {
	held := r.has(key)
	switch {
	case held && !allowed:
		r.fail("%s beside the code %s", key, code)
	case !held && required:
		r.fail("missing field %s", key)
	}
	return held
}

func (r *recordReader) catchupRefusal() *CatchupRefusal {
	refusal := &CatchupRefusal{}
	if r.decode("code", &refusal.Code, "a string") && !slices.Contains(catchupRefusalCodes, refusal.Code) {
		r.fail("code %q is none of %v", refusal.Code, catchupRefusalCodes)
	}
	unavailable := refusal.Code == CatchupRefusalUnavailable
	retry := unavailable || refusal.Code == CatchupRefusalTransferPending
	if r.carries("retry_after_ms", refusal.Code, retry, retry) {
		after := r.integerWithin("retry_after_ms", 1, JSONSequenceMax)
		refusal.RetryAfterMs = &after
	}
	if r.carries("reason", refusal.Code, unavailable, false) {
		refusal.Reason = CatchupRefusalReason(r.matching("reason", catchupReasonPattern.MatchString, "one lowercase word of at most 64 bytes"))
	}
	return refusal
}

// DecodeCatchupChargeAnswer reads the answer to a charge, ignores a field it does not know and keeps a
// reason it does not know.
func DecodeCatchupChargeAnswer(raw []byte) (CatchupChargeAnswer, error) {
	r := readRecord("sender budget charge answer", raw, 0)
	answer := CatchupChargeAnswer{RequestID: r.requestID()}
	if r.has("result") == r.has("refusal") {
		r.fail("an answer carries exactly one of result and refusal")
	}
	if r.has("result") {
		answer.Result = &CatchupChargeResult{Counted: r.object("result", r.fields["result"]).boolean("counted")}
	} else {
		answer.Refusal = r.object("refusal", r.fields["refusal"]).catchupRefusal()
	}
	if err := r.failed(); err != nil {
		return CatchupChargeAnswer{}, err
	}
	return answer, nil
}

func appendCatchupRefusal(out []byte, refusal CatchupRefusal) []byte {
	out = appendJSONString(append(out, `{"code":`...), string(refusal.Code))
	if refusal.RetryAfterMs != nil {
		out = strconv.AppendUint(append(out, `,"retry_after_ms":`...), *refusal.RetryAfterMs, 10)
	}
	if refusal.Reason != "" {
		out = appendJSONString(append(out, `,"reason":`...), string(refusal.Reason))
	}
	return append(out, '}')
}

// EncodeCatchupChargeAnswer writes the answer to a charge. It refuses what DecodeCatchupChargeAnswer
// refuses, and a reason that is none of the CatchupReason constants.
func EncodeCatchupChargeAnswer(answer CatchupChargeAnswer) ([]byte, error) {
	if refusal := answer.Refusal; refusal != nil && refusal.Reason != "" && !slices.Contains(catchupRefusalReasons, refusal.Reason) {
		return nil, fmt.Errorf("native: sender budget charge answer: reason %q is none of %v", refusal.Reason, catchupRefusalReasons)
	}
	out := appendJSONString([]byte(`{"request_id":`), answer.RequestID)
	if answer.Result != nil {
		out = strconv.AppendBool(append(out, `,"result":{"counted":`...), answer.Result.Counted)
		out = append(out, '}')
	}
	if answer.Refusal != nil {
		out = appendCatchupRefusal(append(out, `,"refusal":`...), *answer.Refusal)
	}
	out = append(out, '}')
	if _, err := DecodeCatchupChargeAnswer(out); err != nil {
		return nil, err
	}
	return out, nil
}
