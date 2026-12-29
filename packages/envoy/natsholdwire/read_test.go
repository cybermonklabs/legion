package natsholdwire_test

import (
	"encoding/json"
	"maps"
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/natsholdwire"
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

func TestNoRowNeverReadsAMissingHoldReadAsFalse(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, answer string
		holdRead     any
	}{
		{"false", `{"error":"no_row","message":"absent","hold_read":false}`, false},
		{"true", `{"error":"no_row","message":"absent","hold_read":true}`, true},
		{"missing", `{"error":"no_row","message":"absent"}`, nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			var answer natsholdwire.NoRow
			if err := json.Unmarshal([]byte(row.answer), &answer); err != nil {
				t.Fatal(err)
			}
			again, err := json.Marshal(answer)
			if err != nil {
				t.Fatal(err)
			}
			var fields map[string]any
			if err := json.Unmarshal(again, &fields); err != nil {
				t.Fatal(err)
			}
			if fields["error"] != "no_row" || fields["message"] != "absent" || fields["hold_read"] != row.holdRead {
				t.Fatalf("NoRow read %s and wrote %s, want error no_row, message absent and hold_read %v", row.answer, again, row.holdRead)
			}
		})
	}
}

func TestDecodeReadAcceptsTheFieldsTheBrokerWritesAndNoOthers(t *testing.T) {
	t.Parallel()
	written := natsholdwire.Read{
		Row:       natsholdwire.Row{Gen: 7, Phase: "held", HoldID: "hold-r", Reason: "stored", UpdatedAt: "2026-11-20T01:02:03Z", UpdatedBy: "operator", SignedAt: "2026-11-20T01:02:03Z", Sig: "fixture"},
		Now:       "2026-11-20T01:04:03Z",
		Effective: natsholdwire.Effective{Phase: "released", Reason: "bound", At: "2026-11-20T01:03:03Z"},
	}
	encoded, err := json.Marshal(written)
	if err != nil {
		t.Fatal(err)
	}
	read, effective, err := natsholdwire.DecodeRead(encoded)
	if err != nil || !effective || read != written {
		t.Fatalf("DecodeRead(%s) = %+v, %v, %v, want %+v with its effective fields", encoded, read, effective, err, written)
	}
	var members map[string]json.RawMessage
	if err := json.Unmarshal(encoded, &members); err != nil {
		t.Fatal(err)
	}
	stored := maps.Clone(members)
	for _, name := range []string{"effective_phase", "effective_reason", "effective_at"} {
		delete(stored, name)
	}
	read, effective, err = natsholdwire.DecodeRead(encode(t, stored))
	if want := (natsholdwire.Read{Row: written.Row, Now: written.Now}); err != nil || effective || read != want {
		t.Fatalf("DecodeRead without effective metadata = %+v, %v, %v, want %+v and no effective metadata", read, effective, err, want)
	}
	refused := map[string][]byte{
		"an added field":  encode(t, with(members, "served_by", `"broker-1"`)),
		"a repeated name": append(encoded[:len(encoded)-1:len(encoded)-1], []byte(`,"gen":8}`)...),
		"trailing text":   append(slices.Clone(encoded), []byte(` {}`)...),
		"a string gen":    encode(t, with(members, "gen", `"7"`)),
	}
	for name := range members {
		missing := maps.Clone(members)
		delete(missing, name)
		refused["no "+name] = encode(t, missing)
		refused[name+" renamed"] = encode(t, with(missing, name+"_renamed", string(members[name])))
		refused["null "+name] = encode(t, with(members, name, "null"))
	}
	for name, answer := range refused {
		if read, _, err := natsholdwire.DecodeRead(answer); err == nil {
			t.Errorf("DecodeRead accepted %s, %s, as %+v", name, answer, read)
		}
	}
}

func TestDecodeNoRowAcceptsTheFieldsTheBrokerWritesAndNoOthers(t *testing.T) {
	t.Parallel()
	holdRead := false
	written := natsholdwire.NoRow{Error: "no_row", Message: "absent", HoldRead: &holdRead}
	encoded, err := json.Marshal(written)
	if err != nil {
		t.Fatal(err)
	}
	answer, err := natsholdwire.DecodeNoRow(encoded)
	if err != nil || answer.Error != "no_row" || answer.Message != "absent" || answer.HoldRead == nil || *answer.HoldRead {
		t.Fatalf("DecodeNoRow(%s) = %+v, %v, want the answer the broker wrote", encoded, answer, err)
	}
	for _, id := range []string{"", "0123456789abcdef0123456789abcdef"} {
		body := `{"error":"no_row","message":"absent","hold_read":false}`
		if id != "" {
			body = body[:len(body)-1] + `,"answer_id":"` + id + `"}`
		}
		answer, err := natsholdwire.DecodeNoRow([]byte(body))
		if err != nil || answer.AnswerID != id {
			t.Fatalf("DecodeNoRow(%s) = %+v, %v, want optional answer_id %q", body, answer, err, id)
		}
	}
	for _, refused := range []string{
		`{"error":"no_row","message":"absent"}`,
		`{"error":"no_row","message":"absent","hold_read":null}`,
		`{"error":"no_row","message":"absent","hold_read":"false"}`,
		`{"error":"no_row","message":"absent","hold_read":false,"retry":true}`,
		`{"error":"no_row","message":"absent","hold_read":false,"hold_read":true}`,
		`{"error":"no_row","message":"absent","holdRead":false}`,
	} {
		if answer, err := natsholdwire.DecodeNoRow([]byte(refused)); err == nil {
			t.Errorf("DecodeNoRow accepted %s as %+v", refused, answer)
		}
	}
	for _, value := range []string{
		`null`, `false`, `123`, `[]`, `{}`, `""`,
		`"0123456789abcdef0123456789abcde"`,
		`"0123456789abcdef0123456789abcdef0"`,
		`"0123456789ABCDEF0123456789ABCDEF"`,
		`"0123456789abcdef0123456789abcdeg"`,
		`"0123456789abcdef0123456789abcdef","answer_id":"0123456789abcdef0123456789abcdef"`,
	} {
		body := `{"error":"no_row","message":"absent","hold_read":false,"answer_id":` + value + `}`
		if answer, err := natsholdwire.DecodeNoRow([]byte(body)); err == nil {
			t.Errorf("DecodeNoRow accepted invalid answer_id %s as %+v", body, answer)
		}
	}
}

func with(members map[string]json.RawMessage, name, value string) map[string]json.RawMessage {
	changed := maps.Clone(members)
	changed[name] = json.RawMessage(value)
	return changed
}

func encode(t *testing.T, members map[string]json.RawMessage) []byte {
	t.Helper()
	encoded, err := json.Marshal(members)
	if err != nil {
		t.Fatal(err)
	}
	return encoded
}
