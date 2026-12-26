package main

import (
	"bytes"
	"flag"
	"io"
	"strings"
	"testing"
)

// Each form's -h and --help exit 0 with nothing on stdout, and the help on stderr opens with the
// form's usage line and gives every flag the form defines, each with its description; run gives
// the same help for the form's words.
func TestEachFormsHelpDescribesEveryFlag(t *testing.T) {
	t.Parallel()
	for _, form := range []struct {
		name  string
		words []string
		run   func(*flag.FlagSet, []string, io.Writer, io.Writer) int
	}{
		{"webhook-corpus", nil, runGenerate},
		{"webhook-corpus mix", []string{"mix"}, runMix},
		{"webhook-corpus scan", []string{"scan"}, runScan},
	} {
		for _, arg := range []string{"-h", "--help"} {
			t.Run(form.name+" "+arg, func(t *testing.T) {
				t.Parallel()
				flags := flag.NewFlagSet(form.name, flag.ContinueOnError)
				var stdout, stderr bytes.Buffer
				if code := form.run(flags, []string{arg}, &stdout, &stderr); code != 0 || stdout.Len() != 0 {
					t.Fatalf("%s %s: exit %d, stdout %q; want exit 0 and the help on stderr alone", form.name, arg, code, &stdout)
				}
				help := stderr.String()
				var viaRun bytes.Buffer
				if code := run(append(append([]string{}, form.words...), arg), io.Discard, &viaRun); code != 0 || viaRun.String() != help {
					t.Errorf("run of %s %s: exit %d and help %q, want exit 0 and the form's own help %q", form.name, arg, code, &viaRun, help)
				}
				if !strings.HasPrefix(help, "Usage: "+form.name+" ") {
					t.Errorf("%s %s's help does not open with its usage line: %q", form.name, arg, help)
				}
				stanzas := strings.Split(help, "\n  -")[1:]
				flags.VisitAll(func(f *flag.Flag) {
					if strings.TrimSpace(f.Usage) == "" {
						t.Errorf("%s -%s has no description", form.name, f.Name)
						return
					}
					_, usage := flag.UnquoteUsage(f)
					for _, stanza := range stanzas {
						words := strings.Fields(stanza)
						if len(words) > 0 && words[0] == f.Name && strings.Contains(strings.Join(words[1:], " "), strings.Join(strings.Fields(usage), " ")) {
							return
						}
					}
					t.Errorf("%s -%s or its description is missing from the help: %q", form.name, f.Name, usage)
				})
			})
		}
	}
}
