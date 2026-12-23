package natsholdwire_test

import (
	"encoding/json"
	"testing"

	"github.com/sjawhar/envoy/natsholdwire"
)

func TestReadKeepsStoredAndEffectiveFieldsFlat(t *testing.T) {
	const raw = `{"gen":7,"phase":"held","hold_id":"hold-r","reason":"stored","updated_at":"2026-11-20T01:02:03Z","updated_by":"operator","signed_at":"2026-11-20T01:02:03Z","sig":"fixture","now":"2026-11-20T01:04:03Z","effective_phase":"released","effective_reason":"bound","effective_at":"2026-11-20T01:03:03Z"}`
	var read natsholdwire.Read
	if err := json.Unmarshal([]byte(raw), &read); err != nil {
		t.Fatal(err)
	}
	if read.Row.Phase != "held" || read.Row.Reason != "stored" || read.Effective.Phase != "released" || read.Effective.Reason != "bound" || read.Gen != 7 {
		t.Fatalf("flat read decoded as %+v", read)
	}
	encoded, err := json.Marshal(read)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(encoded, &fields); err != nil {
		t.Fatal(err)
	}
	if len(fields) != 12 || string(fields["phase"]) != `"held"` || string(fields["effective_phase"]) != `"released"` || fields["Row"] != nil || fields["Effective"] != nil {
		t.Fatalf("read did not preserve flat contract: %s", encoded)
	}
	encoded, err = json.Marshal(read.Row)
	if err != nil {
		t.Fatal(err)
	}
	var signed map[string]json.RawMessage
	if err := json.Unmarshal(encoded, &signed); err != nil {
		t.Fatal(err)
	}
	if len(signed) != 8 || signed["now"] != nil || signed["effective_phase"] != nil {
		t.Fatalf("stored write/conflict row acquired read metadata: %s", encoded)
	}
}

func TestNoRowDistinguishesMissingAndFalseHoldRead(t *testing.T) {
	for _, tc := range []struct {
		raw            string
		present, value bool
	}{
		{`{"error":"no_row","message":"absent"}`, false, false},
		{`{"error":"no_row","message":"absent","hold_read":null}`, false, false},
		{`{"error":"no_row","message":"absent","hold_read":false}`, true, false},
		{`{"error":"no_row","message":"absent","hold_read":true}`, true, true},
	} {
		var answer natsholdwire.NoRow
		if err := json.Unmarshal([]byte(tc.raw), &answer); err != nil {
			t.Fatal(err)
		}
		if (answer.HoldRead != nil) != tc.present || answer.HoldRead != nil && *answer.HoldRead != tc.value {
			t.Fatalf("%s decoded hold_read=%v", tc.raw, answer.HoldRead)
		}
	}
}
