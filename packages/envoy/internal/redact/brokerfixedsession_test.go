package redact

import (
	"strings"
	"testing"
)

func TestBrokerDescriptionPrintsAFixedSessionTheBrokerAllows(t *testing.T) {
	t.Parallel()
	corpus := brokerRefusalCorpus(t)
	pick := func(suffix string) string {
		t.Helper()
		var found []string
		for _, description := range corpus {
			if strings.HasSuffix(description, suffix) {
				found = append(found, description)
			}
		}
		if len(found) != 1 {
			t.Fatalf("the broker's corpus holds %d refusals ending %q, want one", len(found), suffix)
		}
		return strings.TrimSuffix(found[0], suffix)
	}
	account := pick("system:serviceaccount:legion:worker's tokens name the session legion-broker.")
	workflow := pick("the session ci-results:cybermonklabs/legion/.github/workflows/ci.yaml.")
	several := pick("the session example-probe or example-probe=sender,1.")
	pods := pick("the session legion-broker, which every pod of it may use, so its pods are registered for no name.")
	single := func(fixed string) []string {
		return []string{
			account + "system:serviceaccount:legion:worker's tokens name the session " + fixed + ".",
			account + "box@fleet.iam.gserviceaccount.com's tokens name the session " + fixed + ".",
			workflow + "the session " + fixed + ".",
		}
	}
	listed := func(fixed string) []string {
		return []string{
			account + "system:serviceaccount:legion:worker's tokens name the session " + fixed + ".",
			several + "the session " + fixed + ".",
			pods + "the session " + fixed + ", which every pod of it may use, so its pods are registered for no name.",
		}
	}
	for _, fixed := range []string{"OPS.Release", "Fleet/Release+1"} {
		for _, text := range append(single(fixed), listed(fixed)...) {
			if got := BrokerDescription(text, "a-session-of-its-own", ""); got != text {
				t.Errorf("a fixed session %q the broker allows was withheld from %q", fixed, text)
			}
		}
	}
	for _, text := range listed("Ops.Release or Ops.Canary") {
		if got := BrokerDescription(text, "a-session-of-its-own", ""); got != text {
			t.Errorf("fixed sessions the broker allows were withheld from %q", text)
		}
	}
	for _, fixed := range []string{
		"q8Zr4Kp2Xw9Lm3Nb7Vc1Td6Yh5Gf0Ja", "Ops.Release or q8Zr4Kp2Xw9Lm3Nb7Vc1Td6Yh5Gf0Ja", "alice:hunter2", "ci-results:hunter2",
		"https://demouser7q:demopass9z@id.example.test", "?access_token=demo", strings.Repeat("a", 201), "ops release",
		strings.Repeat("Ops.Release or ", 32) + "Ops.Canary",
	} {
		for _, text := range append(single(fixed), listed(fixed)...) {
			if got := BrokerDescription(text, "a-session-of-its-own", ""); got == text {
				t.Errorf("a credential-shaped, overlong or spaced fixed session, or a list of 33, printed whole: %q", text)
			}
		}
	}
}
