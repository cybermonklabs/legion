package main

import (
	"bytes"
	"flag"
	"strings"
	"testing"
)

func TestLoadgenTopLevelHelp(t *testing.T) {
	t.Parallel()
	seen := make(map[string]bool, len(loadgenCommands))
	for _, cmd := range loadgenCommands {
		if seen[cmd.name] {
			t.Errorf("duplicate command %q", cmd.name)
		}
		seen[cmd.name] = true
	}
	for _, arg := range []string{"--help", "-h", "help"} {
		t.Run(arg, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			code, _ := runLoadgen([]string{arg}, &stdout, &stderr)
			if code != 0 || stderr.Len() != 0 || !strings.HasPrefix(stdout.String(), "usage: loadgen ") {
				t.Fatalf("exit %d, stdout %q, stderr %q", code, &stdout, &stderr)
			}
			for _, cmd := range loadgenCommands {
				if !strings.Contains(stdout.String(), "\n  "+cmd.name+" ") {
					t.Errorf("command %q missing from stdout", cmd.name)
				}
			}
		})
	}
}

//nolint:paralleltest // it changes the process's signal handling: open-docs and vm-sample call signal.NotifyContext (opendocs.go:177, vmsample.go:432) before they read their flags.
func TestLoadgenCommandHelp(t *testing.T) {
	check := func(args ...string) {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			for _, help := range []string{"-h", "--help"} {
				t.Run(help, func(t *testing.T) {
					var stdout, stderr bytes.Buffer
					code, fs := runLoadgen(append(args, help), &stdout, &stderr)
					if code != 0 || stderr.Len() != 0 || fs == nil {
						t.Fatalf("exit %d, flag set present: %t, stdout %q, stderr %q", code, fs != nil, &stdout, &stderr)
					}
					checkCommandHelp(t, fs, stdout.String())
				})
			}
		})
	}
	for _, cmd := range loadgenCommands {
		check(cmd.name)
	}
	check("replay-plan", "-source", "mix")
}

func checkCommandHelp(t *testing.T, fs *flag.FlagSet, stdout string) {
	t.Helper()
	var defaults bytes.Buffer
	fs.SetOutput(&defaults)
	fs.PrintDefaults()
	header := strings.TrimSuffix(stdout, defaults.String())
	synopsis, rest, _ := strings.Cut(header, "\n")
	usage := "usage: loadgen " + fs.Name()
	if (synopsis != usage && !strings.HasPrefix(synopsis, usage+" ")) || strings.TrimSpace(rest) == "" {
		t.Errorf("loadgen %s has no descriptive usage header: %q", fs.Name(), header)
	}

	// Go prints a stanza starting with two spaces and the flag name. Compare
	// the displayed usage (without backticks) after ignoring Go's indentation.
	stanzas := strings.Split(stdout, "\n  -")[1:]
	fs.VisitAll(func(f *flag.Flag) {
		if strings.TrimSpace(f.Usage) == "" {
			t.Errorf("loadgen %s -%s has no description", fs.Name(), f.Name)
			return
		}
		_, usage := flag.UnquoteUsage(f)
		for _, stanza := range stanzas {
			words := strings.Fields(stanza)
			if len(words) > 0 && words[0] == f.Name && strings.Contains(strings.Join(words[1:], " "), strings.Join(strings.Fields(usage), " ")) {
				return
			}
		}
		t.Errorf("loadgen %s -%s or its description is missing from stdout: %q", fs.Name(), f.Name, usage)
	})
}

//nolint:paralleltest // it changes the process's signal handling: vm-sample calls signal.NotifyContext (vmsample.go:432) before it reads its flags.
func TestLoadgenUsageErrors(t *testing.T) {
	for _, args := range [][]string{nil, {"no-such-command"}} {
		var stdout, stderr bytes.Buffer
		code, _ := runLoadgen(args, &stdout, &stderr)
		if code != 2 || stdout.Len() != 0 || !strings.Contains(stderr.String(), "usage: loadgen ") {
			t.Errorf("%v: exit %d, stdout %q, stderr %q", args, code, &stdout, &stderr)
		}
	}

	const secret = "not-for-stderr"
	for _, tc := range []struct {
		args   []string
		want   string
		status int
	}{
		{[]string{"run", "-token=" + secret}, "-token-file", 1},
		{[]string{"run", "-pg=postgres://user:" + secret + "@localhost/dispatch"}, "-pg-file", 1},
		{[]string{"run", "-events=" + secret}, "invalid value for -events (value not printed): parse error", 2},
		{[]string{"run", "-heap-samples=" + secret}, "invalid value for -heap-samples (value not printed): parse error", 2},
		{[]string{"run", "-" + secret}, "flag provided but not defined", 2},
		{[]string{"run", "-events"}, "flag needs an argument: -events", 2},
		{[]string{"run", "---" + secret}, "invalid flag syntax", 2},
		{[]string{"vm-sample", "-vm", secret + "@h:dispatch", "-vm", secret + "@h:dispatch", "-out", "/dev/null"}, "names host h twice", 2},
		{[]string{"vm-sample", "-vm", secret}, "names no role", 2},
		{[]string{"vm-sample", "-vm", "a@h?" + secret + ":dispatch", "-vm", "a@h?" + secret + ":dispatch"}, "names the same host twice", 2},
		{[]string{"oidc-mint", "-sub", "notasubject"}, "is not <subject>=<file>", 2},
		{[]string{"oidc-mint", "-sub", secret}, "is not <subject>=<file>", 2},
		{[]string{"oidc-mint", "-sub", secret + "=/dev/null"}, "subject is not system:serviceaccount:<namespace>:<name>", 2},
		{[]string{"oidc-mint", "-sub", "system:serviceaccount:test:a=/" + secret, "-sub", "system:serviceaccount:test:b=/" + secret}, "the same file is given twice", 2},
	} {
		var stdout, stderr bytes.Buffer
		code, _ := runLoadgen(tc.args, &stdout, &stderr)
		if code != tc.status || stdout.Len() != 0 || strings.Contains(stderr.String(), secret) || !strings.Contains(stderr.String(), tc.want) {
			t.Errorf("%v: exit %d, stdout %q, stderr %q; want exit %d and a refusal naming %s without the value", tc.args, code, &stdout, &stderr, tc.status, tc.want)
		}
	}
}
