package native

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
)

// The canonical answer the role service gives a role receipt is one JSON object, fields in this
// order: protocol, outcome, receipt_seq (the sequence of the receipt it answers, so a late answer
// is matched to its receipt), then one field of the outcome:
//   - success with position, the project's current position after the receipt. A new commit and a
//     receipt at the lease's current holder and epoch pair for a message at or below the position
//     answer the same shape, so the position is at or above receipt_seq and is never an echo of it;
//   - retry with retry_after_ms, the Retry-After interval after which the same receipt is sent
//     again;
//   - refused with reason ReceiptRefusalOtherHolder or ReceiptRefusalOtherPair, for a receipt at
//     another holder or epoch pair, whatever its sequence.
//
// The TypeScript twin is packages/contracts/src/envoy-native-receipts.ts, and both run
// fixtures/envoy-native/receipts.json.

// RoleReceiptAnswer is a decoded role receipt answer. Position is set for a success, RetryAfterMs
// for a retry and Reason for a refusal.
type RoleReceiptAnswer struct {
	// Outcome is ReceiptOutcomeSuccess, ReceiptOutcomeRetry or ReceiptOutcomeRefused.
	Outcome      string
	ReceiptSeq   uint64
	Position     uint64
	RetryAfterMs uint64
	Reason       string
}

// receiptOutcomeFields is the field each outcome adds, which no other outcome may carry.
var receiptOutcomeFields = map[string]string{
	ReceiptOutcomeSuccess: "position",
	ReceiptOutcomeRetry:   "retry_after_ms",
	ReceiptOutcomeRefused: "reason",
}

// EncodeRoleReceiptAnswer is the JSON text of a, which DecodeRoleReceiptAnswer takes back.
func EncodeRoleReceiptAnswer(a RoleReceiptAnswer) ([]byte, error) {
	if a.ReceiptSeq > JSONSequenceMax {
		return nil, fmt.Errorf("native: receipt_seq %d is above %d", a.ReceiptSeq, uint64(JSONSequenceMax))
	}
	out := strconv.AppendInt([]byte(`{"protocol":`), RoleReceiptProtocol, 10)
	out = appendJSONString(append(out, `,"outcome":`...), a.Outcome)
	out = strconv.AppendUint(append(out, `,"receipt_seq":`...), a.ReceiptSeq, 10)
	switch a.Outcome {
	case ReceiptOutcomeSuccess:
		if a.Position < a.ReceiptSeq || a.Position > JSONSequenceMax {
			return nil, fmt.Errorf("native: a success's position %d is not from receipt_seq %d to %d", a.Position, a.ReceiptSeq, uint64(JSONSequenceMax))
		}
		out = strconv.AppendUint(append(out, `,"position":`...), a.Position, 10)
	case ReceiptOutcomeRetry:
		if a.RetryAfterMs < 1 || a.RetryAfterMs > JSONSequenceMax {
			return nil, fmt.Errorf("native: a retry interval of %d ms is not from 1 to %d", a.RetryAfterMs, uint64(JSONSequenceMax))
		}
		out = strconv.AppendUint(append(out, `,"retry_after_ms":`...), a.RetryAfterMs, 10)
	case ReceiptOutcomeRefused:
		if !slices.Contains(receiptRefusals, a.Reason) {
			return nil, fmt.Errorf("native: unknown refusal %q", a.Reason)
		}
		out = appendJSONString(append(out, `,"reason":`...), a.Reason)
	default:
		return nil, fmt.Errorf("native: unknown receipt outcome %q", a.Outcome)
	}
	return append(out, '}'), nil
}

// errReceiptAnswer refuses an answer the library must not act on.
var errReceiptAnswer = errors.New("native: not a role receipt answer")

// DecodeRoleReceiptAnswer reads a role receipt answer, refusing one the library must not act on:
// text checkJSONText refuses, not a JSON object, another protocol, an unknown outcome, a missing
// or malformed field, a field of another outcome, a success whose position is below its receipt,
// a retry interval of 0, or a refusal of another reason. A number is a whole number from 0 to
// JSONSequenceMax (wholeNumber).
func DecodeRoleReceiptAnswer(data []byte) (RoleReceiptAnswer, error) {
	if err := checkJSONText(data); err != nil {
		return RoleReceiptAnswer{}, fmt.Errorf("%w: %w", errReceiptAnswer, err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil || fields == nil {
		return RoleReceiptAnswer{}, errReceiptAnswer
	}
	if protocol, ok := wholeNumber(fields["protocol"], JSONSequenceMax); !ok || protocol != RoleReceiptProtocol {
		return RoleReceiptAnswer{}, fmt.Errorf("%w: protocol %s", errReceiptAnswer, fields["protocol"])
	}
	var outcome string
	if json.Unmarshal(fields["outcome"], &outcome) != nil || receiptOutcomeFields[outcome] == "" {
		return RoleReceiptAnswer{}, fmt.Errorf("%w: outcome %s", errReceiptAnswer, fields["outcome"])
	}
	for other, field := range receiptOutcomeFields {
		if _, ok := fields[field]; ok && other != outcome {
			return RoleReceiptAnswer{}, fmt.Errorf("%w: %s on a %s answer", errReceiptAnswer, field, outcome)
		}
	}
	receiptSeq, ok := wholeNumber(fields["receipt_seq"], JSONSequenceMax)
	if !ok {
		return RoleReceiptAnswer{}, fmt.Errorf("%w: receipt_seq %s", errReceiptAnswer, fields["receipt_seq"])
	}
	answer := RoleReceiptAnswer{Outcome: outcome, ReceiptSeq: receiptSeq}
	switch outcome {
	case ReceiptOutcomeSuccess:
		position, ok := wholeNumber(fields["position"], JSONSequenceMax)
		if !ok || position < receiptSeq {
			return RoleReceiptAnswer{}, fmt.Errorf("%w: position %s", errReceiptAnswer, fields["position"])
		}
		answer.Position = position
	case ReceiptOutcomeRetry:
		interval, ok := wholeNumber(fields["retry_after_ms"], JSONSequenceMax)
		if !ok || interval < 1 {
			return RoleReceiptAnswer{}, fmt.Errorf("%w: retry_after_ms %s", errReceiptAnswer, fields["retry_after_ms"])
		}
		answer.RetryAfterMs = interval
	case ReceiptOutcomeRefused:
		var reason string
		if json.Unmarshal(fields["reason"], &reason) != nil || !slices.Contains(receiptRefusals, reason) {
			return RoleReceiptAnswer{}, fmt.Errorf("%w: reason %s", errReceiptAnswer, fields["reason"])
		}
		answer.Reason = reason
	}
	return answer, nil
}
