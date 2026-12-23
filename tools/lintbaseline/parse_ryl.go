package lintbaseline

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

var rylLine = regexp.MustCompile(`^(.+):([0-9]+):([0-9]+): \[(warning|error)\] (.+) \(([^()]+)\)$`)

func rylParse(r report) ([]finding, error) {
	var findings []finding
	text := strings.TrimRight(string(r.body), "\r\n")
	if text == "" {
		if r.invoked && r.exit == 0 && len(r.files) != 0 {
			return nil, nil
		}
		return nil, fmt.Errorf("ryl gave no report for a nonempty selection")
	}
	for line := range strings.SplitSeq(text, "\n") {
		parts := rylLine.FindStringSubmatch(strings.TrimSuffix(line, "\r"))
		if parts == nil {
			return nil, fmt.Errorf("ryl output is not parsable: %q", line)
		}
		if parts[6] == "syntax" {
			return nil, fmt.Errorf("ryl: %s", line)
		}
		n, err := strconv.Atoi(parts[2])
		if err != nil || n < 1 {
			return nil, fmt.Errorf("ryl output has an invalid line: %q", line)
		}
		column, err := strconv.Atoi(parts[3])
		if err != nil || column < 1 {
			return nil, fmt.Errorf("ryl output has an invalid column: %q", line)
		}
		findings = append(findings, newFinding(parts[1], parts[6], n, parts[5], parts[4]))
	}
	return findings, nil
}
