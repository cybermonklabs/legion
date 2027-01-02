package main

import (
	"bytes"
	"strings"
	"testing"
)

var logins = []string{
	"postgres://user:canary-word@127.0.0.1:1/none?sslmode=require",
	"host=127.0.0.1 port=1 user=reader password=canary-word",
	"Password = canary-word host=127.0.0.1",
	"user:canary-word@127.0.0.1/none",
}

const formOfALogin = " has a value in the form of a login"

func TestALoginBehindAnotherFlagIsNotPrinted(t *testing.T) {
	t.Parallel()
	for _, login := range logins {
		for _, args := range [][]string{
			{"cut", "--repo", login},
			{"cut", "--calibration", login},
			{"cut", "--calibrate", "--repo", login},
			{"inventory", "--recorded", login},
			{"inventory", "--recorded", "none.tsv", "--migrations", login},
			{"inventory", "--recorded", "none.tsv", "--label", login},
			{"prove", "--database-url", "postgres://127.0.0.1:1/none", "--repo", login},
		} {
			var stdout, stderr bytes.Buffer
			if code := run(t.Context(), args, &stdout, &stderr); code != exitNoAnswer {
				t.Errorf("%q exited %d; want %d", args, code, exitNoAnswer)
			}
			requireWords(t, stderr.String(), args[len(args)-2]+formOfALogin)
			requireNoWords(t, stdout.String()+stderr.String(), "canary-word", "fetches main")
		}
	}
}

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
		code := run(t.Context(), args, &stdout, &stderr)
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
