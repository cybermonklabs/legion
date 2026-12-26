package main

import (
	"bytes"
	"strings"
	"testing"
)

func TestOpenDocsReadingRefusesAnArgument(t *testing.T) {
	t.Parallel()
	var out bytes.Buffer
	err := runOpenDocsReading([]string{"open-docs-2026-11-30.json"}, &out)
	if err == nil || !strings.Contains(err.Error(), `unexpected argument "open-docs-2026-11-30.json"`) {
		t.Errorf("loadgen open-docs-reading with an argument: %v, want a refusal naming it", err)
	}
	if out.Len() != 0 {
		t.Errorf("loadgen open-docs-reading printed %q beside its refusal", out.String())
	}
}
