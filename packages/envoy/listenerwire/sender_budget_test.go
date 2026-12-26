package listenerwire_test

import (
	"encoding/json"
	"os"
	"testing"

	"github.com/sjawhar/envoy/listenerwire"
)

func TestSenderBudgetCanonicalVectors(t *testing.T) {
	raw, err := os.ReadFile("testdata/catchup/CatchupBudgetRecord.json")
	if err != nil {
		t.Fatal(err)
	}
	var vectors struct {
		Valid []struct {
			Name, Value, Encoded string
		}
		Refused []struct {
			Name, Value string
		}
	}
	if err := json.Unmarshal(raw, &vectors); err != nil {
		t.Fatal(err)
	}
	for _, vector := range vectors.Valid {
		t.Run(vector.Name, func(t *testing.T) {
			record, err := listenerwire.DecodeCatchup[listenerwire.CatchupBudgetRecord]([]byte(vector.Value))
			if err != nil {
				t.Fatal(err)
			}
			encoded, err := listenerwire.EncodeCatchup(record)
			if err != nil {
				t.Fatal(err)
			}
			want := vector.Encoded
			if want == "" {
				want = vector.Value
			}
			if string(encoded) != want {
				t.Fatalf("encoded record = %s, want %s", encoded, want)
			}
		})
	}
	for _, vector := range vectors.Refused {
		t.Run(vector.Name, func(t *testing.T) {
			if _, err := listenerwire.DecodeCatchup[listenerwire.CatchupBudgetRecord]([]byte(vector.Value)); err == nil {
				t.Fatalf("accepted record %s", vector.Value)
			}
		})
	}
}

func TestSenderBudgetCodecRefusesNonCanonicalNumbersAndText(t *testing.T) {
	for _, raw := range []string{
		`{"v":1,"b":null,"t":1}`,
		`{"v":1,"b":1e0,"t":1}`,
		`{"v":1,"b":1.0,"t":1}`,
		`{"v":1,"b":0,"t":1} {}`,
		`{"v":1,"b":0,"t":1,"\ud800":0}`,
		"{\"v\":1,\"b\":0,\"t\":1,\"\xff\":0}",
	} {
		if _, err := listenerwire.DecodeCatchup[listenerwire.CatchupBudgetRecord]([]byte(raw)); err == nil {
			t.Errorf("accepted record %q", raw)
		}
	}
	for _, record := range []listenerwire.CatchupBudgetRecord{
		{Balance: 9007199254740992},
		{RefilledMicros: 9007199254740992},
	} {
		if _, err := listenerwire.EncodeCatchup(record); err == nil {
			t.Errorf("encoded out-of-range record %+v", record)
		}
	}
}
