package main

import (
	"bytes"
	"strings"
	"testing"
)

func TestReplayInputRefusesWrongArguments(t *testing.T) {
	t.Parallel()
	for _, args := range [][]string{nil, {"missing"}, {"manifest", "residual"}} {
		var out bytes.Buffer
		if err := runReplayInput(args, &out); err == nil || !strings.Contains(err.Error(), "name manifest or residual") {
			t.Errorf("replay-input %q: %v, want a refusal naming its inputs", args, err)
		}
		if out.Len() != 0 {
			t.Errorf("replay-input %q printed %q beside its refusal", args, out.String())
		}
	}
}
