package main

import (
	"bytes"
	"flag"
	"strings"
	"testing"
)

func TestLoadgenHelpListsEveryCommand(t *testing.T) {
	t.Parallel()
	for _, arg := range []string{"--help", "-h", "help"} {
		var stdout, stderr bytes.Buffer
		code, _ := runLoadgen([]string{arg}, &stdout, &stderr)
		if code != 0 || stderr.Len() != 0 || !strings.HasPrefix(stdout.String(), "usage: loadgen ") {
			t.Errorf("loadgen %s: exit %d, stdout %q, stderr %q; want exit 0 and the usage on stdout alone", arg, code, &stdout, &stderr)
			continue
		}
		listed := map[string]bool{}
		for line := range strings.Lines(stdout.String()) {
			if entry, ok := strings.CutPrefix(line, "  "); ok && entry != "" && entry[0] != ' ' {
				listed[strings.Fields(entry)[0]] = true
			}
		}
		for _, cmd := range loadgenCommands {
			if !listed[cmd.name] {
				t.Errorf("loadgen %s lists no command %s", arg, cmd.name)
			}
		}
	}
}

func TestEachLoadgenCommandsHelpDescribesEachOfItsFlags(t *testing.T) {
	t.Parallel()
	for _, cmd := range loadgenCommands {
		for _, help := range []string{"-h", "--help"} {
			var stdout, stderr bytes.Buffer
			code, fs := runLoadgen([]string{cmd.name, help}, &stdout, &stderr)
			if code != 0 || stderr.Len() != 0 || fs == nil {
				t.Errorf("loadgen %s %s: exit %d, flag set returned %t, stdout %q, stderr %q; want exit 0 and the help on stdout alone",
					cmd.name, help, code, fs != nil, &stdout, &stderr)
				continue
			}
			checkCommandHelp(t, cmd.name+" "+help, fs, stdout.String())
		}
	}
}

func checkCommandHelp(t *testing.T, asked string, fs *flag.FlagSet, stdout string) {
	t.Helper()
	header, _, _ := strings.Cut(stdout, "\n  -")
	first, description, _ := strings.Cut(header, "\n")
	if want := "usage: loadgen " + fs.Name(); first != want && !strings.HasPrefix(first, want+" ") {
		t.Errorf("loadgen %s: first line %q, want %q and its synopsis", asked, first, want)
	}
	if strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(description), "flags:")) == "" {
		t.Errorf("loadgen %s: no description under the first line: %q", asked, header)
	}
	stanzas := strings.Split(stdout, "\n  -")[1:]
	fs.VisitAll(func(f *flag.Flag) {
		if strings.TrimSpace(f.Usage) == "" {
			t.Errorf("loadgen %s -%s has no description", fs.Name(), f.Name)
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
		t.Errorf("loadgen %s: -%s and its description %q are not in the help: %q", asked, f.Name, usage, stdout)
	})
}

func TestReadLimitsVerdictExitsTwoWithoutAVerdict(t *testing.T) {
	t.Parallel()
	var stdout, stderr bytes.Buffer
	if code, _ := runLoadgen([]string{"read-limits-verdict"}, &stdout, &stderr); code != 2 || stderr.Len() != 0 {
		t.Errorf("loadgen read-limits-verdict with no inputs: exit %d, stderr %q; want its own exit 2 and no second message", code, &stderr)
	}
}

func TestAMissingOrUnknownLoadgenCommandPrintsTheUsageOnStderr(t *testing.T) {
	t.Parallel()
	for _, args := range [][]string{nil, {"no-such-command"}} {
		var stdout, stderr bytes.Buffer
		code, _ := runLoadgen(args, &stdout, &stderr)
		if code != 2 || stdout.Len() != 0 || !strings.Contains(stderr.String(), "usage: loadgen <command> [flags]") {
			t.Errorf("loadgen %q: exit %d, stdout %q, stderr %q; want exit 2 and the usage on stderr alone", args, code, &stdout, &stderr)
		}
	}
}
