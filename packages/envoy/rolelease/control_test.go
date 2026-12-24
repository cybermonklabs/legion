package rolelease_test

import (
	"encoding/json/v2"
	"fmt"
	"strings"
	"testing"
	"time"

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
	operationKeys := map[rolelease.ControlOperationKind]string{
		rolelease.ControlOperationCaller:        recIDHash,
		rolelease.ControlOperationRenewal:       strings.Repeat("1", 32),
		rolelease.ControlOperationReap:          strings.Repeat("2", 32),
		rolelease.ControlOperationTakeover:      strings.Repeat("3", 32),
		rolelease.ControlOperationClearingReset: reset,
	}
	heads := map[string]rolelease.ControlHead{
		"open":                    {Open: 0},
		"closed":                  {Closed: recActivation, Open: 2},
		"reopened":                {ReopenedAt: recAt(-time.Minute), Open: controlNCtl},
		"at-n-ctl-plus-one":       {Open: controlNCtl + 1},
		"at-n-ctl-plus-five":      {Closed: recActivation, ReopenedAt: recNow, Open: controlNCtl + 5},
		"stored-under-higher-cap": {Open: 50},
		"largest":                 {Closed: recActivation, ReopenedAt: recNow, Open: rolelease.MaxCounter},
	}
	headValue, err := rolelease.EncodeControlHead(headKey, heads["at-n-ctl-plus-five"])
	if err != nil {
		t.Fatal(err)
	}
	operationValue := func(kind rolelease.ControlOperationKind) []byte {
		value, err := rolelease.EncodeControlOperation(rolelease.ControlOperationKey(3, recRole, operationKeys[kind]), rolelease.ControlOperation{ID: operationKeys[kind], Kind: kind, Executor: "conn-17"})
		if err != nil {
			t.Fatal(err)
		}
		return value
	}
	resetKey := rolelease.ControlOperationKey(3, recRole, reset)
	resetValue := operationValue(rolelease.ControlOperationClearingReset)
	callerKey := rolelease.ControlOperationKey(3, recRole, recIDHash)
	callerValue := operationValue(rolelease.ControlOperationCaller)
	type bad struct{ name, key, value string }
	badHeads := []bad{
		{"no-open", headKey, string(recSet(t, headValue, "open", recDelete))},
		{"open-negative", headKey, string(recSet(t, headValue, "open", -1))},
		{"open-2^53", headKey, string(recSet(t, headValue, "open", 9007199254740992))},
		{"open-fraction", headKey, string(recSet(t, headValue, "open", 1.5))},
		{"open-text", headKey, string(recSet(t, headValue, "open", "1"))},
		{"reopened-non-utc", headKey, string(recSet(t, headValue, "reopened_at", "2026-12-24T18:33:01.762298000+01:00"))},
		{"reopened-not-rfc3339", headKey, string(recSet(t, headValue, "reopened_at", "Thu Dec 24 17:33:01 UTC 2026"))},
		{"closed-not-activation-id", headKey, string(recSet(t, headValue, "closed", "ACTIVATION"))},
		{"unknown-member", headKey, string(recSet(t, headValue, "cap", controlNCtl))},
		{"key-with-no-role", "ctl.3", string(headValue)},
		{"key-generation-zero", "ctl.0." + recRole, string(headValue)},
		{"empty", headKey, ""},
	}
	callerID := func(name, id string) bad {
		return bad{name, callerKey, string(recSet(t, callerValue, "id", id))}
	}
	badOperations := []bad{
		{"no-executor", callerKey, string(recSet(t, callerValue, "executor", recDelete))},
		{"no-kind", callerKey, string(recSet(t, callerValue, "kind", recDelete))},
		{"no-id", callerKey, string(recSet(t, callerValue, "id", recDelete))},
		{"unknown-kind", resetKey, string(recSet(t, resetValue, "kind", "release"))},
		{"id-differs-from-key", resetKey, string(recSet(t, resetValue, "id", strings.Repeat("cd", 16)))},
		callerID("caller-id-63", recIDHash[:63]),
		callerID("caller-id-65", recIDHash+"0"),
		callerID("caller-id-uppercase", strings.ToUpper(recIDHash)),
		callerID("caller-id-non-hex", recIDHash[:63]+"g"),
		callerID("caller-id-32", reset),
		{"reset-id-31", resetKey, string(recSet(t, resetValue, "id", reset[:31]))},
		{"reset-id-33", resetKey, string(recSet(t, resetValue, "id", reset+"a"))},
		{"reset-id-uppercase", resetKey, string(recSet(t, resetValue, "id", strings.ToUpper(reset)))},
		{"reset-id-non-hex", resetKey, string(recSet(t, resetValue, "id", reset[:31]+"z"))},
		{"reset-id-64", resetKey, string(recSet(t, resetValue, "id", recIDHash))},
		{"caller-kind-under-a-random-id", resetKey, string(recSet(t, resetValue, "kind", "control"))},
		{"reset-kind-under-an-id-hash", callerKey, string(recSet(t, callerValue, "kind", "clearing_reset"))},
		{"key-id-uppercase", rolelease.ControlOperationKey(3, recRole, strings.ToUpper(reset)), string(resetValue)},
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
			for kind, id := range operationKeys {
				key := rolelease.ControlOperationKey(3, recRole, id)
				want := rolelease.ControlOperation{ID: id, Kind: kind, Executor: "conn-17"}
				if got, err := codec.decodeOperation(key, operationValue(kind)); err != nil || got != want {
					return fmt.Errorf("the %s operation decodes as %+v, %v; want %+v", kind, got, err, want)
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
		for _, name := range []string{"open", "closed", "reopened", "at-n-ctl-plus-one", "at-n-ctl-plus-five", "stored-under-higher-cap", "largest"} {
			key := headKey
			if name == "largest" {
				key = rolelease.ControlHeadKey(rolelease.MaxCounter, "ABCDEFGHIJ."+strings.Repeat("r", 64))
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
		for _, kind := range []rolelease.ControlOperationKind{rolelease.ControlOperationCaller, rolelease.ControlOperationRenewal, rolelease.ControlOperationReap, rolelease.ControlOperationTakeover, rolelease.ControlOperationClearingReset} {
			operationVectors.valid(string(kind), rolelease.ControlOperationKey(3, recRole, operationKeys[kind]), operationValue(kind), nil)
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
