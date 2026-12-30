package main

import (
	"bytes"
	"errors"
	"flag"
	"slices"
	"strings"
	"testing"
)

func TestLoadgenHelpListsEveryCommand(t *testing.T) {
	t.Parallel()
	for _, arg := range []string{"--help", "-h", "help"} {
		var stdout, stderr bytes.Buffer
		code := runLoadgen([]string{arg}, &stdout, &stderr)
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
			if code := runLoadgen([]string{cmd.name, help}, &stdout, &stderr); code != 0 || stderr.Len() != 0 {
				t.Errorf("loadgen %s %s: exit %d, stdout %q, stderr %q; want exit 0 and the help on stdout alone",
					cmd.name, help, code, &stdout, &stderr)
				continue
			}
			var asked commandHelp
			if err := cmd.run([]string{help}); !errors.As(err, &asked) {
				t.Errorf("loadgen %s %s: the command returned %v, want a help request with its flags", cmd.name, help, err)
				continue
			}
			checkCommandHelp(t, cmd.name, help, asked.flags, stdout.String())
		}
	}
}

func checkCommandHelp(t *testing.T, name, help string, fs *flag.FlagSet, stdout string) {
	t.Helper()
	asked := name + " " + help
	header, _, _ := strings.Cut(stdout, "\n  -")
	first, description, _ := strings.Cut(header, "\n")
	if want := "usage: loadgen " + name; first != want && !strings.HasPrefix(first, want+" ") {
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

func TestTheTablesHelpDefinesEveryColumnOfEveryTable(t *testing.T) {
	t.Parallel()
	step := stepData{name: "step-under-test", cgroup: &cgroupFile{}, sum: summary{
		Config:      summaryConfig{Dashboard: dashboardSSE},
		Populations: []populationSummary{{}},
		Editors:     &editorsSummary{},
		Rooms:       &roomsSummary{Batches: &dispatchRooms{HoldMs: map[string]map[string]uint64{}}},
		Replay:      &replayRecord{},
	}}
	var rendered []string
	columns := map[string][]string{}
	for line := range strings.Lines(renderTables([]stepData{step})) {
		line = strings.TrimSpace(line)
		if title, ok := strings.CutPrefix(line, "## "); ok {
			rendered = append(rendered, title)
		} else if len(rendered) > 0 && strings.HasPrefix(line, "| ") && columns[rendered[len(rendered)-1]] == nil {
			header := strings.ReplaceAll(line, step.name, "<step name>")
			columns[rendered[len(rendered)-1]] = strings.Split(strings.Trim(header, "| "), " | ")
		}
	}

	var stdout, stderr bytes.Buffer
	if code := runLoadgen([]string{"tables", "--help"}, &stdout, &stderr); code != 0 || stderr.Len() != 0 {
		t.Fatalf("loadgen tables --help: exit %d, stderr %q; want exit 0 and nothing on stderr", code, &stderr)
	}
	_, afterFlags, ok := strings.Cut(stdout.String(), "\nflags:\n")
	if !ok {
		t.Fatalf("loadgen tables --help has no flags section: %q", &stdout)
	}
	documented, definitions := tablesHelpDefinitions(afterFlags)
	if !slices.Equal(documented, rendered) {
		t.Errorf("loadgen tables --help documents the tables\n%q\nwant the ones TABLES.md holds, in its order\n%q", documented, rendered)
	}
	for _, title := range rendered {
		for _, column := range columns[title] {
			if !slices.ContainsFunc(definitions[title], func(d string) bool { return defines(d, column) }) {
				t.Errorf("loadgen tables --help does not define the column %q of %q", column, title)
			}
		}
		for _, definition := range definitions[title] {
			if !slices.ContainsFunc(columns[title], func(column string) bool { return defines(definition, column) }) {
				t.Errorf("loadgen tables --help defines a column that %q does not have: %q", title, definition)
			}
		}
	}
}

func defines(definition, column string) bool {
	meaning, ok := strings.CutPrefix(definition, column+": ")
	return ok && meaning != ""
}

func tablesHelpDefinitions(help string) (titles []string, definitions map[string][]string) {
	definitions = map[string][]string{}
	for block := range strings.SplitSeq(help, "\n\n") {
		if !strings.Contains(block, "\n") && !strings.HasPrefix(block, " ") && !strings.ContainsAny(block[len(block)-1:], ".:") {
			titles = append(titles, block)
			continue
		}
		if len(titles) == 0 || !strings.HasPrefix(block, "  ") || strings.HasPrefix(block, "  * ") {
			continue
		}
		title := titles[len(titles)-1]
		for line := range strings.SplitSeq(block, "\n") {
			if text, continued := strings.CutPrefix(line, "      "); continued {
				definitions[title][len(definitions[title])-1] += " " + text
			} else {
				definitions[title] = append(definitions[title], strings.TrimSpace(line))
			}
		}
	}
	return titles, definitions
}

func TestReadLimitsVerdictExitsTwoWithoutAVerdict(t *testing.T) {
	t.Parallel()
	var stdout, stderr bytes.Buffer
	if code := runLoadgen([]string{"read-limits-verdict"}, &stdout, &stderr); code != 2 || stderr.Len() != 0 {
		t.Errorf("loadgen read-limits-verdict with no inputs: exit %d, stderr %q; want its own exit 2 and no second message", code, &stderr)
	}
}

func TestAMissingOrUnknownLoadgenCommandPrintsTheUsageOnStderr(t *testing.T) {
	t.Parallel()
	for _, args := range [][]string{nil, {"no-such-command"}} {
		var stdout, stderr bytes.Buffer
		code := runLoadgen(args, &stdout, &stderr)
		if code != 2 || stdout.Len() != 0 || !strings.Contains(stderr.String(), "usage: loadgen <command> [flags]") {
			t.Errorf("loadgen %q: exit %d, stdout %q, stderr %q; want exit 2 and the usage on stderr alone", args, code, &stdout, &stderr)
		}
	}
}
