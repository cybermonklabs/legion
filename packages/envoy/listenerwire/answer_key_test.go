package listenerwire

import (
	"encoding/json"
	"os"
	"testing"
)

func TestAnswerKeyDerivation(t *testing.T) {
	raw, err := os.ReadFile("testdata/answer_keys.json")
	if err != nil {
		t.Fatal(err)
	}
	var vectors []struct{ Recipient, Delivery, Route, Origin, Key string }
	if err := json.Unmarshal(raw, &vectors); err != nil {
		t.Fatal(err)
	}
	if len(vectors) != 20 {
		t.Fatalf("read %d vectors, want 20", len(vectors))
	}
	for _, v := range vectors {
		if got := AnswerKey(v.Recipient, v.Delivery, v.Route, v.Origin); got != v.Key {
			t.Errorf("key for %q %q %q %q = %s, want %s", v.Recipient, v.Delivery, v.Route, v.Origin, got, v.Key)
		}
	}
}
