package main

import (
	"os"
	"strings"
	"testing"
)

// TestZZJudgeLine is a tester's throwaway: the access-log judge's count of each request line file
// that ZZ_LINES names.
func TestZZJudgeLine(t *testing.T) {
	for _, name := range strings.Fields(os.Getenv("ZZ_LINES")) {
		b, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		rep := reportOf(t, linesOf(t, strings.TrimSpace(string(b))), nil, nil)
		r := rowNamed(t, rep.Routes, issueListV1Route)
		t.Logf("ZZ-JUDGE %s: completed=%d 5xx=%d 499=%d 4xx=%d", name, r.Completed, r.Faults, r.Left, r.Refused)
	}
}
