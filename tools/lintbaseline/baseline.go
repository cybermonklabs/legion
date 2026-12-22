// Package lintbaseline compares a linter's report with its checked-in list.
package lintbaseline

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
)

type count struct {
	Count int `json:"count"`
}
type bulkList map[string]map[string]count

type report struct {
	body    []byte
	exit    int
	module  string
	files   []string
	invoked bool
	perFile bool
}

// Run implements lint-baseline's command line and returns its exit status.
func Run(args []string, in io.Reader, out io.Writer) int {
	fail := func(err error) int { fmt.Fprintf(out, "could not finish: %v\n", err); return 2 }
	if len(args) == 0 || (args[0] != "check" && args[0] != "update") {
		return fail(fmt.Errorf("expected check or update"))
	}
	mode := args[0]
	opts := flag.NewFlagSet(mode, flag.ContinueOnError)
	opts.SetOutput(io.Discard)
	tool := opts.String("tool", "", "tool that wrote the report")
	list := opts.String("baseline", "", "baseline path")
	var forbid string
	if mode == "check" {
		opts.StringVar(&forbid, "forbid-level", "", "lowest forbidden severity")
	}
	if err := opts.Parse(args[1:]); err != nil {
		return fail(err)
	}
	if *tool == "" || *list == "" || opts.NArg() != 0 {
		return fail(fmt.Errorf("expected --tool and --baseline"))
	}
	if forbid != "" && levelRank(forbid) == 0 {
		return fail(fmt.Errorf("unknown severity %q", forbid))
	}
	input, err := io.ReadAll(in)
	if err != nil {
		return fail(err)
	}
	r := report{body: input, module: os.Getenv("LINT_BASELINE_MODULE"), perFile: os.Getenv("LINT_BASELINE_PER_FILE") == "true"}
	if status, ok := os.LookupEnv("LINT_BASELINE_TOOL_EXIT"); ok {
		r.invoked = true
		r.exit, err = strconv.Atoi(status)
		if err != nil {
			return fail(fmt.Errorf("invalid tool status: %w", err))
		}
	}
	if manifest := os.Getenv("LINT_BASELINE_SELECTED"); manifest != "" {
		data, err := os.ReadFile(manifest)
		if err != nil {
			return fail(err)
		}
		if len(data) == 0 || data[len(data)-1] != 0 {
			return fail(fmt.Errorf("selection manifest is empty or incomplete"))
		}
		r.files = strings.Split(string(data[:len(data)-1]), "\x00")
	}
	findings, err := parseReport(*tool, r)
	if err != nil {
		return fail(err)
	}
	if r.invoked && r.exit != 0 && len(findings) == 0 {
		return fail(fmt.Errorf("%s exited %d without a finding", *tool, r.exit))
	}
	findings, err = nongenerated(findings)
	if err != nil {
		return fail(err)
	}
	if mode == "update" {
		if err := writeList(*tool, *list, findings); err != nil {
			return fail(err)
		}
		return 0
	}
	entries, err := readList(*tool, *list)
	if err != nil {
		return fail(err)
	}
	update := os.Getenv("LINT_BASELINE_UPDATE")
	if update == "" {
		update = "lint-baseline update --tool " + *tool + " --baseline " + strconv.Quote(*list) + " < report"
	}
	return check(entries, findings, forbid, update, out)
}

func readList(tool, filename string) (map[key]int, error) {
	data, err := os.ReadFile(filename)
	if err != nil {
		return nil, err
	}
	entries := make(map[key]int)
	if tool == "dependency-cruiser" {
		var raw []json.RawMessage
		if err := json.Unmarshal(data, &raw); err != nil {
			return nil, err
		}
		if raw == nil {
			return nil, fmt.Errorf("known-violations list must be an array")
		}
		for _, item := range raw {
			f, err := depcruiseFinding(item)
			if err != nil {
				return nil, err
			}
			entries[f.key]++
		}
		return entries, nil
	}
	var list bulkList
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&list); err != nil {
		return nil, err
	}
	if err := decoder.Decode(new(json.RawMessage)); err != io.EOF {
		return nil, fmt.Errorf("trailing data in baseline list")
	}
	if list == nil {
		return nil, fmt.Errorf("baseline list must be an object")
	}
	for p, rules := range list {
		clean, err := relativePath(p)
		if err != nil || p != clean || len(rules) == 0 {
			return nil, fmt.Errorf("invalid path entry %q", p)
		}
		for rule, n := range rules {
			if rule == "" || n.Count < 1 {
				return nil, fmt.Errorf("invalid count for %s %s", p, rule)
			}
			entries[key{path: p, rule: rule}] = n.Count
		}
	}
	return entries, nil
}

func writeList(tool, filename string, findings []finding) error {
	var list any
	if tool == "dependency-cruiser" {
		items := make([]json.RawMessage, 0, len(findings))
		for _, f := range findings {
			items = append(items, f.native)
		}
		list = items
	} else {
		items := make(bulkList)
		for _, f := range findings {
			rules := items[f.path]
			if rules == nil {
				rules = make(map[string]count)
				items[f.path] = rules
			}
			rules[f.rule] = count{rules[f.rule].Count + 1}
		}
		list = items
	}
	data, err := json.MarshalIndent(list, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(filename, append(data, '\n'), 0o644)
}
