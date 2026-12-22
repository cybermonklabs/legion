package lintbaseline

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

var (
	tscFileLine   = regexp.MustCompile(`^(.+)\((\d+),(\d+)\): (error|warning|message) (TS\d+): (.*)$`)
	tscGlobalLine = regexp.MustCompile(`^(error|warning|message) (TS\d+): (.*)$`)
)

func tscParse(r report) ([]finding, error) {
	var findings []finding
	for line := range strings.SplitSeq(string(r.body), "\n") {
		line = strings.TrimSuffix(line, "\r")
		switch {
		case strings.TrimSpace(line) == "":
			continue
		case line[0] == ' ' || line[0] == '\t':
			if len(findings) == 0 {
				return nil, fmt.Errorf("tsc printed a continuation before any diagnostic: %q", line)
			}
			findings[len(findings)-1].message += " " + strings.TrimSpace(line)
			continue
		}
		if m := tscFileLine.FindStringSubmatch(line); m != nil {
			n, err := strconv.Atoi(m[2])
			if err != nil || n < 1 {
				return nil, fmt.Errorf("tsc diagnostic has invalid line: %q", line)
			}
			findings = append(findings, newFinding(m[1], m[5], n, m[6], m[4]))
		} else if m := tscGlobalLine.FindStringSubmatch(line); m != nil {
			return nil, fmt.Errorf("tsc: %s %s", m[2], m[3])
		} else {
			return nil, fmt.Errorf("tsc printed a line of no known form: %q", line)
		}
	}
	for _, f := range findings {
		n, _ := strconv.Atoi(strings.TrimPrefix(f.rule, "TS"))
		if n == 2307 || (n >= 5000 && n <= 6999) {
			return nil, fmt.Errorf("%s(%d): %s %s", f.path, f.line, f.rule, f.message)
		}
	}
	if len(findings) == 0 && (!r.invoked || r.exit != 0) {
		return nil, fmt.Errorf("tsc printed no diagnostics or successful invocation")
	}
	return findings, nil
}
