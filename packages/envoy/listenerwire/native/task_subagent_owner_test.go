package native

import (
	"encoding/base64"
	"testing"
)

func TestATaskSubagentsOwnerIsText(t *testing.T) {
	t.Parallel()
	address := func(owner string) string {
		return TaskSubagentPrefix + base64.RawURLEncoding.EncodeToString([]byte(owner)) + "~Reader"
	}
	if owner, ok := TaskSubagentOwner(address("sesión")); !ok || owner != "sesión" {
		t.Errorf("the owner of a subagent is %q, %t", owner, ok)
	}
	if owner, ok := TaskSubagentOwner(address("ses_\xff")); ok {
		t.Errorf("an address whose owner is no UTF-8 names %q", owner)
	}
}
