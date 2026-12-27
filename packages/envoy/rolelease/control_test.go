package rolelease_test

import (
	"encoding/json/v2"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
)

type controlCodec struct {
	decodeHead      func(key string, data []byte) (rolelease.ControlHead, error)
	decodeOperation func(key string, data []byte) (rolelease.ControlOperation, error)
	copyToNext      func(key string, value []byte, to uint64) (string, []byte, bool, error)
}

const controlNCtl = 8

func TestLegacyControlKeyCodecsAreStrict(t *testing.T) {
	headKey := rolelease.ControlHeadKey(3, recRole)
	reset := strings.Repeat("ab", 16)
	renewal := strings.Repeat("1", 32)
	callerID := rolelease.ControlKeyHash("ctl-17")
	listener := rolelease.ExecutorIdentity{Kind: rolelease.CallerListener, Identity: "listener-17", Process: "proc-17"}
	session := rolelease.ExecutorIdentity{Kind: rolelease.CallerSession, Identity: "agent-1", Session: recSession, Process: "proc-17"}
	operations := []rolelease.ControlOperation{
		{ID: callerID, Kind: rolelease.ControlOperationCaller, Executor: "conn-17", StartedBy: listener},
		{ID: renewal, Kind: rolelease.ControlOperationRenewal, Executor: "conn-17", StartedBy: session},
		{ID: strings.Repeat("2", 32), Kind: rolelease.ControlOperationReap, Executor: "conn-17", StartedBy: listener},
		{ID: strings.Repeat("3", 32), Kind: rolelease.ControlOperationTakeover, Executor: "conn-17", StartedBy: listener},
		{ID: reset, Kind: rolelease.ControlOperationClearingReset, Executor: "conn-17", StartedBy: listener, Clears: callerID},
		{ID: strings.Repeat("ef", 16), Kind: rolelease.ControlOperationClearingReset, Executor: "conn-17", StartedBy: listener, Clears: renewal},
	}
	type storedOperation struct {
		name      string
		operation rolelease.ControlOperation
	}
	var stored []storedOperation
	for n, name := range []string{"control", "renewal", "reap", "takeover", "clearing_reset", "clearing_reset-of-a-renewal"} {
		unknown, ended := operations[n], operations[n]
		unknown.StartedBy, ended.Ended = rolelease.ExecutorIdentity{}, true
		stored = append(stored, storedOperation{name, operations[n]}, storedOperation{name + "-of-an-unknown-starter", unknown}, storedOperation{name + "-ended", ended})
	}
	stored = append(stored, storedOperation{"largest", rolelease.ControlOperation{
		ID: strings.Repeat("cd", 16), Kind: rolelease.ControlOperationClearingReset, Executor: strings.Repeat(`"`, native.PresenceClientInstanceIDMaxBytes), Ended: true, Clears: callerID,
		StartedBy: rolelease.ExecutorIdentity{Kind: rolelease.CallerDispatch, Identity: strings.Repeat("i", native.RoleChainIdentityMaxBytes), Session: strings.Repeat("s", native.NativeSessionIDMaxBytes), Process: strings.Repeat(`"`, native.PresenceClientInstanceIDMaxBytes)},
	}})
	heads := map[string]rolelease.ControlHead{
		"open":                    {Open: 0},
		"closed":                  {Closed: recActivation, Open: 2},
		"reopened":                {ReopenedAt: recAt(-time.Minute), Open: controlNCtl},
		"at-n-ctl-plus-one":       {Open: controlNCtl + 1},
		"at-n-ctl-plus-five":      {Closed: recActivation, ReopenedAt: recNow, Open: controlNCtl + 5},
		"stored-under-higher-cap": {Open: 50},
		"clearing":                {Open: controlNCtl, Clearing: reset},
		"largest":                 {Closed: recActivation, ReopenedAt: recNow, Open: rolelease.MaxCounter, Clearing: reset},
	}
	headValue, err := rolelease.EncodeControlHead(headKey, heads["at-n-ctl-plus-five"])
	if err != nil {
		t.Fatal(err)
	}
	operationValue := func(operation rolelease.ControlOperation) []byte {
		value, err := rolelease.EncodeControlOperation(rolelease.ControlOperationKey(3, recRole, operation.ID), operation)
		if err != nil {
			t.Fatal(err)
		}
		return value
	}
	resetKey := rolelease.ControlOperationKey(3, recRole, reset)
	resetValue := operationValue(operations[4])
	callerKey := rolelease.ControlOperationKey(3, recRole, callerID)
	callerValue := operationValue(operations[0])
	renewalKey := rolelease.ControlOperationKey(3, recRole, renewal)
	renewalValue := operationValue(operations[1])
	type bad struct{ name, key, value string }
	clearing := func(name, id string) bad {
		return bad{name, headKey, string(recSet(t, headValue, "clearing", id))}
	}
	badHeads := []bad{
		{"no-open", headKey, string(recSet(t, headValue, "open", recDelete))},
		{"open-negative", headKey, string(recSet(t, headValue, "open", -1))},
		{"open-2^53", headKey, string(recSet(t, headValue, "open", 9007199254740992))},
		{"open-fraction", headKey, string(recSet(t, headValue, "open", 1.5))},
		{"open-text", headKey, string(recSet(t, headValue, "open", "1"))},
		{"reopened-non-utc", headKey, string(recSet(t, headValue, "reopened_at", "2026-12-24T18:33:01.762298000+01:00"))},
		{"reopened-not-rfc3339", headKey, string(recSet(t, headValue, "reopened_at", "Thu Dec 24 17:33:01 UTC 2026"))},
		{"reopened-comma-fraction", headKey, string(recSet(t, headValue, "reopened_at", "2026-12-24T17:33:01,762298000Z"))},
		{"reopened-one-digit-hour", headKey, string(recSet(t, headValue, "reopened_at", "2026-12-24T7:33:01.762298000Z"))},
		{"closed-not-activation-id", headKey, string(recSet(t, headValue, "closed", "ACTIVATION"))},
		clearing("clearing-31", reset[:31]),
		clearing("clearing-33", reset+"a"),
		clearing("clearing-uppercase", strings.ToUpper(reset)),
		clearing("clearing-non-hex", reset[:31]+"z"),
		{"unknown-member", headKey, string(recSet(t, headValue, "cap", controlNCtl))},
		{"key-with-no-role", "ctl.3", string(headValue)},
		{"key-generation-zero", "ctl.0." + recRole, string(headValue)},
		{"empty", headKey, ""},
	}
	withCallerID := func(name, id string) bad {
		return bad{name, callerKey, string(recSet(t, callerValue, "id", id))}
	}
	clears := func(name, id string) bad {
		return bad{name, resetKey, string(recSet(t, resetValue, "clears", id))}
	}
	badOperations := []bad{
		{"no-executor", callerKey, string(recSet(t, callerValue, "executor", recDelete))},
		{"no-kind", callerKey, string(recSet(t, callerValue, "kind", recDelete))},
		{"no-id", callerKey, string(recSet(t, callerValue, "id", recDelete))},
		{"unknown-kind", resetKey, string(recSet(t, resetValue, "kind", "release"))},
		{"id-differs-from-key", resetKey, string(recSet(t, resetValue, "id", strings.Repeat("cd", 16)))},
		withCallerID("caller-id-63", callerID[:63]),
		withCallerID("caller-id-65", callerID+"0"),
		withCallerID("caller-id-uppercase", strings.ToUpper(callerID)),
		withCallerID("caller-id-non-hex", callerID[:63]+"g"),
		withCallerID("caller-id-32", reset),
		{"reset-id-31", resetKey, string(recSet(t, resetValue, "id", reset[:31]))},
		{"reset-id-33", resetKey, string(recSet(t, resetValue, "id", reset+"a"))},
		{"reset-id-uppercase", resetKey, string(recSet(t, resetValue, "id", strings.ToUpper(reset)))},
		{"reset-id-non-hex", resetKey, string(recSet(t, resetValue, "id", reset[:31]+"z"))},
		{"reset-id-64", resetKey, string(recSet(t, resetValue, "id", callerID))},
		{"caller-kind-under-a-random-id", resetKey, string(recSet(t, recSet(t, resetValue, "kind", "control"), "clears", recDelete))},
		{"reset-kind-under-an-id-hash", callerKey, string(recSet(t, recSet(t, callerValue, "kind", "clearing_reset"), "clears", renewal))},
		{"key-id-uppercase", rolelease.ControlOperationKey(3, recRole, strings.ToUpper(reset)), string(resetValue)},
		{"reset-without-clears", resetKey, string(recSet(t, resetValue, "clears", recDelete))},
		{"clears-on-a-renewal", renewalKey, string(recSet(t, renewalValue, "clears", callerID))},
		{"clears-on-a-control", callerKey, string(recSet(t, callerValue, "clears", renewal))},
		clears("clears-31", renewal[:31]),
		clears("clears-33", renewal+"1"),
		clears("clears-63", callerID[:63]),
		clears("clears-65", callerID+"0"),
		clears("clears-uppercase", strings.ToUpper(callerID)),
		clears("clears-non-hex", callerID[:63]+"g"),
		{"starter-without-kind", callerKey, string(recSet(t, callerValue, "started_by.kind", recDelete))},
		{"starter-without-identity", callerKey, string(recSet(t, callerValue, "started_by.identity", recDelete))},
		{"starter-without-process", callerKey, string(recSet(t, callerValue, "started_by.process", recDelete))},
		{"starter-with-no-member", callerKey, string(recSet(t, callerValue, "started_by", map[string]any{}))},
		{"starter-null", callerKey, string(recSet(t, callerValue, "started_by", nil))},
		{"starter-text", callerKey, string(recSet(t, callerValue, "started_by", "listener-17"))},
		{"starter-of-no-caller-kind", callerKey, string(recSet(t, callerValue, "started_by.kind", "robot"))},
		{"starter-with-an-empty-identity", callerKey, string(recSet(t, callerValue, "started_by.identity", ""))},
		{"starter-with-an-empty-process", callerKey, string(recSet(t, callerValue, "started_by.process", ""))},
		{"starter-with-a-process-over-its-bound", callerKey, string(recSet(t, callerValue, "started_by.process", strings.Repeat("p", native.PresenceClientInstanceIDMaxBytes+1)))},
		{"listener-starter-with-a-session", callerKey, string(recSet(t, callerValue, "started_by.session", recSession))},
		{"session-starter-without-its-session", renewalKey, string(recSet(t, renewalValue, "started_by.session", recDelete))},
		{"session-starter-with-no-session-id", renewalKey, string(recSet(t, renewalValue, "started_by.session", "ses.17 with a dot"))},
		{"starter-with-an-unknown-member", callerKey, string(recSet(t, callerValue, "started_by.connection", "conn-17"))},
		{"ended-false", callerKey, string(recSet(t, callerValue, "ended", false))},
		{"ended-text", callerKey, string(recSet(t, callerValue, "ended", "true"))},
		{"ended-of-an-unknown-starter", callerKey, string(recSet(t, recSet(t, callerValue, "ended", true), "started_by", recDelete))},
		{"unknown-member", callerKey, string(recSet(t, callerValue, "ended_at", "2026-12-24T17:33:01.762298000Z"))},
		{"empty", resetKey, ""},
	}
	real := controlCodec{decodeHead: rolelease.DecodeControlHead, decodeOperation: rolelease.DecodeControlOperation, copyToNext: rolelease.CopyRecordToGeneration}

	rows := []recRow[controlCodec]{
		{"head-round-trip", func(codec controlCodec) error {
			for name, head := range heads {
				data, err := rolelease.EncodeControlHead(headKey, head)
				if err != nil {
					return fmt.Errorf("encode the %s head: %w", name, err)
				}
				if got, err := codec.decodeHead(headKey, data); err != nil || got != head {
					return fmt.Errorf("the %s head decodes as %+v, %v; want %+v", name, got, err, head)
				}
			}
			return nil
		}},
		{"operation-round-trip", func(codec controlCodec) error {
			for _, want := range stored {
				key := rolelease.ControlOperationKey(3, recRole, want.operation.ID)
				if got, err := codec.decodeOperation(key, operationValue(want.operation)); err != nil || got != want.operation {
					return fmt.Errorf("the %s operation decodes as %+v, %v; want %+v", want.name, got, err, want.operation)
				}
			}
			return nil
		}},
		{"malformed", func(codec controlCodec) error {
			for _, head := range badHeads {
				if _, err := codec.decodeHead(head.key, []byte(head.value)); recDecodeError(err, rolelease.KindControlHead) != nil {
					return fmt.Errorf("head %s: %v", head.name, recDecodeError(err, rolelease.KindControlHead))
				}
			}
			for _, operation := range badOperations {
				if _, err := codec.decodeOperation(operation.key, []byte(operation.value)); recDecodeError(err, rolelease.KindControlOperation) != nil {
					return fmt.Errorf("operation %s: %v", operation.name, recDecodeError(err, rolelease.KindControlOperation))
				}
			}
			return nil
		}},
		{"generation-copy", func(codec controlCodec) error {
			for key, value := range map[string][]byte{headKey: headValue, resetKey: resetValue, callerKey: callerValue} {
				copied, _, carried, err := codec.copyToNext(key, value, 4)
				if err != nil || carried {
					return fmt.Errorf("the generation copy carries %s as %q (%t, %v), want no ctl key in generation 4", key, copied, carried, err)
				}
			}
			return nil
		}},
	}
	faults := []recFault[controlCodec]{
		{"cap-open-by-n-ctl", "head-round-trip", controlCodec{
			decodeOperation: real.decodeOperation, copyToNext: real.copyToNext,
			decodeHead: func(key string, data []byte) (rolelease.ControlHead, error) {
				head, err := rolelease.DecodeControlHead(key, data)
				if err == nil && head.Open > controlNCtl+1 {
					return rolelease.ControlHead{}, fmt.Errorf("open %d is above N_ctl+1", head.Open)
				}
				return head, err
			},
		}},
		{"operation-id-differs-from-key", "malformed", controlCodec{
			decodeHead: real.decodeHead, copyToNext: real.copyToNext,
			decodeOperation: func(key string, data []byte) (rolelease.ControlOperation, error) {
				var claimed struct {
					ID string `json:"id"`
				}
				if json.Unmarshal(data, &claimed) == nil && claimed.ID != "" {
					key = key[:strings.LastIndex(key, ".")+1] + claimed.ID
				}
				return rolelease.DecodeControlOperation(key, data)
			},
		}},
		{"accept-a-malformed-clearing", "malformed", controlCodec{
			decodeOperation: real.decodeOperation, copyToNext: real.copyToNext,
			decodeHead: func(key string, data []byte) (rolelease.ControlHead, error) {
				return rolelease.DecodeControlHead(key, controlRewrite(data, func(member map[string]any) { delete(member, "clearing") }))
			},
		}},
		{"accept-a-malformed-clears", "malformed", controlCodec{
			decodeHead: real.decodeHead, copyToNext: real.copyToNext,
			decodeOperation: func(key string, data []byte) (rolelease.ControlOperation, error) {
				return rolelease.DecodeControlOperation(key, controlRewrite(data, func(member map[string]any) {
					if _, ok := member["clears"]; ok {
						member["clears"] = renewal
					}
				}))
			},
		}},
		{"accept-a-reset-key-without-clears", "malformed", controlCodec{
			decodeHead: real.decodeHead, copyToNext: real.copyToNext,
			decodeOperation: func(key string, data []byte) (rolelease.ControlOperation, error) {
				return rolelease.DecodeControlOperation(key, controlRewrite(data, func(member map[string]any) {
					if _, ok := member["clears"]; !ok && member["kind"] == string(rolelease.ControlOperationClearingReset) {
						member["clears"] = renewal
					}
				}))
			},
		}},
		{"accept-clears-on-another-kind", "malformed", controlCodec{
			decodeHead: real.decodeHead, copyToNext: real.copyToNext,
			decodeOperation: func(key string, data []byte) (rolelease.ControlOperation, error) {
				return rolelease.DecodeControlOperation(key, controlRewrite(data, func(member map[string]any) {
					if member["kind"] != string(rolelease.ControlOperationClearingReset) {
						delete(member, "clears")
					}
				}))
			},
		}},
		{"drop-the-starter", "operation-round-trip", controlCodec{
			decodeHead: real.decodeHead, copyToNext: real.copyToNext,
			decodeOperation: func(key string, data []byte) (rolelease.ControlOperation, error) {
				operation, err := rolelease.DecodeControlOperation(key, data)
				operation.StartedBy = rolelease.ExecutorIdentity{}
				return operation, err
			},
		}},
		{"drop-the-end", "operation-round-trip", controlCodec{
			decodeHead: real.decodeHead, copyToNext: real.copyToNext,
			decodeOperation: func(key string, data []byte) (rolelease.ControlOperation, error) {
				operation, err := rolelease.DecodeControlOperation(key, data)
				operation.Ended = false
				return operation, err
			},
		}},
		{"refuse-a-value-of-an-unknown-starter", "operation-round-trip", controlCodec{
			decodeHead: real.decodeHead, copyToNext: real.copyToNext,
			decodeOperation: func(key string, data []byte) (rolelease.ControlOperation, error) {
				operation, err := rolelease.DecodeControlOperation(key, data)
				if err == nil && operation.StartedBy == (rolelease.ExecutorIdentity{}) {
					return rolelease.ControlOperation{}, fmt.Errorf("%s names no starter", key)
				}
				return operation, err
			},
		}},
		{"take-a-partial-starter-as-unknown", "malformed", controlCodec{
			decodeHead: real.decodeHead, copyToNext: real.copyToNext,
			decodeOperation: func(key string, data []byte) (rolelease.ControlOperation, error) {
				return rolelease.DecodeControlOperation(key, controlRewrite(data, func(member map[string]any) {
					if starter, ok := member["started_by"].(map[string]any); ok && (starter["kind"] == nil || starter["identity"] == nil || starter["process"] == nil) {
						delete(member, "started_by")
					}
				}))
			},
		}},
		{"take-a-false-end-as-absent", "malformed", controlCodec{
			decodeHead: real.decodeHead, copyToNext: real.copyToNext,
			decodeOperation: func(key string, data []byte) (rolelease.ControlOperation, error) {
				return rolelease.DecodeControlOperation(key, controlRewrite(data, func(member map[string]any) {
					if member["ended"] == false {
						delete(member, "ended")
					}
				}))
			},
		}},
		{"take-an-end-of-an-unknown-starter", "malformed", controlCodec{
			decodeHead: real.decodeHead, copyToNext: real.copyToNext,
			decodeOperation: func(key string, data []byte) (rolelease.ControlOperation, error) {
				return rolelease.DecodeControlOperation(key, controlRewrite(data, func(member map[string]any) {
					if member["started_by"] == nil {
						delete(member, "ended")
					}
				}))
			},
		}},
		{"accept-a-liberal-time", "malformed", controlCodec{
			decodeOperation: real.decodeOperation, copyToNext: real.copyToNext,
			decodeHead: func(key string, data []byte) (rolelease.ControlHead, error) {
				return rolelease.DecodeControlHead(key, controlRewrite(data, func(member map[string]any) {
					const layout = "2006-01-02T15:04:05.000000000Z"
					text, _ := member["reopened_at"].(string)
					if at, err := time.Parse(layout, text); err == nil {
						member["reopened_at"] = at.Format(layout)
					}
				}))
			},
		}},
		{"carry-ctl-into-new-generation", "generation-copy", controlCodec{
			decodeHead: real.decodeHead, decodeOperation: real.decodeOperation,
			copyToNext: func(key string, value []byte, to uint64) (string, []byte, bool, error) {
				return strings.Replace(key, "ctl.3.", fmt.Sprintf("ctl.%d.", to), 1), value, true, nil
			},
		}},
	}
	recRunRows(t, real, rows, faults)

	recBubble(t, "vectors", func(t *testing.T) {
		headVectors := recVectors{Kind: rolelease.KindControlHead}
		for _, name := range []string{"open", "closed", "reopened", "at-n-ctl-plus-one", "at-n-ctl-plus-five", "stored-under-higher-cap", "clearing", "largest"} {
			key := headKey
			if name == "largest" {
				key = rolelease.ControlHeadKey(rolelease.MaxGeneration, "ABCDEFGHIJ."+strings.Repeat("r", 64))
			}
			data, err := rolelease.EncodeControlHead(key, heads[name])
			headVectors.valid(name, key, data, err)
		}
		for _, head := range badHeads {
			headVectors.malformed(head.name, head.key, head.value)
		}
		recCheckVectors(t, headVectors, func(key string, value []byte) ([]byte, error) {
			head, err := rolelease.DecodeControlHead(key, value)
			if err != nil {
				return nil, err
			}
			return rolelease.EncodeControlHead(key, head)
		})
		operationVectors := recVectors{Kind: rolelease.KindControlOperation}
		for _, vector := range stored {
			operationVectors.valid(vector.name, rolelease.ControlOperationKey(3, recRole, vector.operation.ID), operationValue(vector.operation), nil)
		}
		for _, operation := range badOperations {
			operationVectors.malformed(operation.name, operation.key, operation.value)
		}
		recCheckVectors(t, operationVectors, func(key string, value []byte) ([]byte, error) {
			operation, err := rolelease.DecodeControlOperation(key, value)
			if err != nil {
				return nil, err
			}
			return rolelease.EncodeControlOperation(key, operation)
		})
	})
}

func controlRewrite(data []byte, change func(map[string]any)) []byte {
	var member map[string]any
	if json.Unmarshal(data, &member) != nil {
		return data
	}
	change(member)
	out, err := json.Marshal(member, json.Deterministic(true))
	if err != nil {
		return data
	}
	return out
}
