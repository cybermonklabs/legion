package main

import (
	"bytes"
	"strings"
	"testing"
)

func TestTheCutRefusesBadFlagsWithoutPrintingTheirValues(t *testing.T) {
	t.Parallel()
	const sensitive = "postgres://example.invalid/private-value"
	for _, args := range [][]string{
		{"cut", "--calibrate=" + sensitive},
		{"cut", "--" + sensitive},
		{"cut", sensitive},
		{"inventory", "--" + sensitive},
		{"prove", "--" + sensitive},
	} {
		var stdout, stderr bytes.Buffer
		code := run(args, &stdout, &stderr)
		if code != exitNoAnswer || stderr.Len() == 0 {
			t.Errorf("%s refused flags with exit %d and stderr %q; want exit 2 and a cause", args[0], code, stderr.String())
		}
		if strings.Contains(stdout.String(), "fetches main") {
			t.Errorf("%s went on after it refused %q", args[0], args[1])
		}
		if output := stdout.String() + stderr.String(); strings.Contains(output, sensitive) || strings.Contains(output, "private-value") {
			t.Errorf("%s printed a flag value that may contain a credential", args[0])
		}
	}
}
