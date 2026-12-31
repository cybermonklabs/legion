package redact

import (
	"strings"
	"testing"
)

func TestBrokerDescriptionPrintsAFixedSessionTheBrokerAllows(t *testing.T) {
	t.Parallel()
	var mismatch string
	for _, description := range brokerRefusalCorpus(t) {
		if strings.HasSuffix(description, "system:serviceaccount:legion:worker's tokens name the session legion-broker.") {
			mismatch = description
		}
	}
	if mismatch == "" {
		t.Fatal("the broker's corpus holds no fixed-session refusal for system:serviceaccount:legion:worker")
	}
	for _, fixed := range []string{"OPS.Release", "ops@example.com/Release+1", "Ops.Release or Ops.Canary"} {
		text := strings.TrimSuffix(mismatch, "legion-broker.") + fixed + "."
		if got := BrokerDescription(text, "a-session-of-its-own", ""); got != text {
			t.Errorf("a fixed session %q the broker allows printed %q, want the broker's words", fixed, got)
		}
	}
	for _, fixed := range []string{"q8Zr4Kp2Xw9Lm3Nb7Vc1Td6Yh5Gf0Ja", strings.Repeat("a", 201)} {
		text := strings.TrimSuffix(mismatch, "legion-broker.") + fixed + "."
		if got := BrokerDescription(text, "a-session-of-its-own", ""); got == text {
			t.Errorf("a credential-shaped or overlong fixed session %q printed whole", fixed)
		}
	}
}
