package main

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"strings"
	"testing"
)

// natsmem -h and --help exit 0 with nothing on stdout, and the help on stderr gives every flag
// natsmem defines, each with its description.
func TestNatsmemHelpDescribesEveryFlag(t *testing.T) {
	t.Parallel()
	for _, arg := range []string{"-h", "--help"} {
		t.Run(arg, func(t *testing.T) {
			t.Parallel()
			var stdout, stderr bytes.Buffer
			if code := run(context.Background(), []string{arg}, &stdout, &stderr); code != 0 || stdout.Len() != 0 {
				t.Fatalf("natsmem %s: exit %d, stdout %q; want exit 0 and the help on stderr alone", arg, code, &stdout)
			}
			flags := flag.NewFlagSet("natsmem", flag.ContinueOnError)
			if _, _, err := parseFlags(flags, []string{arg}, &bytes.Buffer{}); !errors.Is(err, flag.ErrHelp) {
				t.Fatalf("natsmem's flags given %s: %v, want flag.ErrHelp", arg, err)
			}
			help := stderr.String()
			if !strings.HasPrefix(help, "Usage of natsmem:\n") {
				t.Errorf("natsmem %s's help does not open with its usage line: %q", arg, help)
			}
			stanzas := strings.Split(help, "\n  -")[1:]
			flags.VisitAll(func(f *flag.Flag) {
				if strings.TrimSpace(f.Usage) == "" {
					t.Errorf("natsmem -%s has no description", f.Name)
					return
				}
				_, usage := flag.UnquoteUsage(f)
				for _, stanza := range stanzas {
					words := strings.Fields(stanza)
					if len(words) > 0 && words[0] == f.Name && strings.Contains(strings.Join(words[1:], " "), strings.Join(strings.Fields(usage), " ")) {
						return
					}
				}
				t.Errorf("natsmem -%s or its description is missing from the help: %q", f.Name, usage)
			})
		})
	}
}
