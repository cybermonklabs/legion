package main

import (
	"bytes"
	"errors"
	"flag"
	"strings"
	"testing"
)

func TestBrowsertypeHelpDescribesEachFlagOnStdout(t *testing.T) {
	t.Parallel()
	for _, help := range []string{"-h", "--help"} {
		var stdout, stderr bytes.Buffer
		code := run([]string{help}, &stdout, &stderr)
		if code != 0 || stderr.Len() != 0 || !strings.HasPrefix(stdout.String(), "Usage: browsertype ") {
			t.Errorf("browsertype %s: exit %d, stdout %q, stderr %q; want exit 0 and the usage on stdout alone", help, code, &stdout, &stderr)
			continue
		}
		_, err := parseFlags([]string{help})
		var asked helpRequest
		if !errors.As(err, &asked) {
			t.Errorf("browsertype %s: parseFlags returned %v, want a help request with its flags", help, err)
			continue
		}
		header, _, _ := strings.Cut(stdout.String(), "\n  -")
		if _, description, _ := strings.Cut(header, "\n"); strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(description), "Flags:")) == "" {
			t.Errorf("browsertype %s: no description under the first line: %q", help, header)
		}
		stanzas := strings.Split(stdout.String(), "\n  -")[1:]
		asked.flags.VisitAll(func(f *flag.Flag) {
			if strings.TrimSpace(f.Usage) == "" {
				t.Errorf("browsertype -%s has no description", f.Name)
				return
			}
			_, usage := flag.UnquoteUsage(f)
			want := strings.Join(strings.Fields(usage), " ")
			for _, stanza := range stanzas {
				words := strings.Fields(stanza)
				if len(words) > 0 && words[0] == f.Name && strings.Contains(strings.Join(words[1:], " "), want) {
					return
				}
			}
			t.Errorf("browsertype %s: -%s and its description %q are not in the usage: %q", help, f.Name, usage, &stdout)
		})
	}
}

func TestTheDriverNamesItsPeersInX_Dispatch_UserAlone(t *testing.T) {
	flags := func(header string) []string {
		return []string{"-url", "http://127.0.0.1:8766", "-artifact", "a", "-identity-header", header}
	}
	for _, header := range []string{"Authorization", "Cookie", "X-Forwarded-User", ""} {
		_, err := parseFlags(flags(header))
		if err == nil || !strings.Contains(err.Error(), `"`+header+`"`) || !strings.Contains(err.Error(), "X-Dispatch-User") {
			t.Errorf("-identity-header %q: err = %v, want a refusal naming it and X-Dispatch-User", header, err)
		}
	}
	for _, header := range []string{"X-Dispatch-User", "x-dispatch-user", " X-DISPATCH-USER "} {
		if _, err := parseFlags(flags(header)); err != nil {
			t.Errorf("-identity-header %q: err %v, want it accepted", header, err)
		}
	}
}
