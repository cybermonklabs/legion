package main

import (
	"bytes"
	"flag"
	"strings"
	"testing"
)

func TestBrowserTypeHelp(t *testing.T) {
	for _, arg := range []string{"--help", "-h"} {
		t.Run(arg, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			code, flags := run([]string{arg}, &stdout, &stderr)
			if code != 0 || stderr.Len() != 0 || !strings.HasPrefix(stdout.String(), "Usage: browsertype ") {
				t.Fatalf("%s: exit %d, stdout %q, stderr %q", arg, code, &stdout, &stderr)
			}
			if flags == nil {
				t.Fatal("help did not return a flag set")
			}
			flags.VisitAll(func(f *flag.Flag) {
				if strings.TrimSpace(f.Usage) == "" {
					t.Errorf("browsertype -%s has no description", f.Name)
				}
				if _, usage := flag.UnquoteUsage(f); !strings.Contains(stdout.String(), usage) {
					t.Errorf("browsertype -%s description missing from stdout: %q", f.Name, usage)
				}
			})
		})
	}
}

func TestBrowserTypeUsageError(t *testing.T) {
	for _, args := range [][]string{nil, {"-unknown"}} {
		var stdout, stderr bytes.Buffer
		code, _ := run(args, &stdout, &stderr)
		if code != 2 || stdout.Len() != 0 || !strings.HasPrefix(stderr.String(), "browsertype: ") {
			t.Errorf("%v: exit %d, stdout %q, stderr %q", args, code, &stdout, &stderr)
		}
	}
}

// A server's header identity reads X-Dispatch-User alone, so the driver refuses any other
// -identity-header value, naming it, rather than open rooms that refuse every peer; every
// spelling of X-Dispatch-User is accepted, and the peers name their person in X-Dispatch-User.
func TestTheDriverNamesItsPeersInX_Dispatch_UserAlone(t *testing.T) {
	flags := func(header string) []string {
		return []string{"-url", "http://127.0.0.1:8766", "-artifact", "a", "-identity-header", header}
	}
	for _, header := range []string{"Authorization", "Cookie", "X-Forwarded-User", ""} {
		_, err := parseFlags(flag.NewFlagSet("browsertype", flag.ContinueOnError), flags(header))
		if err == nil || !strings.Contains(err.Error(), `"`+header+`"`) || !strings.Contains(err.Error(), "X-Dispatch-User") {
			t.Errorf("-identity-header %q: err = %v, want a refusal naming it and X-Dispatch-User", header, err)
		}
	}
	for _, header := range []string{"X-Dispatch-User", "x-dispatch-user", " X-DISPATCH-USER "} {
		if _, err := parseFlags(flag.NewFlagSet("browsertype", flag.ContinueOnError), flags(header)); err != nil {
			t.Errorf("-identity-header %q: err %v, want it accepted", header, err)
		}
	}
}
